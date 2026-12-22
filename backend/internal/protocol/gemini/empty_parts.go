package gemini

import (
	"bytes"
	"encoding/json"
	"errors"
)

// empty_parts.go prepares native Gemini conversation parts for forwarding.
// Some providers ignore an inline attachment when the client uses protobuf
// field names. The gateway translates those names while filtering empty
// conversation turns, so both operations share one pass over the decoded parts.
//
// The same names can also appear in tool arguments, schemas, or user text.
// Only the part itself and its inline media object have Gemini's field naming
// rules. The original request remains available for retries, and requests
// without changes retain their original formatting.

// NormalizeNativeParts removes entries with an explicitly empty parts array
// and converts inline_data and its mime_type to Gemini REST names. Missing
// or nonarray parts remain available for upstream validation. The order of
// retained turns and their attachments stays intact.
//
// A changed request is serialized from a private copy. Unchanged requests
// share the caller's bytes. Invalid JSON returns an error so the caller can
// apply its existing request validation policy.
func NormalizeNativeParts(body []byte) ([]byte, error) {
	var payload map[string]any
	// Preserve large integers in tool arguments when an unrelated image
	// field forces serialization of the entire request.
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		return nil, err
	}
	if len(bytes.Trim(body[decoder.InputOffset():], " \r\n\t")) != 0 {
		return nil, errors.New("unexpected data after Gemini request")
	}

	contents, ok := payload["contents"].([]any)
	if !ok || len(contents) == 0 {
		return body, nil
	}

	filtered := make([]any, 0, len(contents))
	modified := false

	for _, c := range contents {
		contentMap, ok := c.(map[string]any)
		if !ok {
			filtered = append(filtered, c)
			continue
		}

		parts, hasParts := contentMap["parts"]
		if !hasParts {
			filtered = append(filtered, c)
			continue
		}

		partsSlice, ok := parts.([]any)
		if !ok {
			filtered = append(filtered, c)
			continue
		}

		if len(partsSlice) == 0 {
			// An explicit empty parts array cannot supply Gemini conversation
			// content. Remove that entry while leaving unknown parts representations for upstream validation.
			modified = true
			continue
		}

		// Check each field separately because clients can mix REST and
		// protobuf spellings even within a single attachment.
		for _, rawPart := range partsSlice {
			part, _ := rawPart.(map[string]any)
			if normalizePartField(part, "inline_data", "inlineData") {
				modified = true
			}
			inline, _ := part["inlineData"].(map[string]any)
			if normalizePartField(inline, "mime_type", "mimeType") {
				modified = true
			}
		}
		filtered = append(filtered, c)
	}

	if !modified {
		return body, nil
	}

	payload["contents"] = filtered
	return json.Marshal(payload)
}

// normalizePartField removes one protobuf alias from a decoded Gemini object
// and reports whether it changed. An explicit REST field wins even when its
// value is null, so a second spelling cannot replace the selected attachment.
func normalizePartField(object map[string]any, alias, canonical string) bool {
	value, found := object[alias]
	if !found {
		return false
	}
	if _, exists := object[canonical]; !exists {
		object[canonical] = value
	}
	delete(object, alias)
	return true
}
