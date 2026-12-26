package openai

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// response_reconstruction.go reconstructs Responses terminal output arrays from
// completed stream items or accumulated delta fragments.
// A Responses terminal event may carry fewer output items than the preceding
// response.output_item.done events or arrive with an empty output array. Keeping
// each raw completed item preserves its reported identity, content structure,
// and unmodeled vendor fields when rebuilding that terminal array. Streaming
// reconstruction orders stored items by output_index and replaces repeated
// observations at the same index, whereas buffered SSE reconstruction retains
// arrival order and deduplicates by item identity.
//
// When completed items are absent, delta accumulation supplies modeled
// reasoning, message text, and function or custom tool calls followed by
// separately observed image-generation items. Selecting completed items before
// delta accumulation prevents combining two representations of the same turn,
// while added compaction items supplement buffered reconstruction only when no
// completed compaction item was recorded.

// bufferedFuncCall stores added-item call identity and accumulated raw argument
// or custom-input fragments for one delta-reconstructed tool invocation.
type bufferedFuncCall struct {
	// Type, CallID, and Name record initial tool metadata announced on
	// response.output_item.added. Subsequent delta events append raw fragments to
	// Args through outputIndexToFuncIdx without overwriting any identity string.
	Type   string // added item kind ("function_call" or "custom_tool_call")
	CallID string // added call correlation identifier
	Name   string // added tool name
	// Args accumulates raw function argument or custom tool input fragments in
	// arrival order. Elements are held by pointer in funcCalls so slice growth
	// never relocates a nonzero strings.Builder.
	Args strings.Builder // accumulated raw argument or input text
}

// BufferedResponseAccumulator collects modeled text, reasoning, and tool-call
// deltas for empty terminal output reconstruction. Construct it with
// NewBufferedResponseAccumulator and serialize mutation on the returned pointer,
// because used strings.Builder fields reject writes after a value copy.
type BufferedResponseAccumulator struct {
	// text and reasoning retain independent delta streams. BuildOutput emits
	// reasoning before message text regardless of arrival order, and reading
	// neither buffer clears accumulated state.
	text      strings.Builder // accumulated visible output text
	reasoning strings.Builder // accumulated reasoning summary text
	// funcCalls and outputIndexToFuncIdx pair call addition order with stream
	// output_index positions. Pointer elements keep each call's strings.Builder
	// address stable across slice growth when parallel tool deltas interleave;
	// reused output indexes bind subsequent deltas to the newly appended record.
	funcCalls            []*bufferedFuncCall // tool calls in addition order
	outputIndexToFuncIdx map[int]int         // stream output_index to funcCalls index
}

// NewBufferedResponseAccumulator allocates an empty delta accumulator with an
// initialized output-index lookup map. Callers serialize mutation and keep the
// returned accumulator referenced by pointer so its internal strings.Builder
// values are never copied after writes.
func NewBufferedResponseAccumulator() *BufferedResponseAccumulator {
	return &BufferedResponseAccumulator{
		outputIndexToFuncIdx: make(map[int]int),
	}
}

