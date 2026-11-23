package openai

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// tool_continuation.go evaluates tool-result history and checks whether call or
// reference identities cover continuation outputs.
// A tool result can depend on a prior upstream response even when the request
// contains some tool-call context. Preliminary validation asks whether an
// output and any nonblank call context exist; that decision can accept
// unrelated context. Moving or rebuilding a continuation needs a stronger
// comparison in which every output ID has call or reference evidence.
//
// Decoded-map scans require actual string IDs, while raw byte scans use gjson
// string forms and borrowed request storage. The full raw coverage scan
// accepts an input array or one object and examines all outputs. Coarse scans
// can stop early, so their missing-ID and reference flags describe the items
// inspected under their individual rules; callers retain continuation state or
// reject recovery using the appropriate result.

// ToolContinuationSignals records decoded-array observations used by WebSocket
// continuation inference. FunctionCallOutput field names cover all four
// recognized Codex output types, and their flags have independent evidence
// rules.
type ToolContinuationSignals struct {
	// HasFunctionCallOutput records any recognized output, while
	// HasFunctionCallOutputMissingCallID marks an output with no nonblank string
	// call ID. Those observations remain independent of reference coverage for
	// other outputs.
	HasFunctionCallOutput              bool // recognized output item observed
	HasFunctionCallOutputMissingCallID bool // observed output lacks string ID
	// HasToolCallContext means some recognized call has a nonblank string
	// call_id; that call can be unrelated to the output IDs.
	HasToolCallContext bool // nonblank call context observed
	// HasItemReference records the literal item_reference type even when its id
	// is blank or has another decoded type.
	HasItemReference bool // literal reference item observed
	// HasItemReferenceForAllCallIDs covers the unique nonblank IDs in
	// FunctionCallOutputCallIDs. Missing output IDs are tracked separately and do
	// not force this flag false; the returned slice has unspecified order.
	HasItemReferenceForAllCallIDs bool     // nonblank outputs fully referenced
	FunctionCallOutputCallIDs     []string // unique trimmed output call IDs
}

// FunctionCallOutputValidation records coarse output/context evidence for
// preliminary HTTP-style gates. Its scanners can stop early and do not
// establish identity coverage for every output.
type FunctionCallOutputValidation struct {
	HasDesktopContext   bool
	UnmatchedInputIndex int64

	HasFunctionCallOutput              bool
	HasToolCallContext                 bool
	HasFunctionCallOutputMissingCallID bool
	HasItemReferenceForAllCallIDs      bool
	// 缺编号时记录第一个需要客户端配对的输出，InputIndex 从零开始。
	MissingCallIDItemType   string
	MissingCallIDInputIndex int64
}

// ToolCallOutputContextCoverage reports raw-input identity matching before
// callers discard an upstream continuation chain.
type ToolCallOutputContextCoverage struct {
	HasFunctionCallOutput bool // recognized output item observed
	// ContextCoversAllCallIDs requires an output and a nonblank call_id on every
	// output. Each distinct trimmed ID must match a call-context call_id or
	// literal item_reference id from the same input.
	ContextCoversAllCallIDs bool // every observed output ID matched
}

// IsCodexToolCallContextItemType recognizes the supported call-context labels
// after trimming surrounding whitespace.
func IsCodexToolCallContextItemType(typ string) bool {
	switch strings.TrimSpace(typ) {
	case "tool_call",
		"function_call",
		"local_shell_call",
		"tool_search_call",
		"custom_tool_call",
		"mcp_tool_call":
		return true
	default:
		return false
	}
}

// IsCodexToolCallOutputItemType recognizes the four supported output labels
// after trimming surrounding whitespace.
func IsCodexToolCallOutputItemType(typ string) bool {
	switch strings.TrimSpace(typ) {
	case "function_call_output",
		"tool_search_output",
		"custom_tool_call_output",
		"mcp_tool_call_output":
		return true
	default:
		return false
	}
}

// NeedsToolContinuation reports a nonblank string previous ID, nonempty
// decoded tools/choice, or exact Codex call/output/reference labels in an
// input array. Unsupported input shapes contribute no item signal; this
// classification does not validate a continuation chain.
func NeedsToolContinuation(reqBody map[string]any) bool {
	if reqBody == nil {
		return false
	}
	if HasNonEmptyString(reqBody["previous_response_id"]) {
		return true
	}
	if HasToolsSignal(reqBody) {
		return true
	}
	if HasToolChoiceSignal(reqBody) {
		return true
	}
	input, ok := reqBody["input"].([]any)
	if !ok {
		return false
	}
	for _, item := range input {
		itemMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		itemType, _ := itemMap["type"].(string)
		if !IsStandaloneClientItemMap(itemMap) && (IsCodexToolCallItemType(itemType) || itemType == "item_reference") {
			return true
		}
	}
	return false
}

