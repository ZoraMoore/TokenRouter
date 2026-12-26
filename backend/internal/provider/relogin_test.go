package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
)

// Synthetic IDs identify the archive, external operation, and durable local
// job separately so a field mix-up cannot pass response identity checks.
const (
	reloginTestAccountID   = "a123456789abcdef0123456789abcdef"
	reloginTestOperationID = "b123456789abcdef0123456789abcdef"
	reloginTestJobID       = "353c3242-9e47-4e99-ab02-b75993068a4c"
)

// reloginStoreStub exposes only reads and recovery of an existing provider.
type reloginStoreStub struct {
	records    map[int64]*Record // stored provider fixtures
	readError  error             // injected read failure
	recoveries int               // attempted authentication recoveries
	applied    string            // committed fixture generation
}

// reloginRemoteStub returns exact archive records and scripted operation responses.
type reloginRemoteStub struct {
	find        func(ReviveAccountIdentity) (string, error)                          // optional archive lookup
	accounts    map[string]ReviveAccount                                             // membership archive fixtures
	account     ReviveAccount                                                        // single archive fixture
	op          ReviveOperation                                                      // current operation response
	submit      func(string, ReviveAccountIdentity, string) (ReviveOperation, error) // callback before acknowledgement
	submissions int                                                                  // observed POST count
	polls       int                                                                  // observed GET count
}

// reloginFixture retains only the durable job across simulated worker restarts.
type reloginFixture struct {
	job    operation.Job      // serialized worker checkpoint
	store  *reloginStoreStub  // test provider store
	remote *reloginRemoteStub // test archive service
	tokens AccessTokenCache   // optional token eviction fixture
}

// TestReloginPreviewRejectsWorkspaceOrUserMismatch supplies an archive that
// retains the selected email and provider binding. Preview must reject a
// different workspace or ChatGPT user before any external mutation.
func TestReloginPreviewRejectsWorkspaceOrUserMismatch(t *testing.T) {
	for _, field := range []string{"workspace_id", "chatgpt_user_id"} {
		t.Run(field, func(t *testing.T) {
			old := &Record{
				ID: 7, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusError,
				ErrorMessage: "Token revoked (401)", Credentials: map[string]any{
					"email": "acct@example.org", "chatgpt_account_id": "00000000-0000-4000-8000-000000000007", "chatgpt_user_id": "user-a",
				},
			}
			payload := map[string]any{
				"id": reloginTestAccountID, "email": "acct@example.org", "provider_id": old.ID,
				"pool_state": "present", "credentials_saved": true, "workspace_id": "00000000-0000-4000-8000-000000000007", "chatgpt_user_id": "user-a",
			}
			payload[field] = "different-identity"
			raw, err := json.Marshal(payload)
			require.NoError(t, err)
			var account ReviveAccount
			require.NoError(t, json.Unmarshal(raw, &account))
			service := &ReloginService{providers: &reloginStoreStub{records: map[int64]*Record{old.ID: old}}, remote: &reloginRemoteStub{account: account}}

			item, err := service.Preview(t.Context(), old.ID)

			require.NoError(t, err)
			require.False(t, item.Eligible)
			require.Contains(t, item.Reason, "身份")
		})
	}
}

