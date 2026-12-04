package mediaentry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/openaiattempt"
	"github.com/TokenFlux/TokenRouter/internal/gateway/media"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// capacity_response_scenario_test.go exercises terminal HTTP responses across
// openai_embeddings.go, openai_alpha_search.go, generation_request_adapter.go,
// and media_http_adapter.go. Typed provider capacity evidence must reach the
// same HTTP classification whether selection or later slot acquisition returns
// it, before model diagnosis can replace the observed cause.

// TestMediaSelectionCapacityResponse presents wrapped local capacity failures
// from initial and replacement selection. Every media endpoint must retain 429
// and its machine-readable code without invoking a missing-model diagnosis.
func TestMediaSelectionCapacityResponse(t *testing.T) {
	failures := map[string]error{
		gatewayhttp.GatewayConcurrencyLimitCode: fmt.Errorf("selection: %w", &scheduler.ConcurrencyError{SlotType: "provider", IsTimeout: true}),
		gatewayhttp.GatewayQueueFullCode:        fmt.Errorf("selection: %w", &scheduler.WaitQueueFullError{SlotType: "provider"}),
	}
	for code, failure := range failures {
		for _, excluded := range []int{0, 1} {
			for _, endpoint := range []string{"embeddings", "alpha_search", "images", "grok_generation", "voice"} {
				t.Run(fmt.Sprintf("%s/%s/excluded_%d", endpoint, code, excluded), func(t *testing.T) {
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/test", nil)
					started := false
					groupID := int64(1)
					key := &apikey.APIKey{GroupID: &groupID}
					diagnoses := 0
					runtime := &Runtime{bindings: Bindings{Common: openaiattempt.Bindings{
						Support: &openaiattempt.Support{},
						Diagnoser: routing.ModelAvailabilityDiagnoserFunc(func(context.Context, *int64, string, string) routing.ModelAvailabilityDiagnosis {
							diagnoses++
							return routing.ModelAvailabilityDiagnosis{HasProvidersInPool: true, HasModelSupport: false}
						}),
					}}}
					switch endpoint {
					case "embeddings":
						adapter := &embeddingRequestAdapter{c: c, h: runtime, apiKey: key, reqModel: "requested", streamStarted: &started}
						adapter.renderFailure(&media.EmbeddingFailure{Stage: "selection", Err: failure, Excluded: excluded})
					case "alpha_search":
						adapter := &alphaRequestAdapter{c: c, h: runtime, apiKey: key, requestedModel: "requested", streamStarted: &started}
						adapter.renderFailure(&media.AlphaFailure{Stage: "selection", Err: failure, Excluded: excluded})
					case "images", "grok_generation":
						adapter := &generationRequestAdapter{c: c, h: runtime, apiKey: key, grok: endpoint == "grok_generation", requestModel: "requested", routingModel: "requested", streamStarted: &started, reqLog: zap.NewNop()}
						adapter.EndGeneration(media.GenerationFailure{Stage: "selection", Err: failure, Excluded: excluded})
					case "voice":
						mediaHTTPAdapter{h: runtime}.EndVoice(c, &media.VoiceFailure{NoProviders: true, Last: failure})
					}
					require.Equal(t, http.StatusTooManyRequests, rec.Code)
					require.Contains(t, rec.Body.String(), code)
					require.Contains(t, rec.Body.String(), "rate_limit_error")
					require.Zero(t, diagnoses)
				})
			}
		}
	}
}

// TestMediaRecoveryAcquireKeepsOrdinaryStickyMutable adopts an already admitted
// peer after immediate-capacity recovery. An older session binding must not add
// a preservation marker that prevents later successful targets from rebinding.
func TestMediaRecoveryAcquireKeepsOrdinaryStickyMutable(t *testing.T) {
	for _, endpoint := range []string{"images", "alpha_search"} {
		t.Run(endpoint, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			request := scheduler.WithAdmissionBudget(context.Background())
			c.Request = httptest.NewRequest(http.MethodPost, "/test", nil).WithContext(request)
			loop := scheduler.WithImmediateProviderSlot(request)
			runtime := &Runtime{bindings: Bindings{Common: openaiattempt.Bindings{Support: &openaiattempt.Support{}}}}
			started, released := false, false
			selected := &gatewayprovider.SelectionResult{
				Provider: &gatewayprovider.ExecutionProvider{Record: provider.Record{ID: 7}},
				Acquired: true, ReleaseFunc: func() { released = true },
			}
			var release func()
			var acquired bool
			var err error
			if endpoint == "images" {
				adapter := &generationRequestAdapter{h: runtime, c: c, apiKey: &apikey.APIKey{}, selection: selected, sessionHash: "existing-session", streamStarted: &started, reqLog: zap.NewNop()}
				release, acquired, err = adapter.AcquireGeneration(loop, media.GenerationSelection{})
			} else {
				adapter := &alphaRequestAdapter{h: runtime, c: c, apiKey: &apikey.APIKey{}, selection: selected, sessionHash: "existing-session", streamStarted: &started, reqLog: zap.NewNop()}
				release, acquired, err = adapter.AcquireAlpha(loop, media.AlphaSelection{})
			}
			require.NoError(t, err)
			require.True(t, acquired)
			release()
			require.True(t, released)
			require.True(t, scheduler.RequiresImmediateProviderSlot(c.Request.Context()))
			require.True(t, scheduler.HasAdmissionBudget(c.Request.Context()))
			require.False(t, scheduler.PreserveStickyFromContext(c.Request.Context()))
		})
	}
}
