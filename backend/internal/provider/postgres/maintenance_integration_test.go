//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
)

func TestMaintenanceStoreDeduplicatesDueRunsAndResumesLeasedWork(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	first := NewMaintenanceStore(db, NewProviderStore(nil, db, ProviderStoreOptions{}), time.Minute)
	second := NewMaintenanceStore(db, NewProviderStore(nil, db, ProviderStoreOptions{}), time.Minute)
	now := time.Now().UTC()
	due := now.Add(-time.Minute)
	plan, err := first.SavePlan(ctx, provider.MaintenancePlan{
		MaintenanceDraft: provider.MaintenanceDraft{
			Name: "巡检", Kind: "iq", Scope: "providers", ProviderIDs: []int64{10, 11},
			Model: "gpt-6-astra", CronExpression: "*/5 * * * *", Enabled: true,
		},
		NextRunAt: &due,
	})
	require.NoError(t, err)
	targets := []provider.MaintenanceTarget{{ProviderID: 10}, {ProviderID: 11, Reason: "inactive"}}
	next := now.Add(5 * time.Minute)
	runID, err := first.QueueRun(ctx, plan, "schedule", *plan.NextRunAt, &next, targets)
	require.NoError(t, err)
	duplicate, err := second.QueueRun(ctx, plan, "schedule", *plan.NextRunAt, &next, targets)
	require.NoError(t, err)
	require.Equal(t, runID, duplicate)

	work, err := first.Claim(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 10, work.Item.ProviderID)
	_, err = second.Claim(ctx)
	require.ErrorIs(t, err, provider.ErrMaintenanceIdle)

	_, err = db.ExecContext(ctx, "UPDATE provider_maintenance_items SET lease_until=now()-interval '1 second' WHERE id=$1", work.ID)
	require.NoError(t, err)
	resumed, err := second.Claim(ctx)
	require.NoError(t, err)
	require.Equal(t, work.ID, resumed.ID)
	require.NotEqual(t, work.Lease, resumed.Lease)
	finish := provider.MaintenanceUpdate{MaintenanceResult: provider.MaintenanceResult{Outcome: "stable"}}
	require.ErrorIs(t, first.Finish(ctx, work, finish), provider.ErrMaintenanceChanged)
	require.NoError(t, second.Finish(ctx, resumed, finish))

	detail, err := first.Run(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, "finished", detail.Status)
	require.Equal(t, 2, detail.Total)
	require.Equal(t, 2, detail.Completed)
	require.Equal(t, 0, detail.Remaining)
	require.Equal(t, "stable", detail.Items[0].Outcome)
	require.Equal(t, "skipped", detail.Items[1].Outcome)
}