// TestReloginPreviewMapsSelectedWorkspacesOneToOne previews twelve failed
// memberships sharing one email. Each selected provider must supply its own
// complete identity and resolve its corresponding archive, independent of order.
func TestReloginPreviewMapsSelectedWorkspacesOneToOne(t *testing.T) {
	store := &reloginStoreStub{records: map[int64]*Record{}}
	remote := &reloginRemoteStub{accounts: map[string]ReviveAccount{}}
	for i := int64(1); i <= 12; i++ {
		workspace := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		archiveID := fmt.Sprintf("%032x", i)
		store.records[i] = &Record{
			ID: i, Name: fmt.Sprintf("workspace %d", i), Platform: PlatformOpenAI, Type: ProviderTypeOAuth,
			Status: StatusError, ErrorMessage: "Token revoked (401)",
			Credentials: map[string]any{"email": "acct@example.org", "chatgpt_account_id": workspace, "chatgpt_user_id": "user-a"},
		}
		remote.accounts[archiveID] = ReviveAccount{
			ID: archiveID, Email: "acct@example.org", ProviderID: &i,
			WorkspaceID: workspace, ChatGPTUserID: "user-a", CredentialSaved: new(true), PoolState: "present",
		}
	}
	remote.find = func(identity ReviveAccountIdentity) (string, error) {
		expected := store.records[identity.ProviderID]
		require.NotNil(t, expected)
		require.Equal(t, expected.GetCredential("chatgpt_account_id"), identity.WorkspaceID)
		require.Equal(t, expected.GetCredential("chatgpt_user_id"), identity.ChatGPTUserID)
		return fmt.Sprintf("%032x", identity.ProviderID), nil
	}
	service := &ReloginService{providers: store, remote: remote}
	for id := int64(12); id > 0; id-- {
		preview, err := service.Preview(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, id, preview.ProviderID)
		require.True(t, preview.Eligible, preview.Reason)
	}
}

// TestReloginPreviewRejectsDuplicateBinding checks an already duplicated
// membership before archive discovery. Preview must identify the ambiguity
// without selecting an arbitrary record or starting an external operation.
func TestReloginPreviewRejectsDuplicateBinding(t *testing.T) {
	old := &Record{
		ID: 7, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusError,
		ErrorMessage: "Token revoked (401)", Credentials: map[string]any{
			"email": "acct@example.org", "chatgpt_account_id": "00000000-0000-4000-8000-000000000007", "chatgpt_user_id": "user-a",
		},
	}
	duplicate := CloneRecord(old)
	duplicate.ID = 8
	remote := &reloginRemoteStub{find: func(ReviveAccountIdentity) (string, error) {
		t.Fatal("ambiguous local identity reached external discovery")
		return "", nil
	}}
	service := &ReloginService{providers: &reloginStoreStub{records: map[int64]*Record{7: old, 8: duplicate}}, remote: remote}
	preview, err := service.Preview(t.Context(), old.ID)
	require.NoError(t, err)
	require.False(t, preview.Eligible)
	require.Contains(t, preview.Reason, "多个完全相同")
}

// TestReloginRequiresRecognizedCurrentUpstream401 exercises the supported
// upstream messages. Other HTTP failures, recovered records and local errors
// mentioning 401 must remain ineligible for automatic login.
func TestReloginRequiresRecognizedCurrentUpstream401(t *testing.T) {
	for _, tt := range []struct {
		name     string
		status   string
		message  string
		eligible bool
	}{
		{"gateway revocation", StatusError, "Token revoked (401): session revoked", true},
		{"probe unauthorized", StatusError, "Authentication failed (401): Unauthorized", true},
		{"legacy upstream", StatusError, "Upstream HTTP 401: Unauthorized", true},
		{"recovered status", StatusActive, "Token revoked (401): session revoked", false},
		{"refresh invalid grant", StatusError, "invalid_grant", false},
		{"unrelated auth failure", StatusError, "ReviveToken returned HTTP 401", false},
		{"403 includes a status from history", StatusError, "Forbidden (403): upstream HTTP 401 last week", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := &Record{Status: tt.status, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, ErrorMessage: tt.message}
			require.Equal(t, tt.eligible, verifiedRelogin401(p))
		})
	}
}

