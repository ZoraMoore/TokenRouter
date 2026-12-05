package provider

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// OpenAI compatibility settings must retain the difference between omitted
// workloads and an explicit empty list. These cases also cover legacy edit
// conversion, continuation booleans and rejection of a current route value
// that the legacy format tolerated.

// TestNormalizeOpenAIAPIKeyConfigurationDefaultsAndExplicitEmpty compares
// missing API-key settings with an explicit empty legacy workload list.
// Defaulted workloads and route mode are installed for omission, while an
// empty selection disables the checked workload capabilities.
func TestNormalizeOpenAIAPIKeyConfigurationDefaultsAndExplicitEmpty(t *testing.T) {
	t.Run("缺失配置写入显式默认值", func(t *testing.T) {
		provider := &Record{Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}

		require.NoError(t, NormalizeOpenAIAPIKeyConfiguration(provider))
		require.Equal(t, []string{"text_generation", "embeddings"}, provider.Credentials[OpenAIWorkloadCapabilitiesCredentialKey])
		require.Equal(t, "preserve_client_protocol", provider.Extra[ExtraKeyTextRouteMode])
		require.NotContains(t, provider.Extra, "openai_responses_probe_status")
		require.Equal(t, false, provider.Extra[ExtraKeyResponsesContinuationSupported])
	})

	t.Run("显式空能力集合保持为空", func(t *testing.T) {
		provider := &Record{
			Platform: capability.PlatformOpenAI,
			Type:     capability.ProviderTypeAPIKey,
			Credentials: map[string]any{
				LegacyOpenAICapabilitiesCredentialKey: []any{},
			},
		}

		require.NoError(t, NormalizeOpenAIAPIKeyConfiguration(provider))
		require.Equal(t, []string{}, provider.Credentials[OpenAIWorkloadCapabilitiesCredentialKey])
		require.False(t, provider.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityTextGeneration, nil))
		require.False(t, provider.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityEmbeddings, nil))
	})
}

// TestNormalizeOpenAIAPIKeyConfigurationPatchSupportsLegacyBulkPayload
// supplies legacy workload and route settings alongside an obsolete probe
// flag. Normalization writes current representations and removes legacy keys
// and the discarded probe field.
func TestNormalizeOpenAIAPIKeyConfigurationPatchSupportsLegacyBulkPayload(t *testing.T) {
	credentials := map[string]any{
		LegacyOpenAICapabilitiesCredentialKey: []any{"chat_completions", "embeddings"},
	}
	extra := map[string]any{
		LegacyOpenAIResponsesModeExtraKey: "auto",
		"openai_responses_supported":      true,
	}

	require.NoError(t, NormalizeOpenAIAPIKeyConfigurationPatch(credentials, extra))
	require.Equal(t, []string{"text_generation", "embeddings"}, credentials[OpenAIWorkloadCapabilitiesCredentialKey])
	require.Equal(t, "preserve_client_protocol", extra[ExtraKeyTextRouteMode])
	require.NotContains(t, extra, "openai_responses_probe_status")
	require.NotContains(t, credentials, LegacyOpenAICapabilitiesCredentialKey)
	require.NotContains(t, extra, LegacyOpenAIResponsesModeExtraKey)
	require.NotContains(t, extra, "openai_responses_supported")
}

