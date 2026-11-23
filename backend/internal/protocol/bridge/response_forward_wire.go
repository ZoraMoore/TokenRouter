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
	// Failed patching retains the terminal event for the upstream reader; this
	// helper reports no repair rather than replacing it with incomplete JSON.
	if err != nil {
		return data, false
	}
	return updated, true
}

// CollectRawResponsesOutputItemsFromSSE collects object items from
// output_item.done payloads in arrival order. The first trimmed nonempty item
// ID wins; an item without such an ID uses its complete raw JSON as the
// deduplication key. Completed image status is normalized before collection.
//
// When no done compaction item survives collection, a second pass appends
// compaction objects found in added events. Those additions follow the done
// items and share their deduplication set. Unknown fields remain in each raw
// item. Empty collection or encoding failure returns nil and false, so callers
// can try delta reconstruction.
func CollectRawResponsesOutputItemsFromSSE(bodyText string) ([]byte, bool) {
	observed := NewResponsesStreamOutputItems()
	var addedCompaction []json.RawMessage
	protocolopenai.ForEachSSEDataPayload(bodyText, func(data []byte) {
		// A done image with a result may still carry an in-progress status.
		// Normalize that known mismatch before retaining the item for terminal output.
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
	// A malformed collected raw item can fail encoding. Return no raw result
	// so the reconstruction caller can continue with typed delta observations.
	outputJSON, err := json.Marshal(items)
	if err != nil {
		return nil, false
	}
	return outputJSON, true
}

// ReconstructResponseOutputFromSSE builds an output array from a buffered SSE
// body. It first returns raw completed items and any selected compaction
// additions, because typed accumulation cannot reproduce their unknown fields
// or arbitrary item identities. No separate image list is appended to that
// result.
//
// When raw collection produces no output, recognized events feed a fresh
// accumulator and image outputs use a separate deduplication set. Invalid
// typed events are skipped while later payloads remain readable.
// BuildResponsesOutputJSON combines those known observations; an empty result
// or failed encoding returns nil and false.
func ReconstructResponseOutputFromSSE(bodyText string) ([]byte, bool) {
	// Prefer complete item records because delta conversion models a smaller
	// set of fields and can otherwise lose compaction or vendor output types.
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
			// A bad typed payload contributes no delta, while the SSE iterator
			// can still deliver later independent observations from this body.
			if err := json.Unmarshal(data, &event); err == nil {
				acc.ProcessEvent(&event)
			}
		}
	})
	return BuildResponsesOutputJSON(acc, imageOutputs)
}

// BuildResponsesOutputJSON encodes known accumulated output followed by
// supplied image items. A nil or content-free accumulator contributes nothing,
// and wholly empty inputs return nil and false. Encoding or decoding failures
// also return nil and false.
//
// The accumulator first builds its modeled reasoning, message, and function
// items. Decoding their encoded array into RawMessage entries lets image JSON
// join the same output array without decoding those image fields into a
// reduced typed shape. Callers choose image deduplication and keep
// observations consistent before this operation.
func BuildResponsesOutputJSON(acc *BufferedResponseAccumulator, imageOutputs []json.RawMessage) ([]byte, bool) {
	if (acc == nil || !acc.HasContent()) && len(imageOutputs) == 0 {
		return nil, false
	}

	var output []json.RawMessage
	if acc != nil && acc.HasContent() {
		// Convert modeled items to raw array entries before joining image JSON.
		// Either conversion failure rejects the combined result for the caller.
		outputJSON, err := json.Marshal(acc.BuildOutput())
		if err != nil {
			return nil, false
		}
		if err := json.Unmarshal(outputJSON, &output); err != nil {
			return nil, false
		}
	}
	output = append(output, imageOutputs...)

	// Supplied image entries remain raw and can be invalid. Reject the whole
	// array on an encoding error rather than exposing partial image output.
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
