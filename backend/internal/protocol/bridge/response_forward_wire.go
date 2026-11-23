package bridge

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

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
	if err != nil {
		return data, false
	}
	return updated, true
}

// CollectRawResponsesOutputItemsFromSSE collects raw done items in arrival order.
// It repairs completed image status while retaining fields such as encrypted_content,
// summary, and opaque (#3777 issue 2). If done events lack compaction, it also reads
// compaction items from added events, where some upstreams send the complete result.
func CollectRawResponsesOutputItemsFromSSE(bodyText string) ([]byte, bool) {
	observed := NewResponsesStreamOutputItems()
	var addedCompaction []json.RawMessage
	protocolopenai.ForEachSSEDataPayload(bodyText, func(data []byte) {
		if normalized, changed := protocolopenai.NormalizeCompletedImageGenerationStatus(data); changed {
			data = normalized
		}
		observed.Observe(data)
		if gjson.GetBytes(data, "type").Str == "response.output_item.added" {
			item := gjson.GetBytes(data, "item")
			if protocolopenai.IsResponsesCompactionItemType(item.Get("type").Str) {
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
		hasCompaction = hasCompaction || protocolopenai.IsResponsesCompactionItemType(item.slot.key.kind)
	}
	if !hasCompaction {
		for _, item := range addedCompaction {
			appendItem(item)
		}
	}
	if len(items) == 0 {
		return nil, false
	}
	outputJSON, err := json.Marshal(items)
	if err != nil {
		return nil, false
	}
	return outputJSON, true
}

// ReconstructResponseOutputFromSSE rebuilds output from raw SSE, preferring completed items.
// Delta accumulation covers text, function calls, and reasoning but loses unknown types
// such as compaction. Missing that item breaks Codex remote compact v2 (#3887).
// It returns (nil, false) when no output can be reconstructed.
func ReconstructResponseOutputFromSSE(bodyText string) ([]byte, bool) {
	if outputJSON, ok := CollectRawResponsesOutputItemsFromSSE(bodyText); ok {
		return outputJSON, true
	}
	acc := NewBufferedResponseAccumulator()
	imageOutputs := make([]json.RawMessage, 0, 1)
	seenImages := make(map[string]struct{})
	protocolopenai.ForEachSSEDataPayload(bodyText, func(data []byte) {
		if imageOutput, ok := protocolopenai.ExtractImageGenerationOutputFromSSEData(data, seenImages); ok {
			imageOutputs = append(imageOutputs, imageOutput)
		}
		eventType := strings.TrimSpace(gjson.GetBytes(data, "type").String())
		if protocolopenai.ResponsesStreamEventMayContributeToOutput(eventType) {
			var event protocolopenai.ResponsesStreamEvent
			if err := json.Unmarshal(data, &event); err == nil {
				acc.ProcessEvent(&event)
			}
		}
	})
	return BuildResponsesOutputJSON(acc, imageOutputs)
}

func BuildResponsesOutputJSON(acc *BufferedResponseAccumulator, imageOutputs []json.RawMessage) ([]byte, bool) {
	if (acc == nil || !acc.HasContent()) && len(imageOutputs) == 0 {
		return nil, false
	}

	var output []json.RawMessage
	if acc != nil && acc.HasContent() {
		outputJSON, err := json.Marshal(acc.BuildOutput())
		if err != nil {
			return nil, false
		}
		if err := json.Unmarshal(outputJSON, &output); err != nil {
			return nil, false
		}
	}
	output = append(output, imageOutputs...)

	outputJSON, err := json.Marshal(output)
	if err != nil {
		return nil, false
	}
	return outputJSON, true
}

// RepairBufferedResponsesOutput 使用缓存的 SSE 帧补全返回给非流式客户端的终态输出。
func RepairBufferedResponsesOutput(final []byte, body string) []byte {
	output := gjson.GetBytes(final, "output")
	var rebuilt []byte
	var ok bool
	if len(output.Array()) == 0 {
		rebuilt, ok = ReconstructResponseOutputFromSSE(body)
	} else {
		items := NewResponsesStreamOutputItems()
		protocolopenai.ForEachSSEDataPayload(body, func(data []byte) { items.Observe(data) })
		rebuilt, ok = items.mergeTerminalOutput(output)
	}
	if ok {
		if updated, err := sjson.SetRawBytes(final, "output", rebuilt); err == nil {
			return updated
		}
	}
	return final
}
