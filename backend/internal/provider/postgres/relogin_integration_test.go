//go:build integration

package postgres

import (
	"fmt"
	"testing"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/ent"
	_ "github.com/TokenFlux/TokenRouter/ent/runtime"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
)

// TestReloginStoreRestoresWorkspaceSettings uses a dedicated migrated database
// containing twelve memberships for one email. It verifies restoration of the
// selected provider's groups, concurrency, priority, and proxy, protects another
// workspace, and rejects a stale identity after the selected user changes.
func TestReloginStoreRestoresWorkspaceSettings(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	client := ent.NewClient(ent.Driver(sql.OpenDB(dialect.Postgres, db)))
	store := NewProviderStore(client, db, ProviderStoreOptions{
		Proxy: func(p *ent.Proxy) *egress.Proxy { return &egress.Proxy{ID: p.ID} },
		Group: func(g *ent.Group) *accessview.GroupConfig { return &accessview.GroupConfig{ID: g.ID} },
	})
	proxy, err := client.Proxy.Create().SetName("fixture-proxy").SetProtocol("http").SetHost("127.0.0.1").SetPort(8081).Save(ctx)
	require.NoError(t, err)
	first, err := client.Group.Create().SetName("fixture-group-a").SetRateMultiplier(1).Save(ctx)
	require.NoError(t, err)
	second, err := client.Group.Create().SetName("fixture-group-b").SetRateMultiplier(1).Save(ctx)
	require.NoError(t, err)
	var selectedID, otherID int64
	for i := 1; i <= 12; i++ {
		record, err := client.Provider.Create().SetName(fmt.Sprintf("workspace %d", i)).SetPlatform("openai").SetType("oauth").
			SetConcurrency(2).SetPriority(10).SetCredentials(map[string]any{
			"email": "acct@example.org", "chatgpt_account_id": fmt.Sprintf("00000000-0000-4000-8000-%012d", i), "chatgpt_user_id": "user-a",
		}).Save(ctx)
		require.NoError(t, err)
		if i == 7 {
			selectedID = record.ID
		} else if i == 8 {
			otherID = record.ID
		}
	}
	matches, err := store.FindReloginProviders(ctx, "acct@example.org")
	require.NoError(t, err)
	require.Len(t, matches, 12)
	selected, err := store.GetByID(ctx, selectedID)
	require.NoError(t, err)
	other, err := store.GetByID(ctx, otherID)
	require.NoError(t, err)
	expected := provider.ReloginSettings{Concurrency: selected.Concurrency, Priority: selected.Priority, Schedulable: selected.Schedulable,
		AutoPauseOnExpired: selected.AutoPauseOnExpired, ProxyCaptured: true}
	desired := expected
	desired.GroupIDs = []int64{first.ID, second.ID}
	desired.Concurrency = 8
	desired.Priority = 1
	desired.ProxyID = &proxy.ID

	updated, err := store.RestoreReloginSettings(ctx, selectedID, "acct@example.org", provider.RefreshCredentialIdentity(selected), expected, desired)

	require.NoError(t, err)
	require.True(t, updated)
	selected, err = store.GetByID(ctx, selectedID)
	require.NoError(t, err)
	require.True(t, desired.Matches(selected))
	require.Equal(t, &proxy.ID, selected.ProxyID)
	unchanged, err := store.GetByID(ctx, otherID)
	require.NoError(t, err)
	require.Equal(t, other.Concurrency, unchanged.Concurrency)
	require.Equal(t, other.Priority, unchanged.Priority)
	require.Equal(t, other.ProxyID, unchanged.ProxyID)
	require.Equal(t, other.GroupIDs, unchanged.GroupIDs)
	require.Equal(t, other.Credentials, unchanged.Credentials)

	expected = desired
	desired.ProxyID = nil
	updated, err = store.RestoreReloginSettings(ctx, selectedID, "acct@example.org", provider.RefreshCredentialIdentity(selected), expected, desired)
	require.NoError(t, err)
	require.True(t, updated)
	selected, err = store.GetByID(ctx, selectedID)
	require.NoError(t, err)
	require.Nil(t, selected.ProxyID)
	expected = desired
	desired.ProxyCaptured = false
	desired.Priority = 2
	_, err = client.Provider.UpdateOneID(selectedID).SetProxyID(proxy.ID).Save(ctx)
	require.NoError(t, err)
	selected, err = store.GetByID(ctx, selectedID)
	require.NoError(t, err)
	expected.ProxyCaptured = false
	updated, err = store.RestoreReloginSettings(ctx, selectedID, "acct@example.org", provider.RefreshCredentialIdentity(selected), expected, desired)
	require.NoError(t, err)
	require.True(t, updated)
	selected, err = store.GetByID(ctx, selectedID)
	require.NoError(t, err)
	require.Equal(t, &proxy.ID, selected.ProxyID)

	observedVersion := provider.RefreshCredentialIdentity(selected)
	credentials := provider.CloneRecord(selected).Credentials
	credentials["chatgpt_user_id"] = "user-b"
	_, err = client.Provider.UpdateOneID(selectedID).SetCredentials(credentials).Save(ctx)
	require.NoError(t, err)
	expected = desired
	desired.Priority = 3
	updated, err = store.RestoreReloginSettings(ctx, selectedID, "acct@example.org", observedVersion, expected, desired)
	require.NoError(t, err)
	require.False(t, updated)
	selected, err = store.GetByID(ctx, selectedID)
	require.NoError(t, err)
	require.Equal(t, 2, selected.Priority)
}
