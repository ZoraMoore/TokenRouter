package scheduler

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLiveSlotTransferTracksCurrentRequestOwnership acquires ordinary capacity
// through the public service and releases it. Transfer snapshots must retain
// confirmed IDs only until their corresponding ownership cleanup has finished.
func TestLiveSlotTransferTracksCurrentRequestOwnership(t *testing.T) {
	cache := &stubConcurrencyCacheForTest{acquireResult: true}
	service := NewConcurrencyService(cache)
	t.Cleanup(service.Stop)
	ctx := WithAdmissionBudget(t.Context())
	user, err := service.AcquireUserSlot(ctx, 20, 1)
	require.NoError(t, err)
	provider, err := service.AcquireProviderSlot(ctx, 10, 1)
	require.NoError(t, err)
	proof := LiveSlotTransferFromContext(ctx, 10, 20)
	require.NotEmpty(t, proof.UserRequestID)
	require.NotEmpty(t, proof.ProviderRequestID)
	require.NotEqual(t, proof.UserRequestID, proof.ProviderRequestID)
	provider.ReleaseFunc()
	require.Empty(t, LiveSlotTransferFromContext(ctx, 10, 20).ProviderRequestID)
	user.ReleaseFunc()
	require.Equal(t, LiveSlotTransfer{}, LiveSlotTransferFromContext(ctx, 10, 20))
}

// TestLiveSlotTransferOldCleanupPreservesNewOwner records two successive
// members for one capacity owner. Cleanup for the old member must leave the
// current member available for a later validated Live transfer.
func TestLiveSlotTransferOldCleanupPreservesNewOwner(t *testing.T) {
	ctx := WithAdmissionBudget(t.Context())
	old := rememberOrdinarySlot(ctx, "user", 20, "old")
	current := rememberOrdinarySlot(ctx, "user", 20, "current")
	old()
	require.Equal(t, "current", LiveSlotTransferFromContext(ctx, 10, 20).UserRequestID)
	current()
	require.Empty(t, LiveSlotTransferFromContext(ctx, 10, 20).UserRequestID)
}
