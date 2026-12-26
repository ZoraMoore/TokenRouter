package postgres

import (
	"context"
	"encoding/json"

	entsql "entgo.io/ent/dialect/sql"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	dbprovider "github.com/TokenFlux/TokenRouter/ent/provider"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
)

// relogin.go updates one existing provider under a row lock. The OAuth
// callback patches only validated credential keys in PostgreSQL. Business
// settings nested in credentials stay in the original JSONB object, while
// counters, cost multipliers, membership rows and expiry policies remain
// outside the write set. An absent provider always stops the transaction.
//
// A successful callback commits the grant version, job receipt and scheduler
// event together. The worker then checks the receipt against the same row
// before clearing a specific authentication error. Snapshot publication
// follows commit so a disconnected caller cannot expose a rolled-back grant.

// HasDuplicateReloginIdentity detects another live owner of the selected
// complete membership. The query returns only existence, so an email search
// can never supply a new provider ID to the relogin worker.
func (r *ProviderStore) HasDuplicateReloginIdentity(ctx context.Context, target provider.ReviveAccountIdentity) (bool, error) {
	return r.client.Provider.Query().Where(
		dbprovider.DeletedAtIsNil(), dbprovider.IDNEQ(target.ProviderID), dbprovider.ParentProviderIDIsNil(),
		dbprovider.PlatformEQ(provider.PlatformOpenAI), dbprovider.TypeEQ(provider.ProviderTypeOAuth),
		func(s *entsql.Selector) {
			s.Where(entsql.P(func(b *entsql.Builder) {
				b.WriteString("lower(btrim(credentials ->> 'email')) = ").Arg(target.Email)
				b.WriteString(" AND btrim(credentials ->> 'chatgpt_account_id') = ").Arg(target.WorkspaceID)
				b.WriteString(" AND btrim(credentials ->> 'chatgpt_user_id') = ").Arg(target.ChatGPTUserID)
			}))
		},
	).Exist(ctx)
}

// ReloginAppliedVersion looks up a callback that raced a worker claim.
// Both the operation UUID and provider ID must match. No receipt returns
// an empty version, keeping previous or concurrent grants ineligible.
func (r *ProviderStore) ReloginAppliedVersion(ctx context.Context, jobID string, id int64) (string, error) {
	var version string
	err := postgresinfra.ScanSingleRow(ctx, r.sql, `SELECT COALESCE(checkpoint#>>'{receipt,version}', '')
		FROM provider_operations WHERE id=$1 AND provider_id=$2 AND kind='relogin'`, []any{jobID, id}, &version)
	return version, err
}

