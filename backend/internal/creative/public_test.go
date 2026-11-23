package creative

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// A selected concrete model can be validated without enumerating unrelated
// configured candidates. Counting fixtures distinguish direct model checks
// from inventory reads, and wildcard settings exercise both public listing and
// submission rejection through the same model query path.

// patternCreativeSettings supplies wildcard model names from saved settings.
type patternCreativeSettings struct {
	*targetQueryFixture        // shared query counter fixture
	model               string // configured wildcard model name
}

// TestResolveCreativePricingIndependentImageRate 核对创作报价与资金快照采用图片独立倍率。
func TestResolveCreativePricingIndependentImageRate(t *testing.T) {
	svc := &Public{
		ImageUnitPrice:         func(context.Context, *GroupView, string, string) (float64, bool) { return 0.03, true },
		SubscriptionMultiplier: func(context.Context, int64, *GroupView, float64) (float64, bool) { return 0.8, true },
	}
	snapshot, err := svc.ResolveCreativePricing(context.Background(), 11, &ValidatedCreativeParams{
		Group: &GroupView{ID: 8, RateMultiplier: 0.15, ImageRateIndependent: true, ImageRateMultiplier: 1},
		Model: "gpt-image-2.5", ImageSize: "1K", OutputCount: 2,
	})
	require.NoError(t, err)
	require.InDelta(t, 0.06, snapshot.EstimatedCost, 1e-12)
	require.Equal(t, 1.0, snapshot.SubscriptionRateMultiplier)
	require.Equal(t, 1.0, snapshot.BalanceRateMultiplier)
	require.False(t, snapshot.PlanGroupRateEnabled)
}

func (s patternCreativeSettings) GetCreativeModelSettings(context.Context) []CreativeModelSetting {
	return []CreativeModelSetting{{GroupID: 1, Model: s.model, Operations: []string{CreativeOperationGenerate}}}
}

// TestCreativeRejectsPatternModels configures names containing star or
// question-mark wildcards. Listing stays empty, submission returns
// CREATIVE_INVALID_MODEL, and the fixture records neither support checks nor
// inventory reads.
func TestCreativeRejectsPatternModels(t *testing.T) {
	for _, model := range []string{"gpt-image-2*", "gpt-image-2?"} {
		t.Run(model, func(t *testing.T) {
			fixture := &targetQueryFixture{}
			service := newTargetQueryPublic(fixture)
			service.Settings = patternCreativeSettings{targetQueryFixture: fixture, model: model}
			models, err := service.ListModels(context.Background(), 1)
			require.NoError(t, err)
			require.Empty(t, models.Data)
			_, err = service.ValidateCreateParams(context.Background(), 1, &CreateCreativeRunParamsPublic{GroupID: 1, Model: model, Operation: CreativeOperationGenerate, Prompt: "test"})
			require.ErrorIs(t, err, ErrCreativeInvalidModel)
			require.Empty(t, fixture.checked)
			require.Zero(t, fixture.inventoryReads)
		})
	}
}

// TestCreativeTargetValidationDoesNotEnumerate validates one configured GPT
// Image model with counting providers. It checks the resolved model and one
// provider read while candidate inventory reads remain zero.
func TestCreativeTargetValidationDoesNotEnumerate(t *testing.T) {
	fixture := &targetQueryFixture{}
	service := newTargetQueryPublic(fixture)
	result, err := service.ValidateCreateParams(context.Background(), 1, &CreateCreativeRunParamsPublic{GroupID: 1, Model: "gpt-image-2", Operation: CreativeOperationGenerate, Prompt: "test"})
	require.NoError(t, err)
	require.Equal(t, "gpt-image-2", result.FinalModel)
	require.Equal(t, []string{"gpt-image-2"}, fixture.checked)
	require.Zero(t, fixture.inventoryReads)
	require.Equal(t, 1, fixture.providerReads)
}

// TestCreativePublicListChecksConfiguredSettings lists one exact saved model
// through a counting provider. The response contains that model, records its
// support check, and leaves candidate inventory reads at zero.
func TestCreativePublicListChecksConfiguredSettings(t *testing.T) {
	fixture := &targetQueryFixture{}
	result, err := newTargetQueryPublic(fixture).ListModels(context.Background(), 1)
	require.NoError(t, err)
	require.Len(t, result.Data, 1)
	require.Equal(t, "gpt-image-2", result.Data[0].Model)
	require.Equal(t, []string{"gpt-image-2"}, fixture.checked)
	require.Zero(t, fixture.inventoryReads)
}
