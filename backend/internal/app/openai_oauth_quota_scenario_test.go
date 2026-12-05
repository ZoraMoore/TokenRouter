package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// openai_oauth_quota_scenario_test.go exercises provider health, HTTP text
// selection, stream output and completion through the assembled gateway.
// It covers openai_response_health.go, responses.go, and messages.go with
// synthetic OAuth records and loopback upstream responses.

// These route fixtures exercise native Responses and both compatible text protocols through the application router.
var quotaLabRoutes = []struct {
	name string // registered route case
	path string // downstream request path
	body string // downstream request document
}{
	{"responses", "/v1/responses", `{"model":"gpt-5","input":"hello"}`},
	{"chat", "/v1/chat/completions", `{"model":"gpt-5","messages":[{"role":"user","content":"hello"}]}`},
	{"messages", "/v1/messages", `{"model":"gpt-5","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`},
}

// openAIQuotaLab holds a gateway and records separate failed and spare exchanges.
type openAIQuotaLab struct {
	router       *protocolLabRouter // assembled gateway under test
	primaryID    int64              // first upstream account identifier
	spareID      int64              // backup upstream account identifier
	primaryCalls atomic.Int32       // HTTP dispatches to the quota account
	spareCalls   atomic.Int32       // HTTP dispatches to the replacement
}

// TestOpenAIOAuthQuotaFailoverHTTP serves quota failure from the first OAuth
// provider for each client protocol. The response must come from the spare,
// and only the spare may appear in completed usage for the request.
func TestOpenAIOAuthQuotaFailoverHTTP(t *testing.T) {
	for _, tc := range quotaLabRoutes {
		t.Run(tc.name, func(t *testing.T) {
			resetAt := time.Now().Add(time.Hour).Truncate(time.Second)
			lab := newOpenAIQuotaLab(t, labOptions{}, func(w http.ResponseWriter, _ *http.Request) {
				writeQuotaLab429(w, "usage_limit_reached", resetAt, "60")
			}, nil)
			rec := lab.request(t.Context(), tc.path, tc.body)
			lab.requireSuccess(t, rec, resetAt)
		})
	}
}

// TestOpenAIOAuthQuotaFailoverSSE supplies bare and nested quota errors over
// successful upstream HTTP transport. Heartbeat-only commitment keeps replay
// available, and buffered Chat or Messages keeps the original reset evidence.
func TestOpenAIOAuthQuotaFailoverSSE(t *testing.T) {
	for _, route := range quotaLabRoutes {
		for _, tc := range []struct {
			name      string // error frame and downstream output mode
			event     string // upstream event type
			stream    bool   // downstream SSE requested
			heartbeat bool   // commit a gateway heartbeat while waiting
		}{
			{"bare", "error", true, false},
			{"nested_after_heartbeat", "response.failed", true, true},
			{"buffered_bare", "error", false, false},
			{"buffered_nested", "response.failed", false, false},
		} {
			t.Run(route.name+"/"+tc.name, func(t *testing.T) {
				resetAt := time.Now().Add(time.Hour).Truncate(time.Second)
				options := labOptions{}
				if tc.heartbeat {
					options.KeepaliveInterval = 10 * time.Millisecond
				}
				lab := newOpenAIQuotaLab(t, options, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					if tc.heartbeat {
						// Give the gateway several heartbeat intervals with only upstream headers.
						_ = http.NewResponseController(w).Flush()
						timer := time.NewTimer(120 * time.Millisecond)
						defer timer.Stop()
						select {
						case <-timer.C:
						case <-r.Context().Done():
							return
						}
					}
					_, _ = io.WriteString(w, quotaLabSSE(tc.event, resetAt, false))
				}, nil)
				body := quotaLabStreamRequest(route.body, tc.stream)
				rec := lab.request(t.Context(), route.path, body)
				lab.requireSuccess(t, rec, resetAt)
				require.NotContains(t, rec.Body.String(), "Quota exhausted")
				if tc.heartbeat {
					if route.name == "messages" {
						require.Contains(t, rec.Body.String(), "event: ping")
					} else {
						require.Contains(t, rec.Body.String(), ": keepalive")
					}
				}
			})
		}
	}
}

