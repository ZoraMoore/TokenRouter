package responses

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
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
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/chat"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestEncodeRequestFunctionOnlyDialectLowering encodes every Responses wire
// request fixture (including custom, namespace, tool_search, and hosted tools)
// under ToolSupportFunction. Every encoded payload must pass strict function-only
// request validation and reconcile cleanly with its source EssenceDoc via VerifyEssence.
func TestEncodeRequestFunctionOnlyDialectLowering(t *testing.T) {
	wireReqs, err := testkit.WireFixtures(protocol.ProtocolOpenAIResponses, testkit.FixtureRequest)
	require.NoError(t, err)

	fnOnlyDialect := ir.Dialect{
		Tools:            ir.ToolSupportFunction,
		ToolNameMaxBytes: 64,
	}

	for _, fix := range wireReqs {
		t.Run(fix.Name, func(t *testing.T) {
			src, decErr := DecodeRequest(fix.Data)
			require.NoError(t, decErr)

			encoded, losses, encErr := EncodeRequest(src, fnOnlyDialect)
			require.NoError(t, encErr)

			violations := testkit.ValidateResponsesRequest(encoded, testkit.RequestValidationOptions{
				DialectRules:     []string{"function-only"},
				ToolNameMaxBytes: 64,
			})
			require.Empty(t, violations, "function-only violations on %s: %v", fix.Name, violations)

			dst, redecErr := DecodeRequest(encoded)
			require.NoError(t, redecErr)

			diffs, vErr := testkit.VerifyEssence(ir.Essence(src), ir.Essence(dst), losses)
			require.NoError(t, vErr)
			require.Empty(t, diffs, "VerifyEssence diff on %s:\n%s", fix.Name, testkit.FormatJSONDiff(diffs))
		})
	}
}

// TestEncodeRequestSamplingStopEffortAndSubObjectExtras exercises sub-object
// vendor fields on reasoning, include, text, metadata, and conversation alongside
// dialect sampling/stop drops and unsupported "ultra" effort values. Same-origin
// sub-object extras must round-trip with zero Loss, while unsupported controls fail or emit Loss.
func TestEncodeRequestSamplingStopEffortAndSubObjectExtras(t *testing.T) {
	rawWithSubExtras := []byte(`{
		"model": "gpt-5",
		"service_tier": "ultrafast",
		"conversation": {"id": "conv_99", "custom_tag": "alpha"},
		"reasoning": {"effort": "high", "summary": "detailed", "vendor_hint": 1},
		"include": ["reasoning.encrypted_content", "file_search_call.results"],
		"text": {"verbosity": "low", "format": {"type": "json_object", "fmt_ext": true}, "txt_ext": "v"},
		"metadata": {"user_id": "u_1", "trace_id": "t_2"},
		"input": "hello"
	}`)

	dec1, err := DecodeRequest(rawWithSubExtras)
	require.NoError(t, err)
	require.Equal(t, "ultrafast", dec1.ServiceTier)
	require.True(t, dec1.ConversationSet)
	require.Equal(t, "conv_99", dec1.ConversationID)

	enc1, losses, err := EncodeRequest(dec1, ir.Dialect{})
	require.NoError(t, err)
	require.Empty(t, losses)

	dec2, err := DecodeRequest(enc1)
	require.NoError(t, err)
	require.Equal(t, dec1, dec2)

	// Unsupported "ultra" effort must fail request encoding.
	ultraReq := dec1.Clone()
	ultraReq.Reasoning.Effort = "ultra"
	_, _, err = EncodeRequest(ultraReq, ir.Dialect{})
	require.Error(t, err)

	// Sampling and stop fields unsupported by Responses or stripped by Dialect must emit Losses.
	temp := 0.5
	topK := int64(20)
	seed := int64(42)
	cand := int64(2)
	dropReq := &ir.Request{
		Model:    "gpt-5",
		Messages: []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "hi"}}}},
		Sampling: ir.Sampling{Temperature: &temp, TopK: &topK, Seed: &seed, CandidateCount: &cand},
		Stop:     []string{"END"},
	}
	encDrop, dropLosses, err := EncodeRequest(dropReq, ir.Dialect{DropTemperature: true})
	require.NoError(t, err)
	dstDrop, err := DecodeRequest(encDrop)
	require.NoError(t, err)
	diffs, err := testkit.VerifyEssence(ir.Essence(dropReq), ir.Essence(dstDrop), dropLosses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))
}

