package openai

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// agent_history_recovery.go finds an explicitly rejected encrypted agent message
// and renders its readable history for an OAuth HTTP replay. Error locations
// refer to the outbound request, while message IDs can refer to the client
// request because the OAuth transform can discard those IDs.
//
// When matching across the two views, ciphertext and participants establish an
// exact, unique match. A later readable user task and self-contained tool history
// are required before rendering. The replacement occupies the original position
// as assistant output; editing only that array element preserves the wire
// representation and order of unrelated items.

// Rejection patterns limit upstream error evidence to indexed input fields and
// to the agent-message IDs that may survive only in the client request.
var (
	agentHistoryField = regexp.MustCompile(`^input(\[([0-9]+)\]|\.([0-9]+))\.(encrypted_content|content(\[([0-9]+)\]|\.([0-9]+))(\.encrypted_content)?)$`)
	agentHistoryID    = regexp.MustCompile(`\bamsg_[a-zA-Z0-9_-]+`)
)

// PrepareRejectedAgentHistory returns a local repair and whether the error
// identifies agent history. A nil repair with true means that the targeted
// rejection should remain terminal for this attempt instead of triggering a
// trim of unrelated reasoning. The caller must require HTTP 400 and authorize
// the replacement before replay. The bytes are derived from the exact outbound
// request, while the original request supplies IDs and reference evidence.
func PrepareRejectedAgentHistory(original, outbound, rejection []byte) ([]byte, bool) {
	if wirejson.ValidateRequestObject(rejection) != nil {
		return nil, false
	}
	err := wirejson.ParseView(rejection).Get("error")
	if err.Get("code").String() != "invalid_encrypted_content" {
		return nil, false
	}
	originalView := wirejson.ParseView(original)
	originalItems := originalView.Get("input").Array()
	items := wirejson.ParseView(outbound).Get("input").Array()
	index, located, encryptedField := locateAgentHistoryField(items, err.Get("param").String())
	if !located {
		ids := agentHistoryID.FindAllString(err.Get("message").String(), -1)
		if len(ids) == 0 {
			return nil, false
		}
		for _, id := range ids[1:] {
			if id != ids[0] {
				return nil, true
			}
		}
		// A recognized path to another item takes precedence over message wording. An
		// agent mentioned alongside that path is insufficient evidence for either repair.
		if encryptedField {
			return nil, true
		}
		index = matchOriginalAgentHistory(originalItems, items, ids[0])
	}
	if index < 0 || len(agentHistoryCiphertext(items[index])) == 0 {
		return nil, true
	}

	// OAuth may drop reference items; inspect the original to avoid repairing an
	// inline transcript that also depends on provider-owned remote items.
	if strings.TrimSpace(originalView.Get("previous_response_id").String()) != "" ||
		slices.ContainsFunc(originalItems, func(item gjson.Result) bool { return item.Get("type").String() == "item_reference" }) ||
		!slices.ContainsFunc(items[index+1:], readableAgentHistoryUserTask) {
		return nil, true
	}
	coverage := AnalyzeToolCallOutputContextCoverageBytes(outbound)
	if coverage.HasFunctionCallOutput && !coverage.ContextCoversAllCallIDs {
		return nil, true
	}

	// SetRawBytes targets a computed array position, preserving numeric lexemes and
	// unknown fields everywhere outside the single replacement message.
	history := renderAgentHistory(items[index])
	item, marshalErr := wirejson.Marshal(map[string]any{
		"type":    "message",
		"role":    "assistant",
		"content": []map[string]string{{"type": "output_text", "text": history}},
	})
	if marshalErr != nil {
		return nil, true
	}
	repaired, patchErr := sjson.SetRawBytes(outbound, "input."+strconv.Itoa(index), item)
	if patchErr != nil {
		return nil, true
	}
	return repaired, true
}

// locateAgentHistoryField resolves a bounded array location from error.param.
// The second result identifies an agent message even if its field is unusable;
// the third reports whether the upstream supplied an indexed encrypted field.
func locateAgentHistoryField(items []gjson.Result, param string) (int, bool, bool) {
	path := agentHistoryField.FindStringSubmatch(param)
	if path == nil {
		return -1, false, false
	}
	index, err := strconv.Atoi(path[2] + path[3])
	if err != nil || index < 0 || index >= len(items) || items[index].Get("type").String() != "agent_message" {
		return -1, false, true
	}
	if path[4] == "encrypted_content" {
		if stringHistoryValue(items[index].Get("encrypted_content")) == "" {
			return -1, true, true
		}
		return index, true, true
	}
	content := items[index].Get("content").Array()
	part, err := strconv.Atoi(path[6] + path[7])
	if err != nil || part < 0 || part >= len(content) || agentHistoryPartCiphertext(content[part]) == "" ||
		path[8] != "" && stringHistoryValue(content[part].Get("encrypted_content")) == "" {
		return -1, true, true
	}
	return index, true, true
}

