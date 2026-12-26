package mediaentry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/openaiattempt"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// deepSeekScheduleObservation captures one ReportSelection invocation recorded
// during standalone DeepSeek tool execution tests.
type deepSeekScheduleObservation struct {
	selection  *gatewayprovider.SelectionResult // captured selection metadata
	providerID int64                            // reported target provider ID
	model      string                           // reported logical tool model
	success    bool                             // reported attempt outcome
	hasTTFT    bool                             // whether a nonnil TTFT sample was supplied
}

// searchBlocker captures the materialized Search input and denies local requests.
type searchBlocker struct {
	gatewayhttp.ModerationPort
	input   moderation.ContentModerationCheckInput
	content moderation.ContentModerationInput
}

// newDeepSeekPoolProvider constructs an active DeepSeek API-key execution
// provider configured with pool_mode and the requested same-provider retry cap.
func newDeepSeekPoolProvider(id int64, retryCount int) *gatewayprovider.ExecutionProvider {
	return gatewayprovider.NewExecutionProvider(&provider.Record{
		ID:          id,
		Name:        "deepseek-pool",
		Platform:    provider.PlatformDeepseek,
		Type:        provider.ProviderTypeAPIKey,
		Status:      provider.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"pool_mode":             true,
			"pool_mode_retry_count": retryCount,
		},
	})
}

// newDeepSeekTestRun creates a standalone DeepSeek tool runner backed by
// in-memory selection and platform callbacks without external Redis or DB I/O.
func newDeepSeekTestRun(kind deepseek.ToolKind, groupID int64, bindings Bindings) (*deepSeekToolRun, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, kind.EndpointPath(), nil)
	bindings.Common.Support = &openaiattempt.Support{
		Submission: gatewayhttp.NewCompletionSubmission(nil, true),
	}
	stream := false
	runtime := New(bindings)
	return &deepSeekToolRun{
		h:      runtime,
		c:      c,
		kind:   kind,
		input:  gatewayhttp.AuxiliaryHTTPInput{Model: kind.LogicalModel(), Body: []byte(`{"query":"test"}`)},
		key:    &apikey.APIKey{ID: 11, GroupID: &groupID},
		log:    zap.NewNop(),
		stream: &stream,
	}, recorder
}

// TestDeepSeekToolsReportsGroupSelectionFeedbackWithoutTTFT executes served OCR
// requests for an advanced group with custom EWMA alphas and for a basic group.
// It verifies that both attempts route through ReportSelection with nil TTFT
// instead of legacy unscoped feedback so group alphas and basic-group isolation apply.
func TestDeepSeekToolsReportsGroupSelectionFeedbackWithoutTTFT(t *testing.T) {
	customFeedback := &policy.FeedbackConfig{ErrorRateAlpha: 0.42, TtftAlpha: 0.18}
	for _, tc := range []struct {
		name     string                 // scenario label
		advanced bool                   // whether the group uses advanced scheduling
		feedback *policy.FeedbackConfig // optional group feedback alphas
	}{
		{name: "advanced_group_custom_alpha", advanced: true, feedback: customFeedback},
		{name: "basic_group_isolated", advanced: false, feedback: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observations []deepSeekScheduleObservation
			legacyCalls := 0
			target := newDeepSeekPoolProvider(101, 2)
			expectedSelection := &gatewayprovider.SelectionResult{
				Provider:                  target,
				Acquired:                  true,
				AdvancedScheduler:         tc.advanced,
				AdvancedSchedulerFeedback: tc.feedback,
			}

			run, _ := newDeepSeekTestRun(deepseek.ToolOCR, 7, Bindings{
				Common: openaiattempt.Bindings{
					Selection: openaiattempt.SelectionPorts{
						SelectProviderWithSchedulerForCapability: func(
							context.Context,
							*int64,
							string,
							string,
							string,
							map[int64]struct{},
							egress.OpenAIUpstreamTransport,
							provider.OpenAIEndpointCapability,
							bool,
							bool,
							...string,
						) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
							return expectedSelection, scheduler.PlatformDecision{}, nil
						},
						ReportSelection: func(sel *gatewayprovider.SelectionResult, providerID int64, model string, success bool, ttftMs *int) {
							observations = append(observations, deepSeekScheduleObservation{
								selection:  sel,
								providerID: providerID,
								model:      model,
								success:    success,
								hasTTFT:    ttftMs != nil,
							})
						},
						ReportOpenAIProviderScheduleResult: func(*gatewayprovider.ExecutionProvider, string, bool, *int, ...error) bool {
							legacyCalls++
							return false
						},
					},
				},
				Platform: PlatformPorts{
					DeepSeekTools: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, deepseek.ToolKind, deepseek.PreparedToolRequest) (deepseek.ToolResult, error) {
						return deepseek.ToolResult{Served: true, OCRPages: 3}, nil
					},
				},
			})

			require.NoError(t, run.Execute(context.Background(), 3))
			require.Zero(t, legacyCalls)
			require.Len(t, observations, 1)
			require.Same(t, expectedSelection, observations[0].selection)
			require.Equal(t, int64(101), observations[0].providerID)
			require.Equal(t, "deepseek-ocr", observations[0].model)
			require.True(t, observations[0].success)
			require.False(t, observations[0].hasTTFT)
		})
	}
}

