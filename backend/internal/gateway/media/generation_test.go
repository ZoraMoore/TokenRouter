package media

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// generation_test.go verifies media recovery with scripted forwarding and
// capacity decisions. Tests distinguish upstream rate limits from local slot
// denial, retain partial image completion, and inspect cleanup without making
// real provider requests or modifying shared production capacity.

// generationStub scripts media outcomes and observes serial lifecycle
// callback order.
type generationStub struct {
	// selected indexes scripted outcomes; activated and acquired count earlier
	// phases, while released, completed, switched and keepaliveStopped count
	// later callbacks. Serial tests compare these totals with event order to
	// distinguish partial completion and recovery.
	selected, activated, acquired, released, completed, switched, keepaliveStopped int // selection sequence number, provider activation calls, admission callback calls, release callback invocations, completion callback calls, adapter switch calls and keepalive stop invocations
	// outcomes retains one entry per selection and its result pointers. Tests
	// provide sufficient entries for reached forwarding calls and keep the
	// script stable until assertions.
	outcomes  []GenerationOutcome // shared ordered media outcome script
	immediate []bool              // immediate-slot selection observations
	excluded  []bool              // original provider exclusion observations
	// reports appends each ReportGeneration success flag in call order. The
	// slice belongs to the serial fixture and remains available to inspect
	// user-error versus provider-failure feedback.
	reports []bool // owned scheduling success-flag observations
	// terminal points to EndGeneration's copied argument after that callback
	// runs. Nested result pointers remain shared, and tests inspect the
	// terminal stage after loop completion.
	terminal *GenerationFailure // optional retained terminal failure value
	events   []string           // serial callback event sequence
	// rejected controls eligibility admission and gone reports adapter client
	// departure. The flags operate independently and do not cancel ctx or
	// exercise a real provider probe.
	rejected, gone bool // fixture rejects eligibility and adapter reports departure
}

// capacityGenerationStub refuses the first provider before any media execution.
type capacityGenerationStub struct {
	*generationStub
	alwaysFull    bool // every selected provider refuses admission
	noReplacement bool // selection exhausts after initial refusal
}

// openAIRetryGenerationStub separates actual dispatches from pool selections
// so a retry cannot masquerade as a new selection that happens to choose A.
type openAIRetryGenerationStub struct {
	*generationStub          // common lifecycle observations
	dispatches      []int64  // actual upstream account sequence
	bodies          [][]byte // independent copies of replayed source bodies
	busyRetry       bool     // A loses local capacity before its retry
	retryChecks     int      // fixed-account reacquisition requests
}

// SelectGeneration returns provider one with retry limit one while
// advancing the script index. It ignores exclusions, so tests measure loop
// accounting and do not enforce routing eligibility through this fixture.
func (p *generationStub) SelectGeneration(ctx context.Context, excluded map[int64]struct{}) (GenerationSelection, bool, error) {
	p.selected++
	p.immediate = append(p.immediate, scheduler.RequiresImmediateProviderSlot(ctx))
	_, blocked := excluded[1]
	p.excluded = append(p.excluded, blocked)
	return GenerationSelection{Provider: provider.ProviderSnapshot{ID: 1}, RetryLimit: 1}, true, nil
}

// ActivateGeneration counts selected-provider activation before the fixture
// admission callback runs.
func (p *generationStub) ActivateGeneration(GenerationSelection) { p.activated++ }

// GenerationEligible returns eligibility opposite to the fixture rejected
// flag and a fixed reason. It performs no external probe, letting tests
// isolate rejection budgets from provider eligibility I/O.
func (p *generationStub) GenerationEligible(context.Context, GenerationSelection) (bool, string, error) {
	return !p.rejected, "denied", nil
}

// AcquireGeneration admits every reached call and returns a counting
// release callback. Release also appends its event so tests can compare
// slot cleanup with reporting, completion and keepalive shutdown.
func (p *generationStub) AcquireGeneration(context.Context, GenerationSelection) (func(), bool, error) {
	p.acquired++
	return func() { p.released++; p.events = append(p.events, "release") }, true, nil
}

