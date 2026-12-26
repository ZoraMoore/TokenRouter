//go:build integration

package provider_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/internal/idempotency"
	idempotencypostgres "github.com/TokenFlux/TokenRouter/internal/idempotency/postgres"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	providerhttp "github.com/TokenFlux/TokenRouter/internal/provider/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
	providerpostgres "github.com/TokenFlux/TokenRouter/internal/provider/postgres"
	"github.com/TokenFlux/TokenRouter/internal/provider/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
	"github.com/TokenFlux/TokenRouter/internal/usage"
	usagepostgres "github.com/TokenFlux/TokenRouter/internal/usage/postgres"
)

// The integration fixture uses the real operation queue, HTTP handlers,
// PostgreSQL storage, scheduler publisher and Redis token invalidator.
// Only Revive is simulated. It calls back before acknowledging submission,
// loses one apply response and one submission response, then returns the same
// remote operation on a retry with the original key.

// reloginIntegration connects the test's isolated services and archive fixtures.
type reloginIntegration struct {
	t        *testing.T                        // test assertion owner
	db       *sql.DB                           // isolated migrated database
	store    *providerpostgres.ProviderStore   // production provider adapter
	router   *gin.Engine                       // local administrative routes
	admin    *provider.Admin                   // real provider administration
	tokens   provider.AccessTokenCache         // Redis access-token cache
	archives map[string]provider.ReviveAccount // immutable archive identities
	keys     map[int64]string                  // observed submission keys
	calls    map[int64]int                     // submission counts by provider
	lostID   int64                             // interrupted acknowledgement target
}

