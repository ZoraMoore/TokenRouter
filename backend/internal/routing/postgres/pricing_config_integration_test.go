//go:build integration

package postgres

import (
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/pagination"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
)

// pricing_config_integration_test.go verifies cross-table transaction snapshot
// consistency when PricingConfigStore.ListAll rebuilds pricing caches on PostgreSQL.
// Concurrent administrator updates that modify both configuration-level billing
// settings and child model-price cards must never be partially observed inside
// a single ListAll result.

// TestListAllReadsConsistentRepeatableReadSnapshotAcrossConcurrentUpdate pauses
// ListAll after reading pricing_configs and before reading model price cards by
// holding an ACCESS EXCLUSIVE lock on pricing_config_groups in a second PostgreSQL
// session that updates both long_context_pricing_enabled and input_price. After
// the second session commits V2, the in-flight ListAll must still return a pure
// V1 snapshot while a subsequent ListAll returns V2.
func TestListAllReadsConsistentRepeatableReadSnapshotAcrossConcurrentUpdate(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	store := NewPricingConfigStore(db)

	v1Input := 0.000010
	v1Output := 0.000030
	created := routing.PricingConfig{
		Name:                         "snapshot-consistency",
		Status:                       "active",
		BillingModelSource:           routing.BillingModelSourceRequested,
		PeakStart:                    "00:00",
		PeakEnd:                      "00:00",
		PeakRateMultiplier:           1,
		LongContextPricingEnabled:    true,
		BatchImageDiscountMultiplier: 0.5,
		BatchImageHoldMultiplier:     0.6,
		ModelPricing: []routing.ModelPricingEntry{
			{
				Models:      []string{"claude-sonnet-4-5"},
				BillingMode: routing.BillingModeToken,
				InputPrice:  &v1Input,
				OutputPrice: &v1Output,
			},
		},
	}
	require.NoError(t, store.Create(ctx, &created))

	// Session 2 stages V2 (disabling long-context pricing and doubling input_price)
	// while holding ACCESS EXCLUSIVE on pricing_config_groups. That lock allows
	// ListAll's initial SELECT on pricing_configs to succeed and establish its
	// transaction snapshot before blocking ListAll right before child card reads.
	writerTx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	require.NoError(t, err)
	t.Cleanup(func() { _ = writerTx.Rollback() })

	_, err = writerTx.ExecContext(ctx,
		`UPDATE pricing_configs SET long_context_pricing_enabled = FALSE WHERE id = $1`,
		created.ID,
	)
	require.NoError(t, err)
	v2Input := 0.000020
	_, err = writerTx.ExecContext(ctx,
		`UPDATE pricing_config_model_pricing SET input_price = $1 WHERE pricing_config_id = $2`,
		v2Input, created.ID,
	)
	require.NoError(t, err)
	_, err = writerTx.ExecContext(ctx, `LOCK TABLE pricing_config_groups IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)

	type listResult struct {
		configs []routing.PricingConfig // snapshot returned by ListAll
		err     error                   // error returned by ListAll
	}
	listDone := make(chan listResult, 1)
	go func() {
		configs, listErr := store.ListAll(ctx)
		listDone <- listResult{configs: configs, err: listErr}
	}()

	// Wait until PostgreSQL records ListAll blocked on pricing_config_groups,
	// proving Query #1 (pricing_configs) already completed and Query #3
	// (pricing_config_model_pricing) has not yet executed.
	require.Eventually(t, func() bool {
		var waiting int
		scanErr := db.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM pg_locks l
			JOIN pg_class c ON c.oid = l.relation
			WHERE c.relname = 'pricing_config_groups' AND NOT l.granted
		`).Scan(&waiting)
		return scanErr == nil && waiting == 1
	}, 5*time.Second, 5*time.Millisecond)

	require.NoError(t, writerTx.Commit())

	var firstRead listResult
	select {
	case firstRead = <-listDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight ListAll after V2 commit")
	}
	require.NoError(t, firstRead.err)
	// Migration history seeds an independent default card. Follow the exact ID
	// across both snapshots and reject duplicate rows for the tested card.
	matchingCard := func(cards []routing.PricingConfig) routing.PricingConfig {
		t.Helper()
		selected := slices.DeleteFunc(cards, func(card routing.PricingConfig) bool { return card.ID != created.ID })
		require.Len(t, selected, 1)
		return selected[0]
	}
	first := matchingCard(firstRead.configs)
	require.True(t, first.LongContextPricingEnabled, "in-flight ListAll must retain V1 long_context_pricing_enabled")
	require.Len(t, first.ModelPricing, 1)
	require.NotNil(t, first.ModelPricing[0].InputPrice)
	require.InDelta(t, v1Input, *first.ModelPricing[0].InputPrice, 1e-12, "in-flight ListAll must not mix V1 settings with V2 unit prices")

	secondConfigs, err := store.ListAll(ctx)
	require.NoError(t, err)
	second := matchingCard(secondConfigs)
	require.False(t, second.LongContextPricingEnabled)
	require.Len(t, second.ModelPricing, 1)
	require.NotNil(t, second.ModelPricing[0].InputPrice)
	require.InDelta(t, v2Input, *second.ModelPricing[0].InputPrice, 1e-12)
}

// TestDeepSeekPricingRoundTrip exercises every SQL column order used to
// write or read a shared price card. Different amounts make shifted fields
// visible alongside free Fast, independent image rates and batch discounts.
func TestDeepSeekPricingRoundTrip(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	store := NewPricingConfigStore(db)
	zero, search, ocr, tts, asr := 0.0, 1.25, 2.5, 3.75, 4.625
	input := &routing.PricingConfig{
		Name: "standalone-tools", Status: "active", BillingModelSource: routing.BillingModelSourceRequested,
		BillingSettings: pricing.BillingSettings{
			PeakStart: "00:00", PeakEnd: "00:00", PeakRateMultiplier: 1,
			FreeOpenAIFast: true, ImageRateIndependent: true, ImageRateMultiplier: 1.375,
			BatchImageDiscountMultiplier: 0.5, BatchImageHoldMultiplier: 0.625,
			DeepSeekSearchPricePer1k: &search, DeepSeekFetchPricePer1k: &zero, DeepSeekOCRPricePer1kPages: &ocr,
			DeepSeekTTSPricePer10kChars: &tts, DeepSeekASRPricePerHour: &asr, DeepSeekModelToolBillingEnabled: true,
		},
	}
	require.NoError(t, store.Create(ctx, input))
	got, err := store.GetByID(ctx, input.ID)
	require.NoError(t, err)
	require.Equal(t, input.BillingSettings, got.BillingSettings)

	// Explicit zero and absent overrides carry different meanings. Update
	// both on one record and compare the administrative and scheduler views.
	input.DeepSeekSearchPricePer1k = &zero
	input.DeepSeekFetchPricePer1k = nil
	input.DeepSeekModelToolBillingEnabled = false
	require.NoError(t, store.Update(ctx, input))
	got, err = store.GetByID(ctx, input.ID)
	require.NoError(t, err)
	require.Equal(t, input.BillingSettings, got.BillingSettings)
	page, _, err := store.List(ctx, pagination.PaginationParams{Page: 1, PageSize: 10}, "active", input.Name)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, input.BillingSettings, page[0].BillingSettings)
	all, err := store.ListAll(ctx)
	require.NoError(t, err)
	for _, candidate := range all {
		if candidate.ID == input.ID {
			require.Equal(t, input.BillingSettings, candidate.BillingSettings)
			return
		}
	}
	t.Fatal("pricing snapshot omitted the updated card")
}