// matchOriginalAgentHistory matches an upstream-named client item to one
// outbound agent message. Duplicate client IDs or duplicate outbound identities
// leave the rejection unresolved, since repairing either could remove another
// item's state. A retained outbound ID is additional identity evidence and
// cannot contradict the requested ID. When the outbound ID is absent, only the
// complete ciphertext sequence and exact participant fields establish a match.
func matchOriginalAgentHistory(original, outbound []gjson.Result, id string) int {
	var source gjson.Result
	for _, item := range original {
		if item.Get("id").String() == id {
			if source.Exists() || item.Get("type").String() != "agent_message" {
				return -1
			}
			source = item
		}
	}
	if ciphertext := agentHistoryCiphertext(source); len(ciphertext) > 0 {
		index := -1
		for i, item := range outbound {
			if item.Get("type").String() != "agent_message" {
				continue
			}
			if candidateID := item.Get("id").String(); candidateID != "" && candidateID != id {
				continue
			}
			if item.Get("author").Raw != source.Get("author").Raw ||
				item.Get("recipient").Raw != source.Get("recipient").Raw ||
				!slices.Equal(ciphertext, agentHistoryCiphertext(item)) {
				continue
			}
			if index >= 0 {
				return -1
			}
			index = i
		}
		return index
	}
	return -1
}

// agentHistoryCiphertext collects nonempty ciphertext in field and fragment order.
func agentHistoryCiphertext(item gjson.Result) []string {
	var values []string
	if value := stringHistoryValue(item.Get("encrypted_content")); value != "" {
		values = append(values, value)
	}
	for _, part := range item.Get("content").Array() {
		if value := agentHistoryPartCiphertext(part); value != "" {
			values = append(values, value)
		}
	}
	return values
}

// agentHistoryPartCiphertext reads the explicit ciphertext slot or a typed encrypted fragment.
func agentHistoryPartCiphertext(part gjson.Result) string {
	if value := stringHistoryValue(part.Get("encrypted_content")); value != "" {
		return value
	}
	if part.Get("type").String() == "encrypted_content" {
		return stringHistoryValue(part.Get("text"))
	}
	return ""
}

// readableAgentHistoryUserTask reports whether a user message supplies independent
// readable text. The accepted kinds match inline Responses message text; developer
// instructions, tool output, and ciphertext cannot establish a later task.
func readableAgentHistoryUserTask(item gjson.Result) bool {
	typ := item.Get("type").String()
	return (typ == "" || typ == "message") && item.Get("role").String() == "user" &&
		len(agentHistoryPlaintext(item.Get("content"))) > 0
}

// renderAgentHistory collects readable agent metadata, content and summaries into
// one replacement message. Its caller encodes the text as assistant history so
// that participant names and preserved snippets cannot define message roles.
// Ciphertext has no place in the replacement, even when an encrypted fragment
// supplies its bytes in a field usually reserved for text. All readable fragments
// keep their order within the original content and summary fields.
func renderAgentHistory(item gjson.Result) string {
	lines := []string{"[Earlier agent message. Encrypted history omitted.]"}
	for _, field := range []string{"author", "recipient"} {
		if value := item.Get(field); value.Type == gjson.String || value.IsObject() {
			lines = append(lines, field+": "+value.Raw)
		}
	}
	lines = append(lines, agentHistoryPlaintext(item.Get("text"))...)
	lines = append(lines, agentHistoryPlaintext(item.Get("content"))...)
	lines = append(lines, agentHistoryPlaintext(item.Get("summary"))...)
	return strings.Join(lines, "\n")
}

// agentHistoryPlaintext extracts readable text while honoring fragment type.
// Strings and the known text and summary variants retain their original contents;
// an encrypted fragment is never interpreted as readable text.
func agentHistoryPlaintext(value gjson.Result) []string {
	if text := stringHistoryValue(value); strings.TrimSpace(text) != "" {
		return []string{text}
	}
	var parts []string
	for _, part := range value.Array() {
		switch part.Get("type").String() {
		case "", "text", "input_text", "output_text", "summary_text":
			text := stringHistoryValue(part.Get("text"))
			if part.Type == gjson.String {
				text = part.String()
			}
			if strings.TrimSpace(text) != "" {
				parts = append(parts, text)
			}
		}
	}
	return parts
}

// stringHistoryValue reads a JSON string without coercing other values.
func stringHistoryValue(value gjson.Result) string {
	if value.Type == gjson.String {
		return value.String()
	}
	return ""
}