// TestProviderReloginPreservesUsageAndBindings runs a single login and a batch
// across three workspaces for one mailbox. Historical costs, request links,
// configuration and a concurrent usage increment must survive both workflows.
func TestProviderReloginPreservesUsageAndBindings(t *testing.T) {
	ctx := t.Context()
	db := postgrescontainer.New(t)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	redisClient := rediscontainer.New(t)
	cache := rediscache.NewOAuthTokenCache(redisClient)
	invalidate := provider.NewCompositeTokenCacheInvalidator(cache, nil, nil)
	snapshots := &schedulerCacheRecorder{}
	store := newProviderStoreContract(client, db, snapshots)
	recovery := provider.NewRecoveryService(store, rediscache.NewTempUnschedCache(redisClient), provider.RecoveryOptions{})
	admin := provider.NewAdmin(store, provider.AdminOptions{})
	f := &reloginIntegration{
		t: t, db: db, store: store, router: gin.New(), admin: admin, tokens: cache,
		archives: make(map[string]provider.ReviveAccount), keys: make(map[int64]string), calls: make(map[int64]int),
	}
	cal := timezone.NewCalendar(time.UTC)
	reports := usagepostgres.NewUsageLogRepository(client, db, nil, cal)
	managed := provider.NewManagedRefreshService(provider.ManagedRefreshOptions{
		Store: admin, Relogin: store, Invalidate: invalidate.InvalidateToken,
	})
	h := providerhttp.NewManagementHandler(admin, providerhttp.ManagementOptions{
		Presenter: providerhttp.NewRuntimePresenter(provider.NewRuntimeStatusReader(provider.RuntimeStatusOptions{}), nil),
		Managed:   managed, Reports: providerhttp.ProviderReportOptions{
			Now: cal.Now, StartOfDay: cal.StartOfDay, Query: reports.GetProviderUsageStats,
		},
	})
	h.BindIdempotency(idempotency.NewIdempotencyCoordinator(
		idempotencypostgres.NewIdempotencyRepository(db), idempotency.DefaultIdempotencyConfig()))
	runner := provider.NewReloginService(admin, f, cache)
	ops := providerpostgres.NewOperationStore(db)
	handler := providerhttp.NewOperationHandler(operation.NewService(ops, runner.Preview, nil, nil))
	routes := f.router.Group("/api/v1/admin/providers")
	routes.POST("/:id/apply-oauth-credentials", h.ApplyOAuthCredentials)
	routes.GET("/:id", h.GetByID)
	routes.GET("/:id/stats", h.GetStats)
	routes.POST("/relogin/preview", handler.PreviewRelogin)
	routes.POST("/relogin", handler.StartRelogin)

	proxy, err := client.Proxy.Create().SetName("fixture").SetProtocol("http").SetHost("127.0.0.1").SetPort(8081).Save(ctx)
	require.NoError(t, err)
	group, err := client.Group.Create().SetName("fixture").SetRateMultiplier(1).Save(ctx)
	require.NoError(t, err)
	var ids []int64
	windowStart := time.Now().UTC().Format(time.RFC3339)
	for i := 1; i <= 3; i++ {
		workspace := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		credentials := map[string]any{
			"email": "same+team@example.org", "chatgpt_account_id": workspace, "chatgpt_user_id": "user-a",
			"access_token": "synthetic-old", "refresh_token": "synthetic-old-refresh",
			"model_mapping": map[string]any{"alias": "gpt-model"}, "provider_scheduling_threshold": 83,
			"base_url": "https://fixture.invalid", "plan_type": "team",
		}
		extra := map[string]any{
			"quota_limit": 500, "quota_used": 31.25, "quota_daily_limit": 12, "quota_daily_used": 4,
			"quota_weekly_limit": 90, "quota_weekly_used": 11, "quota_monthly_limit": 130, "quota_monthly_used": 19,
			"quota_daily_start": windowStart, "quota_weekly_start": windowStart,
			"quota_monthly_start": windowStart, "quota_monthly_reset_mode": "fixed",
			"business": map[string]any{"label": "keep"}, "model_rate_limits": map[string]any{"other": "keep"},
		}
		builder := client.Provider.Create().SetName(fmt.Sprintf("membership-%d", i)).SetPlatform(provider.PlatformOpenAI).
			SetType(provider.ProviderTypeOAuth).SetCredentials(credentials).SetExtra(extra).SetProxyID(proxy.ID).
			SetPriority(19).SetConcurrency(8).SetLoadFactor(4).SetRateMultiplier(1.5).
			SetStatus(provider.StatusActive).SetAutoPauseOnExpired(true).SetExpiresAt(time.Now().Add(24 * time.Hour)).
			SetSchedulable(i != 2)
		switch i {
		case 1:
			builder.SetTempUnschedulableReason("OAuth 401: expired").SetTempUnschedulableUntil(time.Now().Add(time.Hour))
		case 3:
			builder.SetRateLimitedAt(time.Now()).SetRateLimitResetAt(time.Now().Add(2 * time.Hour)).
				SetOverloadUntil(time.Now().Add(time.Hour)).SetTempUnschedulableReason("quota reached").
				SetTempUnschedulableUntil(time.Now().Add(time.Hour))
		}
		row, err := builder.Save(ctx)
		require.NoError(t, err)
		mustBindProviderToGroup(t, client, row.ID, group.ID)
		require.NoError(t, store.SetError(ctx, row.ID, "Token revoked (401): original incident"))
		require.NoError(t, cache.SetAccessToken(ctx, provider.OpenAITokenCacheKey(&provider.Record{ID: row.ID}), "synthetic-cache", time.Hour))
		id := row.ID
		ids = append(ids, id)
		account := fmt.Sprintf("%032x", id+1000)
		f.archives[account] = provider.ReviveAccount{
			ID: account, ProviderID: &id, Email: "same+team@example.org",
			WorkspaceID: workspace, ChatGPTUserID: "user-a", CredentialSaved: new(true),
		}
	}
	f.lostID = ids[0]
	userID, apiKeyID := f.seedHistory(client, ids[0])
	f.checkDisplay(ids[0], 31.25)
	before := f.stats(ids[0])
	require.EqualValues(t, 2, before.Summary.TotalRequests)
	require.EqualValues(t, 300, before.Summary.TotalTokens)
	require.Equal(t, 2, before.Summary.ActualDaysUsed)
	require.Equal(t, 3.0, before.Summary.TotalCost)
	require.Equal(t, 4.0, before.Summary.TotalStandardCost)
	require.Equal(t, 1.5, before.Summary.TotalUserCost)
	beforeToday, err := reports.GetProviderTodayStats(ctx, ids[0])
	require.NoError(t, err)
	require.EqualValues(t, 1, beforeToday.Requests)
	original := make([]*provider.Record, len(ids))
	for i, id := range ids {
		original[i], err = store.GetByID(ctx, id)
		require.NoError(t, err)
		require.Equal(t, i != 1, original[i].Schedulable)
	}

	// Prime the administrator's pause cache before rotation. The original
	// ID must still display a separate quota pause after the 401 recovers.
	paused, err := recovery.GetTempUnschedStatus(ctx, ids[0])
	require.NoError(t, err)
	require.NotNil(t, paused)
	limited, err := recovery.GetTempUnschedStatus(ctx, ids[2])
	require.NoError(t, err)
	require.NotNil(t, limited)
	f.submitAndFinish(ids[:1])
	other, err := store.GetByID(ctx, ids[1])
	require.NoError(t, err)
	require.True(t, other.GetCredential("access_token") == "synthetic-old")
	require.Equal(t, original[1].UpdatedAt, other.UpdatedAt)
	require.Equal(t, provider.StatusError, other.Status)
	require.Equal(t, 2, f.calls[ids[0]])
	require.Zero(t, f.calls[ids[1]])
	f.submitAndFinish(ids[1:])
	recovered, err := recovery.GetTempUnschedStatus(ctx, ids[0])
	require.NoError(t, err)
	require.Nil(t, recovered)
	stillLimited, err := recovery.GetTempUnschedStatus(ctx, ids[2])
	require.NoError(t, err)
	require.Equal(t, limited, stillLimited)
	for i, id := range ids {
		f.checkProvider(original[i], i)
		_, err := cache.GetAccessToken(ctx, provider.OpenAITokenCacheKey(&provider.Record{ID: id}))
		require.ErrorIs(t, err, redis.Nil)
		require.NotNil(t, snapshots.providers[id])
		require.Equal(t, provider.StatusActive, snapshots.providers[id].Status)
		require.True(t, snapshots.providers[id].GetCredential("access_token") == fmt.Sprintf("synthetic-new-%d", id))
	}
	require.Empty(t, snapshots.deleteIDs)
	require.Equal(t, before, f.stats(ids[0]))
	today, err := reports.GetProviderTodayStats(ctx, ids[0])
	require.NoError(t, err)
	require.Equal(t, beforeToday, today)
	f.checkHistory(ids)
	f.checkDisplay(ids[0], 32.75)

	// Commit a new request through the usage writer before asking the same
	// provider statistics endpoint to aggregate both sides of the credential rotation.
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	inserted, err := reports.Create(ent.NewTxContext(ctx, tx), &usage.UsageLog{
		UserID: userID, APIKeyID: apiKeyID, ProviderID: ids[0], RequestID: "relogin-request-after",
		Model: "fixture-model", InputTokens: 100, OutputTokens: 50, TotalCost: 2, ActualCost: 0.75,
		ProviderRateMultiplier: new(1.5), ProviderStatsCost: new(1.0), CreatedAt: time.Now().UTC(),
	})
	require.NoError(t, err)
	require.True(t, inserted)
	require.NoError(t, tx.Commit())
	combined := f.stats(ids[0])
	require.EqualValues(t, 3, combined.Summary.TotalRequests)
	require.EqualValues(t, 450, combined.Summary.TotalTokens)
	require.Equal(t, 4.5, combined.Summary.TotalCost)
	require.Equal(t, 6.0, combined.Summary.TotalStandardCost)
	require.Equal(t, 2.25, combined.Summary.TotalUserCost)
	require.EqualValues(t, 2, combined.Summary.Today.Requests)
	require.EqualValues(t, 0, f.stats(ids[1]).Summary.TotalRequests)
}

