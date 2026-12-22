package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
)

const reloginTestAccountID = "a123456789abcdef0123456789abcdef"

// reloginStoreStub holds synthetic provider records for identity and restoration tests.
type reloginStoreStub struct {
	records map[int64]*Record
}

// reloginRemoteStub serves synthetic archive identities and queued external operations.
type reloginRemoteStub struct {
	find     func(ReviveAccountIdentity) (string, error) // selected archive lookup callback
	accounts map[string]ReviveAccount                    // workspace archive detail fixtures
	account  ReviveAccount
	state    string
	delete   func(string) (string, error)
	sync     func(string) (string, error)
}

// TestReloginPreviewRejectsWorkspaceOrUserMismatch supplies an archive that
// retains the selected email and provider binding. Preview must reject a
// different workspace or ChatGPT user before any external mutation.
func TestReloginPreviewRejectsWorkspaceOrUserMismatch(t *testing.T) {
	for _, field := range []string{"workspace_id", "chatgpt_user_id"} {
		t.Run(field, func(t *testing.T) {
			old := &Record{ID: 7, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusError,
				ErrorMessage: "Token revoked (401)", Credentials: map[string]any{
					"email": "acct@example.org", "chatgpt_account_id": "workspace-a", "chatgpt_user_id": "user-a",
				}}
			payload := map[string]any{"id": reloginTestAccountID, "email": "acct@example.org", "provider_id": old.ID,
				"pool_state": "present", "credentials_saved": true, "workspace_id": "workspace-a", "chatgpt_user_id": "user-a"}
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

// TestReloginReplacementAllowsOtherWorkspaces creates twelve workspaces for
// one email and selects one replacement. Other workspace records must leave
// that replacement's identity and uniqueness decision unchanged.
func TestReloginReplacementAllowsOtherWorkspaces(t *testing.T) {
	store := &reloginStoreStub{records: map[int64]*Record{}}
	for i := int64(1); i <= 12; i++ {
		store.records[i] = &Record{ID: i, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusActive,
			Credentials: map[string]any{"email": "acct@example.org", "chatgpt_account_id": fmt.Sprintf("workspace-%d", i), "chatgpt_user_id": "user-a"}}
	}
	service := &ReloginService{providers: store}
	state := reloginState{Email: "acct@example.org", ChatGPTAccountID: "workspace-7", ChatGPTUserID: "user-a"}

	replacement, err := service.loadReloginReplacement(t.Context(), state, 7)

	require.NoError(t, err)
	require.Equal(t, int64(7), replacement.ID)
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
		store.records[i] = &Record{ID: i, Name: fmt.Sprintf("workspace %d", i), Platform: PlatformOpenAI, Type: ProviderTypeOAuth,
			Status: StatusError, ErrorMessage: "Token revoked (401)",
			Credentials: map[string]any{"email": "acct@example.org", "chatgpt_account_id": workspace, "chatgpt_user_id": "user-a"}}
		remote.accounts[archiveID] = ReviveAccount{ID: archiveID, Email: "acct@example.org", ProviderID: &i,
			WorkspaceID: workspace, ChatGPTUserID: "user-a", CredentialSaved: true, PoolState: "present"}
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

// TestReloginRejectsDuplicateAndChangedWorkspaceBindings creates two records
// with one complete membership identity and then changes the selected identity.
// Both cases must return an explicit error while distinct workspaces remain independent.
func TestReloginRejectsDuplicateAndChangedWorkspaceBindings(t *testing.T) {
	selected := &Record{ID: 7, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusActive,
		Credentials: map[string]any{"email": "acct@example.org", "chatgpt_account_id": "workspace-a", "chatgpt_user_id": "user-a"}}
	duplicate := CloneRecord(selected)
	duplicate.ID = 8
	store := &reloginStoreStub{records: map[int64]*Record{7: selected, 8: duplicate}}
	service := &ReloginService{providers: store}
	state := reloginState{Email: "acct@example.org", ChatGPTAccountID: "workspace-a", ChatGPTUserID: "user-a"}
	_, err := service.loadReloginReplacement(t.Context(), state, selected.ID)
	require.ErrorContains(t, err, "多个完全相同")
	delete(store.records, duplicate.ID)
	selected.Credentials["chatgpt_user_id"] = "user-b"
	_, err = service.loadReloginReplacement(t.Context(), state, selected.ID)
	require.ErrorContains(t, err, "身份不一致")
	selected.Credentials["chatgpt_user_id"] = "user-a"
	selected.Credentials["chatgpt_account_id"] = "workspace-a-truncated"
	_, err = service.loadReloginReplacement(t.Context(), state, selected.ID)
	require.ErrorContains(t, err, "身份不一致")
}

// TestReloginPreviewRejectsDuplicateBinding checks an already duplicated
// membership before archive discovery. Preview must identify the ambiguity
// without selecting an arbitrary record or starting an external operation.
func TestReloginPreviewRejectsDuplicateBinding(t *testing.T) {
	old := &Record{ID: 7, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusError,
		ErrorMessage: "Token revoked (401)", Credentials: map[string]any{
			"email": "acct@example.org", "chatgpt_account_id": "workspace-a", "chatgpt_user_id": "user-a"}}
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

// TestReloginCheckpointRejectsArchiveIdentityChange changes archive identity
// after preflight has stored a checkpoint. The resumed operation must fail
// before submitting its pending pool deletion for the changed archive.
func TestReloginCheckpointRejectsArchiveIdentityChange(t *testing.T) {
	for _, field := range []string{"workspace", "user"} {
		t.Run(field, func(t *testing.T) {
			old := &Record{ID: 7, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusError,
				ErrorMessage: "Token revoked (401)", Credentials: map[string]any{
					"email": "acct@example.org", "chatgpt_account_id": "workspace-a", "chatgpt_user_id": "user-a"}}
			remote := &reloginRemoteStub{account: ReviveAccount{ID: reloginTestAccountID, Email: "acct@example.org",
				WorkspaceID: "workspace-a", ChatGPTUserID: "user-a", ProviderID: &old.ID, PoolState: "present", CredentialSaved: true},
				delete: func(string) (string, error) { t.Fatal("changed archive reached deletion"); return "", nil }}
			service := &ReloginService{providers: &reloginStoreStub{records: map[int64]*Record{old.ID: old}}, remote: remote}
			_, err := service.Run(t.Context(), operation.Job{ID: reloginTestAccountID, ProviderID: old.ID}, func(string, any) error {
				if field == "workspace" {
					remote.account.WorkspaceID = "workspace-b"
				} else {
					remote.account.ChatGPTUserID = "user-b"
				}
				return nil
			})
			require.ErrorContains(t, err, "身份不一致")
		})
	}
}

// TestReloginProxyCaptureAndLegacyCheckpoint verifies copied proxy settings and
// a checkpoint created before proxy capture existed. New snapshots detect proxy
// edits, while legacy restoration retains the replacement's selected proxy.
func TestReloginProxyCaptureAndLegacyCheckpoint(t *testing.T) {
	proxyID := int64(11)
	replacement := &Record{ID: 82, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusActive,
		ProxyID: &proxyID, Concurrency: 2, Credentials: map[string]any{
			"email": "acct@example.org", "chatgpt_account_id": "workspace-a", "chatgpt_user_id": "user-a"}}
	captured := reloginSettingsOf(replacement)
	require.True(t, captured.ProxyCaptured)
	require.NotSame(t, replacement.ProxyID, captured.ProxyID)
	require.True(t, captured.Matches(replacement))
	*captured.ProxyID = 12
	require.False(t, captured.Matches(replacement))
	require.Equal(t, int64(11), *replacement.ProxyID)
	store := &reloginStoreStub{records: map[int64]*Record{replacement.ID: replacement}}
	remote := &reloginRemoteStub{account: ReviveAccount{ID: reloginTestAccountID, Email: "acct@example.org",
		WorkspaceID: "workspace-a", ChatGPTUserID: "user-a", ProviderID: &replacement.ID, PoolState: "present", CredentialSaved: true}}
	service := &ReloginService{providers: store, remote: remote}
	state := reloginState{Email: "acct@example.org", AccountID: reloginTestAccountID, ChatGPTAccountID: "workspace-a", ChatGPTUserID: "user-a",
		ReplacementID: replacement.ID, ReplacementSettings: reloginSettingsOf(replacement), Settings: ReloginSettings{Concurrency: 8}}

	err := service.restoreRelogin(t.Context(), state, false)

	require.NoError(t, err)
	require.Equal(t, int64(11), *replacement.ProxyID)
	require.Equal(t, 8, replacement.Concurrency)
	state.ReplacementSettings = reloginSettingsOf(replacement)
	state.Settings = reloginSettingsOf(replacement)
	state.Settings.ProxyID = nil

	err = service.restoreRelogin(t.Context(), state, false)

	require.NoError(t, err)
	require.Nil(t, replacement.ProxyID)
}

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

// TestReloginCheckpointsWritesAndRestoresWithoutEnablingPausedProvider resumes
// synthetic delete and sync checkpoints after a lost response. It verifies
// original groups, scheduling settings, and proxy selection reach the replacement.
func TestReloginCheckpointsWritesAndRestoresWithoutEnablingPausedProvider(t *testing.T) {
	ctx := context.Background()
	until := time.Now().Add(-time.Hour).Truncate(time.Second)
	proxyID, replacementProxyID := int64(11), int64(12)
	old := &Record{
		ID: 7, Name: "archived", Platform: PlatformOpenAI, Type: ProviderTypeOAuth,
		Status: StatusError, ErrorMessage: "Token revoked (401): expired grant",
		Credentials: map[string]any{"email": "acct@example.org", "access_token": "prior-secret", "chatgpt_account_id": "workspace", "chatgpt_user_id": "user"},
		GroupIDs:    []int64{14, 21}, Concurrency: 8, Priority: 1, ProxyID: &proxyID, ExpiresAt: &until, AutoPauseOnExpired: true,
	}
	store := &reloginStoreStub{records: map[int64]*Record{7: old}}
	external := &reloginRemoteStub{
		account: ReviveAccount{ID: reloginTestAccountID, Email: "ACCT@example.org", WorkspaceID: "workspace", ChatGPTUserID: "user", CredentialSaved: true, PoolState: "present", ProviderID: &old.ID},
	}
	svc := &ReloginService{providers: store, remote: external}
	preview, err := svc.Preview(ctx, 7)
	require.NoError(t, err)
	require.True(t, preview.Eligible)
	job := operation.Job{ID: "a123456789abcdef0123456789abcdef", ProviderID: 7}
	checkpoint := func(stage string, data any) error {
		job.Stage = stage
		job.Data, err = json.Marshal(data)
		require.NoError(t, err)
		require.NotContains(t, string(job.Data), "prior-secret")
		return nil
	}

	var deleteKey string
	external.delete = func(key string) (string, error) {
		require.Equal(t, reloginDeletePending, job.Stage)
		require.Contains(t, string(job.Data), key)
		if deleteKey == "" {
			deleteKey = key
			return "", operation.RetryLater("response lost")
		}
		require.Equal(t, deleteKey, key)
		return "d123456789abcdef0123456789abcdef", nil
	}
	external.sync = func(key string) (string, error) {
		require.Equal(t, reloginSyncPending, job.Stage)
		require.Contains(t, string(job.Data), key)
		require.NotEqual(t, deleteKey, key)
		return "b123456789abcdef0123456789abcdef", nil
	}

	_, err = svc.Run(ctx, job, checkpoint)
	require.Error(t, err)
	require.Equal(t, reloginDeletePending, job.Stage)

	// 删除已生效时，响应丢失的重试仍使用同一个幂等键取回操作 ID。
	external.account.ProviderID = nil
	external.account.PoolState = "removed"
	delete(store.records, old.ID)
	_, err = svc.Run(ctx, job, checkpoint)
	require.Error(t, err)
	require.Equal(t, reloginWaitDelete, job.Stage)

	external.state = "running"
	_, err = svc.Run(ctx, job, checkpoint)
	require.Error(t, err)
	require.Equal(t, reloginWaitDelete, job.Stage)

	external.state = "succeeded"
	_, err = svc.Run(ctx, job, checkpoint)
	require.Error(t, err)
	require.Equal(t, reloginWaitSync, job.Stage)

	replacement := &Record{
		ID: 82, Name: "imported", Platform: PlatformOpenAI, Type: ProviderTypeOAuth,
		Status: StatusActive, Schedulable: true, Concurrency: 2, ProxyID: &replacementProxyID,
		Credentials: map[string]any{"email": "acct@example.org", "access_token": "new-secret", "chatgpt_account_id": "workspace", "chatgpt_user_id": "user"},
	}
	store.records[replacement.ID] = replacement
	external.account.ProviderID = &replacement.ID
	external.account.PoolState = "present"
	result, err := svc.Run(ctx, job, checkpoint)
	require.NoError(t, err)
	require.Equal(t, replacement.ID, result.ProviderID)
	require.True(t, reloginSettingsOf(old).Matches(store.records[replacement.ID]))
	require.Equal(t, &proxyID, store.records[replacement.ID].ProxyID)
	require.Equal(t, "new-secret", store.records[replacement.ID].GetCredential("access_token"))
}

func TestReloginRefusesDeletionAfterBindingChanges(t *testing.T) {
	old := &Record{ID: 7, Name: "old", Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusError, ErrorMessage: "Token revoked (401)", Credentials: map[string]any{"email": "acct@example.org", "chatgpt_account_id": "workspace", "chatgpt_user_id": "user"}}
	external := &reloginRemoteStub{account: ReviveAccount{ID: reloginTestAccountID, Email: "acct@example.org", WorkspaceID: "workspace", ChatGPTUserID: "user", CredentialSaved: true, PoolState: "present", ProviderID: &old.ID}}
	store := &reloginStoreStub{records: map[int64]*Record{old.ID: old}}
	svc := &ReloginService{providers: store, remote: external}
	job := operation.Job{ID: "a123456789abcdef0123456789abcdef", ProviderID: old.ID}
	_, err := svc.Run(context.Background(), job, func(stage string, data any) error {
		id := int64(80)
		external.account.ProviderID = &id
		return nil
	})
	require.ErrorContains(t, err, "绑定")
}

func TestScheduledReloginKeepsReplacementPaused(t *testing.T) {
	replacement := &Record{
		ID: 82, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusActive, Concurrency: 2,
		Credentials: map[string]any{"email": "acct@example.org", "chatgpt_account_id": "workspace", "chatgpt_user_id": "user"},
	}
	store := &reloginStoreStub{records: map[int64]*Record{82: replacement}}
	remote := &reloginRemoteStub{account: ReviveAccount{
		ID: reloginTestAccountID, Email: "acct@example.org", WorkspaceID: "workspace", ChatGPTUserID: "user", CredentialSaved: true, PoolState: "present", ProviderID: &replacement.ID,
	}}
	state, err := json.Marshal(reloginState{
		Email: "acct@example.org", AccountID: reloginTestAccountID, ChatGPTAccountID: "workspace", ChatGPTUserID: "user", ReplacementID: 82,
		Settings:            ReloginSettings{Schedulable: true, Concurrency: 8},
		ReplacementSettings: reloginSettingsOf(replacement),
	})
	require.NoError(t, err)
	job := operation.Job{ProviderID: 7, ExpectedCredentialVersion: "observed", Stage: reloginRestore, Data: state}
	service := &ReloginService{providers: store, remote: remote}
	_, err = service.Run(t.Context(), job, func(string, any) error { return nil })
	require.NoError(t, err)
	require.False(t, replacement.Schedulable)
	require.Equal(t, 8, replacement.Concurrency)
}

// TestScheduledReloginStartsWith401SchedulingOff 检查确认 401 的停调账号可以提交重登。
func TestScheduledReloginStartsWith401SchedulingOff(t *testing.T) {
	old := &Record{
		ID: 7, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusError,
		ErrorMessage: "Token revoked (401)", Credentials: map[string]any{"email": "acct@example.org", "chatgpt_account_id": "workspace", "chatgpt_user_id": "user"},
	}
	remote := &reloginRemoteStub{
		account: ReviveAccount{
			ID: reloginTestAccountID, Email: "acct@example.org", WorkspaceID: "workspace", ChatGPTUserID: "user", CredentialSaved: true, PoolState: "present", ProviderID: &old.ID,
		},
		delete: func(key string) (string, error) {
			require.NotEmpty(t, key)
			return "d123456789abcdef0123456789abcdef", nil
		},
	}
	service := &ReloginService{providers: &reloginStoreStub{records: map[int64]*Record{7: old}}, remote: remote}
	job := operation.Job{ID: reloginTestAccountID, ProviderID: old.ID, ExpectedCredentialVersion: RefreshCredentialIdentity(old)}
	var stage string
	_, err := service.Run(t.Context(), job, func(name string, data any) error {
		stage = name
		state, ok := data.(reloginState)
		require.True(t, ok)
		require.False(t, state.Settings.Schedulable)
		return nil
	})
	require.ErrorContains(t, err, "等待 ReviveToken 完成号池绑定移除")
	require.Equal(t, reloginWaitDelete, stage)
}

func TestScheduledReloginDeclinesWhenObservedCredentialsChanged(t *testing.T) {
	old := &Record{
		ID: 7, Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Status: StatusError,
		ErrorMessage: "Token revoked (401)", Schedulable: true,
		Credentials: map[string]any{"email": "acct@example.org", "chatgpt_account_id": "workspace", "chatgpt_user_id": "user"},
	}
	remote := &reloginRemoteStub{account: ReviveAccount{
		ID: reloginTestAccountID, Email: "acct@example.org", WorkspaceID: "workspace", ChatGPTUserID: "user", CredentialSaved: true, PoolState: "present", ProviderID: &old.ID,
	}}
	service := &ReloginService{providers: &reloginStoreStub{records: map[int64]*Record{7: old}}, remote: remote}
	_, err := service.Run(t.Context(), operation.Job{ProviderID: 7, ExpectedCredentialVersion: "old-credentials"},
		func(string, any) error {
			t.Fatal("凭据变化后开始了重登")
			return nil
		})
	require.ErrorContains(t, err, "凭据已改变")
}

func (s *reloginStoreStub) GetByID(_ context.Context, id int64) (*Record, error) {
	if record := s.records[id]; record != nil {
		return CloneRecord(record), nil
	}
	return nil, ErrProviderNotFound
}

func (s *reloginStoreStub) ListShadowsByParent(context.Context, int64) ([]*Record, error) {
	return nil, nil
}

func (s *reloginStoreStub) FindReloginProviders(_ context.Context, email string) ([]Record, error) {
	found := []Record{}
	for _, record := range s.records {
		if reloginEmail(record) == email {
			found = append(found, *CloneRecord(record))
		}
	}
	return found, nil
}

func (s *reloginStoreStub) ValidateGroupIDs(context.Context, []int64) error { return nil }

// RestoreReloginSettings applies desired fields after checking the synthetic
// record's credential and settings snapshots. Proxy writes require an explicit
// capture marker so fixtures can also exercise legacy checkpoint behavior.
func (s *reloginStoreStub) RestoreReloginSettings(_ context.Context, id int64, email, credentialVersion string, expected, desired ReloginSettings) (bool, error) {
	r := s.records[id]
	if reloginEmail(r) != email || RefreshCredentialIdentity(r) != credentialVersion || !expected.Matches(r) {
		return false, errors.New("configuration changed")
	}
	r.GroupIDs = desired.GroupIDs
	r.Concurrency = desired.Concurrency
	r.Priority = desired.Priority
	r.LoadFactor = desired.LoadFactor
	if desired.ProxyCaptured {
		r.ProxyID = clonePointer(desired.ProxyID)
	}
	r.ExpiresAt = desired.ExpiresAt
	r.AutoPauseOnExpired = desired.AutoPauseOnExpired
	r.Schedulable = desired.Schedulable
	return true, nil
}

func (s *reloginRemoteStub) Configured() bool { return true }

// FindAccount delegates complete identity lookup to an optional fixture
// callback. Fixtures without that callback return their single configured
// archive, allowing detail verification to exercise conflicting identity cases.
func (s *reloginRemoteStub) FindAccount(_ context.Context, identity ReviveAccountIdentity) (string, error) {
	if s.find != nil {
		return s.find(identity)
	}
	return s.account.ID, nil
}

// GetAccount reads an archive by ID when the fixture configures multiple
// workspaces. A single-archive fixture returns its configured archive so tests
// can change that identity between preflight and resumed execution.
func (s *reloginRemoteStub) GetAccount(_ context.Context, id string) (ReviveAccount, error) {
	if s.accounts != nil {
		return s.accounts[id], nil
	}
	return s.account, nil
}

func (s *reloginRemoteStub) DeletePoolAccount(_ context.Context, _ string, key string) (string, error) {
	return s.delete(key)
}

func (s *reloginRemoteStub) SyncAccount(_ context.Context, _ string, key string) (string, error) {
	return s.sync(key)
}

func (s *reloginRemoteStub) GetOperation(_ context.Context, id string) (ReviveOperation, error) {
	return ReviveOperation{ID: id, State: s.state, AccountID: s.account.ID}, nil
}
