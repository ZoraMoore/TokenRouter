package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
)

// relogin.go coordinates an in-place OAuth relogin for one OpenAI provider.
// Manual selection and scheduled rechecks freeze the complete local membership
// before queueing work. Archive discovery also checks the provider binding,
// since the same email and user can belong to several workspaces. Resume never
// derives a new target from a changed provider or a historical replacement.
//
// The worker saves the submission key before sending the request. A lost
// acknowledgement reuses the same body and key, even when the callback has
// already saved the credentials. Once an operation ID is durable, retries poll
// its validated status path. Remote success advances to local verification,
// where a concurrent authorization or a new health incident takes precedence.

const (
	// ReloginProtocol identifies checkpoints that only permit credential updates
	// on the provider selected at admission. Older jobs require manual review.
	ReloginProtocol = 2
	ReloginMode     = "update_credentials"

	// The first claim starts the retry budget so large batches can wait for a
	// worker without spending their allowance for external login and verification.
	reloginTimeout   = 30 * time.Minute
	reloginPreflight = "relogin_preflight"
	reloginSubmit    = "relogin_submit"
	reloginPoll      = "relogin_poll"
	reloginVerify    = "relogin_verify"

	// Maintenance401Message identifies a confirmed scheduled rejection when
	// the previous authentication cooldown has matured into a persistent error.
	Maintenance401Message = "Upstream HTTP 401: authentication rejected"
)

var (
	// ErrReloginTargetChanged asks the worker to repeat read-only preflight
	// for diagnostics while terminating the current job on its original target.
	ErrReloginTargetChanged = operation.Failure("RELOGIN_TARGET_CHANGED：ReviveToken 绑定已改变，请重新预检")

	// Archive and operation identifiers share the remote service's fixed
	// format. The anchored error forms distinguish upstream authentication
	// errors from other failures that merely mention a previous 401.
	reviveIDPattern   = regexp.MustCompile("^[0-9a-f]{32}$")
	relogin401Pattern = regexp.MustCompile(`^(?:token revoked \(401\)|unauthorized \(401\)|authentication failed \(401\)|oauth 401(?: \(no refresh_token\))?|upstream (?:http |status )?401)(?:$|[: .])`)
)

// ReloginService validates memberships and resumes durable credential-only jobs.
type ReloginService struct {
	providers reloginRepository // original provider storage
	remote    ReviveToken       // external login service
	tokens    AccessTokenCache  // shared credential cache
}

// reloginRepository reads the selected record and conditionally recovers its authentication state.
type reloginRepository interface {
	// GetByID reads the original provider with its current credentials.
	GetByID(context.Context, int64) (*Record, error)
	// ListShadowsByParent checks eligibility for the independent account workflow.
	ListShadowsByParent(context.Context, int64) ([]*Record, error)
	// HasDuplicateReloginIdentity checks for another live provider with the same membership.
	HasDuplicateReloginIdentity(context.Context, ReviveAccountIdentity) (bool, error)
	// ReloginAppliedVersion reads the receipt committed for this exact job.
	// An empty version means that no callback has committed its credential
	// patch yet, even if another writer changed the record.
	ReloginAppliedVersion(context.Context, string, int64) (string, error)
	// RecoverRelogin clears only the observed authentication incident under a row
	// lock. The caller supplies the verified checkpoint and must retry storage
	// failures against the same provider.
	RecoverRelogin(context.Context, ReloginCheckpoint) error
}

