//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/pagination"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/usage"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// usage_log_repo_query_integration_test.go checks request lookup precedence and
// indexed access with isolated PostgreSQL fixtures. Exact local request identity
// takes precedence over an unrelated upstream alias with the same text. Other
// transactional scenarios verify response-model migration defaults, historical
// deleted-user hydration, and requested display-model ordering.

// TestUsageRequestIDConditionUsesIndexes creates sparse indexed records with a
// conflicting upstream alias and legacy null ID after warming public-table plans.
// It checks selected IDs and rejects usage_logs sequential-scan nodes in outer
// EXPLAIN plans, even when a reused connection previously queried public records.
func TestUsageRequestIDConditionUsesIndexes(t *testing.T) {
	ctx := t.Context()
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	// Roll back the temporary lookup fixture on every test exit, removing its
	// copied tables and data even when a result or plan assertion fails.
	defer func() { _ = tx.Rollback() }()
	// Establish the temporary namespace before warming the function's public-table
	// plans, reproducing a pooled connection whose earlier tests already used temp tables.
	_, err = tx.ExecContext(ctx,
		"CREATE TEMP TABLE request_lookup_plan_warmup (id integer) ON COMMIT DROP",
	)
	require.NoError(t, err)
	warmRequestID := uuid.NewString()
	_, err = tx.ExecContext(ctx, `
INSERT INTO public.request_records(request_id,started_at,updated_at,revision,record)
VALUES($1::text,now(),now(),1,jsonb_build_object('request_id',$1::text))`, warmRequestID)
	require.NoError(t, err)
	var warmMatches int
	err = tx.QueryRowContext(ctx,
		"SELECT count(*) FROM request_lookup_ids($1)", warmRequestID,
	).Scan(&warmMatches)
	require.NoError(t, err)
	require.Equal(t, 1, warmMatches)
	// Copy production index shapes into temporary tables before sparse fixture
	// insertion, isolating lookup candidates while retaining the access paths being
	// checked.
	_, err = tx.ExecContext(ctx, `
CREATE TEMP TABLE usage_logs (LIKE public.usage_logs INCLUDING ALL) ON COMMIT DROP;
CREATE TEMP TABLE request_records (LIKE public.request_records INCLUDING ALL) ON COMMIT DROP;
CREATE TEMP TABLE ops_error_logs (LIKE public.ops_error_logs INCLUDING ALL) ON COMMIT DROP;
CREATE TEMP TABLE ops_system_logs (LIKE public.ops_system_logs INCLUDING ALL) ON COMMIT DROP;
INSERT INTO usage_logs(user_id,billing_user_id,api_key_id,provider_id,request_id,upstream_request_id,model)
SELECT 1,1,1,1,'request-'||g,'upstream-'||g,'model' FROM generate_series(1,20000) g;
UPDATE usage_logs SET upstream_request_id='request-1' WHERE request_id='request-2';
INSERT INTO usage_logs(user_id,billing_user_id,api_key_id,provider_id,request_id,upstream_request_id,model)
VALUES(1,1,1,1,NULL,'legacy-upstream','model');
INSERT INTO request_records(request_id,started_at,updated_at,revision,record)
VALUES('request-1',now(),now(),1,'{"request_id":"request-1","state":"completed"}');
ANALYZE usage_logs;
ANALYZE request_records;
ANALYZE ops_error_logs;
ANALYZE ops_system_logs;`)
	require.NoError(t, err)
	// Changing the effective search path invalidates cached public-table plans so
	// every statement in request_lookup_ids resolves this transaction's temporary fixtures.
	_, err = tx.ExecContext(ctx, "SET LOCAL search_path TO pg_temp, public")
	require.NoError(t, err)
	for _, test := range []struct {
		search string // local or external lookup text
		want   string // expected sole decoded request
	}{
		{"request-1", "request-1"},
		{"upstream-3", "request-3"},
		{"legacy-upstream", "legacy"},
		{"missing", ""},
	} {
		t.Run(test.search, func(t *testing.T) {
			query := "SELECT COALESCE(ul.request_id,'legacy') FROM usage_logs ul WHERE ul.api_key_id=$1 AND " + usageRequestIDCondition("ul.", 2)
			rows, err := tx.QueryContext(ctx, query, 1, test.search)
			require.NoError(t, err)
			var got []string
			for rows.Next() {
				var id string
				require.NoError(t, rows.Scan(&id))
				got = append(got, id)
			}
			require.NoError(t, rows.Err())
			// Finish and release selected rows before EXPLAIN reuses this
			// transaction; a cleanup error fails the same lookup case rather
			// than passing its result.
			require.NoError(t, rows.Close())
			if test.want == "" {
				require.Empty(t, got)
			} else {
				require.Equal(t, []string{test.want}, got)
			}
			var raw []byte
			require.NoError(t, tx.QueryRowContext(ctx, "EXPLAIN (ANALYZE, FORMAT JSON) "+query, 1, test.search).Scan(&raw))
			// planNode represents one recursive PostgreSQL EXPLAIN node for
			// usage access checks.
			type planNode struct {
				Type     string     `json:"Node Type"`     // PostgreSQL access node kind
				Relation string     `json:"Relation Name"` // accessed database relation name
				Plans    []planNode `json:"Plans"`         // recursively nested query nodes
			}
			var plans []struct {
				Plan planNode `json:"Plan"` // root analyzed query plan
			}
			require.NoError(t, json.Unmarshal(raw, &plans))
			seen := false
			var inspect func(planNode)
			inspect = func(node planNode) {
				if node.Relation == "usage_logs" {
					seen = true
					require.NotEqual(t, "Seq Scan", node.Type, "%s", raw)
				}
				for _, child := range node.Plans {
					inspect(child)
				}
			}
			inspect(plans[0].Plan)
			require.True(t, seen)
		})
	}
}

