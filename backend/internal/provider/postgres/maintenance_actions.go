package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
)

// maintenance_actions.go checks observed provider state under a row lock
// before committing a maintenance action. Rechecks, relogin and scheduled
// model tests can overlap with administrator changes. The provider revision,
// authentication digest and group membership identify the observation the
// worker is allowed to act on.
//
// A confirmed authentication failure attaches one operation to the same
// provider. The initial checkpoint, item link and any promotion of a temporary
// 401 share the enclosing transaction. A verified response clears only that
// authentication incident, leaving the scheduling switch and unrelated
// cooldowns under their existing owners.

type maintenanceAccount struct {
	record provider.Record
	guard  provider.MaintenanceGuard
}

// Guard 获取作答前的身份、账号状态和分组信息，供写入时复核。
func (s *MaintenanceStore) Guard(ctx context.Context, id, groupID int64) (provider.MaintenanceGuard, error) {
	account, err := readMaintenanceAccount(ctx, s.db, id, groupID, false)
	return account.guard, err
}

func readMaintenanceAccount(ctx context.Context, exec providerRowQueryer, id, groupID int64, lock bool) (maintenanceAccount, error) {
	var account maintenanceAccount
	account.record.ID = id
	query := `SELECT pelican_candy_revision, platform, type, parent_provider_id, status, schedulable, expires_at,
		COALESCE(error_message,''), COALESCE(temp_unschedulable_reason,''), temp_unschedulable_until,
		rate_limit_reset_at, overload_until
		FROM providers WHERE id=$1 AND deleted_at IS NULL`
	if lock {
		query += " FOR UPDATE"
	}
	var rate, overload *time.Time
	record := &account.record
	err := exec.QueryRowContext(ctx, query, id).Scan(&account.guard.Revision, &record.Platform, &record.Type,
		&record.ParentProviderID, &record.Status, &record.Schedulable, &record.ExpiresAt, &record.ErrorMessage,
		&record.TempUnschedulableReason, &record.TempUnschedulableUntil, &rate, &overload)
	if errors.Is(err, sql.ErrNoRows) {
		return account, provider.ErrMaintenanceNotFound
	}
	if err != nil {
		return account, err
	}
	account.guard.SchedulingClosed = !record.Schedulable
	raw, err := json.Marshal([]any{record.ErrorMessage, record.TempUnschedulableReason, record.TempUnschedulableUntil, record.ExpiresAt, rate, overload})
	if err != nil {
		return account, err
	}
	digest := sha256.Sum256(raw)
	account.guard.AuthVersion = hex.EncodeToString(digest[:])
	if groupID == 0 {
		return account, nil
	}
	query = `SELECT g.updated_at, pg.created_at FROM groups g JOIN provider_groups pg ON pg.group_id=g.id
		WHERE pg.provider_id=$1 AND g.id=$2 AND g.status='active' AND g.deleted_at IS NULL`
	if lock {
		query += " FOR SHARE OF g, pg"
	}
	err = exec.QueryRowContext(ctx, query, id, groupID).Scan(&account.guard.GroupVersion, &account.guard.MembershipAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = provider.ErrMaintenanceNotFound
	}
	return account, err
}