// AnalyzeToolContinuationSignals scans a decoded []any input array for output,
// context, and reference evidence. Unsupported request/item shapes produce no
// observation, and ID fields must be actual strings. Output IDs are trimmed,
// deduplicated, and returned in unspecified order.
//
// Any call with a nonblank ID establishes context presence, even if unrelated
// to an output. Reference coverage compares the unique nonblank output IDs
// with literal item_reference IDs; outputs lacking IDs set their own flag and
// do not force that coverage flag false. Callers combine these observations
// according to their continuation policy rather than treating context presence
// as a matched history.
func AnalyzeToolContinuationSignals(reqBody map[string]any) ToolContinuationSignals {
	signals := ToolContinuationSignals{}
	if reqBody == nil {
		return signals
	}
	input, ok := reqBody["input"].([]any)
	if !ok {
		return signals
	}

	var callIDs map[string]struct{}
	var referenceIDs map[string]struct{}

	for _, item := range input {
		itemMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		itemType, _ := itemMap["type"].(string)
		switch {
		case IsCodexToolCallContextItemType(itemType):
			callID, _ := itemMap["call_id"].(string)
			if strings.TrimSpace(callID) != "" {
				signals.HasToolCallContext = true
			}
		case IsCodexToolCallOutputItemType(itemType):
			if IsStandaloneClientItemMap(itemMap) || IsHostedToolSearchOutputMap(itemMap) {
				continue
			}
			signals.HasFunctionCallOutput = true
			callID, _ := itemMap["call_id"].(string)
			callID = strings.TrimSpace(callID)
			if callID == "" {
				signals.HasFunctionCallOutputMissingCallID = true
				continue
			}
			if callIDs == nil {
				callIDs = make(map[string]struct{})
			}
			callIDs[callID] = struct{}{}
		case itemType == "item_reference":
			signals.HasItemReference = true
			idValue, _ := itemMap["id"].(string)
			idValue = strings.TrimSpace(idValue)
			if idValue == "" {
				continue
			}
			if referenceIDs == nil {
				referenceIDs = make(map[string]struct{})
			}
			referenceIDs[idValue] = struct{}{}
		}
	}

	if len(callIDs) == 0 {
		return signals
	}
	signals.FunctionCallOutputCallIDs = make([]string, 0, len(callIDs))
	allReferenced := len(referenceIDs) > 0
	for callID := range callIDs {
		signals.FunctionCallOutputCallIDs = append(signals.FunctionCallOutputCallIDs, callID)
		if allReferenced {
			if _, ok := referenceIDs[callID]; !ok {
				allReferenced = false
			}
		}
	}
	signals.HasItemReferenceForAllCallIDs = allReferenced
	return signals
}

// ValidateFunctionCallOutputContextBytes collects coarse flags from a raw
// input array using gjson string forms. Empty or unsupported containers
// produce zero flags, and complete-document validation belongs to the caller.
// Keep body bytes unchanged during the synchronous borrowed-view scan.
//
// The scan can stop after observing an output and some nonblank call context.
// Missing output IDs encountered before that stop remain recorded; later items
// may be unexamined. Without context, nonblank output IDs are compared against
// reference IDs, while missing IDs remain a separate result. This preliminary
// gate does not establish all-output context coverage, and its coercion or
// early missing-ID observations can differ from the decoded-map helper.
func ValidateFunctionCallOutputContextBytes(body []byte) FunctionCallOutputValidation {
	input := wirejson.ParseView(body).Get("input")
	if !input.IsArray() {
		return FunctionCallOutputValidation{}
	}
	return validateToolOutputItems(body, input)
}

func validateToolOutputItems(body []byte, input gjson.Result) FunctionCallOutputValidation {
	result := FunctionCallOutputValidation{}
	// 延迟分配以减少普通对话的开销。
	var outputs map[string]int64
	var contextIDs map[string]struct{}
	var names map[string]bool
	check := func(index, item gjson.Result) bool {
		kind := item.Get("type").String()
		switch {
		case IsCodexToolCallOutputItemType(kind):
			id := item.Get("call_id")
			callID := strings.TrimSpace(id.Str)
			// Codex 客户端独立条目跳过配对。HTTP 入口通常已把它们改写为用户消息，
			// 请求含重复 JSON 键时条目保持原样到达这里，标记为桌面上下文后由入口的重复键检查拒绝。
			if IsCodexClientItem(item) {
				result.HasDesktopContext = true
				return true
			}
			if IsDesktopContext(item) {
				result.HasDesktopContext = true
				if names == nil {
					names = desktopToolNames(body)
				}
				if !names[item.Get("name").Str] {
					return true
				}
			}
			if kind == "tool_search_output" && item.Get("execution").Str == "server" && id.Type == gjson.Null && id.Exists() {
				return true
			}
			result.HasFunctionCallOutput = true
			if callID == "" {
				result.noteMissingHTTPCallID(index.Int(), kind)
			} else {
				if outputs == nil {
					outputs = map[string]int64{}
				}
				if _, exists := outputs[callID]; !exists {
					outputs[callID] = index.Int()
				}
			}
		case IsCodexToolCallContextItemType(kind), kind == "item_reference":
			callID := strings.TrimSpace(item.Get("call_id").Str)
			if kind == "item_reference" {
				callID = strings.TrimSpace(item.Get("id").Str)
			} else if callID != "" {
				result.HasToolCallContext = true
			}
			if callID != "" {
				if contextIDs == nil {
					contextIDs = map[string]struct{}{}
				}
				contextIDs[callID] = struct{}{}
			}
		}
		return true
	}
	if input.IsArray() {
		input.ForEach(check)
	} else if input.IsObject() {
		check(gjson.Result{}, input)
	}
	result.HasItemReferenceForAllCallIDs = len(outputs) > 0
	var unmatched bool
	for id, index := range outputs {
		if _, ok := contextIDs[id]; !ok {
			result.HasItemReferenceForAllCallIDs = false
			if !unmatched || index < result.UnmatchedInputIndex {
				result.UnmatchedInputIndex = index
			}
			unmatched = true
		}
	}
	return result
}