// TestNormalizeOpenAIResponsesContinuationSupported supplies true, false, null
// and a string continuation value through patch normalization. Booleans remain
// unchanged, null becomes false, and the string is rejected with the
// continuation validation error.
func TestNormalizeOpenAIResponsesContinuationSupported(t *testing.T) {
	t.Run("explicit values are preserved", func(t *testing.T) {
		extra := map[string]any{
			ExtraKeyResponsesContinuationSupported: true,
		}
		require.NoError(t, NormalizeOpenAIAPIKeyConfigurationPatch(nil, extra))
		require.Equal(t, true, extra[ExtraKeyResponsesContinuationSupported])

		extra[ExtraKeyResponsesContinuationSupported] = false
		require.NoError(t, NormalizeOpenAIAPIKeyConfigurationPatch(nil, extra))
		require.Equal(t, false, extra[ExtraKeyResponsesContinuationSupported])
	})

	t.Run("null becomes false", func(t *testing.T) {
		extra := map[string]any{
			ExtraKeyResponsesContinuationSupported: nil,
		}
		require.NoError(t, NormalizeOpenAIAPIKeyConfigurationPatch(nil, extra))
		require.Equal(t, false, extra[ExtraKeyResponsesContinuationSupported])
	})

	t.Run("invalid type is rejected", func(t *testing.T) {
		extra := map[string]any{
			ExtraKeyResponsesContinuationSupported: "true",
		}
		err := NormalizeOpenAIAPIKeyConfigurationPatch(nil, extra)
		require.Error(t, err)
		require.Contains(t, err.Error(), "OPENAI_RESPONSES_CONTINUATION_INVALID")
	})
}

// TestNormalizeOpenAITextRouteModeRejectsInvalidNewValue supplies the legacy
// auto spelling under the current route key. Patch normalization returns an
// error, protecting exact current-field validation rather than legacy
// tolerance.
func TestNormalizeOpenAITextRouteModeRejectsInvalidNewValue(t *testing.T) {
	extra := map[string]any{ExtraKeyTextRouteMode: "auto"}

	err := NormalizeOpenAIAPIKeyConfigurationPatch(nil, extra)

	require.Error(t, err)
}

// TestOpenAIResponseTierBilling 检查渠道资格、历史配置以及新写入的字段类型。
func TestOpenAIResponseTierBilling(t *testing.T) {
	const key = "openai_response_tier_billing_enabled"
	for _, tc := range []struct {
		name         string
		platform     string
		providerType string
		extra        map[string]any
		want         bool
	}{
		{"旧账号", PlatformOpenAI, ProviderTypeAPIKey, nil, false},
		{"开启", PlatformOpenAI, ProviderTypeAPIKey, map[string]any{key: true}, true},
		{"关闭", PlatformOpenAI, ProviderTypeAPIKey, map[string]any{key: false}, false},
		{"无效历史值", PlatformOpenAI, ProviderTypeAPIKey, map[string]any{key: "true"}, false},
		{"OAuth", PlatformOpenAI, ProviderTypeOAuth, map[string]any{key: true}, true},
		{"其他平台", PlatformAnthropic, ProviderTypeAPIKey, map[string]any{key: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := &Record{Platform: tc.platform, Type: tc.providerType, Extra: tc.extra}
			require.Equal(t, tc.want, record.OpenAIResponseTierBillingEnabled())
		})
	}

	for _, invalid := range []any{"true", nil, 1} {
		extra := map[string]any{key: invalid}
		require.True(t, HasOpenAIConfigurationPatch(nil, extra))
		require.Error(t, NormalizeOpenAIAPIKeyConfigurationPatch(nil, extra))
		for _, kind := range []string{ProviderTypeAPIKey, ProviderTypeOAuth} {
			require.Error(t, NormalizeOpenAIAPIKeyConfiguration(&Record{Platform: PlatformOpenAI, Type: kind, Extra: extra}))
		}
	}
}

// TestOpenAIIgnoreEncryptedHistoryConfiguration checks strict boolean handling
// on both complete API Key configuration and settings patches. Omission preserves the default.
func TestOpenAIIgnoreEncryptedHistoryConfiguration(t *testing.T) {
	for _, value := range []any{true, false, "true", 1, nil} {
		extra := map[string]any{OpenAIIgnoreEncryptedHistoryKey: value}
		record := &Record{Platform: PlatformOpenAI, Type: ProviderTypeAPIKey, Extra: extra}
		require.True(t, HasOpenAIConfigurationPatch(nil, extra))
		_, valid := value.(bool)
		for _, err := range []error{
			NormalizeOpenAIAPIKeyConfiguration(record),
			NormalizeOpenAIAPIKeyConfigurationPatch(nil, extra),
		} {
			if valid {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "must be a boolean")
			}
		}
	}
	require.NoError(t, NormalizeOpenAIAPIKeyConfigurationPatch(nil, nil))
}
