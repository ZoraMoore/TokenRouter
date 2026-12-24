package requeststate

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestPersistentPolicy checks public and Codex choices before fixed effort mapping.
// Rejections preserve original bytes and downgrades retain unrelated experiment and tool data.
func TestPersistentPolicy(t *testing.T) {
	body := []byte(`{"model":"gpt-6.3-astra","reasoning":{"experimental":{"persistent":{"deadline":"24h"},"other":1},"summary":"auto"},"tools":[{"type":"clock"}]}`)
	opt := PersistentPolicy{Allowed: true, Model: "gpt-6.3-astra"}
	out, mode, err := opt.Apply(body)
	require.NoError(t, err)
	require.True(t, mode)
	require.Equal(t, body, out)
	opt.Max = "max"
	out, mode, err = opt.Apply(body)
	require.NoError(t, err)
	require.True(t, mode)
	require.JSONEq(t, `{"model":"gpt-6.3-astra","reasoning":{"effort":"max","experimental":{"other":1},"summary":"auto"},"tools":[{"type":"clock"}]}`, string(out))
	opt.Action = "deny"
	out, _, err = opt.Apply(body)
	require.Error(t, err)
	require.Equal(t, body, out)
	opt.Max = ""
	for _, bad := range []string{
		`{"reasoning":{"experimental":{"persistent":{"deadline":"24h"}}}}`,
		`{"tools":[{"type":"clock"}],"reasoning":{"experimental":{"persistent":{"deadline":"1h"}}}}`,
		`{"tools":[{"type":"clock"}],"reasoning":{"effort":"low","experimental":{"persistent":{"deadline":"24h"}}}}`,
		`{"reasoning":{"effort":"persistent"}}`,
	} {
		_, _, err = opt.Apply([]byte(bad))
		require.Error(t, err)
	}
	disabled := []byte(`{"reasoning":{"effort":"disabled"}}`)
	_, mode, err = opt.Apply(disabled)
	require.NoError(t, err)
	require.False(t, mode)
	opt.Codex = true
	_, _, err = opt.Apply(disabled)
	require.Error(t, err)
	opt.CodexAllowed = true
	opt.Allowed = false
	_, _, err = opt.Apply(body)
	require.Error(t, err)
	_, mode, err = opt.Apply(disabled)
	require.NoError(t, err)
	require.True(t, mode)
	opt.Model += "-fake"
	_, mode, err = opt.Apply(disabled)
	require.NoError(t, err)
	require.False(t, mode)
	_, _, err = opt.Apply(body)
	require.Error(t, err)
}

// TestPersistentUpdates checks a switch inside replayed input. Only the last
// accepted setting determines usage while every active setting respects the ceiling.
func TestPersistentUpdates(t *testing.T) {
	p := PersistentPolicy{Model: "gpt-6.3-astra", Allowed: true, Max: "max"}
	b := []byte(`{"tools":[{"type":"clock"}],"input":[{"type":"configuration_update","reasoning":{"experimental":{"persistent":{"deadline":"24h"}}}},{"type":"configuration_update","reasoning":{"effort":"low"}}]}`)
	require.True(t, gjson.ValidBytes(b))
	out, mode, err := p.Apply(b)
	require.NoError(t, err)
	require.False(t, mode)
	require.Equal(t, "max", gjson.GetBytes(out, "input.0.reasoning.effort").String())
	require.Equal(t, "low", *CanonicalRequestedReasoningEffort(b))
}
