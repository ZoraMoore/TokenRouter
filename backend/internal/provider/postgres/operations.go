package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
)

// operations.go persists provider job admission, worker checkpoints and
// administrator-visible progress. The partial unique index permits one active
// job per provider. A concurrent insert returns that job with its original
// identity, even if the new request supplied different admission evidence.
//
// A relogin has two checkpoint writers. The worker records remote progress
// while the credential callback records the applied credential version in
// the same transaction as its provider update. Preserving that receipt across
// worker saves covers callbacks that finish before the submission response
// reaches the worker. Other operation kinds replace their checkpoints directly.

const (
	jobFields = "id, provider_id, provider_name, group_id, group_ids, kind, state, stage, message, checkpoint, result, expected_credential_version"
)

// OperationStore persists provider operations and restricts claims to local capabilities.
type OperationStore struct {
	db *sql.DB // shared operation database
	// A node without a Revive key can retire historical checkpoints while
	// leaving current operations untouched for a configured worker.
	excludedReloginProtocol string
}

type jobScanner interface {
	Scan(...any) error
}

// NewOperationStore 使用应用连接池读写管理员任务。
func NewOperationStore(db *sql.DB) *OperationStore {
	return &OperationStore{db: db}
}

// WithoutRevive returns a store that excludes current relogins from worker
// claims. Admission reads, ordinary traffic jobs and manual review of
// incompatible checkpoints remain available on an unconfigured node.
func (s *OperationStore) WithoutRevive() *OperationStore {
	return &OperationStore{db: s.db, excludedReloginProtocol: strconv.Itoa(provider.ReloginProtocol)}
}

// Enqueue 复用同账号的在途任务，返回记录供调用方核对操作类型和分组。
func (s *OperationStore) Enqueue(ctx context.Context, job operation.Job) (operation.Job, error) {
	return enqueueOperation(ctx, s.db, job)
}

// enqueueOperation inserts an operation together with its initial checkpoint.
// Scheduled work supplies its enclosing transaction so the maintenance item
// and its operation reference commit together. Manual requests use the pool.
//
// An active provider conflict returns the existing row without changing its
// checkpoint or UUID. That preserves the first accepted identity and the
// remote idempotency key derived from that UUID when concurrent submissions
// finish their previews in a different order.
func enqueueOperation(ctx context.Context, exec providerRowQueryer, job operation.Job) (operation.Job, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return operation.Job{}, err
	}
	// The checkpoint belongs to the initial insert so a crash immediately
	// after admission cannot lose the binding selected for this job.
	row := exec.QueryRowContext(ctx, `
		INSERT INTO provider_operations (id, provider_id, provider_name, group_id, group_ids, kind, state, expected_credential_version, checkpoint)
		VALUES ($1, $2, $3, $4, COALESCE($5::bigint[], ARRAY[]::bigint[]), $6, 'queued', $7, COALESCE(NULLIF($8,'')::jsonb, '{}'::jsonb))
		ON CONFLICT (provider_id) WHERE state IN ('queued', 'running')
		DO UPDATE SET provider_id = EXCLUDED.provider_id
		RETURNING `+jobFields, id, job.ProviderID, job.ProviderName, job.GroupID, pq.Array(job.GroupIDs), job.Kind, job.ExpectedCredentialVersion, string(job.Data))
	return scanJob(row)
}

// Active 查询同一账号当前的任务，在外部资料核验前可复用该任务。
func (s *OperationStore) Active(ctx context.Context, providerID int64) (operation.Job, error) {
	return activeOperation(ctx, s.db, providerID)
}

func activeOperation(ctx context.Context, exec providerRowQueryer, providerID int64) (operation.Job, error) {
	return scanJob(exec.QueryRowContext(ctx, `SELECT `+jobFields+`
		FROM provider_operations WHERE provider_id = $1 AND state IN ('queued', 'running')`, providerID))
}

// Claim resumes a due operation under the caller's lock for this kind.
// Nodes without a Revive key leave supported relogins to configured nodes.
// Unversioned legacy rows are still eligible for manual review.
func (s *OperationStore) Claim(ctx context.Context, kind operation.Kind) (operation.Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `
		UPDATE provider_operations SET state = 'running', message = ''
		WHERE id = (
			SELECT id FROM provider_operations
			WHERE kind = $1 AND state IN ('queued', 'running') AND next_at <= now()
				AND ($2::text = '' OR kind <> 'relogin' OR checkpoint->>'protocol' IS DISTINCT FROM $2)
			ORDER BY next_at, created_at, id LIMIT 1
		)
		RETURNING `+jobFields, kind, s.excludedReloginProtocol))
}

// SaveCheckpoint advances a running job while retaining a committed apply
// receipt. A missing or finished job rejects the save, so the caller cannot
// proceed to its next external action after losing ownership.
//
// Revive can send credentials while a worker still awaits the accepted
// response. The row update merges the receipt from the latest locked value,
// preventing a delayed worker from erasing the version needed to distinguish
// an applied callback from a newer authorization.
func (s *OperationStore) SaveCheckpoint(ctx context.Context, id, stage string, data json.RawMessage) error {
	// Only the credential transaction owns the receipt. Worker snapshots may
	// predate that transaction or contain an earlier view of the same row.
	updated, err := s.db.ExecContext(ctx, `
		UPDATE provider_operations SET stage = $2, checkpoint = CASE
			WHEN kind = 'relogin' AND checkpoint ? 'receipt'
				THEN jsonb_set($3::jsonb, '{receipt}', checkpoint->'receipt')
			ELSE $3::jsonb END
		WHERE id = $1 AND state = 'running'`, id, stage, string(data))
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err == nil && count != 1 {
		return operation.ErrNotFound
	}
	return err
}

// Finish 写入显示结果和下一次轮询时间。
func (s *OperationStore) Finish(ctx context.Context, id string, state operation.State, message string, result operation.Result, delay time.Duration) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE provider_operations SET state = $2, message = $3, result = $4::jsonb,
			next_at = now() + ($5::bigint * INTERVAL '1 millisecond')
		WHERE id = $1 AND state = 'running'`, id, state, message, string(raw), delay.Milliseconds())
	return err
}

// Get 读取保存的处理进度。
func (s *OperationStore) Get(ctx context.Context, id string) (operation.Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, "SELECT "+jobFields+" FROM provider_operations WHERE id = $1", id))
}

// List 返回最近的任务，按账号筛选时也显示已重登到该账号的记录。
func (s *OperationStore) List(ctx context.Context, providerID int64) ([]operation.Job, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+jobFields+` FROM provider_operations
		WHERE $1::bigint = 0 OR provider_id = $1 OR result->>'provider_id' = ($1::bigint)::text
		ORDER BY created_at DESC, id LIMIT 100`, providerID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	jobs := make([]operation.Job, 0)
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func scanJob(row jobScanner) (operation.Job, error) {
	var job operation.Job
	var result []byte
	err := row.Scan(&job.ID, &job.ProviderID, &job.ProviderName, &job.GroupID, pq.Array(&job.GroupIDs), &job.Kind, &job.State,
		&job.Stage, &job.Message, &job.Data, &result, &job.ExpectedCredentialVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return operation.Job{}, operation.ErrNotFound
	}
	if err != nil {
		return operation.Job{}, err
	}
	return job, json.Unmarshal(result, &job.Result)
}