// TestDeepSeekToolsDeduplicatesPoolRetryNegativeFeedback exercises two
// same-provider pool retries on provider 301 followed by failover to provider
// 302. It verifies that API-key health failure counting runs on all three
// upstream failures while runtime scheduler feedback records only one failure.
func TestDeepSeekToolsDeduplicatesPoolRetryNegativeFeedback(t *testing.T) {
	primary := newDeepSeekPoolProvider(301, 2)
	backup := newDeepSeekPoolProvider(302, 2)
	var healthObserved []int64
	var scheduleObservations []deepSeekScheduleObservation

	run, _ := newDeepSeekTestRun(deepseek.ToolTTS, 12, Bindings{
		Common: openaiattempt.Bindings{
			Selection: openaiattempt.SelectionPorts{
				SelectProviderWithSchedulerForCapability: func(
					_ context.Context,
					_ *int64,
					_ string,
					_ string,
					_ string,
					excluded map[int64]struct{},
					_ egress.OpenAIUpstreamTransport,
					_ provider.OpenAIEndpointCapability,
					_ bool,
					_ bool,
					_ ...string,
				) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
					if _, skipped := excluded[301]; !skipped {
						return &gatewayprovider.SelectionResult{
							Provider:          primary,
							Acquired:          true,
							AdvancedScheduler: true,
						}, scheduler.PlatformDecision{}, nil
					}
					return &gatewayprovider.SelectionResult{
						Provider:          backup,
						Acquired:          true,
						AdvancedScheduler: true,
					}, scheduler.PlatformDecision{}, nil
				},
				ObserveOpenAIProviderHealthFailure: func(_ context.Context, p *gatewayprovider.ExecutionProvider, _ error) bool {
					healthObserved = append(healthObserved, p.Record.ID)
					return false
				},
				ReportSelection: func(sel *gatewayprovider.SelectionResult, providerID int64, model string, success bool, ttftMs *int) {
					scheduleObservations = append(scheduleObservations, deepSeekScheduleObservation{
						selection:  sel,
						providerID: providerID,
						model:      model,
						success:    success,
						hasTTFT:    ttftMs != nil,
					})
				},
				RecordOpenAIProviderSwitchForSelection: func(*gatewayprovider.SelectionResult) {},
			},
		},
		Platform: PlatformPorts{
			DeepSeekTools: func(_ context.Context, _ *gin.Context, selected *gatewayprovider.ExecutionProvider, _ deepseek.ToolKind, _ deepseek.PreparedToolRequest) (deepseek.ToolResult, error) {
				if selected.Record.ID == 301 {
					return deepseek.ToolResult{}, &forward.UpstreamFailoverError{
						Platform:                provider.PlatformDeepseek,
						StatusCode:              http.StatusTooManyRequests,
						RetryableOnSameProvider: true,
						SameProviderRetryDelay:  time.Millisecond,
					}
				}
				return deepseek.ToolResult{Served: true, TTSChars: 120}, nil
			},
		},
	})

	require.NoError(t, run.Execute(context.Background(), 3))
	require.Equal(t, []int64{301, 301, 301}, healthObserved)
	require.Len(t, scheduleObservations, 2)
	require.Equal(t, int64(301), scheduleObservations[0].providerID)
	require.False(t, scheduleObservations[0].success)
	require.False(t, scheduleObservations[0].hasTTFT)
	require.Equal(t, int64(302), scheduleObservations[1].providerID)
	require.True(t, scheduleObservations[1].success)
	require.False(t, scheduleObservations[1].hasTTFT)
}

