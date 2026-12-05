package text

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// inputTokenFixture supplies input-count outcomes and records selection,
// exclusions and terminal handling.
type inputTokenFixture struct {
	platform string // selected count provider platform
	// ctx is returned for same-provider waiting. Tests supply a nonnil context,
	// including an already canceled one to stop before the next scripted count.
	ctx               context.Context // context used for retry waiting
	rateLimitPrepared bool            // replacement-selection preparation observed
	// results retains the test's failure pointers. Forward advances its local
	// queue and requires enough entries for the requested number of count
	// invocations.
	results             []*AttemptFailure // ordered retained input-count failure outcomes
	selected, forwarded int               // selection callback invocations and count execution calls
	excluded            []bool            // provider-one exclusion observations by selection
	failed, exhausted   bool              // terminal failure recorded and exhaustion callback ran
}

// Context returns the fixture context used during same-provider count waiting.
func (p *inputTokenFixture) Context() context.Context { return p.ctx }

// Select returns provider one with one same-provider retry and records its
// exclusion. The fixture observes the supplied exclusion set instead of
// enforcing it, so tests inspect the loop's produced state.
func (p *inputTokenFixture) Select(ids map[int64]struct{}) (Selection, bool, error) {
	p.selected++
	_, yes := ids[1]
	p.excluded = append(p.excluded, yes)
	return Selection{Provider: provider.ProviderSnapshot{ID: 1, Platform: p.platform}, RetryLimit: 1}, true, nil
}

// SelectionFailed records terminal input-count selection handling for fixture
// assertions.
func (p *inputTokenFixture) SelectionFailed(error, *AttemptFailure, bool) { p.failed = true }

// Forward counts execution and removes the next supplied input-count outcome.
// Tests provide enough queued outcomes for the loop; nil represents a
// successful count and resources are outside this fixture.
func (p *inputTokenFixture) Forward(Selection) *AttemptFailure {
	p.forwarded++
	value := p.results[0]
	p.results = p.results[1:]
	return value
}

// ForwardFailed records an ordinary terminal input-count error for assertions.
func (p *inputTokenFixture) ForwardFailed(Selection, error) { p.failed = true }

// Exhausted records classified input-count retry exhaustion for this fixture.
func (p *inputTokenFixture) Exhausted(*AttemptFailure) { p.exhausted = true }

// TestInputTokensRetryBoundaries supplies disallowed retries, zero switching
// allowance, canceled waiting and one allowed switch. The loop must stop at
// each stated boundary and produce exclusion evidence before the final
// successful count.
func TestInputTokensRetryBoundaries(t *testing.T) {
	failure := errors.New("failed")
	t.Run("不可重试错误立即展示", func(t *testing.T) {
		p := &inputTokenFixture{ctx: context.Background(), results: []*AttemptFailure{{Cause: failure, Policy: &failover.FailureInfo{}}}}
		RunInputTokens(p, 3)
		require.True(t, p.exhausted)
		require.Equal(t, 1, p.forwarded)
	})
	t.Run("换号预算零保持一次尝试", func(t *testing.T) {
		p := &inputTokenFixture{ctx: context.Background(), results: []*AttemptFailure{{Cause: failure, Policy: &failover.FailureInfo{RetryNext: true}}}}
		RunInputTokens(p, 0)
		require.True(t, p.exhausted)
		require.Equal(t, 1, p.selected)
	})
	t.Run("同提供商等待取消不追加执行", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		// Cancel before the scripted same-provider failure enters its delay. The
		// loop must stop waiting before it consumes another queued forwarding outcome.
		cancel()
		p := &inputTokenFixture{ctx: ctx, results: []*AttemptFailure{{Cause: failure, Policy: &failover.FailureInfo{RetryNext: true, RetryableOnSameProvider: true}}}}
		RunInputTokens(p, 3)
		require.Equal(t, 1, p.selected)
		require.Equal(t, 1, p.forwarded)
		require.False(t, p.exhausted)
	})
	t.Run("切换时排除失败提供商", func(t *testing.T) {
		p := &inputTokenFixture{ctx: context.Background(), results: []*AttemptFailure{{Cause: failure, Policy: &failover.FailureInfo{RetryNext: true}}, nil}}
		RunInputTokens(p, 1)
		require.Equal(t, []bool{false, true}, p.excluded)
		require.Equal(t, 2, p.forwarded)
	})
}

