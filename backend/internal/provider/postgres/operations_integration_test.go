//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
)

// TestOperationStoreResumesCheckpointAndReusesInFlightOperation reloads
// historical operation data after a restart. Old result IDs remain searchable
// while active jobs retain their own checkpoint and traffic measurements.
func TestOperationStoreResumesCheckpointAndReusesInFlightOperation(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	store := NewOperationStore(db)

	queued, err := store.Enqueue(ctx, operation.Job{Kind: operation.Relogin, ProviderID: 42, ProviderName: "测试账号"})
	require.NoError(t, err)
	require.Equal(t, operation.Queued, queued.State)

	duplicate, err := store.Enqueue(ctx, operation.Job{Kind: operation.TrafficPush, ProviderID: 42, GroupID: 2})
	require.NoError(t, err)
	require.Equal(t, queued.ID, duplicate.ID)
	require.Equal(t, operation.Relogin, duplicate.Kind)

	claim, err := store.Claim(ctx, operation.Relogin)
	require.NoError(t, err)
	require.Equal(t, queued.ID, claim.ID)
	data := json.RawMessage(`{"external_operation_id":"test-operation"}`)
	require.NoError(t, store.SaveCheckpoint(ctx, claim.ID, "relogin_wait_sync", data))
	require.NoError(t, store.Finish(ctx, claim.ID, operation.Queued, "等待同步", operation.Result{}, 0))

	claim, err = NewOperationStore(db).Claim(ctx, operation.Relogin)
	require.NoError(t, err)
	require.Equal(t, "relogin_wait_sync", claim.Stage)
	require.JSONEq(t, string(data), string(claim.Data))
	require.NoError(t, store.Finish(ctx, claim.ID, operation.Succeeded, "", operation.Result{ProviderID: 87}, 0))

	history, err := store.List(ctx, 87)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, claim.ID, history[0].ID)
	require.Equal(t, operation.Succeeded, history[0].State)
	public, err := json.Marshal(history[0])
	require.NoError(t, err)
	require.NotContains(t, string(public), "test-operation")

	groupIDs := []int64{18, 19}
	push, err := store.Enqueue(ctx, operation.Job{Kind: operation.TrafficPush, ProviderID: 42, GroupIDs: groupIDs})
	require.NoError(t, err)
	require.Equal(t, groupIDs, push.TrafficGroups())
	claimedPush, err := NewOperationStore(db).Claim(ctx, operation.TrafficPush)
	require.NoError(t, err)
	require.Equal(t, push.ID, claimedPush.ID)
	require.Equal(t, groupIDs, claimedPush.TrafficGroups())

	unconfirmed := 1
	progress := operation.Result{
		ProviderID:          42,
		MigratedSessions:    2,
		PeakConcurrency:     3,
		TargetConcurrency:   5,
		UnconfirmedSessions: &unconfirmed,
	}
	require.NoError(t, store.Finish(ctx, push.ID, operation.Queued, "", progress, 0))
	resumed, err := NewOperationStore(db).Claim(ctx, operation.TrafficPush)
	require.NoError(t, err)
	require.Equal(t, progress, resumed.Result)

	unconfirmed = 0
	progress.PeakConcurrency = progress.TargetConcurrency
	require.NoError(t, store.Finish(ctx, push.ID, operation.Succeeded, "", progress, 0))
	completed, err := store.Get(ctx, push.ID)
	require.NoError(t, err)
	require.Equal(t, operation.Succeeded, completed.State)
	require.Equal(t, progress, completed.Result)
}

// TestReloginWorkerQuarantinesLegacyCheckpoints starts a worker on historical
// jobs that reached deletion or restoration. Every job must end in manual
// review without reading a new provider or invoking a remote client.
func TestReloginWorkerQuarantinesLegacyCheckpoints(t *testing.T) {
	ctx := t.Context()
	db := postgrescontainer.New(t)
	ops := NewOperationStore(db)
	// A mixed deployment may also contain queued jobs for a configured
	// worker. Leave that provider available without advancing its checkpoint.
	snapshot, err := json.Marshal(provider.ReloginCheckpoint{Protocol: provider.ReloginProtocol})
	require.NoError(t, err)
	current, err := ops.Enqueue(ctx, operation.Job{Kind: operation.Relogin, ProviderID: 200, Data: snapshot})
	require.NoError(t, err)
	stages := []string{"relogin_delete_pending", "relogin_wait_delete", "relogin_sync_pending", "relogin_wait_sync", "relogin_restore"}
	for i, stage := range stages {
		_, err := db.ExecContext(ctx, `INSERT INTO provider_operations
			(id,provider_id,provider_name,kind,state,stage,checkpoint)
			VALUES (gen_random_uuid(),$1,'historical','relogin','running',$2,'{"delete_attempted":true,"replacement_id":201}')`, i+1, stage)
		require.NoError(t, err)
	}
	service := provider.NewReloginService(nil, nil, nil)
	worker := operation.NewWorker(ops.WithoutRevive(), func(context.Context, string) (func(), bool) { return func() {}, true }, service.Run, nil)
	// Start only after every historical stage is durable. A fresh process
	// has no in-memory archive metadata and must reject the old protocol first.
	require.NoError(t, worker.Start(ctx))
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, worker.StopContext(stop))
	})
	require.Eventually(t, func() bool {
		var count int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM provider_operations WHERE state='needs_action'
			AND message LIKE '%RELOGIN_PROTOCOL_UPGRADE_REQUIRED%' AND checkpoint->>'replacement_id'='201'`).Scan(&count)
		return err == nil && count == len(stages)
	}, 5*time.Second, 20*time.Millisecond)
	_, err = ops.WithoutRevive().Claim(ctx, operation.Relogin)
	require.ErrorIs(t, err, operation.ErrNotFound)
	claim, err := ops.Claim(ctx, operation.Relogin)
	require.NoError(t, err)
	require.Equal(t, current.ID, claim.ID)
	require.JSONEq(t, string(snapshot), string(claim.Data))
}
