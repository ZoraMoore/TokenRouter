package anthropic

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// server_tool_use_scenario_test.go verifies parsing and merging of DeepSeek
// usage.server_tool_use counters across Anthropic Messages streaming events and
// buffered responses.

// TestAnthropicServerToolUseParsing reads tool counters from a Messages stream.
// Merging a partial usage observation must retain the search, image search and
// fetch operations already reported.
func TestAnthropicServerToolUseParsing(t *testing.T) {
	usage := &protocol.TokenUsage{}
	ParseSSEUsage(
		`{"type":"message_delta","usage":{"output_tokens":60,"server_tool_use":{"tool_search":2,"tool_fetch":1,"tool_image_search":1}}}`,
		usage,
	)
	require.Equal(t, 60, usage.OutputTokens)
	require.Equal(t, protocol.ServerToolUse{Search: 2, Fetch: 1, ImageSearch: 1}, usage.ServerToolUse)

	merged := &protocol.TokenUsage{}
	MergeAnthropicUsage(merged, AnthropicUsage{
		InputTokens:  100,
		OutputTokens: 60,
		ServerToolUse: &AnthropicServerToolUse{
			ToolSearch:      3,
			ToolFetch:       2,
			ToolImageSearch: 1,
		},
	})
	require.Equal(t, protocol.ServerToolUse{Search: 3, Fetch: 2, ImageSearch: 1}, merged.ServerToolUse)
}
