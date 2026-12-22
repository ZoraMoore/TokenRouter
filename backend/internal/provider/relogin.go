package provider

import (
	"context"
	"encoding/json"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
)

// relogin.go coordinates identity-checked provider replacement through durable
// ReviveToken operations. One email can own several independent workspaces, so
// archive discovery and replacement selection compare the complete workspace
// and ChatGPT user identities. The selected provider ID identifies the old pool
// binding during discovery, while each later stage verifies its expected old,
// removed, or replacement binding before progressing.
//
// Checkpoints retain the selected identity, external operation keys, and the
// settings needed for restoration. Provider configuration changes during a run
// stop restoration through the existing credential and settings checks. Proxy
// capture is marked separately so older checkpoints keep the replacement's
// proxy when their stored settings contain no proxy observation.

const (
	reloginDeletePending = "relogin_delete_pending"
	reloginWaitDelete    = "relogin_wait_delete"
	reloginSyncPending   = "relogin_sync_pending"
	reloginWaitSync      = "relogin_wait_sync"
	reloginRestore       = "relogin_restore"
)

var (
	reviveIDPattern     = regexp.MustCompile("^[0-9a-f]{32}$")
	relogin401Pattern   = regexp.MustCompile(`^(?:token revoked \(401\)|unauthorized \(401\)|authentication failed \(401\)|oauth 401(?: \(no refresh_token\))?|upstream (?:http |status )?401)(?:$|[: .])`)
	reloginEmailPattern = regexp.MustCompile(`[a-zA-Z0-9.!#$%&'*+/=?^_{|}~-]+@[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)+`)
)

// ReloginService 从 ReviveToken 移除失效的号池绑定，重新登录并恢复调度配置。
type ReloginService struct {
	providers reloginProviders
	remote    ReviveToken
}

type reloginRepository interface {
	GetByID(context.Context, int64) (*Record, error)
	ListShadowsByParent(context.Context, int64) ([]*Record, error)
	FindReloginProviders(context.Context, string) ([]Record, error)
	RestoreReloginSettings(context.Context, int64, string, string, ReloginSettings, ReloginSettings) (bool, error)
}

type reloginProviders interface {
	reloginRepository
	ValidateGroupIDs(context.Context, []int64) error
}

type adminReloginProviders struct {
	reloginRepository
	*Admin
}

// ReviveAccount describes an external archive's identity, pool binding, and
// saved-login availability. WorkspaceID is the complete upstream ChatGPT
// account ID, while ID and AccountID identify the external archive itself.
type ReviveAccount struct {
	ID              string            `json:"id"`
	AccountID       string            `json:"account_id"`
	Email           string            `json:"email"`
	WorkspaceID     string            `json:"workspace_id"`    // complete upstream workspace identity
	ChatGPTUserID   string            `json:"chatgpt_user_id"` // upstream user identity check
	CredentialSaved bool              `json:"credentials_saved"`
	PoolState       string            `json:"pool_state"`
	ProviderID      *int64            `json:"provider_id"`
	LastOperation   *ReviveOperation  `json:"last_operation"`
	Operations      []ReviveOperation `json:"operations"`
}

// ReviveAccountIdentity identifies one selected provider and its upstream
// workspace. Email can be shared across workspaces; WorkspaceID and
// ChatGPTUserID together identify the membership that the operation preserves.
type ReviveAccountIdentity struct {
	Email         string // canonical complete account email
	ProviderID    int64  // selected old provider binding
	WorkspaceID   string // complete upstream workspace identity
	ChatGPTUserID string // upstream user identity check
}

// ReviveOperation 是 ReviveToken 接受的移除或重新登录操作。
type ReviveOperation struct {
	ID          string `json:"id"`
	OperationID string `json:"operation_id"`
	AccountID   string `json:"account_id"`
	State       string `json:"state"`
}