// ReviveAccount describes one archive. Some deployments return the workspace
// under its upstream name, so both spellings must agree when supplied.
type ReviveAccount struct {
	ID               string `json:"id"`                 // archive identifier alias
	AccountID        string `json:"account_id"`         // canonical archive identifier
	Email            string `json:"email"`              // complete account email
	WorkspaceID      string `json:"workspace_id"`       // upstream workspace identifier
	ChatGPTAccountID string `json:"chatgpt_account_id"` // alternative workspace spelling
	ChatGPTUserID    string `json:"chatgpt_user_id"`    // upstream user identifier
	// CredentialSaved is optional on list responses. An explicit false on the
	// archive excludes it from automatic login even when its identity matches.
	CredentialSaved *bool             `json:"credentials_saved,omitempty"`
	PoolState       string            `json:"pool_state"`     // optional remote binding status
	ProviderID      *int64            `json:"provider_id"`    // selected provider binding
	LastOperation   *ReviveOperation  `json:"last_operation"` // latest archive operation
	Operations      []ReviveOperation `json:"operations"`     // observed archive operations
}

// ReviveAccountIdentity pins a local provider to one complete upstream membership.
type ReviveAccountIdentity struct {
	ProviderID    int64  `json:"provider_id"`        // original provider identifier
	Email         string `json:"email"`              // canonical account email
	WorkspaceID   string `json:"chatgpt_account_id"` // complete upstream workspace
	ChatGPTUserID string `json:"chatgpt_user_id"`    // upstream user identifier
}

// ReviveOperation describes a submission acknowledgement or its polled state.
type ReviveOperation struct {
	ID          string `json:"id"`           // operation identifier alias
	OperationID string `json:"operation_id"` // accepted operation identifier
	AccountID   string `json:"account_id"`   // optional archive identifier
	ProviderID  int64  `json:"provider_id"`  // original provider identifier
	Mode        string `json:"mode"`         // credential update mode
	Kind        string `json:"kind"`         // remote operation kind
	StatusURL   string `json:"status_url"`   // relative polling path
	State       string `json:"state"`        // remote execution state
	Status      string `json:"status"`       // alternative state spelling
	// LastError only reaches administrators through the adapter's classification
	// of remote failures. Checkpoints omit the original response entirely.
	LastError   json.RawMessage `json:"last_error"`
	PublicError string          `json:"-"` // classified public diagnostic
	ErrorCode   string          `json:"-"` // recognized remote failure code
}

// ReviveToken exposes archive discovery and in-place credential synchronization.
type ReviveToken interface {
	// Configured reports whether the server has a Revive access key.
	Configured() bool
	// FindAccount resolves a unique archive for the complete selected identity.
	FindAccount(context.Context, ReviveAccountIdentity) (string, error)
	// GetAccount reads archive details without exposing its stored login material.
	GetAccount(context.Context, string) (ReviveAccount, error)
	// Relogin submits the exact selected membership with its durable key.
	// A missing acknowledgement requires retrying the identical request until
	// an accepted operation or a terminal error is observed.
	Relogin(context.Context, string, ReviveAccountIdentity, string) (ReviveOperation, error)
	// GetOperation reads only the validated path for the accepted operation.
	GetOperation(context.Context, string, string) (ReviveOperation, error)
}

// ReloginCheckpoint retains identity and progress without storing login secrets.
type ReloginCheckpoint struct {
	ReviveAccountIdentity           // immutable admission target
	Protocol              int       `json:"protocol"`                   // checkpoint protocol version
	AccountID             string    `json:"account_id,omitempty"`       // selected Revive archive
	CredentialVersion     string    `json:"credential_version"`         // initial authorization digest
	ErrorVersion          string    `json:"error_version"`              // initial authentication failure digest
	CooldownVersion       string    `json:"cooldown_version,omitempty"` // initial authentication cooldown digest
	Key                   string    `json:"idempotency_key,omitempty"`  // durable submission key
	Deadline              time.Time `json:"deadline"`                   // absolute retry deadline
	// OperationID and StatusURL are persisted together after acceptance. Their
	// presence makes polling the only permitted remote action on later claims.
	OperationID string `json:"operation_id,omitempty"` // accepted operation identifier
	StatusURL   string `json:"status_url,omitempty"`   // checked relative path
	// Receipt belongs to the local credential transaction. An empty receipt
	// means this operation has no confirmed local credential write yet.
	Receipt *ReloginReceipt `json:"receipt,omitempty"`
}

