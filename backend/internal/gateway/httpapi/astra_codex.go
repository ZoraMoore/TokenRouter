package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/openaiforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/video"
	"github.com/TokenFlux/TokenRouter/internal/gateway/video/openaivideo"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// astra_codex.go adapts the upstream video loop to the ordinary Responses
// executor. The gateway owns the provider slot, authorization, group policy
// and billing key for the entire exchange. The connector owns video reads
// and passes each synthesized turn through the selected provider's normal
// request transformation and authentication path.
//
// Each internal response stays private until the connector accepts a final
// answer. The ledger observes a response once, before parsing its tool calls.
// This keeps confirmed charges available on later read or transport failure.
// No intermediate response can independently trigger settlement or a retry.

// The first marker is installed after authentication. The second is set only
// if the connector can no longer safely change its upstream provider.
const (
	videoModeratorKey     = "astra_frame_moderator"
	videoBoundKey         = "astra_video_bound"
	maxVideoResponseBytes = 8 << 20
)

// videoTransform retains ordinary Codex policy without injecting an unrelated image generation tool.
type videoTransform struct {
	openAIForwardTransformAdapter // selected account's ordinary policy
}

// videoLedger belongs to a single parent request and provider. Each response
// contributes at most once, even if a terminal event is repeated.
type videoLedger struct {
	result forward.OpenAIResult // aggregate returned to completion
	seen   map[string]bool      // response identifiers already charged
	calls  map[string]bool      // tool calls already executed
}

// BridgeEnabled disables automatic image generation during a video-only turn.
func (videoTransform) BridgeEnabled(context.Context) bool { return false }

// CodexTransform preserves tool call identifiers across stateless video turns.
// A function result refers to the exact identifier from the preceding answer.
func (p videoTransform) CodexTransform(body map[string]any, options openai.CodexOAuthTransformOptions) openai.CodexTransformResult {
	options.PreserveToolCallIDs = true
	return p.openAIForwardTransformAdapter.CodexTransform(body, options)
}