// StartGenerationKeepalive returns a stopper that records its count and
// event when called. The fixture starts no goroutine or writer, so tests
// observe loop lifecycle ordering rather than keepalive byte delivery.
func (p *generationStub) StartGenerationKeepalive() func() {
	return func() { p.keepaliveStopped++; p.events = append(p.events, "keepalive_stop") }
}

// ForwardGeneration returns the outcome indexed by the preceding selection
// count. Tests provide a sufficient stable script, and returned result
// pointers remain shared with the fixture for loop observation.
func (p *generationStub) ForwardGeneration(context.Context, GenerationSelection, []byte) GenerationOutcome {
	return p.outcomes[p.selected-1]
}

// ReportGeneration records the success flag and appends scheduling feedback
// order.
func (p *generationStub) ReportGeneration(_ context.Context, _ GenerationSelection, _ *GenerationResult, success bool, _ error) {
	p.reports = append(p.reports, success)
	p.events = append(p.events, "report")
}

// CompleteGeneration increments completion observations and appends the
// completion-order event.
func (p *generationStub) CompleteGeneration(context.Context, GenerationSelection, *GenerationResult) {
	p.completed++
	p.events = append(p.events, "complete")
}

// SwitchGeneration counts adapter provider-transition bookkeeping callbacks
// during fixture recovery.
func (p *generationStub) SwitchGeneration(GenerationSelection) { p.switched++ }

// StopGeneration429 returns false for every provider, status and count.
// Test recovery therefore stops through loop budgets or output/lookup
// decisions, independently of status-specific adapter termination policy.
func (p *generationStub) StopGeneration429(GenerationSelection, int, int) bool { return false }

// GenerationClientGone returns the fixture's adapter-departure flag for
// loop handling.
func (p *generationStub) GenerationClientGone() bool { return p.gone }

// ObserveGeneration accepts loop events without mutating the fixture
// observation state.
func (p *generationStub) ObserveGeneration(GenerationEvent) {}

// EndGeneration retains the terminal argument and appends its order event.
// It copies that value while sharing any nested outcome pointers, and
// serial tests inspect the saved stage afterward.
func (p *generationStub) EndGeneration(f GenerationFailure) {
	p.terminal = &f
	p.events = append(p.events, "end")
}

// TestImagesLoopPartialOutputCompletesAndStopsKeepalive returns two
// observed images with a tail error. It checks slot release, one completion
// and deferred keepalive shutdown in order, with no separate failure-report
// or terminal callback.
func TestImagesLoopPartialOutputCompletesAndStopsKeepalive(t *testing.T) {
	p := &generationStub{outcomes: []GenerationOutcome{{Result: &GenerationResult{ImageCount: 2}, Err: errors.New("tail failure")}}}
	RunImages(context.Background(), GenerationRequest{RoutingStarted: time.Now()}, p)
	require.Equal(t, 1, p.released)
	require.Equal(t, 1, p.completed)
	require.Empty(t, p.reports)
	require.Nil(t, p.terminal)
	require.Equal(t, []string{"release", "complete", "keepalive_stop"}, p.events)
}

// TestImagesLoopStopsSwitchingAfterOutput returns a classified failure
// after output changes. It checks failure feedback and exhausted handling
// after slot release, then keepalive cleanup, with no second candidate
// selected.
func TestImagesLoopStopsSwitchingAfterOutput(t *testing.T) {
	p := &generationStub{outcomes: []GenerationOutcome{{Err: errors.New("upstream"), Failure: &failover.FailureInfo{RetryNext: true}, OutputChanged: true}}}
	RunImages(context.Background(), GenerationRequest{MaxSwitches: 3, RoutingStarted: time.Now()}, p)
	require.Equal(t, 1, p.selected)
	require.Equal(t, []bool{false}, p.reports)
	require.Equal(t, "exhausted", p.terminal.Stage)
	require.Equal(t, []string{"release", "report", "end", "keepalive_stop"}, p.events)
}

