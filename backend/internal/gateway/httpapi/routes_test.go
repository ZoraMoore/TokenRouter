package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// routes_test.go verifies that gateway aliases install the same admission
// lifetime before authentication. Nontext aliases keep their original body
// reader while serial admission scopes share one budget across middleware and
// downstream execution, including when the context is wrapped again.

// TestGatewayAliasesShareAdmissionBudget exercises versioned and bare media and
// Live routes before their handlers run. Each route installs timing exactly once
// and retains only two hundred milliseconds after an earlier admission stage;
// Live creation relies on that budget to record the user slot it transfers.
func TestGatewayAliasesShareAdmissionBudget(t *testing.T) {
	paths := map[string][]string{
		http.MethodPost: {
			"/embeddings", "/v1/embeddings", "/alpha/search", "/v1/alpha/search", "/backend-api/codex/alpha/search",
			"/images/generations", "/images/edits", "/v1/images/generations", "/videos", "/videos/generations", "/videos/edits", "/videos/extensions",
			"/tts", "/stt", "/custom-voices", "/v1/tts", "/web_search", "/x_search", "/messages/count_tokens",
			"/v1/live", "/backend-api/codex/realtime/calls",
		},
		http.MethodGet: {
			"/realtime", "/v1/realtime", "/custom-voices", "/custom-voices/voice/audio", "/custom-voices/voice",
			"/videos/task", "/videos/task/content", "/videos/generations/task", "/videos/generations/task/content",
		},
		http.MethodPatch:  {"/custom-voices/voice"},
		http.MethodDelete: {"/custom-voices/voice"},
	}
	for method, aliases := range paths {
		for _, path := range aliases {
			t.Run(method+path, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					request := httptest.NewRequest(method, path, strings.NewReader(`{"model":"test"}`))
					originalBody := request.Body
					authenticated := false
					pass := func(c *gin.Context) { c.Next() }
					authenticate := func(c *gin.Context) {
						authenticated = true
						require.True(t, scheduler.HasAdmissionBudget(c.Request.Context()))
						require.Equal(t, originalBody, c.Request.Body)
						installations := 0
						for _, name := range c.HandlerNames() {
							if strings.Contains(name, "TextRequestTiming") {
								installations++
							}
						}
						require.Equal(t, 1, installations)
						_, finish := scheduler.BeginAdmission(c.Request.Context())
						// Virtual time isolates budget sharing from host scheduling; the
						// next middleware must retain this completed stage's consumption.
						time.Sleep(scheduler.AdmissionLimit - 200*time.Millisecond)
						finish()
						wrapped := scheduler.WithAdmissionBudget(c.Request.Context())
						require.Equal(t, 200*time.Millisecond, scheduler.AdmissionRemaining(wrapped))
						second, finishSecond := scheduler.BeginAdmission(wrapped)
						defer finishSecond()
						time.Sleep(200 * time.Millisecond)
						synctest.Wait()
						require.ErrorIs(t, second.Err(), context.DeadlineExceeded)
						require.NoError(t, c.Request.Context().Err())
						c.AbortWithStatus(http.StatusNoContent)
					}
					router := gin.New()
					RegisterGatewayRoutes(router, RouteEndpoints{ResponsesWS: pass, PublicUsage: pass}, RouteMiddleware{
						APIKeyAuth: authenticate, GoogleAPIKeyAuth: authenticate,
						BodyLimit: pass, TextBodyLimit: pass, ClientRequestID: pass, OpsErrorLogger: pass,
						EndpointNormalization: pass, RequireGroupAnthropic: pass, RequireGroupGoogle: pass, ForceAntigravity: pass,
					}, func(*gin.RouterGroup) {})
					recorder := httptest.NewRecorder()
					router.ServeHTTP(recorder, request)
					require.True(t, authenticated)
					require.Equal(t, http.StatusNoContent, recorder.Code)
				})
			})
		}
	}
}
