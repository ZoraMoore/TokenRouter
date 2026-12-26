//go:build integration

package postgres

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// pricing_config_models_integration_test.go checks price card upgrades on PostgreSQL.
// An isolated database verifies the additive migration against an existing card,
// then exercises references, cache prices and removal of legacy discounts
// through the production SQL store.

// TestPriceReferenceMigrationAndRoundTrip upgrades an existing price row and saves references.
// Old rows retain their amounts, and reference targets survive each SQL read path.
func TestPriceReferenceMigrationAndRoundTrip(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `ALTER TABLE pricing_config_model_pricing DROP COLUMN reference_model`)
	require.NoError(t, err)
	var configID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO pricing_configs(name) VALUES ('reference-test') RETURNING id`).Scan(&configID))
	_, err = db.ExecContext(ctx, `INSERT INTO pricing_config_model_pricing(pricing_config_id,models,billing_mode,input_price) VALUES ($1,'["existing"]','token',0)`, configID)
	require.NoError(t, err)
	migration, err := migrations.FS.ReadFile("320_model_price_references.sql")
	require.NoError(t, err)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	store := NewPricingConfigStore(db)
	old, err := store.ListModelPricing(ctx, configID)
	require.NoError(t, err)
	require.Empty(t, old[0].ReferenceModel)
	require.NotNil(t, old[0].InputPrice)
	require.Zero(t, *old[0].InputPrice)
	entry := routing.ModelPricingEntry{PricingConfigID: configID, Models: []string{"custom-*"}, ReferenceModel: "target"}
	require.NoError(t, store.CreateModelPricing(ctx, &entry))
	loaded, err := store.GetByID(ctx, configID)
	require.NoError(t, err)
	require.Equal(t, "target", loaded.ModelPricing[1].ReferenceModel)
	entry.ReferenceModel = "replacement"
	require.NoError(t, store.UpdateModelPricing(ctx, &entry))
	all, err := store.ListAll(ctx)
	require.NoError(t, err)
	// Fresh databases include a default profile, so locate this test's profile
	// before checking the updated reference in the full pricing snapshot.
	index := slices.IndexFunc(all, func(config routing.PricingConfig) bool {
		return config.ID == configID
	})
	require.GreaterOrEqual(t, index, 0)
	require.Len(t, all[index].ModelPricing, 2)
	require.Equal(t, "replacement", all[index].ModelPricing[1].ReferenceModel)
	require.NoError(t, store.ReplaceModelPricing(ctx, configID, []routing.ModelPricingEntry{entry}))
	rows, err := store.ListModelPricing(ctx, configID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "replacement", rows[0].ReferenceModel)
}

// TestGPTCacheWriteMigrationAndRoundTrip upgrades a preexisting uniform price
// and saves optional lifetime amounts through the real PostgreSQL reader and
// writer. It verifies that a new zero remains present and old prices retain NULLs.
func TestGPTCacheWriteMigrationAndRoundTrip(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	tables := []string{
		"pricing_config_model_pricing",
		"pricing_config_pricing_intervals",
		"pricing_config_provider_stats_model_pricing",
		"pricing_config_provider_stats_pricing_intervals",
	}
	for _, table := range tables {
		_, err := db.ExecContext(ctx, "ALTER TABLE "+table+" DROP COLUMN cache_write_30m_price, DROP COLUMN cache_write_12h_price")
		require.NoError(t, err)
	}
	_, err := db.ExecContext(ctx, "ALTER TABLE usage_logs DROP COLUMN cache_creation_30m_tokens, DROP COLUMN cache_creation_12h_tokens")
	require.NoError(t, err)
	var configID int64
	require.NoError(t, db.QueryRowContext(ctx, "INSERT INTO pricing_configs(name) VALUES ('cache-ttl-test') RETURNING id").Scan(&configID))
	_, err = db.ExecContext(ctx, `INSERT INTO pricing_config_model_pricing(pricing_config_id,models,billing_mode,cache_write_price) VALUES ($1,'["legacy"]','token',0.000006)`, configID)
	require.NoError(t, err)

	migration, err := migrations.FS.ReadFile("331_gpt_cache_write_lifetimes.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err)

	store := NewPricingConfigStore(db)
	rows, err := store.ListModelPricing(ctx, configID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, 6e-6, *rows[0].CacheWritePrice)
	require.Nil(t, rows[0].CacheWrite30mPrice)
	require.Nil(t, rows[0].CacheWrite12hPrice)
	entry := rows[0]
	entry.CacheWrite30mPrice = new(2.5e-6)
	entry.CacheWrite12hPrice = new(0.0)
	require.NoError(t, store.ReplaceModelPricing(ctx, configID, []routing.ModelPricingEntry{entry}))
	rows, err = store.ListModelPricing(ctx, configID)
	require.NoError(t, err)
	require.Equal(t, 2.5e-6, *rows[0].CacheWrite30mPrice)
	require.NotNil(t, rows[0].CacheWrite12hPrice)
	require.Zero(t, *rows[0].CacheWrite12hPrice)
}

// TestRetireAstraGroupDiscount replays the upgrade against populated pricing
// profiles. Only legacy single-model token discounts should change, preserving
// explicit unit prices, tier factors and unrelated model and group settings.
func TestRetireAstraGroupDiscount(t *testing.T) {
	ctx := t.Context()
	db := postgrescontainer.New(t)
	migration, err := migrations.FS.ReadFile("340_retire_astra_group_discount.sql")
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, `
		INSERT INTO groups(id, name, rate_multiplier)
		SELECT id, 'rate-test-' || id, 0.15 FROM unnest(ARRAY[8,24,45,55]) AS g(id);
		INSERT INTO pricing_configs(id, name)
		SELECT id, 'price-test-' || id FROM unnest(ARRAY[108,124,145,155]) AS p(id);
		INSERT INTO pricing_config_groups(pricing_config_id, group_id)
		VALUES (108,8),(124,24),(145,45),(155,55);
		INSERT INTO pricing_config_model_pricing(id, pricing_config_id, models, billing_mode, price_multiplier, input_price, fast_multiplier)
		VALUES
			(101,108,'["gpt-6.3-astra"]','token',0.8,0.000008,2),
			(102,124,'[" GPT-6.3-ASTRA "]','token',0.88235294,0.000008,2),
			(103,145,'["gpt-6.3-astra"]','token',0.83333333,0.000008,2),
			(104,155,'["gpt-6.3-astra"]','token',0.8,0.000008,2),
			(105,108,'["gpt-6.2-astra"]','token',0.8,0.000008,2),
			(106,108,'["gpt-6.3-astra","other"]','token',0.8,0.000008,2),
			(107,108,'["gpt-6.3-*"]','token',0.8,0.000008,2),
			(108,108,'["gpt-6.3-astra"]','per_request',0.8,NULL,NULL),
			(109,108,'["gpt-6.3-astra"]','token',0,0.000008,2),
			(110,108,'["gpt-6.3-astra"]','token',1.1,0.000008,2);
	`)
	require.NoError(t, err)

	// Replay the SQL itself to verify its predicate stops matching cleared cards,
	// independently of the migration ledger that skips an installed migration.
	for _, want := range []int64{3, 0} {
		result, err := db.ExecContext(ctx, string(migration))
		require.NoError(t, err)
		count, err := result.RowsAffected()
		require.NoError(t, err)
		require.Equal(t, want, count)
	}
	store := NewPricingConfigStore(db)
	for _, configID := range []int64{108, 124, 145, 155} {
		cards, err := store.ListModelPricing(ctx, configID)
		require.NoError(t, err)
		if configID == 108 {
			require.Len(t, cards, 7)
		} else {
			require.Len(t, cards, 1)
		}
		for _, card := range cards {
			switch card.ID {
			case 101, 102, 103:
				require.Nil(t, card.PriceMultiplier)
				require.Equal(t, new(0.000008), card.InputPrice)
				require.Equal(t, new(2.0), card.FastMultiplier)
			case 104, 105, 106, 107, 108:
				require.Equal(t, new(0.8), card.PriceMultiplier)
			case 109:
				require.Equal(t, new(0.0), card.PriceMultiplier)
			case 110:
				require.Equal(t, new(1.1), card.PriceMultiplier)
			}
		}
	}
}