// TestMaintenanceReloginPinsProbeIdentity runs an expired authentication
// cooldown through the real probe, admission transaction and worker. A
// sibling with a legacy replacement target must stop before probing.
func TestMaintenanceReloginPinsProbeIdentity(t *testing.T) {
	ctx := t.Context()
	f := newReloginDatabase(t)
	store := NewMaintenanceStore(f.db, f.store, time.Minute)
	_, err := f.db.ExecContext(ctx, `UPDATE providers SET status='active', schedulable=true, error_message='',
		temp_unschedulable_until=now()-interval '1 minute', temp_unschedulable_reason='OAuth 401: expired' WHERE id=61`)
	require.NoError(t, err)
	plan, err := store.SavePlan(ctx, provider.MaintenancePlan{MaintenanceDraft: provider.MaintenanceDraft{
		Name: "scheduled", Kind: provider.MaintenanceRelogin, Scope: "providers", ProviderIDs: []int64{61, 62},
		CronExpression: "*/15 * * * *", Enabled: true,
	}, NextRunAt: new(time.Now().Add(-time.Minute))})
	require.NoError(t, err)
	next := time.Now().Add(15 * time.Minute)
	runID, err := store.QueueRun(ctx, plan, provider.MaintenanceSchedule, *plan.NextRunAt, &next, []provider.MaintenanceTarget{{ProviderID: 61}, {ProviderID: 62}})
	require.NoError(t, err)
	// A historical verify item must never follow its replacement ID, even
	// when the target happens to be another provider in the same plan.
	_, err = f.db.ExecContext(ctx, `UPDATE provider_maintenance_items SET stage='verify',replacement_id=61
		WHERE run_id=$1 AND provider_id=62`, runID)
	require.NoError(t, err)
	service := provider.NewMaintenanceService(store, provider.MaintenancePlanOptions{})
	runner := provider.NewMaintenanceRunner(service, store, provider.MaintenanceRunnerOptions{
		Load: f.store.GetByID, Operation: f.ops.Get, ActiveOperation: f.ops.Active, ReloginAvailable: true,
		Resolve: func(_ context.Context, _ provider.MaintenanceDraft, target provider.MaintenanceTarget) (provider.MaintenanceTarget, error) {
			return target, nil
		},
		Acquire: func(context.Context, *provider.Record) (func(), error) { return func() {}, nil },
		Observe: func(_ context.Context, id int64, _ string) (int, bool, error) {
			assert.EqualValues(t, 61, id)
			return 401, false, nil
		},
	})
	require.NoError(t, runner.Start(ctx))
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, runner.Stop(stop))
	})
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		detail, err := store.Run(ctx, runID)
		require.NoError(c, err)
		require.Len(c, detail.Items, 2)
		require.NotEmpty(c, detail.Items[0].OperationID)
		require.Equal(c, "needs_action", detail.Items[1].Outcome)
		require.Equal(c, "relogin_legacy", detail.Items[1].Detail)
		require.Empty(c, detail.Items[1].OperationID)
	}, 7*time.Second, 50*time.Millisecond)
	job, err := f.ops.Claim(ctx, operation.Relogin)
	require.NoError(t, err)
	var state provider.ReloginCheckpoint
	require.NoError(t, json.Unmarshal(job.Data, &state))
	require.Equal(t, provider.ReloginProtocol, state.Protocol)
	require.Equal(t, f.target, state.ReviveAccountIdentity)
	require.Empty(t, state.AccountID)
	require.NotEmpty(t, state.CooldownVersion)
	require.NotEmpty(t, job.ExpectedCredentialVersion)
	// The scheduled admission promoted the recorded 401. Its persisted
	// incident digest must match the worker's first read of the provider.
	_, err = f.run(t, job)
	require.ErrorContains(t, err, "等待")
	persisted, err := f.ops.Get(ctx, job.ID)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(persisted.Data, &state))
	require.Equal(t, fixtureArchiveID, state.AccountID)
	require.Equal(t, fixtureOperationID, state.OperationID)
	require.Equal(t, "tokenrouter:"+job.ID+":relogin", state.Key)
}

