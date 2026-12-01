package openai

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

// TestCodexBaseInstructionsForModel checks the production Codex prompts
// against their full SHA-256 digests. Aliases must retain the intended bytes
// and unknown names must select the GPT-5.6 fallback.
func TestCodexBaseInstructionsForModel(t *testing.T) {
	// These digests cover the authored prompt bytes, including surrounding whitespace.
	const (
		gpt56     = "a91357a1cd2727a0be06d461248d6e3a7274746e38108f548a3adf2cc2430415"
		gpt6Astra = "4ddce5803b638f01342f657002289d1307634c677df840eeefdd4bc5b451276d"
		gpt6Sol   = "a8567d97e0fb03f19942650430e0905fd2e092f102e8d98c03fc1b89995619c2"
		gpt6Luna  = "e52174f354e3970ad8de5935fff8d04ddf2890a35659283d163befb56490198c"
		gpt61Sol  = "d12e6dbdfd4a4ddb26a1f6048b69a32b8b32f74e4add9791d1dff7f4cac0b032"
		gpt62     = "aa47d2dee261594c4944241b646088730d74d87afa4da8d2da0554540a5e7623"
		codex     = "42842be69650ae563d212695e8d3f3591534908fd8ca33b63f742daf41f88b65"
	)
	cases := []struct {
		model      string // request model identifier
		wantSHA256 string // expected raw prompt digest
	}{
		{"gpt-6.2-sol", gpt62},
		{"gpt-6.2-astra", gpt62},
		{"gpt-6.2-sol-xhigh", gpt62},
		{"gpt-6.2-astra-openai-compact", gpt62},
		{"gpt-6.1-sol", gpt61Sol},
		{"gpt-6.1-sol-minimal", gpt61Sol},
		{"gpt-6.1-terra", gpt6Astra},
		{"gpt-6.1-terra-minimal", gpt6Astra},
		{"gpt-6-sol", gpt6Sol},
		{"openai/GPT-6__SOL openai-compact", gpt6Sol},
		{"gpt-6-luna", gpt6Luna},
		{"gpt-6-luna-high", gpt6Luna},
		{"gpt-6-astra", gpt6Astra},
		{"gpt-6", gpt6Astra},
		{" OPENAI/GPT-6_ASTRA ", gpt6Astra},
		{"gpt-6-astra-2026-09-01", gpt6Astra},
		{"gpt-5.6", gpt56},
		{"gpt-5.6-sol", gpt56},
		{"gpt-5.6-terra", gpt56},
		{"gpt-5.6-luna", gpt56},
		{"codex-auto-review", codex},
		{"gpt-5.6-codex", codex},
		{"gpt-5-codex", codex},
		{"gpt-5.3-codex", codex},
		{"gpt-5.3-codex-spark", codex},
		{"gpt-5.1-codex-max", codex},
		{"gpt-5.2-codex", codex},
		{"gpt-5.1", gpt56},
		{"gpt-5.2", gpt56},
		{" GPT-5.5 ", gpt56},
		{"gpt-5", gpt56},
		{"gpt-5.3", gpt56},
		{"gpt-5.4", gpt56},
		{"gpt-6.2", gpt56},
		{"gpt-6.2-sol-extra", gpt56},
		{"gpt-6.1-sol-preview", gpt56},
		{"gpt-6.1-terra-preview", gpt56},
		{"gpt-6-astral", gpt56},
		{"gpt-6-sol-minimal", gpt56},
		{"some-unknown-model", gpt56},
		{"", gpt56},
	}
	for _, tc := range cases {
		sum := sha256.Sum256([]byte(CodexBaseInstructionsForModel(tc.model)))
		if got := fmt.Sprintf("%x", sum); got != tc.wantSHA256 {
			t.Errorf("model %q: got %s, want %s", tc.model, got, tc.wantSHA256)
		}
	}
}

