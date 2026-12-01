package gemini

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// executeSink records synchronous test output and can block or fail its first
// payload.
type executeSink struct {
	// body and events are written by synchronous Emit calls. Tests inspect both
	// after Execute returns or the done channel joins its goroutine.
	body   bytes.Buffer           // captured successful output bytes
	events []upstream.OutputEvent // copied successful sink events
	// first, resume, and once coordinate the first data emission with the
	// assertion goroutine. The test closes resume after confirming Execute is
	// blocked by synchronous sink backpressure.
	first  chan struct{} // first payload arrival notification
	resume chan struct{} // first payload continuation gate
	once   atomic.Bool   // first arrival notification guard
	fail   bool          // forced payload failure flag
}

// Begin accepts response metadata while leaving this fixture focused on
// payload output.
func (s *executeSink) Begin(upstream.OutputHead) error { return nil }

// Emit optionally blocks the first nonempty payload, then records copied event
// data and body bytes. fail returns the fixture disconnect error after the
// gate; tests join Execute before reading accumulated output.
//
// The atomic guard emits one arrival notification even if the adapter produces
// several frames. Waiting happens inside synchronous sink delivery so the test
// can prove Execute has not completed before output is released. Retained data
// is cloned because converters can reuse buffers after a successful write.
func (s *executeSink) Emit(event upstream.OutputEvent) error {
	// Signal the first payload before waiting on its release gate so the
	// assertion can observe an active synchronous write and verify Execute
	// remains blocked.
	if len(event.Data) > 0 && s.first != nil && s.once.CompareAndSwap(false, true) {
		close(s.first)
		<-s.resume
	}
	if s.fail {
		return errors.New("downstream closed")
	}
	event.Data = bytes.Clone(event.Data)
	s.events = append(s.events, event)
	_, _ = s.body.Write(event.Data)
	return nil
}

// localTarget builds a one-attempt local target with conversion callbacks and
// response-close counting for clientKind ("native", "messages", "chat", "responses").
func localTarget(t *testing.T, server *httptest.Server, clientKind string, stream bool, closes *atomic.Int32) (*Target, upstream.AttemptInput) {
	t.Helper()
	mode := ConvertedResponse
	proto := protocol.ProtocolAnthropicMessages
	reqBody := []byte(`{"model":"gemini-fixture","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)
	switch clientKind {
	case "native":
		mode = NativeResponse
		proto = protocol.ProtocolGeminiGenerateContent
		reqBody = []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	case "chat":
		proto = protocol.ProtocolOpenAIChatCompletions
		if stream {
			reqBody = []byte(`{"model":"gemini-fixture","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)
		} else {
			reqBody = []byte(`{"model":"gemini-fixture","messages":[{"role":"user","content":"hi"}]}`)
		}
	case "responses":
		proto = protocol.ProtocolOpenAIResponses
		reqBody = []byte(`{"model":"gemini-fixture","input":"hi"}`)
	}

	target := &Target{
		ProviderID: 41,
		Model:      "gemini-fixture",
		Mode:       mode,
		Exchange: ExchangeOptions{
			MaxRetries:      1,
			RequestIDHeader: "x-request-id",
			Build: func(ctx context.Context) (*http.Request, string, error) {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader(`{"contents":[]}`))
				return req, "x-request-id", err
			},
			Do: func(req *http.Request) (*http.Response, error) {
				res, err := server.Client().Do(req)
				if res != nil {
					res.Body = &executeBody{ReadCloser: res.Body, closes: closes}
				}
				return res, err
			},
			CheckPolicy: func(_ context.Context, res *http.Response) (bool, *http.Response) { return false, res },
			ShouldRetry: func(int) bool { return false },
			ReadError:   func(res *http.Response) []byte { body, _ := io.ReadAll(res.Body); return body },
			Observe:     func(ExchangeNotice) {},
			SetError:    func(int, string, string) {},
			Sanitize:    func(s string) string { return s },
			Message:     func(b []byte) string { return string(b) },
			Detail:      func([]byte) string { return "" },
			BuildError:  func(err error) error { return err },
			FinalError:  errors.New,
		},
		Response: ResponseOptions{
			ReadBody: io.ReadAll,
			WriteHeaders: func(dst, src http.Header) {
				for key, values := range src {
					dst[key] = append([]string(nil), values...)
				}
			},
			ObserveImages: func([]byte) {},
			ReverseTools:  func(b []byte) []byte { return b },
			GoogleError:   func(_ int, m string) error { return errors.New(m) },
		},
	}
	if mode == ConvertedResponse {
		ex, err := convert.NewExchange(reqBody, convert.Options{
			Route: convert.Route{
				Client:   proto,
				Upstream: protocol.ProtocolGeminiGenerateContent,
			},
			ClientModel: "gemini-fixture",
		})
		require.NoError(t, err)
		target.Converted = ConvertedOptions{Exchange: ex}
	}
	return target, upstream.AttemptInput{
		Target:        target,
		Protocol:      proto,
		Stream:        stream,
		ResponseModel: "gemini-fixture",
		Body:          reqBody,
	}
}