// forwardCodexVideo holds the original provider and proxy throughout the
// upstream tool loop. Only a negative preflight or a transient probe failure
// can cause a new candidate selection. Every authenticated inference request
// is checked before the connector can transfer the staged video.
//
// The client receives one answer and the caller receives one usage result.
// Returning both a result and an error asks the attempt loop to settle
// observed usage even when the last round failed or the client disconnected.
// @project-doc docs/interfaces/openai_upstream.md#astra_video
func (s *OpenAIResponsesExecutor) forwardCodexVideo(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, prepared *openaiforward.Prelude, store *video.Store, owner video.Owner, token string) (*forward.OpenAIResult, error) {
	record := provider.View()
	account := record.GetChatGPTAccountID()
	if record.IsShadow() || record.IsOpenAIAgentIdentity() || !record.UsesOpenAICodexProtocol() || account == "" || token == "" || prepared.Compact || prepared.View.Model != requeststate.AstraModel {
		return nil, openaivideo.ErrUnsupported
	}
	proxy := ""
	if provider.Record.Proxy != nil {
		proxy = provider.Record.Proxy.URL()
	}
	tls := s.Requests.TLSProfile(provider, prepared.TLS)
	send := func(req *http.Request) (*http.Response, error) {
		// Reject redirects at transport level so neither account headers nor a
		// signed upload body can reach a different origin through a redirect.
		requestCtx := upstream.WithHTTPUpstreamRedirectsDisabled(req.Context())
		resp, err := s.Requests.Transport.DoWithTLS(req.WithContext(requestCtx), proxy, provider.Record.ID, provider.Record.Concurrency, tls)
		if err != nil {
			return nil, video.ErrRemote
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			_ = resp.Body.Close()
			return nil, video.ErrRemote
		}
		return resp, nil
	}
	connector := video.Connector{ProviderID: record.ID, Revision: record.UpdatedAt.UnixNano(), Remote: openaivideo.Remote{
		Token: token, AccountID: account, FedRAMP: record.IsChatGPTAccountFedRAMP(), UserAgent: openai.CodexCanonicalUserAgent(), Do: send,
	}}
	value, _ := c.Get(videoModeratorKey)
	moderate, ok := value.(openaivideo.FrameModeratorFunc)
	if !ok || moderate == nil {
		return nil, video.ErrCapacity
	}
	ctx = openaivideo.WithFrameModerator(ctx, moderate)
	ledger := videoLedger{seen: map[string]bool{}, calls: map[string]bool{}}
	result := &ledger.result
	result.Model = prepared.View.Model
	result.UpstreamModel = requeststate.AstraModel
	result.UpstreamEndpoint = "/backend-api/codex/responses"
	profile := openAIForwardProfile(provider)
	profile.Passthrough = false
	adapter := videoTransform{openAIForwardTransformAdapter{openAIForwardPreludeAdapter{s: s, c: c, provider: provider, ctx: ctx}}}
	// Transform a fresh view on each round. The original prelude must never
	// retain sampled images or pending edits from another internal request.
	output, runErr := store.RunCodex(ctx, owner, prepared.Body, connector, func(turnCtx context.Context, payload []byte, turn *openaivideo.Turn) ([]byte, error) {
		lease := openaivideo.WorkingLeaseFromContext(turnCtx)
		// The connector has consumed the preceding response before asking for
		// another inference. Release its buffer reservation before transforming replay.
		_ = lease.SetInferResponseBytes(0)
		if err := lease.SetTransformBytes(2*int64(len(payload)) + (64 << 10)); err != nil {
			return nil, err
		}
		defer func() { _ = lease.SetTransformBytes(0) }()
		current := *prepared
		current.Body = payload
		current.OriginalBody = payload
		current.CanonicalImageIntentBody = payload
		current.View = requeststate.NewOpenAIRequestView(payload)
		current.Route = openaiforward.DispatchResponses
		transformed, err := openaiforward.TransformRequest(turnCtx, &current, profile, adapter)
		if err != nil {
			return nil, err
		}
		if transformed.UpstreamModel != requeststate.AstraModel || transformed.ImageIntent {
			return nil, openaivideo.ErrUnsupported
		}
		req, err := s.Requests.Build(turnCtx, c, provider, transformed.Body, token, true, transformed.PromptCacheKey, prepared.CodexCLI, prepared.TLS)
		if err != nil {
			return nil, err
		}
		openai.ApplyCodexFingerprintHeaders(req.Header, transformed.Fingerprint)
		req.Header.Del("X-Codex-Turn-State")
		req.Header.Del("X-Codex-Responses-Lite")
		if err := validateVideoTurn(turnCtx, req, connector.Remote, turn); err != nil {
			_ = req.Body.Close()
			return nil, err
		}
		c.Set(videoBoundKey, true)
		result.BillingModel = transformed.BillingModel
		result.ServiceTier = requeststate.ExtractOpenAIServiceTierFromBody(transformed.Body)
		result.ReasoningEffort = requeststate.ExtractOpenAIReasoningEffortFromBody(transformed.Body)
		SetOpsUpstreamModel(c, result.UpstreamModel)
		return ledger.exchange(req, send, lease)
	})
	result.Duration = time.Since(prepared.StartedAt)
	result.ClientDisconnect = ctx.Err() != nil
	if runErr != nil {
		if !c.GetBool(videoBoundKey) && (errors.Is(runErr, openaivideo.ErrVideoToolUnsupported) || errors.Is(runErr, video.ErrProbe)) {
			return nil, runErr
		}
		if !c.Writer.Written() && !result.ClientDisconnect {
			status := http.StatusBadGateway
			if e, ok := errors.AsType[interface {
				error
				StatusCode() int
			}](runErr); ok {
				status = e.StatusCode()
			}
			if errors.Is(runErr, video.ErrShape) || errors.Is(runErr, video.ErrMissing) || errors.Is(runErr, video.ErrCapacity) {
				videoFailure(c, runErr)
			} else {
				writeOpenAIResponseJSONOrSSE(c, status, "video_read_error", "OAuth video processing failed")
			}
		}
		if wire.OpenAIUsageHasTokens(&result.Usage) {
			return result, runErr
		}
		return nil, runErr
	}
	c.Data(http.StatusOK, "application/json", output)
	return result, nil
}

