package rediscache

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// concurrency_live_leases_test.go verifies atomic transfer from ordinary slots
// into Live ownership, shared capacity, FIFO priority, renewal, and expiration.
// Proven transfer identities retain admitted capacity while invented, spent,
// or mismatched identities cannot authorize another session.

// TestLiveLeaseReplacesRegularSlotsAndCountsTowardLimits reserves ordinary
// provider/user slots before acquiring a replacement Live lease. It checks
// counted Live occupancy, ordinary-provider rejection, successful renewal and
// provider admission after Live release.
func TestLiveLeaseReplacesRegularSlotsAndCountsTowardLimits(t *testing.T) {
	redisServer := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	regular := NewConcurrencyCache(client, 15, 900)
	live, ok := regular.(scheduler.LiveConcurrencyCache)
	require.True(t, ok)
	ctx := context.Background()

	providerAcquired, err := regular.AcquireProviderSlot(ctx, 10, 1, "regular-provider")
	require.NoError(t, err)
	require.True(t, providerAcquired)
	userAcquired, err := regular.AcquireUserSlot(ctx, 20, 1, "regular-user")
	require.NoError(t, err)
	require.True(t, userAcquired)

	acquired, err := live.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "live-lease", scheduler.LiveSlotTransfer{ProviderRequestID: "regular-provider", UserRequestID: "regular-user"})
	require.NoError(t, err)
	require.True(t, acquired)
	// Release the ordinary reservations after successful replacement so
	// subsequent count assertions observe the Live lease alone rather than the
	// transfer overlap.
	require.NoError(t, regular.ReleaseProviderSlot(ctx, 10, "regular-provider"))
	require.NoError(t, regular.ReleaseUserSlot(ctx, 20, "regular-user"))

	providerCount, err := regular.GetProviderConcurrency(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, providerCount)
	userCount, err := regular.GetUserConcurrency(ctx, 20)
	require.NoError(t, err)
	require.Equal(t, 1, userCount)
	providerAcquired, err = regular.AcquireProviderSlot(ctx, 10, 1, "ordinary-blocked")
	require.NoError(t, err)
	require.False(t, providerAcquired)

	refreshed, err := live.RefreshLiveLease(ctx, 10, 20, 30, "live-lease")
	require.NoError(t, err)
	require.True(t, refreshed)
	require.NoError(t, live.ReleaseLiveLease(ctx, 10, 20, 30, "live-lease"))
	providerAcquired, err = regular.AcquireProviderSlot(ctx, 10, 1, "ordinary-allowed")
	require.NoError(t, err)
	require.True(t, providerAcquired)
}

// TestLiveLeaseExpiresWithoutRefresh acquires a Live lease and expires the
// fixture keys beyond its lifetime. It checks ordinary provider admission and
// failure to renew the expired Live identity.
func TestLiveLeaseExpiresWithoutRefresh(t *testing.T) {
	redisServer := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	regular := NewConcurrencyCache(client, 15, 900)
	live, ok := regular.(scheduler.LiveConcurrencyCache)
	require.True(t, ok)
	ctx := context.Background()

	acquired, err := live.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "expired-live", scheduler.LiveSlotTransfer{})
	require.NoError(t, err)
	require.True(t, acquired)

	// Expire the unrenewed fixture keys beyond their sixty-second lifetime
	// before checking that ordinary admission can reuse capacity and Live
	// renewal detects absence.
	redisServer.FastForward(61 * time.Second)
	acquired, err = regular.AcquireProviderSlot(ctx, 10, 1, "ordinary-after-expiry")
	require.NoError(t, err)
	require.True(t, acquired)
	refreshed, err := live.RefreshLiveLease(ctx, 10, 20, 30, "expired-live")
	require.NoError(t, err)
	require.False(t, refreshed)
}