// TestResponseModelMigrationPreservesHistory removes the diagnostic columns from
// an existing transactional fixture, then reruns their migration twice. It
// checks historical rows read both response-model fields as nil.
func (s *UsageLogRepoSuite) TestResponseModelMigrationPreservesHistory() {
	user := mustCreateUser(s.T(), s.client, &identity.User{Email: "response-history@test.local"})
	key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "response-history", Name: "history"})
	upstream := mustCreateProvider(s.T(), s.client, &providercore.Record{Name: "response-history"})
	log := s.createUsageLog(user, key, upstream, 1, 1, 0, time.Now())
	_, err := s.tx.ExecContext(s.ctx, "ALTER TABLE usage_logs DROP COLUMN upstream_response_model, DROP COLUMN upstream_model_mismatch")
	s.Require().NoError(err)
	migration, err := migrations.FS.ReadFile("286_usage_upstream_response_model.sql")
	s.Require().NoError(err)
	for range 2 {
		_, err = s.tx.ExecContext(s.ctx, string(migration))
		s.Require().NoError(err)
	}
	loaded, err := s.repo.GetByID(s.ctx, log.ID)
	s.Require().NoError(err)
	s.Nil(loaded.UpstreamResponseModel)
	s.Nil(loaded.UpstreamModelMismatch)
}