// applyMaintenanceUpdate checks the lease owner's observation before
// executing an action against the original provider. The caller owns the
// surrounding transaction and publishes any changed record after commit.
//
// A model response cannot authorize an update after administrator edits,
// membership changes or a different cooldown. Work without an observation
// changes only item progress. A successful authentication check never opens
// a disabled scheduling switch or redirects a plan to another provider.
func (s *MaintenanceStore) applyMaintenanceUpdate(ctx context.Context, tx *sql.Tx, work provider.MaintenanceWork, item *provider.MaintenanceItem, update *provider.MaintenanceUpdate) (int64, error) {
	if update.Guard.Revision == 0 {
		return 0, nil
	}
	id, group := item.ProviderID, item.GroupID
	current, err := readMaintenanceAccount(ctx, tx, id, group, true)
	markChanged := func() {
		update.Stage, update.Outcome, update.Detail, update.Action = item.Stage, "skipped", "changed", ""
		if work.Trigger == provider.MaintenancePelican {
			update.Outcome = "inconclusive"
			if current.guard.SchedulingClosed {
				update.Detail = "already_disabled"
			}
		}
	}
	if errors.Is(err, provider.ErrMaintenanceNotFound) || err == nil && !update.Guard.Matches(current.guard) {
		markChanged()
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if current.record.ExpiresAt != nil && !s.providers.options.Now().Before(*current.record.ExpiresAt) {
		markChanged()
		return 0, nil
	}
	var changed bool
	switch update.Action {
	case "join_relogin", "begin_relogin":
		changed, err = s.attachMaintenanceRelogin(ctx, tx, work, item, update, current)
	case "clear_401":
		changed, err = clearMaintenance401(ctx, tx, &current.record, update)
	case "record_401":
		changed, err = s.recordMaintenance401(ctx, tx, &current.record)
	case "relogin_401":
		changed, err = setMaintenance401(ctx, tx, id, update)
	case "suspend":
		changed, err = s.suspendMaintenanceAccount(ctx, tx, id, group, current.guard)
		if !changed && err == nil {
			markChanged()
		}
		// A group suspension writes its own membership event. Avoid publishing
		// a second provider event for that same committed change.
		if changed && group > 0 {
			return id, err
		}
	}
	if !changed || err != nil {
		return 0, err
	}
	if err := s.providers.enqueue(ctx, tx, ProviderChanged, &id, nil, nil); err != nil {
		return 0, err
	}
	return id, nil
}

// attachMaintenanceRelogin joins an existing job or queues the complete
// membership observed by a scheduled 401 probe. The provider lock and the
// active-operation index prevent two independent logins for the same row.
//
// Only a newly admitted relogin may promote an expired authentication pause
// to the persistent 401 recorded in its checkpoint. A concurrent manual job
// keeps its original checkpoint. The enclosing transaction stores the item
// link with the operation so a restart resumes the same UUID.
func (s *MaintenanceStore) attachMaintenanceRelogin(ctx context.Context, tx *sql.Tx, work provider.MaintenanceWork, item *provider.MaintenanceItem, update *provider.MaintenanceUpdate, current maintenanceAccount) (bool, error) {
	if !current.record.AllowsMaintenanceAuthCheck() || !provider.HasMaintenance401(&current.record) {
		markMaintenanceChanged(update)
		return false, nil
	}
	job, err := activeOperation(ctx, tx, item.ProviderID)
	created := false
	if errors.Is(err, operation.ErrNotFound) {
		if update.Action == "join_relogin" {
			deferMaintenanceRelogin(update, s.providers.options.Now())
			return false, nil
		}
		if update.CredentialVersion == "" || update.Relogin == nil || update.Relogin.ProviderID != item.ProviderID {
			markMaintenanceChanged(update)
			return false, nil
		}
		if work.Trigger == provider.MaintenanceSchedule {
			blocked, err := previousMaintenanceReloginFailed(ctx, tx, item.ProviderID, current.guard.Revision)
			if err != nil {
				return false, err
			}
			if blocked {
				update.Outcome, update.Detail = "needs_action", "previous_relogin_failed"
				return false, nil
			}
		}
		// Persist the membership seen by the probe together with its credential
		// version before the job can become visible to another worker.
		data, marshalErr := json.Marshal(update.Relogin)
		if marshalErr != nil {
			return false, marshalErr
		}
		job, err = enqueueOperation(ctx, tx, operation.Job{
			Kind: operation.Relogin, ProviderID: item.ProviderID, ProviderName: item.ProviderName,
			ExpectedCredentialVersion: update.CredentialVersion, Data: data,
		})
		created = true
	}
	if err != nil {
		return false, err
	}
	if job.Kind != operation.Relogin {
		deferMaintenanceRelogin(update, s.providers.options.Now())
		return false, nil
	}
	item.OperationID = job.ID
	update.Stage, update.Outcome, update.Detail = "relogin", "", job.Message
	if created && current.record.Status != provider.StatusError {
		return setMaintenance401(ctx, tx, item.ProviderID, update)
	}
	return false, nil
}

// previousMaintenanceReloginFailed suppresses another automatic attempt for
// the same observed provider revision. Both login and verification failures
// now belong to the selected provider's original maintenance item.
func previousMaintenanceReloginFailed(ctx context.Context, tx *sql.Tx, id, revision int64) (bool, error) {
	var blocked bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM provider_maintenance_items WHERE provider_id=$1
			AND stage IN ('relogin','verify') AND state='finished' AND operation_id IS NOT NULL
			AND (observed->>'Revision')::bigint=$2 AND result->>'outcome' IN ('failed','needs_action')
	)`, id, revision).Scan(&blocked)
	return blocked, err
}

func markMaintenanceChanged(update *provider.MaintenanceUpdate) {
	*update = provider.MaintenanceUpdate{MaintenanceResult: provider.MaintenanceResult{Outcome: "skipped", Detail: "changed"}}
}

func deferMaintenanceRelogin(update *provider.MaintenanceUpdate, now time.Time) {
	update.Detail = "operation_wait"
	update.RetryAt = now.Add(15 * time.Second)
}

// clearMaintenance401 recovers a confirmed authentication incident. A later
// temporary window or a nonauthentication pause stays in place. The caller
// holds the original provider lock and has rechecked the probe guard.
func clearMaintenance401(ctx context.Context, tx *sql.Tx, record *provider.Record, update *provider.MaintenanceUpdate) (bool, error) {
	if !provider.HasMaintenance401(record) {
		markMaintenanceChanged(update)
		return false, nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE providers SET updated_at=now(),
		status=CASE WHEN status='error' THEN 'active' ELSE status END,
		error_message=CASE WHEN status='error' THEN '' ELSE error_message END,
		temp_unschedulable_until=CASE WHEN $2 THEN NULL ELSE temp_unschedulable_until END,
		temp_unschedulable_reason=CASE WHEN $2 THEN NULL ELSE temp_unschedulable_reason END
		WHERE id=$1`, record.ID, !update.KeepCooldown && provider.HasMaintenance401Cooldown(record))
	return err == nil, err
}

