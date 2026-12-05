//go:build integration

package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
)

// TestListMarketplaceGroups reads enabled model lists and routing policy from
// active groups. It retains exclusive groups for later authorization while
// excluding inactive and deleted records and omitting disabled historical lists.
func TestListMarketplaceGroups(t *testing.T) {
	db := postgrescontainer.New(t)
	// Disable migration-seeded groups inside this isolated fixture so ordering
	// and membership assertions cover only the records created below.
	_, err := db.ExecContext(t.Context(), `UPDATE groups SET status = 'inactive'`)
	require.NoError(t, err)
	disabledList := `{"enabled":false,"models":["` + strings.Repeat("x", 400000) + `"]}`
	_, err = db.Exec(`
		INSERT INTO groups(name, sort_order, models_list_config, routing_policy, is_exclusive, status, deleted_at)
		VALUES ('disabled-list', 2, $1::jsonb, '{}', false, 'active', NULL),
		       ('enabled-list', 1, '{"enabled":true,"models":["b","a"]}',
		        '{"enabled":true,"model_mapping":{"b":"target"}}', false, 'active', NULL),
		       ('exclusive', 3, '{}', '{}', true, 'active', NULL),
		       ('inactive', 4, '{}', '{}', false, 'inactive', NULL),
		       ('deleted', 5, '{}', '{}', false, 'active', now())
	`, disabledList)
	require.NoError(t, err)
	store := NewGroupStore(nil, db, GroupStoreOptions{})
	items, err := store.ListMarketplaceGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 3)
	require.Equal(t, "enabled-list", items[0].Name)
	require.Equal(t, []string{"b", "a"}, items[0].ModelsListConfig.Models)
	require.Equal(t, "target", routing.BuildGroupPolicyView(&items[0]).ResolveModel("b"))
	require.Equal(t, "disabled-list", items[1].Name)
	require.Empty(t, items[1].ModelsListConfig.Models)
	require.Equal(t, "exclusive", items[2].Name)
	require.True(t, items[2].IsExclusive)
}
