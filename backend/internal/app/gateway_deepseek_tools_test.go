package app

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// gateway_deepseek_tools_test.go checks standalone tools against the assembled
// protocol laboratory and a local upstream. The response body, request count
// and completed billing record together distinguish a paid search from empty
// results and a rejected image.

// TestDeepSeekImageSearchHTTP exercises both gateway aliases through real
// request admission, scheduling, HTTP exchange and usage completion.
// A paid search records one fee, an empty result records zero, and a rejected
// image must leave no successful usage row.
func TestDeepSeekImageSearchHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, path, body, reply string
		status                  int
		cost                    float64
	}{
		{
			"text to images", "/v1/tools/search", `{"type":"text_to_image","query":"海报","count":50,"need_content":true}`,
			`{"type":"text_to_image","results":[{"image":{"url":"https://example.org/a?s=%2F","thumbnail_url":null},"content":[{"type":"text","text":"hello"},{"type":"image","img_url":"https://example.org/b","img_alt":"poster"}]},{"image":{"url":null},"content":[]}]}`, 200, 0.00075,
		},
		{
			"image only", "/tools/search", `{"type":"image_to_image","image":{"url":"https://example.org/a?x=%2B","region":{"x_min":0.2,"y_max":0.8}}}`,
			`{"type":"image_to_image","results":[]}`, 200, 0,
		},
		{
			"unavailable source", "/tools/search", `{"type":"image_to_image","image":{"url":"https://example.org/missing"}}`,
			`{"error":{"message":"invalid image","type":"invalid_request_error"}}`, 400, 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != tc.body || r.URL.Path != "/v1/tools/search" || r.Header.Get("Authorization") == "" {
					t.Error("unexpected search request")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer server.Close()
			protocols := []protocol.ProtocolID{protocol.ProtocolDeepSeekSearch}
			lab := newProtocolLabRouter(t, labOptions{PriceCatalog: marketplaceDeepSeekToolCatalog{}, AllowedProtocols: protocols, Providers: []labProvider{{
				ID: 701, Platform: capability.PlatformDeepseek, Type: capability.ProviderTypeAPIKey, BaseURL: server.URL, EnabledProtocols: protocols,
			}}})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+lab.APIKey)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			lab.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code)
			require.Equal(t, tc.reply, rec.Body.String())
			require.EqualValues(t, 1, calls.Load())
			logs := lab.UsageLogs()
			if tc.status != http.StatusOK {
				require.Empty(t, logs)
				return
			}
			require.Len(t, logs, 1)
			require.Equal(t, "deepseek-search", logs[0].Model)
			require.EqualValues(t, 701, logs[0].ProviderID)
			require.Zero(t, logs[0].ImageCount)
			require.InDelta(t, tc.cost, logs[0].TotalCost, 1e-10)
		})
	}
}

