package protocol

import (
	"encoding/base64"
	"errors"
	"io"
	"strings"
)

// audio.go validates inline audio at Chat and Responses boundaries. Chat
// carries separate format and data fields, whereas Astra Responses expects
// a single data URL. Both forms use the same byte budget and base64 checks.
//
// Decoding into a discard stream bounds temporary memory while validating the
// complete payload. Callers keep the original encoded string, so conversion
// adds just the MIME prefix and repeated encoding never adds another prefix.
// A distinct limit error lets HTTP reject large audio before provider selection
// even when the surrounding JSON fits the request body limit.

// MaxAudioBytes bounds the sum of decoded audio in one Astra inference.
const MaxAudioBytes = 20 << 20

// ErrAudioLimit distinguishes exhausted audio capacity from a malformed content item at ingress.
var ErrAudioLimit = errors.New("input_audio exceeds 20 MiB")

// AudioBytes checks a nonempty standard base64 payload against the remaining
// decoded byte budget. The caller subtracts the returned count before validating
// another segment of the same request.
func AudioBytes(data string, remaining int64) (int64, error) {
	if data == "" || strings.ContainsAny(data, "\r\n") {
		return 0, errors.New("input_audio requires inline base64")
	}
	// Read one byte beyond the limit to distinguish an exact fit from an
	// oversized payload without allocating a second copy of the decoded media.
	reader := base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(data))
	n, err := io.Copy(io.Discard, io.LimitReader(reader, remaining+1))
	if n > remaining {
		return 0, ErrAudioLimit
	}
	if err != nil || n == 0 || base64.StdEncoding.EncodedLen(int(n)) != len(data) {
		return 0, errors.New("invalid input_audio base64")
	}
	return n, nil
}

// SplitAudioURL accepts only inline WAV and MPEG data URLs. Callers validate
// the returned payload with AudioBytes before storing or forwarding its bytes.
func SplitAudioURL(url string) (string, string, error) {
	for _, mime := range []string{"audio/wav", "audio/mpeg"} {
		if data, ok := strings.CutPrefix(url, "data:"+mime+";base64,"); ok {
			return mime, data, nil
		}
	}
	return "", "", errors.New("audio_url requires inline audio/wav or audio/mpeg")
}
