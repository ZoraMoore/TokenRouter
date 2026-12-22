package completion

// video_pricing.go prices independent Codex inference windows before a single
// financial settlement. A request with two 150k inputs did not consume a 300k
// context window. Applying a ladder to the aggregate would overcharge it.
//
// The caller provides the same group, provider and personal-rate calculator
// used by ordinary Responses requests. Each round selects its tier from the
// sent and observed values. The recorder still owns one parent transaction,
// funding allocation and aggregate cache partition. Non-token cards retain
// the ordinary parent quote because the customer initiated one request.

// priceVideoTurns returns a combined provider price and optional user base.
// The base differs when a Fast override changes the customer charge. Turns
// without overrides contribute their regular price to that combined base.
//
// Empty ledgers and non-token cards keep the existing path. A quote error
// aborts the calculation before settlement, preventing a partially priced
// financial command. The aggregate log reconciles its own TTL partition
// against the parent usage counters.
// @project-doc docs/domains/routing_and_billing.md#usage_settlement
func priceVideoTurns(turns []VideoTurn, total UsageTokens, tier string, oauth, responseBilling bool, quote func(UsageTokens, string) (*CostBreakdown, *float64, error)) (*CostBreakdown, *float64, error) {
	if len(turns) == 0 {
		return quote(total, tier)
	}
	sum := &CostBreakdown{BillingMode: string(BillingModeToken)}
	var base float64
	var overridden bool
	for _, turn := range turns {
		selected := resolveOpenAIServiceTierBilling(oauth, responseBilling, turn.RequestedTier, turn.ObservedTier)
		cost, user, err := quote(turn.Tokens, selected.Billing)
		if err != nil {
			return nil, nil, err
		}
		if cost == nil || cost.BillingMode != string(BillingModeToken) {
			return quote(total, tier)
		}
		sum.InputCost += cost.InputCost
		sum.OutputCost += cost.OutputCost
		sum.ImageInputCost += cost.ImageInputCost
		sum.ImageOutputCost += cost.ImageOutputCost
		sum.CacheCreationCost += cost.CacheCreationCost
		sum.CacheReadCost += cost.CacheReadCost
		sum.TotalCost += cost.TotalCost
		sum.ActualCost += cost.ActualCost
		sum.LongContextBillingApplied = sum.LongContextBillingApplied || cost.LongContextBillingApplied
		if user != nil {
			base += *user
			overridden = true
		} else {
			base += cost.TotalCost
		}
	}
	if overridden {
		return sum, &base, nil
	}
	return sum, nil, nil
}
