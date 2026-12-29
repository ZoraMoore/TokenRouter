package provider

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// response429Clock supplies an atomically adjustable clock for runtime 429
// recovery tests.
type response429Clock struct {
	// nanos uses zero to select the real clock. Nonzero values provide the
	// runtime state with a controlled test timestamp.
	nanos atomic.Int64 // Unix nanoseconds
}

func TestOpenAIResponseHealthExcelBPSFailureKeepsRuntimeSchedulable(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	runtime := providercore.NewRuntimeBlockState(time.Now)
	health := &OpenAIResponseHealth{Health: newErrorPolicyObserver(repo), Runtime: runtime}
	value := &providercore.Record{ID: 7461, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Status: "active", Schedulable: true, Credentials: map[string]any{"custom_error_codes_enabled": true, "custom_error_codes": []any{float64(401)}}}
	body := []byte(`{"error":{"code":"basispoints_upstream_error","message":"Excel BPS authentication failed; request was not replayed"}}`)
	for range 10 {
		decision := health.Apply(context.Background(), value, OpenAIResponseHealthInput{Observation: HealthObservation{Status: 401, Body: body}, Transient: true})
		require.False(t, decision.StopScheduling)
		require.True(t, decision.ShouldFailover(value, 401, true))
	}
	require.Zero(t, repo.setErrCalls)
	require.Zero(t, repo.tempCalls)
	require.False(t, runtime.Blocked(value.ID, func() string { return providercore.RefreshCredentialIdentity(value) }))
	require.Equal(t, "active", value.Status)
	require.True(t, value.Schedulable)
}

func TestOpenAI429FastPath_BlocksOAuthOnlyAfterRetryWindow(t *testing.T) {
	svc := &OpenAIResponseHealth{Runtime: providercore.NewRuntimeBlockState(time.Now)}
	provider := &providercore.Record{LoadLocation: time.LoadLocation, ID: 420, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth}
	expireResponseRetryForTest(svc, provider.ID)

	svc.markOAuth429(context.Background(), provider, http.Header{}, nil)

	require.True(t, svc.Runtime.Blocked(provider.ID, func() string { return providercore.RefreshCredentialIdentity(provider) }))
	require.False(t, svc.RetryOAuth429(provider, http.StatusTooManyRequests, false, nil, nil))
}

// TestOpenAIHTTP429StillUsesQuotaResetHeaders observes a nonexhausted weekly
// window with a reported reset after retry expiry. The runtime block must
// remain active six days later under that header deadline.
func TestOpenAIHTTP429StillUsesQuotaResetHeaders(t *testing.T) {
	svc := &OpenAIResponseHealth{Runtime: providercore.NewRuntimeBlockState(time.Now), Health: &UpstreamHealth{Core: providercore.NewHealthService(nil, nil, providercore.HealthOptions{Now: time.Now})}}
	provider := &providercore.Record{LoadLocation: time.LoadLocation, ID: 422, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth}
	clock := expireResponseRetryForTest(svc, provider.ID)
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "37")
	headers.Set("x-codex-primary-reset-after-seconds", "604800")
	headers.Set("x-codex-primary-window-minutes", "10080")

	svc.markOAuth429(context.Background(), provider, headers, nil)

	clock.Set(time.Now().Add(6 * 24 * time.Hour))
	require.True(t, svc.Runtime.Blocked(provider.ID, func() string { return providercore.RefreshCredentialIdentity(provider) }), "HTTP 429 保留上游配额重置边界")
}