// ProcessEvent records output-text deltas, reasoning deltas, and function or
// custom tool additions plus their indexed argument fragments. Callers pass a
// non-nil event to an accumulator created by NewBufferedResponseAccumulator;
// unrelated event types and completed item snapshots are ignored.
//
// Call kind, correlation, and name come from response.output_item.added, while
// function argument and custom tool input deltas append raw text into Args.
// Storing pointer entries in funcCalls allows interleaved deltas across parallel
// tool calls even after the slice reallocates.
func (a *BufferedResponseAccumulator) ProcessEvent(event *ResponsesStreamEvent) {
	switch event.Type {
	case "response.output_text.delta":
		if event.Delta != "" {
			// Retain visible text fragments in one builder until terminal output
			// reconstruction; strings.Builder.WriteString always returns a nil error.
			_, _ = a.text.WriteString(event.Delta)
		}
	case "response.output_item.added":
		if event.Item != nil && (event.Item.Type == "function_call" || event.Item.Type == "custom_tool_call") {
			// Bind output_index at addition time so subsequent deltas append to
			// this heap-pinned call builder without repeating call metadata.
			idx := len(a.funcCalls)
			a.outputIndexToFuncIdx[event.OutputIndex] = idx
			a.funcCalls = append(a.funcCalls, &bufferedFuncCall{
				Type:   event.Item.Type,
				CallID: event.Item.CallID,
				Name:   event.Item.Name,
			})
		}
	case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		if event.Delta != "" {
			// Drop orphan argument deltas whose output_index was never announced
			// rather than synthesizing a tool call with empty identity fields.
			if idx, ok := a.outputIndexToFuncIdx[event.OutputIndex]; ok {
				_, _ = a.funcCalls[idx].Args.WriteString(event.Delta)
			}
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if event.Delta != "" {
			// Combine summary and raw reasoning deltas into one summary buffer for
			// fallback output reconstruction when completed items are absent.
			_, _ = a.reasoning.WriteString(event.Delta)
		}
	}
}

// HasContent reports whether the accumulator holds any reasoning bytes, visible
// text bytes, or announced tool calls. Callers pass a non-nil receiver; true
// does not imply that accumulated tool arguments form complete JSON.
func (a *BufferedResponseAccumulator) HasContent() bool {
	return a.text.Len() > 0 || len(a.funcCalls) > 0 || a.reasoning.Len() > 0
}

// BuildOutput returns reconstructed reasoning, assistant message text, and tool
// call items in that fixed group order. Empty reasoning or text groups are
// omitted, and an accumulator without content returns nil; function_call items
// populate Arguments whereas custom_tool_call items keep their type and populate
// Input with the accumulated freeform payload.
//
// Because delta accumulation does not track cross-kind arrival order, item IDs,
// encrypted tokens, or vendor extension fields, callers prefer raw completed
// items whenever available. Reading the builders leaves accumulated state
// intact for repeated inspection.
func (a *BufferedResponseAccumulator) BuildOutput() []ResponsesOutput {
	var out []ResponsesOutput

	// Emit accumulated reasoning ahead of assistant text and tool calls because
	// separate builders do not record cross-kind interleaving positions.
	if a.reasoning.Len() > 0 {
		out = append(out, ResponsesOutput{
			Type: "reasoning",
			Summary: []ResponsesSummary{{
				Type: "summary_text",
				Text: a.reasoning.String(),
			}},
		})
	}

	if a.text.Len() > 0 {
		out = append(out, ResponsesOutput{
			Type: "message",
			Role: "assistant",
			Content: []ResponsesContentPart{{
				Type: "output_text",
				Text: a.text.String(),
			}},
		})
	}

	for _, call := range a.funcCalls {
		item := ResponsesOutput{
			Type:   call.Type,
			CallID: call.CallID,
			Name:   call.Name,
		}
		if call.Type == "custom_tool_call" {
			item.Input = call.Args.String()
		} else {
			item.Arguments = call.Args.String()
		}
		out = append(out, item)
	}

	return out
}

// SupplementResponseOutput populates resp.Output from accumulated deltas when
// resp is non-nil, resp.Output is empty, and HasContent is true. Existing
// terminal output items always take precedence, and usage or status fields on
// resp remain untouched.
func (a *BufferedResponseAccumulator) SupplementResponseOutput(resp *ResponsesResponse) {
	if resp == nil || len(resp.Output) > 0 {
		return
	}
	if !a.HasContent() {
		return
	}
	// Populate empty terminal output arrays once from accumulated deltas while
	// leaving non-empty upstream terminal output items authoritative.
	resp.Output = a.BuildOutput()
}

// NormalizeResponsesStreamingTerminalOutput reconstructs missing output from
// completed items or delta fragments. A populated terminal array keeps its
// contents while unambiguous stream observations supply absent call IDs and
// missing output items. Other events and failed patches are returned unchanged.
func NormalizeResponsesStreamingTerminalOutput(data []byte, acc *BufferedResponseAccumulator, doneItems *ResponsesStreamOutputItems, imageOutputs []json.RawMessage) ([]byte, bool) {
	eventType := strings.TrimSpace(gjson.GetBytes(data, "type").String())
	switch eventType {
	case "response.completed", "response.done", "response.incomplete", "response.cancelled", "response.canceled":
	default:
		return data, false
	}

	output := gjson.GetBytes(data, "response.output")
	hasAccumulatedOutput := (acc != nil && acc.HasContent()) || len(imageOutputs) > 0 || doneItems.HasItems()
	outputJSON := []byte("[]")
	if reconstructed, ok := doneItems.mergeTerminalOutput(output); ok {
		outputJSON = reconstructed
	} else if output.IsArray() && (len(output.Array()) > 0 || !hasAccumulatedOutput) {
		return data, false
	} else if reconstructed, ok := BuildResponsesOutputJSON(acc, imageOutputs); ok {
		outputJSON = reconstructed
	}
	updated, err := sjson.SetRawBytes(data, "response.output", outputJSON)
	// Failed patching retains the terminal event for the upstream reader; this
	// helper reports no repair rather than replacing it with incomplete JSON.
	if err != nil {
		return data, false
	}
	return updated, true
}

// ReconstructResponseOutputFromSSE builds a JSON output array from a buffered
// SSE stream body when a terminal response arrives with an empty output array.
// It checks CollectRawResponsesOutputItemsFromSSE first so completed raw item
// IDs, compaction payloads, and unmodeled vendor fields survive verbatim
// without appending duplicate image-generation items.
//
// When raw item collection yields nothing, recognized delta events feed a fresh
// BufferedResponseAccumulator alongside deduplicated image-generation items
// extracted from SSE payloads. Empty streams or JSON marshaling failures return
// nil and false.
func ReconstructResponseOutputFromSSE(bodyText string) ([]byte, bool) {
	// Use raw completed items first because typed delta accumulation cannot
	// preserve compaction items or unmodeled vendor fields.
	if outputJSON, ok := CollectRawResponsesOutputItemsFromSSE(bodyText); ok {
		return outputJSON, true
	}
	acc := NewBufferedResponseAccumulator()
	imageOutputs := make([]json.RawMessage, 0, 1)
	seenImages := make(map[string]struct{})
	ForEachSSEDataPayload(bodyText, func(data []byte) {
		if imageOutput, ok := ExtractImageGenerationOutputFromSSEData(data, seenImages); ok {
			imageOutputs = append(imageOutputs, imageOutput)
		}
		eventType := strings.TrimSpace(gjson.GetBytes(data, "type").String())
		if ResponsesStreamEventMayContributeToOutput(eventType) {
			var event ResponsesStreamEvent
			// Skip malformed individual delta frames so later valid SSE frames
			// in the same buffered body still contribute to output recovery.
			if err := json.Unmarshal(data, &event); err == nil {
				acc.ProcessEvent(&event)
			}
		}
	})
	return BuildResponsesOutputJSON(acc, imageOutputs)
}

// CollectRawResponsesOutputItemsFromSSE collects object items from
// response.output_item.done SSE payloads in arrival order, deduplicating by
// trimmed non-empty item.id or full raw item JSON when id is blank. Completed
// image-generation status fields are normalized before inspection.
//
// If no done compaction item was collected, a second pass appends compaction
// items from response.output_item.added payloads using the same deduplication
// set. Empty results or JSON encoding errors return nil and false.
func CollectRawResponsesOutputItemsFromSSE(bodyText string) ([]byte, bool) {
	observed := NewResponsesStreamOutputItems()
	var addedCompaction []json.RawMessage
	ForEachSSEDataPayload(bodyText, func(data []byte) {
		// A done image with a result may still carry an in-progress status.
		// Normalize that known mismatch before retaining the item for terminal output.
		if normalized, changed := NormalizeCompletedImageGenerationStatus(data); changed {
			data = normalized
		}
		observed.Observe(data)
		if gjson.GetBytes(data, "type").Str == "response.output_item.added" {
			item := gjson.GetBytes(data, "item")
			if IsResponsesCompactionItemType(item.Get("type").Str) {
				addedCompaction = append(addedCompaction, json.RawMessage(item.Raw))
			}
		}
	})
	var items []json.RawMessage
	seen := map[string]struct{}{}
	appendItem := func(raw json.RawMessage) {
		key := gjson.GetBytes(raw, "id").Str
		if key == "" {
			key = string(raw)
		}
		if _, exists := seen[key]; !exists {
			seen[key] = struct{}{}
			items = append(items, raw)
		}
	}
	hasCompaction := false
	for _, item := range observed.orderedItems() {
		appendItem(item.raw)
		hasCompaction = hasCompaction || IsResponsesCompactionItemType(item.slot.key.kind)
	}
	if !hasCompaction {
		for _, item := range addedCompaction {
			appendItem(item)
		}
	}
	if len(items) == 0 {
		return nil, false
	}
	// A malformed collected raw item can fail encoding. Return no raw result
	// so the reconstruction caller can continue with typed delta observations.
	outputJSON, err := json.Marshal(items)
	if err != nil {
		return nil, false
	}
	return outputJSON, true
}

// BuildResponsesOutputJSON encodes accumulated delta output items followed by
// supplied raw imageOutputs into a single JSON array slice. When both sources
// have no content or JSON marshaling or unmarshaling fails, it returns nil and
// false without partial output.
//
// Modeled accumulator items are marshaled and re-sliced into json.RawMessage
// elements before appending imageOutputs so raw image-generation objects join
// the same array without losing unmodeled vendor fields.
func BuildResponsesOutputJSON(acc *BufferedResponseAccumulator, imageOutputs []json.RawMessage) ([]byte, bool) {
	if (acc == nil || !acc.HasContent()) && len(imageOutputs) == 0 {
		return nil, false
	}

	var output []json.RawMessage
	if acc != nil && acc.HasContent() {
		// Re-slice modeled items as json.RawMessage entries before appending raw
		// image items; reject the combined result if either conversion fails.
		outputJSON, err := json.Marshal(acc.BuildOutput())
		if err != nil {
			return nil, false
		}
		if err := json.Unmarshal(outputJSON, &output); err != nil {
			return nil, false
		}
	}
	output = append(output, imageOutputs...)

	// Reject the entire output array if any supplied raw image entry is invalid
	// JSON rather than emitting a partially constructed array.
	outputJSON, err := json.Marshal(output)
	if err != nil {
		return nil, false
	}
	return outputJSON, true
}

// RepairBufferedResponsesOutput supplements a selected terminal response from its
// buffered SSE frames. A populated output only accepts proven item and call-ID
// repairs. Failed reconstruction or patching returns the original response.
func RepairBufferedResponsesOutput(final []byte, body string) []byte {
	output := gjson.GetBytes(final, "output")
	var rebuilt []byte
	var ok bool
	if len(output.Array()) == 0 {
		rebuilt, ok = ReconstructResponseOutputFromSSE(body)
	} else {
		items := NewResponsesStreamOutputItems()
		ForEachSSEDataPayload(body, func(data []byte) { items.Observe(data) })
		rebuilt, ok = items.mergeTerminalOutput(output)
	}
	if ok {
		if updated, err := sjson.SetRawBytes(final, "output", rebuilt); err == nil {
			return updated
		}
	}
	return final
}
