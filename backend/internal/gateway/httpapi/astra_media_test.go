package httpapi

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// TestAstraAudioSamples verifies real generated WAV and MP3 fixtures over HTTP.
// The simulated provider compares decoded bytes without making claims about transcription.
func TestAstraAudioSamples(t *testing.T) {
	dir := os.Getenv("ASTRA_SAMPLE_DIR")
	if dir == "" {
		t.Skip("set ASTRA_SAMPLE_DIR to the handoff sample directory")
	}
	for _, format := range []string{"wav", "mp3"} {
		sample, err := os.ReadFile(dir + "/tones." + format)
		require.NoError(t, err)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			url := gjson.GetBytes(body, "input.0.content.0.audio_url").String()
			_, data, _ := strings.Cut(url, ",")
			received, decodeErr := base64.StdEncoding.DecodeString(data)
			if err != nil || decodeErr != nil || !bytes.Equal(sample, received) {
				w.WriteHeader(400)
			}
		}))
		defer upstream.Close()
		body := fmt.Sprintf(`{"model":"gpt-6.3-astra","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"%s","format":"%s"}}]}]}`, base64.StdEncoding.EncodeToString(sample), format)
		exchange, err := convert.NewExchange([]byte(body), convert.Options{Route: convert.Route{Client: protocol.ProtocolOpenAIChatCompletions, Upstream: protocol.ProtocolOpenAIResponses}})
		require.NoError(t, err)
		out, err := exchange.UpstreamRequest()
		require.NoError(t, err)
		response, err := http.Post(upstream.URL, "application/json", bytes.NewReader(out))
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		require.Equal(t, 200, response.StatusCode)
	}
}

// TestAstraMediaRejections exercises invalid inputs at the HTTP boundary.
// None of these requests may reserve an upstream attempt or bill tokens.
func TestAstraMediaRejections(t *testing.T) {
	for _, part := range []string{
		`{"type":"input_audio","input_audio":{"data":"@@","format":"wav"}}`,
		`{"type":"input_audio","audio_url":"data:audio/wav;base64,QQ==","input_audio":{"data":"QQ==","format":"wav"}}`,
		`{"type":"input_audio","input_audio":{"data":"","format":"wav"}}`,
		`{"type":"video_url","video_url":{"url":"movie.mp4"}}`,
	} {
		probe, handler, c, w, _ := newOpenAITextEntryProbe(t, `{"model":"gpt-6.3-astra","messages":[{"role":"user","content":[`+part+`]}]}`)
		handler.ChatCompletions(c)
		require.Equal(t, 400, w.Code)
		require.Nil(t, probe.call)
	}
}

// TestAstraAudioGroupPermission exercises both HTTP input formats. A group
// without an audio opt-in must reject valid inline data before forwarding.
func TestAstraAudioGroupPermission(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for field, part := range map[string]string{
			"messages": `{"type":"input_audio","input_audio":{"data":"QQ==","format":"wav"}}`,
			"input":    `{"type":"input_audio","audio_url":"data:audio/wav;base64,QQ=="}`,
		} {
			body := fmt.Sprintf(`{"model":"gpt-6.3-astra","%s":[{"role":"user","content":[%s]}]}`, field, part)
			probe, handler, c, w, _ := newOpenAITextEntryProbe(t, body)
			probe.key.Group = &routing.Group{}
			probe.key.Group.RoutingPolicy.Enabled = true
			probe.key.Group.RoutingPolicy.FeaturesConfig = map[string]any{"allow_astra_audio": enabled}
			if field == "messages" {
				handler.ChatCompletions(c)
			} else {
				handler.Responses(c)
			}
			if enabled {
				require.NotNil(t, probe.call, w.Body.String())
			} else {
				require.Equal(t, http.StatusForbidden, w.Code)
				require.Nil(t, probe.call)
			}
		}
	}
}
