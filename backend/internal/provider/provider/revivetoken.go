package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
)

// revivetoken.go performs bounded archive queries and asynchronous credential
// updates against ReviveToken. Archive discovery sends the selected email,
// provider ID, and complete workspace ID as filters, then checks the returned
// ChatGPT user identity locally. Multiple archives for the same binding are
// reported as ambiguous rather than selected by response order.
//
// Pagination retains the initial result count and checks repeated archive IDs
// for changes to the selected identity. Successful discovery returns an archive ID,
// which is distinct from the upstream workspace and the local provider ID.
// Mutations carry durable idempotency keys and accept only their expected HTTP
// status, while bounded response parsing keeps external response bodies out of
// public errors.

const (
	// Only this origin receives authenticated requests. Bounded pages and
	// response sizes limit the data held while comparing archive identities.
	reviveBaseURL   = "https://revivetoken.scienceedu.me"
	revivePageSize  = 100
	reviveBodyLimit = 2 << 20
)

// reviveIDPattern accepts the complete archive or operation identifier only.
var reviveIDPattern = regexp.MustCompile("^[0-9a-f]{32}$")

// ReviveClient reads private archives and submits only credential updates.
type ReviveClient struct {
	baseURL string       // configured service origin
	apiKey  string       // server authorization secret
	http    *http.Client // bounded nonredirecting transport
}

// reviveAccountPage accepts either list envelope returned by the archive service.
type reviveAccountPage struct {
	Items    []providercore.ReviveAccount `json:"items"`    // primary list envelope
	Accounts []providercore.ReviveAccount `json:"accounts"` // alternate list envelope
	Total    *int                         `json:"total"`    // reported match count
}