// TestMaintenanceStoreTracksInPlaceReloginAcrossPause checks the scheduled
// model verification after a restart. Even a successful response cannot
// open an administrator's switch or rewrite the plan's provider list.
func TestMaintenanceStoreTracksInPlaceReloginAcrossPause(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, detail string
		status                int
		complete, disable     bool
		finalStatus           string
	}{
		{name: "complete", outcome: "relogin_succeeded", status: 200, complete: true, finalStatus: "active"},
		{name: "interrupted", outcome: "needs_action", detail: "incomplete", status: 200, finalStatus: "error"},
		{name: "unauthorized", outcome: "needs_action", detail: "relogin_401", status: 401, finalStatus: "error"},
		{name: "disabled during verification", outcome: "skipped", detail: "changed", status: 200, complete: true, disable: true, finalStatus: "disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newReloginDatabase(t)
			store := NewMaintenanceStore(f.db, f.store, time.Minute)
			plan, err := store.SavePlan(ctx, provider.MaintenancePlan{MaintenanceDraft: provider.MaintenanceDraft{
				Name: "relogin", Kind: "relogin", Scope: "providers", ProviderIDs: []int64{61, 62},
				CronExpression: "*/15 * * * *", Enabled: true,
			}, NextRunAt: new(time.Now().Add(time.Minute))})
			require.NoError(t, err)
			runID, err := store.QueueRun(ctx, plan, "manual", time.Now(), nil, []provider.MaintenanceTarget{{ProviderID: 61}, {ProviderID: 62}})
			require.NoError(t, err)
			work, err := store.Claim(ctx)
			require.NoError(t, err)
			guard, err := store.Guard(ctx, 61, 0)
			require.NoError(t, err)
			record, err := f.store.GetByID(ctx, 61)
			require.NoError(t, err)
			state := f.admission(t)
			state.AccountID = ""
			require.NoError(t, store.Finish(ctx, work, provider.MaintenanceUpdate{
				MaintenanceResult: provider.MaintenanceResult{HTTPStatus: 401}, Action: "begin_relogin",
				Guard: guard, CredentialVersion: provider.RefreshCredentialIdentity(record), Relogin: &state,
			}))
			job, err := f.ops.Claim(ctx, operation.Relogin)
			require.NoError(t, err)
			require.Equal(t, provider.RefreshCredentialIdentity(record), job.ExpectedCredentialVersion)
			_, err = f.run(t, job)
			require.ErrorContains(t, err, "等待")

			// Pausing cancels the unsubmitted sibling while the selected operation
			// retains its original UUID and proceeds through the callback.
			plan.Enabled = false
			plan.NextRunAt = nil
			_, err = store.SavePlan(ctx, plan)
			require.NoError(t, err)
			during, err := store.Run(ctx, runID)
			require.NoError(t, err)
			require.Equal(t, job.ID, during.Items[0].OperationID)
			require.Equal(t, "cancelled", during.Items[1].State)
			require.Equal(t, 1, during.Running)
			id, err := f.store.ApplyReloginCredentials(ctx, f.callback(t, "fixture-rotated", "apply-61"))
			require.NoError(t, err)
			require.EqualValues(t, 61, id)
			resumed, err := NewOperationStore(f.db).Claim(ctx, operation.Relogin)
			require.NoError(t, err)
			result, err := f.run(t, resumed)
			require.NoError(t, err)
			require.EqualValues(t, 61, result.ProviderID)
			require.NoError(t, f.ops.Finish(ctx, job.ID, operation.Succeeded, "", result, 0))
			unverified, err := f.store.GetByID(ctx, 61)
			require.NoError(t, err)
			require.Equal(t, provider.StatusError, unverified.Status)
			require.False(t, unverified.Schedulable)

			restarted := NewMaintenanceStore(f.db, f.store, time.Minute)
			service := provider.NewMaintenanceService(restarted, provider.MaintenancePlanOptions{})
			runner := provider.NewMaintenanceRunner(service, restarted, provider.MaintenanceRunnerOptions{
				Load: f.store.GetByID, Operation: f.ops.Get, ActiveOperation: f.ops.Active,
				Acquire: func(context.Context, *provider.Record) (func(), error) { return func() {}, nil },
				Observe: func(ctx context.Context, id int64, _ string) (int, bool, error) {
					assert.EqualValues(t, 61, id)
					if tc.disable {
						_, err := f.db.ExecContext(ctx, "UPDATE providers SET status='disabled' WHERE id=$1", id)
						if err != nil {
							return 0, false, err
						}
					}
					if tc.status == 200 && !tc.complete {
						return tc.status, false, provider.ErrTestAnswerIncomplete
					}
					return tc.status, tc.complete, nil
				},
			})
			// A fresh runner has no in-memory admission data. Its only route
			// to the verification target is the persisted item and receipt.
			require.NoError(t, runner.Start(ctx))
			t.Cleanup(func() {
				stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				require.NoError(t, runner.Stop(stop))
			})
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				detail, err := restarted.Run(ctx, runID)
				require.NoError(c, err)
				require.Equal(c, "finished", detail.Items[0].State)
				require.Equal(c, tc.outcome, detail.Items[0].Outcome)
				require.Equal(c, tc.detail, detail.Items[0].Detail)
				require.Zero(c, detail.Items[0].ReplacementID)
				require.EqualValues(c, 61, detail.Items[0].ProviderID)
			}, 7*time.Second, 50*time.Millisecond)
			updated, err := restarted.Plan(ctx, plan.ID)
			require.NoError(t, err)
			require.Equal(t, []int64{61, 62}, updated.ProviderIDs)
			final, err := f.store.GetByID(ctx, 61)
			require.NoError(t, err)
			require.False(t, final.Schedulable)
			require.Equal(t, tc.finalStatus, final.Status)
		})
	}
}

