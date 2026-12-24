package codec

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// provider_test.go checks storage of provider credentials that the public Record encoder
// redacts, and group relations retain compatibility members and collection
// shape. These fixtures check full round trips, empty membership arrays and
// an existing nested group record.

// TestProviderWirePreservesHistoricalFields encodes a credential-bearing
// record with empty memberships and a hydrated group. It checks stored
// secrets, null compatibility fields, restored collection shape and public
// JSON redaction.
func TestProviderWirePreservesHistoricalFields(t *testing.T) {
	value := &provider.Record{ID: 1, Credentials: map[string]any{"access_token": "fixture-only"}, Extra: map[string]any{"counter": float64(3)}, Groups: []*accessview.GroupConfig{{ID: 7, AllowedProtocols: nil}}, ProviderGroups: []provider.GroupMembership{}}
	raw, err := MarshalProviderRecord(value)
	require.NoError(t, err)
	var stored map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &stored))
	require.JSONEq(t, `{"access_token":"fixture-only"}`, string(stored["Credentials"]))
	require.Equal(t, "[]", string(stored["ProviderGroups"]))
	var groups []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(stored["Groups"], &groups))
	require.Equal(t, "null", string(groups[0]["ProviderGroups"]))
	require.Equal(t, "null", string(groups[0]["AllowedProtocols"]))
	decoded, err := UnmarshalProviderRecord(raw)
	require.NoError(t, err)
	require.Equal(t, value.Credentials, decoded.Credentials)
	require.NotNil(t, decoded.ProviderGroups)
	require.Empty(t, decoded.ProviderGroups)
	require.Equal(t, value.Groups, decoded.Groups)
	// Compare storage with the public Record encoder because execution
	// credentials need persisted cache bytes while public API JSON must redact
	// this fixture secret.
	public, err := json.Marshal(value)
	require.NoError(t, err)
	require.NotContains(t, string(public), "fixture-only")
}

// TestProviderWireReadsExistingNestedGroup decodes a fixed nested membership
// payload with an empty protocol array. It checks retained group data and the
// compatibility ProviderGroups:null member after re-encoding.
func TestProviderWireReadsExistingNestedGroup(t *testing.T) {
	raw := []byte(`{"ID":1,"Credentials":{"api_key":"fixture-only"},"Groups":null,"ProviderGroups":[{"ProviderID":1,"GroupID":7,"Provider":null,"Group":{"ID":7,"Name":"historical","ProviderGroups":null,"AllowedProtocols":[]}}]}`)
	decoded, err := UnmarshalProviderRecord(raw)
	require.NoError(t, err)
	require.Nil(t, decoded.Groups)
	require.Len(t, decoded.ProviderGroups, 1)
	require.Equal(t, "historical", decoded.ProviderGroups[0].Group.Name)
	require.NotNil(t, decoded.ProviderGroups[0].Group.AllowedProtocols)
	again, err := MarshalProviderRecord(decoded)
	require.NoError(t, err)
	var stored map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(again, &stored))
	require.Contains(t, string(stored["ProviderGroups"]), `"ProviderGroups":null`)
}