// validateVideoTurn checks the final endpoint, account and serialized request
// after all header and body overrides. Reading a copy keeps the live HTTP
// payload intact. Prepare verifies replayed frames and triggers the first
// upload only after this identity check succeeds.
func validateVideoTurn(ctx context.Context, req *http.Request, remote openaivideo.Remote, turn *openaivideo.Turn) error {
	if req.URL == nil || req.URL.String() != ChatgptCodexURL || req.Host != "chatgpt.com" || req.Method != http.MethodPost || req.GetBody == nil ||
		len(req.Header.Values("Authorization")) != 1 || req.Header.Get("Authorization") != "Bearer "+remote.Token ||
		len(req.Header.Values("ChatGPT-Account-ID")) != 1 || req.Header.Get("ChatGPT-Account-ID") != remote.AccountID ||
		(req.Header.Get("X-OpenAI-FedRAMP") == "true") != remote.FedRAMP {
		return openaivideo.ErrUnsupported
	}
	reader, err := req.GetBody()
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	if req.ContentLength <= 0 || req.ContentLength > video.MaxBytes {
		return video.ErrLarge
	}
	body := make([]byte, req.ContentLength)
	if _, err = io.ReadFull(reader, body); err != nil {
		return err
	}
	if gjson.GetBytes(body, "model").String() != requeststate.AstraModel || gjson.GetBytes(body, "store").Type != gjson.False || !gjson.GetBytes(body, "stream").Bool() {
		return openaivideo.ErrUnsupported
	}
	return turn.Prepare(ctx, body)
}

// exchange sends one prepared inference and retains its final usage before
// deciding whether to continue. A bounded drain lets a disconnected client
// finish the current billable response. The outer loop checks cancellation
// before any further read or inference.
//
// Raw response identifiers belong to the selected provider. Repeated IDs
// cannot add a second charge or cause another video read. A failed terminal
// can still carry authoritative usage for the interrupted round.
func (l *videoLedger) exchange(req *http.Request, send openaivideo.HTTPDoFunc, lease *openaivideo.WorkingLease) ([]byte, error) {
	parent := req.Context()
	if err := parent.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Minute)
	defer cancel()
	// A disconnect shortens the remaining response drain. Do not interrupt
	// the current exchange immediately or initiate more calls on this context.
	stop := context.AfterFunc(parent, func() {
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel()
		case <-ctx.Done():
		}
	})
	defer stop()
	resp, err := send(req.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	stream := openaivideo.NewIdleTimeoutReader(resp.Body, openaivideo.DefaultIdleReadTimeout, cancel)
	defer func() { _ = stream.Close() }()
	body, readErr := readVideoResponse(stream, lease)
	result := &l.result
	id := gjson.GetBytes(body, "id").String()
	if id == "" {
		// A provider can omit a response ID on an interrupted event. Keep
		// the exchange ID separate from the continuation identifier exposed below.
		id = resp.Header.Get("X-Request-ID")
	} else {
		result.ResponseID = id
	}
	if id != "" {
		if l.seen[id] {
			return nil, video.ErrRemote
		}
		l.seen[id] = true
	}
	result.UpstreamHeaders = resp.Header.Clone()
	result.RequestID = resp.Header.Get("X-Request-ID")
	if model := gjson.GetBytes(body, "model").String(); model != "" {
		result.UpstreamResponseModel = model
	}
	result.UpstreamResponseServiceTier = gjson.GetBytes(body, "service_tier").String()
	if usage, ok := wire.OpenAIUsageFromGJSON(gjson.GetBytes(body, "usage")); ok {
		wire.AddForwardUsage(&result.Usage, usage)
		if wire.OpenAIUsageHasTokens(&usage) {
			var tier string
			if result.ServiceTier != nil {
				tier = *result.ServiceTier
			}
			result.VideoTurns = append(result.VideoTurns, forward.VideoTurn{Usage: usage, RequestedTier: tier, ObservedTier: result.UpstreamResponseServiceTier})
		}
	}
	if readErr != nil || resp.StatusCode/100 != 2 || parent.Err() != nil {
		return nil, video.ErrRemote
	}
	if call := gjson.GetBytes(body, `output.#(type=="function_call").call_id`).String(); call != "" {
		if l.calls[call] {
			return nil, video.ErrRemote
		}
		l.calls[call] = true
	}
	return body, nil
}

