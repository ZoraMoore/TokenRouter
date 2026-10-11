package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

func TestOpenAIProviderTestFallsBackWhenPreferredModelRejected(t *testing.T) {
	for _, protocol := range []provider.TextProtocol{provider.TextProtocolResponses, provider.TextProtocolChatCompletions} {
		t.Run(string(protocol), func(t *testing.T) {
			transport := &codexInviteResetHTTPUpstreamStub{responses: []*http.Response{
				codexInviteResetJSONStatusResponse(400, `{"error":{"message":"The 'gpt-6.1-sol' model is not supported when using Codex with a ChatGPT account."}}`),
				codexInviteResetJSONStatusResponse(400, `{"error":{"code":"model_not_found","message":"fallback unavailable"}}`),
			}}
			executor := &OpenAIProviderTest{
				Transport:    transport,
				ValidateURL:  func(raw string) (string, error) { return raw, nil },
				ApplyRouting: func(*TestRun, *provider.Record, *http.Request, bool) {},
				ResolveTLS:   func(*TestRun, *provider.Record) *tlsfingerprint.Profile { return nil },
			}
			value := &provider.Record{ID: 1, Platform: provider.PlatformOpenAI, Type: provider.ProviderTypeAPIKey, Credentials: map[string]any{"api_key": "fixture", "model_whitelist": []string{"gpt-6.1-sol", "gpt-6-astra"}}}
			run := NewTestRun(context.Background(), nil, &geminiTestSinkFixture{})
			defer run.Cancel()
			run.RequestedProtocol = protocol
			require.Error(t, executor.Execute(run, value, "gpt-6.1-sol", provider.DefaultProviderTestPrompt(), "default", "text"))
			require.Len(t, transport.bodies, 2)
			var first, second map[string]any
			require.NoError(t, json.Unmarshal([]byte(transport.bodies[0]), &first))
			require.NoError(t, json.Unmarshal([]byte(transport.bodies[1]), &second))
			require.Equal(t, "gpt-6.1-sol", first["model"])
			require.Equal(t, "gpt-6-astra", second["model"])
			require.True(t, run.ModelFallbackTried)
		})
	}
}

func TestOpenAITestModelUnavailableRejectsUnrelatedErrors(t *testing.T) {
	for _, status := range []int{401, 403, 429, 503} {
		require.False(t, openAITestModelUnavailable(status, []byte(`{"error":{"code":"model_not_found"}}`)))
	}
	require.False(t, openAITestModelUnavailable(400, []byte(`{"error":{"message":"invalid tool schema"}}`)))
	require.False(t, openAITestModelUnavailable(404, []byte(`not found`)))
}