// TestDeepSeekToolsSkipsNegativeFeedbackOnCanceledAndNonFailoverErrors runs a
// non-failover client/target-site rejection and a client-canceled failover
// attempt. Neither failure may record negative EWMA feedback or API-key health
// penalties against the selected DeepSeek provider.
func TestDeepSeekToolsSkipsNegativeFeedbackOnCanceledAndNonFailoverErrors(t *testing.T) {
	target := newDeepSeekPoolProvider(401, 1)
	healthCalls := 0
	scheduleCalls := 0

	makeBindings := func(forwardFn func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, deepseek.ToolKind, deepseek.PreparedToolRequest) (deepseek.ToolResult, error)) Bindings {
		return Bindings{
			Common: openaiattempt.Bindings{
				Selection: openaiattempt.SelectionPorts{
					SelectProviderWithSchedulerForCapability: func(
						context.Context,
						*int64,
						string,
						string,
						string,
						map[int64]struct{},
						egress.OpenAIUpstreamTransport,
						provider.OpenAIEndpointCapability,
						bool,
						bool,
						...string,
					) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
						return &gatewayprovider.SelectionResult{
							Provider:          target,
							Acquired:          true,
							AdvancedScheduler: true,
						}, scheduler.PlatformDecision{}, nil
					},
					ObserveOpenAIProviderHealthFailure: func(context.Context, *gatewayprovider.ExecutionProvider, error) bool {
						healthCalls++
						return false
					},
					ReportSelection: func(*gatewayprovider.SelectionResult, int64, string, bool, *int) {
						scheduleCalls++
					},
				},
			},
			Platform: PlatformPorts{DeepSeekTools: forwardFn},
		}
	}

	nonFailoverRun, _ := newDeepSeekTestRun(deepseek.ToolFetch, 15, makeBindings(func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, deepseek.ToolKind, deepseek.PreparedToolRequest) (deepseek.ToolResult, error) {
		return deepseek.ToolResult{}, errors.New("target site returned 404")
	}))
	require.Error(t, nonFailoverRun.Execute(context.Background(), 2))
	require.Zero(t, healthCalls)
	require.Zero(t, scheduleCalls)

	ctx, cancel := context.WithCancel(context.Background())
	canceledRun, _ := newDeepSeekTestRun(deepseek.ToolASR, 15, makeBindings(func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, deepseek.ToolKind, deepseek.PreparedToolRequest) (deepseek.ToolResult, error) {
		cancel()
		return deepseek.ToolResult{}, &forward.UpstreamFailoverError{
			Platform:   provider.PlatformDeepseek,
			StatusCode: http.StatusBadGateway,
		}
	}))
	canceledRun.c.Request = canceledRun.c.Request.WithContext(ctx)
	require.Error(t, canceledRun.Execute(ctx, 2))
	require.Zero(t, healthCalls)
	require.Zero(t, scheduleCalls)
}

// Check exercises lazy extraction during the moderation decision before
// selection. The fixture retains the materialized content separately so
// tests can check attribution without logging request bodies.
func (b *searchBlocker) Check(_ context.Context, input moderation.ContentModerationCheckInput) (*moderation.Decision, error) {
	b.input = input
	if input.Extract != nil {
		b.content = input.Extract()
	}
	return &moderation.Decision{Blocked: true, StatusCode: http.StatusBadRequest, Message: "blocked search"}, nil
}

// runSearchAdmission validates a synthetic Search request and applies the
// real moderation adapter. An invalid image must fail before reaching the
// blocker, while valid images are consumed only by the active moderation path.
func runSearchAdmission(t *testing.T, body string) (*httptest.ResponseRecorder, *searchBlocker) {
	t.Helper()
	blocker := &searchBlocker{}
	h := New(Bindings{Common: openaiattempt.Bindings{Support: &openaiattempt.Support{Moderation: blocker}}})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/tools/search", strings.NewReader(body))
	c.Set(keyhttp.ContextKeyAPIKey, &apikey.APIKey{ID: 42})
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 13})
	prepared, err := deepseek.PrepareToolRequest(deepseek.ToolSearch, "application/json", []byte(body))
	require.NoError(t, err)
	blocked := (mediaHTTPAdapter{h: h}).ModerateDeepSeekTool(c, zap.NewNop(), deepseek.ToolSearch, &prepared)
	require.True(t, blocked)
	require.Nil(t, prepared.ModerationImage)
	require.Equal(t, body, string(prepared.Body))
	require.EqualValues(t, 42, blocker.input.APIKeyID)
	return rec, blocker
}

// TestDeepSeekSearchModeratesImageWithoutQuery checks an image-only request.
// The search image must reach moderation with its original URL even when
// no accompanying text can trigger the text-only validation path.
func TestDeepSeekSearchModeratesImageWithoutQuery(t *testing.T) {
	rec, blocker := runSearchAdmission(t, `{"type":"image_to_image","image":{"url":"https://example.org/photo"}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "blocked search")
	require.Equal(t, "deepseek-search", blocker.input.Model)
	require.Equal(t, "deepseek_search", blocker.input.Protocol)
	require.NotNil(t, blocker.input.Extract)
	require.Empty(t, blocker.content.Text)
	require.Equal(t, []string{"https://example.org/photo"}, blocker.content.Images)
}

// TestDeepSeekSearchModeratesInlineImage supplies a WebP query and a short
// caption. The blocker receives both original values without changing the raw
// search request sent to the provider.
func TestDeepSeekSearchModeratesInlineImage(t *testing.T) {
	const encoded = "UklGRhwAAABXRUJQVlA4TA8AAAAvCcADAAdQxIj+ByKi/wEA"
	rec, blocker := runSearchAdmission(t, `{"type":"image_to_image","query":"blue","image":{"base64":"`+encoded+`"}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "blocked search")
	require.Equal(t, "blue", blocker.content.Text)
	require.Equal(t, []string{"data:image/webp;base64," + encoded}, blocker.content.Images)
}