// NewReloginService binds the existing administrative store and external
// client. Missing storage or remote configuration leaves previews ineligible,
// while legacy checkpoints can still report their required manual review.
func NewReloginService(admin *Admin, remote ReviveToken, tokens AccessTokenCache) *ReloginService {
	s := &ReloginService{remote: remote, tokens: tokens}
	if admin != nil {
		s.providers, _ = admin.providerRepo.(reloginRepository)
	}
	return s
}

// Preview validates the selected ID and returns a private admission snapshot.
// The caller may expose the eligibility decision and display name. Only the
// server carries the serialized target into the durable operation.
func (s *ReloginService) Preview(ctx context.Context, providerID int64) (operation.PreviewItem, error) {
	item := operation.PreviewItem{ProviderID: providerID}
	if err := s.availability(); err != nil {
		item.Reason, _ = operation.PublicMessage(err)
		return item, nil
	}
	current, err := s.readProvider(ctx, providerID)
	if current != nil {
		item.Name = current.Name
	}
	if err == nil {
		state := newReloginCheckpoint(current)
		err = s.preflight(ctx, current, &state)
		if err == nil {
			item.Checkpoint, err = json.Marshal(state)
			// Compare admission observations across the confirmation dialog without
			// exposing the private archive, credential digest or health snapshot.
			item.Binding = reloginDigest(string(item.Checkpoint))
		}
	}
	if err != nil {
		if reason, ok := operation.PublicMessage(err); ok {
			item.Reason = reason
			return item, nil
		}
		return item, err
	}
	item.Eligible = true
	return item, nil
}

// Run resumes one versioned job and returns its original provider ID after
// successful local verification. A preflight checkpoint starts the retry
// deadline before any external calls, including scheduled archive discovery.
//
// The submit checkpoint is deliberately replayable. Losing either the HTTP
// response or the next database write leaves the same archive, body and
// idempotency key available for recovery. A saved polling checkpoint excludes
// submission, and a saved verification checkpoint excludes all remote work.
// @project-doc docs/operations/provider_maintenance.md#provider_operations
func (s *ReloginService) Run(ctx context.Context, job operation.Job, checkpoint operation.Checkpoint) (operation.Result, error) {
	var state ReloginCheckpoint
	if err := json.Unmarshal(job.Data, &state); err != nil || state.Protocol != ReloginProtocol {
		return operation.Result{}, legacyReloginError()
	}
	if job.ID == "" || job.ProviderID != state.ProviderID || state.ValidateBinding() != nil ||
		state.CredentialVersion == "" || state.ErrorVersion == "" {
		return operation.Result{}, operation.Failure("RELOGIN_TARGET_REQUIRED：原账号身份检查点缺失或不一致，请核对档案")
	}
	stage := job.Stage
	key := "tokenrouter:" + job.ID + ":relogin"
	switch stage {
	case "", "queued":
		if state.Key != "" || state.OperationID != "" || state.StatusURL != "" || state.Receipt != nil {
			return operation.Result{}, legacyReloginError()
		}
		// Persist the retry budget before archive lookup so a service outage
		// cannot restart the same waiting period on every worker claim.
		state.Key = key
		state.Deadline = time.Now().Add(reloginTimeout)
		stage = reloginPreflight
		if err := checkpoint(stage, state); err != nil {
			return operation.Result{}, err
		}
	case reloginPreflight, reloginSubmit, reloginPoll, reloginVerify:
		if state.Key != key || state.Deadline.IsZero() {
			return operation.Result{}, operation.NeedsAction("重登检查点缺少原幂等键或截止时间，请人工核对")
		}
	default:
		return operation.Result{}, legacyReloginError()
	}
	// Preserve the absolute cutoff even if a remote Retry-After extends
	// beyond this claim or the process restarts during a long wait.
	timeout := operation.Failure("RELOGIN_TIMEOUT：等待重登结果超时，请按原提供商 ID 核对凭据和任务进度")
	if !time.Now().Before(state.Deadline) {
		return operation.Result{}, timeout
	}
	ctx, cancel := context.WithDeadline(ctx, state.Deadline)
	defer cancel()
	result, err := s.runStage(ctx, job, stage, state, checkpoint)
	remaining := time.Until(state.Deadline)
	if err != nil && remaining <= 0 {
		return operation.Result{}, timeout
	}
	return result, operation.LimitRetry(err, remaining)
}