// TestImagesLoopPreservesUserErrorAndSameProviderRetry first returns a user
// image error, then runs a same-provider recovery script. It checks healthy
// feedback without completion for the user error and two released attempts
// before one later completion.
func TestImagesLoopPreservesUserErrorAndSameProviderRetry(t *testing.T) {
	p := &generationStub{outcomes: []GenerationOutcome{{Err: errors.New("bad prompt"), ImageError: true}}}
	RunImages(context.Background(), GenerationRequest{Stream: true, RoutingStarted: time.Now()}, p)
	require.Equal(t, []bool{true}, p.reports)
	require.Zero(t, p.completed)
	require.Zero(t, p.switched)
	p = &generationStub{outcomes: []GenerationOutcome{{Err: errors.New("retry"), Failure: &failover.FailureInfo{RetryableOnSameProvider: true, RetryNext: true, SameProviderRetryDelay: time.Millisecond}}, {Result: &GenerationResult{ImageCount: 1}}}}
	RunImages(context.Background(), GenerationRequest{MaxSwitches: 1, RoutingStarted: time.Now()}, p)
	require.Equal(t, 2, p.released)
	require.Equal(t, 1, p.completed)
	require.Zero(t, p.switched)
}

// TestImagesLoopTerminalProtocolErrorDoesNotRegenerate supplies an image error
// that also carries recovery-looking metadata. The image failure terminates
// after one released attempt with no completion, retry, or provider switch.
func TestImagesLoopTerminalProtocolErrorDoesNotRegenerate(t *testing.T) {
	p := &generationStub{outcomes: []GenerationOutcome{
		{Err: errors.New("invalid upstream streaming response"), ImageError: true, ImageErrorRetryable: true, Failure: &failover.FailureInfo{RetryableOnSameProvider: true, RetryNext: true}},
		{Result: &GenerationResult{ImageCount: 1}},
	}}
	RunImages(t.Context(), GenerationRequest{Stream: true, MaxSwitches: 3}, p)
	require.Equal(t, 1, p.selected)
	require.Equal(t, 1, p.released)
	require.Zero(t, p.completed)
	require.Zero(t, p.switched)
	require.Equal(t, []bool{false}, p.reports)
}

// TestGrokLoopBoundLookupDoesNotSwitchOrProbeEligibility supplies a
// mismatched task provider before a matching lookup failure. It checks
// rejection before activation/admission, then exhausted lookup handling
// without scheduling feedback or provider switching.
func TestGrokLoopBoundLookupDoesNotSwitchOrProbeEligibility(t *testing.T) {
	p := &generationStub{}
	RunGrokMedia(context.Background(), GenerationRequest{VideoLookup: true, BoundProviderID: 8, RoutingStarted: time.Now()}, p)
	require.Equal(t, "bound_unavailable", p.terminal.Stage)
	require.Zero(t, p.activated)
	require.Zero(t, p.acquired)
	p = &generationStub{outcomes: []GenerationOutcome{{Err: errors.New("lookup"), Failure: &failover.FailureInfo{RetryNext: true}, ReportFailure: false}}}
	RunGrokMedia(context.Background(), GenerationRequest{VideoLookup: true, BoundProviderID: 1, RoutingStarted: time.Now()}, p)
	require.Equal(t, 1, p.released)
	require.Empty(t, p.reports)
	require.Zero(t, p.switched)
	require.Equal(t, "exhausted", p.terminal.Stage)
}

// TestGrokLoopEligibilityAndCancellationBudgets repeatedly rejects
// eligibility with one allowed transition, then reports client departure
// before selection. It checks two candidate considerations without
// admission and an early departure with no terminal callback.
func TestGrokLoopEligibilityAndCancellationBudgets(t *testing.T) {
	p := &generationStub{rejected: true}
	RunGrokMedia(context.Background(), GenerationRequest{Generation: true, MaxSwitches: 1, RoutingStarted: time.Now()}, p)
	require.Equal(t, 2, p.selected)
	require.Zero(t, p.acquired)
	require.Equal(t, "ineligible", p.terminal.Stage)
	p = &generationStub{gone: true}
	RunGrokMedia(context.Background(), GenerationRequest{Generation: true}, p)
	require.Zero(t, p.selected)
	require.Nil(t, p.terminal)
}

