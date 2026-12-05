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

// responseFixture supplies serial Responses outcomes and records retries,
// partial handling and completion callbacks.
type responseFixture struct {
	platform string          // selected provider platform for policy tests
	ctx      context.Context // optional request admission context
	// outcomes is retained and read by the Forward cursor. Mutable result
	// references inside its entries remain shared, and exhausted scripts yield
	// Stop for terminal fixture handling.
	outcomes []ResponseOutcome // retained ordered response outcome script
	// skipFirst sets Skip on the first captured selection. That fixture path
	// tests candidate exclusion before forwarding while the ordinary switch
	// counter stays unchanged.
	skipFirst                                                            bool    // skip first unsupported continuation candidate
	selected, forwarded, completed, switched, waited, partial, exhausted int     // selection callback invocations, forwarding callback invocations, completion capture calls, switch observation calls, retry delay observations, partial-image handling calls and exhaustion handling calls
	providers                                                            []int64 // selected provider identifiers in order
	failures, failed, successes                                          int     // OtherFailure callback invocations, Failed callback invocations and Success callback invocations
}

// capacityResponseFixture rejects the first selected provider before forwarding,
// then permits a later provider to use the normal successful response script.
type capacityResponseFixture struct {
	*responseFixture
	acquisitions                int             // provider admission attempts observed
	rejectAll                   bool            // all selected providers reject admission
	selectionErr                error           // later selection's terminal failure
	terminalErr                 error           // final error presented by loop
	terminalFailure             *AttemptFailure // last selected attempt's failure
	selectionErrorAfterAcquires int             // admission count before selection failure
}

// rateLimitSelectionFixture injects one retry-selection failure after the original
// upstream rate limit, separating local slot refusal from eligibility exhaustion.
type rateLimitSelectionFixture struct {
	*responseFixture       // ordinary scripted responses and callback observations
	retryError       error // failure for the first pinned retry selection
}

// quotaRetryFixture records attempts to prepare a replacement after OAuth quota failure.
type quotaRetryFixture struct {
	*responseFixture      // scripted forwarding conditions
	quotaPreparations int // observed replacement preparation calls
}

// PrepareAccountQuotaRetry accepts the fixture's quota change and records each preparation.
func (p *quotaRetryFixture) PrepareAccountQuotaRetry(*AttemptFailure) bool {
	p.quotaPreparations++
	return true
}

// Context supplies the fixture request lifetime used for Responses waiting.
// An omitted context uses a live background context so existing scenarios
// exercise ordinary retry behavior without installing admission state.
func (p *responseFixture) Context() context.Context {
	if p.ctx != nil {
		return p.ctx
	}
	return context.Background()
}

// CanAttempt permits each scripted Responses fixture execution to select again.
func (*responseFixture) CanAttempt() bool { return true }

// Select returns provider one until excluded, then provider two, and records
// selected identifiers. skipFirst marks its first captured candidate
// unsupported, while repeated excluded-provider enforcement beyond these two
// choices remains outside this fixture.
func (p *responseFixture) Select(excluded map[int64]struct{}) (ResponseSelection, error) {
	p.selected++
	id := int64(1)
	if _, ok := excluded[id]; ok {
		id = 2
	}
	selected := ResponseSelection{Selection: Selection{Provider: provider.ProviderSnapshot{ID: id, Platform: p.platform}, RetryLimit: 2}, Available: true}
	if p.skipFirst && p.selected == 1 {
		selected.Skip = &AttemptFailure{Cause: errors.New("HTTP continuation unsupported")}
	}
	p.providers = append(p.providers, id)
	return selected, nil
}

// SelectionFailure accepts fixture selection diagnostics without recording
// extra callback counters.
func (*responseFixture) SelectionFailure(error, int, *AttemptFailure) {}

// Acquire permits fixture forwarding while no external provider resource is
// owned.
func (*responseFixture) Acquire() (bool, error) { return true, nil }

// Forward advances the supplied outcome cursor and returns its retained value.
// Running past that script yields Stop, so unexpected continuation ends safely
// without indexing beyond fixture input.
func (p *responseFixture) Forward() ResponseOutcome {
	index := p.forwarded
	p.forwarded++
	if index >= len(p.outcomes) {
		return ResponseOutcome{Outcome: Outcome{Stop: true}}
	}
	return p.outcomes[index]
}