// runStage dispatches one validated checkpoint under the original deadline.
// Only preflight and submission may start external work. Once the operation
// is accepted, the stored status path identifies the only permitted poll.
//
// A successful remote result advances the checkpoint before local recovery.
// Further claims no longer require an external request and cannot resubmit
// the authorization if reading the provider or evicting its cache fails.
func (s *ReloginService) runStage(ctx context.Context, job operation.Job, stage string, state ReloginCheckpoint, checkpoint operation.Checkpoint) (operation.Result, error) {
	if stage != reloginVerify {
		if err := s.availability(); err != nil {
			return operation.Result{}, err
		}
	}
	if stage == reloginPreflight || stage == reloginSubmit {
		if state.OperationID != "" || state.StatusURL != "" || stage == reloginPreflight && state.Receipt != nil {
			return operation.Result{}, legacyReloginError()
		}
		err := s.submit(ctx, job, stage, state, checkpoint)
		return operation.Result{}, s.explainTargetChange(ctx, state, err)
	}
	if !state.validOperation() {
		return operation.Result{}, operation.NeedsAction("重登操作编号或查询路径与原任务不一致，请人工核对")
	}
	if stage == reloginPoll {
		if err := s.poll(ctx, state); err != nil {
			return operation.Result{}, s.explainTargetChange(ctx, state, err)
		}
		// A timeout during local recovery must resume on the same row without
		// contacting Revive again or treating its previous success as a new login.
		if err := checkpoint(reloginVerify, state); err != nil {
			return operation.Result{}, err
		}
	}
	if err := s.verify(ctx, state, job.ExpectedCredentialVersion != ""); err != nil {
		return operation.Result{}, err
	}
	return operation.Result{ProviderID: job.ProviderID}, nil
}

// explainTargetChange repeats the read-only checks when Revive reports a
// changed binding. It never persists the second observation. Even if a
// concurrent repair makes the membership eligible again, only a newly
// confirmed operation can start another login.
func (s *ReloginService) explainTargetChange(ctx context.Context, state ReloginCheckpoint, cause error) error {
	if !errors.Is(cause, ErrReloginTargetChanged) {
		return cause
	}
	current, err := s.readProvider(ctx, state.ProviderID)
	if err == nil {
		err = s.preflight(ctx, current, &state)
	}
	message := "RELOGIN_TARGET_CHANGED：绑定已改变，本次重登已停止。"
	if err == nil {
		return operation.Failure(message + "重新预检已通过，请重新确认原账号")
	}
	if reason, ok := operation.PublicMessage(err); ok {
		return operation.Failure(message + "重新预检未通过（" + reason + "）")
	}
	return operation.Failure(message + "重新预检未完成，请人工核对")
}

// legacyReloginError stops every unversioned or incompatible checkpoint
// before any remote work. Historical replacement records remain available for
// administrators to inspect without continuing the previous sequence.
func legacyReloginError() error {
	return operation.NeedsAction("RELOGIN_PROTOCOL_UPGRADE_REQUIRED：旧版删除或替换任务已停止，请人工核对原记录并更新后端")
}

// availability checks the local storage adapter and the server's Revive key.
func (s *ReloginService) availability() error {
	if s.providers == nil {
		return operation.NeedsAction("重登任务缺少提供商配置存储")
	}
	if s.remote == nil || !s.remote.Configured() {
		return operation.NeedsAction("服务端缺少 REVIVE_API_KEY")
	}
	return nil
}

