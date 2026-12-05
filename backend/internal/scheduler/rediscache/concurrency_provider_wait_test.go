package rediscache

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// concurrency_provider_wait_test.go exercises provider FIFO admission through
// independent Redis clients. Fixed Redis time makes arrival ties, per-owner
// expiry, cancellation, shared Live capacity and legacy load compatibility
// deterministic without relying on scheduler timing or sleeping.

// TestProviderWaitFIFOAcrossClients queues three owners at the same Redis time.
// Later clients and fresh requests cannot take the slot before the oldest owner.
func TestProviderWaitFIFOAcrossClients(t *testing.T) {
	cache, server := newConcurrencyBatchTestCache(t)
	server.SetTime(time.Unix(1_700_000_000, 0))
	clients := []*concurrencyCache{cache}
	for range 2 {
		client := redis.NewClient(&redis.Options{Addr: server.Addr()})
		// Each independent client stays available until all acquisitions finish;
		// fixture cleanup closes its connections before the Redis server stops.
		t.Cleanup(func() { require.NoError(t, client.Close()) })
		independent, ok := NewConcurrencyCache(client, 2, 30).(*concurrencyCache)
		require.True(t, ok)
		clients = append(clients, independent)
	}
	ctx := context.Background()
	owners := []string{"z-first", "m-second", "a-third"}
	for i, owner := range owners {
		queue, ok := any(clients[i]).(scheduler.OrderedProviderWaitQueue)
		require.True(t, ok, "Redis cache must support owner-specific FIFO waiting")
		admitted, err := queue.EnqueueProviderWait(ctx, 10, owner, 3, time.Second)
		require.NoError(t, err)
		require.True(t, admitted)
	}
	for i, owner := range owners {
		for j := len(owners) - 1; j > i; j-- {
			acquired, err := clients[j].AcquireProviderSlot(ctx, 10, 1, owners[j])
			require.NoError(t, err)
			require.False(t, acquired)
		}
		acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "newcomer")
		require.NoError(t, err)
		require.False(t, acquired)
		acquired, err = clients[i].AcquireProviderSlot(ctx, 10, 1, owner)
		require.NoError(t, err)
		require.True(t, acquired)
		count, err := cache.GetProviderWaitingCount(ctx, 10)
		require.NoError(t, err)
		require.Equal(t, len(owners)-i-1, count)
		require.NoError(t, clients[i].ReleaseProviderSlot(ctx, 10, owner))
	}
}

// TestProviderWaitCancellationAndExpiry removes a queued owner twice and expires
// another head. Surviving owners retain their order and abandoned entries release capacity.
func TestProviderWaitCancellationAndExpiry(t *testing.T) {
	cache, server := newConcurrencyBatchTestCache(t)
	now := time.Unix(1_700_000_000, 0)
	server.SetTime(now)
	queue, ok := any(cache).(scheduler.OrderedProviderWaitQueue)
	require.True(t, ok)
	ctx := context.Background()
	for _, owner := range []string{"cancelled", "expiring", "survivor"} {
		ttl := time.Second
		if owner == "expiring" {
			ttl = 100 * time.Millisecond
		}
		admitted, err := queue.EnqueueProviderWait(ctx, 10, owner, 3, ttl)
		require.NoError(t, err)
		require.True(t, admitted)
	}
	require.NoError(t, queue.RemoveProviderWait(ctx, 10, "cancelled"))
	require.NoError(t, queue.RemoveProviderWait(ctx, 10, "cancelled"))
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "survivor")
	require.NoError(t, err)
	require.False(t, acquired)
	server.SetTime(now.Add(100 * time.Millisecond))
	acquired, err = cache.AcquireProviderSlot(ctx, 10, 1, "survivor")
	require.NoError(t, err)
	require.True(t, acquired)
	count, err := cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Zero(t, count)
}

// TestProviderWaitBoundedOwnership retries an owner, reaches the queue cap, and
// advances Redis time. Retries preserve deadlines and requested lifetimes never
// exceed 30 seconds.
func TestProviderWaitBoundedOwnership(t *testing.T) {
	cache, server := newConcurrencyBatchTestCache(t)
	now := time.Unix(1_700_000_000, 0)
	server.SetTime(now)
	queue, ok := any(cache).(scheduler.OrderedProviderWaitQueue)
	require.True(t, ok)
	ctx := context.Background()
	admitted, err := queue.EnqueueProviderWait(ctx, 10, "first", 1, time.Hour)
	require.NoError(t, err)
	require.True(t, admitted)
	count, err := cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	admitted, err = queue.EnqueueProviderWait(ctx, 10, "blocked", 1, time.Second)
	require.NoError(t, err)
	require.False(t, admitted)
	server.SetTime(now.Add(29 * time.Second))
	count, err = cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	admitted, err = queue.EnqueueProviderWait(ctx, 10, "first", 1, time.Second)
	require.NoError(t, err)
	require.True(t, admitted)
	server.SetTime(now.Add(30 * time.Second))
	count, err = cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Zero(t, count)
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "after-timeout")
	require.NoError(t, err)
	require.True(t, acquired)
	for _, ttl := range []time.Duration{0, -time.Millisecond, time.Nanosecond} {
		admitted, err = queue.EnqueueProviderWait(ctx, 10, "invalid", 1, ttl)
		require.NoError(t, err)
		require.False(t, admitted)
	}
}