// setMaintenance401 records the confirmed rejection without reopening or
// closing the scheduling switch. The returned revision identifies this
// incident for subsequent automatic-attempt suppression.
func setMaintenance401(ctx context.Context, tx *sql.Tx, id int64, update *provider.MaintenanceUpdate) (bool, error) {
	err := tx.QueryRowContext(ctx, `UPDATE providers SET status='error', error_message=$2, updated_at=now()
		WHERE id=$1 RETURNING pelican_candy_revision`, id, provider.Maintenance401Message).Scan(&update.Guard.Revision)
	return err == nil, err
}

// recordMaintenance401 adds a temporary authentication pause to an active
// provider. An existing pause or disabled switch wins the conditional
// write, preserving the administrator's decision or another health window.
func (s *MaintenanceStore) recordMaintenance401(ctx context.Context, tx *sql.Tx, record *provider.Record) (bool, error) {
	result, err := tx.ExecContext(ctx, `UPDATE providers SET temp_unschedulable_until=now()+($2::bigint * interval '1 second'),
		temp_unschedulable_reason=$3, updated_at=now()
		WHERE id=$1 AND status='active' AND schedulable
			AND (temp_unschedulable_until IS NULL OR temp_unschedulable_until<=now())`,
		record.ID, int(s.cooldown/time.Second), provider.Maintenance401Message)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

func (s *MaintenanceStore) suspendMaintenanceAccount(ctx context.Context, tx *sql.Tx, id, groupID int64, guard provider.MaintenanceGuard) (bool, error) {
	if groupID > 0 {
		return s.providers.DisableAfterCandyAnswer(ctx, tx, id, groupID, guard.Revision, guard.MembershipAt)
	}
	result, err := tx.ExecContext(ctx, `UPDATE providers SET schedulable=false, updated_at=now()
		WHERE id=$1 AND pelican_candy_revision=$2 AND schedulable AND status='active' AND deleted_at IS NULL`, id, guard.Revision)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}
