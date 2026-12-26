package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// maintenance_execution.go leases provider maintenance work and persists
// each probe outcome with its guarded provider change. Leases keep concurrent
// workers from applying two observations to the same provider. An expired
// lease prevents a late worker from publishing a result.
//
// A paused plan may still have a submitted relogin. The item keeps its
// original provider and operation IDs as it advances from waiting to model
// verification. Historical replacement identifiers remain readable for
// review and never become write targets. The transaction commits item and
// run progress before refreshing any changed scheduler snapshot.

const (
	maintenanceLeasePeriod = provider.MaintenanceWorkTimeout + time.Minute
)

// Claim leases the next due item subject to the global worker limit and
// one live lease per original provider. Callers save results with the
// returned lease or let it expire after interruption.
//
// A transaction-scoped lock serializes the capacity check across nodes.
// The selected row and run are read together, including the frozen draft
// and previous observation. Historical replacement identifiers are retained
// solely for the worker's manual review decision.
func (s *MaintenanceStore) Claim(ctx context.Context) (provider.MaintenanceWork, error) {
	var work provider.MaintenanceWork
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return work, err
	}
	// A failed claim must release its transaction advisory lock and leave
	// the previous lease intact for the next maintenance worker.
	defer func() { _ = tx.Rollback() }()
	var acquired bool
	err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('tokenrouter:provider-maintenance-claim', 0))`).Scan(&acquired)
	if err != nil {
		return work, err
	}
	if !acquired {
		return work, provider.ErrMaintenanceIdle
	}
	lease, err := uuid.NewRandom()
	if err != nil {
		return work, err
	}
	err = tx.QueryRowContext(ctx, `
		WITH selected AS (
			SELECT i.id FROM provider_maintenance_items i
			WHERE i.state IN ('queued','running') AND i.next_at <= now()
				AND (i.lease_until IS NULL OR i.lease_until <= now())
				AND (SELECT count(*) FROM provider_maintenance_items WHERE lease_until > now()) < $1
				AND NOT EXISTS (
					SELECT 1 FROM provider_maintenance_items active WHERE active.lease_until > now()
						AND active.provider_id = i.provider_id
				)
			ORDER BY i.next_at, i.id LIMIT 1 FOR UPDATE OF i SKIP LOCKED
		)
		UPDATE provider_maintenance_items i SET state='running', started_at=COALESCE(started_at,now()), lease=$2,
			lease_until=now()+($3::bigint * interval '1 second')
		FROM selected WHERE i.id=selected.id RETURNING i.id, i.run_id, i.started_at`,
		provider.MaintenanceWorkers, lease, int(maintenanceLeasePeriod/time.Second)).Scan(&work.ID, &work.RunID, &work.StartedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return work, provider.ErrMaintenanceIdle
	}
	if err != nil {
		return work, err
	}
	work.Lease = lease.String()
	work.Item, err = scanMaintenanceItem(tx.QueryRowContext(ctx,
		"SELECT "+maintenanceItemColumns+" FROM provider_maintenance_items i WHERE i.id=$1", work.ID))
	if err != nil {
		return work, err
	}
	var draft, observed []byte
	err = tx.QueryRowContext(ctx, `UPDATE provider_maintenance_runs r
		SET status='running', started_at=COALESCE(r.started_at,now())
		FROM provider_maintenance_items i WHERE r.id=i.run_id AND i.id=$1
		RETURNING COALESCE(r.plan_id,0), r.plan_revision, r.draft, r.trigger, i.observed`, work.ID).
		Scan(&work.Plan.ID, &work.Plan.Revision, &draft, &work.Trigger, &observed)
	if err != nil {
		return work, err
	}
	if err := errors.Join(json.Unmarshal(draft, &work.Plan.MaintenanceDraft), json.Unmarshal(observed, &work.Guard)); err != nil {
		return work, err
	}
	return work, tx.Commit()
}

// Finish commits an observed action and its item outcome under the live
// lease. A plan edit invalidates work before operation submission. Once a
// relogin is attached, the original item tracks it through verification.
//
// The plan and item locks precede conditional provider changes. If the
// lease expires before saving progress, rollback also cancels the provider
// write. Only a committed change publishes a fresh scheduler snapshot,
// keeping failed and interrupted observations invisible to new requests.
func (s *MaintenanceStore) Finish(ctx context.Context, work provider.MaintenanceWork, update provider.MaintenanceUpdate) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// Roll back the operation link together with its provider update if
	// the lease expires or the run cannot record the same outcome.
	defer func() { _ = tx.Rollback() }()
	// A single recheck uses the frozen draft. Recurring plans must still
	// match the current revision until an operation has been submitted.
	plan := work.Plan
	if work.Trigger != provider.MaintenancePelican {
		plan, err = readMaintenancePlan(ctx, tx, work.Plan.ID, true)
		if err != nil {
			return err
		}
	}
	item, err := scanMaintenanceItem(tx.QueryRowContext(ctx, "SELECT "+maintenanceItemColumns+`
		FROM provider_maintenance_items i WHERE i.id=$1 AND i.run_id=$2 AND i.state='running'
			AND i.lease=$3::uuid AND i.lease_until>clock_timestamp() FOR UPDATE`, work.ID, work.RunID, work.Lease))
	if errors.Is(err, sql.ErrNoRows) {
		return provider.ErrMaintenanceChanged
	}
	if err != nil {
		return err
	}
	if plan.Revision != work.Plan.Revision && item.OperationID == "" {
		return provider.ErrMaintenanceChanged
	}
	changedID, err := s.applyMaintenanceUpdate(ctx, tx, work, &item, &update)
	if err != nil {
		return err
	}
	if err := saveMaintenanceUpdate(ctx, tx, work, item, update); err != nil {
		return err
	}
	if err := finalizeMaintenanceRuns(ctx, tx, work.Plan.ID, work.RunID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Only committed health changes belong in the scheduler cache. Polling
	// a pending relogin changes the item alone and needs no publication.
	if changedID > 0 {
		s.providers.afterChangeDetached(ctx, changedID)
	}
	return nil
}

// saveMaintenanceUpdate persists progress without changing account bindings.
// Missing observations and probe evidence retain the previous values across
// polling rounds. A final outcome releases the lease and records completion.
//
// The lease must still be live at this write, even after a successful
// provider change earlier in the transaction. Returning a conflict lets the
// owner roll back both changes together so another worker can retry.
func saveMaintenanceUpdate(ctx context.Context, tx *sql.Tx, work provider.MaintenanceWork, item provider.MaintenanceItem, update provider.MaintenanceUpdate) error {
	result := update.MaintenanceResult
	if result.Stage == "" {
		result.Stage = item.Stage
	}
	if result.Probe == nil {
		result.Probe = item.Probe
	}
	result.AuthHTTPStatus = item.AuthHTTPStatus
	if item.Stage == "auth" && result.HTTPStatus != 0 {
		result.AuthHTTPStatus = result.HTTPStatus
	}
	state := "queued"
	if result.Outcome != "" {
		state = "finished"
	} else if item.OperationID != "" {
		state = "running"
	}
	guard := update.Guard
	if guard.Revision == 0 {
		guard = work.Guard
	}
	observed, err := json.Marshal(guard)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	var next *time.Time
	if !update.RetryAt.IsZero() {
		next = &update.RetryAt
	}
	saved, err := tx.ExecContext(ctx, `
		UPDATE provider_maintenance_items
		SET stage=$3, state=$4, result=$5, observed=$6, operation_id=NULLIF($7,'')::uuid,
			next_at=COALESCE($8::timestamptz,now()), lease=NULL, lease_until=NULL,
			finished_at=CASE WHEN $4='finished' THEN now() END
		WHERE id=$1 AND lease=$2::uuid AND lease_until>clock_timestamp()`,
		work.ID, work.Lease, result.Stage, state, string(raw), string(observed), item.OperationID, next)
	if err != nil {
		return err
	}
	count, err := saved.RowsAffected()
	if err == nil && count != 1 {
		return provider.ErrMaintenanceChanged
	}
	return err
}