// readProvider distinguishes an absent original ID from a transient read
// failure. A missing row terminates the job, while storage timeouts retry
// against the same ID and never trigger archive discovery.
func (s *ReloginService) readProvider(ctx context.Context, id int64) (*Record, error) {
	current, err := s.providers.GetByID(ctx, id)
	if apperror.IsNotFound(err) || errors.Is(err, ErrProviderNotFound) || err == nil && current == nil {
		return nil, operation.Failure("RELOGIN_PROVIDER_NOT_FOUND：原提供商不存在，已停止重登")
	}
	if err != nil {
		return nil, operation.RetryLater("读取原提供商失败，将按原 ID 重试")
	}
	if current.ID != id || current.Platform != PlatformOpenAI || current.Type != ProviderTypeOAuth || current.IsCredentialShadow() {
		return nil, operation.Failure("IDENTITY_MISMATCH：原提供商 ID 或类型与 OpenAI OAuth 记录不符")
	}
	return current, nil
}

// preflight verifies local eligibility and the unique archive for the
// selected workspace. A manually admitted job already carries its archive
// identifier. Scheduled work obtains that identifier during the first claim.
//
// A shared email cannot prove ownership of a workspace. Another record with
// the same complete membership makes the selection ambiguous, while records
// in other workspaces have no effect. The final archive read checks saved
// login availability and rejects work already in progress before submission.
func (s *ReloginService) preflight(ctx context.Context, current *Record, state *ReloginCheckpoint) error {
	if err := state.ValidateBinding(); err != nil {
		return err
	}
	if !state.MatchesProvider(current) {
		return ErrReloginTargetChanged
	}
	if !verifiedRelogin401(current) {
		return operation.NeedsAction("当前记录没有可确认的 OpenAI OAuth 上游 HTTP 401")
	}
	if !state.matchesIncident(current) || state.CredentialVersion != reloginCredentialVersion(current) {
		return operation.Failure("SUPERSEDED：预检后的凭据或认证错误已改变")
	}
	shadows, err := s.providers.ListShadowsByParent(ctx, current.ID)
	if err != nil {
		return operation.RetryLater("暂时无法核对 Spark 影子关联")
	}
	if len(shadows) != 0 {
		return operation.NeedsAction("账号关联了 Spark 影子，请使用单账号重新授权")
	}
	duplicate, err := s.providers.HasDuplicateReloginIdentity(ctx, state.ReviveAccountIdentity)
	if err != nil {
		return operation.RetryLater("暂时无法核对原工作区的绑定")
	}
	if duplicate {
		return operation.NeedsAction("IDENTITY_MISMATCH：号池存在多个完全相同的工作区身份绑定")
	}
	id, err := s.remote.FindAccount(ctx, state.ReviveAccountIdentity)
	if err != nil {
		return err
	}
	if !reviveIDPattern.MatchString(id) || state.AccountID != "" && id != state.AccountID {
		return ErrReloginTargetChanged
	}
	state.AccountID = id
	account, err := s.remote.GetAccount(ctx, id)
	if err != nil {
		return err
	}
	if account.ID != id || !state.MatchesArchive(account) {
		return operation.Failure("IDENTITY_MISMATCH：ReviveToken 档案与原提供商身份不一致")
	}
	if account.CredentialSaved != nil && !*account.CredentialSaved {
		return operation.NeedsAction("RELOGIN_TARGET_REQUIRED：ReviveToken 档案缺少已保存的登录资料")
	}
	if account.operationInFlight() {
		return operation.Failure("ACCOUNT_BUSY：ReviveToken 档案已有在途操作")
	}
	return nil
}