// TestLiveLeaseRespectsProviderFIFO queues ordinary owners beside an existing
// Live lease. New Live leases obey FIFO while renewal retains already-owned
// capacity.
func TestLiveLeaseRespectsProviderFIFO(t *testing.T) {
	cache, server := newConcurrencyBatchTestCache(t)
	server.SetTime(time.Unix(1_700_000_000, 0))
	queue, ok := any(cache).(scheduler.OrderedProviderWaitQueue)
	require.True(t, ok)
	ctx := context.Background()
	acquired, err := cache.AcquireLiveLease(ctx, 10, 2, 20, 4, 30, "existing", scheduler.LiveSlotTransfer{})
	require.NoError(t, err)
	require.True(t, acquired)
	admitted, err := queue.EnqueueProviderWait(ctx, 10, "queued", 2, time.Second)
	require.NoError(t, err)
	require.True(t, admitted)
	for _, transfer := range []scheduler.LiveSlotTransfer{{}, {ProviderRequestID: "unowned-provider", UserRequestID: "unowned-user"}} {
		acquired, err = cache.AcquireLiveLease(ctx, 10, 2, 20, 4, 30, "new-live", transfer)
		require.NoError(t, err)
		require.False(t, acquired)
	}
	refreshed, err := cache.RefreshLiveLease(ctx, 10, 20, 30, "existing")
	require.NoError(t, err)
	require.True(t, refreshed)
	acquired, err = cache.AcquireLiveLease(ctx, 10, 2, 20, 4, 30, "existing", scheduler.LiveSlotTransfer{})
	require.NoError(t, err)
	require.True(t, acquired)
	acquired, err = cache.AcquireLiveLease(ctx, 10, 2, 20, 4, 30, "queued", scheduler.LiveSlotTransfer{})
	require.NoError(t, err)
	require.True(t, acquired)
	count, err := cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Zero(t, count)
}

// TestLiveTransferPreservesAdmittedProviderDuringFIFO queues a later request
// while a Live creator already owns ordinary capacity. Transfer must preserve
// that admission and consume its ordinary members exactly once.
func TestLiveTransferPreservesAdmittedProviderDuringFIFO(t *testing.T) {
	cache, _ := newConcurrencyBatchTestCache(t)
	ctx := t.Context()
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "owned-provider")
	require.NoError(t, err)
	require.True(t, acquired)
	acquired, err = cache.AcquireUserSlot(ctx, 20, 1, "owned-user")
	require.NoError(t, err)
	require.True(t, acquired)
	queued, err := cache.EnqueueProviderWait(ctx, 10, "later-waiter", 3, time.Second)
	require.NoError(t, err)
	require.True(t, queued)
	transferred, err := cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "live-owner", scheduler.LiveSlotTransfer{ProviderRequestID: "owned-provider", UserRequestID: "owned-user"})
	require.NoError(t, err)
	require.True(t, transferred)
	require.Zero(t, cache.rdb.ZCard(ctx, providerSlotKey(10)).Val())
	require.Zero(t, cache.rdb.ZCard(ctx, userSlotKey(20)).Val())
}

// TestLiveTransferRejectsMissingAndSpentOwnership attempts forged, partial,
// expired and reused ordinary identities. Failed proof must retain legitimate
// ordinary capacity and must never create a second Live membership.
func TestLiveTransferRejectsMissingAndSpentOwnership(t *testing.T) {
	cache, server := newConcurrencyBatchTestCache(t)
	now := time.Unix(1700000000, 0)
	server.SetTime(now)
	ctx := t.Context()
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "provider-owner")
	require.NoError(t, err)
	require.True(t, acquired)
	acquired, err = cache.AcquireUserSlot(ctx, 20, 1, "user-owner")
	require.NoError(t, err)
	require.True(t, acquired)
	for _, proof := range []scheduler.LiveSlotTransfer{
		{ProviderRequestID: "invented", UserRequestID: "user-owner"},
		{ProviderRequestID: "provider-owner", UserRequestID: "invented"},
		{ProviderRequestID: "provider-owner"},
		{UserRequestID: "user-owner"},
	} {
		acquired, err = cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "rejected", proof)
		require.NoError(t, err)
		require.False(t, acquired)
		require.EqualValues(t, 1, cache.rdb.ZCard(ctx, providerSlotKey(10)).Val())
		require.EqualValues(t, 1, cache.rdb.ZCard(ctx, userSlotKey(20)).Val())
		require.Zero(t, cache.rdb.ZCard(ctx, liveProviderSlotKey(10)).Val())
	}
	proof := scheduler.LiveSlotTransfer{ProviderRequestID: "provider-owner", UserRequestID: "user-owner"}
	acquired, err = cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "first", proof)
	require.NoError(t, err)
	require.True(t, acquired)
	acquired, err = cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "first", proof)
	require.NoError(t, err)
	require.True(t, acquired, "same complete lease is idempotent")
	acquired, err = cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 31, "first", proof)
	require.NoError(t, err)
	require.False(t, acquired, "a different API key cannot adopt the lease")
	acquired, err = cache.AcquireLiveLease(ctx, 11, 2, 20, 2, 30, "first", scheduler.LiveSlotTransfer{})
	require.NoError(t, err)
	require.False(t, acquired, "a different provider cannot reuse existing user and API memberships")
	acquired, err = cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "second", proof)
	require.NoError(t, err)
	require.False(t, acquired, "spent identities cannot authorize another session")
	require.EqualValues(t, 1, cache.rdb.ZCard(ctx, liveProviderSlotKey(10)).Val())
	require.NoError(t, cache.ReleaseLiveLease(ctx, 10, 20, 30, "first"))
	// Advance the server clock past the ordinary score lifetime without touching
	// keys; transfer must prune stale proof before checking its old membership.
	require.NoError(t, cache.rdb.ZAdd(ctx, providerSlotKey(10), redis.Z{Score: float64(now.Unix()), Member: "stale-provider"}).Err())
	require.NoError(t, cache.rdb.ZAdd(ctx, userSlotKey(20), redis.Z{Score: float64(now.Unix()), Member: "stale-user"}).Err())
	server.SetTime(now.Add(time.Duration(cache.slotTTLSeconds) * time.Second))
	acquired, err = cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "expired-proof", scheduler.LiveSlotTransfer{ProviderRequestID: "stale-provider", UserRequestID: "stale-user"})
	require.NoError(t, err)
	require.False(t, acquired)
}