// TestReloginReplaysLostAcceptanceAndResumesReadback interrupts both
// acknowledgement and local verification. Each new service instance must
// use the saved job, preserving concurrent edits and a closed scheduling switch.
func TestReloginReplaysLostAcceptanceAndResumesReadback(t *testing.T) {
	f := newReloginFixture(t)
	row := f.store.records[7]
	row.Schedulable = false
	row.Priority = 19
	row.Extra = map[string]any{"quota_used": 12.5}
	f.remote.submit = func(id string, target ReviveAccountIdentity, key string) (ReviveOperation, error) {
		require.Equal(t, reloginTestAccountID, id)
		require.Equal(t, reloginIdentity(row), target)
		require.Equal(t, "tokenrouter:"+reloginTestJobID+":relogin", key)
		require.Equal(t, reloginSubmit, f.job.Stage)
		if f.remote.submissions == 1 {
			// A successful callback can commit before the HTTP acknowledgement
			// reaches the worker, leaving only the submit checkpoint and receipt.
			f.apply(t)
			f.remote.account.LastOperation = &ReviveOperation{State: "running"}
			return ReviveOperation{}, operation.RetryLater("acknowledgement lost")
		}
		return f.remote.op, nil
	}
	_, err := f.run(t)
	require.ErrorContains(t, err, "acknowledgement lost")
	require.Equal(t, reloginSubmit, f.job.Stage)
	_, err = f.run(t)
	require.ErrorContains(t, err, "等待")
	require.Equal(t, reloginPoll, f.job.Stage)

	for _, status := range []string{"queued", "running", "waiting_sync"} {
		f.remote.op.State = status
		_, err = f.run(t)
		require.ErrorContains(t, err, "正在更新")
	}
	f.remote.op.State = "succeeded"
	f.store.readError = context.DeadlineExceeded
	_, err = f.run(t)
	require.ErrorContains(t, err, "原 ID")
	require.Equal(t, reloginVerify, f.job.Stage)
	f.store.readError = nil
	row.Priority = 11
	row.Extra["quota_used"] = 19.5
	row.Credentials["model_mapping"] = map[string]any{"alias": "actual"}
	row.ProxyID = new(int64(77))
	result, err := f.run(t)
	require.NoError(t, err)
	require.EqualValues(t, 7, result.ProviderID)
	require.Equal(t, 2, f.remote.submissions)
	require.Equal(t, 4, f.remote.polls)
	require.Equal(t, 1, f.store.recoveries)
	require.Equal(t, StatusActive, row.Status)
	require.Empty(t, row.ErrorMessage)
	require.False(t, row.Schedulable)
	require.Equal(t, 11, row.Priority)
	require.Equal(t, 19.5, row.Extra["quota_used"])
	require.EqualValues(t, 77, *row.ProxyID)
	require.Equal(t, map[string]any{"alias": "actual"}, row.Credentials["model_mapping"])
	require.Len(t, f.store.records, 1)
}

// TestReloginStopsOnIdentityAndGrantChanges changes one observation at a
// time after admission. Only the original workspace and unchanged grant may
// reach submission, including jobs submitted by a scheduled probe.
func TestReloginStopsOnIdentityAndGrantChanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*reloginFixture)
		reason string
	}{
		{"missing", func(f *reloginFixture) { delete(f.store.records, 7) }, "RELOGIN_PROVIDER_NOT_FOUND"},
		{"platform", func(f *reloginFixture) { f.store.records[7].Platform = PlatformGrok }, "IDENTITY_MISMATCH"},
		{"type", func(f *reloginFixture) { f.store.records[7].Type = ProviderTypeAPIKey }, "IDENTITY_MISMATCH"},
		{"email", func(f *reloginFixture) { f.store.records[7].Credentials["email"] = "other@example.org" }, "RELOGIN_TARGET_CHANGED"},
		{"workspace", func(f *reloginFixture) { f.store.records[7].Credentials["chatgpt_account_id"] = "different" }, "RELOGIN_TARGET_CHANGED"},
		{"user", func(f *reloginFixture) { f.store.records[7].Credentials["chatgpt_user_id"] = "different" }, "RELOGIN_TARGET_CHANGED"},
		{"newer grant", func(f *reloginFixture) { f.store.records[7].Credentials["access_token"] = "newer" }, "SUPERSEDED"},
		{"archive", func(f *reloginFixture) { f.remote.account.WorkspaceID = "changed" }, "IDENTITY_MISMATCH"},
		{"archive moved", func(f *reloginFixture) { f.remote.account.ProviderID = new(int64(88)) }, "IDENTITY_MISMATCH"},
		{"busy", func(f *reloginFixture) { f.remote.account.LastOperation = &ReviveOperation{State: "running"} }, "ACCOUNT_BUSY"},
		{"scheduled", func(f *reloginFixture) { f.job.ExpectedCredentialVersion = "unrelated" }, "SUPERSEDED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReloginFixture(t)
			tc.change(f)
			_, err := f.run(t)
			require.ErrorContains(t, err, tc.reason)
			require.Zero(t, f.remote.submissions)
			require.Zero(t, f.store.recoveries)
		})
	}
}