// ReviveToken 提供档案读取和异步重登操作。
type ReviveToken interface {
	Configured() bool
	// FindAccount returns the unique archive bound to the selected provider,
	// complete email, workspace, and ChatGPT user. Missing fields or ambiguous
	// complete bindings return an error before pool mutation.
	FindAccount(context.Context, ReviveAccountIdentity) (string, error)
	GetAccount(context.Context, string) (ReviveAccount, error)
	DeletePoolAccount(context.Context, string, string) (string, error)
	SyncAccount(context.Context, string, string) (string, error)
	GetOperation(context.Context, string) (ReviveOperation, error)
}

type reloginState struct {
	Email               string          `json:"email"`
	AccountID           string          `json:"account_id"`
	CredentialVersion   string          `json:"credential_version"`
	ChatGPTAccountID    string          `json:"chatgpt_account_id,omitempty"`
	ChatGPTUserID       string          `json:"chatgpt_user_id,omitempty"`
	DeleteKey           string          `json:"delete_key"`
	DeleteAttempted     bool            `json:"delete_attempted,omitempty"`
	DeleteOperationID   string          `json:"delete_operation_id,omitempty"`
	SyncKey             string          `json:"sync_key"`
	SyncAttempted       bool            `json:"sync_attempted,omitempty"`
	SyncOperationID     string          `json:"sync_operation_id,omitempty"`
	ReplacementID       int64           `json:"replacement_id,omitempty"`
	Settings            ReloginSettings `json:"settings"`
	ReplacementSettings ReloginSettings `json:"replacement_settings"`
}

// ReloginSettings captures group, proxy, scheduling, and expiry configuration
// for restoration after replacing the selected upstream workspace provider.
type ReloginSettings struct {
	GroupIDs    []int64 `json:"group_ids"`
	Concurrency int     `json:"concurrency"`
	Priority    int     `json:"priority"`
	LoadFactor  *int    `json:"load_factor"`
	ProxyID     *int64  `json:"proxy_id,omitempty"` // captured outbound proxy selection
	// ProxyCaptured distinguishes an observed direct connection from an older
	// checkpoint that never recorded a proxy. Older checkpoints retain the current proxy.
	ProxyCaptured      bool       `json:"proxy_captured,omitempty"`
	ExpiresAt          *time.Time `json:"expires_at"`
	AutoPauseOnExpired bool       `json:"auto_pause_on_expired"`
	Schedulable        bool       `json:"schedulable"`
}

// NewReloginService 使用服务器持有的密钥连接 ReviveToken。
func NewReloginService(admin *Admin, remote ReviveToken) *ReloginService {
	s := &ReloginService{remote: remote}
	if admin != nil {
		if repo, ok := admin.providerRepo.(reloginRepository); ok {
			s.providers = adminReloginProviders{reloginRepository: repo, Admin: admin}
		}
	}
	return s
}