// PartialImages counts the loop's retained partial-image error handling
// callback.
func (p *responseFixture) PartialImages(error) { p.partial++ }

// RetryReady permits every classified fixture failure to enter recovery
// decisions.
func (*responseFixture) RetryReady(*AttemptFailure) bool { return true }

// RetryWait counts an observed same-provider delay before the loop waits.
func (p *responseFixture) RetryWait(*AttemptFailure, int, int, time.Duration) { p.waited++ }

// Exhausted counts terminal classified recovery failures in this Responses
// fixture.
func (p *responseFixture) Exhausted(*AttemptFailure) { p.exhausted++ }

// Switched counts ordinary provider-switch observations before final budget
// evaluation.
func (p *responseFixture) Switched() { p.switched++ }

// Switching accepts allowed-transition details without modifying this fixture's
// counters.
func (*responseFixture) Switching(*AttemptFailure, int, int) {}

// OtherFailure counts ordinary or native-partial error handling before
// completion.
func (p *responseFixture) OtherFailure(error) { p.failures++ }

// Failed counts final failure handling after a fixture result is captured.
func (p *responseFixture) Failed() { p.failed++ }

// Complete counts completion capture requested by the Responses loop.
func (p *responseFixture) Complete() { p.completed++ }

// Success counts successful or retained-image provider feedback requested by
// execution.
func (p *responseFixture) Success() { p.successes++ }

// Completed accepts final switch-count reporting without changing fixture
// observations.
func (*responseFixture) Completed(int) {}

// TestResponsesUnsupportedContinuationSkipsWithoutSwitchBudget marks the first
// candidate unsupported and supplies a successful next target. The loop must
// exclude that candidate without spending a zero switch allowance or forwarding
// it.
func TestResponsesUnsupportedContinuationSkipsWithoutSwitchBudget(t *testing.T) {
	p := &responseFixture{skipFirst: true, outcomes: []ResponseOutcome{{Outcome: Outcome{HasResult: true}}}}
	RunResponses(ResponseOptions{MaxSwitches: 0}, p)
	require.Equal(t, []int64{1, 2}, p.providers)
	require.Equal(t, 1, p.forwarded)
	require.Zero(t, p.switched)
	require.Equal(t, 1, p.completed)
}

// TestResponsesSameProviderBudgetThenSingleCompletion supplies two classified
// failures and a success with one same-provider retry allowed. Execution must
// wait once, switch once, and complete only the final attempt.
func TestResponsesSameProviderBudgetThenSingleCompletion(t *testing.T) {
	cause := errors.New("temporary failure")
	failed := ResponseOutcome{Outcome: Outcome{Err: cause, Failure: &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryMax: 1, SameProviderRetryDelay: time.Millisecond}}}}
	p := &responseFixture{outcomes: []ResponseOutcome{failed, failed, {Outcome: Outcome{HasResult: true}}}}
	RunResponses(ResponseOptions{MaxSwitches: 1}, p)
	require.Equal(t, []int64{1, 1, 2}, p.providers)
	require.Equal(t, 1, p.waited)
	require.Equal(t, 1, p.switched)
	require.Equal(t, 1, p.completed)
}

// TestResponsesPartialImagesDoNotRetry supplies an error with retained
// image-result evidence and a retry policy. The image path must handle the
// partial error and complete once while keeping switch count zero.
func TestResponsesPartialImagesDoNotRetry(t *testing.T) {
	cause := errors.New("stream interrupted")
	p := &responseFixture{outcomes: []ResponseOutcome{{Images: true, Outcome: Outcome{Err: cause, HasResult: true, Failure: &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{RetryNext: true}}}}}}
	RunResponses(ResponseOptions{MaxSwitches: 3}, p)
	require.Equal(t, 1, p.forwarded)
	require.Equal(t, 1, p.partial)
	require.Zero(t, p.switched)
	require.Equal(t, 1, p.completed)
}