// TestInputTokensRateLimitExcludesProviderBeforeRetry supplies a retryable pool
// rate limit. Counting switches providers immediately and keeps its existing
// switch allowance instead of retrying the exhausted account.
func TestInputTokensRateLimitExcludesProviderBeforeRetry(t *testing.T) {
	p := &inputTokenFixture{ctx: context.Background(), results: []*AttemptFailure{{Cause: errors.New("rate limited"), Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: true}}, nil}}
	RunInputTokens(p, 1)
	require.Equal(t, []bool{false, true}, p.excluded)
	require.Equal(t, 2, p.forwarded)
}

// PrepareRetry records rate-limit switching preparation for the next count.
func (p *inputTokenFixture) PrepareRetry(failure *AttemptFailure, sameProvider bool) {
	p.rateLimitPrepared = failure.Policy.StatusCode == 429 && !sameProvider
}

// TestInputTokensRateLimitPreparesReplacementSelection supplies an upstream
// rate limit without any output. The adapter receives switching preparation
// before the next counting request selects its replacement account.
func TestInputTokensRateLimitPreparesReplacementSelection(t *testing.T) {
	p := &inputTokenFixture{ctx: context.Background(), results: []*AttemptFailure{{Cause: errors.New("rate limited"), Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true}}, nil}}
	RunInputTokens(p, 1)
	require.True(t, p.rateLimitPrepared)
	require.Equal(t, 2, p.selected)
}

// TestInputTokensAdmissionBudgetExhaustionDeliversFailure starts after earlier
// admission consumed most of the shared allowance. A retry wait ends with the
// existing failure while the original request remains available for error output.
func TestInputTokensAdmissionBudgetExhaustionDeliversFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := scheduler.WithAdmissionBudget(context.Background())
		// Leave less time than the ordinary same-provider wait consumes.
		require.True(t, failover.SleepWithContext(ctx, scheduler.AdmissionLimit-250*time.Millisecond))
		p := &inputTokenFixture{ctx: ctx, results: []*AttemptFailure{{Cause: errors.New("overloaded"), Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true, RetryableOnSameProvider: true}}}}
		RunInputTokens(p, 3)
		require.True(t, p.exhausted)
		require.Equal(t, 1, p.forwarded)
		require.NoError(t, ctx.Err())
	})
}

// TestOpenAIInputTokenRateLimitExhaustionRetainsAccount rejects upstream local
// replay on an OpenAI count request. Another selectable provider cannot turn
// exhausted upstream retries into authorization to change credentials.
func TestOpenAIInputTokenRateLimitExhaustionRetainsAccount(t *testing.T) {
	p := &inputTokenFixture{platform: "openai", ctx: context.Background(), results: []*AttemptFailure{{Cause: errors.New("limited"), Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true}}, nil}}
	RunInputTokens(p, 2)
	require.Equal(t, 1, p.forwarded)
	require.True(t, p.exhausted)
}

// TestOpenAIInputTokenRateLimitWaitCannotRenewBudget supplies a provider wait
// beyond the request allowance and a deadline shorter than its wait. Neither
// condition authorizes dispatch to the selected or another account afterward.
func TestOpenAIInputTokenRateLimitWaitCannotRenewBudget(t *testing.T) {
	for _, budget := range []bool{false, true} {
		t.Run(fmt.Sprintf("budget=%t", budget), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				if budget {
					ctx = scheduler.WithAdmissionBudget(ctx)
				}
				failure := &AttemptFailure{Cause: errors.New("limited"), Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond, RetryAfterMinimum: 2 * time.Second, SameProviderRetryDeadline: time.Now().Add(time.Second)}}
				p := &inputTokenFixture{platform: "openai", ctx: ctx, results: []*AttemptFailure{failure, nil}}
				RunInputTokens(p, 2)
				require.Equal(t, 1, p.forwarded)
				require.True(t, p.exhausted)
				require.Equal(t, []bool{false}, p.excluded)
			})
		})
	}
}
