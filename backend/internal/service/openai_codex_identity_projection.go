package service

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const codexAccountIdentityProjectionContextKey = "codex_account_identity_projection"

// 同义字段按优先级读取；只同步已经存在的别名，避免扩张上游协议表面。
var codexIdentityAliases = []struct {
	kind  string
	names []string
}{
	{"installation", []string{"x-codex-installation-id", "installation_id"}},
	{"session", []string{"session-id", "session_id"}},
	{"thread", []string{"thread-id", "thread_id"}},
	{"turn", []string{"turn-id", "turn_id"}},
	{"window", []string{"x-codex-window-id", "window-id", "window_id"}},
	{"request", []string{"x-client-request-id"}},
}

// 快照只属于当前凭据和租户；头与正文共享结果，重试不得再次哈希派生值。
type codexAccountIdentityProjection struct {
	namespace string
	apiKeyID  int64
	raw       map[string]string
	scoped    map[string]string
}

func codexIdentityMetadata(values map[string]any) map[string]any {
	result := map[string]any{}
	if raw, ok := values[openAIWSTurnMetadataHeader].(string); ok {
		_ = json.Unmarshal([]byte(raw), &result)
	}
	return result
}

func codexIdentityMapValue(values map[string]any, names []string) string {
	for _, name := range names {
		if raw, ok := values[name].(string); ok && strings.TrimSpace(raw) != "" {
			return strings.TrimSpace(raw)
		}
	}
	return ""
}

func syncCodexIdentityAliasesMap(values map[string]any, scoped map[string]string) bool {
	changed := false
	for _, group := range codexIdentityAliases {
		value := scoped[group.kind]
		if value == "" {
			continue
		}
		for _, name := range group.names {
			if old, exists := values[name]; exists && old != value {
				values[name] = value
				changed = true
			}
		}
	}
	return changed
}

func syncCodexIdentityAliasesHeaders(headers http.Header, scoped map[string]string) {
	for _, group := range codexIdentityAliases {
		value := scoped[group.kind]
		if value == "" {
			continue
		}
		for _, name := range group.names {
			if _, exists := headers[http.CanonicalHeaderKey(name)]; exists {
				headers.Set(name, value)
			}
		}
	}
}

func applyCodexIdentityProjectionMetadata(values map[string]any, scoped map[string]string) bool {
	changed := syncCodexIdentityAliasesMap(values, scoped)
	embedded := codexIdentityMetadata(values)
	if syncCodexIdentityAliasesMap(embedded, scoped) {
		if encoded, err := json.Marshal(embedded); err == nil {
			values[openAIWSTurnMetadataHeader] = string(encoded)
			changed = true
		}
	}
	return changed
}

func stageAndApplyCodexAccountIdentity(c *gin.Context, account *Account, apiKeyID int64, body map[string]any) bool {
	namespace := codexAccountIdentityNamespace(account)
	if body == nil || namespace == "" {
		return false
	}
	metadata, _ := body["client_metadata"].(map[string]any)
	embedded := codexIdentityMetadata(metadata)
	headerValues := map[string]any{}
	if c.Request != nil {
		for _, group := range codexIdentityAliases {
			for _, name := range group.names {
				if value := strings.TrimSpace(c.GetHeader(name)); value != "" {
					headerValues[name] = value
				}
			}
		}
		headerValues[openAIWSTurnMetadataHeader] = c.GetHeader(openAIWSTurnMetadataHeader)
	}
	headerEmbedded := codexIdentityMetadata(headerValues)
	projection := &codexAccountIdentityProjection{namespace: namespace, apiKeyID: apiKeyID, raw: map[string]string{}, scoped: map[string]string{}}
	cacheKey, _ := body["prompt_cache_key"].(string)
	cacheKey = strings.TrimSpace(cacheKey)
	cacheUsesSession := false
	for _, group := range codexIdentityAliases {
		// 明确的会话头优先，其次正文，最后嵌套元数据。冲突别名统一到此选择。
		for _, source := range []map[string]any{headerValues, metadata, headerEmbedded, embedded} {
			raw := codexIdentityMapValue(source, group.names)
			if projection.raw[group.kind] == "" {
				projection.raw[group.kind] = raw
			}
			if group.kind == "session" && cacheKey != "" {
				for _, name := range group.names {
					if value, ok := source[name].(string); ok && strings.TrimSpace(value) == cacheKey {
						cacheUsesSession = true
					}
				}
			}
		}
	}
	if projection.raw["session"] == "" {
		projection.raw["session"] = cacheKey
		cacheUsesSession = cacheKey != ""
	}
	for kind, raw := range projection.raw {
		projection.scoped[kind] = scopeCodexAccountIdentityValue(account, apiKeyID, kind, raw)
	}
	c.Set(codexAccountIdentityProjectionContextKey, projection)
	changed := applyCodexIdentityProjectionMetadata(metadata, projection.scoped)
	if cacheKey != "" {
		next := scopeCodexAccountIdentityValue(account, apiKeyID, "prompt-cache", cacheKey)
		if cacheUsesSession {
			next = projection.scoped["session"]
		}
		if next != cacheKey {
			body["prompt_cache_key"] = next
			changed = true
		}
	}
	return changed
}