// TestResponsesFirstOutputRecoveryHasSeparateBudget supplies repeated
// first-output recovery failures under a large ordinary switch allowance. The
// separate allowance must end after one switch, with exhaustion and zero
// completion callbacks.
func TestResponsesFirstOutputRecoveryHasSeparateBudget(t *testing.T) {
	cause := errors.New("no semantic output")
	failure := ResponseOutcome{FirstOutputRecovery: true, Outcome: Outcome{Err: cause, Failure: &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{RetryNext: true}}}}
	p := &responseFixture{outcomes: []ResponseOutcome{failure, failure}}
	RunResponses(ResponseOptions{MaxSwitches: 10, FirstOutputBudget: true}, p)
	require.Equal(t, 2, p.forwarded)
	require.Equal(t, 1, p.switched)
	require.Equal(t, 1, p.exhausted)
	require.Zero(t, p.completed)
}

// Acquire reproduces queue rejection before any upstream work is performed.
// The next selected provider has capacity available for the request.
func (p *capacityResponseFixture) Acquire() (bool, error) {
	p.acquisitions++
	if p.acquisitions == 1 || p.rejectAll {
		return false, &scheduler.WaitQueueFullError{SlotType: "provider"}
	}
	return true, nil
}

// TestResponsesQueueFullSelectsAnotherProvider reproduces a queue filling after
// selection. The original provider receives no upstream call and the available
// replacement completes the request exactly once.
func TestResponsesQueueFullSelectsAnotherProvider(t *testing.T) {
	p := &capacityResponseFixture{responseFixture: &responseFixture{
		outcomes: []ResponseOutcome{{Outcome: Outcome{HasResult: true}}},
	}}
	RunResponses(ResponseOptions{MaxSwitches: 1}, p)
	require.Equal(t, []int64{1, 2}, p.providers)
	require.Equal(t, 1, p.forwarded)
	require.Equal(t, 1, p.completed)
	require.Zero(t, p.switched)
}

// Select optionally exhausts alternatives after the first captured candidate.
// Other fixtures retain the ordinary deterministic two-provider selection order.
func (p *capacityResponseFixture) Select(excluded map[int64]struct{}) (ResponseSelection, error) {
	if p.selected > 0 && p.selectionErr != nil && p.acquisitions >= p.selectionErrorAfterAcquires {
		return ResponseSelection{}, p.selectionErr
	}
	return p.responseFixture.Select(excluded)
}

// SelectionFailure captures final admission evidence without writing protocol output.
func (p *capacityResponseFixture) SelectionFailure(err error, _ int, last *AttemptFailure) {
	p.terminalErr = err
	p.terminalFailure = last
}

// TestResponsesQueueFullUsesExistingSwitchBudget fills every selected queue.
// The loop spends its configured switch allowance and returns capacity failure
// without forwarding or reporting an upstream health failure.
func TestResponsesQueueFullUsesExistingSwitchBudget(t *testing.T) {
	for _, allowance := range []int{0, 1} {
		p := &capacityResponseFixture{responseFixture: &responseFixture{}, rejectAll: true}
		RunResponses(ResponseOptions{MaxSwitches: allowance}, p)
		require.Equal(t, allowance+1, p.acquisitions)
		require.Zero(t, p.forwarded)
		require.Zero(t, p.completed)
		require.Zero(t, p.switched)
		var queueFull *scheduler.WaitQueueFullError
		require.ErrorAs(t, p.terminalErr, &queueFull)
		require.Equal(t, "provider", queueFull.SlotType)
	}
}

// TestResponsesQueueFullRetainsCauseWhenAlternativesExhaust preserves admission
// evidence across an empty replacement pool. Protocol adapters can render the
// original 429 instead of interpreting exclusion as an upstream 502.
func TestResponsesQueueFullRetainsCauseWhenAlternativesExhaust(t *testing.T) {
	p := &capacityResponseFixture{responseFixture: &responseFixture{}, selectionErr: scheduler.ErrNoAvailableProviders}
	RunResponses(ResponseOptions{MaxSwitches: 2}, p)
	require.ErrorIs(t, p.terminalErr, scheduler.ErrNoAvailableProviders)
	require.NotNil(t, p.terminalFailure)
	var queueFull *scheduler.WaitQueueFullError
	require.ErrorAs(t, p.terminalFailure.Cause, &queueFull)
	require.Zero(t, p.forwarded)
}