// seedHistory creates two billing observations and their request summaries on
// distinct calendar days. The test records the same provider in a recurring
// test plan so a deletion would also break its original association.
func (f *reloginIntegration) seedHistory(client *ent.Client, id int64) (int64, int64) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	user, err := client.User.Create().SetEmail("viewer@example.org").SetPasswordHash("fixture").Save(ctx)
	require.NoError(t, err)
	key, err := client.APIKey.Create().SetUserID(user.ID).SetKey("fixture").SetName("fixture").Save(ctx)
	require.NoError(t, err)
	for i := range 2 {
		at := time.Now().UTC().AddDate(0, 0, -i)
		rid := fmt.Sprintf("relogin-request-%d", i)
		_, err = f.db.ExecContext(ctx, `INSERT INTO usage_logs
			(user_id, api_key_id, provider_id, request_id, model, platform, input_tokens, output_tokens,
			 total_cost, actual_cost, provider_stats_cost, provider_rate_multiplier, created_at)
			VALUES ($1,$2,$3,$4,'fixture-model','openai',100,50,2,0.75,1,1.5,$5)`,
			user.ID, key.ID, id, rid, at)
		require.NoError(t, err)
		_, err = f.db.ExecContext(ctx, `INSERT INTO request_records
			(request_id,user_id,started_at,updated_at,revision,record)
			VALUES ($1,$2,$3,$3,1,jsonb_build_object('attempts',jsonb_build_array(jsonb_build_object('provider_id',$4::bigint))))`,
			rid, user.ID, at, id)
		require.NoError(t, err)
	}
	_, err = f.db.ExecContext(ctx, `INSERT INTO scheduled_test_plans (provider_id,model_id) VALUES ($1,'fixture-model')`, id)
	require.NoError(t, err)
	return user.ID, key.ID
}

