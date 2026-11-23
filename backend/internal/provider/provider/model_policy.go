package provider

import (
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream/qoder"
)

// ModelDefaults supplies on-demand platform model candidates and Antigravity defaults.
func ModelDefaults() provider.ModelMappingDefaults {
	return provider.ModelMappingDefaults{
		Models:      DefaultProviderModels,
		Antigravity: func() map[string]string { return antigravity.DefaultAntigravityModelMapping },
	}
}

// ModelRules reads site credentials when evaluating Qoder compatibility.
func ModelRules(value *provider.Record) provider.ModelPlatformRules {
	return provider.ModelPlatformRules{
		NormalizeQoder: qoder.NormalizeModelForWhitelist,
		OpenAIOAuthServable: func(model string, global provider.OpenAIOAuthModelPolicy) bool {
			// Codex 通过 Responses 的文字模型调用图片工具。
			if global.Configured() && upstream.IsGPTImageGenerationModel(model) && !value.AllowsOpenAIOAuthTarget(global, openai.ImagesResponsesMainModel, ModelDefaults()) {
				return false
			}
			return provider.IsOpenAIOAuthServableModel(model)
		},
		QoderCompatible: func(model string) bool {
			if value == nil {
				return false
			}
			site, err := qoder.ParseSite(value.GetCredential("site"))
			return err == nil && qoder.ModelCompatibleWithSite(site, model)
		},
	}
}

// SupportsOpenAIEndpoint supplies Grok media eligibility when the endpoint check needs it.
func SupportsOpenAIEndpoint(value *provider.Record, capability provider.OpenAIEndpointCapability) bool {
	return value.SupportsOpenAIEndpointCapability(capability, func() (bool, string) {
		return provider.GrokMediaGenerationEligibility(value, GrokTierRules())
	})
}
