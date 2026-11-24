package provider

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestOAuthWhitelistCompactTarget 对照首发的专用映射、站点回退和普通请求。
func TestOAuthWhitelistCompactTarget(t *testing.T) {
	ctx := context.Background()
	global := providercore.NewOpenAIOAuthModelPolicy([]string{"configured-compact"})
	target := &ExecutionProvider{Record: providercore.Record{
		Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth, Status: "active", Schedulable: true,
		Credentials:               map[string]any{"model_whitelist": []string{"configured-compact", "account-compact"}},
		OpenAIOAuthModelWhitelist: func(context.Context) (providercore.OpenAIOAuthModelPolicy, error) { return global, nil },
	}}
	options := CompactModels{Default: "configured-compact"}
	reason := func(compact bool) string {
		return CompatibleEligibilityReason(ctx, target, capability.PlatformOpenAI, "public", compact, providercore.OpenAIEndpointCapabilityTextGeneration, options)
	}
	require.Equal(t, "model_not_supported", reason(false))
	require.Empty(t, reason(true))
	target.Record.Credentials["compact_model_mapping"] = map[string]any{"public": "account-compact"}
	require.Equal(t, "model_not_supported", reason(true))
	global = providercore.NewOpenAIOAuthModelPolicy([]string{"account-compact"})
	require.Empty(t, reason(true))
	target.Record.Credentials["model_whitelist"] = []string{"configured-compact"}
	require.Equal(t, "model_not_supported", reason(true))
}

func TestEvaluateOpenAIQuotaAutoPause_UsesGlobalDefaultAndWindowReset(t *testing.T) {
	ctx := WithQuotaAutoPauseSettings(context.Background(), providercore.QuotaAutoPauseSettings{DefaultThreshold5h: 0.95})
	now := time.Now().UTC()
	provider := &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 9001,
			Platform: capability.PlatformOpenAI,
			Type:     capability.ProviderTypeOAuth,
			Extra: map[string]any{
				"codex_usage_updated_at": now.Format(time.RFC3339),
				"codex_5h_used_percent":  96.0,
				"codex_5h_reset_at":      now.Add(time.Hour).Format(time.RFC3339),
			},
		},
	}

	paused, _ := OpenAIQuotaPause(ctx, provider)
	require.True(t, paused)

	provider.Record.Extra["codex_5h_reset_at"] = now.Add(-time.Minute).Format(time.RFC3339)
	paused, _ = OpenAIQuotaPause(ctx, provider)
	require.False(t, paused)
}

// TestEvaluateOpenAIQuotaAutoPause_PerProviderDisableOverridesGlobalDefault
// supplies a high utilization observation alongside a provider-level disable
// flag. The result remains unpaused even though the request context supplies a
// lower global threshold.
func TestEvaluateOpenAIQuotaAutoPause_PerProviderDisableOverridesGlobalDefault(t *testing.T) {
	ctx := WithQuotaAutoPauseSettings(context.Background(), providercore.QuotaAutoPauseSettings{DefaultThreshold5h: 0.95})
	provider := &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 9002,
			Platform: capability.PlatformOpenAI,
			Type:     capability.ProviderTypeOAuth,
			Extra: map[string]any{
				"codex_5h_used_percent":  99.0,
				"auto_pause_5h_disabled": true,
			},
		},
	}

	paused, _ := OpenAIQuotaPause(ctx, provider)
	require.False(t, paused)
}

// TestCompatibleQuotaSnapshotPreservesParentAttemptState derives a context
// with stricter thresholds from a parent carrying health-model information.
// The child pauses independently, the parent stays unpaused, and the
// health-model hint survives derivation.
func TestCompatibleQuotaSnapshotPreservesParentAttemptState(t *testing.T) {
	parent := requeststate.WithExecutionHints(context.Background(), requeststate.ExecutionHints{HealthModel: "observed-model"})
	parent = WithQuotaAutoPauseSettings(parent, providercore.QuotaAutoPauseSettings{DefaultThreshold5h: 0.99})
	child := WithQuotaAutoPauseSettings(parent, providercore.QuotaAutoPauseSettings{DefaultThreshold5h: 0.95})
	now := time.Now()
	value := &ExecutionProvider{Record: providercore.Record{ID: 9020, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth, Extra: map[string]any{"codex_usage_updated_at": now.UTC().Format(time.RFC3339), "codex_5h_used_percent": 96.0, "codex_5h_reset_at": now.Add(time.Hour).UTC().Format(time.RFC3339)}}}
	paused, _ := OpenAIQuotaPause(child, value)
	require.True(t, paused)
	paused, _ = OpenAIQuotaPause(parent, value)
	require.False(t, paused)
	require.Equal(t, "observed-model", requeststate.ExecutionHintsFromContext(child).HealthModel)
}

// TestGrokMediaCapabilityFiltersOnlyGeneration supplies an active Grok OAuth
// target with a negative media-eligibility observation. Text capability
// remains available, while media-generation capability and compatible
// generation selection are rejected.
func TestGrokMediaCapabilityFiltersOnlyGeneration(t *testing.T) {
	provider := &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 1,
			Platform:    capability.PlatformGrok,
			Type:        capability.ProviderTypeOAuth,
			Status:      billing.StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Extra:       map[string]any{providercore.GrokMediaEligibleExtraKey: false},
		},
	}

	require.True(t, provideradapter.SupportsOpenAIEndpoint(ExecutionProtocolRecord(provider), providercore.OpenAIEndpointCapabilityTextGeneration))
	require.False(t, provideradapter.SupportsOpenAIEndpoint(ExecutionProtocolRecord(provider), providercore.OpenAIEndpointCapabilityGrokMediaGeneration))
	require.False(t, CompatibleProviderEligible(
		context.Background(), provider, capability.PlatformGrok, "grok-imagine-video", false,
		providercore.OpenAIEndpointCapabilityGrokMediaGeneration,
	))
}

// TestOpenCodeAutomaticProbeRequiresEnabledModelProtocol checks candidate admission
// with a known model and no client protocol. Empty and unrelated enabled sets
// fail before selection; enabling that model's declared encoding permits it.
func TestOpenCodeAutomaticProbeRequiresEnabledModelProtocol(t *testing.T) {
	value := &ExecutionProvider{Record: providercore.Record{ID: 1, Platform: capability.PlatformOpenCode, Type: capability.ProviderTypeAPIKey, Status: billing.StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "test", providercore.UpstreamProtocolsKey: []string{}}}}
	ctx := context.Background()
	require.False(t, CompatibleProviderEligible(ctx, value, "", "minimax-m3", false, providercore.OpenAIEndpointCapabilityTextGeneration))
	value.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{"anthropic_messages"}
	require.True(t, ExecutionModelPolicy(value).AllowsProtocol(ctx, ""))
	require.False(t, CompatibleProviderEligible(ctx, value, "", "minimax-m3", false, providercore.OpenAIEndpointCapabilityTextGeneration))
	value.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{"openai_chat_completions"}
	require.True(t, CompatibleProviderEligible(ctx, value, "", "minimax-m3", false, providercore.OpenAIEndpointCapabilityTextGeneration))
	require.False(t, CompatibleProviderEligible(ctx, value, "", "unknown", false, providercore.OpenAIEndpointCapabilityTextGeneration))
}
