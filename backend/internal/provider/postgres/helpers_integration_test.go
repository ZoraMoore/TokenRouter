//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/ent"
	_ "github.com/TokenFlux/TokenRouter/ent/runtime"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
)

// Synthetic archive and operation IDs identify separate objects throughout
// the shared scheduled and manual PostgreSQL relogin fixtures.
const (
	fixtureArchiveID   = "0123456789abcdef0123456789abcdef"
	fixtureOperationID = "abcdabcdabcdabcdabcdabcdabcdabcd"
)

// reloginDatabase owns an isolated migrated database and local worker adapters.
type reloginDatabase struct {
	db      *sql.DB                        // isolated PostgreSQL pool
	store   *ProviderStore                 // locked provider writes
	ops     *OperationStore                // durable operation queue
	service *provider.ReloginService       // worker under test
	target  provider.ReviveAccountIdentity // original workspace binding
}

// newReloginDatabase creates two providers sharing an email but belonging
// to different workspaces. Each test owns the entire container, so committed
// transactions remain visible across simulated application restarts.
func newReloginDatabase(t *testing.T) *reloginDatabase {
	t.Helper()
	db := postgrescontainer.New(t)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	store := NewProviderStore(client, db, ProviderStoreOptions{})
	_, err := db.ExecContext(t.Context(), `INSERT INTO providers
		(id,name,platform,type,status,schedulable,error_message,credentials,extra)
		VALUES (61,'selected','openai','oauth','error',FALSE,'Upstream HTTP 401: expired',
			'{"email":"acct@example.org","chatgpt_account_id":"00000000-0000-4000-8000-000000000061","chatgpt_user_id":"user-a","access_token":"fixture-before","model_mapping":{"keep":"model"}}',
			'{"quota_used":17.5,"quota_limit":40}'),
		(62,'other','openai','oauth','active',TRUE,'',
			'{"email":"acct@example.org","chatgpt_account_id":"00000000-0000-4000-8000-000000000062","chatgpt_user_id":"user-a"}','{}')`)
	require.NoError(t, err)
	f := &reloginDatabase{
		db: db, store: store, ops: NewOperationStore(db),
		target: provider.ReviveAccountIdentity{
			ProviderID: 61, Email: "acct@example.org",
			WorkspaceID: "00000000-0000-4000-8000-000000000061", ChatGPTUserID: "user-a",
		},
	}
	f.service = provider.NewReloginService(provider.NewAdmin(store, provider.AdminOptions{}), f, nil)
	return f
}

// Configured allows synthetic remote calls without any real service credentials.
func (f *reloginDatabase) Configured() bool { return true }

// FindAccount rejects any attempt to select the other workspace fixture.
func (f *reloginDatabase) FindAccount(_ context.Context, target provider.ReviveAccountIdentity) (string, error) {
	if target != f.target {
		return "", operation.Failure("unexpected archive target")
	}
	return fixtureArchiveID, nil
}

// GetAccount returns the original membership for the simulated archive.
func (f *reloginDatabase) GetAccount(_ context.Context, id string) (provider.ReviveAccount, error) {
	return provider.ReviveAccount{
		ID: id, ProviderID: &f.target.ProviderID, Email: f.target.Email,
		WorkspaceID: f.target.WorkspaceID, ChatGPTUserID: f.target.ChatGPTUserID,
	}, nil
}

// Relogin accepts the selected provider and defers credential application to the test.
func (f *reloginDatabase) Relogin(_ context.Context, archive string, target provider.ReviveAccountIdentity, _ string) (provider.ReviveOperation, error) {
	return provider.ReviveOperation{
		ID: fixtureOperationID, AccountID: archive, ProviderID: target.ProviderID,
		StatusURL: "/api/v1/operations/" + fixtureOperationID, Mode: provider.ReloginMode,
	}, nil
}

// GetOperation acknowledges the credential update submitted by the fixture.
func (f *reloginDatabase) GetOperation(_ context.Context, id, _ string) (provider.ReviveOperation, error) {
	return provider.ReviveOperation{
		ID: id, AccountID: fixtureArchiveID, ProviderID: f.target.ProviderID,
		Kind: "sync", State: "succeeded", Mode: provider.ReloginMode,
	}, nil
}

// admission captures a real preview checkpoint for the selected provider.
func (f *reloginDatabase) admission(t *testing.T) provider.ReloginCheckpoint {
	t.Helper()
	item, err := f.service.Preview(t.Context(), f.target.ProviderID)
	require.NoError(t, err)
	require.True(t, item.Eligible, item.Reason)
	var state provider.ReloginCheckpoint
	require.NoError(t, json.Unmarshal(item.Checkpoint, &state))
	return state
}

// callback builds a synthetic OAuth patch from a fresh provider observation.
// Callers may change the row before invoking storage to exercise the same
// conditional write used by a delayed callback.
func (f *reloginDatabase) callback(t *testing.T, value, key string) provider.ReloginCredentialUpdate {
	t.Helper()
	row, err := f.store.GetByID(t.Context(), f.target.ProviderID)
	require.NoError(t, err)
	update, err := provider.NewReloginCredentialUpdate(row, provider.ManagedReauthorizationInput{
		Type: provider.ProviderTypeOAuth, Credentials: map[string]any{
			"email": f.target.Email, "chatgpt_account_id": f.target.WorkspaceID, "chatgpt_user_id": f.target.ChatGPTUserID,
			"access_token": value, "expires_at": 2000000000,
		},
	}, key)
	require.NoError(t, err)
	return update
}

// run executes one durable worker claim and persists every coordinated
// checkpoint through the actual PostgreSQL store. The caller controls
// interruption, resumption and the terminal result saved for the job.
func (f *reloginDatabase) run(t *testing.T, job operation.Job) (operation.Result, error) {
	t.Helper()
	return f.service.Run(t.Context(), job, func(stage string, state any) error {
		raw, err := json.Marshal(state)
		if err != nil {
			return err
		}
		return f.ops.SaveCheckpoint(t.Context(), job.ID, stage, raw)
	})
}
