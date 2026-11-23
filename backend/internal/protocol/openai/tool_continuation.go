package openai

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// ToolContinuationSignals holds input signals collected in one scan for tool continuation checks.
type ToolContinuationSignals struct {
	HasFunctionCallOutput              bool
	HasFunctionCallOutputMissingCallID bool
	HasToolCallContext                 bool
	HasItemReference                   bool
	HasItemReferenceForAllCallIDs      bool
	FunctionCallOutputCallIDs          []string
}

// FunctionCallOutputValidation holds preliminary context checks for Codex tool outputs.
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

// ToolCallOutputContextCoverage describes whether input contains the context needed for each tool output
// when a caller considers removing previous_response_id.
type ToolCallOutputContextCoverage struct {
	HasFunctionCallOutput bool
	// ContextCoversAllCallIDs requires at least one tool output and a nonempty call_id on every output.
	// Each call_id must match a tool call context call_id or an item_reference id in input.
	// Missing coverage means removing previous_response_id can leave an output unresolved,
	// causing upstream rejection with "No tool call found for function call output".
	ContextCoversAllCallIDs bool
}

// IsCodexToolCallContextItemType recognizes item types that carry tool call context.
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

// IsCodexToolCallOutputItemType recognizes Codex tool output item types.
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

// NeedsToolContinuation reports whether a request contains continuation signals.
// Signals include previous_response_id, tool calls or outputs, item_reference,
// and nonempty tools or tool_choice declarations.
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

// AnalyzeToolContinuationSignals scans input once for tool outputs, call context, and item references.
// Fields named FunctionCallOutput cover every Codex output type:
// function_call_output, tool_search_output, custom_tool_call_output, and mcp_tool_call_output.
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

// ValidateFunctionCallOutputContextBytes 检查每个客户端工具结果的编号和历史引用。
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

// HasFunctionCallOutput reports whether input contains a Codex tool output requiring continuation checks.
// It recognizes function_call_output and the other Codex output types.
func HasFunctionCallOutput(reqBody map[string]any) bool {
	return AnalyzeToolContinuationSignals(reqBody).HasFunctionCallOutput
}

// HasItemReferenceForCallIDs reports whether references cover every supplied call ID.
// It supports continuation checks for requests relying on reference items.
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

// HasNonEmptyString reports whether value is a string with non-whitespace content.
func HasNonEmptyString(value any) bool {
	stringValue, ok := value.(string)
	return ok && strings.TrimSpace(stringValue) != ""
}

// HasToolsSignal reports whether tools is a nonempty []any.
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

// HasToolChoiceSignal reports whether tool_choice is a nonempty string or map.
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