// TestOpenAIResponseQuotaRecovery runs both the fast 429 observation and the
// persistent observer. A stored weekly reset must not remain a second,
// independent week-long block on the node that handled the response.
func TestOpenAIResponseQuotaRecovery(t *testing.T) {
	clock := &response429Clock{}
	state := providercore.NewRuntimeBlockState(clock.Now)
	repo := &openAI429SnapshotRepo{}
	core := providercore.NewHealthService(repo, nil, providercore.HealthOptions{
		SessionWindows: repo, Block: state.BlockProviderScheduling, OpenAIQuota: state,
	})
	health := &OpenAIResponseHealth{
		Runtime: state,
		Health: &UpstreamHealth{
			Core: core,
			Limits: &RateLimitObserver{Health: core, Plans: repo, RetryOpenAI: func(p *providercore.Record, h http.Header, body []byte) bool {
				return CanRetryOpenAI429(state, p, h, body)
			}},
			Models: &ModelHealth{Health: core},
		},
	}
	row := &providercore.Record{
		ID: 541, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth,
		Status: providercore.StatusActive, Schedulable: true,
	}
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "604800")
	headers.Set("x-codex-primary-window-minutes", "10080")
	health.Apply(t.Context(), row, OpenAIResponseHealthInput{
		Observation: HealthObservation{Status: http.StatusTooManyRequests, Headers: headers},
	})
	require.Equal(t, row.ID, repo.rateLimitedID)
	require.True(t, state.Blocked(row.ID, nil))
	clock.Set(time.Now().Add(time.Minute))
	require.False(t, state.Blocked(row.ID, nil))
}

// Now returns the stored test time or the real clock when its nanosecond value
// is zero. Atomic loading permits runtime queries to read a time supplied by
// Set.
func (c *response429Clock) Now() time.Time {
	if n := c.nanos.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Now()
}

// Set atomically publishes the supplied time as Unix nanoseconds.
func (c *response429Clock) Set(now time.Time) { c.nanos.Store(now.UnixNano()) }

// expireResponseRetryForTest replaces runtime state and seeds a retry window
// beyond its allowed age. It then restores real-time reads through the clock's
// zero sentinel while returning the clock for later advancement.
func expireResponseRetryForTest(h *OpenAIResponseHealth, id int64) *response429Clock {
	clock := &response429Clock{}
	h.Runtime = providercore.NewRuntimeBlockState(clock.Now)
	// Seed admission before the allowed recovery interval so markOAuth429 observes
	// an expired window; reset the clock sentinel afterward to keep normal reads
	// on wall time.
	clock.Set(time.Now().Add(-providercore.RuntimeRetryWindow - time.Second))
	h.Runtime.RetryWindowActive(id)
	clock.nanos.Store(0)
	return clock
}

// TestOpenAIResponseHealthReloginPreservesIndependentBlocks exercises the
// complete 401 handling path including the response fallback. An OAuth
// rotation releases only the rejected grant, leaving other restrictions live.
func TestOpenAIResponseHealthReloginPreservesIndependentBlocks(t *testing.T) {
	for _, reason := range []string{"", "429", "auth_error", "provider_scheduling_threshold"} {
		t.Run("additional_"+reason, func(t *testing.T) {
			repo := &errorPolicyRepoStub{}
			runtime := providercore.NewRuntimeBlockState(time.Now)
			core := providercore.NewHealthService(repo, nil, providercore.HealthOptions{Block: runtime.BlockProviderScheduling})
			health := &OpenAIResponseHealth{Health: &UpstreamHealth{Core: core}, Runtime: runtime}
			row := &providercore.Record{
				ID: 95, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth,
				Status: providercore.StatusActive, Schedulable: true, Credentials: map[string]any{"access_token": "fixture-before"},
			}
			if reason != "" {
				runtime.BlockProviderScheduling(row, time.Now().Add(time.Hour), reason)
			}
			decision := health.Apply(t.Context(), row, OpenAIResponseHealthInput{
				Observation: HealthObservation{Status: http.StatusUnauthorized, Body: []byte(`{"error":{"message":"expired"}}`)},
			})
			require.True(t, decision.StopScheduling)
			require.Equal(t, 1, repo.setErrCalls)
			identity := func() string { return providercore.RefreshCredentialIdentity(row) }
			require.True(t, runtime.Blocked(row.ID, identity))
			row.Credentials["access_token"] = "fixture-after"
			require.Equal(t, reason != "", runtime.Blocked(row.ID, identity))
		})
	}
}