func TestMaintenanceStoreClearsOnlyTheObserved401(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `
		INSERT INTO providers (id,name,platform,type,status,schedulable,error_message,rate_limit_reset_at)
		VALUES (61,'recovered','openai','oauth','error',FALSE,'Upstream HTTP 401: expired',now()+interval '1 hour'),
		       (62,'changed','openai','oauth','error',TRUE,'Upstream HTTP 401: expired',NULL)`)
	require.NoError(t, err)
	store := NewMaintenanceStore(db, NewProviderStore(nil, db, ProviderStoreOptions{}), time.Minute)
	plan, err := store.SavePlan(ctx, provider.MaintenancePlan{MaintenanceDraft: provider.MaintenanceDraft{
		Name: "复检", Kind: "relogin", Scope: "providers", ProviderIDs: []int64{61, 62}, CronExpression: "*/15 * * * *",
	}})
	require.NoError(t, err)
	runID, err := store.QueueRun(ctx, plan, "manual", time.Now(), nil, []provider.MaintenanceTarget{{ProviderID: 61}, {ProviderID: 62}})
	require.NoError(t, err)
	for range 2 {
		work, err := store.Claim(ctx)
		require.NoError(t, err)
		guard, err := store.Guard(ctx, work.Item.ProviderID, 0)
		require.NoError(t, err)
		if work.Item.ProviderID == 62 {
			_, err := db.ExecContext(ctx, `UPDATE providers SET credentials='{"access_token":"updated"}' WHERE id=62`)
			require.NoError(t, err)
		}
		require.NoError(t, store.Finish(ctx, work, provider.MaintenanceUpdate{
			Guard: guard, Action: "clear_401",
			MaintenanceResult: provider.MaintenanceResult{Outcome: "auth_recovered", HTTPStatus: 200},
		}))
	}
	detail, err := store.Run(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, "auth_recovered", detail.Items[0].Outcome)
	require.Equal(t, "changed", detail.Items[1].Detail)
	var status string
	var stillLimited, schedulable bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT status, rate_limit_reset_at>now(), schedulable FROM providers WHERE id=61").
		Scan(&status, &stillLimited, &schedulable))
	require.Equal(t, "active", status)
	require.True(t, stillLimited)
	require.False(t, schedulable)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT status FROM providers WHERE id=62").Scan(&status))
	require.Equal(t, "error", status)
}