// TestGenerationSnapshotIsolatesMutableObservedFields copies timing, size
// and header observations before mutating the source. It checks independent
// retained values and a present empty response-header slice in the
// snapshot.
func TestGenerationSnapshotIsolatesMutableObservedFields(t *testing.T) {
	first := 7
	original := &GenerationResult{Timings: &timing.Performance{Stream: true, Values: map[string]int64{"upstream_started_ms": 0, "upstream_first_output_ms": int64(first)}}, ImageOutputSizes: []string{"1024x1024"}, ImageSizeBreakdown: map[string]int{"1K": 1}, Headers: map[string][]string{"X-Request-Id": {"old"}}, ResponseHeaders: map[string][]string{"Empty": {}}}
	snapshot := CloneGenerationResult(original)
	// Mutate timing, size and upstream-header sources after cloning so value
	// assertions expose retained aliases; the response-header assertion
	// separately protects its present-empty shape.
	original.Timings.Values["upstream_first_output_ms"] = 99
	original.ImageOutputSizes[0] = "changed"
	original.ImageSizeBreakdown["1K"] = 4
	original.Headers["X-Request-Id"][0] = "changed"
	require.Equal(t, 7, *snapshot.Timings.TTFTMs())
	require.Equal(t, "1024x1024", snapshot.ImageOutputSizes[0])
	require.Equal(t, 1, snapshot.ImageSizeBreakdown["1K"])
	require.Equal(t, "old", snapshot.Headers["X-Request-Id"][0])
	require.NotNil(t, snapshot.ResponseHeaders["Empty"])
}

// SelectGeneration supplies a distinct target after the first capacity refusal.
func (p *capacityGenerationStub) SelectGeneration(ctx context.Context, excluded map[int64]struct{}) (GenerationSelection, bool, error) {
	if p.noReplacement && p.selected > 0 {
		return GenerationSelection{}, false, scheduler.ErrNoAvailableProviders
	}
	selected, present, err := p.generationStub.SelectGeneration(ctx, excluded)
	selected.Provider.ID = int64(p.selected)
	return selected, present, err
}

// AcquireGeneration admits only the replacement target to reproduce queue refusal.
func (p *capacityGenerationStub) AcquireGeneration(ctx context.Context, selected GenerationSelection) (func(), bool, error) {
	if p.selected == 1 || p.alwaysFull {
		return nil, false, &scheduler.WaitQueueFullError{SlotType: "provider"}
	}
	return p.generationStub.AcquireGeneration(ctx, selected)
}

// TestGenerationProviderQueueFullReselects runs both media loops through a
// first-target admission refusal. The replacement alone forwards and completes.
func TestGenerationProviderQueueFullReselects(t *testing.T) {
	for _, tc := range []struct {
		name string                                                    // media execution entry label
		run  func(context.Context, GenerationRequest, GenerationPorts) // generation loop entry
	}{
		{name: "images", run: RunImages},
		{name: "grok", run: RunGrokMedia},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &capacityGenerationStub{generationStub: &generationStub{outcomes: []GenerationOutcome{{}, {Result: &GenerationResult{ImageCount: 1}}}}}
			tc.run(context.Background(), GenerationRequest{MaxSwitches: 1}, p)
			require.Equal(t, 2, p.selected)
			require.Equal(t, 1, p.acquired)
			require.Equal(t, 1, p.released)
			require.Equal(t, 1, p.completed)
			require.Nil(t, p.terminal)
		})
	}
}

