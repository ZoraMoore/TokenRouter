package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func identityTestAccount(mode string) *Account {
	return &Account{ID: 77, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "test-token", "chatgpt_account_id": "test-account"},
		Extra:       map[string]any{codexFingerprintModeExtraKey: mode, codexFingerprintSeedExtraKey: "11111111-1111-4111-8111-111111111111"}}
}

// 同一请求的别名、嵌套元数据与头体必须一致；独立缓存键仍保持独立。
func TestCodexIdentityProjectionHTTPParity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"off", "device", "session", "full"} {
		for _, passthrough := range []bool{false, true} {
			for _, cacheKey := range []string{"body-session", "independent-cache"} {
				t.Run(mode+"/"+map[bool]string{false: "map", true: "raw"}[passthrough]+"/"+cacheKey, func(t *testing.T) {
					account := identityTestAccount(mode)
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					c.Set("api_key", &APIKey{ID: 42})
					metadata := map[string]any{}
					embedded := map[string]any{}
					for _, group := range codexIdentityAliases {
						for _, name := range group.names {
							c.Request.Header.Set(name, "header-"+name)
							metadata[name] = "body-" + name
							embedded[name] = "embedded-" + name
						}
					}
					c.Request.Header.Set("session-id", "header-session")
					metadata["session_id"] = "body-session"
					encoded, err := json.Marshal(embedded)
					require.NoError(t, err)
					metadata[openAIWSTurnMetadataHeader] = string(encoded)
					c.Request.Header.Set(openAIWSTurnMetadataHeader, string(encoded))
					input := json.RawMessage(`[ { "type": "message", "role": "user", "content": "verbatim" } ]`)
					original := map[string]any{"model": "gpt-5.4", "input": input, "client_metadata": metadata, "prompt_cache_key": cacheKey}
					body, err := json.Marshal(original)
					require.NoError(t, err)
					svc := &OpenAIGatewayService{}
					_, err = svc.prepareCodexAccountIdentitySource(context.Background(), c, account)
					require.NoError(t, err)
					if passthrough {
						beforeInput := gjson.GetBytes(body, "input").Raw
						body, _, err = applyCodexAccountIdentityClientMetadataRaw(body, account, 42, c)
						require.NoError(t, err)
						require.Equal(t, beforeInput, gjson.GetBytes(body, "input").Raw)
					} else {
						require.True(t, applyCodexAccountIdentityClientMetadataMap(original, account, 42, c))
						body, err = json.Marshal(original)
						require.NoError(t, err)
					}
					ids := resolveCodexFingerprintIDsFromRequest(account, c.Request.Header)
					stageCodexFingerprintIDs(c, ids)
					body, _, err = applyCodexFingerprintClientMetadataRaw(body, ids)
					require.NoError(t, err)
					build := func() *http.Request {
						var req *http.Request
						var err error
						if passthrough {
							req, err = svc.buildUpstreamRequestOpenAIPassthrough(context.Background(), c, account, body, "token")
						} else {
							req, err = svc.buildUpstreamRequest(context.Background(), c, account, body, "token", true, cacheKey, true)
						}
						require.NoError(t, err)
						return req
					}
					first, retry := build(), build()
					require.Equal(t, first.Header, retry.Header)
					require.Equal(t, first.Header.Get("session_id"), gjson.GetBytes(body, "client_metadata.session_id").String())
					_, err = uuid.Parse(first.Header.Get("session_id"))
					require.NoError(t, err)
					var bodyMeta map[string]any
					require.NoError(t, json.Unmarshal([]byte(gjson.GetBytes(body, "client_metadata").Raw), &bodyMeta))
					var headerEmbedded map[string]any
					require.NoError(t, json.Unmarshal([]byte(first.Header.Get(openAIWSTurnMetadataHeader)), &headerEmbedded))
					bodyEmbedded := codexIdentityMetadata(bodyMeta)
					for _, group := range codexIdentityAliases {
						value := first.Header.Get(group.names[0])
						for _, name := range group.names {
							require.Equal(t, value, first.Header.Get(name), name)
							require.Equal(t, value, bodyMeta[name], name)
							require.Equal(t, value, headerEmbedded[name], name)
							require.Equal(t, value, bodyEmbedded[name], name)
						}
					}
					if cacheKey == "body-session" {
						require.Equal(t, first.Header.Get("session_id"), gjson.GetBytes(body, "prompt_cache_key").String())
					} else {
						require.NotEqual(t, first.Header.Get("session_id"), gjson.GetBytes(body, "prompt_cache_key").String())
					}
				})
			}
		}
	}
}