// TestGPT6CodexInstructions exercises the OAuth transform with GPT-6 model
// names. It checks that aliases receive the intended prompt, unsupported
// variants retain the fallback, and explicit caller instructions survive.
func TestGPT6CodexInstructions(t *testing.T) {
	cases := []struct {
		model     string // model name sent upstream
		wantModel string // canonical model supplying instruction text
	}{
		{"gpt-6", "gpt-6-astra"},
		{"gpt-6-astra", "gpt-6-astra"},
		{" OpenAI/GPT-6-ASTRA-2026-09-01 ", "gpt-6-astra"},
		{"gpt-6.1-sol", "gpt-6.1-sol"},
		{"openai/gpt-6.1-sol-high", "gpt-6.1-sol"},
		{"openai/gpt-6.1_sol-openai-compact", "gpt-6.1-sol"},
		{"gpt-6-astral", "gpt-5.6"},
		{"gpt-6-sol", "gpt-6-sol"},
		{"gpt-6-luna", "gpt-6-luna"},
		{"gpt-6.1-terra", "gpt-6.1-terra"},
		{" OpenAI/GPT-6.1-TERRA-HIGH ", "gpt-6.1-terra"},
		{"gpt-6.1-terra-minimal", "gpt-6.1-terra"},
		{"gpt-6.1-terra-openai-compact", "gpt-6.1-terra"},
		{"gpt-6.1-terra-preview", "gpt-5.6"},
		{"gpt-6.1-sol-preview", "gpt-5.6"},
	}
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			body := map[string]any{"model": tc.model, "input": "hello"}
			result := ApplyCodexOAuthTransformWithOptions(body, CodexOAuthTransformOptions{})
			if result.Error != nil {
				t.Fatal(result.Error)
			}
			if got := body["instructions"]; got != strings.TrimSpace(CodexBaseInstructionsForModel(tc.wantModel)) || got == "" {
				t.Fatal("OAuth transform did not insert the expected model instructions")
			}

			body["instructions"] = " Client instructions. "
			result = ApplyCodexOAuthTransformWithOptions(body, CodexOAuthTransformOptions{})
			if result.Error != nil {
				t.Fatal(result.Error)
			}
			if got := body["instructions"]; got != " Client instructions. " {
				t.Fatal("OAuth transform changed explicit instructions")
			}
		})
	}
}

// TestCodexPromptModelID verifies the model descriptor chosen for normalized
// aliases. It distinguishes models whose source templates currently have the
// same bytes.
func TestCodexPromptModelID(t *testing.T) {
	cases := map[string]string{
		"gpt-6.2-sol":                       "gpt-6.2-sol",
		"vendor/openai/GPT-6.2_ASTRA xhigh": "gpt-6.2-astra",
		"gpt-6.1-terra-openai-compact":      "gpt-6.1-terra",
		" vendor / openai / GPT5.6_SOL ":    "gpt-5.6",
		"gpt-6-astra":                       "gpt-6-astra",
	}
	for model, want := range cases {
		if got := codexPromptModelID(model); got != want {
			t.Errorf("model %q: got %q, want %q", model, got, want)
		}
	}
}

// TestCodexTemplateFromDescriptor checks extraction from authored descriptors
// and malformed inputs. Valid text keeps its original whitespace, and missing
// or mismatched data returns an empty template.
func TestCodexTemplateFromDescriptor(t *testing.T) {
	const model = "gpt-6.2-sol"
	cases := []struct {
		name       string // descriptor fixture name
		descriptor string // source descriptor JSON
		want       string // exact extracted text
	}{
		{"valid", `{"slug":"gpt-6.2-sol","model_messages":{"instructions_template":" template\n"}}`, " template\n"},
		{"invalid JSON", `{`, ""},
		{"unexpected slug", `{"slug":"gpt-6.2-astra","model_messages":{"instructions_template":"template"}}`, ""},
		{"missing field", `{"slug":"gpt-6.2-sol","base_instructions":"template"}`, ""},
		{"blank template", `{"slug":"gpt-6.2-sol","model_messages":{"instructions_template":" \n"}}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexTemplateFromDescriptor(model, tc.descriptor); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
