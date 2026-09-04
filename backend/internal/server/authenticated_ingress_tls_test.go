package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAuthenticatedIngressTLSInternalRouteAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Server: config.ServerConfig{TLSFingerprintAuthenticatedIngress: config.TLSFingerprintAuthenticatedIngressConfig{
		Enabled:                       true,
		EdgeToken:                     "edge-token-0123456789abcdef0123456789abcdef",
		ObserverToken:                 "observer-token-0123456789abcdef0123456789abcdef",
		ObservedHosts:                 []string{"api.scienceedu.me"},
		ValidationTargets:             []string{"chatgpt.com"},
		PendingTTLSeconds:             300,
		CandidateTTLSeconds:           3600,
		MinimumIndependentConnections: 3,
		MaxPendingFlows:               100,
		MaxCandidateGroups:            10,
		AutoCreateVerified:            true,
	}}}
	ingress := service.NewAuthenticatedIngressTLSService(cfg, nil, nil)
	router := gin.New()
	registerAuthenticatedIngressTLSRoute(router, ingress)

	unauthorized := httptest.NewRecorder()
	unauthorizedRequest := httptest.NewRequest(http.MethodPost, "/internal/tls-fingerprint/authenticated-ingress/observations", strings.NewReader(`{}`))
	router.ServeHTTP(unauthorized, unauthorizedRequest)
	require.Equal(t, http.StatusNotFound, unauthorized.Code)

	malformed := httptest.NewRecorder()
	malformedRequest := httptest.NewRequest(http.MethodPost, "/internal/tls-fingerprint/authenticated-ingress/observations", strings.NewReader(`{"unexpected":true}`))
	malformedRequest.Header.Set("Authorization", "Bearer "+cfg.Server.TLSFingerprintAuthenticatedIngress.ObserverToken)
	router.ServeHTTP(malformed, malformedRequest)
	require.Equal(t, http.StatusBadRequest, malformed.Code)
}
