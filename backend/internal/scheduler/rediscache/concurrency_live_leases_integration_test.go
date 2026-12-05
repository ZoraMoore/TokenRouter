//go:build integration

package rediscache

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// TestLiveTransferRealRedisPreservesFIFOAndSingleOwnership obtains ordinary
// capacity through the scheduler service before a later request queues. Real
// Redis must transfer capacity without revoking admission, consuming proof once
// and keeping subsequent ordinary cleanup separate from the Live lease owner.
func TestLiveTransferRealRedisPreservesFIFOAndSingleOwnership(t *testing.T) {
	cache, service := newProviderAdmissionTestService(t)
	ctx := scheduler.WithAdmissionBudget(t.Context())
	user, err := service.AcquireUserSlot(ctx, 20, 1)
	require.NoError(t, err)
	require.True(t, user.Acquired)
	t.Cleanup(user.ReleaseFunc)
	provider, err := service.AcquireProviderSlot(ctx, 10, 1)
	require.NoError(t, err)
	require.True(t, provider.Acquired)
	t.Cleanup(provider.ReleaseFunc)
	queued, err := cache.EnqueueProviderWait(ctx, 10, "later-owner", 2, time.Second)
	require.NoError(t, err)
	require.True(t, queued)
	proof := scheduler.LiveSlotTransferFromContext(ctx, 10, 20)
	require.NotEmpty(t, proof.ProviderRequestID)
	require.NotEmpty(t, proof.UserRequestID)
	transferred, err := cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "live-owner", proof)
	require.NoError(t, err)
	require.True(t, transferred)
	// Cleanup owns this independent Live identifier even if later assertions fail;
	// old ordinary cleanup may run afterward without changing its Live membership.
	t.Cleanup(func() { require.NoError(t, cache.ReleaseLiveLease(context.Background(), 10, 20, 30, "live-owner")) })
	require.Zero(t, cache.rdb.ZCard(ctx, providerSlotKey(10)).Val())
	require.Zero(t, cache.rdb.ZCard(ctx, userSlotKey(20)).Val())
	transferred, err = cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "other-live", proof)
	require.NoError(t, err)
	require.False(t, transferred)
	provider.ReleaseFunc()
	user.ReleaseFunc()
	count, err := cache.GetProviderConcurrency(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	occupied, err := cache.AcquireProviderSlot(ctx, 10, 1, "later-owner")
	require.NoError(t, err)
	require.False(t, occupied)
	require.NoError(t, cache.ReleaseLiveLease(ctx, 10, 20, 30, "live-owner"))
	occupied, err = cache.AcquireProviderSlot(ctx, 10, 1, "later-owner")
	require.NoError(t, err)
	require.True(t, occupied)
	require.NoError(t, cache.ReleaseProviderSlot(ctx, 10, "later-owner"))
}

// TestLiveReleaseRealRedisFencesDelayedAcquisition releases an uncertain lease
// before its delayed acquisition reaches Redis. The cancellation fence must
// reject later fresh admission on otherwise idle provider and user capacity.
func TestLiveReleaseRealRedisFencesDelayedAcquisition(t *testing.T) {
	cache, _ := newProviderAdmissionTestService(t)
	ctx := t.Context()
	require.NoError(t, cache.ReleaseLiveLease(ctx, 10, 20, 30, "cancelled"))
	acquired, err := cache.AcquireLiveLease(ctx, 10, 1, 20, 1, 30, "cancelled", scheduler.LiveSlotTransfer{})
	require.NoError(t, err)
	require.False(t, acquired)
	require.Zero(t, cache.rdb.ZCard(ctx, liveProviderSlotKey(10)).Val())
	require.Zero(t, cache.rdb.ZCard(ctx, liveUserSlotKey(20)).Val())
	require.Zero(t, cache.rdb.ZCard(ctx, liveAPIKeySlotKey(30)).Val())
}
