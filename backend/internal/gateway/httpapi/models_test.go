package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// astraCatalog supplies one display record without accessing an external catalogue.
type astraCatalog struct {
	ModelsCatalog // unused catalogue operations
}

// modelForbiddenBody rejects unexpected body reads during model catalogue
// requests.
type modelForbiddenBody struct{}

// Model returns the requested fixture ID unchanged for the unified writer.
func (astraCatalog) Model(id string) OpenAIModel { return OpenAIModel{ID: id} }

// Read panics on any catalogue request-body access by the handler. The model
// tests install this body to detect unwanted input consumption before their
// status and catalogue assertions can pass.
func (modelForbiddenBody) Read([]byte) (int, error) { panic("models endpoint read request body") }

// Close finishes the stateless forbidden body without an error.
func (modelForbiddenBody) Close() error { return nil }

// modelsContext creates a GET model request with a body that panics if read.
// It returns a fresh Gin context and recorder so each test can set route
// parameters and inspect presentation.
func modelsContext() (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Request.Body = modelForbiddenBody{}
	return c, w
}

// TestModelsBoundEmptyDoesNotFallBackOrConsume supplies an authenticated
// bound Key and empty eligibility result. The ordinary list remains empty,
// and the fixture records no upstream model resource query.
func TestModelsBoundEmptyDoesNotFallBackOrConsume(t *testing.T) {
	p := &modelsBackendStub{key: prefaceKey()}
	c, w := modelsContext()
	NewModelsHandler(p, &modelsCatalogStub{}).Models(c)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"object":"list","data":[]}`, w.Body.String())
	require.Empty(t, p.paths)
}

// TestGeminiModelsEmptyCapabilityDoesNotQueryUpstream supplies an empty
// capability catalogue beside a configured upstream response. Gemini returns
// an empty local list and never asks that upstream reader for resources.
func TestGeminiModelsEmptyCapabilityDoesNotQueryUpstream(t *testing.T) {
	p := &modelsBackendStub{key: prefaceKey(), response: &ModelHTTPResponse{StatusCode: 200, Body: []byte(`{"models":[{"name":"models/phantom"}]}`)}}
	c, w := modelsContext()
	NewModelsHandler(p, &modelsCatalogStub{}).GeminiV1BetaListModels(c)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"models":[]}`, w.Body.String())
	require.Empty(t, p.paths)
}

