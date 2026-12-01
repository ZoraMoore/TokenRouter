package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestMigration337PreservesPricingConfigFreeOpenAIFast inspects the fork
// migration for the stored Fast funding flag. The migration supplies a default
// when the column is absent and leaves existing values in place.
func TestMigration337PreservesPricingConfigFreeOpenAIFast(t *testing.T) {
	content, err := FS.ReadFile("337_preserve_pricing_config_free_openai_fast.sql")
	require.NoError(t, err)

	sql := string(content)
	require.Contains(t, sql, "ALTER TABLE pricing_configs")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS free_openai_fast BOOLEAN NOT NULL DEFAULT FALSE")
	require.NotContains(t, sql, "DROP COLUMN")
}