// TestReloginLegacyStagesNeverRun constructs interrupted deletion and
// replacement checkpoints. None may reach discovery, submission or recovery,
// even when the remote service is absent during startup.
func TestReloginLegacyStagesNeverRun(t *testing.T) {
	for _, stage := range []string{"", "queued", "relogin_delete_pending", "relogin_wait_delete", "relogin_sync_pending", "relogin_wait_sync", "relogin_restore"} {
		t.Run("legacy_"+stage, func(t *testing.T) {
			service := &ReloginService{}
			job := operation.Job{
				ID: reloginTestJobID, ProviderID: 7, Stage: stage,
				Data: json.RawMessage(`{"account_id":"legacy","delete_attempted":true,"replacement_id":8}`),
			}
			_, err := service.Run(t.Context(), job, nil)
			require.ErrorContains(t, err, "RELOGIN_PROTOCOL_UPGRADE_REQUIRED")
		})
	}
}

// TestReloginRejectsWrongRemoteResults verifies terminal and conflicting
// remote observations. A failed login never reaches the same-row error
// cleanup, even when the remote service reports a valid operation ID.
func TestReloginRejectsWrongRemoteResults(t *testing.T) {
	for _, which := range []string{"failed", "needs_action", "cancelled", "unknown", "kind", "mode", "id", "provider", "account", "timeout"} {
		t.Run(which, func(t *testing.T) {
			f := newReloginFixture(t)
			_, err := f.run(t)
			require.Error(t, err)
			require.Equal(t, reloginPoll, f.job.Stage)
			switch which {
			case "kind":
				f.remote.op.Kind = "import"
			case "mode":
				f.remote.op.Mode = "create"
			case "id":
				f.remote.op.ID = reloginTestAccountID
			case "provider":
				f.remote.op.ProviderID = 8
			case "account":
				f.remote.op.AccountID = reloginTestOperationID
			case "timeout":
				state := f.state(t)
				state.Deadline = time.Now().Add(-time.Minute)
				f.save(t, f.job.Stage, state)
			default:
				f.remote.op.State = which
				f.remote.op.PublicError = "invalid_grant"
			}
			_, err = f.run(t)
			require.Error(t, err)
			if which == "failed" || which == "needs_action" || which == "cancelled" {
				require.ErrorContains(t, err, "invalid_grant")
			}
			require.Zero(t, f.store.recoveries)
			require.Equal(t, 1, f.remote.submissions)
			require.Equal(t, StatusError, f.store.records[7].Status)
		})
	}
}

// TestReloginReadbackRejectsMissingChangedAndSupersededProviders models
// changes after a callback. Remote success must never clear a different
// grant, a new 401 or another provider's error.
func TestReloginReadbackRejectsMissingChangedAndSupersededProviders(t *testing.T) {
	for _, field := range []string{"deleted", "workspace", "grant", "incident", "disabled"} {
		t.Run(field, func(t *testing.T) {
			f := newReloginFixture(t)
			_, err := f.run(t)
			require.Error(t, err)
			f.apply(t)
			row := f.store.records[7]
			switch field {
			case "deleted":
				delete(f.store.records, 7)
			case "workspace":
				row.Credentials["chatgpt_account_id"] = "unrelated"
			case "grant":
				row.Credentials["refresh_token"] = "newer"
			case "incident":
				row.ErrorMessage = "Upstream 401: another incident"
			case "disabled":
				row.Status = StatusDisabled
			}
			_, err = f.run(t)
			require.Error(t, err)
			require.NotEqual(t, StatusActive, row.Status)
			require.NotEmpty(t, row.ErrorMessage)
			require.Equal(t, 1, f.remote.submissions)
		})
	}
}

