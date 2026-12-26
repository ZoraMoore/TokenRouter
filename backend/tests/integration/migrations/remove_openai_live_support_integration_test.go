//go:build integration

package migrations_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// remove_openai_live_support_integration_test.go verifies migration 344 cleanup
// of persisted openai_live protocol identifiers, scheduler outbox events,
// retired MCP permissions, and removal of groups.allow_live.

// TestMigration344RemovesOpenAILiveSupport seeds groups, providers, and MCP
// grants in a historical database. Two applications must prune only Live
// admission, notify affected scheduler entries once and remove the obsolete
// column.
func TestMigration344RemovesOpenAILiveSupport(t *testing.T) {
	ctx := context.Background()
	const filename = "344_remove_openai_live_support.sql"

	var applied bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE filename=$1)", filename).Scan(&applied))
	require.True(t, applied)

	tx := historicalTx(t, "344_")
	_, err := tx.ExecContext(ctx, `
INSERT INTO users (id, email, password_hash, role)
VALUES (993441, 'live344@example.invalid', 'hash', 'admin');

INSERT INTO groups (id, name, allowed_protocols, protocol_fallbacks, allow_live)
VALUES
    (993441, 'live-and-responses', '["openai_responses","openai_live"]'::jsonb, '{"openai_live":[],"openai_responses":["openai_chat_completions"]}'::jsonb, true),
    (993442, 'live-only', '["openai_live"]'::jsonb, '{"openai_live":[]}'::jsonb, true),
    (993443, 'no-live', '["anthropic_messages"]'::jsonb, '{}'::jsonb, false);

INSERT INTO providers (id, name, platform, type, credentials)
VALUES
    (993441, 'openai-oauth-live', 'openai', 'oauth', '{"access_token":"t","upstream_protocols":["openai_responses","openai_live"]}'::jsonb),
    (993442, 'openai-oauth-live-only', 'openai', 'oauth', '{"access_token":"t","upstream_protocols":["openai_live"]}'::jsonb),
    (993443, 'openai-key', 'openai', 'apikey', '{"api_key":"k","upstream_protocols":["openai_responses"]}'::jsonb);

INSERT INTO mcp_access_tokens (user_id, name, token_hash, token_ciphertext, token_prefix, permissions, updated_at)
VALUES
    (993441, 'mixed', 'live344-one', 'sealed', 'one', '["groups.list","groups.live_capability.list"]'::jsonb, '2000-01-01'),
    (993441, 'only', 'live344-two', 'sealed', 'two', '["groups.live_capability.list"]'::jsonb, '2000-01-01'),
    (993441, 'other', 'live344-three', 'sealed', 'three', '["groups.list"]'::jsonb, '2000-01-01');

INSERT INTO mcp_oauth_grants (user_id, client_id, client_name, resource, name, permissions, updated_at)
SELECT user_id, name, name, 'https://example.invalid/mcp', name, permissions, updated_at
FROM mcp_access_tokens
WHERE user_id = 993441;
`)
	require.NoError(t, err)

	migrationSQL, err := migrations.FS.ReadFile(filename)
	require.NoError(t, err)

	for range 2 {
		_, err = tx.ExecContext(ctx, string(migrationSQL))
		require.NoError(t, err)
	}

	var allowedJSON, fallbacksJSON string
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT allowed_protocols::text, protocol_fallbacks::text FROM groups WHERE id = 993441`).Scan(&allowedJSON, &fallbacksJSON))
	require.JSONEq(t, `["openai_responses"]`, allowedJSON)
	require.JSONEq(t, `{"openai_responses":["openai_chat_completions"]}`, fallbacksJSON)

	require.NoError(t, tx.QueryRowContext(ctx, `SELECT allowed_protocols::text, protocol_fallbacks::text FROM groups WHERE id = 993442`).Scan(&allowedJSON, &fallbacksJSON))
	require.JSONEq(t, `[]`, allowedJSON)
	require.JSONEq(t, `{}`, fallbacksJSON)

	var protocols string
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT (credentials->'upstream_protocols')::text FROM providers WHERE id = 993441`).Scan(&protocols))
	require.JSONEq(t, `["openai_responses"]`, protocols)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT (credentials->'upstream_protocols')::text FROM providers WHERE id = 993442`).Scan(&protocols))
	require.JSONEq(t, `[]`, protocols)

	var outboxCount int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'group_changed' AND group_id IN (993441, 993442)`).Scan(&outboxCount))
	require.Equal(t, 2, outboxCount)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'group_changed' AND group_id = 993443`).Scan(&outboxCount))
	require.Zero(t, outboxCount)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'provider_changed' AND provider_id IN (993441, 993442)`).Scan(&outboxCount))
	require.Equal(t, 2, outboxCount)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'provider_changed' AND provider_id = 993443`).Scan(&outboxCount))
	require.Zero(t, outboxCount)

	for _, table := range []string{"mcp_access_tokens", "mcp_oauth_grants"} {
		var perms string
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT permissions::text FROM `+table+` WHERE user_id = 993441 AND name = 'mixed'`).Scan(&perms))
		require.JSONEq(t, `["groups.list"]`, perms)
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT permissions::text FROM `+table+` WHERE user_id = 993441 AND name = 'only'`).Scan(&perms))
		require.JSONEq(t, `[]`, perms)
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT permissions::text FROM `+table+` WHERE user_id = 993441 AND name = 'other'`).Scan(&perms))
		require.JSONEq(t, `["groups.list"]`, perms)
	}

	requireNoColumn(t, tx, "groups", "allow_live")
}
