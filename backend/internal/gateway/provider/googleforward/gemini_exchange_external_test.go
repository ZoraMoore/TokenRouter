package googleforward_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/googleforward"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// TestOpenCodeGeminiRetriesUseOuterBudget returns quota failures on repeated
// gateway attempts. Each invocation sends once and carries the provider identity
// and a capped Retry-After delay back to the caller's bounded retry loop, while
// the provider cooldown keeps the full thirty-second deadline.
func TestOpenCodeGeminiRetriesUseOuterBudget(t *testing.T) {
	for _, pool := range []bool{false, true} {
		value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
			ID: 17, Platform: providercore.PlatformOpenCode, Type: providercore.ProviderTypeAPIKey,
			Credentials: map[string]any{"api_key": "key", "pool_mode": pool, providercore.OpenCodeModelProtocolsKey: map[string]any{"payg": map[string]any{"gemini-2.5-flash": "gemini_generate_content"}}},
		}}
		stub := &geminiCompatHTTPUpstreamStub{}
		repo := &rateLimit429ProviderRepoStub{}
		health := newUpstreamHealthForTest(repo, &googleforward.Options{}, nil, providercore.HealthOptions{}, nil)
		svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &googleforward.Options{}, providerRepo: repo, healthObserver: health})
		for attempt := 1; attempt <= 2; attempt++ {
			stub.response = &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"busy"}}`))}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)
			_, err := svc.ForwardNative(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, false), value, "gemini-2.5-flash", "generateContent", false, []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
			var failure *forward.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, attempt, stub.calls)
			require.Equal(t, providercore.PlatformOpenCode, failure.Platform)
			require.Equal(t, 8*time.Second, failure.SameProviderRetryDelay)
			require.Equal(t, pool, failure.RetryableOnSameProvider)
			if pool {
				require.Zero(t, repo.rateLimitCalls)
			} else {
				require.Equal(t, attempt, repo.rateLimitCalls)
				require.WithinDuration(t, time.Now().Add(30*time.Second), repo.lastRateLimitReset, time.Second)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)
		_, err := svc.ForwardNative(ctx, gatewayhttp.NewGoogleBoundary(c, svc.Options, false), value, "gemini-2.5-flash", "generateContent", false, []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
		require.True(t, errors.Is(err, context.Canceled))
		require.Equal(t, 2, stub.calls)
	}
}

// TestOpenCodeGeminiErrorRulesUseExplicitProvider passes no selection telemetry
// to direct and exhausted error output. Platform-scoped OpenCode rules must
// match the retained provider identity rather than the Gemini wire format.
func TestOpenCodeGeminiErrorRulesUseExplicitProvider(t *testing.T) {
	rule := newNonFailoverPassthroughRule(422, "invalid schema", 418, "OpenCode rule")
	rule.Platforms = []string{providercore.PlatformOpenCode}
	rules := newErrorRulesTestService([]*errorpolicy.ErrorPassthroughRule{rule})
	body := []byte(`{"error":{"message":"invalid schema"}}`)
	for _, exhausted := range []bool{false, true} {
		writer := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(writer)
		gatewayhttp.BindErrorPassthroughService(c, rules)
		if exhausted {
			gatewayhttp.MessagesErrorOutput{Rules: rules}.GeminiExhausted(c, &forward.UpstreamFailoverError{Platform: providercore.PlatformOpenCode, StatusCode: 422, ResponseBody: body, ResponseHeaders: http.Header{"Retry-After": {"30"}}})
		} else {
			svc := newGeminiFixture(geminiDependencies{})
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Platform: providercore.PlatformOpenCode}}
			require.Error(t, gatewayhttp.NewGoogleBoundary(c, svc.Options, false).GeminiMappedError(value, 422, "", body))
		}
		require.Equal(t, 418, writer.Code)
		require.Contains(t, writer.Body.String(), "OpenCode rule")
		if exhausted {
			require.Equal(t, "30", writer.Header().Get("Retry-After"))
		}
	}
}

// TestOpenCodeGeminiCompatibleRetriesUseOuterBudget exercises each converted
// client protocol with the same quota response. Messages, Responses and Chat
// must return one provider attempt with its Retry-After wait capped at eight seconds.
func TestOpenCodeGeminiCompatibleRetriesUseOuterBudget(t *testing.T) {
	for _, client := range []string{"messages", "responses", "chat"} {
		t.Run(client, func(t *testing.T) {
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
				ID: 19, Platform: providercore.PlatformOpenCode, Type: providercore.ProviderTypeAPIKey,
				Credentials: map[string]any{"api_key": "key", "pool_mode": true, providercore.OpenCodeModelProtocolsKey: map[string]any{"payg": map[string]any{"gemini-2.5-flash": "gemini_generate_content"}}},
			}}
			stub := &geminiCompatHTTPUpstreamStub{response: &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"busy"}}`))}}
			svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &googleforward.Options{}})
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			output := gatewayhttp.NewGoogleBoundary(c, svc.Options, false)
			var err error
			switch client {
			case "messages":
				_, err = svc.ForwardConverted(context.Background(), output, value, protocol.ProtocolAnthropicMessages, []byte(`{"model":"gemini-2.5-flash","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
			case "responses":
				_, err = svc.ForwardConverted(context.Background(), output, value, protocol.ProtocolOpenAIResponses, []byte(`{"model":"gemini-2.5-flash","input":"hi"}`))
			case "chat":
				_, err = svc.ForwardConverted(context.Background(), output, value, protocol.ProtocolOpenAIChatCompletions, []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`))
			}
			var failure *forward.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, 1, stub.calls)
			require.Equal(t, providercore.PlatformOpenCode, failure.Platform)
			require.Equal(t, 8*time.Second, failure.SameProviderRetryDelay)
			require.True(t, failure.RetryableOnSameProvider)
			require.Zero(t, writer.Body.Len())
		})
	}
}