// TestGeminiModelsUseUnifiedProtocolCapabilities mixes Responses-only,
// concrete Gemini-capable and wildcard candidates with Key mappings. The list
// contains the concrete Gemini model and its eligible exact alias, with no
// upstream query.
func TestGeminiModelsUseUnifiedProtocolCapabilities(t *testing.T) {
	p := &modelsBackendStub{key: prefaceKey(), selectErr: errors.New("must not select an upstream"), result: routing.RequestableModelsResult{Models: []routing.RequestableModel{
		{ID: "gpt-5.4", Protocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}},
		{ID: "gemini-2.5-flash", Protocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent, protocol.ProtocolOpenAIResponses}},
		{ID: "gemini-*", Protocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}},
	}}}
	p.key.ModelMapping = map[string]string{"my-model": "gemini-2.5-flash", "hidden": "gpt-5.4", "wild-*": "gemini-2.5-flash"}
	c, w := modelsContext()
	NewModelsHandler(p, &modelsCatalogStub{}).GeminiV1BetaListModels(c)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"models":[{"name":"models/gemini-2.5-flash"},{"name":"models/my-model","displayName":"my-model"}]}`, w.Body.String())
	require.Empty(t, p.paths)
}

// TestGeminiModelGetRequiresRequestableModel requests known, unknown and
// unsafe model URL names. Their statuses distinguish available resources,
// missing eligibility and invalid segments, and no case queries upstream
// model resources.
func TestGeminiModelGetRequiresRequestableModel(t *testing.T) {
	for _, name := range []string{"known", "unknown", "bad/model"} {
		t.Run(name, func(t *testing.T) {
			p := &modelsBackendStub{key: prefaceKey(), result: routing.RequestableModelsResult{Models: []routing.RequestableModel{{ID: "known", Protocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}}}}}
			c, w := modelsContext()
			c.Params = gin.Params{{Key: "model", Value: "/" + name}}
			NewModelsHandler(p, &modelsCatalogStub{}).GeminiV1BetaGetModel(c)
			want := map[string]int{"known": 200, "unknown": 404, "bad/model": 400}[name]
			require.Equal(t, want, w.Code)
			require.Empty(t, p.paths)
		})
	}
}

// TestGeminiModelsCompositePermissionsAndForcedPlatform combines a permitted
// Gemini binding with a text-only binding under forced Antigravity. List and
// resource lookup retain the permitted prefix, and platform forcing cannot
// bypass denied group protocol permission.
func TestGeminiModelsCompositePermissionsAndForcedPlatform(t *testing.T) {
	allowed := &routing.Group{ID: 1, Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}}
	disabled := &routing.Group{ID: 2, Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}}
	p := &modelsBackendStub{forced: "antigravity", key: &apikey.APIKey{IsComposite: true, User: &identity.User{ID: 7}, CompositeGroups: []apikey.APIKeyCompositeGroup{{GroupID: 1, Prefix: "mixed", Group: allowed}, {GroupID: 2, Prefix: "text", Group: disabled}}}, byGroup: map[int64]routing.RequestableModelsResult{1: {Models: []routing.RequestableModel{{ID: "gemini-2.5-flash", Protocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}}}}, 2: {Models: []routing.RequestableModel{{ID: "gpt-5.4", Protocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}}}}}}
	c, w := modelsContext()
	handler := NewModelsHandler(p, &modelsCatalogStub{})
	handler.GeminiV1BetaListModels(c)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "models/mixed/gemini-2.5-flash")
	require.NotContains(t, w.Body.String(), "models/text/")
	require.Equal(t, []string{"antigravity"}, p.resolvedPlatforms)
	c, w = modelsContext()
	c.Params = gin.Params{{Key: "model", Value: "/mixed/gemini-2.5-flash"}}
	handler.GeminiV1BetaGetModel(c)
	require.Equal(t, 200, w.Code)
	p.key = &apikey.APIKey{Group: disabled}
	c, w = modelsContext()
	handler.GeminiV1BetaListModels(c)
	require.Equal(t, 403, w.Code, "强制提供商平台不能绕过分组协议权限")
}

// TestGeminiListPropagatesAttributeError supplies failed catalogue resolution.
// The list endpoint returns unavailable so clients cannot mistake a configuration
// outage for a successfully resolved empty model list.
func TestGeminiListPropagatesAttributeError(t *testing.T) {
	p := &modelsBackendStub{key: prefaceKey(), result: routing.RequestableModelsResult{Restricted: true, Err: errors.New("attribute configuration unavailable")}}
	c, w := modelsContext()
	NewModelsHandler(p, &modelsCatalogStub{}).GeminiV1BetaListModels(c)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
}

// TestPersistentDiscovery checks that ordinary and Codex clients see only
// verified routes. A fixed group ceiling hides the preset for both clients.
func TestPersistentDiscovery(t *testing.T) {
	key := prefaceKey()
	key.Group.RoutingPolicy.Enabled = true
	key.Group.RoutingPolicy.FeaturesConfig = map[string]any{"allow_persistent": true}
	backend := &modelsBackendStub{key: key, result: routing.RequestableModelsResult{Models: []routing.RequestableModel{{ID: "gpt-6.3-astra", Persistent: true}}}}
	handler := NewModelsHandler(backend, astraCatalog{})
	list := func(agent string) string {
		c, w := modelsContext()
		c.Request.Header.Set("User-Agent", agent)
		handler.Models(c)
		return w.Body.String()
	}
	require.Contains(t, list(""), "supports_persistent_reasoning")
	require.NotContains(t, list("codex_cli_rs/0.112.0"), "supports_persistent_reasoning")
	backend.result.Models[0].CodexPersistent = true
	require.NotContains(t, list("codex_cli_rs/0.112.0"), "supports_persistent_reasoning")
	key.Group.RoutingPolicy.FeaturesConfig = map[string]any{"allow_codex_persistent": true}
	require.NotContains(t, list(""), "supports_persistent_reasoning")
	require.Contains(t, list("codex_cli_rs/0.112.0"), "supports_persistent_reasoning")
	key.Group.MaxReasoningEffort = "max"
	require.NotContains(t, list("codex_cli_rs/0.112.0"), "supports_persistent_reasoning")
	require.NotContains(t, list(""), "supports_persistent_reasoning")
}