// submit checks the frozen target immediately before issuing a login request.
// A first attempt repeats eligibility checks. A replay verifies the original
// identity while allowing a completed callback to have rotated the tokens.
//
// Saving the submission stage before the POST makes a process interruption
// indistinguishable from an acknowledgement lost in transit. Repeating
// discovery in that stage could reject our own in-flight operation or choose
// another archive. The durable key and request fields resolve that ambiguity.
func (s *ReloginService) submit(ctx context.Context, job operation.Job, stage string, state ReloginCheckpoint, checkpoint operation.Checkpoint) error {
	current, err := s.readProvider(ctx, state.ProviderID)
	if err != nil {
		return err
	}
	if stage == reloginPreflight {
		if job.ExpectedCredentialVersion != "" && (RefreshCredentialIdentity(current) != job.ExpectedCredentialVersion ||
			current.ExpiresAt != nil && !current.now().Before(*current.ExpiresAt)) {
			return operation.Failure("SUPERSEDED：自动复检后凭据已改变或账号已过期")
		}
		if err := s.preflight(ctx, current, &state); err != nil {
			return err
		}
		// A callback may arrive before the POST returns. Publish its exact
		// target and submission key before allowing Revive to start work.
		if err := checkpoint(reloginSubmit, state); err != nil {
			return err
		}
		current, err = s.readProvider(ctx, state.ProviderID)
		if err != nil {
			return err
		}
	}
	if !reviveIDPattern.MatchString(state.AccountID) || !state.MatchesProvider(current) {
		return ErrReloginTargetChanged
	}
	version := reloginCredentialVersion(current)
	if state.Receipt == nil && stage == reloginSubmit && version != state.CredentialVersion {
		// A callback may commit after the retry claim but before the provider
		// read. Recheck that job's receipt before classifying a newer grant.
		applied, err := s.providers.ReloginAppliedVersion(ctx, job.ID, state.ProviderID)
		if err != nil {
			return operation.RetryLater("读取原任务的凭据更新回执失败，等待重试")
		}
		if applied != version {
			return operation.Failure("SUPERSEDED：原凭据已被其他授权更新，已停止提交")
		}
	} else if state.Receipt == nil && (!state.matchesIncident(current) || version != state.CredentialVersion) {
		return operation.Failure("SUPERSEDED：原凭据或认证状态已改变，已停止提交")
	} else if state.Receipt != nil && state.Receipt.Version != version {
		return operation.Failure("SUPERSEDED：已有更新的授权，已停止重试")
	}
	op, err := s.remote.Relogin(ctx, state.AccountID, state.ReviveAccountIdentity, state.Key)
	if err != nil {
		return err
	}
	if op.ProviderID != state.ProviderID || op.Mode != ReloginMode || op.AccountID != "" && op.AccountID != state.AccountID {
		return operation.Failure("IDENTITY_MISMATCH：ReviveToken 受理的提供商、档案或更新模式不一致")
	}
	state.OperationID = op.ID
	state.StatusURL = op.StatusURL
	if !state.validOperation() {
		return operation.NeedsAction("ReviveToken 返回了无效的操作编号或查询路径")
	}
	if err := checkpoint(reloginPoll, state); err != nil {
		return err
	}
	return operation.RetryLater("等待 ReviveToken 更新原账号凭据")
}

// validOperation binds the polling path to the accepted operation and
// archive. Only the service's exact relative path is valid, preventing
// credentials from following a supplied host, query string or redirect.
func (s ReloginCheckpoint) validOperation() bool {
	return reviveIDPattern.MatchString(s.AccountID) && reviveIDPattern.MatchString(s.OperationID) &&
		s.StatusURL == "/api/v1/operations/"+s.OperationID
}