// TestGenerationQueueExhaustionPreservesLocalCause covers unavailable replacements,
// a consumed switch allowance and account-bound task lookup. None forwards or
// reports a provider failure for rejected local admission.
func TestGenerationQueueExhaustionPreservesLocalCause(t *testing.T) {
	for _, tc := range []struct {
		name          string            // local exhaustion scenario label
		request       GenerationRequest // bounded media execution request
		allFull       bool              // every selected target refuses admission
		noReplacement bool              // replacement selection has no candidate
		wantSelected  int               // expected selected provider count
	}{
		{name: "all_busy", request: GenerationRequest{MaxSwitches: 1}, allFull: true, wantSelected: 2},
		{name: "no_replacement", request: GenerationRequest{MaxSwitches: 1}, noReplacement: true, wantSelected: 1},
		{name: "bound_task", request: GenerationRequest{MaxSwitches: 3, BoundProviderID: 1, VideoLookup: true}, wantSelected: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &capacityGenerationStub{generationStub: &generationStub{}, alwaysFull: tc.allFull, noReplacement: tc.noReplacement}
			RunGrokMedia(context.Background(), tc.request, p)
			require.NotNil(t, p.terminal)
			require.Equal(t, "capacity", p.terminal.Stage)
			var full *scheduler.WaitQueueFullError
			require.ErrorAs(t, p.terminal.Err, &full)
			require.Equal(t, "provider", full.SlotType)
			require.Equal(t, tc.wantSelected, p.selected)
			require.Zero(t, p.acquired)
			require.Zero(t, p.completed)
			require.Empty(t, p.reports)
		})
	}
}

// TestGenerationRateLimitSelectsIdleReplacement covers image and video recovery
// before output. A rate limit excludes the first account and requests an
// immediately available replacement without a same-account retry.
func TestGenerationRateLimitSelectsIdleReplacement(t *testing.T) {
	for _, video := range []bool{false, true} {
		t.Run(map[bool]string{false: "image", true: "video"}[video], func(t *testing.T) {
			p := &generationStub{outcomes: []GenerationOutcome{{Err: errors.New("rate limited"), Failure: &failover.FailureInfo{StatusCode: 429, RetryableOnSameProvider: true, RetryNext: true, SameProviderRetryDelay: time.Millisecond}}, {Result: &GenerationResult{ImageCount: 1}}}}
			request := GenerationRequest{MaxSwitches: 1}
			if video {
				RunGrokMedia(context.Background(), request, p)
			} else {
				RunImages(context.Background(), request, p)
			}
			require.Equal(t, []bool{false, true}, p.excluded)
			require.Equal(t, []bool{false, true}, p.immediate)
			require.Equal(t, 1, p.switched)
			require.Equal(t, 2, p.released)
			require.Equal(t, 1, p.completed)
		})
	}
}

// TestGenerationBudgetExhaustionDeliversLastFailure receives a transient failure
// with a longer retry delay than the remaining request allowance. Images and
// Grok media deliver that failure after one second without another dispatch.
func TestGenerationBudgetExhaustionDeliversLastFailure(t *testing.T) {
	for _, grok := range []bool{false, true} {
		t.Run(map[bool]string{false: "images", true: "grok"}[grok], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cause := errors.New("overloaded")
				p := &generationStub{outcomes: []GenerationOutcome{{Err: cause, Failure: &failover.FailureInfo{StatusCode: 503, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: 2 * time.Second}}, {Result: &GenerationResult{ImageCount: 1}}}}
				ctx := scheduler.WithAdmissionBudget(context.Background())
				started := time.Now()
				if grok {
					RunGrokMedia(ctx, GenerationRequest{MaxSwitches: 3}, p)
				} else {
					RunImages(ctx, GenerationRequest{MaxSwitches: 3}, p)
				}
				require.NotNil(t, p.terminal)
				require.Equal(t, "exhausted", p.terminal.Stage)
				require.ErrorIs(t, p.terminal.Outcome.Err, cause)
				require.Equal(t, 1, p.selected)
				require.Equal(t, time.Second, time.Since(started))
				require.NoError(t, ctx.Err())
			})
		})
	}
}