// TestProviderWaitLastSlotHasOneWinner races owners after an existing slot is
// released. Only the queued head succeeds, and repeated cleanup cannot remove
// its successor.
func TestProviderWaitLastSlotHasOneWinner(t *testing.T) {
	cache, server := newConcurrencyBatchTestCache(t)
	server.SetTime(time.Unix(1_700_000_000, 0))
	queue, ok := any(cache).(scheduler.OrderedProviderWaitQueue)
	require.True(t, ok)
	ctx := context.Background()
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "occupant")
	require.NoError(t, err)
	require.True(t, acquired)
	for _, owner := range []string{"first", "second", "third"} {
		admitted, err := queue.EnqueueProviderWait(ctx, 10, owner, 3, time.Second)
		require.NoError(t, err)
		require.True(t, admitted)
	}
	acquired, err = cache.AcquireProviderSlot(ctx, 10, 1, "occupant")
	require.NoError(t, err)
	require.True(t, acquired)
	require.NoError(t, cache.ReleaseProviderSlot(ctx, 10, "occupant"))
	start := make(chan struct{})
	winners := make(chan string, 4)
	errors := make(chan error, 4)
	var workers sync.WaitGroup
	for _, owner := range []string{"first", "second", "third", "newcomer"} {
		// A common release barrier overlaps all contenders while Redis remains
		// responsible for serializing queue ownership with the final slot write.
		workers.Go(func() {
			<-start
			acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, owner)
			errors <- err
			if acquired {
				winners <- owner
			}
		})
	}
	close(start)
	workers.Wait()
	close(winners)
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	var got []string
	for owner := range winners {
		got = append(got, owner)
	}
	require.Equal(t, []string{"first"}, got)
	require.NoError(t, queue.RemoveProviderWait(ctx, 10, "first"))
	require.NoError(t, cache.ReleaseProviderSlot(ctx, 10, "first"))
	acquired, err = cache.AcquireProviderSlot(ctx, 10, 1, "second")
	require.NoError(t, err)
	require.True(t, acquired)
	require.NoError(t, cache.ReleaseProviderSlot(ctx, 10, "first"))
	count, err := cache.GetProviderConcurrency(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

// TestProviderWaitLegacyLoadCounts leaves legacy numeric wait data in place
// alongside FIFO owners. Individual and batch observations count each population
// once and expire only FIFO entries.
func TestProviderWaitLegacyLoadCounts(t *testing.T) {
	cache, server := newConcurrencyBatchTestCache(t)
	now := time.Unix(1_700_000_000, 0)
	server.SetTime(now)
	queue, ok := any(cache).(scheduler.OrderedProviderWaitQueue)
	require.True(t, ok)
	ctx := context.Background()
	require.NoError(t, cache.rdb.Set(ctx, providerWaitKey(10), 2, time.Minute).Err())
	admitted, err := queue.EnqueueProviderWait(ctx, 10, "first", 4, time.Second)
	require.NoError(t, err)
	require.True(t, admitted)
	count, err := cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 3, count)
	loads, err := cache.GetProvidersLoadBatch(ctx, []scheduler.ProviderWithConcurrency{{ID: 10, MaxConcurrency: 2}})
	require.NoError(t, err)
	require.Equal(t, 3, loads[10].WaitingCount)
	require.Equal(t, 150, loads[10].LoadRate)
	server.SetTime(now.Add(time.Second))
	count, err = cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 2, count)
	loads, err = cache.GetProvidersLoadBatch(ctx, []scheduler.ProviderWithConcurrency{{ID: 10, MaxConcurrency: 2}})
	require.NoError(t, err)
	require.Equal(t, 2, loads[10].WaitingCount)
	require.Equal(t, "string", cache.rdb.Type(ctx, providerWaitKey(10)).Val())
}

// TestProviderWaitCancelledContext rejects enqueue work after cancellation and
// cleans confirmed ownership with a fresh context. The surviving waiter remains
// counted and can acquire the slot.
func TestProviderWaitCancelledContext(t *testing.T) {
	cache, _ := newConcurrencyBatchTestCache(t)
	ctx := context.Background()
	queue, ok := any(cache).(scheduler.OrderedProviderWaitQueue)
	require.True(t, ok)
	cancelled, cancel := context.WithCancel(ctx)
	// Cancel before contacting Redis so this owner never obtains a confirmed
	// wait entry; cleanup of another confirmed owner uses the independent context.
	cancel()
	admitted, err := queue.EnqueueProviderWait(cancelled, 10, "cancelled", 2, time.Second)
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, admitted)
	for _, owner := range []string{"removed", "survivor"} {
		admitted, err = queue.EnqueueProviderWait(ctx, 10, owner, 2, time.Second)
		require.NoError(t, err)
		require.True(t, admitted)
	}
	require.NoError(t, queue.RemoveProviderWait(ctx, 10, "removed"))
	count, err := cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "survivor")
	require.NoError(t, err)
	require.True(t, acquired)
}