// TestExecuteGeminiNonStreamObservedZero returns visible content with explicit
// zero usage across all four client representations. It checks usage presence,
// semantic output, observed model, request ID, lifecycle/body release, and
// retained native payload bytes.
func TestExecuteGeminiNonStreamObservedZero(t *testing.T) {
	for _, kind := range []string{"messages", "native", "chat", "responses"} {
		t.Run(kind, func(t *testing.T) {
			payload := `{"modelVersion":"gemini-runtime","candidates":[{"content":{"parts":[{"text":"visible"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":0,"candidatesTokenCount":0},"future":{"preserve":true}}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("x-request-id", "gemini-request")
				_, _ = io.WriteString(w, payload)
			}))
			defer server.Close()
			var closes, releases atomic.Int32
			target, input := localTarget(t, server, kind, false, &closes)
			target.Enter = func() (func(), error) { return func() { releases.Add(1) }, nil }
			sink := &executeSink{}
			result, err := (Executor{}).Execute(context.Background(), input, sink)
			require.NoError(t, err)
			require.True(t, result.HasUsage)
			require.True(t, result.Served)
			require.Nil(t, result.Timings.TTFTMs())
			require.Zero(t, result.Usage.InputTokens)
			require.Equal(t, "gemini-request", result.RequestID)
			require.Equal(t, "gemini-runtime", result.UpstreamResponseModel)
			require.Contains(t, sink.body.String(), "visible")
			require.EqualValues(t, 1, closes.Load())
			require.EqualValues(t, 1, releases.Load())
			require.True(t, sink.events[len(sink.events)-1].Semantic)
			if kind == "native" {
				require.Equal(t, payload, sink.body.String())
			}
		})
	}
}

// TestExecuteGeminiStreamingProgressAndPartial blocks the first sink emission
// while a complete or truncated upstream stream is available. It checks
// synchronous backpressure, progressive output, retained observed usage/model
// on read failure, and final response closing.
func TestExecuteGeminiStreamingProgressAndPartial(t *testing.T) {
	for _, kind := range []string{"messages", "native", "chat", "responses"} {
		for _, partial := range []bool{false, true} {
			t.Run(fmt.Sprintf("kind=%s/partial=%v", kind, partial), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					if partial {
						w.Header().Set("Content-Length", "10000")
					}
					_, _ = io.WriteString(w, "data: {\"usageMetadata\":{\"promptTokenCount\":100,\"cachedContentTokenCount\":60}}\n\n")
					_ = http.NewResponseController(w).Flush()
					_, _ = io.WriteString(w, "data: {\"modelVersion\":\"gemini-runtime\",\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"visible\"}]}}],\"usageMetadata\":{\"candidatesTokenCount\":1}}\n\n")
					if !partial {
						_, _ = io.WriteString(w, "data: {\"modelVersion\":\"gemini-runtime\",\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"cachedContentTokenCount\":null,\"candidatesTokenCount\":3}}\n\ndata: [DONE]\n\n")
					}
				}))
				defer server.Close()
				var closes atomic.Int32
				_, input := localTarget(t, server, kind, true, &closes)
				sink := &executeSink{first: make(chan struct{}), resume: make(chan struct{})}
				done := make(chan struct{})
				var result upstream.AttemptResult
				var runErr error
				// Run Execute separately while the sink blocks its first payload; result
				// and error are read after done closes to join the worker.
				go func() {
					result, runErr = (Executor{}).Execute(context.Background(), input, sink)
					close(done)
				}()
				select {
				case <-sink.first:
				case <-time.After(3 * time.Second):
					t.Fatal("failed to observe progressive output")
				}
				select {
				case <-done:
					t.Fatal("synchronous backpressure did not hold Execute")
				default:
				}
				close(sink.resume)
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("stream did not finish")
				}
				if partial {
					require.Error(t, runErr)
					require.Equal(t, "gemini-runtime", result.UpstreamResponseModel)
					require.Equal(t, 1, result.Usage.OutputTokens)
				} else {
					require.NoError(t, runErr)
					require.Equal(t, "gemini-runtime", result.UpstreamResponseModel)
					require.Equal(t, 3, result.Usage.OutputTokens)
				}
				require.True(t, result.HasUsage)
				require.Equal(t, 40, result.Usage.InputTokens)
				require.Equal(t, 60, result.Usage.CacheReadInputTokens)
				require.True(t, result.Served)
				require.Nil(t, result.Timings.TTFTMs())
				require.Contains(t, sink.body.String(), "visible")
				require.EqualValues(t, 1, closes.Load())
				semantic := false
				for _, event := range sink.events {
					semantic = semantic || event.Semantic
					if strings.Contains(string(event.Data), "promptTokenCount\":100") {
						require.False(t, event.Semantic)
					}
				}
				require.True(t, semantic)
			})
		}
	}
}

// TestExecuteGeminiUsageAuditRetainsCompletionAndCounterEvidence runs native
// and converted attempts with sparse usage, terminal data, and transport
// truncation. The bounded audit must record the upstream completion separately
// from EOF and billing while keeping response content out of its fields.
func TestExecuteGeminiUsageAuditRetainsCompletionAndCounterEvidence(t *testing.T) {
	const first = `{"candidates":[{"content":{"parts":[{"text":"private-fixture-response"}]}}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":60,"totalTokenCount":110}}`
	const nullCache = `{"usageMetadata":{"candidatesTokenCount":10,"cachedContentTokenCount":null}}`
	const missingCache = `{"usageMetadata":{"candidatesTokenCount":10}}`
	const terminal = `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"cachedContentTokenCount":0}}`
	for _, tc := range []struct {
		name     string // response scenario label
		client   string // gateway client protocol fixture
		stream   bool   // streaming client output
		terminal bool   // upstream terminal present
		truncate bool   // transport incomplete at EOF
	}{
		{name: "buffered completion", client: "native", terminal: true},
		{name: "stream before completion", client: "responses", stream: true, truncate: true},
		{name: "stream after completion", client: "responses", stream: true, terminal: true, truncate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			firstFrame := first
			if tc.client == "native" {
				firstFrame = strings.Replace(first, `"totalTokenCount":110`, `"totalTokenCount":"private-fixture-counter"`, 1)
			}
			payload := "data: " + firstFrame + "\n\n" +
				strings.Repeat("data: "+nullCache+"\n\n", 8) + "data: " + missingCache + "\n\n"
			if tc.terminal {
				payload += "data: " + terminal + "\n\n"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Request-Id", "upstream-gemini")
				if tc.truncate {
					w.Header().Set("Content-Length", strconv.Itoa(len(payload)+1))
				}
				_, _ = io.WriteString(w, payload)
			}))
			defer server.Close()

			logPath := filepath.Join(t.TempDir(), "usage.log")
			config := zap.NewProductionConfig()
			config.OutputPaths = []string{logPath}
			logger, err := config.Build()
			require.NoError(t, err)
			ctx := logging.IntoContext(t.Context(), logger)
			ctx = context.WithValue(ctx, telemetry.RequestID, "local-gemini")
			var closes atomic.Int32
			target, input := localTarget(t, server, tc.client, tc.stream, &closes)
			target.UpstreamStream = true
			result, err := (Executor{}).Execute(ctx, input, &executeSink{})
			if tc.terminal {
				require.NoError(t, err)
				require.Equal(t, 100, result.Usage.InputTokens)
				require.Zero(t, result.Usage.CacheReadInputTokens)
			} else {
				require.Error(t, err)
				require.Equal(t, 40, result.Usage.InputTokens)
				require.Equal(t, 60, result.Usage.CacheReadInputTokens)
			}
			require.Equal(t, 10, result.Usage.OutputTokens)
			require.EqualValues(t, 1, closes.Load())

			require.NoError(t, logger.Sync())
			encoded, err := os.ReadFile(logPath)
			require.NoError(t, err)
			var entries []gjson.Result
			for line := range strings.SplitSeq(string(encoded), "\n") {
				entry := gjson.Parse(line)
				if entry.Get("msg").String() == "Gemini usage observation" {
					entries = append(entries, entry)
				}
			}
			require.Len(t, entries, 1)
			audit := entries[0]
			require.Equal(t, "audit.gemini_usage", audit.Get("component").String())
			require.Equal(t, "local-gemini", audit.Get("request_id").String())
			require.Equal(t, "upstream-gemini", audit.Get("upstream_request_id").String())
			require.Equal(t, int64(41), audit.Get("provider_id").Int())
			require.Equal(t, int64(result.Usage.CacheReadInputTokens), audit.Get("cache_read_tokens").Int())
			require.Equal(t, !tc.terminal, audit.Get("upstream_failed").Bool())
			read := audit.Get("usage_observation")
			require.Equal(t, int64(len(payload)), read.Get("bytes").Int())
			require.Equal(t, !tc.truncate, read.Get("eof").Bool())
			require.Equal(t, tc.truncate, read.Get("read_error").Bool())
			require.True(t, read.Get("stream").Bool())
			require.Equal(t, tc.terminal, read.Get("stream_completed").Bool())
			require.Equal(t, tc.terminal && tc.truncate, read.Get("tail_incomplete").Bool())
			require.Len(t, read.Get("samples").Array(), 8)
			counter := read.Get("samples.0.fields.totalTokenCount")
			if tc.client == "native" {
				require.Equal(t, "String", counter.Get("type").String())
				require.False(t, counter.Get("value").Exists())
			} else {
				require.Equal(t, "Number", counter.Get("type").String())
				require.Equal(t, "110", counter.Get("value").String())
			}
			require.Equal(t, int64(8), read.Get("cache_null").Int())
			require.Equal(t, int64(1), read.Get("cache_missing").Int())
			require.Equal(t, int64(1), read.Get("cache_positive").Int())
			if tc.terminal {
				require.Equal(t, int64(11), read.Get("last.frame").Int())
				require.Equal(t, int64(1), read.Get("cache_zero").Int())
				require.Equal(t, int64(1), read.Get("cache_resets").Int())
			} else {
				require.Equal(t, int64(10), read.Get("last.frame").Int())
				require.Zero(t, read.Get("cache_zero").Int())
			}
			require.NotContains(t, audit.Raw, "private-fixture")
		})
	}
}

// TestExecuteGeminiCountFallbackIsNotUsage exhausts a retryable native request
// with a configured token estimate. It checks the estimate is emitted
// separately while server-usage presence, semantic output, and billed counters
// remain unset.
func TestExecuteGeminiCountFallbackIsNotUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer server.Close()
	var closes atomic.Int32
	target, input := localTarget(t, server, "native", false, &closes)
	target.Exchange.ShouldRetry = func(int) bool { return true }
	target.Exchange.CountFallback = true
	target.Exchange.EstimateCount = func() int { return 17 }
	sink := &executeSink{}
	result, err := (Executor{}).Execute(context.Background(), input, sink)
	require.NoError(t, err)
	require.NotNil(t, result.EstimatedTokenCount)
	require.Equal(t, 17, *result.EstimatedTokenCount)
	require.False(t, result.HasUsage)
	require.False(t, result.Served)
	require.Zero(t, result.Usage.InputTokens)
	require.Contains(t, sink.body.String(), `"totalTokens":17`)
	require.EqualValues(t, 1, closes.Load())
}

// TestExecuteGeminiCancelledRequestDoesNotReachServer starts with a cancelled
// context and one allowed attempt. It checks no server request occurs,
// cancellation is reported, and the registered lifecycle entry is released.
func TestExecuteGeminiCancelledRequestDoesNotReachServer(t *testing.T) {
	var calls, closes, releases atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	target, input := localTarget(t, server, "native", false, &closes)
	target.Enter = func() (func(), error) { return func() { releases.Add(1) }, nil }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := (Executor{}).Execute(ctx, input, &executeSink{})
	require.Error(t, err)
	require.True(t, result.Cancelled)
	require.Zero(t, calls.Load())
	require.EqualValues(t, 1, releases.Load())
}