// checkDisplay reads the administrator's redacted provider view. OAuth
// business counters stay in Extra, while live upstream quota observations
// have their own display and expiration rules.
func (f *reloginIntegration) checkDisplay(id int64, used float64) {
	t := f.t
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/admin/providers/%d", id), nil)
	f.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.False(t, strings.Contains(rec.Body.String(), "synthetic-"))
	var response struct {
		Data struct {
			ID    int64          `json:"id"`
			Extra map[string]any `json:"extra"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Equal(t, id, response.Data.ID)
	require.Equal(t, used, response.Data.Extra["quota_used"])
	require.Equal(t, 500.0, response.Data.Extra["quota_limit"])
	require.Equal(t, 4.0, response.Data.Extra["quota_daily_used"])
	require.Equal(t, 11.0, response.Data.Extra["quota_weekly_used"])
	require.Equal(t, 19.0, response.Data.Extra["quota_monthly_used"])
}

// stats reads the thirty-day history used by the provider statistics dialog.
// Both snapshots exercise the production report query and the original
// numeric provider ID in the administrator's request path.
func (f *reloginIntegration) stats(id int64) usage.ProviderUsageStatsResponse {
	f.t.Helper()
	var response struct {
		Data usage.ProviderUsageStatsResponse `json:"data"`
	}
	request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/admin/providers/%d/stats?days=30", id), nil)
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, request)
	require.Equal(f.t, http.StatusOK, rec.Code)
	require.NoError(f.t, json.Unmarshal(rec.Body.Bytes(), &response))
	return response.Data
}

// submitAndFinish uses the public selection handlers and repeatedly creates a
// worker from the persisted queue. A duplicate HTTP submission returns the
// existing jobs. The first callback arrives while its POST is outstanding.
//
// Delays are reduced to zero in this deterministic harness. The actual
// PostgreSQL claim, checkpoint and finish queries still own every transition,
// including a restart after the acknowledgement has been lost. Every public
// result and every stored checkpoint must remain free of grant values.
func (f *reloginIntegration) submitAndFinish(ids []int64) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	body, err := json.Marshal(gin.H{"provider_ids": ids})
	require.NoError(t, err)
	var selection struct {
		Data struct {
			Items      []operation.PreviewItem `json:"items"`
			Operations []operation.Job         `json:"operations"`
			Skipped    []operation.PreviewItem `json:"skipped"`
		} `json:"data"`
	}
	preview := f.post("/api/v1/admin/providers/relogin/preview", "", body)
	require.Equal(t, http.StatusOK, preview.Code)
	require.NoError(t, json.Unmarshal(preview.Body.Bytes(), &selection))
	require.Len(t, selection.Data.Items, len(ids))
	bindings := make(map[int64]string, len(ids))
	for _, item := range selection.Data.Items {
		require.True(t, item.Eligible, item.Reason)
		require.NotEmpty(t, item.Binding)
		bindings[item.ProviderID] = item.Binding
	}
	// Change the confirmed membership evidence before submission. An
	// independent recheck must reject that provider without enqueueing work.
	stale, err := json.Marshal(gin.H{"provider_ids": ids[:1], "bindings": map[int64]string{ids[0]: "outdated-preview"}})
	require.NoError(t, err)
	skipped := f.post("/api/v1/admin/providers/relogin", "", stale)
	require.Equal(t, http.StatusAccepted, skipped.Code)
	require.Contains(t, skipped.Body.String(), "RELOGIN_TARGET_CHANGED")
	_, err = providerpostgres.NewOperationStore(f.db).Active(ctx, ids[0])
	require.ErrorIs(t, err, operation.ErrNotFound)
	body, err = json.Marshal(gin.H{"provider_ids": ids, "bindings": bindings})
	require.NoError(t, err)
	var initial []operation.Job
	for range 2 {
		rec := f.post("/api/v1/admin/providers/relogin", "", body)
		require.Equal(t, http.StatusAccepted, rec.Code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &selection))
		require.Empty(t, selection.Data.Skipped)
		require.Len(t, selection.Data.Operations, len(ids))
		if initial == nil {
			initial = append(initial, selection.Data.Operations...)
		} else {
			require.Equal(t, initial, selection.Data.Operations)
		}
	}
	ops := providerpostgres.NewOperationStore(f.db)
	for i, job := range initial {
		saved, err := ops.Get(ctx, job.ID)
		require.NoError(t, err)
		var state provider.ReloginCheckpoint
		require.NoError(t, json.Unmarshal(saved.Data, &state))
		require.Equal(t, provider.ReloginProtocol, state.Protocol)
		require.Equal(t, ids[i], state.ProviderID)
		require.True(t, state.MatchesArchive(f.archives[state.AccountID]))
	}
	// Recreate the queue and service on every claim to ensure resumed work
	// depends on committed database state, including receipts written during POST.
	done := 0
	for attempt := 0; done < len(ids) && attempt < 6*len(ids); attempt++ {
		ops = providerpostgres.NewOperationStore(f.db)
		job, err := ops.Claim(ctx, operation.Relogin)
		require.NoError(t, err)
		runner := provider.NewReloginService(f.admin, f, f.tokens)
		result, runErr := runner.Run(ctx, job, func(stage string, data any) error {
			raw, err := json.Marshal(data)
			if err != nil {
				return err
			}
			return ops.SaveCheckpoint(ctx, job.ID, stage, raw)
		})
		if runErr != nil {
			message, ok := operation.PublicMessage(runErr)
			require.True(t, ok)
			require.True(t, strings.Contains(message, "等待") || message == "lost acknowledgement", message)
			require.NoError(t, ops.Finish(ctx, job.ID, operation.Queued, message, result, 0))
			continue
		}
		require.Equal(t, job.ProviderID, result.ProviderID)
		require.NoError(t, ops.Finish(ctx, job.ID, operation.Succeeded, "", result, 0))
		done++
	}
	require.Equal(t, len(ids), done)
	for _, job := range initial {
		saved, err := ops.Get(ctx, job.ID)
		require.NoError(t, err)
		require.Equal(t, operation.Succeeded, saved.State)
		require.Equal(t, job.ProviderID, saved.Result.ProviderID)
		require.Equal(t, "tokenrouter:"+job.ID+":relogin", f.keys[job.ProviderID])
		require.False(t, strings.Contains(string(saved.Data), "synthetic-"))
	}
}

// post sends a local JSON request and rejects any response containing
// synthetic secrets. Assertions report only the status and diagnostic code
// so even a failing test never dumps the raw credentials.
func (f *reloginIntegration) post(path, key string, body []byte) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	require.False(f.t, strings.Contains(rec.Body.String(), "synthetic-"))
	return rec
}

// Configured reports that the synthetic archive requires no external setup.
func (f *reloginIntegration) Configured() bool { return true }

// FindAccount resolves the exact workspace even when all fixture emails match.
func (f *reloginIntegration) FindAccount(_ context.Context, target provider.ReviveAccountIdentity) (string, error) {
	for id, archive := range f.archives {
		if target.MatchesArchive(archive) {
			return id, nil
		}
	}
	return "", operation.NeedsAction("missing synthetic workspace")
}

// GetAccount returns the archive belonging to the selected membership.
func (f *reloginIntegration) GetAccount(_ context.Context, id string) (provider.ReviveAccount, error) {
	return f.archives[id], nil
}

// Relogin simulates a callback before the POST acknowledgement. A concurrently
// committed quota increment and priority edit must survive credential rotation.
// Replaying a lost apply response must use the same callback key and return
// the original provider ID without another row update.
//
// The first provider also loses its submission response. The next worker
// must retrieve the original operation with the first submission key, even
// though the grant and its local version have already changed.
func (f *reloginIntegration) Relogin(ctx context.Context, archive string, target provider.ReviveAccountIdentity, key string) (provider.ReviveOperation, error) {
	t := f.t
	t.Helper()
	id := target.ProviderID
	require.True(t, target.MatchesArchive(f.archives[archive]))
	f.calls[id]++
	if existing, ok := f.keys[id]; ok {
		require.Equal(t, existing, key)
	} else {
		f.keys[id] = key
		if id == f.lostID {
			// Simulate consumption and an administrator edit during external
			// authorization. Neither belongs to the callback's write set.
			_, err := f.db.ExecContext(ctx, `UPDATE providers SET priority=23,
				extra=jsonb_set(extra,'{quota_used}','32.75'), updated_at=now() WHERE id=$1`, id)
			require.NoError(t, err)
		}
		body, err := json.Marshal(gin.H{"type": "oauth", "credentials": gin.H{
			"email": target.Email, "chatgpt_account_id": target.WorkspaceID, "chatgpt_user_id": target.ChatGPTUserID,
			"access_token": fmt.Sprintf("synthetic-new-%d", id), "refresh_token": "synthetic-rotated",
			"id_token": "synthetic-identity", "expires_at": 2000000000, "expires_in": 3600,
			"plan_type": "team", "organization_id": "fixture-org",
		}})
		require.NoError(t, err)
		path := fmt.Sprintf("/api/v1/admin/providers/%d/apply-oauth-credentials", id)
		applyKey := fmt.Sprintf("fixture-apply-%d", id)
		rec := f.post(path, applyKey, body)
		require.Equal(t, http.StatusOK, rec.Code)
		current, err := f.store.GetByID(ctx, id)
		require.NoError(t, err)
		require.Equal(t, provider.StatusError, current.Status)
		require.NotEmpty(t, current.ErrorMessage)
		require.True(t, current.GetCredential("access_token") == fmt.Sprintf("synthetic-new-%d", id))
		// Ignore the first response and send the identical request. The
		// coordinator must replay only the public ID from its durable record.
		replay := f.post(path, applyKey, body)
		require.Equal(t, http.StatusOK, replay.Code)
		require.Equal(t, "true", replay.Header().Get("X-Idempotency-Replayed"))
		var applied struct {
			Data map[string]int64 `json:"data"`
		}
		require.NoError(t, json.Unmarshal(replay.Body.Bytes(), &applied))
		require.Equal(t, map[string]int64{"id": id}, applied.Data)
		reloaded, err := f.store.GetByID(ctx, id)
		require.NoError(t, err)
		require.Equal(t, current.UpdatedAt, reloaded.UpdatedAt)
		require.Equal(t, current.GetCredential("_token_version"), reloaded.GetCredential("_token_version"))
		if id == f.lostID {
			return provider.ReviveOperation{}, operation.RetryLater("lost acknowledgement")
		}
	}
	opID := fmt.Sprintf("%032x", id)
	return provider.ReviveOperation{
		ID: opID, ProviderID: id, AccountID: archive,
		Mode: provider.ReloginMode, StatusURL: "/api/v1/operations/" + opID,
	}, nil
}

// GetOperation returns success for the operation assigned to the original provider.
func (f *reloginIntegration) GetOperation(_ context.Context, operationID, path string) (provider.ReviveOperation, error) {
	id, err := strconv.ParseInt(operationID, 16, 64)
	require.NoError(f.t, err)
	require.Equal(f.t, "/api/v1/operations/"+operationID, path)
	return provider.ReviveOperation{ID: operationID, ProviderID: id, Kind: "sync", Mode: provider.ReloginMode, State: "succeeded"}, nil
}

// checkProvider compares the stored business fields with their original
// values. The first provider has a later usage and priority edit. The other
// two exercise a manual stop and independent cooldown windows.
func (f *reloginIntegration) checkProvider(before *provider.Record, index int) {
	t := f.t
	t.Helper()
	after, err := f.store.GetByID(t.Context(), before.ID)
	require.NoError(t, err)
	require.Equal(t, before.ID, after.ID)
	require.Equal(t, before.CreatedAt, after.CreatedAt)
	require.Equal(t, before.Name, after.Name)
	require.Equal(t, before.GroupIDs, after.GroupIDs)
	require.NotEmpty(t, after.GroupIDs)
	require.Equal(t, before.ProxyID, after.ProxyID)
	require.Equal(t, before.LoadFactor, after.LoadFactor)
	require.Equal(t, before.Concurrency, after.Concurrency)
	require.Equal(t, before.RateMultiplier, after.RateMultiplier)
	require.Equal(t, before.AutoPauseOnExpired, after.AutoPauseOnExpired)
	require.Equal(t, before.ExpiresAt, after.ExpiresAt)
	require.Equal(t, before.Schedulable, after.Schedulable)
	require.Equal(t, index == 0, after.IsSchedulable(), "manual and quota pauses must still exclude their providers")
	require.Equal(t, provider.StatusActive, after.Status)
	require.Empty(t, after.ErrorMessage)
	require.Equal(t, before.RateLimitResetAt, after.RateLimitResetAt)
	require.Equal(t, before.RateLimitedAt, after.RateLimitedAt)
	require.Equal(t, before.OverloadUntil, after.OverloadUntil)
	for _, field := range []string{"email", "chatgpt_account_id", "chatgpt_user_id", "base_url", "model_mapping", "provider_scheduling_threshold"} {
		require.Equal(t, before.Credentials[field], after.Credentials[field])
	}
	require.True(t, after.GetCredential("access_token") == fmt.Sprintf("synthetic-new-%d", before.ID))
	require.True(t, after.GetCredential("refresh_token") == "synthetic-rotated")
	require.True(t, after.GetCredential("id_token") == "synthetic-identity")
	require.EqualValues(t, 2000000000, after.GetCredentialAsInt64("expires_at"))
	require.EqualValues(t, 3600, after.GetCredentialAsInt64("expires_in"))
	require.Equal(t, "team", after.GetCredential("plan_type"))
	require.Equal(t, "fixture-org", after.GetCredential("organization_id"))
	require.Positive(t, after.GetCredentialAsInt64("_token_version"))
	expected := provider.CloneValues(before.Extra)
	if index == 0 {
		expected["quota_used"] = 32.75
		require.Equal(t, 23, after.Priority)
		require.Nil(t, after.TempUnschedulableUntil)
		require.Empty(t, after.TempUnschedulableReason)
	} else {
		require.Equal(t, before.Priority, after.Priority)
		require.Equal(t, before.TempUnschedulableUntil, after.TempUnschedulableUntil)
		require.Equal(t, before.TempUnschedulableReason, after.TempUnschedulableReason)
	}
	require.Equal(t, expected, after.Extra)
}

// checkHistory verifies row counts including soft deletions, original plan
// associations and the request-to-usage join. The operation and idempotency
// tables must retain no copy of the synthetic token values.
func (f *reloginIntegration) checkHistory(ids []int64) {
	t := f.t
	t.Helper()
	var total, removed, plans, history, leaked int
	require.NoError(t, f.db.QueryRow(`SELECT count(*),count(deleted_at) FROM providers`).Scan(&total, &removed))
	require.Equal(t, len(ids), total)
	require.Zero(t, removed)
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM scheduled_test_plans WHERE provider_id=$1`, ids[0]).Scan(&plans))
	require.Equal(t, 1, plans)
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM request_records r JOIN usage_logs u USING(request_id)
		WHERE u.provider_id=$1 AND (r.record#>>'{attempts,0,provider_id}')::bigint=$1`, ids[0]).Scan(&history))
	require.Equal(t, 2, history)
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM idempotency_records WHERE response_body LIKE '%synthetic-%'`).Scan(&leaked))
	require.Zero(t, leaked)
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM provider_operations
		WHERE checkpoint::text LIKE '%synthetic-%' OR result::text LIKE '%synthetic-%' OR message LIKE '%synthetic-%'`).Scan(&leaked))
	require.Zero(t, leaked)
}

