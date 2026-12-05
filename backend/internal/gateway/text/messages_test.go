package text

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// messageFixture supplies serial Messages outcomes and records loop progress,
// completion and final service evidence.
type messageFixture struct {
	platform          string // optional selected provider platform override
	rateLimitPrepared bool   // rate-limit selection callback observed
	// outcomes is retained as a read-only script whose entries Forward selects by
	// its invocation counter. Mutable references inside each supplied outcome
	// stay shared with the test.
	outcomes                                          []Outcome // retained ordered forwarding outcome script
	prepares, selected, forwards, completed, switches int       // attempt preparation calls, selection callback invocations, forwarding callback invocations, completion callback invocations and switch callback invocations
	// finished and served capture Finish invocation and its served argument.
	// exhausted and forcedStream capture terminal Exhausted handling and its
	// stream argument; the fixture records those separate callback pairs
	// serially.
	finished, served, exhausted, forcedStream bool // Finish callback ran, request marked served, terminal exhaustion observed and captured exhaustion stream flag
}

// queueMessageFixture rejects the first provider before forwarding and records
// cleanup so capacity recovery can be verified independently of upstream errors.
type queueMessageFixture struct {
	*messageFixture
	abandoned   []int64 // providers retired before another selection
	unavailable bool    // replacement candidate pool exhausted
	queueScope  string  // overridden queue rejection scope
	finalErr    error   // terminal local admission error
	penalties   int     // upstream health suppression calls
}

// Context returns an active background context for Messages fixture retries.
func (*messageFixture) Context() context.Context { return context.Background() }

// Begin accepts fixture lifecycle start without allocating any request
// resources.
func (*messageFixture) Begin() {}

// Finish records lifecycle completion and the supplied served decision.
func (p *messageFixture) Finish(served bool) { p.finished = true; p.served = served }

// PrepareAttempt counts fresh preparation and permits another fixture
// selection.
func (p *messageFixture) PrepareAttempt() bool { p.prepares++; return true }

// Select returns a newly numbered Anthropic candidate for each fixture
// invocation.
func (p *messageFixture) Select(map[int64]struct{}) (Selection, error) {
	p.selected++
	return Selection{Provider: provider.ProviderSnapshot{ID: int64(p.selected), Platform: fixturePlatform(p.platform)}}, nil
}

// FirstSelectionFailure accepts initial fixture failure without producing
// client output.
func (*messageFixture) FirstSelectionFailure(error, bool) {}

// SingleProviderRetry accepts fixture retry observation without changing
// supplied outcomes.
func (*messageFixture) SingleProviderRetry() {}

// Canceled accepts cancellation observation without altering this fixture's
// recorded counters.
func (*messageFixture) Canceled() {}

// Exhausted records terminal classified failure and its changed-output bool.
func (p *messageFixture) Exhausted(_ *AttemptFailure, _ string, stream bool) {
	p.exhausted = true
	p.forcedStream = stream
}

// Intercept leaves this fixture request available for acquisition and
// forwarding.
func (*messageFixture) Intercept() bool { return false }

// Acquire permits forwarding while the fixture owns no external resources.
func (*messageFixture) Acquire() (bool, error) { return true, nil }

// Forward advances the fixture outcome cursor and returns the retained value.
// Reading past supplied outcomes yields Stop, preventing an unexpected loop
// continuation from indexing beyond the scripted fixture.
func (p *messageFixture) Forward(AttemptState) Outcome {
	i := p.forwards
	p.forwards++
	if i >= len(p.outcomes) {
		return Outcome{Stop: true}
	}
	return p.outcomes[i]
}

// PolicyFailure accepts fixture refusal handling without producing request
// output.
func (*messageFixture) PolicyFailure(error) {}

// Fallback declines group recovery for every supplied Messages fixture error.
func (*messageFixture) Fallback(error, bool) bool { return false }

// OtherFailure accepts fixture error observation without changing completion
// counters.
func (*messageFixture) OtherFailure(error) {}

// Complete counts completion capture requested by the Messages loop.
func (p *messageFixture) Complete(AttemptState) { p.completed++ }

// Success accepts provider-success observation without performing funds
// persistence work.
func (*messageFixture) Success() {}

// Switched counts allowed failover continuation observed by this Messages
// fixture.
func (p *messageFixture) Switched() { p.switches++ }

// Abandon accepts fixture target retirement without owning external provider
// resources.
func (*messageFixture) Abandon(int64) {}

