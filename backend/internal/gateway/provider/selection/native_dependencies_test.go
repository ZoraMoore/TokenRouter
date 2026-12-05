package selection

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// quotaIdentitySnapshot supplies separate ranking metadata and full OAuth identities.
type quotaIdentitySnapshot struct {
	metadata []providercore.Record          // lightweight ranking records
	full     map[int64]*providercore.Record // cached full provider identities
}

// TestResolveProviderUpstreamModel_Antigravity requests Gemini 3.1 Pro High
// through an Antigravity provider without a saved mapping. Gateway resolution
// must return the requested model name for forwarding.
func TestResolveProviderUpstreamModel_Antigravity(t *testing.T) {
	t.Parallel()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAntigravity}}
	got := resolveProviderUpstreamModel(context.Background(), provider, "gemini-3.1-pro-high")
	require.Equal(t, "gemini-3.1-pro-high", got)
}

// TestResolveProviderUpstreamModel_Antigravity_Unsupported passes an unknown
// model with no explicit Antigravity allowlist. The name passes through
// unchanged, protecting model resolution for names outside the catalog.
func TestResolveProviderUpstreamModel_Antigravity_Unsupported(t *testing.T) {
	t.Parallel()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAntigravity}}
	got := resolveProviderUpstreamModel(context.Background(), provider, "totally-unknown-model")
	require.Equal(t, "totally-unknown-model", got, "空白名单允许未命中映射的模型按请求名称通过")
}

// TestResolveProviderUpstreamModel_NonAntigravity supplies an Anthropic target
// with no custom mapping. Upstream resolution retains the incoming name,
// protecting direct model identity for the ordinary provider path.
func TestResolveProviderUpstreamModel_NonAntigravity(t *testing.T) {
	t.Parallel()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic}}
	got := resolveProviderUpstreamModel(context.Background(), provider, "claude-sonnet-4-6")
	require.Equal(t, "claude-sonnet-4-6", got, "no mapping = passthrough")
}

// TestResolveProviderUpstreamModel_AnthropicOAuthAppliesMappingBeforeNormalization
// maps a client alias to an Anthropic OAuth model. Resolution returns that
// configured target, protecting the order of provider mapping and platform
// normalization.
func TestResolveProviderUpstreamModel_AnthropicOAuthAppliesMappingBeforeNormalization(t *testing.T) {
	t.Parallel()
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic,
			Type: capability.ProviderTypeOAuth,
			Credentials: map[string]any{
				"model_mapping": map[string]any{"client-alias": "claude-sonnet-4-5"},
			},
		},
	}

	got := resolveProviderUpstreamModel(context.Background(), provider, "client-alias")
	require.Equal(t, "claude-sonnet-4-5", got)
}

// TestResolveProviderUpstreamModel_BedrockUsesRegionalFinalModel supplies a
// US-region Bedrock target and a public Claude alias. Resolution returns the
// regional inference identity, protecting final model routing for that
// configured region.
func TestResolveProviderUpstreamModel_BedrockUsesRegionalFinalModel(t *testing.T) {
	t.Parallel()
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic,
			Type: capability.ProviderTypeBedrock,
			Credentials: map[string]any{
				"model_whitelist": []string{"*"},
				"aws_region":      "us-east-1",
			},
		},
	}

	got := resolveProviderUpstreamModel(context.Background(), provider, "claude-sonnet-4-5")
	require.Equal(t, "us.anthropic.claude-sonnet-4-5-20250929-v1:0", got)
}

// TestResolveProviderUpstreamModel_AntigravityUsesThinkingContext resolves
// Sonnet with thinking enabled in request state. The resulting thinking
// identity is returned, protecting context-sensitive model normalization before
// forwarding.
func TestResolveProviderUpstreamModel_AntigravityUsesThinkingContext(t *testing.T) {
	t.Parallel()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, Platform: capability.PlatformAntigravity}}
	ctx := requeststate.WithThinkingEnabled(context.Background(), true)

	got := resolveProviderUpstreamModel(ctx, provider, "claude-sonnet-4-5")
	require.Equal(t, "claude-sonnet-4-5-thinking", got)
}

// TestGatewayAnthropicProviderSupportMapsBeforePlatformNormalization supplies
// OAuth and service-account targets using the same mapped Claude version. Their
// final identities match their allowlists and retain each authentication path's
// normalization.
func TestGatewayAnthropicProviderSupportMapsBeforePlatformNormalization(t *testing.T) {
	tests := []struct {
		name           string // named authentication scenario
		providerType   string // provider authentication kind
		finalModel     string // expected upstream identity
		whitelistModel string // configured allowed identity
	}{
		{
			name:           "OAuth",
			providerType:   capability.ProviderTypeOAuth,
			finalModel:     "claude-sonnet-4-5-20250929",
			whitelistModel: "claude-sonnet-4-5-20250929",
		},
		{
			name:           "ServiceAccount",
			providerType:   capability.ProviderTypeServiceAccount,
			finalModel:     "claude-sonnet-4-5@20250929",
			whitelistModel: "claude-sonnet-4-5@20250929",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &gatewayprovider.ExecutionProvider{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic,
					Type: tt.providerType,
					Credentials: map[string]any{
						"model_mapping":   map[string]any{"group-model": "claude-sonnet-4-5-20250929"},
						"model_whitelist": []any{tt.whitelistModel},
					},
				},
			}

			require.True(t, gatewayprovider.ExecutionModelPolicy(provider).Supports(context.Background(), "group-model"))
			require.Equal(t, tt.finalModel, resolveProviderUpstreamModel(context.Background(), provider, "group-model"))
		})
	}
}

// ListProviders returns the fixture's lightweight candidate records in rank order.
func (s quotaIdentitySnapshot) ListProviders(context.Context, *int64, string, bool) ([]providercore.Record, bool, error) {
	return s.metadata, false, nil
}

// GetProvider reads the corresponding complete candidate record by provider ID.
func (s quotaIdentitySnapshot) GetProvider(_ context.Context, id int64) (*providercore.Record, error) {
	return s.full[id], nil
}

// TestQuotaReplacementFiltersAliasesFromLightweightSnapshot gives a preferred
// alias a different provider ID and no OAuth credentials in ranking metadata.
// Full identity checks must remove it while leaving the independent spare available.
func TestQuotaReplacementFiltersAliasesFromLightweightSnapshot(t *testing.T) {
	failed := &providercore.Record{ID: 11, Platform: "openai", Type: "oauth", Credentials: map[string]any{"access_token": "lab-shared-token"}}
	snapshot := quotaIdentitySnapshot{
		metadata: []providercore.Record{
			{ID: 12, Platform: "openai", Type: "oauth", Priority: 1},
			{ID: 13, Platform: "openai", Type: "oauth", Priority: 2},
		},
		full: map[int64]*providercore.Record{
			12: {ID: 12, Platform: "openai", Type: "oauth", Credentials: map[string]any{"access_token": "lab-shared-token"}},
			13: {ID: 13, Platform: "openai", Type: "oauth", Credentials: map[string]any{"access_token": "lab-spare-token"}},
		},
	}
	ctx := gatewayprovider.WithOpenAIQuotaReplacement(t.Context(), gatewayprovider.NewExecutionProvider(failed))
	values, _, err := readSnapshotProviders(ctx, snapshot, new(int64(1)), "openai", true)
	require.NoError(t, err)
	require.Len(t, values, 1)
	require.EqualValues(t, 13, values[0].Record.ID)
	require.Empty(t, values[0].Record.Credentials)
}