func TestCodexIdentityDeviceAndTenantIsolation(t *testing.T) {
	account := identityTestAccount("off")
	require.Equal(t, scopeCodexAccountIdentityValue(account, 1, "installation", "device"), scopeCodexAccountIdentityValue(account, 2, "installation", "device"))
	require.NotEqual(t, scopeCodexAccountIdentityValue(account, 1, "installation", "device-a"), scopeCodexAccountIdentityValue(account, 1, "installation", "device-b"))
	for _, kind := range []string{"session", "thread", "window", "turn", "prompt-cache"} {
		require.NotEqual(t, scopeCodexAccountIdentityValue(account, 1, kind, "same"), scopeCodexAccountIdentityValue(account, 2, kind, "same"), kind)
	}
}

// 使用真实 Images 转发入口和本地上游替身，确认提示词不再控制会话。
func TestCodexIdentityImagesSessionLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"off", "device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			account := identityTestAccount(mode)
			run := func(c *gin.Context, prompt, session string, key int64) (http.Header, []byte) {
				body, err := json.Marshal(map[string]any{"model": "gpt-image-2", "prompt": prompt})
				require.NoError(t, err)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
				c.Request.Header.Set("Content-Type", "application/json")
				if session != "" {
					c.Request.Header.Set("session-id", session)
				}
				c.Set("api_key", &APIKey{ID: key})
				upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"image_generation_call\",\"result\":\"aW1n\"}]}}\n\n"))}}
				svc := &OpenAIGatewayService{httpUpstream: upstream}
				parsed, err := svc.ParseOpenAIImagesRequest(c, body)
				require.NoError(t, err)
				_, err = svc.ForwardImages(context.Background(), c, account, body, parsed, "")
				require.NoError(t, err)
				require.Equal(t, upstream.lastReq.Header.Get("session_id"), gjson.GetBytes(upstream.lastBody, "client_metadata.session_id").String())
				require.False(t, gjson.GetBytes(upstream.lastBody, "prompt_cache_key").Exists())
				return upstream.lastReq.Header, upstream.lastBody
			}
			newContext := func() *gin.Context { c, _ := gin.CreateTestContext(httptest.NewRecorder()); return c }
			c := newContext()
			first, firstBody := run(c, "cat", "", 1)
			retry, retryBody := run(c, "cat", "", 1)
			require.Equal(t, first.Get("session_id"), retry.Get("session_id"))
			require.Equal(t, gjson.GetBytes(firstBody, "client_metadata.turn_id").String(), gjson.GetBytes(retryBody, "client_metadata.turn_id").String())
			unrelated, _ := run(newContext(), "cat", "", 1)
			explicit, _ := run(newContext(), "cat", "real-session", 1)
			differentPrompt, _ := run(newContext(), "dog", "real-session", 1)
			otherTenant, _ := run(newContext(), "cat", "real-session", 2)
			require.Equal(t, explicit.Get("session_id"), differentPrompt.Get("session_id"))
			if mode == "off" || mode == "device" {
				require.NotEqual(t, first.Get("session_id"), unrelated.Get("session_id"))
				require.NotEqual(t, explicit.Get("session_id"), otherTenant.Get("session_id"))
			}
			if mode == "session" {
				require.NotEqual(t, explicit.Get("thread-id"), otherTenant.Get("thread-id"))
			}
		})
	}
}

func TestCodexInjectedInstructionsHaveNoBrandMarkers(t *testing.T) {
	for _, text := range []string{openAICompatClaudeCodeTodoGuardText, codexImageGenerationBridgeText, codexSparkImageUnsupportedText} {
		require.NotContains(t, text, "sub2api")
	}
	body := map[string]any{"input": []any{map[string]any{"type": "message", "role": "user", "content": "hello"}}}
	require.True(t, appendOpenAICompatClaudeCodeTodoGuardToRequestBody(body))
	require.False(t, appendOpenAICompatClaudeCodeTodoGuardToRequestBody(body))
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	require.True(t, isOpenAICompatMessagesBridgeBody(encoded))
	typed := &apicompat.ResponsesRequest{Input: json.RawMessage(`[{"type":"message","role":"user","content":"hello"}]`)}
	require.True(t, appendOpenAICompatClaudeCodeTodoGuard(typed))
	require.False(t, appendOpenAICompatClaudeCodeTodoGuard(typed))
}

func TestCodexIdentityPassthroughCacheFallbackAndFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set("api_key", &APIKey{ID: 42})
	svc := &OpenAIGatewayService{}
	original := []byte(`{"model":"gpt-5.4","prompt_cache_key":"cache-fallback","input":[]}`)
	account := identityTestAccount("off")
	build := func(account *Account) string {
		_, err := svc.prepareCodexAccountIdentitySource(context.Background(), c, account)
		require.NoError(t, err)
		body, _, err := applyCodexAccountIdentityClientMetadataRaw(original, account, 42, c)
		require.NoError(t, err)
		req, err := svc.buildUpstreamRequestOpenAIPassthrough(context.Background(), c, account, body, "token")
		require.NoError(t, err)
		require.Equal(t, gjson.GetBytes(body, "prompt_cache_key").String(), req.Header.Get("session_id"))
		return req.Header.Get("session_id")
	}
	first := build(account)
	next := identityTestAccount("off")
	next.ID = 78
	next.Credentials["chatgpt_account_id"] = "other-upstream-account"
	require.NotEqual(t, first, build(next))
	require.Equal(t, first, build(account))
}

