package deepseek

import (
	"bufio"
	"encoding/base64"
	"image"
	// Register all accepted image formats here because administrators may
	// validate Search requests without loading the gateway's media handlers.
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
	_ "golang.org/x/image/webp"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// search.go validates web searches, text queries for images and searches by
// image. DeepSeek receives the original JSON, including optional extension
// fields and any normalized crop coordinates. The parser validates the query
// and image selected by the requested mode before the gateway can dispatch it.
//
// Inline media can exceed the ordinary text request limit. The decoder checks
// the byte budget and dimensions without expanding a full pixel buffer. Only
// the moderation path needs a data URL, so it receives a reference that can be
// materialized once and dropped before provider retries.

const (
	// Search modes supported by the standalone endpoint.
	SearchText         = "text"
	SearchTextToImage  = "text_to_image"
	SearchImageToImage = "image_to_image"

	// The JSON size budget includes the Base64 expansion of a single image.
	MaxSearchBodyBytes  = 48 << 20
	maxSearchImageBytes = 32 << 20
	maxSearchTextRunes  = 10000
)

// SearchImage borrows inline Base64 from the immutable request until the
// gateway finishes moderation. Remote URLs are owned strings.
type SearchImage struct {
	source string // remote URL or raw Base64 data
	format string // empty for remote URLs
}

// Reference materializes an owned moderation reference only when needed.
func (img *SearchImage) Reference() string {
	if img == nil {
		return ""
	}
	if img.format == "" {
		return img.source
	}
	return "data:image/" + img.format + ";base64," + img.source
}

// prepareSearchRequest validates a canonical JSON object after duplicate and
// spelling checks. Text searches require a query. Image searches can rely on the
// image alone, so the moderation view also carries the image when query text is
// absent. Only that view trims and combines the two question fields. The
// forwarded body borrows the original buffer to preserve extensions and avoid
// copying large encoded images.
// @project-doc docs/interfaces/http_api.md#deepseek_search
func prepareSearchRequest(body []byte) (PreparedToolRequest, error) {
	fields := wirejson.ParseView(body).Map()
	mode := SearchText
	if field := fields["type"]; field.Exists() {
		mode = field.Str
	}
	switch mode {
	case SearchText, SearchTextToImage:
		if fields["image"].Exists() {
			return PreparedToolRequest{}, &RequestValidationError{Message: "image is only supported for image_to_image"}
		}
	case SearchImageToImage:
		if !fields["image"].IsObject() {
			return PreparedToolRequest{}, &RequestValidationError{Message: "image is required for image_to_image"}
		}
	default:
		return PreparedToolRequest{}, &RequestValidationError{Message: "type must be text, text_to_image or image_to_image"}
	}

	query := fields["query"]
	text := strings.TrimSpace(query.Str)
	if query.Exists() || mode != SearchImageToImage {
		if text == "" {
			return PreparedToolRequest{}, &RequestValidationError{Message: "query is required and must not be blank"}
		}
		if utf8.RuneCountInString(query.Str) > maxSearchTextRunes {
			return PreparedToolRequest{}, &RequestValidationError{Message: "query must not exceed 10000 characters"}
		}
	}
	if original := fields["ori_question"]; original.Type != gjson.Null {
		if original.Str == "" || utf8.RuneCountInString(original.Str) > maxSearchTextRunes {
			return PreparedToolRequest{}, &RequestValidationError{Message: "ori_question must contain 1 to 10000 characters"}
		}
		if question := strings.TrimSpace(original.Str); question != "" && question != text {
			text = strings.TrimSpace(text + "\n" + question)
		}
	}
	if count := fields["count"]; count.Exists() {
		n, err := strconv.Atoi(count.Raw)
		if err != nil || n < 1 || n > 50 {
			return PreparedToolRequest{}, &RequestValidationError{Message: "count must be an integer between 1 and 50"}
		}
	}
	if content := fields["need_content"]; content.Exists() && !content.IsBool() {
		return PreparedToolRequest{}, &RequestValidationError{Message: "need_content must be a boolean"}
	}
	if location := fields["localization"]; location.Exists() && location.Type != gjson.String {
		return PreparedToolRequest{}, &RequestValidationError{Message: "localization must be a string"}
	}

	prepared := PreparedToolRequest{
		Body:           body,
		ContentType:    "application/json",
		Accept:         "application/json",
		ModerationText: strings.Clone(text),
	}
	if mode == SearchImageToImage {
		ref, err := prepareSearchImage(fields["image"])
		if err != nil {
			return PreparedToolRequest{}, err
		}
		prepared.ModerationImage = ref
	}
	return prepared, nil
}

// prepareSearchImage selects one remote or inline image and checks the optional
// crop. It lowercases the URL scheme for moderation but preserves path and query
// bytes because they may contain signed values.
func prepareSearchImage(input gjson.Result) (*SearchImage, error) {
	fields := input.Map()
	address, encoded := fields["url"], fields["base64"]
	if address.Exists() == encoded.Exists() {
		return nil, &RequestValidationError{Message: "provide exactly one of image.url and image.base64"}
	}
	if region := fields["region"]; region.Exists() && !validSearchRegion(region) {
		return nil, &RequestValidationError{Message: "image.region must be a non-empty rectangle with coordinates between 0 and 1"}
	}
	if address.Exists() {
		if utf8.RuneCountInString(address.Str) > 8192 || !validImageURL(address.Str) {
			return nil, &RequestValidationError{Message: "image.url must be an HTTP(S) URL without credentials, up to 8192 characters"}
		}
		// Moderation accepts lowercase schemes. Keep the rest of the URL
		// byte-for-byte intact, including any signature in its query.
		scheme, rest, _ := strings.Cut(address.Str, ":")
		return &SearchImage{source: strings.ToLower(scheme) + ":" + rest}, nil
	}
	return inlineSearchImage(encoded.Str)
}

// SearchPreviewURL keeps signed result links opaque. The query image length
// limit does not apply to the service's HTTPS preview URLs.
func SearchPreviewURL(raw string) string {
	if !strings.HasPrefix(raw, "https://") || !validImageURL(raw) {
		return ""
	}
	return raw
}

// validImageURL reports whether a supplied HTTP or HTTPS address contains a
// nonempty host and no user information. Search input and the preview policy
// share these checks.
func validImageURL(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil
}

// validSearchRegion checks both normalized axes independently. Omitted lower and
// upper bounds use the full image, while an explicit bound must form a nonempty
// interval with its opposite edge.
func validSearchRegion(region gjson.Result) bool {
	if !region.IsObject() {
		return false
	}
	coords := region.Map()
	for _, axis := range []string{"x", "y"} {
		low, high := coords[axis+"_min"], coords[axis+"_max"]
		if low.Exists() && low.Type != gjson.Number || high.Exists() && high.Type != gjson.Number {
			return false
		}
		// Missing coordinates extend to the corresponding image edge.
		maximum := 1.0
		if high.Exists() {
			maximum = high.Num
		}
		if low.Num < 0 || maximum > 1 || low.Num >= maximum {
			return false
		}
	}
	return true
}

// inlineSearchImage validates the complete Base64 stream without allocating a
// decoded raster. Reading the header establishes the image dimensions before
// moderation. Header decoders can stop once they have that information, so the
// remaining stream is drained through a bounded reader to catch malformed
// trailing data and oversized images. The returned reference borrows the encoded
// source until moderation consumes it.
func inlineSearchImage(encoded string) (*SearchImage, error) {
	if encoded == "" || strings.HasPrefix(encoded, "data:") || strings.ContainsAny(encoded, "\r\n") {
		return nil, &RequestValidationError{Message: "image.base64 must be plain standard Base64 without a data URL prefix"}
	}
	decoder := base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(encoded))
	// One extra decoded byte distinguishes a complete image at the size limit
	// from an input that exceeds that limit.
	limited := &io.LimitedReader{R: decoder, N: maxSearchImageBytes + 1}
	reader := bufio.NewReader(limited)
	// Inspect only headers here. Draining the decoder below also catches
	// invalid trailing data after a syntactically valid image header.
	cfg, format, err := image.DecodeConfig(reader)
	if err != nil || (format != "png" && format != "jpeg" && format != "webp" && format != "gif") {
		return nil, &RequestValidationError{Message: "image.base64 must encode a JPEG, PNG, GIF or WebP image"}
	}
	if cfg.Width < 10 || cfg.Width > 8192 || cfg.Height < 10 || cfg.Height > 8192 {
		return nil, &RequestValidationError{Message: "image dimensions must be between 10 and 8192 pixels per side"}
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return nil, &RequestValidationError{Message: "invalid image.base64 encoding"}
	}
	if limited.N == 0 {
		return nil, &RequestValidationError{Message: "image.base64 exceeds the 32 MiB decoded size limit"}
	}
	return &SearchImage{source: encoded, format: format}, nil
}