// newReloginFixture admits one provider with an independent workspace and
// a persistent 401. The worker receives the same private evidence a batch
// submission would persist after a successful preview.
func newReloginFixture(t *testing.T) *reloginFixture {
	t.Helper()
	row := &Record{
		ID: 7, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusError, Schedulable: true,
		ErrorMessage: "Token revoked (401): original", Credentials: map[string]any{
			"email": "acct@example.org", "chatgpt_account_id": "00000000-0000-4000-8000-000000000007", "chatgpt_user_id": "user-a",
			"access_token": "synthetic-original",
		},
	}
	f := &reloginFixture{
		store: &reloginStoreStub{records: map[int64]*Record{7: row}},
		remote: &reloginRemoteStub{
			account: ReviveAccount{
				ID: reloginTestAccountID, ProviderID: &row.ID, Email: row.GetCredential("email"),
				WorkspaceID: row.GetCredential("chatgpt_account_id"), ChatGPTUserID: "user-a", CredentialSaved: new(true),
			},
			op: ReviveOperation{
				ID: reloginTestOperationID, AccountID: reloginTestAccountID, Kind: "sync", Mode: ReloginMode,
				ProviderID: 7, StatusURL: "/api/v1/operations/" + reloginTestOperationID, State: "succeeded",
			},
		},
	}
	preview, err := (&ReloginService{providers: f.store, remote: f.remote}).Preview(t.Context(), 7)
	require.NoError(t, err)
	require.True(t, preview.Eligible, preview.Reason)
	f.job = operation.Job{ID: reloginTestJobID, ProviderID: 7, Kind: operation.Relogin, Data: preview.Checkpoint}
	return f
}

// run creates a fresh worker view on every claim. Only serialized
// checkpoints carry progress across calls, matching restart behavior without
// retaining private state on a long-lived service instance.
func (f *reloginFixture) run(t *testing.T) (operation.Result, error) {
	t.Helper()
	service := &ReloginService{providers: f.store, remote: f.remote, tokens: f.tokens}
	return service.Run(t.Context(), f.job, func(stage string, value any) error {
		state, ok := value.(ReloginCheckpoint)
		require.True(t, ok)
		f.save(t, stage, state)
		return nil
	})
}

// save serializes one worker transition and checks for accidental token disclosure.
func (f *reloginFixture) save(t *testing.T, stage string, state ReloginCheckpoint) {
	t.Helper()
	data, err := json.Marshal(state)
	require.NoError(t, err)
	require.False(t, strings.Contains(string(data), "synthetic-"), "private grant leaked into checkpoint")
	f.job.Data = data
	f.job.Stage = stage
}

// state decodes the private snapshot saved by the previous claim.
func (f *reloginFixture) state(t *testing.T) ReloginCheckpoint {
	t.Helper()
	var state ReloginCheckpoint
	require.NoError(t, json.Unmarshal(f.job.Data, &state))
	return state
}

// apply models a successful transaction publishing the rotated grant and
// receipt together. Tests choose whether that happens before acknowledgement,
// between polling attempts or immediately before verification.
func (f *reloginFixture) apply(t *testing.T) {
	t.Helper()
	state := f.state(t)
	row := f.store.records[f.job.ProviderID]
	row.Credentials["access_token"] = "synthetic-rotated"
	state.Receipt = &ReloginReceipt{Version: reloginCredentialVersion(row)}
	f.store.applied = state.Receipt.Version
	f.save(t, f.job.Stage, state)
}

// GetByID reads synthetic providers or returns an injected storage error.
func (s *reloginStoreStub) GetByID(_ context.Context, id int64) (*Record, error) {
	if s.readError != nil {
		return nil, s.readError
	}
	if current := s.records[id]; current != nil {
		return current, nil
	}
	return nil, ErrProviderNotFound
}

// ListShadowsByParent represents independent providers with no linked children.
func (s *reloginStoreStub) ListShadowsByParent(context.Context, int64) ([]*Record, error) {
	return nil, nil
}