// 从转发入口验证快照确实被接入，而非只验证独立帮助函数。
func TestCodexIdentityForwardEntrypoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range []string{"responses", "passthrough", "messages", "chat"} {
		t.Run(route, func(t *testing.T) {
			account := identityTestAccount("off")
			body := []byte(`{"model":"gpt-5.4","stream":false,"input":[{"role":"user","content":"hello"}],"prompt_cache_key":"client-session","client_metadata":{"session_id":"client-session","window-id":"window"}}`)
			if route == "messages" {
				body = []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hello"}],"stream":false}`)
			}
			if route == "passthrough" {
				account.Extra["openai_passthrough"] = true
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+route, bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("session-id", "client-session")
			c.Request.Header.Set("session_id", "conflicting-session")
			c.Set("api_key", &APIKey{ID: 42})
			upstream := &httpUpstreamRecorder{err: errors.New("stop after local capture")}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			var err error
			switch route {
			case "messages":
				_, err = svc.ForwardAsAnthropic(context.Background(), c, account, body, "client-session", "gpt-5.4")
			case "chat":
				_, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, "client-session", "gpt-5.4")
			default:
				_, err = svc.Forward(context.Background(), c, account, body)
			}
			require.Error(t, err)
			require.NotNil(t, upstream.lastReq)
			session := upstream.lastReq.Header.Get("session_id")
			require.Equal(t, isolateOpenAIUpstreamSessionID(42, account, "client-session"), session)
			require.Equal(t, session, upstream.lastReq.Header.Get("session-id"))
			if route != "messages" {
				require.Equal(t, session, gjson.GetBytes(upstream.lastBody, "client_metadata.session_id").String())
				require.Equal(t, session, gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String())
			}
			require.NotContains(t, string(upstream.lastBody), "sub2api")
		})
	}
}

// 缺少会话头时仍从正文别名获取真实会话，不能让两个租户退化为同一个线程。
func TestCodexIdentitySessionModeTenantThreads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		t.Run(map[bool]string{false: "converted", true: "passthrough"}[passthrough], func(t *testing.T) {
			account := identityTestAccount("session")
			account.Extra["openai_passthrough"] = passthrough
			forward := func(key int64, session string) http.Header {
				payload := map[string]any{"model": "gpt-5.4", "stream": false, "input": []any{}, "client_metadata": map[string]any{"session-id": session}, "prompt_cache_key": session}
				body, err := json.Marshal(payload)
				require.NoError(t, err)
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
				c.Set("api_key", &APIKey{ID: key})
				upstream := &httpUpstreamRecorder{err: errors.New("stop after local capture")}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				_, err = svc.Forward(context.Background(), c, account, body)
				require.Error(t, err)
				require.NotNil(t, upstream.lastReq)
				sessionID := upstream.lastReq.Header.Get("session_id")
				require.Equal(t, sessionID, gjson.GetBytes(upstream.lastBody, "client_metadata.session-id").String())
				require.Equal(t, sessionID, gjson.GetBytes(upstream.lastBody, "client_metadata.session_id").String())
				require.Equal(t, sessionID, gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String())
				return upstream.lastReq.Header
			}
			first := forward(1, "shared-name")
			require.Equal(t, first.Get("thread-id"), forward(1, "shared-name").Get("thread-id"))
			require.NotEqual(t, first.Get("thread-id"), forward(2, "shared-name").Get("thread-id"))
			require.NotEqual(t, first.Get("thread-id"), forward(1, "new-session").Get("thread-id"))
		})
	}
}

func TestCodexIdentityPreservesIndependentConversation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("session-id", "session")
	c.Request.Header.Set("conversation_id", "conversation")
	c.Set("api_key", &APIKey{ID: 42})
	account := identityTestAccount("off")
	body := map[string]any{"client_metadata": map[string]any{"session_id": "session"}, "prompt_cache_key": "cache"}
	applyCodexAccountIdentityClientMetadataMap(body, account, 42, c)
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	svc := &OpenAIGatewayService{}
	req, err := svc.buildUpstreamRequest(context.Background(), c, account, encoded, "token", true, "cache", true)
	require.NoError(t, err)
	require.Equal(t, isolateOpenAIUpstreamSessionID(42, account, "session"), req.Header.Get("session_id"))
	require.Equal(t, isolateOpenAIUpstreamSessionID(42, account, "conversation"), req.Header.Get("conversation_id"))
	require.NotEqual(t, body["prompt_cache_key"], req.Header.Get("session_id"))
}