// TestEncodeRequestNamespaceCacheAndForeignExtraLosses encodes empty and
// populated ir.Namespace entries carrying Cache breakpoints and foreign Extra
// members alongside root Request.Extra. Emitted losses must address exact
// namespaces[i] paths and reconcile cleanly under VerifyEssence without
// clobbering root or tool Extra flags.
func TestEncodeRequestNamespaceCacheAndForeignExtraLosses(t *testing.T) {
	req := &ir.Request{
		Model:    "gpt-5",
		Messages: []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "ping"}}}},
		Tools: []ir.Tool{
			{
				Kind:        ir.ToolFunction,
				Namespace:   "ns_pop",
				Name:        "lookup",
				InputSchema: jsontext.Value(`{"type":"object"}`),
				Extra: ir.Extra{
					Origin:  protocol.ProtocolOpenAIResponses,
					Members: map[string]jsontext.Value{"x_tool": jsontext.Value("1")},
				},
			},
		},
		Namespaces: []ir.Namespace{
			{
				Name:  "ns_empty_lead",
				Cache: &ir.CacheMark{TTL: "5m"},
				Extra: ir.Extra{
					Origin:  protocol.ProtocolAnthropicMessages,
					Members: map[string]jsontext.Value{"x_lead": jsontext.Value("true")},
				},
			},
			{
				Name:  "ns_pop",
				Cache: &ir.CacheMark{TTL: "1h"},
				Extra: ir.Extra{
					Origin:  protocol.ProtocolAnthropicMessages,
					Members: map[string]jsontext.Value{"x_pop": jsontext.Value("true")},
				},
			},
			{
				Name:  "ns_empty_tail",
				Cache: &ir.CacheMark{TTL: "5m"},
				Extra: ir.Extra{
					Origin:  protocol.ProtocolAnthropicMessages,
					Members: map[string]jsontext.Value{"x_tail": jsontext.Value("true")},
				},
			},
		},
		Extra: ir.Extra{
			Origin:  protocol.ProtocolOpenAIResponses,
			Members: map[string]jsontext.Value{"x_root": jsontext.Value(`"kept"`)},
		},
	}

	encoded, losses, err := EncodeRequest(req, ir.Dialect{})
	require.NoError(t, err)
	require.Equal(t, []ir.Loss{
		{Kind: ir.LossCacheMarkDropped, Path: "namespaces[0]"},
		{Kind: ir.LossExtraDropped, Path: "namespaces[0]"},
		{Kind: ir.LossCacheMarkDropped, Path: "namespaces[1]"},
		{Kind: ir.LossExtraDropped, Path: "namespaces[1]"},
		{Kind: ir.LossCacheMarkDropped, Path: "namespaces[2]"},
		{Kind: ir.LossExtraDropped, Path: "namespaces[2]"},
	}, losses)

	redecoded, err := DecodeRequest(encoded)
	require.NoError(t, err)
	diffs, err := testkit.VerifyEssence(ir.Essence(req), ir.Essence(redecoded), losses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))
}

