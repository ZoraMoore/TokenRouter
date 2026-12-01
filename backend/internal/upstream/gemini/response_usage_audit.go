package gemini

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// response_usage_audit.go records the bounded observations used to reconcile one
// Gemini response against its final billing buckets. Sparse usage frames can
// omit a cache count or reset it to zero, so the audit distinguishes absence,
// null, zero, and positive values. It retains only named numeric fields and
// their types, keeping generated text and other response data out of the log.
//
// The body reader contributes byte and transport observations. The response
// consumer contributes parsed frames and the same terminal state that controls
// stream completion. Stream processing joins its read worker before the audit
// is logged, so the final entry can distinguish an incomplete transport tail
// from a response that never reached an upstream terminal.

const (
	// These limits bound retained usage samples and the numeric text copied from an upstream field.
	usageAuditSampleLimit = 8
	usageAuditNumberLimit = 48
)

// responseUsageAudit holds per-attempt counts and the reader's completion evidence.
type responseUsageAudit struct {
	Frames          int                `json:"frames"`           // parsed response payload count
	UsageFrames     int                `json:"usage_frames"`     // payloads with usage metadata
	CacheMissing    int                `json:"cache_missing"`    // omitted cache count observations
	CacheNull       int                `json:"cache_null"`       // null cache count observations
	CacheZero       int                `json:"cache_zero"`       // zero cache count observations
	CachePositive   int                `json:"cache_positive"`   // positive cache count observations
	CacheResets     int                `json:"cache_resets"`     // positive to zero transitions
	Bytes           int64              `json:"bytes"`            // response bytes consumed
	EOF             bool               `json:"eof"`              // read returned EOF
	ReadError       bool               `json:"read_error"`       // read returned a non-EOF error
	Stream          bool               `json:"stream"`           // upstream used SSE
	StreamCompleted bool               `json:"stream_completed"` // reader accepted a generation terminal
	TailIncomplete  bool               `json:"tail_incomplete"`  // usage tail ended early after completion
	Samples         []usageAuditSample `json:"samples"`          // first bounded usage samples
	Last            usageAuditSample   `json:"last"`             // last usage sample observed
	cachePositive   bool               // latest numeric cache count was positive
}

// usageAuditSample records one usage object's observed token field shapes and values.
type usageAuditSample struct {
	Frame  int                        `json:"frame"`  // one-based payload position
	Path   string                     `json:"path"`   // source usage object path
	Fields map[string]usageAuditField `json:"fields"` // observed token field metadata
}

// usageAuditField represents the JSON type and safe numeric text of one counter.
type usageAuditField struct {
	Type  string `json:"type"`            // field type or missing
	Value string `json:"value,omitempty"` // bounded numeric text
}

// auditedResponseBody forwards response reads while counting bytes and transport outcomes.
type auditedResponseBody struct {
	io.ReadCloser                     // underlying upstream response body
	audit         *responseUsageAudit // attempt-owned read and usage observations
}

// Read forwards bytes and errors unchanged to the reader while updating its
// byte count and EOF or read-error evidence. The synchronous reader or the
// joined SSE read worker is the sole owner of these counters.
func (b *auditedResponseBody) Read(data []byte) (int, error) {
	n, err := b.ReadCloser.Read(data)
	b.audit.Bytes += int64(n)
	b.audit.EOF = b.audit.EOF || errors.Is(err, io.EOF)
	b.audit.ReadError = b.audit.ReadError || (err != nil && !errors.Is(err, io.EOF))
	return n, err
}

// observe records one parsed payload's usage fields before delivery. It keeps
// the first bounded samples and the final sample, admitting only token counter
// types and numeric text drawn from native or wrapped usage metadata.
func (a *responseUsageAudit) observe(raw []byte) {
	a.Frames++
	path := "usageMetadata"
	usage := gjson.GetBytes(raw, path)
	if !usage.IsObject() {
		path = "response.usageMetadata"
		usage = gjson.GetBytes(raw, path)
	}
	if !usage.IsObject() {
		return
	}
	a.UsageFrames++
	sample := usageAuditSample{Frame: a.Frames, Path: path, Fields: make(map[string]usageAuditField)}
	for _, name := range []string{"promptTokenCount", "cachedContentTokenCount", "candidatesTokenCount", "thoughtsTokenCount", "totalTokenCount"} {
		value := usage.Get(name)
		field := usageAuditField{Type: value.Type.String()}
		if !value.Exists() {
			field.Type = "missing"
		}
		number := value.Raw
		if value.Type == gjson.String {
			number = value.Str
		}
		// Reject arbitrary strings before they enter a sample because upstream
		// counter fields may contain diagnostic text instead of numeric data.
		if len(number) <= usageAuditNumberLimit && number != "" && strings.Trim(number, "0123456789.+-eE") == "" {
			field.Value = number
		}
		sample.Fields[name] = field
		if name == "cachedContentTokenCount" {
			a.observeCache(value, field.Value)
		}
	}
	a.Last = sample
	if len(a.Samples) < usageAuditSampleLimit {
		a.Samples = append(a.Samples, sample)
	}
}

// observeCache records cache counter presence and numeric transitions. Missing,
// null, and invalid values leave the last numeric state available so a later
// explicit zero can still be recognized as a reset.
func (a *responseUsageAudit) observeCache(value gjson.Result, number string) {
	switch {
	case !value.Exists():
		a.CacheMissing++
	case value.Type == gjson.Null:
		a.CacheNull++
	default:
		count, err := strconv.ParseFloat(number, 64)
		if err != nil || count < 0 {
			return
		}
		if count > 0 {
			a.CachePositive++
		} else {
			a.CacheZero++
			if a.cachePositive {
				a.CacheResets++
			}
		}
		a.cachePositive = count > 0
	}
}

// observeStream retains completion and tail evidence from the shared reader.
func (a *responseUsageAudit) observeStream(result upstream.GeminiStreamResult) {
	a.Stream = true
	a.StreamCompleted = result.Completed
	a.TailIncomplete = result.TailIncomplete
}

// record logs final observations with request identity and normalized usage.
// Call after response processing returns so any SSE worker has stopped
// updating transport counters and the result includes the merged usage tail.
func (a *responseUsageAudit) record(ctx context.Context, providerID int64, result *upstream.AttemptResult, failure error) {
	logging.FromContext(ctx).Info("Gemini usage observation",
		zap.String("component", "audit.gemini_usage"),
		zap.String("request_id", telemetry.RequestIDValue(ctx)),
		zap.String("upstream_request_id", result.RequestID),
		zap.Int64("provider_id", providerID),
		zap.String("platform", "gemini"),
		zap.String("model", result.UpstreamModel),
		zap.Any("usage_observation", a),
		zap.Int("input_tokens", result.Usage.InputTokens),
		zap.Int("cache_read_tokens", result.Usage.CacheReadInputTokens),
		zap.Int("output_tokens", result.Usage.OutputTokens),
		zap.Bool("client_disconnected", result.ClientDisconnect),
		zap.Bool("context_canceled", ctx.Err() != nil),
		zap.Bool("upstream_failed", failure != nil),
	)
}
