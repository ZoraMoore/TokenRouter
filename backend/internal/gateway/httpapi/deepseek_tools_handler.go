package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// deepseek_tools_handler.go admits DeepSeek standalone Search, Fetch, OCR, TTS,
// and ASR HTTP requests and delegates provider failover execution to
// request-scoped ports. All five model-less endpoints acquire user concurrency
// and recheck post-wait funding before buffering request bodies, cap media
// uploads, run content moderation on search images and extracted text, and present
// terminal errors when no upstream response was committed.

// maxDeepSeekMultipartBodyBytes bounds OCR and ASR multipart uploads to 100 MiB
// of media plus 4 MiB of multipart framing before buffering into memory.
const maxDeepSeekMultipartBodyBytes = 104 << 20

// DeepSeekToolsHTTPExecution runs one DeepSeek standalone tool failover loop
// and presents its terminal error when no output has been written.
type DeepSeekToolsHTTPExecution interface {
	// Execute selects DeepSeek providers, retries eligible failures up to
	// maxSwitches transitions, and submits mandatory usage recording on success.
	Execute(ctx context.Context, maxSwitches int) error
	// End presents a terminal execution error while the HTTP response remains
	// unwritten, leaving committed upstream payloads untouched.
	End(err error)
}

// DeepSeekToolsHTTPPorts supplies moderation and per-request execution
// construction for DeepSeek standalone tool handlers.
type DeepSeekToolsHTTPPorts interface {
	// NewDeepSeekTool captures authenticated request state and validated tool
	// input for one serial provider failover execution.
	NewDeepSeekTool(c *gin.Context, kind deepseek.ToolKind, input AuxiliaryHTTPInput, prepared deepseek.PreparedToolRequest, log *zap.Logger, stream *bool) DeepSeekToolsHTTPExecution
	// ModerateDeepSeekTool checks extracted text and search images and reports
	// whether the request was blocked with a client error already written.
	ModerateDeepSeekTool(c *gin.Context, log *zap.Logger, kind deepseek.ToolKind, prepared *deepseek.PreparedToolRequest) bool
}

// toolUploadLimit selects a byte limit for media-bearing requests. A zero
// limit leaves the text route's body cap in force. Never include inline images
// or multipart uploads in parse diagnostics.
func toolUploadLimit(kind deepseek.ToolKind) int64 {
	switch kind {
	case deepseek.ToolSearch:
		return deepseek.MaxSearchBodyBytes
	case deepseek.ToolOCR, deepseek.ToolASR:
		return maxDeepSeekMultipartBodyBytes
	default:
		return 0
	}
}

// DeepSeekSearch handles POST /v1/tools/search and its /tools/search alias.
func (h *AuxiliaryHandler) DeepSeekSearch(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolSearch)
}

// DeepSeekFetch handles POST /v1/tools/fetch and its /tools/fetch alias.
func (h *AuxiliaryHandler) DeepSeekFetch(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolFetch)
}

// DeepSeekOCR handles POST /v1/tools/ocr and its /tools/ocr alias.
func (h *AuxiliaryHandler) DeepSeekOCR(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolOCR)
}

// DeepSeekTTS handles POST /v1/tools/tts and its /tools/tts alias.
func (h *AuxiliaryHandler) DeepSeekTTS(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolTTS)
}

// DeepSeekASR handles POST /v1/tools/asr and its /tools/asr alias.
func (h *AuxiliaryHandler) DeepSeekASR(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolASR)
}

// handleDeepSeekTool validates standalone DeepSeek tool admission, acquires
// user concurrency, rechecks post-wait funding, bounds and validates the JSON
// or multipart body, moderates text and images, and executes
// serial DeepSeek provider failover. User admission and funding precede body
// reads so concurrency-limited or unfunded callers cannot buffer large uploads.
func (h *AuxiliaryHandler) handleDeepSeekTool(c *gin.Context, kind deepseek.ToolKind) {
	done, accepted := h.BeginRequest(c, "deepseek")
	if !accepted {
		return
	}
	defer done()

	stream := false
	defer h.base.recoverMedia(c, &stream)
	started := time.Now()
	access, ok := h.ports.Access(c)
	if !ok || !access.HasGroup {
		h.ports.Error(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := h.ports.Subject(c)
	if !ok {
		h.ports.Error(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	logicalModel := kind.LogicalModel()
	log := h.ports.Logger(c, "handler.deepseek_tools."+string(kind), zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", access.ID), zap.Any("group_id", access.GroupID), zap.String("model", logicalModel))
	ports, ok := h.ports.(DeepSeekToolsHTTPPorts)
	if !ok {
		h.ports.Error(c, http.StatusServiceUnavailable, "api_error", "DeepSeek tools are not configured")
		return
	}
	if !h.ports.Dependencies(c, log) {
		return
	}
	h.ports.ObserveRequest(c, logicalModel, false, true)
	h.ports.BindErrors(c)
	h.ports.AuthLatency(c, time.Since(started))
	// Acquire user concurrency and recheck post-wait funding before reading the
	// request body so queued or zero-balance callers cannot buffer large uploads.
	release, ok := h.ports.AcquireUser(c, subject, false, &stream, log)
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}
	if failure := h.ports.Billing(c); failure != nil {
		if failure.RetryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(failure.RetryAfter))
		}
		h.ports.Error(c, failure.Status, failure.Code, failure.Message)
		return
	}
	limit := toolUploadLimit(kind)
	// The media gateway permits larger requests than Search, OCR or ASR.
	// Bound each upload before buffering and recheck its decoded size below.
	if limit > 0 && c.Request.Body != nil {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	}
	body, ok := h.base.readBody(c)
	if !ok {
		return
	}
	if limit > 0 && int64(len(body)) > limit {
		h.ports.Error(c, http.StatusRequestEntityTooLarge, "invalid_request_error", BodyTooLargeMessage(limit))
		return
	}
	prepared, err := deepseek.PrepareToolRequest(kind, c.GetHeader("Content-Type"), body)
	if err != nil {
		// Keep malformed inline images and binary documents out of parse logs,
		// including requests whose media metadata could not be validated.
		if limit == 0 {
			h.ports.ParseFailure(log, body)
		}
		errMsg := RequestBodyParseErrorMessage(err)
		if validationErr, isValidation := errors.AsType[*deepseek.RequestValidationError](err); isValidation {
			errMsg = validationErr.Error()
		}
		h.ports.Error(c, http.StatusBadRequest, "invalid_request_error", errMsg)
		return
	}
	if ports.ModerateDeepSeekTool(c, log, kind, &prepared) {
		return
	}
	run := ports.NewDeepSeekTool(c, kind, AuxiliaryHTTPInput{Subject: subject, Model: logicalModel, Body: prepared.Body}, prepared, log, &stream)
	run.End(run.Execute(c.Request.Context(), h.ports.MaxSwitches()))
}
