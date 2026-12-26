//go:build integration

package postgres

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
)

// TestReloginStoreSerializesCompetingCallbacks admits a single workspace and
// races two different grants. The winning receipt survives repeated delivery,
// worker checkpoint updates and an attempted overwrite after a newer grant.
func TestReloginStoreSerializesCompetingCallbacks(t *testing.T) {
	ctx := t.Context()
	f := newReloginDatabase(t)
	state := f.admission(t)
	raw, err := json.Marshal(state)
	require.NoError(t, err)
	job, err := f.ops.Enqueue(ctx, operation.Job{Kind: operation.Relogin, ProviderID: 61, Data: raw})
	require.NoError(t, err)
	claimed, err := f.ops.Claim(ctx, operation.Relogin)
	require.NoError(t, err)
	require.Equal(t, job.ID, claimed.ID)
	_, err = f.run(t, claimed)
	require.ErrorContains(t, err, "等待")
	submitted, err := f.ops.Get(ctx, job.ID)
	require.NoError(t, err)
	updates := []provider.ReloginCredentialUpdate{
		f.callback(t, "fixture-one", "first-apply"),
		f.callback(t, "fixture-two", "second-apply"),
	}
	var group sync.WaitGroup
	var failures [2]error
	// Both requests observed the same prior authorization. Waiting for both
	// callbacks exposes whether the provider lock serialized the receipt check.
	for i := range updates {
		group.Go(func() {
			_, failures[i] = f.store.ApplyReloginCredentials(ctx, updates[i])
		})
	}
	group.Wait()
	winner := 0
	if failures[0] != nil {
		winner = 1
	}
	require.NoError(t, failures[winner])
	require.Equal(t, "SUPERSEDED", apperror.Reason(failures[1-winner]))
	current, err := f.store.GetByID(ctx, 61)
	require.NoError(t, err)
	require.Equal(t, provider.StatusError, current.Status)
	require.False(t, current.Schedulable)
	require.Equal(t, 17.5, current.Extra["quota_used"])
	require.Equal(t, map[string]any{"keep": "model"}, current.Credentials["model_mapping"])
	// A stale worker can still save the acceptance it saw before the
	// callback. The receipt must remain authoritative after this write.
	require.NoError(t, f.ops.SaveCheckpoint(ctx, job.ID, submitted.Stage, submitted.Data))
	id, err := f.store.ApplyReloginCredentials(ctx, updates[winner])
	require.NoError(t, err)
	require.EqualValues(t, 61, id)
	replayed, err := f.store.GetByID(ctx, 61)
	require.NoError(t, err)
	require.Equal(t, current.UpdatedAt, replayed.UpdatedAt)
	saved, err := f.ops.Get(ctx, job.ID)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(saved.Data, &state))
	require.NotNil(t, state.Receipt)
	require.NotEmpty(t, state.Receipt.Version)

	_, err = f.db.ExecContext(ctx, `UPDATE providers SET credentials=credentials || '{"access_token":"later"}'::jsonb WHERE id=61`)
	require.NoError(t, err)
	_, err = f.store.ApplyReloginCredentials(ctx, updates[winner])
	require.Equal(t, "SUPERSEDED", apperror.Reason(err))
	require.ErrorContains(t, f.store.RecoverRelogin(ctx, state), "SUPERSEDED")
	latest, err := f.store.GetByID(ctx, 61)
	require.NoError(t, err)
	require.True(t, latest.GetCredential("access_token") == "later")
	require.Equal(t, provider.StatusError, latest.Status)
}