// TestOpenCodeGeminiTransportFailureUsesProviderPolicy returns a transport error
// before response headers. Ordinary and pool providers both dispatch once,
// while only a pool configured for 502 receives an outer same-provider retry.
func TestOpenCodeGeminiTransportFailureUsesProviderPolicy(t *testing.T) {
	for _, pool := range []bool{false, true} {
		value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
			ID: 21, Platform: providercore.PlatformOpenCode, Type: providercore.ProviderTypeAPIKey,
			Credentials: map[string]any{"api_key": "key", "pool_mode": pool, "pool_mode_retry_status_codes": []any{float64(http.StatusBadGateway)}, providercore.OpenCodeModelProtocolsKey: map[string]any{"payg": map[string]any{"gemini-2.5-flash": "gemini_generate_content"}}},
		}}
		stub := &geminiCompatHTTPUpstreamStub{err: io.ErrUnexpectedEOF}
		svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &googleforward.Options{}})
		writer := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(writer)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)
		_, err := svc.ForwardNative(context.Background(), gatewayhttp.NewGoogleBoundary(c, svc.Options, false), value, "gemini-2.5-flash", "generateContent", false, []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
		var failure *forward.UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, 1, stub.calls)
		require.Equal(t, providercore.PlatformOpenCode, failure.Platform)
		require.Equal(t, pool, failure.RetryableOnSameProvider)
		require.Zero(t, writer.Body.Len())
	}
}