// TestLiveTransferSerializesCompetingClaims submits two Live transfers using
// the same ordinary ownership. Exactly one identity may consume that proof,
// and releasing old ordinary callbacks cannot remove the winning Live lease.
func TestLiveTransferSerializesCompetingClaims(t *testing.T) {
	cache, _ := newConcurrencyBatchTestCache(t)
	ctx := t.Context()
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "provider")
	require.NoError(t, err)
	require.True(t, acquired)
	acquired, err = cache.AcquireUserSlot(ctx, 20, 1, "user")
	require.NoError(t, err)
	require.True(t, acquired)
	proof := scheduler.LiveSlotTransfer{ProviderRequestID: "provider", UserRequestID: "user"}
	results := make(chan bool, 2)
	errors := make(chan error, 2)
	var workers sync.WaitGroup
	for _, id := range []string{"left", "right"} {
		// Both workers submit the same capacity proof; Redis serializes consuming
		// the ordinary members so scheduling cannot grant two independent Live owners.
		workers.Go(func() {
			granted, grantErr := cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, id, proof)
			results <- granted
			errors <- grantErr
		})
	}
	workers.Wait()
	close(results)
	close(errors)
	winners := 0
	for granted := range results {
		if granted {
			winners++
		}
	}
	for err := range errors {
		require.NoError(t, err)
	}
	require.Equal(t, 1, winners)
	require.NoError(t, cache.ReleaseProviderSlot(ctx, 10, "provider"))
	require.NoError(t, cache.ReleaseUserSlot(ctx, 20, "user"))
	require.EqualValues(t, 1, cache.rdb.ZCard(ctx, liveProviderSlotKey(10)).Val())
	require.EqualValues(t, 1, cache.rdb.ZCard(ctx, liveUserSlotKey(20)).Val())
}

// TestLiveReleaseBeforeDelayedGrantPreventsOrphan models a timed-out command
// whose exact-ID cleanup reaches Redis before delayed acquisition. The released
// identity must reject later acquisition without consuming ordinary ownership.
func TestLiveReleaseBeforeDelayedGrantPreventsOrphan(t *testing.T) {
	cache, _ := newConcurrencyBatchTestCache(t)
	ctx := t.Context()
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "provider-owner")
	require.NoError(t, err)
	require.True(t, acquired)
	acquired, err = cache.AcquireUserSlot(ctx, 20, 1, "user-owner")
	require.NoError(t, err)
	require.True(t, acquired)
	require.NoError(t, cache.ReleaseLiveLease(ctx, 10, 20, 30, "cancelled-live"))
	acquired, err = cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "cancelled-live", scheduler.LiveSlotTransfer{ProviderRequestID: "provider-owner", UserRequestID: "user-owner"})
	require.NoError(t, err)
	require.False(t, acquired)
	require.EqualValues(t, 1, cache.rdb.ZCard(ctx, providerSlotKey(10)).Val())
	require.EqualValues(t, 1, cache.rdb.ZCard(ctx, userSlotKey(20)).Val())
	require.Zero(t, cache.rdb.ZCard(ctx, liveProviderSlotKey(10)).Val())
}
