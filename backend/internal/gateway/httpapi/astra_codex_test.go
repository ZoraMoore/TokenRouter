package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/video"
	"github.com/TokenFlux/TokenRouter/internal/gateway/video/openaivideo"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// TestCodexVideoLoop runs the real request builder and frame replay against
// a scripted upstream. Only a successful probe can upload bytes, and a failed
// third turn must preserve charges from every confirmed response exactly once.
func TestCodexVideoLoop(t *testing.T) {
	dir := os.Getenv("ASTRA_SAMPLE_DIR")
	if dir == "" {
		t.Skip("set ASTRA_SAMPLE_DIR to include MP4 replay")
	}
	sample, err := os.ReadFile(dir + "/clip.mp4")
	require.NoError(t, err)
	for _, scenario := range []string{"success", "missing", "failed", "duplicate", "blocked", "truncated", "no_usage", "no_frames", "passthrough"} {
		t.Run(scenario, func(t *testing.T) {
			db := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			store := video.NewLocalStore(t.TempDir(), db)
			key := &apikey.APIKey{ID: 3, UserID: 3, Key: "fixture", Group: &routing.Group{}}
			key.Group.RoutingPolicy.Enabled = true
			key.Group.RoutingPolicy.FeaturesConfig = map[string]any{"allow_astra_codex_video": true}
			owner := videoOwner(key)
			t.Setenv("ASTRA_VIDEO_ENABLED", "true")
			id, _, err := store.Upload(t.Context(), owner, bytes.NewReader(sample))
			require.NoError(t, err)
			body := fmt.Appendf(nil, `{"model":"gpt-6.3-astra","stream":false,"tools":[{"type":"video_read","execution":"server"}],"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"%s"},{"type":"input_text","text":"colors?"}]}]}`, id)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
			var probes, uploads, turns, views, moderated int
			c.Set(videoModeratorKey, openaivideo.FrameModeratorFunc(func(_ context.Context, images []string) error {
				moderated++
				require.Equal(t, []string{"data:image/jpeg;base64,QQ=="}, images)
				if scenario == "blocked" {
					return openaivideo.NewModerationError(403, "blocked")
				}
				return nil
			}))
			transport := &auxiliaryHTTPRecorder{}
			transport.onRequest = func(req *http.Request) (*http.Response, error) {
				require.True(t, upstream.HTTPUpstreamRedirectsDisabled(req.Context()))
				raw := transport.lastBody
				reply := func(data string) *http.Response {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(data))}
				}
				if req.Method == http.MethodPut {
					require.Empty(t, req.Header.Get("Authorization"))
					require.Equal(t, sample, raw)
					uploads++
					return reply(""), nil
				}
				require.Equal(t, "Bearer fixture", req.Header.Get("Authorization"))
				require.Equal(t, "workspace", req.Header.Get("ChatGPT-Account-ID"))
				switch req.URL.Path {
				case "/backend-api/ps/mcp":
					if req.Method == http.MethodDelete {
						return reply(""), nil
					}
					switch gjson.GetBytes(raw, "method").String() {
					case "tools/list":
						probes++
						if scenario == "missing" {
							return reply(`{"jsonrpc":"2.0","id":100,"result":{"tools":[]}}`), nil
						}
						return reply(`{"jsonrpc":"2.0","id":100,"result":{"tools":[{"name":"video_understanding.video_view"}]}}`), nil
					case "initialize":
						r := reply(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}}`)
						r.Header.Set("Mcp-Session-Id", "fixture")
						return r, nil
					case "notifications/initialized":
						return reply(""), nil
					case "tools/call":
						if scenario == "no_frames" {
							views++
							return reply(`{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`), nil
						}
						views++
						return reply(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"image/jpeg","data":"QQ=="}]}}`), nil
					}
				case "/backend-api/files":
					require.Equal(t, 1, probes)
					return reply(`{"file_id":"file_abc","upload_url":"https://fixture.blob.core.windows.net/media/test"}`), nil
				case "/backend-api/files/file_abc/uploaded":
					return reply(`{"status":"success","download_url":"https://files.oaiusercontent.com/fixture"}`), nil
				case "/backend-api/codex/responses":
					turns++
					require.Equal(t, 1, uploads)
					require.NotContains(t, string(raw), id)
					require.Equal(t, "function", gjson.GetBytes(raw, "tools.0.type").String())
					if turns > 1 {
						require.Contains(t, string(raw), "data:image/jpeg;base64,QQ==")
					}
					status := "completed"
					num := turns
					output := fmt.Sprintf(`[{"type":"function_call","name":"video_read","call_id":"call_%d","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}]`, turns)
					if turns == 3 {
						output = `[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"fixture answer"}]}]`
						if scenario == "failed" {
							status = "failed"
						}
						if scenario == "duplicate" {
							num = 2
						}
					}
					event := fmt.Sprintf(`{"type":"response.%s","response":{"id":"resp_%d","status":"%s","output":%s,"usage":{"input_tokens":10,"output_tokens":3,"input_tokens_details":{"cached_tokens":2}}}}`, status, num, status, output)
					if turns == 3 && scenario == "truncated" {
						return reply("data: " + strings.Replace(event, "response.completed", "response.in_progress", 1) + "\n\n"), nil
					}
					if turns == 3 && scenario == "no_usage" {
						return nil, io.ErrUnexpectedEOF
					}
					return reply("data: " + event + "\n\n"), nil
				}
				t.Fatalf("unexpected fixture path %s", req.URL.Path)
				return nil, nil
			}
			svc := newResponsesFixture(responsesFixtureInputs{transport: transport})
			target := &gatewayprovider.ExecutionProvider{Record: provider.Record{ID: 15, Platform: "openai", Type: "oauth", LoadLocation: time.LoadLocation, Concurrency: 1, Credentials: map[string]any{"chatgpt_account_id": "workspace", "access_token": "fixture"}, Extra: map[string]any{}}}
			if scenario == "passthrough" {
				target.Record.Extra["openai_passthrough"] = true
			}
			c.Set("gateway_effective_key", key)
			c.Set("api_key", key)
			c.Set("astra_video_store", store)
			ctx := requeststate.WithAstraCapability(t.Context(), requeststate.VideoCapability)
			c.Request = c.Request.WithContext(ctx)
			res, err := svc.Forward(ctx, c, target, body)
			t.Logf("probes=%d uploads=%d turns=%d reads=%d error=%v", probes, uploads, turns, views, err)
			require.Equal(t, 1, probes)
			if scenario == "missing" {
				require.ErrorIs(t, err, openaivideo.ErrVideoToolUnsupported)
				require.Nil(t, res)
				require.Zero(t, uploads)
				require.False(t, w.Flushed)
				return
			}
			if scenario == "success" || scenario == "passthrough" {
				require.NoError(t, err)
				require.Equal(t, 200, w.Code)
				require.Equal(t, int64(30), gjson.Get(w.Body.String(), "usage.input_tokens").Int())
				require.Equal(t, int64(1), gjson.Get(w.Body.String(), "output.0.frames.count").Int())
				require.NotContains(t, w.Body.String(), "data:image")
			} else {
				require.Error(t, err)
			}
			require.NotNil(t, res)
			charged := 3
			if scenario == "duplicate" || scenario == "no_usage" {
				charged = 2
			}
			if scenario == "blocked" {
				charged = 1
				require.Equal(t, 403, w.Code)
			}
			if scenario == "no_frames" {
				charged = 1
			}
			require.Len(t, res.VideoTurns, charged)
			require.Equal(t, charged*10, res.Usage.InputTokens)
			require.Equal(t, charged*3, res.Usage.OutputTokens)
			require.Equal(t, charged*2, res.Usage.CacheReadInputTokens)
			require.Equal(t, 1, uploads)
			require.Equal(t, min(2, charged), views)
			if scenario == "no_frames" {
				require.Zero(t, moderated)
			} else {
				require.Equal(t, views, moderated)
			}
			require.True(t, c.GetBool(videoBoundKey))
		})
	}
}

// TestVideoResponseStopsAtTerminal verifies sparse terminal reconstruction.
// A replayed terminal after the first response must not replace its usage,
// and a partial event alone may supply usage but cannot complete inference.
func TestVideoResponseStopsAtTerminal(t *testing.T) {
	lease := openaivideo.NewStore().NewWorkingLease()
	defer lease.ReleaseAll()
	stream := "data: " + `{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}` + "\n\n" +
		"data: " + `{"type":"response.completed","response":{"id":"resp_A","status":"completed","output":[],"usage":{"input_tokens":17}}}` + "\n\n" +
		"data: " + `{"type":"response.completed","response":{"id":"resp_B","usage":{"input_tokens":71}}}` + "\n\n"
	result, err := readVideoResponse(strings.NewReader(stream), lease)
	require.NoError(t, err)
	require.Equal(t, "resp_A", gjson.GetBytes(result, "id").String())
	require.Equal(t, int64(17), gjson.GetBytes(result, "usage.input_tokens").Int())
	require.Equal(t, "done", gjson.GetBytes(result, "output.0.content.0.text").String())
}