func TestMaintenanceRunnerChecksAllAccountsAndSuspendsOnlyConfirmedWrongAnswer(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `
		INSERT INTO groups (id,name) VALUES (41,'test'),(42,'other');
		INSERT INTO providers (id,name,platform,type) VALUES
			(21,'stable','openai','oauth'),(22,'passes','openai','oauth'),
			(23,'wrong','openai','oauth'),(24,'incomplete','openai','oauth'),(25,'candy-incomplete','openai','oauth');
		INSERT INTO provider_groups (provider_id,group_id) VALUES (21,41),(22,41),(23,41),(24,41),(25,41),(23,42)`)
	require.NoError(t, err)
	store := NewMaintenanceStore(db, NewProviderStore(nil, db, ProviderStoreOptions{}), time.Minute)
	plan, err := store.SavePlan(ctx, provider.MaintenancePlan{MaintenanceDraft: provider.MaintenanceDraft{
		Name: "巡检", Kind: "iq", Scope: "groups", GroupIDs: []int64{41, 42}, Model: "gpt-6-astra", CronExpression: "0 */6 * * *",
	}})
	require.NoError(t, err)
	var targets []provider.MaintenanceTarget
	for id := int64(21); id <= 25; id++ {
		targets = append(targets, provider.MaintenanceTarget{ProviderID: id, GroupID: 41, Model: plan.Model, ActualModel: plan.Model})
	}
	runID, err := store.QueueRun(ctx, plan, "manual", time.Now(), nil, targets)
	require.NoError(t, err)

	service := provider.NewMaintenanceService(store, provider.MaintenancePlanOptions{})
	runner := provider.NewMaintenanceRunner(service, store, provider.MaintenanceRunnerOptions{
		Resolve: func(_ context.Context, _ provider.MaintenanceDraft, item provider.MaintenanceTarget) (provider.MaintenanceTarget, error) {
			return item, nil
		},
		Load: func(_ context.Context, id int64) (*provider.Record, error) {
			return &provider.Record{ID: id, Type: provider.ProviderTypeOAuth, Platform: provider.PlatformOpenAI}, nil
		},
		Acquire:         func(context.Context, *provider.Record) (func(), error) { return func() {}, nil },
		ActiveOperation: NewOperationStore(db).Active,
		Probe: func(_ context.Context, id int64, model string) (provider.StateProbeResult, error) {
			sample := provider.StateProbeResult{
				AccountID: id, Model: model, Verdict: "healthy", MintCompleted: true, ContinueCompleted: true,
				Minted: true, MintStatus: 200, ContinueStatus: 200,
			}
			switch id {
			case 22, 23, 25:
				sample.Verdict, sample.NewTicket = "degraded", true
			case 24:
				sample.ContinueCompleted, sample.Failure = false, "stream_error"
			}
			return sample, nil
		},
		Candy: func(_ context.Context, id int64, _ string) provider.PelicanEvidence {
			switch id {
			case 22:
				return provider.PelicanEvidence{Status: "passed", Answer: "21", HTTPStatus: 200}
			case 23:
				return provider.PelicanEvidence{Status: "suspected", DetailCode: "answer_mismatch", Answer: "18", HTTPStatus: 200}
			}
			return provider.PelicanEvidence{Status: "inconclusive", DetailCode: "incomplete", HTTPStatus: 200}
		},
	})
	require.NoError(t, runner.Start(ctx))
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, runner.Stop(stop))
	})
	require.EventuallyWithT(t, func(check *assert.CollectT) {
		detail, err := store.Run(ctx, runID)
		require.NoError(check, err)
		require.Equal(check, 5, detail.Completed)
		require.Equal(check, "stable", detail.Items[0].Outcome)
		require.Equal(check, "candy_passed", detail.Items[1].Outcome)
		require.Equal(check, "suspended", detail.Items[2].Outcome)
		require.Equal(check, "18", detail.Items[2].Answer)
		require.Equal(check, 200, detail.Items[2].HTTPStatus)
		require.Equal(check, "inconclusive", detail.Items[3].Outcome)
		require.Equal(check, "inconclusive", detail.Items[4].Outcome)
		require.Equal(check, "incomplete", detail.Items[4].Detail)
		require.Equal(check, "candy", detail.Items[4].Stage)
	}, 8*time.Second, 50*time.Millisecond)
	var schedulable int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM providers WHERE id BETWEEN 21 AND 25 AND schedulable").Scan(&schedulable))
	require.Equal(t, 4, schedulable)
	var wrong bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT schedulable FROM providers WHERE id=23").Scan(&wrong))
	require.False(t, wrong)
}
