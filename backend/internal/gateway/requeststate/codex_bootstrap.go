package requeststate

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"strconv"
	"strings"
	"time"
)

func HasUniqueJSONMembers(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if !ConsumeUniqueJSONValue(decoder) {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}

// ConsumeUniqueJSONValue reads one JSON value from a nonnil decoder and reports
// complete structure with no duplicate object members. The decoder's numeric
// configuration controls token reading, and failure can leave it partially
// consumed.
//
// Each object owns a set of decoded keys and recursively validates its values
// before accepting the closing delimiter. Arrays recursively validate each
// entry; scalars succeed after their token is read. This helper does not check
// trailing EOF, so callers such as HasUniqueJSONMembers perform that additional
// check before treating the complete body as a safe candidate for object
// rewriting.
func ConsumeUniqueJSONValue(decoder *json.Decoder) bool {
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return true
	}

	switch delim {
	case '{':
		members := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return false
			}
			key, ok := keyToken.(string)
			if !ok {
				return false
			}
			if _, duplicate := members[key]; duplicate {
				return false
			}
			members[key] = struct{}{}
			if !ConsumeUniqueJSONValue(decoder) {
				return false
			}
		}
		end, err := decoder.Token()
		return err == nil && end == json.Delim('}')
	case '[':
		for decoder.More() {
			if !ConsumeUniqueJSONValue(decoder) {
				return false
			}
		}
		end, err := decoder.Token()
		return err == nil && end == json.Delim(']')
	default:
		return false
	}
}

func IsCodexDelegationTool(namespace, name string) bool {
	return (namespace == "codex_app" || namespace == "codex_tui") &&
		(name == "create_thread" || name == "send_message_to_thread")
}

// IsCodexAutomationTool 匹配桌面端投递自动化提示使用的工具名。
func IsCodexAutomationTool(namespace, name string) bool {
	return namespace == "codex_app" && name == "automation_update"
}

func ValidCodexAutomationBootstrap(value string) bool {
	normalized := strings.ReplaceAll(value, "\r\n", "\n")
	if strings.ContainsRune(normalized, '\r') {
		return false
	}
	lines := strings.Split(normalized, "\n")
	// Headers need a blank separator and at least one following prompt line.
	if len(lines) < 6 {
		return false
	}
	if _, ok := CodexAutomationHeaderValue(lines[0], "Automation: "); !ok {
		return false
	}
	automationID, ok := CodexAutomationHeaderValue(lines[1], "Automation ID: ")
	if !ok || !ValidCodexAutomationID(automationID) {
		return false
	}
	expectedMemory := "Automation memory: $CODEX_HOME/automations/" + automationID + "/memory.md"
	if lines[2] != expectedMemory {
		return false
	}
	lastRun, ok := CodexAutomationHeaderValue(lines[3], "Last run: ")
	if !ok || !ValidCodexAutomationLastRun(lastRun) || lines[4] != "" {
		return false
	}
	return strings.TrimSpace(strings.Join(lines[5:], "\n")) != ""
}

// CodexAutomationHeaderValue reads an exact prefix followed by nonempty
// unpadded text. A wrong prefix or surrounding whitespace reports false,
// allowing the bootstrap parser to reject ambiguous header framing before
// inspecting prompt content.
func CodexAutomationHeaderValue(line, prefix string) (string, bool) {
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	value := strings.TrimPrefix(line, prefix)
	return value, value != "" && strings.TrimSpace(value) == value
}