// TestProviderReloginCallbackContract checks the management endpoint directly
// without a worker. A missing provider, invalid identity or invalid credential
// payload never falls through to provider creation or broad error cleanup.
func TestProviderReloginCallbackContract(t *testing.T) {
	ctx := t.Context()
	db := postgrescontainer.New(t)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	store := newProviderStoreContract(client, db, nil)
	admin := provider.NewAdmin(store, provider.AdminOptions{})
	managed := provider.NewManagedRefreshService(provider.ManagedRefreshOptions{Store: admin, Relogin: store})
	h := providerhttp.NewManagementHandler(admin, providerhttp.ManagementOptions{
		Managed:   managed,
		Presenter: providerhttp.NewRuntimePresenter(provider.NewRuntimeStatusReader(provider.RuntimeStatusOptions{}), nil),
	})
	h.BindIdempotency(idempotency.NewIdempotencyCoordinator(
		idempotencypostgres.NewIdempotencyRepository(db), idempotency.DefaultIdempotencyConfig()))
	f := &reloginIntegration{t: t, db: db, router: gin.New()}
	f.router.POST("/api/v1/admin/providers/:id/apply-oauth-credentials", h.ApplyOAuthCredentials)
	creds := map[string]any{
		"email": "member@example.org", "chatgpt_account_id": "a4e36b46-7163-46dd-97cb-af452c6bb28b",
		"chatgpt_user_id": "user-a", "access_token": "synthetic-initial",
	}
	row, err := client.Provider.Create().SetName("callback").SetPlatform("openai").SetType("oauth").
		SetStatus("error").SetErrorMessage("Upstream HTTP 401: rejected").SetSchedulable(false).
		SetCredentials(creds).SetExtra(map[string]any{"quota_used": 12.5}).Save(ctx)
	require.NoError(t, err)
	path := fmt.Sprintf("/api/v1/admin/providers/%d/apply-oauth-credentials", row.ID)
	creds["access_token"] = "synthetic-new"
	for _, tc := range []struct {
		field  string
		value  any
		status int
		reason string
	}{
		{"email", "other@example.org", 409, "IDENTITY_MISMATCH"},
		{"chatgpt_account_id", "00000000-0000-4000-8000-000000000003", 409, "IDENTITY_MISMATCH"},
		{"chatgpt_user_id", "other", 409, "IDENTITY_MISMATCH"},
		{"chatgpt_user_id", nil, 400, "RELOGIN_TARGET_REQUIRED"},
		{"access_token", "", 400, "RELOGIN_INVALID_CREDENTIALS"},
		{"expires_in", 0.25, 400, "RELOGIN_INVALID_CREDENTIALS"},
		{"model_mapping", map[string]any{"alter": "setting"}, 400, "RELOGIN_INVALID_CREDENTIALS"},
		{"cookie", "synthetic-cookie", 400, "RELOGIN_INVALID_CREDENTIALS"},
		{"password", "synthetic-password", 400, "RELOGIN_INVALID_CREDENTIALS"},
		{"api_key", "synthetic-key", 400, "RELOGIN_INVALID_CREDENTIALS"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			bad := provider.CloneValues(creds)
			bad[tc.field] = tc.value
			body, err := json.Marshal(gin.H{"type": "oauth", "credentials": bad})
			require.NoError(t, err)
			rec := f.post(path, "fixture-rejected", body)
			require.Equal(t, tc.status, rec.Code)
			require.Contains(t, rec.Body.String(), tc.reason)
			interactive := f.post(path, "", body)
			require.Equal(t, tc.status, interactive.Code)
			require.Contains(t, interactive.Body.String(), tc.reason)
		})
	}
	bad := f.post(path, "fixture-unknown", []byte(`{"type":"oauth","credentials":{},"synthetic-key":"synthetic-secret"}`))
	require.Equal(t, 400, bad.Code)
	body, err := json.Marshal(gin.H{"type": "oauth", "credentials": creds})
	require.NoError(t, err)
	missing := f.post("/api/v1/admin/providers/999999/apply-oauth-credentials", "fixture-missing", body)
	require.Equal(t, 404, missing.Code)
	require.Contains(t, missing.Body.String(), "RELOGIN_PROVIDER_NOT_FOUND")
	unchanged, err := store.GetByID(ctx, row.ID)
	require.NoError(t, err)
	require.True(t, unchanged.GetCredential("access_token") == "synthetic-initial")
	require.Equal(t, 1, client.Provider.Query().CountX(ctx))

	// Roll back a credential write when the scheduler event cannot commit.
	// No later replay may report this failed transaction as applied.
	store.SetEvents(failConfigurationOutbox{})
	failed := f.post(path, "fixture-outbox", body)
	require.Equal(t, 503, failed.Code)
	unchanged, err = store.GetByID(ctx, row.ID)
	require.NoError(t, err)
	require.True(t, unchanged.GetCredential("access_token") == "synthetic-initial")
	store.SetEvents(providerPublicationEvents(store, nil))
	applied := f.post(path, "fixture-valid", body)
	require.Equal(t, 200, applied.Code)
	updated, err := store.GetByID(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, unchanged.ID, updated.ID)
	require.Equal(t, unchanged.CreatedAt, updated.CreatedAt)
	require.Equal(t, unchanged.Extra, updated.Extra)
	require.Equal(t, unchanged.ErrorMessage, updated.ErrorMessage)
	require.Equal(t, unchanged.Status, updated.Status)
	require.False(t, updated.Schedulable)
	require.True(t, updated.GetCredential("access_token") == "synthetic-new")
	require.Equal(t, 200, f.post(path, "fixture-same-grant", body).Code)
	again, err := store.GetByID(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, updated.UpdatedAt, again.UpdatedAt)
	creds["access_token"] = "synthetic-different"
	conflicting, err := json.Marshal(gin.H{"type": "oauth", "credentials": creds})
	require.NoError(t, err)
	require.Equal(t, 409, f.post(path, "fixture-valid", conflicting).Code)
	// The interactive form omits the external key and supplies extra profile
	// metadata. Verify that this separate entry still preserves accounting
	// and cannot clear an unrelated limit through broad administrator recovery.
	require.NoError(t, client.Provider.UpdateOneID(row.ID).
		SetRateLimitResetAt(time.Now().Add(time.Hour)).SetTempUnschedulableReason("cost cap").
		SetTempUnschedulableUntil(time.Now().Add(time.Hour)).Exec(ctx))
	interactive, err := json.Marshal(gin.H{"type": "oauth", "credentials": creds, "extra": gin.H{"name": "changed", "quota_used": 0}})
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, f.post(path, "unexpected-extra", interactive).Code)
	require.Equal(t, http.StatusOK, f.post(path, "", interactive).Code)
	manual, err := store.GetByID(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, row.ID, manual.ID)
	require.Equal(t, row.Name, manual.Name)
	require.Equal(t, updated.Extra, manual.Extra)
	require.True(t, manual.GetCredential("access_token") == "synthetic-different")
	require.Equal(t, provider.StatusActive, manual.Status)
	require.False(t, manual.Schedulable)
	require.True(t, manual.IsRateLimited())
	require.Equal(t, "cost cap", manual.TempUnschedulableReason)
	require.NotNil(t, manual.TempUnschedulableUntil)
	// Replaying the first acknowledgement after manual authorization can
	// never reapply its older grant, even with the original valid payload.
	require.Equal(t, http.StatusOK, f.post(path, "fixture-valid", body).Code)
	newest, err := store.GetByID(ctx, row.ID)
	require.NoError(t, err)
	require.True(t, newest.GetCredential("access_token") == "synthetic-different")

	// Reproduce an acknowledgement stored before actor-scoped hashes. Its
	// original fingerprint must protect the newer manual authorization when
	// a late HTTP retry straddles the backend upgrade.
	const scope = "admin.providers.apply_oauth_credentials"
	const route = "/api/v1/admin/providers/:id/apply-oauth-credentials"
	oldHash := idempotency.HashIdempotencyKey("fixture-valid")
	newHash := idempotency.BuildIdempotencyKeyHash(scope, "admin:0", "POST", route, "fixture-valid")
	result, err := db.ExecContext(ctx, `UPDATE idempotency_records SET idempotency_key_hash=$1
		WHERE scope=$2 AND idempotency_key_hash=$3`, oldHash, scope, newHash)
	require.NoError(t, err)
	count, err := result.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	replay := f.post(path, "fixture-valid", body)
	require.Equal(t, http.StatusOK, replay.Code)
	require.Equal(t, "true", replay.Header().Get("X-Idempotency-Replayed"))
	require.Equal(t, http.StatusConflict, f.post(path, "fixture-valid", conflicting).Code)
	preserved, err := store.GetByID(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, newest.UpdatedAt, preserved.UpdatedAt)
	require.True(t, preserved.GetCredential("access_token") == "synthetic-different")
	require.NoError(t, client.Provider.UpdateOneID(row.ID).SetDeletedAt(time.Now()).Exec(ctx))
	require.Equal(t, 404, f.post(path, "fixture-valid", body).Code)
	require.Equal(t, 0, client.Provider.Query().CountX(ctx))
}