// TestEncodeRequestStandaloneToolReferenceFallback encodes unlowered
// PartToolReference blocks directly via EncodeRequest across compact single
// results, metadata-bearing block arrays, and structured error envelopes. Each
// case must pass strict Responses validation and reconcile via VerifyEssence.
func TestEncodeRequestStandaloneToolReferenceFallback(t *testing.T) {
	req := &ir.Request{
		Model: "gpt-5",
		Tools: []ir.Tool{{
			Kind:        ir.ToolFunction,
			Name:        "ToolSearch",
			InputSchema: jsontext.Value(`{"type":"object"}`),
		}},
		Messages: []ir.Message{
			{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "search"}}},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{
					{Kind: ir.PartToolCall, Call: &ir.ToolCall{CallID: "c_plain", Tool: ir.ToolRef{Kind: ir.ToolFunction, Name: "ToolSearch"}, Arguments: `{}`}},
					{Kind: ir.PartToolCall, Call: &ir.ToolCall{CallID: "c_meta", Tool: ir.ToolRef{Kind: ir.ToolFunction, Name: "ToolSearch"}, Arguments: `{}`}},
					{Kind: ir.PartToolCall, Call: &ir.ToolCall{CallID: "c_err", Tool: ir.ToolRef{Kind: ir.ToolFunction, Name: "ToolSearch"}, Arguments: `{}`}},
				},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.Part{
					{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID: "c_plain",
							Content: []ir.Part{{
								Kind:    ir.PartToolReference,
								ToolRef: &ir.ToolReference{Name: "lookup_ticket"},
							}},
						},
					},
					{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID: "c_meta",
							Content: []ir.Part{
								{Kind: ir.PartText, Text: "matched:"},
								{
									Kind:    ir.PartToolReference,
									ID:      "ref_meta_1",
									ToolRef: &ir.ToolReference{Name: "close_ticket"},
									Cache:   &ir.CacheMark{TTL: "5m"},
									Extra: ir.Extra{
										Origin:  protocol.ProtocolAnthropicMessages,
										Members: map[string]jsontext.Value{"x_ref": jsontext.Value(`true`)},
									},
								},
							},
						},
					},
					{
						Kind: ir.PartToolResult,
						Result: &ir.ToolResult{
							CallID:  "c_err",
							IsError: true,
							Content: []ir.Part{
								{Kind: ir.PartText, Text: "failed after loading:"},
								{Kind: ir.PartToolReference, ID: "ref_err_1", ToolRef: &ir.ToolReference{Name: "audit_ticket"}},
							},
						},
					},
				},
			},
		},
	}

	encoded, losses, err := EncodeRequest(req, ir.Dialect{})
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"call_id":"c_plain","output":"lookup_ticket"`)
	require.Contains(t, string(encoded), `{"type":"input_text","text":"close_ticket"}`)
	require.Empty(t, testkit.ValidateResponsesRequest(encoded, testkit.RequestValidationOptions{}))

	dst, err := DecodeRequest(encoded)
	require.NoError(t, err)
	diffs, err := testkit.VerifyEssence(ir.Essence(req), ir.Essence(dst), losses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))
}

// TestEncodeRequestAstraAudio converts alternating Chat media and text.
// Responses must retain both original byte strings through decoding and a retry.
func TestEncodeRequestAstraAudio(t *testing.T) {
	body := []byte(`{"model":"gpt-6.3-astra","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}},{"type":"text","text":"between"},{"type":"input_audio","input_audio":{"data":"SUQz","format":"mp3"}}]}]}`)
	req, err := chat.DecodeRequest(body)
	require.NoError(t, err)
	for range 2 {
		out, _, err := EncodeRequest(req, ir.Dialect{})
		require.NoError(t, err)
		items := gjson.GetBytes(out, "input.0.content")
		require.Equal(t, "data:audio/wav;base64,UklGRg==", items.Get("0.audio_url").String())
		require.Equal(t, "between", items.Get("1.text").String())
		require.Equal(t, "data:audio/mpeg;base64,SUQz", items.Get("2.audio_url").String())
		require.False(t, items.Get("0.input_audio").Exists())
		req, err = DecodeRequest(out)
		require.NoError(t, err)
	}
}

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
		req, err := chat.DecodeRequest([]byte(body))
		require.NoError(t, err)
		out, _, err := EncodeRequest(req, ir.Dialect{})
		require.NoError(t, err)
		response, err := http.Post(upstream.URL, "application/json", bytes.NewReader(out))
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		require.Equal(t, 200, response.StatusCode)
	}
}