// HasDuplicateReloginIdentity checks for another fully matching fixture membership.
func (s *reloginStoreStub) HasDuplicateReloginIdentity(_ context.Context, target ReviveAccountIdentity) (bool, error) {
	for id, row := range s.records {
		if id != target.ProviderID {
			candidate := reloginIdentity(row)
			candidate.ProviderID = target.ProviderID
			if candidate == target {
				return true, nil
			}
		}
	}
	return false, nil
}

// ReloginAppliedVersion reads a callback committed after the latest claim.
func (s *reloginStoreStub) ReloginAppliedVersion(context.Context, string, int64) (string, error) {
	return s.applied, nil
}

// RecoverRelogin applies only the recovery fields approved by the shared check.
func (s *reloginStoreStub) RecoverRelogin(_ context.Context, state ReloginCheckpoint) error {
	s.recoveries++
	row := s.records[state.ProviderID]
	clearError, clearCooldown, err := state.Recovery(row)
	if err != nil {
		return err
	}
	if clearError {
		row.Status = StatusActive
		row.ErrorMessage = ""
	}
	if clearCooldown {
		row.TempUnschedulableReason = ""
		row.TempUnschedulableUntil = nil
	}
	return nil
}

// Configured enables remote fixture calls without a service key.
func (s *reloginRemoteStub) Configured() bool { return true }

// FindAccount uses the supplied membership selector or the sole test archive.
func (s *reloginRemoteStub) FindAccount(_ context.Context, target ReviveAccountIdentity) (string, error) {
	if s.find != nil {
		return s.find(target)
	}
	return s.account.ID, nil
}

// GetAccount returns the indexed fixture or the single archive under test.
func (s *reloginRemoteStub) GetAccount(_ context.Context, id string) (ReviveAccount, error) {
	if s.accounts != nil {
		return s.accounts[id], nil
	}
	return s.account, nil
}

// Relogin counts requests and optionally interrupts the external acknowledgement.
func (s *reloginRemoteStub) Relogin(_ context.Context, id string, target ReviveAccountIdentity, key string) (ReviveOperation, error) {
	s.submissions++
	if s.submit != nil {
		return s.submit(id, target, key)
	}
	return s.op, nil
}

// GetOperation counts reads and rejects a different operation or status path.
func (s *reloginRemoteStub) GetOperation(_ context.Context, id, path string) (ReviveOperation, error) {
	s.polls++
	if id != reloginTestOperationID || path != "/api/v1/operations/"+id {
		return ReviveOperation{}, errors.New("unexpected operation target")
	}
	return s.op, nil
}

// TestReloginTargetChangeRepeatsReadOnlyChecks returns a binding conflict
// after the original preflight. A second read can explain the incident
// but must never submit another login or alter the stored target.
func TestReloginTargetChangeRepeatsReadOnlyChecks(t *testing.T) {
	f := newReloginFixture(t)
	checks := 0
	f.remote.find = func(identity ReviveAccountIdentity) (string, error) {
		checks++
		require.Equal(t, reloginIdentity(f.store.records[7]), identity)
		return reloginTestAccountID, nil
	}
	f.remote.submit = func(string, ReviveAccountIdentity, string) (ReviveOperation, error) {
		return ReviveOperation{}, ErrReloginTargetChanged
	}
	_, err := f.run(t)
	require.ErrorContains(t, err, "RELOGIN_TARGET_CHANGED")
	require.ErrorContains(t, err, "重新预检已通过")
	require.Equal(t, 2, checks)
	require.Equal(t, 1, f.remote.submissions)
	require.Zero(t, f.store.recoveries)
	require.EqualValues(t, 7, f.state(t).ProviderID)
}

// TestReloginReceiptRacingRetryClaim takes a worker snapshot immediately
// before the original callback commits. The retry must retrieve the same
// accepted operation instead of mistaking its own write for a later login.
func TestReloginReceiptRacingRetryClaim(t *testing.T) {
	f := newReloginFixture(t)
	f.remote.submit = func(string, ReviveAccountIdentity, string) (ReviveOperation, error) {
		return ReviveOperation{}, operation.RetryLater("lost response")
	}
	_, err := f.run(t)
	require.ErrorContains(t, err, "lost response")
	claim := f.job
	f.apply(t)
	f.remote.submit = nil
	f.job = claim
	_, err = f.run(t)
	require.ErrorContains(t, err, "等待")
	require.Equal(t, reloginPoll, f.job.Stage)
	require.Equal(t, 2, f.remote.submissions)
	require.Equal(t, "tokenrouter:"+claim.ID+":relogin", f.state(t).Key)
}

