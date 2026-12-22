package completion

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestVideoTurnTierPricing mixes an observed downgrade and a Fast override.
// Only the discounted turn replaces the group amount in the user base,
// while the provider total retains prices for both windows.
func TestVideoTurnTierPricing(t *testing.T) {
	turns := []VideoTurn{
		{RequestedTier: "priority", ObservedTier: "default", Tokens: UsageTokens{InputTokens: 1}},
		{RequestedTier: "priority", ObservedTier: "priority", Tokens: UsageTokens{InputTokens: 2}},
	}
	var tiers []string
	total, base, err := priceVideoTurns(turns, UsageTokens{}, "priority", true, true, func(u UsageTokens, tier string) (*CostBreakdown, *float64, error) {
		tiers = append(tiers, tier)
		c := &CostBreakdown{BillingMode: string(BillingModeToken), TotalCost: float64(u.InputTokens), ActualCost: float64(u.InputTokens)}
		if tier == "priority" {
			c.ActualCost = 0.5
			return c, new(0.5), nil
		}
		return c, nil, nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"default", "priority"}, tiers)
	require.Equal(t, 3.0, total.TotalCost)
	require.Equal(t, 1.5, total.ActualCost)
	require.Equal(t, 1.5, *base)
}