// AnalyzeToolCallOutputContextCoverageBytes 检查移除 previous_response_id 后能否恢复全部工具配对。
func AnalyzeToolCallOutputContextCoverageBytes(body []byte) ToolCallOutputContextCoverage {
	v := validateToolOutputItems(body, wirejson.ParseView(body).Get("input"))
	return ToolCallOutputContextCoverage{HasFunctionCallOutput: v.HasFunctionCallOutput, ContextCoversAllCallIDs: v.HasItemReferenceForAllCallIDs && !v.HasFunctionCallOutputMissingCallID}
}

// ValidateFunctionCallOutputContext 与 HTTP 入站使用相同的配对规则。
func ValidateFunctionCallOutputContext(reqBody map[string]any) FunctionCallOutputValidation {
	body, err := wirejson.Marshal(reqBody)
	if err != nil {
		return FunctionCallOutputValidation{}
	}
	return ValidateFunctionCallOutputContextBytes(body)
}

// noteMissingHTTPCallID 保存第一个无编号工具结果的原始位置。
func (v *FunctionCallOutputValidation) noteMissingHTTPCallID(index int64, itemType string) {
	if !v.HasFunctionCallOutputMissingCallID {
		v.HasFunctionCallOutputMissingCallID = true
		v.MissingCallIDItemType = strings.TrimSpace(itemType)
		v.MissingCallIDInputIndex = index
	}
}

// HasFunctionCallOutput delegates decoded-array signal collection and reports
// any recognized Codex output type. Nil requests and unsupported input
// containers return false; the result is presence evidence, independent of IDs
// or matching context.
func HasFunctionCallOutput(reqBody map[string]any) bool {
	return AnalyzeToolContinuationSignals(reqBody).HasFunctionCallOutput
}

// HasItemReferenceForCallIDs matches every supplied trimmed call ID against
// trimmed literal item_reference IDs in a decoded input array. Nil requests,
// empty ID lists, unsupported input, or no nonblank references return false.
// Repeated requested IDs can share one reference entry.
//
// The helper compares the provided ID list rather than deriving output IDs or
// checking their call contexts. A blank requested ID fails because blank
// references are excluded. Matching establishes string-set coverage only; the
// caller determines whether those references belong to valid upstream objects
// and whether other continuation requirements are satisfied.
func HasItemReferenceForCallIDs(reqBody map[string]any, callIDs []string) bool {
	if reqBody == nil || len(callIDs) == 0 {
		return false
	}
	input, ok := reqBody["input"].([]any)
	if !ok {
		return false
	}
	referenceIDs := make(map[string]struct{})
	for _, item := range input {
		itemMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		itemType, _ := itemMap["type"].(string)
		if itemType != "item_reference" {
			continue
		}
		idValue, _ := itemMap["id"].(string)
		idValue = strings.TrimSpace(idValue)
		if idValue == "" {
			continue
		}
		referenceIDs[idValue] = struct{}{}
	}
	if len(referenceIDs) == 0 {
		return false
	}
	for _, callID := range callIDs {
		if _, ok := referenceIDs[strings.TrimSpace(callID)]; !ok {
			return false
		}
	}
	return true
}

// HasNonEmptyString reports whether the value is a string containing
// non-whitespace text.
func HasNonEmptyString(value any) bool {
	stringValue, ok := value.(string)
	return ok && strings.TrimSpace(stringValue) != ""
}

// HasToolsSignal reports a nonempty []any value under tools in the decoded
// request map. Missing, nil, empty, and differently typed collections return
// false; the signal does not validate individual tool declarations.
func HasToolsSignal(reqBody map[string]any) bool {
	raw, exists := reqBody["tools"]
	if !exists || raw == nil {
		return false
	}
	if tools, ok := raw.([]any); ok {
		return len(tools) > 0
	}
	return false
}

// HasToolChoiceSignal reports a nonblank string or nonempty decoded map under
// tool_choice. Any such string, including none, supplies this signal; absent,
// nil, empty, and other typed values return false.
func HasToolChoiceSignal(reqBody map[string]any) bool {
	raw, exists := reqBody["tool_choice"]
	if !exists || raw == nil {
		return false
	}
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value) != ""
	case map[string]any:
		return len(value) > 0
	default:
		return false
	}
}