// TestUsageLog_ListWithFilters_ResolvesSoftDeletedUser records active and
// later-deleted users in one transaction. It checks historical email/deletion
// metadata remains hydrated and the active user's deletion time stays nil.
func TestUsageLog_ListWithFilters_ResolvesSoftDeletedUser(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := NewUsageLogRepositoryWithSQL(client, tx, timezone.NewCalendar(time.Local))

	// Create one log for an active user and one for a user to be soft-deleted.
	active := mustCreateUser(t, client, &identity.User{Email: "active-listfilter@test.com"})
	deleted := mustCreateUser(t, client, &identity.User{Email: "deleted-listfilter@test.com"})
	apiKey := mustCreateApiKey(t, client, &apikey.APIKey{UserID: deleted.ID, Key: "sk-del-1", Name: "k"})
	apiKey2 := mustCreateApiKey(t, client, &apikey.APIKey{UserID: active.ID, Key: "sk-act-1", Name: "k"})
	provider := mustCreateProvider(t, client, &providercore.Record{Name: "acc-listfilter"})

	now := time.Now().UTC()
	for _, u := range []struct {
		uid int64 // fixture acting user identifier
		kid int64 // fixture caller key identifier
	}{{deleted.ID, apiKey.ID}, {active.ID, apiKey2.ID}} {
		_, err := repo.Create(ctx, &usage.UsageLog{
			UserID: u.uid, APIKeyID: u.kid, ProviderID: provider.ID,
			Model: "claude-3", InputTokens: 1, OutputTokens: 1,
			TotalCost: 0.1, ActualCost: 0.1, CreatedAt: now,
		})
		require.NoError(t, err)
	}

	// Deleting the identity marks its deletion time through the soft-delete hook;
	// retained usage must still resolve that historical identity in the listing.
	require.NoError(t, client.User.DeleteOneID(deleted.ID).Exec(ctx))

	logs, _, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 50},
		usage.UsageLogFilters{ExactTotal: true})
	require.NoError(t, err)

	byUser := map[int64]usage.UsageLog{}
	for _, l := range logs {
		byUser[l.UserID] = l
	}

	// Historical identity hydration bypasses the user deletion filter, exposing
	// stored email and deletion time for the already selected usage record.
	delLog, ok := byUser[deleted.ID]
	require.True(t, ok, "deleted user's usage log must still be listed")
	require.NotNil(t, delLog.User, "deleted user identity must resolve")
	require.Equal(t, "deleted-listfilter@test.com", delLog.User.Email)
	require.NotNil(t, delLog.User.DeletedAt, "DeletedAt must be set for soft-deleted user")

	// The neighboring active identity was never deleted; its hydrated view must
	// keep the absence marker distinct from the historical deleted user.
	actLog := byUser[active.ID]
	require.NotNil(t, actLog.User)
	require.Nil(t, actLog.User.DeletedAt)
}

// TestListWithFilters_SortByModelAsc records display models in reverse
// alphabetical order with differing timestamps. It checks model-ascending
// listing returns a-model before z-model regardless of insertion chronology.
func (s *UsageLogRepoSuite) TestListWithFilters_SortByModelAsc() {
	user := mustCreateUser(s.T(), s.client, &identity.User{Email: "usage-sort@example.com"})
	apiKey := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "sk-usage-sort", Name: "k"})
	provider := mustCreateProvider(s.T(), s.client, &providercore.Record{Name: "usage-sort-provider"})

	first := &usage.UsageLog{
		UserID:         user.ID,
		APIKeyID:       apiKey.ID,
		ProviderID:     provider.ID,
		RequestID:      uuid.New().String(),
		Model:          "z-model",
		RequestedModel: "z-model",
		InputTokens:    10,
		OutputTokens:   20,
		TotalCost:      0.5,
		ActualCost:     0.5,
		CreatedAt:      time.Now(),
	}
	_, err := s.repo.Create(s.ctx, first)
	s.Require().NoError(err)

	second := &usage.UsageLog{
		UserID:         user.ID,
		APIKeyID:       apiKey.ID,
		ProviderID:     provider.ID,
		RequestID:      uuid.New().String(),
		Model:          "a-model",
		RequestedModel: "a-model",
		InputTokens:    10,
		OutputTokens:   20,
		TotalCost:      0.5,
		ActualCost:     0.5,
		CreatedAt:      time.Now().Add(time.Second),
	}
	_, err = s.repo.Create(s.ctx, second)
	s.Require().NoError(err)

	logs, _, err := s.repo.ListWithFilters(s.ctx, pagination.PaginationParams{
		Page:      1,
		PageSize:  10,
		SortBy:    "model",
		SortOrder: "asc",
	}, usage.UsageLogFilters{UserID: user.ID})
	s.Require().NoError(err)
	s.Require().Len(logs, 2)
	s.Require().Equal("a-model", logs[0].RequestedModel)
	s.Require().Equal("z-model", logs[1].RequestedModel)
}

