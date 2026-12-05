package openai

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestParseOpenAIRateLimitResetTime_OpenCodeGoUsageLimit supplies day, hour,
// and combined-hour/minute readable resets. It bounds each returned Unix
// timestamp by clocks measured before and after parsing, accounting for second
// precision.
func TestParseOpenAIRateLimitResetTime_OpenCodeGoUsageLimit(t *testing.T) {
	tests := []struct {
		name string        // readable reset case description
		body string        // typed limit error fixture
		want time.Duration // expected relative reset duration
	}{
		{
			name: "days",
			body: `{"type":"error","error":{"type":"GoUsageLimitError","message":"Weekly usage limit reached. Resets in 2 days."}}`,
			want: 48 * time.Hour,
		},
		{
			name: "hours",
			body: `{"type":"error","error":{"type":"GoUsageLimitError","message":"Weekly usage limit reached. Resets in 18 hours."}}`,
			want: 18 * time.Hour,
		},
		{
			name: "hours and minutes",
			body: `{"type":"error","error":{"type":"GoUsageLimitError","message":"5-hour usage limit reached. Resets in 4hr 59min."}}`,
			want: 4*time.Hour + 59*time.Minute,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := time.Now()
			resetAt := ParseUsageLimitResetTime([]byte(tt.body), time.Now)
			after := time.Now()

			require.NotNil(t, resetAt)
			actual := time.Unix(*resetAt, 0)
			require.False(t, actual.Before(before.Add(tt.want).Truncate(time.Second)))
			require.False(t, actual.After(after.Add(tt.want)))
		})
	}
}

// TestParseOpenAIRateLimitResetTime_DoesNotParseUnknownErrorMessage supplies
// reset wording under an unsupported error type. Parsing must return nil,
// preventing message text alone from creating quota-reset evidence.
func TestParseOpenAIRateLimitResetTime_DoesNotParseUnknownErrorMessage(t *testing.T) {
	body := []byte(`{"error":{"type":"rate_limit_error","message":"Resets in 2 days."}}`)

	require.Nil(t, ParseUsageLimitResetTime(body, time.Now))
}

// TestParseAccountUsageLimitReset rejects untrusted numeric evidence while
// keeping a structured quota marker valid without reset timing. It also
// checks the nested Responses error and absolute-before-relative precedence.
func TestParseAccountUsageLimitReset(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	for _, tc := range []struct {
		name string        // upstream error fixture name
		body string        // supplied error envelope
		hit  bool          // expected account exhaustion marker
		wait time.Duration // supported future reset offset
	}{
		{"nested code", `{"type":"response.failed","response":{"error":{"code":"usage_limit_reached","resets_in_seconds":"3600"}}}`, true, time.Hour},
		{"absolute preferred", `{"error":{"type":"usage_limit_reached","resets_at":2000000010,"resets_in_seconds":15}}`, true, 10 * time.Second},
		{"expired absolute", `{"error":{"type":"usage_limit_reached","resets_at":"1999999999","resets_in_seconds":5}}`, true, 5 * time.Second},
		{"overflow", `{"error":{"type":"usage_limit_reached","resets_in_seconds":9223372036854775808}}`, true, 0},
		{"outside quota window", `{"error":{"type":"usage_limit_reached","resets_at":2000604801}}`, true, 0},
		{"fractional and exponential", `{"error":{"type":"usage_limit_reached","resets_at":2000000001.5,"resets_in_seconds":5e2}}`, true, 0},
		{"text only", `{"error":{"message":"usage_limit_reached","resets_in_seconds":5}}`, false, 0},
		{"lookalike", `{"error":{"type":"usage_limit_reached_extended","resets_in_seconds":5}}`, false, 0},
		{"echoed input", `{"input":{"error":{"type":"usage_limit_reached","resets_in_seconds":5}}}`, false, 0},
		{"truncated JSON", `{"error":{"type":"usage_limit_reached"}`, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.hit, IsAccountUsageLimitReached([]byte(tc.body)))
			reset := ParseAccountUsageLimitReset([]byte(tc.body), now)
			if tc.wait == 0 {
				require.True(t, reset.IsZero())
			} else {
				require.True(t, now.Add(tc.wait).Equal(reset))
			}
		})
	}
}