// TempUnscheduleRetryableError accepts fixture scheduling feedback without
// mutating provider state.
func (*messageFixture) TempUnscheduleRetryableError(context.Context, int64, *AttemptFailure) {}

// TestMessagesKeepPartialCompletionPerEntry runs ordinary partial failure with
// completion disabled and enabled. The selected option must control callback
// count and Finish's served flag while forwarding occurs once.
func TestMessagesKeepPartialCompletionPerEntry(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		p := &messageFixture{outcomes: []Outcome{{Err: errors.New("stream ended"), HasResult: true}}}
		RunMessages(MessageOptions{MaxSwitches: 3, CompletePartialFailure: enabled}, p)
		require.Equal(t, 1, p.forwards)
		require.True(t, p.finished)
		require.Equal(t, enabled, p.served)
		want := 0
		if enabled {
			want = 1
		}
		require.Equal(t, want, p.completed)
	}
}

// TestMessagesRetryRebuildsAndCompletesOnlyFinalAttempt supplies a classified
// transient failure followed by success. The loop must prepare and forward
// twice, observe one continuation, and capture completion only for the final
// result.
func TestMessagesRetryRebuildsAndCompletesOnlyFinalAttempt(t *testing.T) {
	err := errors.New("temporary failure")
	p := &messageFixture{outcomes: []Outcome{{Err: err, Failure: &AttemptFailure{Cause: err, Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true}}}, {HasResult: true}}}
	RunMessages(MessageOptions{MaxSwitches: 3, CompletePartialFailure: true}, p)
	require.Equal(t, 2, p.prepares)
	require.Equal(t, 2, p.forwards)
	require.Equal(t, 1, p.completed)
	require.Equal(t, 1, p.switches)
	require.True(t, p.served)
}

// TestMessagesWrittenFailureCannotSwitchOrComplete marks changed output on a
// classified forwarding failure. The loop must stop after one selection,
// request stream-safe exhaustion, and leave retry and completion counters at
// zero.
func TestMessagesWrittenFailureCannotSwitchOrComplete(t *testing.T) {
	err := errors.New("failure after output")
	p := &messageFixture{outcomes: []Outcome{{Err: err, HasResult: true, OutputChanged: true, Failure: &AttemptFailure{Cause: err, Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true}}}}}
	RunMessages(MessageOptions{MaxSwitches: 3, CompletePartialFailure: true}, p)
	require.Equal(t, 1, p.selected)
	require.Zero(t, p.switches)
	require.Zero(t, p.completed)
	require.True(t, p.exhausted)
	require.True(t, p.forcedStream)
	require.True(t, p.finished)
}

// Acquire refuses the first candidate and admits the following provider.
func (p *queueMessageFixture) Acquire() (bool, error) {
	if p.selected == 1 {
		scope := p.queueScope
		if scope == "" {
			scope = "provider"
		}
		return false, &scheduler.WaitQueueFullError{SlotType: scope}
	}
	return true, nil
}

// Abandon records capacity-only retirement without applying upstream feedback.
func (p *queueMessageFixture) Abandon(id int64) {
	p.abandoned = append(p.abandoned, id)
}

// TestMessagesProviderQueueFullSelectsAnotherProvider verifies that rejected
// provider admission can select a new target before any upstream call occurs.
func TestMessagesProviderQueueFullSelectsAnotherProvider(t *testing.T) {
	p := &queueMessageFixture{messageFixture: &messageFixture{outcomes: []Outcome{{HasResult: true}}}}
	RunMessages(MessageOptions{MaxSwitches: 1}, p)
	require.Equal(t, 2, p.selected)
	require.Equal(t, 1, p.forwards)
	require.Equal(t, 1, p.completed)
	require.Equal(t, []int64{1}, p.abandoned)
	require.True(t, p.served)
}

// Select reports exhausted replacement capacity when the scripted pool has
// no other provider; otherwise its next numbered provider is available.
func (p *queueMessageFixture) Select(excluded map[int64]struct{}) (Selection, error) {
	if p.unavailable && p.selected > 0 {
		return Selection{}, scheduler.ErrNoAvailableProviders
	}
	return p.messageFixture.Select(excluded)
}

// FirstSelectionFailure retains the final local error for protocol assertions.
func (p *queueMessageFixture) FirstSelectionFailure(err error, _ bool) {
	p.finalErr = err
}

// TempUnscheduleRetryableError records any upstream penalty applied to local rejection.
func (p *queueMessageFixture) TempUnscheduleRetryableError(context.Context, int64, *AttemptFailure) {
	p.penalties++
}

