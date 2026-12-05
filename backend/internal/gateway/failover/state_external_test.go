package failover_test

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// TestOpenAIFirstOutputFailoverStopsAfterOneProviderSwitch passes eligible
// first-output failures through the public recovery budget. The first call
// consumes one switch, and the second reports exhaustion without increasing
// it.
func TestOpenAIFirstOutputFailoverStopsAfterOneProviderSwitch(t *testing.T) {
	failoverErr := &forwardcore.UpstreamFailoverError{SafeToFailoverAfterWrite: true}
	count := 0

	require.False(t, failover.FirstOutputExhausted(failoverErr.SafeToFailoverAfterWrite, &count))
	require.Equal(t, 1, count)
	require.True(t, failover.FirstOutputExhausted(failoverErr.SafeToFailoverAfterWrite, &count))
	require.Equal(t, 1, count)
}

// TestRateLimitSwitchSkipsSameProviderWait reproduces a rate limit with an active
// retry window. Recovery excludes the provider immediately without spending a
// same-provider attempt or installing retry-exhaustion cooldown.
func TestRateLimitSwitchSkipsSameProviderWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := &forwardcore.UpstreamFailoverError{StatusCode: http.StatusTooManyRequests, RetryableOnSameProvider: true, SameProviderRetryDeadline: time.Now().Add(2 * time.Minute), SameProviderRetryDelay: 8 * time.Second}
		require.False(t, failover.SameProviderRetryAllowed(failure.RetryFailure(), 0, 3))
		state := failover.NewFailoverState[*forwardcore.UpstreamFailoverError](3, true)
		state.SwitchCount = 1
		started := time.Now()
		action := state.HandleFailoverError(context.Background(), nil, 42, "antigravity", 3, failure)
		require.Equal(t, failover.FailoverContinue, action)
		require.Zero(t, time.Since(started))
		require.Contains(t, state.FailedProviderIDs, int64(42))
		require.Zero(t, state.SameProviderRetryCount[42])
		require.Equal(t, 2, state.SwitchCount)
		require.True(t, state.ForceCacheBilling)
	})
}

// TestRetryWaitSharesAdmissionAllowance spends two waits against one request.
// Their combined active delay stops at the admission limit while the original request
// context remains live for final upstream error delivery.
func TestRetryWaitSharesAdmissionAllowance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := scheduler.WithAdmissionBudget(context.Background())
		started := time.Now()
		require.True(t, failover.SleepWithContext(ctx, scheduler.AdmissionLimit-400*time.Millisecond))
		require.False(t, failover.SleepWithContext(ctx, 600*time.Millisecond))
		require.Equal(t, scheduler.AdmissionLimit, time.Since(started))
		require.NoError(t, ctx.Err())
		require.Zero(t, scheduler.AdmissionRemaining(ctx))
	})
}

// TestFailoverBudgetExhaustionPreservesTerminalFailure waits on a transient
// failure until admission expires. Recovery reports exhaustion rather than
// caller cancellation and retains the original error for response formatting.
func TestFailoverBudgetExhaustionPreservesTerminalFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := scheduler.WithAdmissionBudget(context.Background())
		failure := &forwardcore.UpstreamFailoverError{StatusCode: 503, RetryableOnSameProvider: true, SameProviderRetryDelay: scheduler.AdmissionLimit + time.Second}
		state := failover.NewFailoverState[*forwardcore.UpstreamFailoverError](3, false)
		require.Equal(t, failover.FailoverExhausted, state.HandleFailoverError(ctx, nil, 42, "openai", 3, failure))
		require.Same(t, failure, state.LastFailoverErr)
		require.NoError(t, ctx.Err())
	})
}