// Preview 核对失效账号和外部档案，返回本次可提交的项目。
func (s *ReloginService) Preview(ctx context.Context, providerID int64) (operation.PreviewItem, error) {
	item := operation.PreviewItem{ProviderID: providerID}
	record, _, err := s.preflight(ctx, providerID)
	if record != nil {
		item.Name = record.Name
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

// Run 执行可续跑的重登步骤，外部写请求发出前保存对应的幂等键。
func (s *ReloginService) Run(ctx context.Context, job operation.Job, checkpoint operation.Checkpoint) (operation.Result, error) {
	if s.providers == nil || s.remote == nil || !s.remote.Configured() {
		return operation.Result{}, s.availability()
	}
	var state reloginState
	stage := job.Stage
	if (len(job.Data) == 0 || string(job.Data) == "{}") && (stage == "" || stage == "queued") {
		record, accountID, err := s.preflight(ctx, job.ProviderID)
		if err != nil {
			return operation.Result{}, err
		}
		if job.ExpectedCredentialVersion != "" && (job.ExpectedCredentialVersion != RefreshCredentialIdentity(record) ||
			record.ExpiresAt != nil && !record.now().Before(*record.ExpiresAt)) {
			return operation.Result{}, operation.NeedsAction("自动复检后账号凭据已改变或账号已过期")
		}
		state = reloginState{
			Email:             reloginEmail(record),
			AccountID:         accountID,
			CredentialVersion: RefreshCredentialIdentity(record),
			ChatGPTAccountID:  strings.TrimSpace(record.GetCredential("chatgpt_account_id")),
			ChatGPTUserID:     strings.TrimSpace(record.GetCredential("chatgpt_user_id")),
			DeleteKey:         "tokenrouter:" + job.ID + ":delete",
			SyncKey:           "tokenrouter:" + job.ID + ":sync",
			Settings:          reloginSettingsOf(record),
		}
		if state.CredentialVersion == "" || job.ID == "" {
			return operation.Result{}, operation.NeedsAction("无法保存待恢复账号的身份记录")
		}
		stage = reloginDeletePending
		if err := checkpoint(stage, state); err != nil {
			return operation.Result{}, err
		}
	} else if err := json.Unmarshal(job.Data, &state); err != nil || state.Email == "" || !reviveIDPattern.MatchString(state.AccountID) {
		return operation.Result{}, operation.NeedsAction("无法读取重登任务的检查点")
	}

	for {
		if err := ctx.Err(); err != nil {
			return operation.Result{}, err
		}
		switch stage {
		case reloginDeletePending:
			if err := s.submitReloginDelete(ctx, job.ProviderID, &state, checkpoint); err != nil {
				return operation.Result{}, err
			}
			if err := checkpoint(reloginWaitDelete, state); err != nil {
				return operation.Result{}, err
			}
			return operation.Result{}, operation.RetryLater("等待 ReviveToken 完成号池绑定移除")
		case reloginWaitDelete:
			if err := s.awaitReloginOperation(ctx, state.AccountID, state.DeleteOperationID); err != nil {
				return operation.Result{}, err
			}
			account, err := s.verifiedAccount(ctx, state)
			if err != nil {
				return operation.Result{}, err
			}
			if !account.removed() {
				if account.boundTo(job.ProviderID) {
					return operation.Result{}, operation.RetryLater("等待 ReviveToken 确认号池绑定已移除")
				}
				return operation.Result{}, operation.NeedsAction("移除操作之后，ReviveToken 档案的号池绑定已改变")
			}
			if err := s.verifyLocalRemoval(ctx, job.ProviderID); err != nil {
				return operation.Result{}, err
			}
			stage = reloginSyncPending
		case reloginSyncPending:
			if err := s.submitReloginSync(ctx, job.ProviderID, &state, checkpoint); err != nil {
				return operation.Result{}, err
			}
			if err := checkpoint(reloginWaitSync, state); err != nil {
				return operation.Result{}, err
			}
			return operation.Result{}, operation.RetryLater("等待 ReviveToken 完成重新登录")
		case reloginWaitSync:
			if err := s.awaitReloginOperation(ctx, state.AccountID, state.SyncOperationID); err != nil {
				return operation.Result{}, err
			}
			if err := s.captureReloginReplacement(ctx, job.ProviderID, &state); err != nil {
				return operation.Result{ProviderID: state.ReplacementID}, err
			}
			stage = reloginRestore
		case reloginRestore:
			err := s.restoreRelogin(ctx, state, job.ExpectedCredentialVersion != "")
			return operation.Result{ProviderID: state.ReplacementID}, err
		default:
			return operation.Result{}, operation.NeedsAction("无法识别重登任务的检查点")
		}
		if err := checkpoint(stage, state); err != nil {
			return operation.Result{}, err
		}
	}
}

func (s *ReloginService) availability() error {
	if s.providers == nil {
		return operation.NeedsAction("重登任务缺少提供商配置存储")
	}
	if s.remote == nil || !s.remote.Configured() {
		return operation.NeedsAction("服务端缺少 REVIVE_API_KEY")
	}
	return nil
}

// preflight binds one current upstream 401 to a unique local workspace and
// external archive. It rejects missing workspace identity before external
// discovery, and rejects duplicate local memberships even when only one archive
// was returned. The final detail read verifies the selected provider binding
// and saved-login availability before returning an eligible preview item.
// Group validation and archive reads leave the selected provider unchanged.
// Later stages repeat identity checks against their checkpoint before mutation.
func (s *ReloginService) preflight(ctx context.Context, providerID int64) (*Record, string, error) {
	if err := s.availability(); err != nil {
		return nil, "", err
	}
	record, err := s.current401(ctx, providerID)
	if err != nil {
		return record, "", err
	}
	email := reloginEmail(record)
	if email == "" {
		return record, "", operation.NeedsAction("无法从提供商确认唯一的完整邮箱")
	}
	if err := s.providers.ValidateGroupIDs(ctx, record.GroupIDs); err != nil {
		if apperror.IsNotFound(err) {
			return record, "", operation.NeedsAction("账号的关联分组已经删除")
		}
		return record, "", operation.RetryLater("无法核对账号分组")
	}
	identity := ReviveAccountIdentity{Email: email, ProviderID: providerID,
		WorkspaceID:   strings.TrimSpace(record.GetCredential("chatgpt_account_id")),
		ChatGPTUserID: strings.TrimSpace(record.GetCredential("chatgpt_user_id"))}
	if err := identity.ValidateBinding(); err != nil {
		return record, "", err
	}
	state := reloginState{Email: email, ChatGPTAccountID: identity.WorkspaceID, ChatGPTUserID: identity.ChatGPTUserID}
	if _, err := s.findReloginWorkspace(ctx, state, providerID); err != nil {
		return record, "", err
	}
	accountID, err := s.remote.FindAccount(ctx, identity)
	if err != nil {
		return record, "", err
	}
	state.AccountID = accountID
	account, err := s.verifiedAccount(ctx, state)
	if err != nil {
		return record, "", err
	}
	if !account.boundTo(providerID) {
		return record, "", operation.NeedsAction("ReviveToken 当前号池绑定与选中的失效账号不一致")
	}
	if account.operationInFlight() {
		return record, "", operation.RetryLater("ReviveToken 档案已有在途操作")
	}
	return record, accountID, nil
}

func (s *ReloginService) current401(ctx context.Context, id int64) (*Record, error) {
	record, err := s.providers.GetByID(ctx, id)
	if apperror.IsNotFound(err) || (err == nil && record == nil) {
		return nil, operation.NeedsAction("选中的提供商已经移除")
	}
	if err != nil {
		return nil, operation.RetryLater("暂时无法读取失效提供商")
	}
	if !verifiedRelogin401(record) {
		return record, operation.NeedsAction("当前记录没有可确认的 OpenAI OAuth 上游 HTTP 401")
	}
	shadows, err := s.providers.ListShadowsByParent(ctx, id)
	if err != nil {
		return record, operation.RetryLater("暂时无法核对 Spark 影子关联")
	}
	if len(shadows) > 0 {
		return record, operation.NeedsAction("账号有 Spark 影子，移除主账号会一并移除影子")
	}
	return record, nil
}

func (s *ReloginService) submitReloginDelete(ctx context.Context, providerID int64, state *reloginState, checkpoint operation.Checkpoint) error {
	account, err := s.verifiedAccount(ctx, *state)
	if err != nil {
		return err
	}
	switch {
	case account.boundTo(providerID):
		current, err := s.current401(ctx, providerID)
		if err != nil {
			return err
		}
		if reloginEmail(current) != state.Email || RefreshCredentialIdentity(current) != state.CredentialVersion || !state.Settings.Matches(current) {
			return operation.NeedsAction("失效账号的身份或配置已改变")
		}
	case state.DeleteAttempted && account.removed():
		// 响应丢失后可能已经解绑。幂等键用于取回本次操作 ID。
		if err := s.verifyLocalRemoval(ctx, providerID); err != nil {
			return err
		}
	default:
		return operation.NeedsAction("ReviveToken 号池绑定已改变，需核对当前账号")
	}
	if account.operationInFlight() {
		return operation.RetryLater("ReviveToken 档案已有在途操作")
	}
	if !state.DeleteAttempted {
		state.DeleteAttempted = true
		if err := checkpoint(reloginDeletePending, *state); err != nil {
			return err
		}
	}
	state.DeleteOperationID, err = s.remote.DeletePoolAccount(ctx, state.AccountID, state.DeleteKey)
	return err
}

func (s *ReloginService) awaitReloginOperation(ctx context.Context, accountID, operationID string) error {
	op, err := s.remote.GetOperation(ctx, operationID)
	if err != nil {
		return err
	}
	if op.ID != operationID || (op.AccountID != "" && op.AccountID != accountID) {
		return operation.NeedsAction("ReviveToken 返回的操作与本次任务不匹配")
	}
	if revivePending(op.State) {
		return operation.RetryLater("ReviveToken 仍在执行，请等待操作结果")
	}
	switch op.State {
	case "succeeded":
		return nil
	case "failed", "needs_action", "cancelled":
		return operation.NeedsAction("ReviveToken 操作已结束，状态为 " + op.State)
	default:
		return operation.NeedsAction("ReviveToken 返回了无法识别的操作状态")
	}
}

func (s *ReloginService) submitReloginSync(ctx context.Context, oldID int64, state *reloginState, checkpoint operation.Checkpoint) error {
	account, err := s.verifiedAccount(ctx, *state)
	if err != nil {
		return err
	}
	if account.operationInFlight() {
		return operation.RetryLater("ReviveToken 档案已有在途操作")
	}
	if !account.removed() {
		if !state.SyncAttempted || account.ProviderID == nil || *account.ProviderID == oldID || !account.boundTo(*account.ProviderID) {
			return operation.NeedsAction("提交重新登录前，ReviveToken 档案的号池绑定已改变")
		}
		// 已重导入时，重放同一幂等键可取回丢失的同步响应。
		if err := s.verifyReloginReplacement(ctx, *state, *account.ProviderID); err != nil {
			return err
		}
	}
	if err := s.verifyLocalRemoval(ctx, oldID); err != nil {
		return err
	}
	if !state.SyncAttempted {
		state.SyncAttempted = true
		if err := checkpoint(reloginSyncPending, *state); err != nil {
			return err
		}
	}
	state.SyncOperationID, err = s.remote.SyncAccount(ctx, state.AccountID, state.SyncKey)
	return err
}

func (s *ReloginService) verifyLocalRemoval(ctx context.Context, id int64) error {
	record, err := s.providers.GetByID(ctx, id)
	if apperror.IsNotFound(err) || (err == nil && record == nil) {
		return nil
	}
	return operation.RetryLater("等待号池确认失效记录已移除")
}

// verifiedAccount checks the checkpoint's archive and complete workspace
// identity against a fresh external detail response. Stage-specific callers
// separately check the changing pool binding, so the same identity check also
// applies after removal and after synchronization returns a new provider ID.
// Missing identity evidence is rejected just like a conflicting field. This
// prevents an archive reassignment from authorizing work on another membership
// while retaining the same email or external archive ID.
func (s *ReloginService) verifiedAccount(ctx context.Context, state reloginState) (ReviveAccount, error) {
	account, err := s.remote.GetAccount(ctx, state.AccountID)
	if err != nil {
		return ReviveAccount{}, err
	}
	identity := ReviveAccountIdentity{Email: state.Email, WorkspaceID: state.ChatGPTAccountID, ChatGPTUserID: state.ChatGPTUserID}
	if account.ID != state.AccountID || !identity.MatchesWorkspace(account) {
		return ReviveAccount{}, operation.NeedsAction("ReviveToken 档案与当前账号的邮箱、完整工作区或用户身份不一致")
	}
	if !account.CredentialSaved {
		return ReviveAccount{}, operation.NeedsAction("ReviveToken 档案缺少已保存的登录资料")
	}
	return account, nil
}

func (s *ReloginService) captureReloginReplacement(ctx context.Context, oldID int64, state *reloginState) error {
	account, err := s.verifiedAccount(ctx, *state)
	if err != nil {
		return err
	}
	if account.ProviderID == nil {
		return operation.RetryLater("等待 ReviveToken 回写重新登录后的号池绑定")
	}
	id := *account.ProviderID
	if id == oldID || !account.boundTo(id) {
		return operation.NeedsAction("ReviveToken 未返回有效的新号池绑定")
	}
	record, err := s.loadReloginReplacement(ctx, *state, id)
	if err != nil {
		return err
	}
	state.ReplacementID = id
	state.ReplacementSettings = reloginSettingsOf(record)
	return nil
}

func (s *ReloginService) verifyReloginReplacement(ctx context.Context, state reloginState, id int64) error {
	_, err := s.loadReloginReplacement(ctx, state, id)
	return err
}

// findReloginWorkspace selects one exact workspace membership from all records
// sharing the checkpoint email. Other workspace IDs are independent candidates
// and do not contribute to the duplicate count. The expected provider ID must
// belong to that membership, and duplicate complete identities require operator
// resolution even when one duplicate has the expected ID. A missing new binding
// remains retryable, while an existing binding whose identity differs is an
// explicit identity error rather than a wait for another record.
func (s *ReloginService) findReloginWorkspace(ctx context.Context, state reloginState, id int64) (*Record, error) {
	identity := ReviveAccountIdentity{Email: state.Email, WorkspaceID: state.ChatGPTAccountID, ChatGPTUserID: state.ChatGPTUserID}
	if normalizeReloginEmail(state.Email) == "" || strings.TrimSpace(state.ChatGPTAccountID) == "" || strings.TrimSpace(state.ChatGPTUserID) == "" {
		return nil, operation.NeedsAction("账号缺少完整工作区或 ChatGPT 用户身份")
	}
	matches, err := s.providers.FindReloginProviders(ctx, state.Email)
	if err != nil {
		return nil, operation.RetryLater("暂时无法核对重新导入的账号")
	}
	var selected *Record
	for i := range matches {
		candidate := &matches[i]
		belongs := MatchesReloginEmail(candidate, state.Email) && identity.MatchesWorkspace(ReviveAccount{
			Email: reloginEmail(candidate), WorkspaceID: candidate.GetCredential("chatgpt_account_id"), ChatGPTUserID: candidate.GetCredential("chatgpt_user_id")})
		if candidate.ID == id && !belongs {
			return nil, operation.NeedsAction("选中号池绑定的完整工作区或用户身份不一致")
		}
		if !belongs {
			continue
		}
		if selected != nil {
			return nil, operation.NeedsAction("号池存在多个完全相同的工作区身份绑定")
		}
		selected = candidate
	}
	if selected == nil {
		return nil, operation.RetryLater("等待对应工作区的新账号出现在号池")
	}
	if selected.ID != id {
		return nil, operation.NeedsAction("对应工作区的号池绑定与选中的提供商 ID 不一致")
	}
	return selected, nil
}

// loadReloginReplacement verifies an exact workspace binding and its current
// health after synchronization. Identity and uniqueness errors propagate from
// the shared selector before the replacement's active status is considered.
// A replacement that immediately reports another upstream 401 requires
// operator attention even when synchronization returned success. Active status
// is required for restoring settings, while the administrator's scheduling
// switch remains available for the scheduled-versus-manual restoration rules.
func (s *ReloginService) loadReloginReplacement(ctx context.Context, state reloginState, id int64) (*Record, error) {
	r, err := s.findReloginWorkspace(ctx, state, id)
	if err != nil {
		return nil, err
	}
	if verifiedRelogin401(r) || (r.Status == StatusActive && r.TempUnschedulableUntil != nil && time.Now().Before(*r.TempUnschedulableUntil) && relogin401Pattern.MatchString(strings.ToLower(strings.TrimSpace(r.TempUnschedulableReason)))) {
		return nil, operation.NeedsAction("重新登录的账号再次出现上游 HTTP 401，请人工检查")
	}
	if r.Status != StatusActive {
		return nil, operation.NeedsAction("重新登录的账号当前不是启用状态")
	}
	return r, nil
}

// ValidateBinding checks that archive discovery has every selected identity
// field. Complete workspace and user identifiers are bounded before they enter
// query parameters, and missing fields require operator correction.
func (i ReviveAccountIdentity) ValidateBinding() error {
	if i.ProviderID <= 0 || normalizeReloginEmail(i.Email) == "" ||
		strings.TrimSpace(i.WorkspaceID) == "" || strings.TrimSpace(i.ChatGPTUserID) == "" ||
		len(i.WorkspaceID) > 256 || len(i.ChatGPTUserID) > 256 ||
		strings.ContainsAny(i.WorkspaceID+i.ChatGPTUserID, " \t\r\n") {
		return operation.NeedsAction("账号缺少有效的提供商 ID、完整邮箱、完整工作区或 ChatGPT 用户身份")
	}
	return nil
}

// MatchesWorkspace compares a complete email, workspace, and ChatGPT user
// identity with an archive. Empty identifiers never establish a match, while
// the provider binding remains available for each lifecycle stage to check.
func (i ReviveAccountIdentity) MatchesWorkspace(account ReviveAccount) bool {
	email := normalizeReloginEmail(i.Email)
	workspace, user := strings.TrimSpace(i.WorkspaceID), strings.TrimSpace(i.ChatGPTUserID)
	return email != "" && workspace != "" && user != "" &&
		email == normalizeReloginEmail(account.Email) && workspace == strings.TrimSpace(account.WorkspaceID) && user == strings.TrimSpace(account.ChatGPTUserID)
}

func (s *ReloginService) restoreRelogin(ctx context.Context, state reloginState, scheduled bool) error {
	account, err := s.verifiedAccount(ctx, state)
	if err != nil {
		return err
	}
	if !account.boundTo(state.ReplacementID) {
		return operation.NeedsAction("重登后的号池绑定已改变")
	}
	current, err := s.loadReloginReplacement(ctx, state, state.ReplacementID)
	if err != nil {
		return err
	}
	desired := state.Settings
	desired.Schedulable = desired.Schedulable && (desired.ExpiresAt == nil || current.now().Before(*desired.ExpiresAt))
	if scheduled {
		// 账号导入后可能已被管理员停调，自动恢复以新账号的调度开关为准。
		desired.Schedulable = desired.Schedulable && current.Schedulable
	}
	if desired.Matches(current) {
		return nil
	}
	if !state.ReplacementSettings.Matches(current) {
		return operation.NeedsAction("新账号的分组或调度配置已有人修改")
	}
	updated, err := s.providers.RestoreReloginSettings(ctx, current.ID, state.Email, RefreshCredentialIdentity(current), state.ReplacementSettings, desired)
	if err != nil {
		return operation.RetryLater("暂时无法恢复原账号的分组和调度配置")
	}
	if !updated {
		return operation.NeedsAction("新账号或调度配置已改变")
	}
	result, err := s.loadReloginReplacement(ctx, state, current.ID)
	if err != nil {
		return err
	}
	if !desired.Matches(result) {
		return operation.NeedsAction("新账号的分组或调度配置回读不一致")
	}
	return nil
}

func (a ReviveAccount) boundTo(id int64) bool {
	return id > 0 && a.PoolState == "present" && a.ProviderID != nil && *a.ProviderID == id
}

func (a ReviveAccount) removed() bool {
	return a.PoolState == "removed" && a.ProviderID == nil
}

func verifiedRelogin401(p *Record) bool {
	return p != nil && p.Status == StatusError && p.Platform == PlatformOpenAI && p.Type == ProviderTypeOAuth &&
		!p.IsCredentialShadow() && relogin401Pattern.MatchString(strings.ToLower(strings.TrimSpace(p.ErrorMessage)))
}

// MatchesReloginEmail 从独立 OpenAI OAuth 记录读取完整邮箱。
func MatchesReloginEmail(p *Record, email string) bool {
	return p != nil && p.Platform == PlatformOpenAI && p.Type == ProviderTypeOAuth && !p.IsCredentialShadow() && reloginEmail(p) == email
}

func reloginEmail(p *Record) string {
	if p == nil {
		return ""
	}
	if email := p.GetCredential("email"); strings.TrimSpace(email) != "" {
		return normalizeReloginEmail(email)
	}
	if email, _ := p.Extra["email"].(string); strings.TrimSpace(email) != "" {
		return normalizeReloginEmail(email)
	}
	values := reloginEmailPattern.FindAllString(p.Name, -1)
	if len(values) == 1 {
		return normalizeReloginEmail(values[0])
	}
	return ""
}

func normalizeReloginEmail(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	addr, err := mail.ParseAddress(value)
	if err != nil || addr.Address != value || !strings.Contains(addr.Address[strings.LastIndex(addr.Address, "@")+1:], ".") {
		return ""
	}
	return value
}

// reloginSettingsOf captures independent group and pointer settings from a
// provider. Sorted unique group IDs stabilize comparisons, and ProxyCaptured
// records that even a nil proxy was observed for this snapshot.
func reloginSettingsOf(p *Record) ReloginSettings {
	groups := slices.Clone(p.GroupIDs)
	slices.Sort(groups)
	return ReloginSettings{
		GroupIDs:           slices.Compact(groups),
		Concurrency:        p.Concurrency,
		Priority:           p.Priority,
		LoadFactor:         clonePointer(p.LoadFactor),
		ProxyID:            clonePointer(p.ProxyID),
		ProxyCaptured:      true,
		ExpiresAt:          clonePointer(p.ExpiresAt),
		AutoPauseOnExpired: p.AutoPauseOnExpired,
		Schedulable:        p.Schedulable,
	}
}

// Matches compares the configuration a restoration task can replace with the
// provider's current settings. A newly captured proxy is part of that comparison,
// including nil for direct egress, so an administrator's later proxy edit stops
// restoration. Older checkpoints omit ProxyCaptured and compare their remaining
// settings while retaining the current proxy. Group IDs are compared after
// normalization, and expiry timestamps use instant equality rather than their
// serialized timezone spelling or pointer identity.
func (s ReloginSettings) Matches(p *Record) bool {
	if p == nil {
		return false
	}
	actual := reloginSettingsOf(p)
	return s.Concurrency == actual.Concurrency && s.Priority == actual.Priority &&
		(!s.ProxyCaptured || reloginProxyEqual(s.ProxyID, actual.ProxyID)) &&
		reloginLoadEqual(s.LoadFactor, actual.LoadFactor) && reloginExpiryEqual(s.ExpiresAt, actual.ExpiresAt) &&
		s.AutoPauseOnExpired == actual.AutoPauseOnExpired && s.Schedulable == actual.Schedulable &&
		slices.Equal(s.GroupIDs, actual.GroupIDs)
}

// reloginProxyEqual compares captured proxy choices, including direct connections.
func reloginProxyEqual(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func reloginLoadEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func reloginExpiryEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func (a ReviveAccount) operationInFlight() bool {
	if a.LastOperation != nil && revivePending(a.LastOperation.State) {
		return true
	}
	for _, op := range a.Operations {
		if revivePending(op.State) {
			return true
		}
	}
	return false
}

func revivePending(state string) bool {
	switch state {
	case "queued", "running", "waiting_sync":
		return true
	default:
		return false
	}
}
