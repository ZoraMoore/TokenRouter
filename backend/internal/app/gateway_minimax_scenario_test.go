package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// gateway_minimax_scenario_test.go exercises both MiniMax account modes on the local
// protocol laboratory. Each enabled native protocol must select the target
// supplied by the provider, preserve the model, and record the correct usage.

// TestMiniMaxNativeHTTP compares native Chat, Messages and Responses for
// pay-as-you-go and M Plan providers. Each exchange must finish on a local
// upstream and produce one metered row on the selected provider.
func TestMiniMaxNativeHTTP(t *testing.T) {
	const model = "MiniMax-M3.1-Flash"
	for _, mode := range []string{"payg", "coding"} {
		for _, tc := range []struct {
			route string              // client request target
			proto protocol.ProtocolID // native endpoint selection
			body  string              // model request fixture
			reply string              // valid provider response
		}{
			{"/v1/chat/completions", protocol.ProtocolOpenAIChatCompletions, `{"model":"MiniMax-M3.1-Flash","messages":[{"role":"user","content":"hello"}]}`, `{"id":"chatcmpl-fixture","object":"chat.completion","model":"MiniMax-M3.1-Flash","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`},
			{"/v1/messages", protocol.ProtocolAnthropicMessages, `{"model":"MiniMax-M3.1-Flash","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`, `{"id":"msg_fixture","type":"message","model":"MiniMax-M3.1-Flash","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":4,"output_tokens":3}}`},
			{"/v1/responses", protocol.ProtocolOpenAIResponses, `{"model":"MiniMax-M3.1-Flash","input":"hello"}`, `{"id":"resp_fixture","object":"response","model":"MiniMax-M3.1-Flash","status":"completed","output":[{"id":"msg_fixture","type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":4,"output_tokens":3,"total_tokens":7}}`},
		} {
			t.Run(mode+"_"+string(tc.proto), func(t *testing.T) {
				var calls atomic.Int32
				local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					payload, err := io.ReadAll(r.Body)
					if err != nil || gjson.GetBytes(payload, "model").String() != model || !strings.HasSuffix(r.URL.Path, tc.route) {
						t.Errorf("unexpected MiniMax route or model at %s", r.URL.Path)
					}
					if r.Header.Get("Authorization") == "" && r.Header.Get("X-Api-Key") == "" {
						t.Error("missing MiniMax upstream authorization")
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, tc.reply)
				}))
				defer local.Close()
				protocols := []protocol.ProtocolID{tc.proto}
				lab := newProtocolLabRouter(t, labOptions{
					AllowedProtocols: protocols,
					HostOverrides:    map[string]string{"api.minimaxi.com": local.URL, "api.minimax.io": local.URL},
					Providers:        []labProvider{{ID: 711, Platform: capability.PlatformMinimax, Type: capability.ProviderTypeAPIKey, Model: model, BaseURL: local.URL, EnabledProtocols: protocols, Credentials: map[string]any{"provider_mode": mode}}},
				})
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.route, strings.NewReader(tc.body))
				req.Header.Set("Authorization", "Bearer "+lab.APIKey)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Anthropic-Version", "2023-06-01")
				rec := httptest.NewRecorder()
				lab.ServeHTTP(rec, req)
				require.EqualValues(t, 1, calls.Load(), "gateway status %d", rec.Code)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Contains(t, rec.Body.String(), "hello")
				logs := lab.UsageLogs()
				require.Len(t, logs, 1)
				require.EqualValues(t, 711, logs[0].ProviderID)
				require.EqualValues(t, 4, logs[0].InputTokens)
				require.EqualValues(t, 3, logs[0].OutputTokens)
			})
		}
	}
}