// 账号切换与租户边界必须同时匹配，不能读取其他 attempt 的旧快照。
func stagedCodexAccountIdentityProjection(c *gin.Context, account *Account, apiKeyID int64) *codexAccountIdentityProjection {
	if c == nil {
		return nil
	}
	value, _ := c.Get(codexAccountIdentityProjectionContextKey)
	projection, _ := value.(*codexAccountIdentityProjection)
	if projection == nil || projection.namespace != codexAccountIdentityNamespace(account) || projection.apiKeyID != apiKeyID {
		return nil
	}
	return projection
}

func applyStagedCodexAccountIdentityHeaders(c *gin.Context, account *Account, apiKeyID int64, headers http.Header) {
	projection := stagedCodexAccountIdentityProjection(c, account, apiKeyID)
	if projection == nil || headers == nil {
		return
	}
	syncCodexIdentityAliasesHeaders(headers, projection.scoped)
	if session := projection.scoped["session"]; session != "" {
		headers.Set("session_id", session)
		// conversation_id 仅在原来采用会话回退时同步，保留独立 conversation 的语义。
		originalConversation := strings.TrimSpace(c.GetHeader("conversation_id"))
		if headers.Get("conversation_id") != "" {
			if originalConversation == "" || originalConversation == projection.raw["session"] {
				headers.Set("conversation_id", session)
			} else {
				headers.Set("conversation_id", isolateOpenAIUpstreamSessionID(apiKeyID, account, originalConversation))
			}
		}
	}
	embedded := map[string]any{openAIWSTurnMetadataHeader: headers.Get(openAIWSTurnMetadataHeader)}
	if applyCodexIdentityProjectionMetadata(embedded, projection.scoped) {
		headers.Set(openAIWSTurnMetadataHeader, embedded[openAIWSTurnMetadataHeader].(string))
	}
}

// 收敛模式只覆盖其承诺的身份层，off/device 不改变租户会话隔离。
func codexFingerprintIdentityValues(ids *codexFingerprintIDs) map[string]string {
	values := map[string]string{"installation": ids.installationID}
	if ids.mode != codexFingerprintDevice {
		values["session"] = ids.sessionID
		values["thread"] = ids.threadID
		values["turn"] = ids.turnID
		values["window"] = ids.windowID
		values["request"] = ids.threadID
	}
	return values
}

func syncCodexFingerprintMetadataAliases(metadata, fields map[string]any) {
	values := map[string]string{}
	for _, group := range codexIdentityAliases {
		values[group.kind] = codexIdentityMapValue(fields, group.names)
	}
	if thread, ok := fields["thread_id"].(string); ok {
		values["request"] = thread
	}
	syncCodexIdentityAliasesMap(metadata, values)
}
