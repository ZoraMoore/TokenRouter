package requeststate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// persistent.go resolves Astra reasoning modes across a request and its ordered
// configuration updates. A deadline is independent of the fixed effort ranking.
// Codex uses a separate wire spelling that only has meaning for a recognized
// client on a compatible model. Public callers must supply a clock tool.
//
// The group ceiling governs each setting before the provider sees the body.
// Edits remain private until every setting has passed validation. Reading
// usage from the last explicit setting keeps historical modes from replacing
// the request's final choice when a later update switches back to fixed effort.

// Astra capabilities distinguish wire conventions and the two video transports during group admission.
const (
	AstraModel                = "gpt-6.3-astra"
	PersistentCapability      = "openai_astra_persistent"
	CodexPersistentCapability = "openai_astra_codex_persistent"
	AudioCapability           = "openai_astra_audio"
	VideoCapability           = "openai_astra_video"
	CodexVideoCapability      = "openai_astra_codex_video"
)

// astraKey isolates the selected capability from fixed effort mapping context.
type astraKey struct{}

// PersistentPolicy describes one authenticated Responses request before provider mapping.
type PersistentPolicy struct {
	Model        string // resolved client model
	Allowed      bool   // public deadline permission
	CodexAllowed bool   // Codex disabled-effort permission
	Codex        bool   // recognized Codex client
	Max          string // fixed group ceiling
	Action       string // ceiling overflow action
}

// GroupAllowsAstra reads the resolved group's opt-in for one wire convention.
// Hosted video and OAuth video share a request shape but require distinct
// permissions once the scheduler knows the candidate's credential type.
func GroupAllowsAstra(group *routing.Group, feature string) bool {
	if group == nil || !group.RoutingPolicy.Enabled {
		return false
	}
	flags := group.RoutingPolicy.FeaturesConfig
	switch feature {
	case PersistentCapability:
		return flags["allow_persistent"] == true
	case CodexPersistentCapability:
		return flags["allow_codex_persistent"] == true
	case AudioCapability:
		return flags["allow_astra_audio"] == true
	case VideoCapability:
		return flags["allow_astra_video"] == true
	case CodexVideoCapability:
		return flags["allow_astra_codex_video"] == true
	}
	return false
}

// WithAstraCapability binds a required provider capability for this request.
func WithAstraCapability(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, astraKey{}, key)
}

// AstraCapability returns the required provider setting or an empty string for ordinary requests.
func AstraCapability(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	key, _ := ctx.Value(astraKey{}).(string)
	return key
}

// reasoningScopes returns root and replay setting paths in input order.
// Ordinary messages and tool arguments cannot alter the effort by embedding
// similarly named properties inside arbitrary JSON.
func reasoningScopes(body []byte) []string {
	paths := []string{""}
	// Most text requests carry no configuration items. Avoid materializing
	// the input array unless a marker or escaped JSON string requires inspection.
	if !bytes.Contains(body, []byte("configuration_update")) && !bytes.Contains(body, []byte(`\u`)) {
		return paths
	}
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return paths
	}
	input.ForEach(func(k, v gjson.Result) bool {
		if v.Get("type").String() == "configuration_update" {
			path := fmt.Sprintf("input.%d.", k.Int())
			if v.Get("configuration").IsObject() {
				path += "configuration."
			}
			paths = append(paths, path)
		}
		return true
	})
	return paths
}

// LastReasoning returns the last explicit setting across root and replay items.
// A summary-only update retains the previous choice. Codex recognition is
// supplied by the transport and never inferred from an arbitrary disabled value.
func LastReasoning(body []byte, codex bool) string {
	last := ""
	for _, path := range reasoningScopes(body) {
		if gjson.GetBytes(body, path+"reasoning.experimental.persistent").Exists() {
			last = "persistent"
			continue
		}
		if v := firstNonBlankStringField(body, path+"reasoning.effort", path+"reasoning_effort"); v != "" {
			last = routing.NormalizeRequestedOpenAIReasoningEffort(v)
			if codex && v == "disabled" {
				last = "persistent"
			}
		}
	}
	return last
}

