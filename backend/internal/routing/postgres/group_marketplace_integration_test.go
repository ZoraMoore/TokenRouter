//go:build integration

package postgres

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
)

// TestListMarketplaceGroups checks model lists on active groups in display order.
// Exclusive groups must retain their access marker for the marketplace filter.
// Inactive and deleted groups must never reach that filter.
func TestListMarketplaceGroups(t *testing.T) {
	db := postgrescontainer.New(t)
	disabledList := `{"enabled":false,"models":["` + strings.Repeat("x", 400000) + `"]}`
	_, err := db.Exec(`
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
	// The migrated database already has a default group. Limit the ordering
	// assertion to the five seeded rows without dropping any of the excluded cases.
	items = slices.DeleteFunc(items, func(item routing.Group) bool {
		return !slices.Contains([]string{"enabled-list", "disabled-list", "exclusive", "inactive", "deleted"}, item.Name)
	})
	require.Len(t, items, 3)
	require.Equal(t, "exclusive", items[2].Name)
	require.True(t, items[2].IsExclusive)
	require.Equal(t, "enabled-list", items[0].Name)
	require.Equal(t, []string{"b", "a"}, items[0].ModelsListConfig.Models)
	require.Equal(t, "target", routing.BuildGroupPolicyView(&items[0]).ResolveModel("b"))
	require.Equal(t, "disabled-list", items[1].Name)
	require.Empty(t, items[1].ModelsListConfig.Models)
}
