//go:build integration

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// provider_protocol_upgrade_integration_test.go upgrades a database containing
// the fork's IQ revision trigger and independently scheduled providers. The
// initial records exercise shared groups, an explicitly disabled protocol set,
// and a completed probe whose history must outlive its provider's retirement.
//
// The suite uses the real constraints and column types from the pre-upgrade
// database. Replaying the SQL exposes accidental credential rewrites through
// the revision counter. Afterward the same trigger must distinguish billing
// activity from operator changes so a pending IQ result cannot suspend a
// provider whose credentials changed while the probe was running.

// TestProviderProtocolUpgrade starts at the last fork release and applies
// the four selected migrations twice. Protocol ownership, billing settings,
// historical probe results and revision semantics are checked by original ID.
func TestProviderProtocolUpgrade(t *testing.T) {
	ctx := t.Context()
	tx := historicalTx(t, "341_")
	_, err := tx.ExecContext(ctx, `
INSERT INTO groups (id,name,allowed_protocols) VALUES
    (993401,'custom-scope','["openai_chat_completions","openai_live"]');
INSERT INTO providers (id,name,platform,type,credentials,extra) VALUES
    (993401,'ordinary','openai','oauth','{"upstream_protocols":["openai_responses","openai_live"],"model_whitelist":["gpt-5.3-codex-spark"]}','{"quota_used":7.25}'),
    (993402,'deepseek','deepseek','apikey','{"upstream_protocols":["openai_chat_completions"],"custom_setting":"kept"}','{}'),
    (993403,'disabled','deepseek','apikey','{"upstream_protocols":[]}','{}'),
    (993404,'other-platform','kimi','apikey','{"upstream_protocols":["openai_chat_completions"]}','{}');
INSERT INTO providers (id,name,platform,type,credentials,parent_provider_id,quota_dimension)
VALUES (993405,'historical','openai','oauth','{}',993401,'spark');
INSERT INTO provider_groups (provider_id,group_id,created_at) VALUES (993401,993401,NOW()),(993405,993401,NOW());
INSERT INTO scheduled_test_plans(id,provider_id,enabled,next_run_at,auto_recover) VALUES
    (993401,993401,true,NOW(),true),(993405,993405,true,NOW(),true);
INSERT INTO scheduled_test_results(plan_id,status,response_text)
VALUES (993405,'success','recorded');
INSERT INTO pricing_configs(name,free_openai_fast,image_rate_independent,image_rate_multiplier)
VALUES ('kept-price',true,true,1.375);
`)
	require.NoError(t, err)

	// Reapply each complete sequence to exercise both the original trigger
	// dependency and the path where the fork has already dropped its old columns.
	for range 2 {
		for _, file := range []string{
			"341_deepseek_search_fetch_support.sql",
			"342_deepseek_ocr_tts_asr_support.sql",
			"343_remove_spark_shadow_providers.sql",
			"344_remove_openai_live_support.sql",
		} {
			raw, readErr := migrations.FS.ReadFile(file)
			require.NoError(t, readErr)
			_, err = tx.ExecContext(ctx, string(raw))
			require.NoError(t, err, file)
		}
	}
	for _, query := range []string{
		`SELECT allowed_protocols='["openai_chat_completions"]'::jsonb FROM groups WHERE id=993401`,
		`SELECT deleted_at IS NULL AND schedulable AND extra->>'quota_used'='7.25'
            AND credentials->'upstream_protocols'='["openai_responses"]'::jsonb
            AND credentials->'model_whitelist'='["gpt-5.3-codex-spark"]'::jsonb
            AND pelican_candy_revision=2 FROM providers WHERE id=993401`,
		`SELECT credentials->>'custom_setting'='kept' AND pelican_candy_revision=3
            AND credentials->'upstream_protocols'='["openai_chat_completions","openai_alpha_search","deepseek_search","deepseek_fetch","deepseek_ocr","deepseek_tts","deepseek_asr"]'::jsonb
            FROM providers WHERE id=993402`,
		`SELECT credentials->'upstream_protocols'='[]'::jsonb AND pelican_candy_revision=1 FROM providers WHERE id=993403`,
		`SELECT credentials->'upstream_protocols'='["openai_chat_completions"]'::jsonb AND pelican_candy_revision=1 FROM providers WHERE id=993404`,
		`SELECT deleted_at IS NOT NULL AND NOT schedulable FROM providers WHERE id=993405`,
		`SELECT array_agg(provider_id)=ARRAY[993401]::bigint[] FROM provider_groups WHERE group_id=993401`,
		`SELECT enabled AND auto_recover AND next_run_at IS NOT NULL FROM scheduled_test_plans WHERE id=993401`,
		`SELECT NOT enabled AND NOT auto_recover AND next_run_at IS NULL AND response_text='recorded'
            FROM scheduled_test_plans p JOIN scheduled_test_results r ON r.plan_id=p.id WHERE p.id=993405`,
		`SELECT free_openai_fast AND image_rate_independent AND image_rate_multiplier=1.375
            AND deepseek_search_price_per_1k IS NULL AND NOT deepseek_model_tool_billing_enabled
            FROM pricing_configs WHERE name='kept-price'`,
	} {
		var matched bool
		require.NoError(t, tx.QueryRowContext(ctx, query).Scan(&matched), query)
		require.True(t, matched, query)
	}

	// A usage update must not invalidate an in-flight answer. Manual
	// scheduling and new credentials each invalidate that same old result.
	for _, tc := range []struct {
		statement string // single provider mutation
		revision  int    // expected IQ revision
	}{
		{`extra=extra||'{"quota_used":9}'::jsonb`, 2},
		{`schedulable=false`, 3},
		{`schedulable=false`, 3},
		{`credentials=credentials||'{"plan_type":"team"}'::jsonb`, 4},
	} {
		var current int
		err = tx.QueryRowContext(ctx, "UPDATE providers SET "+tc.statement+" WHERE id=993401 RETURNING pelican_candy_revision").Scan(&current)
		require.NoError(t, err)
		require.Equal(t, tc.revision, current)
	}
}
