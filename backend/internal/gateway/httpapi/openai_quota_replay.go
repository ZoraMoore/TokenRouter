package httpapi

import (
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
)

// openai_quota_replay.go verifies the HTTP request and output boundaries for
// changing OpenAI OAuth accounts after quota exhaustion. This proof uses the
// retained client document and the actual downstream writer. A provider can
// reject a request before producing content while the request itself still
// depends on that provider's files or continuation state.
//
// Gateway heartbeats can commit HTTP headers without starting an upstream
// response. Their bytes are excluded using the same accounting as other text
// retries. Once any business output is written, the original upstream error
// ends the attempt through its own protocol. Adapters separately reject
// endpoint-specific requests such as Compact; this shared check covers the
// state and resource references that can appear across text protocols.

// The inspection limit bounds recursion into client-supplied content and tool definitions.
const quotaReplayMaxJSONDepth = 64

// OpenAIAccountQuotaReplayAllowed reports whether a live HTTP text request
// with its complete admitted body can cross OAuth credentials. Zero business
// bytes, a valid self-contained JSON document, and absence of known
// provider-bound session data are all required. The text loop separately
// checks partial usage and admission budget.
func OpenAIAccountQuotaReplayAllowed(c *gin.Context, body []byte) bool {
	if c == nil || c.Request == nil || c.Writer == nil || c.Request.Context().Err() != nil ||
		GetOpenAIClientTransport(c) == OpenAIClientTransportWS || HeartbeatAdjustedWrittenSize(c) > 0 {
		return false
	}
	ctx := c.Request.Context()
	if _, bound := requeststate.GuardianParentAffinityFromContext(ctx); bound || c.GetHeader(CodexTurnStateHeader) != "" {
		return false
	}
	if image, _ := GetOpenAIImageIntentHint(c); image || requeststate.OpenAIImageGenerationIntentFromContext(ctx) {
		return false
	}
	if !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() || quotaReplayReference(root.Get("previous_response_id")) || quotaReplayReference(root.Get("conversation")) {
		return false
	}
	for _, field := range []string{"input", "messages", "tools", "tool_resources", "attachments"} {
		if quotaReplayHasBoundContent(root.Get(field), 0) {
			return false
		}
	}
	return true
}

// quotaReplayHasBoundContent finds provider-owned resources and encrypted
// state in structured request content. It excludes function input schemas
// because they describe arguments and do not carry resources by themselves.
// Content exceeding the nesting limit cannot prove replay safety.
func quotaReplayHasBoundContent(node gjson.Result, depth int) bool {
	if !node.IsObject() && !node.IsArray() {
		return false
	}
	if depth >= quotaReplayMaxJSONDepth {
		return true
	}
	switch node.Get("type").Str {
	case "item_reference", "image_generation", "computer_use_preview", "computer_use", "redacted_thinking":
		return true
	}
	bound := false
	node.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "encrypted_content", "encrypted_reasoning", "file_id", "file_ids", "vector_store_ids", "container_id", "attachment_id", "signature", "thought_signature":
			bound = quotaReplayReference(value)
		case "parameters", "input_schema", "inputSchema":
		default:
			bound = quotaReplayHasBoundContent(value, depth+1)
		}
		return !bound
	})
	return bound
}

// quotaReplayReference treats nonempty supplied references as provider-bound
// evidence. Missing, null, empty string and empty array values do not name a
// resource. Other shapes are conservatively treated as supplied references.
func quotaReplayReference(value gjson.Result) bool {
	switch {
	case value.Type == gjson.Null:
		return false
	case value.Type == gjson.String:
		return strings.TrimSpace(value.Str) != ""
	case value.IsArray():
		return value.Get("#").Int() > 0
	default:
		return true
	}
}
