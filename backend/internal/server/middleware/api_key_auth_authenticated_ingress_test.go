//go:build unit

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type authenticatedIngressObserverCall struct {
	request  service.AuthenticatedIngressRequestSnapshot
	identity service.AuthenticatedIngressIdentity
}

type authenticatedIngressObserverRecorder struct {
	mu    sync.Mutex
	calls []authenticatedIngressObserverCall
}

func (r *authenticatedIngressObserverRecorder) ObserveAuthenticatedIngressRequest(request service.AuthenticatedIngressRequestSnapshot, identity service.AuthenticatedIngressIdentity) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, authenticatedIngressObserverCall{request: request, identity: identity})
}

func (r *authenticatedIngressObserverRecorder) snapshot() []authenticatedIngressObserverCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]authenticatedIngressObserverCall, len(r.calls))
	copy(out, r.calls)
	return out
}

func TestAPIKeyAuthNotifiesAuthenticatedIngressObserverAfterSuccessfulAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, runMode := range []string{config.RunModeSimple, config.RunModeStandard} {
		t.Run(runMode, func(t *testing.T) {
			apiKeyService, credential := newAuthenticatedIngressObserverAPIKeyService(runMode)
			observer := &authenticatedIngressObserverRecorder{}
			apiKeyService.SetAuthenticatedIngressRequestObserver(observer)

			router := gin.New()
			router.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeyService, nil, &config.Config{RunMode: runMode})))
			router.POST("/v1/responses", func(c *gin.Context) { c.Status(http.StatusNoContent) })

			request := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			request.Header.Set("Authorization", "Bearer "+credential)
			request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			require.Equal(t, http.StatusNoContent, response.Code)
			assertAuthenticatedIngressObserverCall(t, observer.snapshot(), credential)
		})
	}
}

func TestAPIKeyAuthDoesNotNotifyAuthenticatedIngressObserverForInvalidKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	apiKeyService, _ := newAuthenticatedIngressObserverAPIKeyService(config.RunModeSimple)
	observer := &authenticatedIngressObserverRecorder{}
	apiKeyService.SetAuthenticatedIngressRequestObserver(observer)

	router := gin.New()
	router.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeyService, nil, &config.Config{RunMode: config.RunModeSimple})))
	router.GET("/v1/models", func(c *gin.Context) { c.Status(http.StatusOK) })

	request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	request.Header.Set("x-api-key", "invalid-authenticated-ingress-key")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusUnauthorized, response.Code)
	require.Empty(t, observer.snapshot())
}

func TestGoogleAPIKeyAuthNotifiesAuthenticatedIngressObserver(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, runMode := range []string{config.RunModeSimple, config.RunModeStandard} {
		t.Run(runMode, func(t *testing.T) {
			apiKeyService, credential := newAuthenticatedIngressObserverAPIKeyService(runMode)
			observer := &authenticatedIngressObserverRecorder{}
			apiKeyService.SetAuthenticatedIngressRequestObserver(observer)

			router := gin.New()
			router.Use(APIKeyAuthWithSubscriptionGoogle(apiKeyService, nil, &config.Config{RunMode: runMode}))
			router.POST("/v1beta/models/test:generateContent", func(c *gin.Context) { c.Status(http.StatusNoContent) })

			request := httptest.NewRequest(http.MethodPost, "/v1beta/models/test:generateContent", nil)
			request.Header.Set("x-goog-api-key", credential)
			request.Header.Set("User-Agent", "google-genai-sdk/1.0")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			require.Equal(t, http.StatusNoContent, response.Code)
			assertAuthenticatedIngressObserverCall(t, observer.snapshot(), credential)
		})
	}
}

func newAuthenticatedIngressObserverAPIKeyService(runMode string) (*service.APIKeyService, string) {
	credential := "authenticated-ingress-secret-credential"
	user := &service.User{
		ID:          702,
		Role:        service.RoleUser,
		Status:      service.StatusActive,
		Balance:     10,
		Concurrency: 3,
	}
	group := &service.Group{
		ID:       703,
		Name:     "authenticated-ingress-test",
		Platform: service.PlatformOpenAI,
		Status:   service.StatusActive,
		Hydrated: true,
	}
	apiKey := &service.APIKey{
		ID:      701,
		UserID:  user.ID,
		Key:     credential,
		GroupID: &group.ID,
		Status:  service.StatusAPIKeyActive,
		User:    user,
		Group:   group,
	}
	repository := &stubApiKeyRepo{getByKey: func(_ context.Context, key string) (*service.APIKey, error) {
		if key != credential {
			return nil, service.ErrAPIKeyNotFound
		}
		clone := *apiKey
		return &clone, nil
	}}
	return service.NewAPIKeyService(repository, nil, nil, nil, nil, nil, &config.Config{RunMode: runMode}), credential
}

func assertAuthenticatedIngressObserverCall(t *testing.T, calls []authenticatedIngressObserverCall, credential string) {
	t.Helper()
	require.Len(t, calls, 1)
	require.NotEmpty(t, calls[0].request.UserAgent)
	require.Equal(t, int64(701), calls[0].identity.APIKeyID)
	require.Equal(t, int64(702), calls[0].identity.UserID)
	require.NotEqual(t, credential, calls[0].request.UserAgent)
}