// TestResponsesAcquiredReplacementClearsQueueFailure recovers local queue
// pressure before a later upstream retry fails selection. The prior local
// admission cause must not relabel that later failure as queue-full 429.
func TestResponsesAcquiredReplacementClearsQueueFailure(t *testing.T) {
	cause := errors.New("upstream unavailable")
	failure := &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{
		StatusCode: 503, RetryNext: true, RetryableOnSameProvider: true,
		SameProviderRetryMax: 1, SameProviderRetryDelay: time.Millisecond,
	}}
	p := &capacityResponseFixture{
		responseFixture: &responseFixture{outcomes: []ResponseOutcome{{Outcome: Outcome{Err: cause, Failure: failure}}}},
		selectionErr:    scheduler.ErrNoAvailableProviders, selectionErrorAfterAcquires: 2,
	}
	RunResponses(ResponseOptions{MaxSwitches: 2}, p)
	require.Equal(t, 1, p.forwarded)
	require.Equal(t, 1, p.waited)
	require.ErrorIs(t, p.terminalErr, scheduler.ErrNoAvailableProviders)
	require.Nil(t, p.terminalFailure)
}

// TestResponsesRateLimitSwitchesBeforeSameProviderRetry supplies a pool failure
// with a live retry window. The next attempt selects another provider without
// consuming the original provider's delay or retry count.
func TestResponsesRateLimitSwitchesBeforeSameProviderRetry(t *testing.T) {
	cause := errors.New("rate limited")
	failure := &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond, SameProviderRetryDeadline: time.Now().Add(2 * time.Minute)}}
	p := &responseFixture{outcomes: []ResponseOutcome{{Outcome: Outcome{Err: cause, Failure: failure}}, {Outcome: Outcome{HasResult: true}}}}
	RunResponses(ResponseOptions{MaxSwitches: 1}, p)
	require.Equal(t, []int64{1, 2}, p.providers)
	require.Zero(t, p.waited)
	require.Equal(t, 1, p.completed)
}

// TestResponsesAdmissionBudgetExhaustionDeliversFailure supplies a retry delay
// longer than the request's shared allowance. The loop formats the existing
// failure when the allowance ends, without canceling the request or forwarding again.
func TestResponsesAdmissionBudgetExhaustionDeliversFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("overloaded")
		ctx := scheduler.WithAdmissionBudget(context.Background())
		p := &responseFixture{ctx: ctx, outcomes: []ResponseOutcome{{Outcome: Outcome{Err: cause, Failure: &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: scheduler.AdmissionLimit + time.Second}}}}}}
		started := time.Now()
		RunResponses(ResponseOptions{MaxSwitches: 3}, p)
		require.Equal(t, 1, p.exhausted)
		require.Equal(t, 1, p.forwarded)
		require.Equal(t, scheduler.AdmissionLimit, time.Since(started))
		require.NoError(t, ctx.Err())
	})
}

// TestOpenAIRateLimitRetainsAccountWithoutStickySession models a retryable upstream
// rate limit on an official OpenAI account. Its next attempt retains that account
// even though a second account is eligible and no sticky session exists.
func TestOpenAIRateLimitRetainsAccountWithoutStickySession(t *testing.T) {
	cause := errors.New("openai rate limit")
	failure := &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond}}
	p := &responseFixture{platform: "openai", outcomes: []ResponseOutcome{{Outcome: Outcome{Err: cause, Failure: failure}}, {Outcome: Outcome{HasResult: true}}}}
	RunResponses(ResponseOptions{MaxSwitches: 1}, p)
	require.Equal(t, []int64{1, 1}, p.providers)
	require.Equal(t, 1, p.waited)
}