// TestDeepSeekToolUnitsHTTP verifies request encoding and billing across the
// native tool routes. A copied multipart boundary, UTF-8 character count,
// elapsed audio duration, or page count must survive the complete exchange.
func TestDeepSeekToolUnitsHTTP(t *testing.T) {
	for _, tc := range []struct {
		route string              // gateway request path
		proto protocol.ProtocolID // enabled native tool
		body  string              // JSON payload or file name
		reply string              // successful upstream output
		cost  float64             // charge before group multipliers
	}{
		{"/tools/search", protocol.ProtocolDeepSeekSearch, `{"query":"docs"}`, `{"results":[{"title":"doc"}]}`, 0.00075},
		{"/v1/tools/fetch", protocol.ProtocolDeepSeekFetch, `{"url":"https://example.org/doc"}`, `{"content":"hello"}`, 0.00075},
		{"/v1/tools/ocr", protocol.ProtocolDeepSeekOCR, "sample.png", `{"page_count":3}`, 0.225 * 3 / 1000},
		{"/tools/tts", protocol.ProtocolDeepSeekTTS, `{"text":"你好世界","voice_id":"stella"}`, "RIFF-test-WAVE", 0.45 * 4 / 10000},
		{"/tools/asr", protocol.ProtocolDeepSeekASR, "sample.wav", `{"text":"transcript","duration_ms":1800000}`, 0.116 / 2},
		{"/v1/alpha/search", protocol.ProtocolAlphaSearch, `{"model":"deepseek-chat","commands":{"search_query":[{"q":"docs"}]}}`, `{"results":[{"title":"docs"}],"usage":{"server_tool_use":{"tool_search":1,"tool_fetch":2}}}`, 3 * 0.00075},
	} {
		t.Run(string(tc.proto), func(t *testing.T) {
			contentType, body := "application/json", []byte(tc.body)
			if tc.proto == protocol.ProtocolDeepSeekOCR || tc.proto == protocol.ProtocolDeepSeekASR {
				var buf bytes.Buffer
				writer := multipart.NewWriter(&buf)
				if tc.proto == protocol.ProtocolDeepSeekOCR {
					require.NoError(t, writer.WriteField("purpose", "rich_layout_recognition"))
				}
				file, err := writer.CreateFormFile("file", tc.body)
				require.NoError(t, err)
				_, err = file.Write([]byte("fixture"))
				require.NoError(t, err)
				require.NoError(t, writer.Close())
				contentType, body = writer.FormDataContentType(), buf.Bytes()
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				raw, err := io.ReadAll(r.Body)
				if err != nil || r.Header.Get("Authorization") == "" {
					t.Error("missing upstream request identity or unreadable body")
				}
				if tc.proto == protocol.ProtocolAlphaSearch {
					if r.URL.Path != "/alpha/search" {
						t.Error("unexpected upstream Alpha Search path")
					}
				} else if !bytes.Equal(raw, body) || r.Header.Get("Content-Type") != contentType || r.URL.Path != "/v1"+strings.TrimPrefix(tc.route, "/v1") {
					t.Error("tool route, content type or body changed")
				}
				if tc.proto == protocol.ProtocolDeepSeekTTS {
					w.Header().Set("Content-Type", "audio/wav")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer server.Close()
			protocols := []protocol.ProtocolID{tc.proto}
			lab := newProtocolLabRouter(t, labOptions{PriceCatalog: marketplaceDeepSeekToolCatalog{}, AllowedProtocols: protocols, Providers: []labProvider{{
				ID: 702, Platform: capability.PlatformDeepseek, Type: capability.ProviderTypeAPIKey, BaseURL: server.URL, EnabledProtocols: protocols,
			}}})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.route, bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+lab.APIKey)
			req.Header.Set("Content-Type", contentType)
			rec := httptest.NewRecorder()
			lab.ServeHTTP(rec, req)
			require.EqualValues(t, 1, calls.Load(), "gateway status %d", rec.Code)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, tc.reply, rec.Body.String())
			logs := lab.UsageLogs()
			require.Len(t, logs, 1)
			require.EqualValues(t, 702, logs[0].ProviderID)
			require.InDelta(t, tc.cost, logs[0].TotalCost, 1e-10)
		})
	}
}

// TestDeepSeekToolGroupAndProviderGates sends a model-less request with
// either missing group permission or missing provider capability. Neither
// rejection may reach a different tool or create a usage record.
func TestDeepSeekToolGroupAndProviderGates(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	for _, tc := range []struct {
		group, provider protocol.ProtocolID
		want            int
	}{
		{protocol.ProtocolDeepSeekFetch, protocol.ProtocolDeepSeekSearch, http.StatusForbidden},
		{protocol.ProtocolDeepSeekSearch, protocol.ProtocolDeepSeekFetch, http.StatusServiceUnavailable},
	} {
		lab := newProtocolLabRouter(t, labOptions{AllowedProtocols: []protocol.ProtocolID{tc.group}, Providers: []labProvider{{
			ID: 703, Platform: capability.PlatformDeepseek, Type: capability.ProviderTypeAPIKey, BaseURL: server.URL, EnabledProtocols: []protocol.ProtocolID{tc.provider},
		}}})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/tools/search", strings.NewReader(`{"query":"test"}`))
		req.Header.Set("Authorization", "Bearer "+lab.APIKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		lab.ServeHTTP(rec, req)
		require.Zero(t, calls.Load())
		require.Empty(t, lab.UsageLogs())
		require.Equal(t, tc.want, rec.Code)
	}
}

// TestDeepSeekSearchRejectsAmbiguousImages exercises inline and URL field
// names on both public aliases. The gateway must fail before contacting
// the upstream or creating a successful usage record.
func TestDeepSeekSearchRejectsAmbiguousImages(t *testing.T) {
	var calls atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer local.Close()
	protocols := []protocol.ProtocolID{protocol.ProtocolDeepSeekSearch}
	lab := newProtocolLabRouter(t, labOptions{AllowedProtocols: protocols, Providers: []labProvider{{
		ID: 704, Platform: capability.PlatformDeepseek, Type: capability.ProviderTypeAPIKey, BaseURL: local.URL, EnabledProtocols: protocols,
	}}})
	for _, path := range []string{"/tools/search", "/v1/tools/search"} {
		for _, body := range []string{
			`{"type":"image_to_image","image":{"url":"https://example.org/a","URL":"https://example.org/b"}}`,
			`{"type":"image_to_image","image":{"url":"https://example.org/a","region":{"x_min":0.1,"X_MIN":0.2}}}`,
			`{"type":"image_to_image","image":{"base64":"invalid-inline-fixture"}}`,
		} {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+lab.APIKey)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			lab.ServeHTTP(rec, req)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.NotContains(t, rec.Body.String(), "invalid-inline-fixture")
		}
	}
	require.Zero(t, calls.Load())
	require.Empty(t, lab.UsageLogs())
}