// TestReloginRetriesCacheFailureWithoutResubmission interrupts token eviction
// after a confirmed callback. Recovery must keep the 401 until the same
// verification stage can evict the stale grant without another remote call.
func TestReloginRetriesCacheFailureWithoutResubmission(t *testing.T) {
	f := newReloginFixture(t)
	cache := newOpenAITokenCacheStub()
	f.tokens = cache
	cache.deleteErr = errors.New("synthetic-private-error")
	_, err := f.run(t)
	require.ErrorContains(t, err, "等待")
	f.apply(t)
	_, err = f.run(t)
	require.ErrorContains(t, err, "缓存")
	require.False(t, strings.Contains(err.Error(), "synthetic-private-error"))
	require.Equal(t, reloginVerify, f.job.Stage)
	require.Zero(t, f.store.recoveries)
	require.Equal(t, StatusError, f.store.records[7].Status)
	cache.deleteErr = nil
	result, err := f.run(t)
	require.NoError(t, err)
	require.EqualValues(t, 7, result.ProviderID)
	require.Equal(t, 1, f.remote.submissions)
	require.Equal(t, 1, f.remote.polls)
	require.EqualValues(t, 2, cache.deleteCalled)
	require.Equal(t, 1, f.store.recoveries)
}

// TestReloginPreservesUnrelatedPauseAfterConcurrentRecovery simulates a
// separate recovery clearing the persistent error first. Only the original
// authentication cooldown can be released by the completed login.
func TestReloginPreservesUnrelatedPauseAfterConcurrentRecovery(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("pause_changed_%t", changed), func(t *testing.T) {
			f := newReloginFixture(t)
			row := f.store.records[7]
			row.TempUnschedulableUntil = new(time.Now().Add(time.Hour))
			row.TempUnschedulableReason = "OAuth 401: original"
			state := newReloginCheckpoint(row)
			state.AccountID = reloginTestAccountID
			f.save(t, "queued", state)
			_, err := f.run(t)
			require.ErrorContains(t, err, "等待")
			f.apply(t)
			row.Status = StatusActive
			row.ErrorMessage = ""
			if changed {
				row.TempUnschedulableReason = "quota pause"
			}
			result, err := f.run(t)
			require.NoError(t, err)
			require.Equal(t, row.ID, result.ProviderID)
			require.Equal(t, changed, row.TempUnschedulableUntil != nil)
			if changed {
				require.Equal(t, "quota pause", row.TempUnschedulableReason)
			} else {
				require.Empty(t, row.TempUnschedulableReason)
			}
		})
	}
}

// TestReloginHidesCallbackCredentials exercises diagnostics emitted by
// assertions and formatted logs. Neither the credential map nor the private
// callback key may appear in any representation.
func TestReloginHidesCallbackCredentials(t *testing.T) {
	f := newReloginFixture(t)
	row := f.store.records[7]
	values := CloneValues(row.Credentials)
	values["access_token"] = "private-fixture-access"
	values["refresh_token"] = "private-fixture-refresh"
	values["id_token"] = "private-fixture-identity"
	update, err := NewReloginCredentialUpdate(row, ManagedReauthorizationInput{Type: ProviderTypeOAuth, Credentials: values}, "private-fixture-key")
	require.NoError(t, err)
	text := fmt.Sprintf("%v %+v %#v", update, update, update)
	require.False(t, strings.Contains(text, "private-fixture"), "credential diagnostic exposed private fields")
	var output strings.Builder
	slog.New(slog.NewJSONHandler(&output, nil)).Info("received", "update", update)
	slog.New(slog.NewTextHandler(&output, nil)).Info("received", "update", update)
	require.False(t, strings.Contains(output.String(), "private-fixture"), "structured log exposed private fields")
}