// TestOpenAIRateLimitExhaustionDoesNotSwitch rejects further retries on the
// selected OpenAI account. Exhaustion returns the original upstream failure
// without executing another available provider.
func TestOpenAIRateLimitExhaustionDoesNotSwitch(t *testing.T) {
	cause := errors.New("openai rate limit")
	failure := &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true}}
	p := &responseFixture{platform: "openai", outcomes: []ResponseOutcome{{Outcome: Outcome{Err: cause, Failure: failure}}, {Outcome: Outcome{HasResult: true}}}}
	RunResponses(ResponseOptions{MaxSwitches: 1}, p)
	require.Equal(t, []int64{1}, p.providers)
	require.Equal(t, 1, p.exhausted)
}

// TestOpenAIAccountQuotaRetryRequiresLiveAdmission verifies that cancellation
// and exhausting the shared admission time both stop before replacement
// preparation, even when another account is otherwise available.
func TestOpenAIAccountQuotaRetryRequiresLiveAdmission(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				ctx := scheduler.WithAdmissionBudget(parent)
				if canceled {
					cancel()
				} else {
					_, finish := scheduler.BeginAdmission(ctx)
					// Use virtual time to spend the entire allowance before observing
					// the request's quota error between attempts.
					time.Sleep(scheduler.AdmissionLimit)
					finish()
				}
				cause := errors.New("account quota exhausted")
				failure := &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{
					StatusCode: 429, RetryNext: true, OpenAIAccountQuotaExhausted: true,
				}}
				p := &quotaRetryFixture{responseFixture: &responseFixture{
					platform: "openai", ctx: ctx,
					outcomes: []ResponseOutcome{{Outcome: Outcome{Err: cause, Failure: failure}}},
				}}
				RunResponses(ResponseOptions{MaxSwitches: 2}, p)
				require.Equal(t, []int64{1}, p.providers)
				require.Zero(t, p.quotaPreparations)
				require.Zero(t, p.completed)
				if !canceled {
					require.Equal(t, 1, p.exhausted)
				}
			})
		})
	}
}

// Select fails the first retry selection before delegating later pool choices.
func (p *rateLimitSelectionFixture) Select(excluded map[int64]struct{}) (ResponseSelection, error) {
	if p.selected == 1 && p.retryError != nil {
		err := p.retryError
		p.retryError = nil
		return ResponseSelection{}, err
	}
	return p.responseFixture.Select(excluded)
}

// TestOpenAIRateLimitSwitchRequiresLocalCapacityProof compares a busy local slot
// with unavailable eligibility during pinned retry. Only the local slot refusal
// permits the idle second provider to execute this request.
func TestOpenAIRateLimitSwitchRequiresLocalCapacityProof(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprintf("busy=%t", busy), func(t *testing.T) {
			cause := errors.New("openai rate limit")
			failure := &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond}}
			p := &rateLimitSelectionFixture{responseFixture: &responseFixture{platform: "openai", outcomes: []ResponseOutcome{{Outcome: Outcome{Err: cause, Failure: failure}}, {Outcome: Outcome{HasResult: true}}}}, retryError: scheduler.ErrNoAvailableProviders}
			if busy {
				p.retryError = scheduler.ErrOpenAIRetryProviderBusy
			}
			RunResponses(ResponseOptions{MaxSwitches: 1}, p)
			if busy {
				require.Equal(t, []int64{1, 2}, p.providers)
			} else {
				require.Equal(t, []int64{1}, p.providers)
				require.Equal(t, 1, p.exhausted)
			}
		})
	}
}

// TestOpenAIRateLimitDeadlineExpiresDuringWait supplies a same-account retry
// deadline shorter than its required wait. The loop returns the original rate
// limit without another dispatch after that deadline elapses.
func TestOpenAIRateLimitDeadlineExpiresDuringWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("limited")
		failure := &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond, RetryAfterMinimum: 2 * time.Second, SameProviderRetryDeadline: time.Now().Add(time.Second)}}
		p := &responseFixture{platform: "openai", outcomes: []ResponseOutcome{{Outcome: Outcome{Err: cause, Failure: failure}}, {Outcome: Outcome{HasResult: true}}}}
		RunResponses(ResponseOptions{MaxSwitches: 2}, p)
		require.Equal(t, []int64{1}, p.providers)
		require.Equal(t, 1, p.exhausted)
	})
}