// TestMessagesProviderQueueFullRetainsTerminalCause checks budget exhaustion
// and an empty replacement pool. Both stop with local capacity attribution and
// perform no forwarding, completion, or upstream health suppression.
func TestMessagesProviderQueueFullRetainsTerminalCause(t *testing.T) {
	for _, tc := range []struct {
		name        string // capacity exhaustion scenario label
		maxSwitches int    // allowed provider replacement count
		unavailable bool   // replacement candidate pool exhausted
	}{
		{name: "budget", maxSwitches: 0},
		{name: "no_candidate", maxSwitches: 2, unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &queueMessageFixture{messageFixture: &messageFixture{}, unavailable: tc.unavailable}
			observed := &messageExecutionObservation{MessagePorts: p}
			RunMessages(MessageOptions{MaxSwitches: tc.maxSwitches}, observed)
			var full *scheduler.WaitQueueFullError
			require.ErrorAs(t, p.finalErr, &full)
			require.Equal(t, "provider", full.SlotType)
			require.ErrorIs(t, observed.err, p.finalErr)
			require.Zero(t, p.forwards)
			require.Zero(t, p.completed)
			require.Zero(t, p.penalties)
			require.False(t, p.served)
		})
	}
}

// TestMessagesUserQueueFullDoesNotReselect protects user admission from being
// treated as provider capacity. The request stops on its first selected target.
func TestMessagesUserQueueFullDoesNotReselect(t *testing.T) {
	p := &queueMessageFixture{messageFixture: &messageFixture{}, queueScope: "user"}
	RunMessages(MessageOptions{MaxSwitches: 3}, p)
	require.Equal(t, 1, p.selected)
	require.Empty(t, p.abandoned)
	require.Zero(t, p.forwards)
	require.Zero(t, p.penalties)
	var full *scheduler.WaitQueueFullError
	require.ErrorAs(t, p.finalErr, &full)
	require.Equal(t, "user", full.SlotType)
}

// TestMessagesQueueRecoveryClearsRejectedObservation exercises the executor
// wrapper so an intermediate refusal cannot survive a successful replacement.
func TestMessagesQueueRecoveryClearsRejectedObservation(t *testing.T) {
	p := &queueMessageFixture{messageFixture: &messageFixture{outcomes: []Outcome{{HasResult: true}}}}
	observed := &messageExecutionObservation{MessagePorts: p}
	RunMessages(MessageOptions{MaxSwitches: 1}, observed)
	require.NoError(t, observed.err)
	require.Equal(t, 1, observed.result.Attempts)
	require.Equal(t, int64(2), observed.result.Provider.ID)
	require.Equal(t, 1, p.completed)
	require.Zero(t, p.penalties)
}

// PrepareRetry records rate-limit switching preparation for the next selection.
func (p *messageFixture) PrepareRetry(failure *AttemptFailure, sameProvider bool) {
	p.rateLimitPrepared = failure.Policy.StatusCode == 429 && !sameProvider
}

// TestMessagesRateLimitPreparesReplacementSelection supplies a rate limit before
// output begins. The loop prepares immediate replacement selection before the
// next attempt and completes only the successful provider.
func TestMessagesRateLimitPreparesReplacementSelection(t *testing.T) {
	cause := errors.New("rate limited")
	p := &messageFixture{outcomes: []Outcome{{Err: cause, Failure: &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: true}}}, {HasResult: true}}}
	RunMessages(MessageOptions{MaxSwitches: 1}, p)
	require.True(t, p.rateLimitPrepared)
	require.Equal(t, 2, p.selected)
	require.Equal(t, 1, p.completed)
}

// fixturePlatform returns an explicit provider platform or the original Anthropic fixture default.
func fixturePlatform(platform string) string {
	if platform == "" {
		return "anthropic"
	}
	return platform
}

// TestOpenAIMessagesRateLimitExhaustionRetainsAccount rejects replay after an
// official OpenAI rate limit. Exhaustion terminates the Messages request before
// a second credential can be selected or used.
func TestOpenAIMessagesRateLimitExhaustionRetainsAccount(t *testing.T) {
	cause := errors.New("limited")
	p := &messageFixture{platform: "openai", outcomes: []Outcome{{Err: cause, Failure: &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true}}}, {HasResult: true}}}
	RunMessages(MessageOptions{MaxSwitches: 2}, p)
	require.Equal(t, 1, p.forwards)
	require.True(t, p.exhausted)
}