// TestOpenAIOAuthQuotaFailureDoesNotReplayPartialUsage sends a failed terminal
// with consumed tokens, with and without an earlier text delta. The first
// account retains those tokens and the second account must never execute.
func TestOpenAIOAuthQuotaFailureDoesNotReplayPartialUsage(t *testing.T) {
	for _, tc := range []struct {
		route       int  // test route index
		passthrough bool // enable OAuth Responses passthrough
	}{{0, false}, {1, false}, {2, false}, {0, true}} {
		route := quotaLabRoutes[tc.route]
		for _, started := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/started=%t/passthrough=%t", route.name, started, tc.passthrough), func(t *testing.T) {
				resetAt := time.Now().Add(time.Hour).Truncate(time.Second)
				options := labOptions{}
				if tc.passthrough {
					options.Providers = []labProvider{quotaLabProvider(11, 0, ""), quotaLabProvider(12, 1, "")}
					options.Providers[0].Extra = map[string]any{"openai_passthrough": true}
				}
				lab := newOpenAIQuotaLab(t, options, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					if started {
						preamble, _, _ := strings.Cut(buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, "gpt-5", "quota_primary", "primary fragment"), "event: response.output_text.done")
						_, _ = io.WriteString(w, preamble)
						_ = http.NewResponseController(w).Flush()
					}
					_, _ = io.WriteString(w, quotaLabSSE("response.failed", resetAt, true))
				}, nil)
				body := quotaLabStreamRequest(route.body, started)
				rec := lab.request(t.Context(), route.path, body)
				require.EqualValues(t, 1, lab.primaryCalls.Load())
				require.Zero(t, lab.spareCalls.Load())
				if started {
					require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
					require.Contains(t, rec.Body.String(), "primary fragment")
				} else {
					require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
				}
				require.Eventually(t, func() bool { return len(lab.router.UsageLogs()) == 1 }, time.Second, time.Millisecond)
				require.EqualValues(t, 11, lab.router.UsageLogs()[0].ProviderID)
				lab.requireCooldown(t, resetAt)
			})
		}
	}
}

// quotaLabStreamRequest adds stream intent to a fixed fixture JSON document.
func quotaLabStreamRequest(body string, stream bool) string {
	return fmt.Sprintf("%s,\"stream\":%t}", strings.TrimSuffix(body, "}"), stream)
}

// TestOpenAIOAuthQuotaFailoverRetainsFirst429 verifies eligible selection can
// fail without replacing the upstream error. It exercises API Key and same
// account aliases, a second exhausted account, and nonquota 429s.
func TestOpenAIOAuthQuotaFailoverRetainsFirst429(t *testing.T) {
	for _, tc := range []struct {
		name       string // backup or failure condition
		spareType  string // optional non-OAuth replacement type
		sameOwner  bool   // spare shares the original ChatGPT account
		ordinary   bool   // primary error uses ordinary rate-limit type
		spareCalls int32  // expected backup dispatch count
	}{
		{name: "alias", sameOwner: true},
		{name: "api_key", spareType: "apikey"},
		{name: "ordinary_429", ordinary: true},
		{name: "spare_also_exhausted", spareCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reset := time.Now().Add(time.Hour).Truncate(time.Second)
			lab := newOpenAIQuotaLab(t, labOptions{}, func(w http.ResponseWriter, _ *http.Request) {
				kind := "usage_limit_reached"
				if tc.ordinary {
					kind = "rate_limit_exceeded"
				}
				writeQuotaLab429(w, kind, reset, "61")
			}, func(w http.ResponseWriter, _ *http.Request) {
				writeQuotaLab429(w, "usage_limit_reached", reset, "62")
			})
			if tc.sameOwner || tc.spareType != "" {
				lab.router.providers.mu.Lock()
				spare := &lab.router.providers.values[1].Record
				if tc.sameOwner {
					spare.Credentials["chatgpt_account_id"] = "quota-11"
				}
				if tc.spareType != "" {
					spare.Type = tc.spareType
				}
				lab.router.providers.mu.Unlock()
			}
			rec := lab.request(t.Context(), quotaLabRoutes[0].path, quotaLabRoutes[0].body)
			require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
			require.Equal(t, "61", rec.Header().Get("Retry-After"))
			require.EqualValues(t, 1, lab.primaryCalls.Load())
			require.Equal(t, tc.spareCalls, lab.spareCalls.Load())
			require.Empty(t, lab.router.UsageLogs())
		})
	}
}

// TestOpenAIOAuthQuotaFailureAfterOnlyHeartbeat returns one stream terminal
// when no independent account is available. The HTTP status stays committed
// after the gateway heartbeat, and no spare sees the request.
func TestOpenAIOAuthQuotaFailureAfterOnlyHeartbeat(t *testing.T) {
	route := quotaLabRoutes[0]
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	options := labOptions{
		KeepaliveInterval: 10 * time.Millisecond,
		Providers:         []labProvider{quotaLabProvider(11, 0, ""), quotaLabProvider(12, 1, "")},
	}
	options.Providers[1].Credentials["chatgpt_account_id"] = "quota-11"
	lab := newOpenAIQuotaLab(t, options, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		// Wait more than one downstream heartbeat interval before sending
		// failure, so exhausting selection must use the existing SSE response.
		time.Sleep(120 * time.Millisecond)
		_, _ = io.WriteString(w, quotaLabSSE("error", reset, false))
	}, nil)
	rec := lab.request(t.Context(), route.path, quotaLabStreamRequest(route.body, true))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), ": keepalive")
	require.Contains(t, rec.Body.String(), `"code":"rate_limit_exceeded"`)
	require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.failed"`))
	require.EqualValues(t, 1, lab.primaryCalls.Load())
	require.Zero(t, lab.spareCalls.Load())
}