// NewReviveClient binds the server key to the existing HTTPS origin.
// Redirects are returned as responses, preventing a polling location or
// intermediary from redirecting a bearer-authenticated request to another host.
func NewReviveClient(apiKey string) *ReviveClient {
	return &ReviveClient{
		baseURL: reviveBaseURL,
		apiKey:  strings.TrimSpace(apiKey),
		http: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// String keeps bearer credentials out of structured and formatted diagnostics.
func (*ReviveClient) String() string { return "ReviveClient{redacted}" }

// GoString omits the client secret in Go-syntax diagnostics too.
func (c *ReviveClient) GoString() string { return c.String() }

// Configured reports whether the client has a nonempty server credential.
func (c *ReviveClient) Configured() bool {
	return c != nil && c.apiKey != ""
}

// FindAccount returns the unique external archive for a selected provider's
// complete workspace identity. The remote filters reduce the candidate set,
// and local checks enforce exact membership even when an older service ignores
// those filters. Repeated identical archive rows across pages are tolerated,
// while conflicting identities for the selected archive or distinct matching
// archives produce explicit errors. The initial total controls pagination, and changes
// to that total require retrying discovery before any external mutation.
func (c *ReviveClient) FindAccount(ctx context.Context, identity providercore.ReviveAccountIdentity) (string, error) {
	identity.Email = strings.ToLower(strings.TrimSpace(identity.Email))
	identity.WorkspaceID = strings.TrimSpace(identity.WorkspaceID)
	identity.ChatGPTUserID = strings.TrimSpace(identity.ChatGPTUserID)
	if err := identity.ValidateBinding(); err != nil {
		return "", err
	}
	var match string
	seen := make(map[string]providercore.ReviveAccountIdentity)
	firstTotal := -1
	for page := 1; ; page++ {
		query := url.Values{
			"email":        {identity.Email},
			"provider_id":  {strconv.FormatInt(identity.ProviderID, 10)},
			"workspace_id": {identity.WorkspaceID},
			"page":         {strconv.Itoa(page)},
			"page_size":    {strconv.Itoa(revivePageSize)},
		}
		var data reviveAccountPage
		if err := c.request(ctx, http.MethodGet, "/api/v1/accounts?"+query.Encode(), "", nil, http.StatusOK, &data); err != nil {
			return "", err
		}
		if data.Total == nil || *data.Total < 0 {
			return "", operation.NeedsAction("ReviveToken 未返回有效的档案分页总数")
		}
		if firstTotal < 0 {
			firstTotal = *data.Total
		}
		if *data.Total != firstTotal {
			return "", operation.RetryLater("ReviveToken 档案列表正在变化")
		}
		items := data.Items
		if items == nil {
			items = data.Accounts
		}
		// An incomplete page could hide another matching archive. Fail closed
		// instead of treating a partial response as evidence of uniqueness.
		expected := min(revivePageSize, firstTotal-(page-1)*revivePageSize)
		if len(items) != expected {
			return "", operation.NeedsAction("RELOGIN_TARGET_REQUIRED：ReviveToken 档案分页不完整，无法确认唯一绑定")
		}
		for _, item := range items {
			id := reviveEntityID(item.ID, item.AccountID)
			// Resolve both workspace spellings before comparing pages. A conflicting
			// pair cannot identify an archive even if its first field matches.
			workspace := reviveEntityID(strings.TrimSpace(item.WorkspaceID), strings.TrimSpace(item.ChatGPTAccountID))
			observed := providercore.ReviveAccountIdentity{
				Email:       strings.ToLower(strings.TrimSpace(item.Email)),
				WorkspaceID: workspace, ChatGPTUserID: strings.TrimSpace(item.ChatGPTUserID),
			}
			if item.ProviderID != nil {
				observed.ProviderID = *item.ProviderID
			}
			if item.ProviderID != nil && *item.ProviderID == identity.ProviderID && !identity.MatchesArchive(item) {
				return "", operation.Failure("IDENTITY_MISMATCH：选中提供商的 ReviveToken 档案身份不一致")
			}
			matches := identity.MatchesArchive(item)
			if !reviveIDPattern.MatchString(id) {
				if matches {
					return "", operation.NeedsAction("ReviveToken 返回的匹配档案 ID 无效")
				}
				continue
			}
			if previous, exists := seen[id]; exists && previous != observed && (previous == identity || matches) {
				return "", providercore.ErrReloginTargetChanged
			}
			seen[id] = observed
			if !matches {
				continue
			}
			if match != "" && id != match {
				return "", operation.NeedsAction("相同提供商和完整工作区身份匹配多个 ReviveToken 档案")
			}
			match = id
		}
		if page >= (firstTotal-1)/revivePageSize+1 {
			break
		}
	}
	if match == "" {
		return "", operation.NeedsAction("RELOGIN_TARGET_REQUIRED：没有匹配原提供商和完整工作区身份的 ReviveToken 档案")
	}
	return match, nil
}

// GetAccount reads a validated archive ID and reconciles its identifier
// aliases. Conflicting aliases produce an empty ID so the caller rejects
// the returned record before submitting a login.
func (c *ReviveClient) GetAccount(ctx context.Context, id string) (providercore.ReviveAccount, error) {
	if !reviveIDPattern.MatchString(id) {
		return providercore.ReviveAccount{}, operation.NeedsAction("ReviveToken 档案 ID 无效")
	}
	var account providercore.ReviveAccount
	err := c.request(ctx, http.MethodGet, "/api/v1/accounts/"+id, "", nil, http.StatusOK, &account)
	account.ID = reviveEntityID(account.ID, account.AccountID)
	return account, err
}

// Relogin sends the three fields permitted by the update-credentials
// contract. The caller supplies the checkpoint's key, archive and membership
// unchanged on every attempt. The email is only an archive lookup filter.
//
// An accepted response must name the original provider and a matching
// relative polling path. A truncated acknowledgement can be recovered by
// submitting the same key. An explicit conflicting identity terminates the
// job so the worker never follows an unrelated operation.
func (c *ReviveClient) Relogin(ctx context.Context, id string, target providercore.ReviveAccountIdentity, key string) (providercore.ReviveOperation, error) {
	var op providercore.ReviveOperation
	if !reviveIDPattern.MatchString(id) || key == "" {
		return op, operation.NeedsAction("RELOGIN_TARGET_REQUIRED：缺少有效的档案 ID 或幂等键")
	}
	if err := target.ValidateBinding(); err != nil {
		return op, err
	}
	// Revive rejects extra fields. Build the wire payload separately from
	// the local checkpoint, whose workspace key follows the provider schema.
	body, err := json.Marshal(map[string]any{
		"provider_id":     target.ProviderID,
		"workspace_id":    target.WorkspaceID,
		"chatgpt_user_id": target.ChatGPTUserID,
	})
	if err != nil {
		return op, operation.NeedsAction("构造重登请求失败")
	}
	if err := c.request(ctx, http.MethodPost, "/api/v1/accounts/"+id+"/relogins", key, body, http.StatusAccepted, &op); err != nil {
		return op, err
	}
	op.ID = reviveEntityID(op.ID, op.OperationID)
	if op.OperationID == "" || op.StatusURL == "" {
		return op, operation.RetryLater("ReviveToken 受理回包不完整，将使用原幂等键重试")
	}
	if !reviveIDPattern.MatchString(op.ID) || op.StatusURL != "/api/v1/operations/"+op.ID ||
		op.ProviderID != target.ProviderID || op.Mode != providercore.ReloginMode || op.AccountID != "" && op.AccountID != id {
		return op, operation.Failure("IDENTITY_MISMATCH：ReviveToken 受理的重登目标或查询路径不一致")
	}
	return op, nil
}

// GetOperation polls the exact relative status URL accepted for this job.
// Rechecking the path before adding the bearer header protects resumed jobs
// even if a stored checkpoint is malformed. Identifier and status aliases
// must agree when the service supplies both.
func (c *ReviveClient) GetOperation(ctx context.Context, id, statusURL string) (providercore.ReviveOperation, error) {
	var op providercore.ReviveOperation
	if !reviveIDPattern.MatchString(id) || statusURL != "/api/v1/operations/"+id {
		return op, operation.NeedsAction("ReviveToken 操作编号或查询路径无效")
	}
	if err := c.request(ctx, http.MethodGet, statusURL, "", nil, http.StatusOK, &op); err != nil {
		return op, err
	}
	// Decode aliases at the HTTP boundary so all worker decisions use a
	// single checked identifier and state, including after an application restart.
	op.ID = reviveEntityID(op.ID, op.OperationID)
	op.State = reviveEntityID(op.State, op.Status)
	op.ErrorCode = reviveErrorCode(op.LastError)
	op.PublicError = reviveDiagnostic(op.LastError, op.ErrorCode)
	op.LastError = nil
	return op, nil
}

// request sends a bounded authenticated call and decodes direct and wrapped
// JSON responses. Transport failures do not reveal headers, URLs or server
// bodies. Only the caller's expected HTTP status permits successful decoding.
func (c *ReviveClient) request(ctx context.Context, method, path, key string, body []byte, expectedStatus int, output any) error {
	if !c.Configured() {
		return operation.NeedsAction("服务端缺少 REVIVE_API_KEY")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return operation.NeedsAction("构造 ReviveToken 请求失败")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// The server may already have accepted a POST. Retrying returns to
		// the same durable submission stage without exposing transport details.
		return operation.RetryLater("ReviveToken 连接失败或超时，等待按原任务重试")
	}
	defer func() { _ = resp.Body.Close() }()
	// Bound both success and error bodies before decoding. The extra byte
	// distinguishes an exact fit from a truncated response requiring recovery.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, reviveBodyLimit+1))
	if resp.StatusCode != expectedStatus {
		return reviveHTTPError(resp, raw)
	}
	if err != nil || len(raw) > reviveBodyLimit {
		return operation.RetryLater("ReviveToken 响应读取失败，等待重试")
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return operation.RetryLater("ReviveToken 响应格式无效，等待重试")
	}
	// Both direct and data-wrapped responses carry the same operation fields.
	// Process a wrapper only when the server actually provided one.
	if len(envelope.Data) > 0 {
		raw = envelope.Data
	}
	if string(raw) == "null" || json.Unmarshal(raw, output) != nil {
		return operation.RetryLater("ReviveToken 响应格式无效，等待重试")
	}
	return nil
}

// reviveHTTPError classifies client mistakes, terminal binding conflicts and
// transient service failures. Unknown remote text stays private. A protocol
// upgrade response always stops the job and leaves the provider in place.
func reviveHTTPError(resp *http.Response, body []byte) error {
	status := resp.StatusCode
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return operation.NeedsAction(fmt.Sprintf("ReviveToken HTTP %d，请核对接入密钥和 accounts:read、accounts:sync 权限", status))
	case http.StatusTooManyRequests:
		// Give the remote service its requested retry interval while the
		// durable operation deadline still caps the worker's retry budget.
		return operation.RetryAfter("ReviveToken 限流，等待重试", reviveRetryDelay(resp.Header.Get("Retry-After")))
	}
	if code := reviveErrorCode(body); code != "" {
		message := fmt.Sprintf("ReviveToken HTTP %d %s", status, reviveCodeMessage(code))
		switch code {
		case "RELOGIN_TARGET_CHANGED":
			return providercore.ErrReloginTargetChanged
		case "RELOGIN_PROTOCOL_UPGRADE_REQUIRED", "RELOGIN_TARGET_REQUIRED":
			return operation.NeedsAction(message)
		default:
			return operation.Failure(message)
		}
	}
	switch {
	case status == http.StatusUnprocessableEntity:
		return operation.NeedsAction("ReviveToken HTTP 422，请核对重登请求字段和原账号身份")
	case status == http.StatusNotFound:
		return operation.Failure("ReviveToken HTTP 404，原档案或操作不存在，请核对原账号")
	case status == http.StatusConflict:
		return operation.NeedsAction("ReviveToken HTTP 409，操作冲突，请核对原账号和后端版本")
	case status >= http.StatusInternalServerError || status == http.StatusRequestTimeout:
		return operation.RetryLater(fmt.Sprintf("ReviveToken HTTP %d，等待重试原任务", status))
	default:
		return operation.NeedsAction(fmt.Sprintf("ReviveToken 接口返回意外状态 %d", status))
	}
}

// reviveCodeMessage maps recognized service codes to actionable public text.
// Returning an empty string for unknown input prevents arbitrary upstream
// values from entering logs or durable administrator-facing job history.
func reviveCodeMessage(code string) string {
	switch code {
	case "RELOGIN_PROTOCOL_UPGRADE_REQUIRED":
		return code + "：原记录已保留，请更新 TokenRouter 后端并重新预检"
	case "RELOGIN_TARGET_CHANGED":
		return code + "：档案绑定已改变，请重新预检"
	case "RELOGIN_TARGET_REQUIRED":
		return code + "：缺少原提供商或完整身份，请核对档案"
	case "RELOGIN_PROVIDER_NOT_FOUND":
		return code + "：原提供商不存在，重登已停止"
	case "IDENTITY_MISMATCH":
		return code + "：邮箱、工作区、用户或提供商类型不匹配"
	case "ACCOUNT_BUSY":
		return code + "：账号已有其他操作"
	case "SUPERSEDED":
		return code + "：已有更新的授权，当前操作已停止"
	default:
		return ""
	}
}

// reviveErrorCode reads a known code from direct, error and detail
// envelopes. It examines only named diagnostic fields so nested credential
// material and arbitrary prose cannot become public error codes.
func reviveErrorCode(raw []byte) string {
	var data any
	if json.Unmarshal(raw, &data) != nil {
		return ""
	}
	return reviveKnownCode(data, 0)
}

// reviveKnownCode walks the bounded service error envelopes and returns
// only recognized code literals. Strings may include a description after the
// code, but the description never participates in the public explanation.
func reviveKnownCode(value any, depth int) string {
	// Nested detail and error envelopes require only a few levels.
	if depth > 4 {
		return ""
	}
	switch v := value.(type) {
	case string:
		code := strings.FieldsFunc(v, func(r rune) bool {
			return r == ' ' || r == ':' || r == '：' || r == '\n'
		})
		if len(code) > 0 && reviveCodeMessage(code[0]) != "" {
			return code[0]
		}
	case map[string]any:
		for _, field := range []string{"code", "error_code", "reason", "error", "detail", "last_error", "message", "data"} {
			if code := reviveKnownCode(v[field], depth+1); code != "" {
				return code
			}
		}
	}
	return ""
}

// reviveDiagnostic displays recognized last_error values without persisting
// arbitrary login output. Unrecognized free text may contain passwords,
// cookies or raw token responses and receives a fixed operator explanation.
func reviveDiagnostic(raw json.RawMessage, code string) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if code != "" {
		return reviveCodeMessage(code)
	}
	var message string
	if json.Unmarshal(raw, &message) != nil {
		var detail struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		}
		if json.Unmarshal(raw, &detail) == nil {
			message = detail.Message
			if message == "" {
				message = detail.Code
			}
		}
	}
	switch strings.ToLower(strings.TrimSpace(message)) {
	case "invalid_grant", "access_denied", "login failed", "oauth failed", "oauth login failed",
		"authentication failed", "authorization failed", "invalid credentials", "invalid password",
		"mfa required", "verification required", "timeout", "timed out", "cancelled",
		"登录失败", "授权失败", "需要二次验证", "登录超时", "操作已取消":
		return strings.TrimSpace(message)
	default:
		return "last_error 已脱敏，请按任务编号核对 ReviveToken 登录结果"
	}
}

// reviveRetryDelay parses either form of Retry-After. An unrecognized value
// uses the worker's normal polling interval so malformed headers cannot
// trigger an immediate retry loop.
func reviveRetryDelay(header string) time.Duration {
	if seconds, err := strconv.ParseInt(header, 10, 32); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(header); err == nil {
		return time.Until(when)
	}
	return 4 * time.Second
}

// reviveEntityID reconciles equivalent wire fields. Missing aliases are
// allowed, but two conflicting observations yield an empty value so the
// caller can reject the ambiguous response.
func reviveEntityID(id, alternate string) string {
	switch {
	case id == "":
		return alternate
	case alternate == "" || alternate == id:
		return id
	default:
		return ""
	}
}