// TestProviderWireRoundTripsEffortModelMapping encodes a provider carrying
// effort_model_mapping and effort_model_mapping_strip_effort in both full and
// filtered scheduler-metadata forms. Decoding must restore identical rules for
// ResolveEffortModelMapping and StripEffortOnEffortModelMapping.
func TestProviderWireRoundTripsEffortModelMapping(t *testing.T) {
	value := &provider.Record{
		ID:       88,
		Platform: provider.PlatformAnthropic,
		Type:     provider.ProviderTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "secret-key",
			provider.EffortModelMappingCredentialKey: map[string]any{
				"claude-opus-5-5": map[string]any{
					"low":  "claude-opus-5-5-low",
					"high": "claude-opus-5-5-high",
				},
			},
			provider.EffortModelMappingStripEffortCredentialKey: true,
		},
	}

	raw, err := MarshalProviderRecord(value)
	require.NoError(t, err)
	decoded, err := UnmarshalProviderRecord(raw)
	require.NoError(t, err)
	require.Equal(t, provider.EffortModelMapping{
		"claude-opus-5-5": {"low": "claude-opus-5-5-low", "high": "claude-opus-5-5-high"},
	}, provider.ResolveEffortModelMapping(decoded))
	require.True(t, provider.StripEffortOnEffortModelMapping(decoded))

	meta := &provider.Record{
		ID:          value.ID,
		Platform:    value.Platform,
		Type:        value.Type,
		Credentials: provider.FilterSchedulerCredentials(value.Credentials),
	}
	rawMeta, err := MarshalProviderRecord(meta)
	require.NoError(t, err)
	decodedMeta, err := UnmarshalProviderRecord(rawMeta)
	require.NoError(t, err)
	require.Equal(t, provider.EffortModelMapping{
		"claude-opus-5-5": {"low": "claude-opus-5-5-low", "high": "claude-opus-5-5-high"},
	}, provider.ResolveEffortModelMapping(decodedMeta))
	require.True(t, provider.StripEffortOnEffortModelMapping(decodedMeta))
}

// TestProviderWireOmitsDisabledModelLists shares a large catalogue between
// both group representations. Toggling the source back on must restore the
// full selection without changing the caller's list or group identity.
func TestProviderWireOmitsDisabledModelLists(t *testing.T) {
	group := &accessview.GroupConfig{ID: 45, Name: "fixture"}
	for range 12154 {
		group.ModelsListConfig.Models = append(group.ModelsListConfig.Models, "disabled-fixture-model")
	}
	record := &provider.Record{
		ID:             42,
		Groups:         []*accessview.GroupConfig{group, nil},
		ProviderGroups: []provider.GroupMembership{{GroupID: group.ID, Group: group}},
	}
	raw, err := MarshalProviderRecord(record)
	require.NoError(t, err)
	require.Less(t, len(raw), 16000)
	require.NotContains(t, string(raw), "disabled-fixture-model")
	decoded, err := UnmarshalProviderRecord(raw)
	require.NoError(t, err)
	require.Nil(t, decoded.Groups[1])
	require.Equal(t, "fixture", decoded.Groups[0].Name)
	require.Equal(t, group.ID, decoded.ProviderGroups[0].GroupID)
	require.Empty(t, decoded.Groups[0].ModelsListConfig.Models)
	require.Empty(t, decoded.ProviderGroups[0].Group.ModelsListConfig.Models)
	require.Len(t, group.ModelsListConfig.Models, 12154)

	group.ModelsListConfig.Enabled = true
	enabled, err := MarshalProviderRecord(record)
	require.NoError(t, err)
	require.Less(t, len(raw)*20, len(enabled))
	t.Logf("disabled=%d, enabled=%d bytes", len(raw), len(enabled))
	restored, err := UnmarshalProviderRecord(enabled)
	require.NoError(t, err)
	require.Equal(t, group.ModelsListConfig, restored.Groups[0].ModelsListConfig)
	require.Equal(t, group.ModelsListConfig, restored.ProviderGroups[0].Group.ModelsListConfig)
}

// TestAstraSchedulerFlags keeps hosted uploads in provider metadata. The four
// group permissions must never depend on legacy provider flags after projection.
func TestAstraSchedulerFlags(t *testing.T) {
	flags := map[string]any{"openai_astra_codex_video": true, "openai_astra_video": true, "openai_astra_audio": false, "openai_astra_persistent": true, "openai_astra_codex_persistent": false}
	record := &provider.Record{ID: 4, Platform: provider.PlatformOpenAI, Type: provider.ProviderTypeAPIKey, Extra: provider.FilterSchedulerExtra(flags)}
	raw, err := MarshalProviderRecord(record)
	require.NoError(t, err)
	restored, err := UnmarshalProviderRecord(raw)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"openai_astra_video": true}, restored.Extra)
}