// ApplyReloginCredentials compares a credential callback with the locked
// provider and operation. The provider lock comes first to match scheduled
// admission. Neither a missing provider nor a different membership permits
// a fallback write. The returned ID comes from the locked provider row.
//
// A repeated callback with a matching receipt succeeds without another
// provider update. The first write patches only OAuth fields and records
// the resulting generation in the operation checkpoint. Both writes share
// the event transaction so an interrupted response can safely replay.
func (r *ProviderStore) ApplyReloginCredentials(ctx context.Context, update provider.ReloginCredentialUpdate) (int64, error) {
	id := update.ProviderID()
	err := r.mutateRelogin(ctx, id, func(client *dbent.Client, current *provider.Record) (bool, error) {
		job, err := lockReloginJob(ctx, client, id)
		if err != nil {
			return false, err
		}
		patch, receipt, err := update.Prepare(current, job, r.options.Now())
		if err != nil || patch == nil {
			return false, err
		}
		payload, err := json.Marshal(patch)
		if err != nil {
			return false, err
		}
		// Merge directly into the locked JSONB value. Re-encoding the complete
		// Go map could change numeric precision in unrelated model configuration.
		if _, err := client.ExecContext(ctx, `UPDATE providers
			SET credentials=credentials || $2::jsonb, updated_at=now()
			WHERE id=$1 AND deleted_at IS NULL`, current.ID, string(payload)); err != nil {
			return false, err
		}
		if job != nil && receipt != nil {
			data, err := json.Marshal(receipt)
			if err != nil {
				return false, err
			}
			// Only the locked operation receives the receipt. The worker may
			// subsequently advance its stage without losing this callback evidence.
			if _, err := client.ExecContext(ctx, `UPDATE provider_operations
				SET checkpoint=jsonb_set(checkpoint, '{receipt}', $2::jsonb)
				WHERE id=$1`, job.ID, string(data)); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// lockReloginJob selects the active operation after locking the provider.
// In its absence, retain the latest relogin as a fence for late callbacks.
// A failed or timed-out job must not turn into an independent authorization
// just because the worker released the active-operation slot.
//
// A completed job can still acknowledge the exact applied grant after the
// HTTP replay record expires. A provider with no relogin history can receive
// a standalone credential update guarded by the original row observation.
func lockReloginJob(ctx context.Context, client *dbent.Client, id int64) (*operation.Job, error) {
	rows, err := client.QueryContext(ctx, `SELECT `+jobFields+` FROM provider_operations
		WHERE provider_id=$1 AND (state IN ('queued','running') OR kind='relogin')
		ORDER BY (state IN ('queued','running')) DESC, created_at DESC, id DESC
		LIMIT 1 FOR UPDATE`, id)
	if err != nil {
		return nil, err
	}
	// Close this result before reusing the same transaction connection for
	// the credential patch. PostgreSQL retains its row lock through commit.
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return nil, rows.Err()
	}
	job, err := scanJob(rows)
	if err != nil {
		return nil, err
	}
	return &job, rows.Err()
}

// RecoverRelogin rechecks the applied generation and original incident under
// the provider lock. It clears the primary error and, only when matched,
// the original authentication cooldown. Quota, overload, model limits and
// the scheduling switch remain outside this update.
func (r *ProviderStore) RecoverRelogin(ctx context.Context, state provider.ReloginCheckpoint) error {
	return r.mutateRelogin(ctx, state.ProviderID, func(client *dbent.Client, current *provider.Record) (bool, error) {
		clearError, clearCooldown, err := state.Recovery(current)
		if err != nil || !clearError && !clearCooldown {
			return false, err
		}
		update := client.Provider.UpdateOneID(current.ID)
		if clearError {
			update.SetStatus(provider.StatusActive).SetErrorMessage("")
		}
		if clearCooldown {
			update.ClearTempUnschedulableUntil().ClearTempUnschedulableReason()
		}
		return true, update.Exec(ctx)
	})
}

// mutateRelogin owns one provider mutation and its scheduler publication.
// The callback receives a freshly locked nondeleted record, and returns
// whether it made a change. A replay leaves the transaction read-only and
// produces no new event.
//
// Row updates and the outbox event must commit together. When either fails,
// the deferred rollback also discards the callback's checkpoint receipt.
// Only after commit can the scheduler reread the updated provider, using
// a bounded context independent of an interrupted HTTP response.
func (r *ProviderStore) mutateRelogin(ctx context.Context, id int64, mutate func(*dbent.Client, *provider.Record) (bool, error)) error {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	// All early exits release locks and discard any partial callback or
	// publication work. A completed commit leaves nothing to roll back.
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	entity, err := client.Provider.Query().Where(dbprovider.IDEQ(id), dbprovider.DeletedAtIsNil()).ForUpdate().Only(ctx)
	if dbent.IsNotFound(err) {
		return provider.ErrProviderNotFound
	}
	if err != nil {
		return err
	}
	changed, err := mutate(client, r.recordFromEntity(entity))
	if err != nil || !changed {
		return err
	}
	// The event points at the existing provider. Group membership is unchanged
	// and the scheduler rereads the same ID after the transaction commits.
	if err := r.publish(ctx, client, id, nil); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.afterChangeDetached(ctx, id)
	return nil
}