// poll validates the operation identity before interpreting its state.
// Pending operations yield the worker. Failed operations carry only the
// adapter's classified explanation into the administrator's history.
func (s *ReloginService) poll(ctx context.Context, state ReloginCheckpoint) error {
	op, err := s.remote.GetOperation(ctx, state.OperationID, state.StatusURL)
	if err != nil {
		return err
	}
	if op.ID != state.OperationID || op.AccountID != "" && op.AccountID != state.AccountID ||
		op.ProviderID != state.ProviderID || op.Kind != "sync" || op.Mode != ReloginMode {
		return operation.Failure("IDENTITY_MISMATCH：ReviveToken 操作与原提供商、档案或凭据更新模式不一致")
	}
	if revivePending(op.State) {
		return operation.RetryLater("ReviveToken 正在更新原账号凭据")
	}
	switch op.State {
	case "succeeded":
		return nil
	case "needs_action", "failed", "cancelled":
		if op.ErrorCode == "RELOGIN_TARGET_CHANGED" {
			return ErrReloginTargetChanged
		}
		message := "ReviveToken " + op.State
		if op.PublicError != "" {
			message += " (" + op.PublicError + ")"
		}
		if op.State == "needs_action" {
			return operation.NeedsAction(message)
		}
		return operation.Failure(message)
	default:
		return operation.NeedsAction("ReviveToken 返回了无法识别的操作状态")
	}
}

// verify compares the original membership and the callback receipt against
// a fresh provider read. A callback that committed after the worker claimed
// the job becomes visible when the next claim reloads its checkpoint.
//
// Token eviction precedes recovery so requests admitted after a successful
// login do not reuse the invalidated access token. Scheduled jobs retain the
// original 401 until a complete model response confirms recovery. Manual
// recovery conditionally clears only the captured authentication failure.
func (s *ReloginService) verify(ctx context.Context, state ReloginCheckpoint, scheduled bool) error {
	if s.providers == nil {
		return operation.NeedsAction("重登任务缺少提供商配置存储")
	}
	current, err := s.readProvider(ctx, state.ProviderID)
	if err != nil {
		return err
	}
	if !state.MatchesProvider(current) {
		return operation.Failure("IDENTITY_MISMATCH：重登后原账号的邮箱、工作区或用户身份不一致")
	}
	if state.Receipt == nil {
		return operation.RetryLater("等待按原提供商 ID 读取凭据更新回执")
	}
	if _, _, err := state.Recovery(current); err != nil {
		return err
	}
	if s.tokens != nil {
		// Retry a reported eviction failure before releasing the observed
		// authentication block. Other runtime limits remain provider-wide.
		if err := s.tokens.DeleteAccessToken(ctx, OpenAITokenCacheKey(current)); err != nil {
			return operation.RetryLater("刷新原提供商凭据缓存失败，等待重试")
		}
	}
	if scheduled {
		return nil
	}
	if err := s.providers.RecoverRelogin(ctx, state); err != nil {
		if _, ok := operation.PublicMessage(err); ok {
			return err
		}
		if apperror.IsNotFound(err) {
			return operation.Failure("RELOGIN_PROVIDER_NOT_FOUND：恢复时原提供商不存在")
		}
		return operation.RetryLater("恢复原提供商认证状态失败，等待按原 ID 重试")
	}
	return nil
}

// ValidateBinding requires all four components of the selected membership.
// Missing identifiers and embedded whitespace fail before generating any
// query or request that could be interpreted as a broader search.
func (i ReviveAccountIdentity) ValidateBinding() error {
	// The workspace filter takes the full hyphenated UUID. A prefix or
	// nil UUID could otherwise appear to match another incomplete record.
	workspace, err := uuid.Parse(i.WorkspaceID)
	if i.ProviderID <= 0 || normalizeReloginEmail(i.Email) == "" ||
		err != nil || workspace == uuid.Nil || len(i.WorkspaceID) != 36 ||
		i.ChatGPTUserID == "" || len(i.ChatGPTUserID) > 256 ||
		strings.ContainsAny(i.ChatGPTUserID, " \t\r\n") {
		return operation.NeedsAction("RELOGIN_TARGET_REQUIRED：原提供商缺少完整邮箱、工作区或 ChatGPT 用户身份")
	}
	return nil
}