// readVideoResponse accepts JSON and incremental Responses SSE. A terminal
// event ends the read without waiting for an idle connection to close.
// A truncated response can supply observed usage but never a successful
// answer. The caller checks the returned error before continuing inference.
func readVideoResponse(r io.Reader, lease *openaivideo.WorkingLease) ([]byte, error) {
	reader := bufio.NewReaderSize(r, 64<<10)
	var data bytes.Buffer
	lineStart := 0
	for {
		line, err := reader.ReadSlice('\n')
		if data.Len()+len(line) > maxVideoResponseBytes {
			// Preserve usage already emitted by the provider on a truncated
			// turn without treating the incomplete output as a final answer.
			return partialVideoResponse(data.String()), video.ErrRemote
		}
		if errBudget := lease.SetInferResponseBytes(3 * int64(data.Len()+len(line))); errBudget != nil {
			return partialVideoResponse(data.String()), errBudget
		}
		_, _ = data.Write(line)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		// Inspect each complete SSE line once. Re-parsing the accumulated event
		// stream for every delta would make long answers quadratic in size.
		complete := bytes.TrimSpace(data.Bytes()[lineStart:])
		lineStart = data.Len()
		if payload, ok := bytes.CutPrefix(complete, []byte("data:")); ok && wire.OpenAIStreamEventTypeIsTerminal(gjson.GetBytes(payload, "type").String()) {
			break
		}
		if err != nil {
			break
		}
	}
	body := bytes.TrimSpace(data.Bytes())
	if gjson.ValidBytes(body) && gjson.ParseBytes(body).IsObject() {
		return body, nil
	}
	raw := data.String()
	kind, event, ok := wire.ExtractOpenAISSETerminalEvent(raw)
	if ok {
		final := []byte(gjson.GetBytes(event, "response").Raw)
		if kind != "response.completed" && kind != "response.done" && kind != "response.incomplete" {
			return final, video.ErrRemote
		}
		if completed, found := wire.ExtractCodexFinalResponse(raw); found {
			final = completed
		}
		if len(gjson.GetBytes(final, "output").Array()) == 0 {
			if out, found := wire.ReconstructResponseOutputFromSSE(raw); found {
				patched, err := sjson.SetRawBytes(final, "output", out)
				if err != nil {
					return final, err
				}
				final = patched
			}
		}
		return final, nil
	}
	return partialVideoResponse(raw), video.ErrRemote
}

// partialVideoResponse retains the last usage-bearing response in a truncated
// stream. The caller must report failure and must never replay this response
// as an accepted tool result or client-visible answer.
func partialVideoResponse(raw string) []byte {
	var last []byte
	wire.ForEachOpenAISSEFrame(raw, func(_ string, payload []byte) {
		if value := gjson.GetBytes(payload, "response"); value.Get("usage").IsObject() {
			last = []byte(value.Raw)
		}
	})
	return last
}