// SelectGeneration exposes B whenever pool selection runs after the initial
// choice. Correct OpenAI retries carry a pin when this callback readmits A.
func (p *openAIRetryGenerationStub) SelectGeneration(ctx context.Context, excluded map[int64]struct{}) (GenerationSelection, bool, error) {
	selected, present, err := p.generationStub.SelectGeneration(ctx, excluded)
	selected.Provider.Platform = provider.PlatformOpenAI
	if _, blocked := excluded[1]; blocked {
		selected.Provider.ID = 2
	}
	if pinned := scheduler.OpenAIRateLimitProvider(ctx); pinned > 0 {
		p.retryChecks++
		if p.busyRetry {
			return GenerationSelection{}, false, scheduler.ErrOpenAIRetryProviderBusy
		}
		selected.Provider.ID = pinned
	}
	return selected, present, err
}

// ForwardGeneration records real account identity independently of selection.
// Additional calls repeat the last scripted outcome to expose runaway recovery.
func (p *openAIRetryGenerationStub) ForwardGeneration(_ context.Context, selected GenerationSelection, body []byte) GenerationOutcome {
	p.dispatches = append(p.dispatches, selected.Provider.ID)
	p.bodies = append(p.bodies, append([]byte(nil), body...))
	return p.outcomes[min(len(p.dispatches)-1, len(p.outcomes)-1)]
}

// TestOpenAIImages429KeepsAccountBeforeCapacityLoss gives A a replayable 429.
// Success or persistent upstream failure stays on A; only local capacity loss
// permits B, while output commitment and an exhausted retry count stop replay.
func TestOpenAIImages429KeepsAccountBeforeCapacityLoss(t *testing.T) {
	for _, scenario := range []string{"success", "persistent", "local_busy", "output", "no_retry", "budget", "deadline", "deadline_wait", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				failure := &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: scenario != "no_retry", SameProviderRetryDelay: time.Millisecond}
				if scenario == "budget" {
					failure.SameProviderRetryDelay = 2 * time.Second
				}
				if scenario == "deadline_wait" {
					failure.SameProviderRetryDeadline = time.Now().Add(500 * time.Microsecond)
				}
				if scenario == "deadline" {
					failure.SameProviderRetryDeadline = time.Now().Add(-time.Second)
				}
				first := GenerationOutcome{Err: errors.New("upstream 429"), Failure: failure, OutputChanged: scenario == "output"}
				second := GenerationOutcome{Result: &GenerationResult{ImageCount: 1}}
				if scenario == "persistent" {
					second = first
				}
				p := &openAIRetryGenerationStub{generationStub: &generationStub{outcomes: []GenerationOutcome{first, second}}, busyRetry: scenario == "local_busy"}
				ctx, cancel := context.WithCancel(scheduler.WithAdmissionBudget(t.Context()))
				defer cancel()
				if scenario == "canceled" {
					cancel()
				}
				RunImages(ctx, GenerationRequest{MaxSwitches: 3, Body: []byte("stable image or multipart body")}, p)
				want := []int64{1, 1}
				switch scenario {
				case "local_busy":
					want = []int64{1, 2}
				case "output", "no_retry", "budget", "deadline", "deadline_wait":
					want = []int64{1}
				case "canceled":
					want = nil
				}
				require.Equal(t, want, p.dispatches)
				require.Equal(t, len(p.dispatches), p.released)
				for _, body := range p.bodies {
					require.Equal(t, []byte("stable image or multipart body"), body)
				}
				if scenario != "local_busy" {
					require.Zero(t, p.switched)
				}
				if scenario == "persistent" || scenario == "no_retry" || scenario == "output" || scenario == "budget" || scenario == "deadline" || scenario == "deadline_wait" {
					require.NotNil(t, p.terminal)
					require.Same(t, failure, p.terminal.Outcome.Failure)
				}
			})
		})
	}
}