// MatchesArchive requires an exact bound membership. Either workspace field
// can identify the upstream account. When both fields are present, disagreeing
// values invalidate the archive regardless of its provider ID.
//
// Some listings omit pool state. A supplied state must describe an existing
// binding, and the numeric provider ID remains mandatory in either case.
// Email comparison uses canonical case while workspace and user identifiers
// keep their complete case-sensitive values.
func (i ReviveAccountIdentity) MatchesArchive(account ReviveAccount) bool {
	workspace := strings.TrimSpace(account.WorkspaceID)
	alternate := strings.TrimSpace(account.ChatGPTAccountID)
	if workspace == "" {
		workspace = alternate
	}
	return i.ValidateBinding() == nil && account.ProviderID != nil && *account.ProviderID == i.ProviderID &&
		(account.PoolState == "" || account.PoolState == "present") &&
		normalizeReloginEmail(account.Email) == normalizeReloginEmail(i.Email) &&
		workspace == i.WorkspaceID && (alternate == "" || alternate == workspace) &&
		strings.TrimSpace(account.ChatGPTUserID) == i.ChatGPTUserID
}

// MatchesProvider checks the persisted identity and the provider's credential
// ownership. Neither a matching display name nor another provider sharing the
// email can stand in for the selected record.
func (i ReviveAccountIdentity) MatchesProvider(p *Record) bool {
	return p != nil && p.Platform == PlatformOpenAI && p.Type == ProviderTypeOAuth && !p.IsCredentialShadow() &&
		i.ValidateBinding() == nil && i == reloginIdentity(p)
}

// reloginIdentity reads only explicit credential identity fields. Missing
// fields stay empty so preflight rejects accounts that lack a verified
// membership even when their display name resembles an email address.
func reloginIdentity(p *Record) ReviveAccountIdentity {
	email, _ := p.Credentials["email"].(string)
	workspace, _ := p.Credentials["chatgpt_account_id"].(string)
	user, _ := p.Credentials["chatgpt_user_id"].(string)
	return ReviveAccountIdentity{
		ProviderID: p.ID, Email: normalizeReloginEmail(email),
		WorkspaceID: strings.TrimSpace(workspace), ChatGPTUserID: strings.TrimSpace(user),
	}
}

// verifiedRelogin401 recognizes an independent OpenAI OAuth provider in a
// recorded authentication error. An active provider with a transient cooldown
// must pass the scheduled recheck before it can enter this workflow.
func verifiedRelogin401(p *Record) bool {
	return p != nil && p.Status == StatusError && p.Platform == PlatformOpenAI && p.Type == ProviderTypeOAuth &&
		!p.IsCredentialShadow() && IsRelogin401Message(p.ErrorMessage)
}

// IsRelogin401Message recognizes the specific upstream authentication failures
// eligible for in-place relogin. Storage uses the same classification as
// admission so unrelated failures still disable scheduling through their
// existing paths.
func IsRelogin401Message(message string) bool {
	return relogin401Pattern.MatchString(strings.ToLower(strings.TrimSpace(message)))
}

// normalizeReloginEmail returns the canonical full address or an empty
// string. Reject display names and incomplete domains so an archive query
// never searches for a fragment of the intended email.
func normalizeReloginEmail(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	addr, err := mail.ParseAddress(value)
	if err != nil || addr.Address != value || !strings.Contains(addr.Address[strings.LastIndex(addr.Address, "@")+1:], ".") {
		return ""
	}
	return value
}

// operationInFlight reports whether the archive already has pending work.
func (a ReviveAccount) operationInFlight() bool {
	if a.LastOperation != nil && (revivePending(a.LastOperation.State) || revivePending(a.LastOperation.Status)) {
		return true
	}
	for _, op := range a.Operations {
		if revivePending(op.State) || revivePending(op.Status) {
			return true
		}
	}
	return false
}

// revivePending recognizes every nonterminal Revive credential synchronization state.
func revivePending(state string) bool {
	return state == "queued" || state == "running" || state == "waiting_sync"
}
