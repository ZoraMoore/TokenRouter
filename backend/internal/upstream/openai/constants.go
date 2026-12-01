package openai

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// constants.go selects the embedded Codex prompt for an outbound model and
// defines default provider probe models. Provider prefixes, reasoning
// suffixes, and legacy Compact names can refer to the same template. The
// selector normalizes those spellings for lookup, preserving the model
// chosen by routing and the template bytes used by request assembly.
//
// The versioned model descriptors are loaded at startup. Each descriptor
// names the model and provides its instruction text separately. Selection
// accepts that text only for the expected model and uses the GPT-5.6 fallback
// for unmatched names or invalid dedicated templates. OAuth passthrough
// validates instruction presence through its own model rules.

// Probe models select ordinary inference and quota-query compatibility targets.
// Callers may override the inference model when testing a configured provider.
const (
	// DefaultTestModel is the default model for OpenAI provider probes.
	DefaultTestModel = "gpt-5.4"

	// CodexUsageProbeModel is the compatibility model for OAuth quota probes.
	CodexUsageProbeModel = "codex-auto-review"
)

// Embedded prompts retain the production template bytes so request paths
// can draw identical instructions from the same model selection.
var (
	// DefaultInstructions contains the embedded GPT-5-Codex base prompt.
	//
	//go:embed instructions.txt
	DefaultInstructions string

	// Plaintext prompts come from the production Codex rust-v0.172.0 resources.
	// GPT-5.6 is the fallback for models without a matching model-specific prompt.

	//go:embed instructions_gpt5_6.txt
	instructionsGPT56 string

	//go:embed instructions_gpt6_astra.txt
	instructionsGPT6Astra string

	//go:embed instructions_gpt6_sol.txt
	instructionsGPT6Sol string

	//go:embed instructions_gpt6_luna.txt
	instructionsGPT6Luna string

	// Model descriptors retain their slugs and source templates so startup can
	// verify the association before storing each prompt with its canonical ID.

	//go:embed codex_gpt61_sol.json
	codexGPT61Sol string

	//go:embed codex_gpt61_terra.json
	codexGPT61Terra string

	//go:embed codex_gpt62_sol.json
	codexGPT62Sol string

	//go:embed codex_gpt62_astra.json
	codexGPT62Astra string

	// codexBasePrompts maps canonical model IDs to the raw templates read during
	// package initialization. Selection handles descriptors with unavailable text.
	codexBasePrompts = map[string]string{
		"codex":         DefaultInstructions,
		"gpt-5.6":       instructionsGPT56,
		"gpt-6-astra":   instructionsGPT6Astra,
		"gpt-6-sol":     instructionsGPT6Sol,
		"gpt-6-luna":    instructionsGPT6Luna,
		"gpt-6.1-sol":   codexTemplateFromDescriptor("gpt-6.1-sol", codexGPT61Sol),
		"gpt-6.1-terra": codexTemplateFromDescriptor("gpt-6.1-terra", codexGPT61Terra),
		"gpt-6.2-sol":   codexTemplateFromDescriptor("gpt-6.2-sol", codexGPT62Sol),
		"gpt-6.2-astra": codexTemplateFromDescriptor("gpt-6.2-astra", codexGPT62Astra),
	}
)

// CodexBaseInstructionsForModel returns the raw embedded template selected for
// the supplied outbound model. Unknown names and unavailable dedicated
// templates use GPT-5.6, followed by the generic Codex prompt if the GPT-5.6
// text is blank. Callers that synthesize instructions trim their outer space.
func CodexBaseInstructionsForModel(model string) string {
	if prompt := codexBasePrompts[codexPromptModelID(model)]; strings.TrimSpace(prompt) != "" {
		return prompt
	}
	// Use a stable fallback for unmatched models and invalid descriptors so
	// repeated requests for those models share the same synthesized prefix.
	if strings.TrimSpace(instructionsGPT56) != "" {
		return instructionsGPT56
	}
	return DefaultInstructions
}

// codexPromptModelID resolves a model name to its embedded template identity.
// It accepts recognized effort and Compact suffixes for named models. An
// empty result selects the general fallback, and model capabilities still
// determine whether a particular effort or endpoint is allowed.
func codexPromptModelID(model string) string {
	model = canonicalCodexPromptModel(model)
	for _, base := range [...]string{
		"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-sol", "gpt-6.1-terra", "gpt-6-sol", "gpt-6-luna",
	} {
		if model == base {
			return base
		}
		suffix, ok := strings.CutPrefix(model, base+"-")
		if !ok {
			continue
		}
		switch suffix {
		case "none", "low", "medium", "high", "xhigh", "max", "openai-compact":
			return base
		case "minimal":
			if strings.HasPrefix(base, "gpt-6.") {
				return base
			}
		}
		break
	}
	switch {
	case model == "gpt-6", model == "gpt-6-astra", strings.HasPrefix(model, "gpt-6-astra-"):
		return "gpt-6-astra"
	case strings.Contains(model, "codex"):
		return "codex"
	case strings.HasPrefix(model, "gpt-5.6"):
		return "gpt-5.6"
	default:
		return ""
	}
}

// canonicalCodexPromptModel normalizes the last model-name segment for
// template lookup. It collapses spelling differences in provider-prefixed
// aliases, retaining suffixes so the caller can decide how to match them.
func canonicalCodexPromptModel(model string) string {
	if slash := strings.LastIndexByte(model, '/'); slash >= 0 {
		model = model[slash+1:]
	}
	model = strings.ToLower(strings.TrimSpace(model))
	model = strings.ReplaceAll(model, "_", "-")
	model = strings.Join(strings.Fields(model), "-")
	for strings.Contains(model, "--") {
		model = strings.ReplaceAll(model, "--", "-")
	}
	if suffix, ok := strings.CutPrefix(model, "gpt5"); ok {
		return "gpt-5" + suffix
	}
	return model
}

// codexTemplateFromDescriptor extracts the verbatim template for the expected
// model slug. Invalid JSON, mismatched model identity, and blank prompt text
// yield an empty value so the selector can use its fallback.
func codexTemplateFromDescriptor(model string, descriptor string) string {
	var metadata struct {
		Slug          string `json:"slug"` // embedded model identifier
		ModelMessages struct {
			InstructionsTemplate string `json:"instructions_template"` // unmodified instruction text
		} `json:"model_messages"` // model-specific message settings
	}
	// An unreadable descriptor or a mismatched slug leaves the model mapped to
	// the common fallback instead of giving callers an empty or unrelated prefix.
	if err := json.Unmarshal([]byte(descriptor), &metadata); err != nil || metadata.Slug != model {
		return ""
	}
	prompt := metadata.ModelMessages.InstructionsTemplate
	if strings.TrimSpace(prompt) == "" {
		return ""
	}
	return prompt
}