// TestReloginStoreRejectsMissingAndReboundTargets changes the provider
// between the HTTP observation and the locked write. A duplicate identity,
// another user or a soft deletion cannot select a different row.
func TestReloginStoreRejectsMissingAndReboundTargets(t *testing.T) {
	ctx := t.Context()
	f := newReloginDatabase(t)
	update := f.callback(t, "fixture-new", "apply-61")
	other, err := f.store.GetByID(ctx, 62)
	require.NoError(t, err)
	_, err = f.db.ExecContext(ctx, `INSERT INTO providers (id,name,platform,type,credentials)
		SELECT 63,'duplicate',platform,type,credentials FROM providers WHERE id=61`)
	require.NoError(t, err)
	item, err := f.service.Preview(ctx, 61)
	require.NoError(t, err)
	require.False(t, item.Eligible)
	require.Contains(t, item.Reason, "IDENTITY_MISMATCH")
	_, err = f.db.ExecContext(ctx, `UPDATE providers SET credentials=credentials || '{"chatgpt_user_id":"changed"}'::jsonb WHERE id=61`)
	require.NoError(t, err)
	_, err = f.store.ApplyReloginCredentials(ctx, update)
	require.Equal(t, "IDENTITY_MISMATCH", apperror.Reason(err))
	_, err = f.db.ExecContext(ctx, `UPDATE providers SET deleted_at=now() WHERE id=61`)
	require.NoError(t, err)
	_, err = f.store.ApplyReloginCredentials(ctx, update)
	require.ErrorIs(t, err, provider.ErrProviderNotFound)
	item, err = f.service.Preview(ctx, 61)
	require.NoError(t, err)
	require.False(t, item.Eligible)
	require.Contains(t, item.Reason, "RELOGIN_PROVIDER_NOT_FOUND")
	var rows, live int
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE deleted_at IS NULL) FROM providers`).Scan(&rows, &live))
	require.Equal(t, 3, rows)
	require.Equal(t, 2, live)
	after, err := f.store.GetByID(ctx, 62)
	require.NoError(t, err)
	require.Equal(t, other.UpdatedAt, after.UpdatedAt)
}

// TestReloginStorePreservesNewerCooldown changes the temporary pause after
// credentials were applied. A verified original 401 can recover without
// clearing that later pause or enabling the manually stopped provider.
func TestReloginStorePreservesNewerCooldown(t *testing.T) {
	ctx := t.Context()
	f := newReloginDatabase(t)
	require.NoError(t, f.store.SetTempUnschedulable(ctx, 61, time.Now().Add(time.Hour), "OAuth 401: original"))
	state := f.admission(t)
	raw, err := json.Marshal(state)
	require.NoError(t, err)
	job, err := f.ops.Enqueue(ctx, operation.Job{Kind: operation.Relogin, ProviderID: 61, Data: raw})
	require.NoError(t, err)
	claimed, err := f.ops.Claim(ctx, operation.Relogin)
	require.NoError(t, err)
	_, err = f.run(t, claimed)
	require.ErrorContains(t, err, "等待")
	_, err = f.store.ApplyReloginCredentials(ctx, f.callback(t, "fixture-new", "apply-61"))
	require.NoError(t, err)
	require.NoError(t, f.store.SetTempUnschedulable(ctx, 61, time.Now().Add(2*time.Hour), "quota pause"))
	saved, err := f.ops.Get(ctx, job.ID)
	require.NoError(t, err)
	result, err := f.run(t, saved)
	require.NoError(t, err)
	require.Equal(t, job.ProviderID, result.ProviderID)
	row, err := f.store.GetByID(ctx, job.ProviderID)
	require.NoError(t, err)
	require.Equal(t, provider.StatusActive, row.Status)
	require.Empty(t, row.ErrorMessage)
	require.Equal(t, "quota pause", row.TempUnschedulableReason)
	require.NotNil(t, row.TempUnschedulableUntil)
	require.False(t, row.Schedulable)
}

// TestReloginStoreRejectsLateCallbackAfterFailure closes an operation before
// its first callback arrives. A late request must not acquire independent
// write permission after a new authorization has replaced the observed grant.
func TestReloginStoreRejectsLateCallbackAfterFailure(t *testing.T) {
	ctx := t.Context()
	f := newReloginDatabase(t)
	state := f.admission(t)
	data, err := json.Marshal(state)
	require.NoError(t, err)
	job, err := f.ops.Enqueue(ctx, operation.Job{Kind: operation.Relogin, ProviderID: 61, Data: data})
	require.NoError(t, err)
	current, err := f.ops.Claim(ctx, operation.Relogin)
	require.NoError(t, err)
	_, err = f.run(t, current)
	require.ErrorContains(t, err, "等待")
	require.NoError(t, f.ops.Finish(ctx, job.ID, operation.Failed, "RELOGIN_TIMEOUT", operation.Result{}, 0))
	_, err = f.db.ExecContext(ctx, `UPDATE providers SET credentials=credentials || '{"access_token":"current"}'::jsonb WHERE id=61`)
	require.NoError(t, err)
	// Build the delayed callback after the new authorization commits. A guard
	// built from the current HTTP lookup alone would accept the stale value.
	_, err = f.store.ApplyReloginCredentials(ctx, f.callback(t, "fixture-old", "late-apply"))
	require.Equal(t, "SUPERSEDED", apperror.Reason(err))
	after, err := f.store.GetByID(ctx, 61)
	require.NoError(t, err)
	require.True(t, after.GetCredential("access_token") == "current")
}