// Capability selects the required wire convention for a validated persistent
// request. A public deadline uses its own capability even on a Codex connection.
func (p PersistentPolicy) Capability(body []byte) string {
	key := PersistentCapability
	for _, path := range reasoningScopes(body) {
		if gjson.GetBytes(body, path+"reasoning.experimental.persistent").Exists() {
			key = PersistentCapability
		}
		if p.Codex && gjson.GetBytes(body, path+"reasoning.effort").String() == "disabled" {
			key = CodexPersistentCapability
		}
	}
	return key
}

// Apply validates every explicit persistent configuration before returning
// edits and the final requested mode. Callers preserve the original request
// for auditing and handle fixed mappings separately. A persistent request with
// a ceiling goes directly to that ceiling without applying a second mapping.
//
// A failure returns the original bytes, even if an earlier replay setting
// already required a downgrade. Clock tools remain in place because they may
// serve other input items or belong to the caller.
func (p PersistentPolicy) Apply(body []byte) ([]byte, bool, error) {
	// Requests without reasoning fields skip mode detection. Escaped
	// JSON keys still need structured parsing to preserve equivalent settings.
	if !bytes.Contains(body, []byte("reasoning")) && !bytes.Contains(body, []byte(`\u`)) {
		return body, false, nil
	}

	out := body
	active := false
	maxEffort := routing.NormalizeMaxReasoningEffort(p.Max)
	for _, path := range reasoningScopes(body) {
		key := path + "reasoning.experimental.persistent"
		config := gjson.GetBytes(body, key)
		effort := gjson.GetBytes(body, path+"reasoning.effort")
		flat := gjson.GetBytes(body, path+"reasoning_effort")
		if strings.EqualFold(strings.TrimSpace(effort.String()), "persistent") || strings.EqualFold(strings.TrimSpace(flat.String()), "persistent") {
			return body, false, errors.New(path + "reasoning.effort: use reasoning.experimental.persistent")
		}
		codex := p.Codex && p.Model == AstraModel && effort.String() == "disabled"
		if !config.Exists() && !codex {
			if effort.Exists() || flat.Exists() {
				active = false
			}
			continue
		}
		if p.Model != AstraModel {
			return body, false, errors.New(key + ": requires gpt-6.3-astra")
		}
		if gjson.GetBytes(body, "background").Bool() {
			return body, false, errors.New("background: persistent requests require online execution")
		}
		if config.Exists() {
			if effort.Exists() || flat.Exists() {
				return body, false, errors.New(path + "reasoning.effort conflicts with persistent")
			}
			if config.Get("deadline").String() != "24h" {
				return body, false, errors.New(key + ".deadline: expected 24h")
			}
			tools := gjson.GetBytes(body, "tools")
			if path != "" && gjson.GetBytes(body, path+"tools").Exists() {
				tools = gjson.GetBytes(body, path+"tools")
			}
			if !tools.Get(`#(type=="clock")`).Exists() {
				return body, false, errors.New("tools: persistent reasoning requires clock")
			}
		} else if flat.Exists() {
			return body, false, errors.New(path + "reasoning_effort conflicts with Codex disabled")
		}
		active = true
		allowed := p.Allowed
		if codex {
			allowed = p.CodexAllowed
		}
		if !allowed || maxEffort != "" && routing.NormalizeMaxReasoningEffortOverLimit(p.Action) == routing.ReasoningEffortOverLimitDeny {
			return body, false, &routing.ReasoningEffortOverLimitError{Requested: "persistent", Max: maxEffort}
		}
		if maxEffort == "" {
			continue
		}
		// Delete only the active experiment. Other experimental controls, summaries
		// and tools must retain their values through a ceiling downgrade.
		var err error
		if config.Exists() {
			out, err = sjson.DeleteBytes(out, key)
			if err != nil {
				return body, false, err
			}
			if len(gjson.GetBytes(out, path+"reasoning.experimental").Map()) == 0 {
				out, err = sjson.DeleteBytes(out, path+"reasoning.experimental")
				if err != nil {
					return body, false, err
				}
			}
		}
		out, err = sjson.SetBytes(out, path+"reasoning.effort", maxEffort)
		if err != nil {
			return body, false, err
		}
	}
	return out, active, nil
}