// TestThirdPartyGeminiAPIKeyUsesExternalRetry exercises a Gemini API Key marked
// provider_type=third_party across quota 429 and transport errors with pool
// mode disabled and enabled. Both native and converted paths must dispatch once
// via ExternalRetry, return UpstreamFailoverError with a capped Retry-After
// delay, and retain GeminiErrorObserver's third-party cooldown when pool mode
// is off.
func TestThirdPartyGeminiAPIKeyUsesExternalRetry(t *testing.T) {
	for _, pool := range []bool{false, true} {
		poolLabel := map[bool]string{false: "off", true: "on"}[pool]
		t.Run("converted_429_pool_"+poolLabel, func(t *testing.T) {
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
				ID: 3752, Platform: providercore.PlatformGemini, Type: providercore.ProviderTypeAPIKey,
				Credentials: map[string]any{
					"api_key":  "key",
					"base_url": "https://relay.example.com",
					providercore.GeminiProviderTypeCredentialKey: providercore.GeminiProviderTypeThirdParty,
					"pool_mode": pool,
				},
			}}
			stub := &geminiCompatHTTPUpstreamStub{
				response: &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"30"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"busy"}}`)),
				},
			}
			repo := &rateLimit429ProviderRepoStub{}
			svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &googleforward.Options{}, providerRepo: repo})
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

			_, err := svc.ForwardConverted(
				context.Background(),
				gatewayhttp.NewGoogleBoundary(c, svc.Options, false),
				value,
				protocol.ProtocolOpenAIChatCompletions,
				[]byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`),
			)

			var failure *forward.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, 1, stub.calls)
			require.Equal(t, providercore.PlatformGemini, failure.Platform)
			require.Equal(t, 8*time.Second, failure.SameProviderRetryDelay)
			require.Equal(t, pool, failure.RetryableOnSameProvider)
			require.Zero(t, writer.Body.Len())
			if pool {
				require.Zero(t, repo.rateLimitCalls)
			} else {
				require.Equal(t, 1, repo.rateLimitCalls)
			}
		})

		t.Run("native_429_pool_"+poolLabel, func(t *testing.T) {
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
				ID: 3754, Platform: providercore.PlatformGemini, Type: providercore.ProviderTypeAPIKey,
				Credentials: map[string]any{
					"api_key":  "key",
					"base_url": "https://relay.example.com",
					providercore.GeminiProviderTypeCredentialKey: providercore.GeminiProviderTypeThirdParty,
					"pool_mode": pool,
				},
			}}
			stub := &geminiCompatHTTPUpstreamStub{
				response: &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"30"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"busy"}}`)),
				},
			}
			repo := &rateLimit429ProviderRepoStub{}
			svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &googleforward.Options{}, providerRepo: repo})
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)

			_, err := svc.ForwardNative(
				context.Background(),
				gatewayhttp.NewGoogleBoundary(c, svc.Options, false),
				value,
				"gemini-2.5-flash",
				"generateContent",
				false,
				[]byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`),
			)

			var failure *forward.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, 1, stub.calls)
			require.Equal(t, providercore.PlatformGemini, failure.Platform)
			require.Equal(t, 8*time.Second, failure.SameProviderRetryDelay)
			require.Equal(t, pool, failure.RetryableOnSameProvider)
			require.Zero(t, writer.Body.Len())
			if pool {
				require.Zero(t, repo.rateLimitCalls)
			} else {
				require.Equal(t, 1, repo.rateLimitCalls)
			}
		})

		t.Run("transport_error_pool_"+poolLabel, func(t *testing.T) {
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
				ID: 3753, Platform: providercore.PlatformGemini, Type: providercore.ProviderTypeAPIKey,
				Credentials: map[string]any{
					"api_key":  "key",
					"base_url": "https://relay.example.com",
					providercore.GeminiProviderTypeCredentialKey: providercore.GeminiProviderTypeThirdParty,
					"pool_mode":                    pool,
					"pool_mode_retry_status_codes": []any{float64(http.StatusBadGateway)},
				},
			}}
			stub := &geminiCompatHTTPUpstreamStub{err: io.ErrUnexpectedEOF}
			svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &googleforward.Options{}})
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

			_, err := svc.ForwardConverted(
				context.Background(),
				gatewayhttp.NewGoogleBoundary(c, svc.Options, false),
				value,
				protocol.ProtocolOpenAIChatCompletions,
				[]byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`),
			)

			var failure *forward.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, 1, stub.calls)
			require.Equal(t, providercore.PlatformGemini, failure.Platform)
			require.Equal(t, pool, failure.RetryableOnSameProvider)
			require.Zero(t, writer.Body.Len())
		})
	}
}

// TestGeminiGenerationBackoffSharesAdmissionBudget retains slow upstream execution
// outside the retry allowance. Native and converted calls share one cumulative
// second of active waiting across repeated attempts on the same request.
func TestGeminiGenerationBackoffSharesAdmissionBudget(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(map[bool]string{false: "converted", true: "native"}[native], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stub := &queuedHTTPUpstreamStub{}
				for range 10 {
					stub.responses = append(stub.responses, &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":503,"message":"busy"}}`))})
				}
				// Model execution consumes two seconds per dispatch; only the gaps
				// between those exchanges may consume the request's admission allowance.
				stub.onCall = func(*http.Request, *queuedHTTPUpstreamStub) { time.Sleep(2 * time.Second) }
				svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &googleforward.Options{}})
				value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{ID: 45, Platform: providercore.PlatformGemini, Type: providercore.ProviderTypeAPIKey, Credentials: map[string]any{"api_key": "fixture"}}}
				ctx := scheduler.WithAdmissionBudget(t.Context())
				started := time.Now()
				for range 2 {
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
					output := gatewayhttp.NewGoogleBoundary(c, svc.Options, false)
					var err error
					if native {
						_, err = svc.ForwardNative(ctx, output, value, "gemini-2.5-flash", "generateContent", false, []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
					} else {
						_, err = svc.ForwardConverted(ctx, output, value, protocol.ProtocolOpenAIResponses, []byte(`{"model":"gemini-2.5-flash","input":"hi"}`))
					}
					var failure *forward.UpstreamFailoverError
					require.ErrorAs(t, err, &failure)
					require.Equal(t, 503, failure.StatusCode)
					require.Contains(t, string(failure.ResponseBody), "busy")
				}
				waiting := time.Since(started) - time.Duration(stub.callCount)*2*time.Second
				require.LessOrEqual(t, waiting, time.Second)
				require.LessOrEqual(t, stub.callCount, 3)
			})
		})
	}
}

