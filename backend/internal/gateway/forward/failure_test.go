package forward

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
)

// TestUpstreamFailoverErrorNextProviderActionPreservesLegacyRetry supplies zero,
// explicit retry, and stop actions. The zero action keeps provider-switch
// permission while explicit stop denies it, matching the legacy caller default.
func TestUpstreamFailoverErrorNextProviderActionPreservesLegacyRetry(t *testing.T) {
	t.Parallel()

	require.True(t, (&UpstreamFailoverError{}).ShouldRetryNextProvider())
	require.True(t, (&UpstreamFailoverError{NextProviderAction: NextProviderRetry}).ShouldRetryNextProvider())
	require.False(t, (&UpstreamFailoverError{NextProviderAction: NextProviderStop}).ShouldRetryNextProvider())
}

// TestThrottledProviderRetainsMinimumWait preserves a longer Retry-After
// even when the local classifier supplied a shorter retry delay. The attempt
// budget can expire before that minimum and prevent replay entirely.
func TestThrottledProviderRetainsMinimumWait(t *testing.T) {
	f := &UpstreamFailoverError{StatusCode: 429, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond, ResponseHeaders: map[string][]string{"Retry-After": {"7"}}}
	require.Equal(t, 7*time.Second, failover.ProviderRetryDelayFor("openai", f.RetryFailure(), 1))
	require.Equal(t, time.Millisecond, failover.ProviderRetryDelayFor("grok", f.RetryFailure(), 1))
}