// ValidCodexAutomationID recognizes a nonempty ASCII automation identifier of
// at most 128 bytes. Letters, digits, hyphen, underscore and dot are accepted,
// while dot/dot-dot alone and other bytes fail the relative memory-path
// identity check.
func ValidCodexAutomationID(value string) bool {
	// Bound the identifier used inside the relative automation memory path.
	if value == "" || len(value) > 128 || value == "." || value == ".." {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}

// ValidCodexAutomationLastRun checks whether the header names one last-run
// instant. The literal never is accepted; other input needs an RFC3339Nano
// timestamp followed by a space and parenthesized signed decimal milliseconds.
//
// The timestamp is reduced with UnixMilli before comparison, so submillisecond
// digits can differ while representing the same accepted millisecond. A
// malformed timestamp, integer, or suffix returns false. This agreement checks
// the two representations supplied in the header; it does not establish that
// the run occurred or how recent it was.
func ValidCodexAutomationLastRun(value string) bool {
	if value == "never" {
		return true
	}
	separator := strings.LastIndex(value, " (")
	if separator <= 0 || !strings.HasSuffix(value, ")") {
		return false
	}
	// The timestamp and parenthesized integer describe the same last-run moment.
	// Compare milliseconds so fractional timestamp precision follows the bootstrap header format.
	runAt, err := time.Parse(time.RFC3339Nano, value[:separator])
	if err != nil {
		return false
	}
	epochMillis, err := strconv.ParseInt(value[separator+2:len(value)-1], 10, 64)
	return err == nil && runAt.UnixMilli() == epochMillis
}

// ValidCodexAutomationHeartbeat recognizes one unadorned heartbeat root
// containing one automation_id with a valid unpadded identifier. Whitespace
// outside the identifier is tolerated, while extra/nested elements, attributes,
// namespaces and comments or directives fail.
//
// The parser tracks root presence, child presence and depth until EOF so a
// fragment or additional structure cannot be treated as a complete heartbeat.
// Identifier character data is joined across decoder tokens and checked after
// the tree closes. This exact shape supports bootstrap classification without
// promoting arbitrary XML tool output to user input or proving its origin.
func ValidCodexAutomationHeartbeat(value string) bool {
	decoder := xml.NewDecoder(strings.NewReader(value))
	var rootSeen, automationIDSeen bool
	var automationID bytes.Buffer
	depth := 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			id := automationID.String()
			return rootSeen && automationIDSeen && depth == 0 &&
				strings.TrimSpace(id) == id && ValidCodexAutomationID(id)
		}
		if err != nil {
			return false
		}
		switch current := token.(type) {
		case xml.StartElement:
			depth++
			if current.Name.Space != "" || len(current.Attr) != 0 || depth > 2 {
				return false
			}
			if depth == 1 {
				if rootSeen || current.Name.Local != "heartbeat" {
					return false
				}
				rootSeen = true
			} else if automationIDSeen || current.Name.Local != "automation_id" {
				return false
			}
			automationIDSeen = depth == 2
		case xml.EndElement:
			if current.Name.Space != "" {
				return false
			}
			depth--
			if depth < 0 {
				return false
			}
		case xml.CharData:
			if depth == 2 {
				_, _ = automationID.Write(current)
			} else if len(bytes.TrimSpace(current)) != 0 {
				return false
			}
		case xml.Comment, xml.ProcInst, xml.Directive:
			return false
		}
	}
}

// ValidCodexDelegationEnvelope recognizes one codex_delegation root containing
// exactly one nonblank source_thread_id and one nonblank input. Either child
// order is accepted, while attributes, namespaces, nested elements, comments,
// directives and extra outside text fail.
//
// The parser accumulates character data until each child closes, then records
// that child once. Duplicate children or an incomplete root fail before EOF can
// establish a complete envelope. This preserves a narrow delegation-text shape
// for candidate classification; it validates supplied structure and does not
// verify thread existence, authorization, or the authenticity of its source.
func ValidCodexDelegationEnvelope(value string) bool {
	decoder := xml.NewDecoder(strings.NewReader(value))
	var rootSeen, sourceSeen, inputSeen bool
	var childName string
	var childText bytes.Buffer
	depth := 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return rootSeen && depth == 0 && sourceSeen && inputSeen
		}
		if err != nil {
			return false
		}
		switch current := token.(type) {
		case xml.StartElement:
			depth++
			if current.Name.Space != "" || len(current.Attr) != 0 || (depth == 1 && current.Name.Local != "codex_delegation") || depth > 2 {
				return false
			}
			if depth == 1 {
				if rootSeen {
					return false
				}
				rootSeen = true
				continue
			}
			if current.Name.Local != "source_thread_id" && current.Name.Local != "input" {
				return false
			}
			childName = current.Name.Local
			childText.Reset()
		case xml.EndElement:
			if current.Name.Space != "" {
				return false
			}
			if depth == 2 {
				if current.Name.Local != childName || strings.TrimSpace(childText.String()) == "" {
					return false
				}
				if childName == "source_thread_id" {
					if sourceSeen {
						return false
					}
					sourceSeen = true
				} else {
					if inputSeen {
						return false
					}
					inputSeen = true
				}
				childName = ""
			}
			depth--
			if depth < 0 {
				return false
			}
		case xml.CharData:
			if depth == 2 {
				_, _ = childText.Write(current)
			} else if len(bytes.TrimSpace(current)) != 0 {
				return false
			}
		case xml.Comment:
			return false
		case xml.ProcInst, xml.Directive:
			return false
		}
	}
}