// newOpenAIQuotaLab assembles two OpenAI accounts and loopback HTTP responses.
// A nil spare handler returns successful permitted model output. Options may
// supply shared capacity or other gateway fixture settings.
func newOpenAIQuotaLab(t *testing.T, options labOptions, primaryHandler, spareHandler http.HandlerFunc) *openAIQuotaLab {
	t.Helper()
	lab := &openAIQuotaLab{}
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lab.primaryCalls.Add(1)
		primaryHandler(w, r)
	}))
	t.Cleanup(primary.Close)
	if spareHandler == nil {
		spareHandler = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, "gpt-5", "quota_spare", "spare completed"))
		}
	}
	spare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lab.spareCalls.Add(1)
		spareHandler(w, r)
	}))
	t.Cleanup(spare.Close)
	if options.Providers == nil {
		options.Providers = []labProvider{quotaLabProvider(11, 0, primary.URL), quotaLabProvider(12, 1, spare.URL)}
	} else {
		require.Len(t, options.Providers, 2)
		options.Providers = append([]labProvider(nil), options.Providers...)
		options.Providers[0].BaseURL = primary.URL
		options.Providers[1].BaseURL = spare.URL
	}
	lab.primaryID, lab.spareID = options.Providers[0].ID, options.Providers[1].ID
	lab.router = newProtocolLabRouter(t, options)
	return lab
}

// quotaLabProvider gives each synthetic OAuth record a distinct credential and account.
func quotaLabProvider(id int64, priority int, url string) labProvider {
	return labProvider{
		ID: id, Platform: "openai", Type: "oauth", Model: "gpt-5", BaseURL: url, Priority: priority, Concurrency: 1,
		Credentials: map[string]any{"chatgpt_account_id": fmt.Sprintf("quota-%d", id), "access_token": fmt.Sprintf("lab-quota-token-%d", id)},
	}
}

// request sends one authenticated downstream request using the supplied lifetime.
func (lab *openAIQuotaLab) request(ctx context.Context, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+lab.router.APIKey)
	req.Header.Set("x-api-key", lab.router.APIKey)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	lab.router.ServeHTTP(rec, req)
	return rec
}

// requireSuccess verifies one exchange per account and a single settlement for
// the spare, with the original account's cooldown visible to later requests.
func (lab *openAIQuotaLab) requireSuccess(t *testing.T, rec *httptest.ResponseRecorder, reset time.Time) {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, "A=%d B=%d: %s", lab.primaryCalls.Load(), lab.spareCalls.Load(), rec.Body.String())
	require.Contains(t, rec.Body.String(), "spare completed")
	require.Empty(t, rec.Header().Get("Retry-After"))
	require.EqualValues(t, 1, lab.primaryCalls.Load())
	require.EqualValues(t, 1, lab.spareCalls.Load())
	lab.requireCooldown(t, reset)
	require.Eventually(t, func() bool { return len(lab.router.UsageLogs()) == 1 }, time.Second, time.Millisecond)
	row := lab.router.UsageLogs()[0]
	require.EqualValues(t, lab.spareID, row.ProviderID)
	lab.router.settlements.mu.Lock()
	defer lab.router.settlements.mu.Unlock()
	require.Len(t, lab.router.settlements.commands, 1)
	require.Equal(t, "client:"+row.RequestID, lab.router.settlements.commands[0].RequestID)
}

// requireCooldown reads the failed account and its schedule state after forwarding.
func (lab *openAIQuotaLab) requireCooldown(t *testing.T, reset time.Time) {
	t.Helper()
	account, err := lab.router.providers.GetByID(t.Context(), lab.primaryID)
	require.NoError(t, err)
	require.True(t, account.Record.Schedulable)
	require.NotNil(t, account.Record.RateLimitResetAt)
	require.True(t, reset.Equal(*account.Record.RateLimitResetAt), "wanted %v, have %v", reset, account.Record.RateLimitResetAt)
}

// writeQuotaLab429 returns a structured quota or throttle response with known timing.
func writeQuotaLab429(w http.ResponseWriter, kind string, reset time.Time, retryAfter string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", retryAfter)
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = fmt.Fprintf(w, `{"error":{"type":%q,"message":"Quota exhausted","resets_at":%d}}`, kind, reset.Unix())
}

// quotaLabSSE builds bare and nested quota errors with optional consumed usage.
func quotaLabSSE(event string, reset time.Time, partial bool) string {
	errorObject := fmt.Sprintf(`{"code":"usage_limit_reached","message":"Quota exhausted","resets_at":%d}`, reset.Unix())
	if event == "error" {
		return fmt.Sprintf("event: error\ndata: {\"type\":\"error\",\"error\":%s}\n\n", errorObject)
	}
	usage := ""
	if partial {
		usage = `,"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}`
	}
	return fmt.Sprintf("event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_quota_primary\",\"model\":\"gpt-5\",\"status\":\"failed\",\"error\":%s%s}}\n\n", errorObject, usage)
}
