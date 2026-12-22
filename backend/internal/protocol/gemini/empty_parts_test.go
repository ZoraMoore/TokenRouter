package gemini

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNormalizeNativeParts checks naming conflicts and mixed spellings across
// conversation turns. Repair must preserve attachment order, tool fields and
// the exact value of integers too large for a float64.
func TestNormalizeNativeParts(t *testing.T) {
	body := []byte(`{"contents":[
		{"parts":[]},
		{"parts":[{"inline_data":{"mimeType":"image/jpeg","data":"+/8="}}]},
		{"parts":[{"inlineData":{"mimeType":"image/png","mime_type":"ignored","data":"YQ=="},
			"inline_data":{"data":"ignored"}},{"text":"inline_data mime_type"}]},
		{"parts":[{"functionCall":{"args":{"inline_data":{"mime_type":"custom"},"id":9007199254740993}}}]}
	]}`)
	out, err := NormalizeNativeParts(body)
	require.NoError(t, err)
	require.JSONEq(t, `{"contents":[
		{"parts":[{"inlineData":{"mimeType":"image/jpeg","data":"+/8="}}]},
		{"parts":[{"inlineData":{"mimeType":"image/png","data":"YQ=="}},{"text":"inline_data mime_type"}]},
		{"parts":[{"functionCall":{"args":{"inline_data":{"mime_type":"custom"},"id":9007199254740993}}}]}
	]}`, string(out))
	require.Contains(t, string(out), "9007199254740993")
}

// TestNormalizeNativePartsPreservesOriginal checks requests requiring no edits
// and invalid input. The normalizer must preserve whitespace and reject a
// second JSON value instead of silently dropping it.
func TestNormalizeNativePartsPreservesOriginal(t *testing.T) {
	body := []byte("  " + `{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"YQ=="}}]}]}` + "\n")
	out, err := NormalizeNativeParts(body)
	require.NoError(t, err)
	require.Equal(t, body, out)
	_, err = NormalizeNativeParts(append(body, []byte("{}")...))
	require.Error(t, err)
}
