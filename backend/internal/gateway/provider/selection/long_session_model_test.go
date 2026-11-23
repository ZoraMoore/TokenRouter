package selection

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	routingtestkit "github.com/TokenFlux/TokenRouter/internal/routing/testkit"
)

func TestResolveOpenAIWSRoutingModelReloadsOAuthWhitelistBetweenTurns(t *testing.T) {
	models := providercore.NewOpenAIOAuthModelPolicy([]string{"gpt-turn-one"})
	target := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
		LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth, Status: "active", Schedulable: true,
		Credentials:               map[string]any{"model_mapping": map[string]any{"client": "gpt-turn-one"}},
		OpenAIOAuthModelWhitelist: func(context.Context) (providercore.OpenAIOAuthModelPolicy, error) { return models, nil },
	}}
	svc := NewCompatible(CompatibleDependencies{}, DefaultOptions())
	turn := func(model string) error {
		_, err := svc.ResolveOpenAIWSRoutingModelForProvider(context.Background(), nil, target, model, providercore.OpenAIEndpointCapabilityTextGeneration)
		return err
	}
	require.NoError(t, turn("client"))
	models = providercore.NewOpenAIOAuthModelPolicy([]string{"gpt-turn-two"})
	require.Error(t, turn("client"))
	require.NoError(t, turn("gpt-turn-two"))
}

// TestResolveOpenAIWSRoutingModelForProviderStrictlyFollowsBillingBasis 检查长连接每轮按计费依据校验 R、C 或 U。
func TestResolveOpenAIWSRoutingModelForProviderStrictlyFollowsBillingBasis(t *testing.T) {
	price := 0.01
	tests := []struct {
		name           string // named restriction scenario
		billingSource  string // model restriction stage
		pricingModel   string // admitted price identity
		expectRejected bool   // expected turn rejection
	}{
		{name: "requested", billingSource: routing.BillingModelSourceRequested, pricingModel: "client-alias"},
		{name: "group_mapped", billingSource: routing.BillingModelSourceGroupMapped, pricingModel: "group-model"},
		{name: "upstream", billingSource: routing.BillingModelSourceUpstream, pricingModel: "upstream-model"},
		{name: "upstream_rejected", billingSource: routing.BillingModelSourceUpstream, pricingModel: "other-model", expectRejected: true},
	}

	for index, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			groupID := int64(4300 + index)
			pricingConfig := routingtestkit.Configuration{
				ID:                 int64(80 + index),
				Status:             billing.StatusActive,
				RestrictModels:     true,
				BillingModelSource: tt.billingSource,
				ModelMapping:       map[string]string{"client-alias": "group-model"},
				ModelPricing: []routing.ModelPricingEntry{{
					Models:     []string{tt.pricingModel},
					InputPrice: &price,
				}},
			}
			svc := NewCompatible(CompatibleDependencies{Shared: Shared{GroupPolicies: routingtestkit.PricingConfig(groupID, capability.PlatformOpenAI, pricingConfig)}}, DefaultOptions())
			provider := &gatewayprovider.ExecutionProvider{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation, ID: 90,
					Platform:    capability.PlatformOpenAI,
					Type:        capability.ProviderTypeAPIKey,
					Status:      billing.StatusActive,
					Schedulable: true,
					Credentials: map[string]any{
						"model_mapping":   map[string]any{"group-model": "upstream-model"},
						"model_whitelist": []any{"upstream-model"},
					},
				},
			}

			routingModel, err := svc.ResolveOpenAIWSRoutingModelForProvider(
				context.Background(), &groupID, provider, "client-alias", providercore.OpenAIEndpointCapabilityTextGeneration,
			)
			if tt.expectRejected {
				require.Error(t, err)
				require.Empty(t, routingModel)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "group-model", routingModel)
		})
	}
}

// TestResolveOpenAIWSRoutingModelForProviderRejectsUnsupportedMappedModel
// supplies a fixed provider whose final-model allowlist rejects the mapped
// target. The turn returns an error and no routing model, protecting
// eligibility after connection selection.
func TestResolveOpenAIWSRoutingModelForProviderRejectsUnsupportedMappedModel(t *testing.T) {
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 91,
			Platform:    capability.PlatformOpenAI,
			Type:        capability.ProviderTypeAPIKey,
			Status:      billing.StatusActive,
			Schedulable: true,
			Credentials: map[string]any{
				"model_mapping":   map[string]any{"group-model": "upstream-model"},
				"model_whitelist": []any{"different-upstream-model"},
			},
		},
	}
	svc := NewCompatible(CompatibleDependencies{}, DefaultOptions())

	routingModel, err := svc.ResolveOpenAIWSRoutingModelForProvider(
		context.Background(), nil, provider, "group-model", providercore.OpenAIEndpointCapabilityTextGeneration,
	)
	require.Error(t, err)
	require.Empty(t, routingModel)
}