// TestOpenAIEncryptedHistorySourceUsesLastCompletedScopedHop exercises the real
// query against independent API keys, groups, provider types and completion times.
// A disabled latest hop blocks older opt-ins and saving true takes effect immediately.
func TestOpenAIEncryptedHistorySourceUsesLastCompletedScopedHop(t *testing.T) {
	ctx := t.Context()
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	// Isolate the provider history from shared fixtures so each case can reuse
	// the same session string and toggle the live setting within the transaction.
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `
CREATE TEMP TABLE usage_logs (
	id BIGINT, provider_id BIGINT, api_key_id BIGINT, group_id BIGINT, session_id TEXT, request_id TEXT
) ON COMMIT DROP;
CREATE TEMP TABLE request_records (
	request_id TEXT, started_at TIMESTAMPTZ, record JSONB
) ON COMMIT DROP;
CREATE TEMP TABLE providers (
	id BIGINT, platform TEXT, type TEXT, deleted_at TIMESTAMPTZ, extra JSONB
) ON COMMIT DROP;
INSERT INTO providers VALUES
	(11, 'openai', 'apikey', NULL, '{"openai_ignore_encrypted_history":true}'),
	(12, 'openai', 'apikey', NULL, '{"openai_ignore_encrypted_history":false}'),
	(13, 'openai', 'oauth', NULL, '{"openai_ignore_encrypted_history":true}'),
	(14, 'other', 'apikey', NULL, '{"openai_ignore_encrypted_history":true}');
INSERT INTO usage_logs VALUES
	(1,11,17,23,'shared','first'),
	(2,12,17,23,'shared','second'),
	(3,13,17,23,'shared','same-provider'),
	(4,14,18,23,'shared','other-key'),
	(5,14,17,24,'shared','other-group'),
	(6,14,17,23,'other','other-session'),
	(7,14,17,23,'shared','finished-late'),
	(8,14,17,23,'shared','failed');
INSERT INTO request_records
	SELECT request_id, '2026-12-05T00:00:00Z'::timestamptz,
		jsonb_build_object('api_key_id',api_key_id,'state',CASE WHEN id=8 THEN 'failed' ELSE 'completed' END,
			'finished_at','2026-12-05T00:00:00Z'::timestamptz + make_interval(mins => CASE WHEN id=7 THEN 60 ELSE id::integer END))
	FROM usage_logs;
SET LOCAL search_path TO pg_temp, public;`)
	require.NoError(t, err)
	store := &Store{sql: tx}
	before := time.Date(2026, 12, 5, 0, 30, 0, 0, time.UTC)
	source, err := store.OpenAIEncryptedHistorySource(ctx, 17, 23, "shared", before, 13)
	require.NoError(t, err)
	require.Zero(t, source)

	_, err = tx.ExecContext(ctx, `UPDATE providers SET extra = '{"openai_ignore_encrypted_history":true}' WHERE id = 12`)
	require.NoError(t, err)
	source, err = store.OpenAIEncryptedHistorySource(ctx, 17, 23, "shared", before, 13)
	require.NoError(t, err)
	require.EqualValues(t, 12, source)

	_, err = tx.ExecContext(ctx, `UPDATE providers SET extra = '{"openai_ignore_encrypted_history":"true"}' WHERE id = 12`)
	require.NoError(t, err)
	source, err = store.OpenAIEncryptedHistorySource(ctx, 17, 23, "shared", before, 13)
	require.NoError(t, err)
	require.Zero(t, source)

	source, err = store.OpenAIEncryptedHistorySource(ctx, 17, 23, "shared", before, 12)
	require.NoError(t, err)
	require.Zero(t, source)
}