// TestGeminiCountTokensRetainsFallbackWithAdmissionBudget compares fixed counting
// with and without a request allowance. Both return an estimate with empty usage;
// only the request-scoped path must stop active waiting within one second.
func TestGeminiCountTokensRetainsFallbackWithAdmissionBudget(t *testing.T) {
	for _, budget := range []bool{false, true} {
		for _, status := range []int{0, 429, 503} {
			t.Run(fmt.Sprintf("budget=%t/status=%d", budget, status), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					stub := &queuedHTTPUpstreamStub{}
					for range 5 {
						if status == 0 {
							stub.errors = append(stub.errors, io.ErrUnexpectedEOF)
							continue
						}
						stub.responses = append(stub.responses, &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"busy"}}`))})
					}
					svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &googleforward.Options{}, providerRepo: &rateLimit429ProviderRepoStub{}})
					value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{ID: 46, Platform: providercore.PlatformGemini, Type: providercore.ProviderTypeAPIKey, Credentials: map[string]any{"api_key": "fixture"}}}
					ctx := t.Context()
					if budget {
						ctx = scheduler.WithAdmissionBudget(ctx)
						// Earlier request admission already consumed three quarters of a second.
						// Counting must share the remainder rather than install a fresh allowance.
						previousStage, finish := scheduler.BeginAdmission(ctx)
						time.Sleep(750 * time.Millisecond)
						require.NoError(t, previousStage.Err())
						finish()
					}
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:countTokens", nil).WithContext(ctx)
					started := time.Now()
					result, err := svc.ForwardNative(ctx, gatewayhttp.NewGoogleBoundary(c, svc.Options, false), value, "gemini-2.5-flash", "countTokens", false, []byte(`{"contents":[{"parts":[{"text":"hello world"}]}]}`))
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Zero(t, result.Usage)
					require.Equal(t, http.StatusOK, rec.Code)
					require.JSONEq(t, `{"totalTokens":3}`, rec.Body.String())
					if budget {
						require.LessOrEqual(t, time.Since(started), 250*time.Millisecond)
						require.Equal(t, 1, stub.callCount)
					} else {
						require.Equal(t, 5, stub.callCount)
						require.Greater(t, time.Since(started), time.Second)
					}
				})
			})
		}
	}
}
