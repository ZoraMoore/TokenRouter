package media

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// voicePortsStub scripts voice outcomes and counts selection, release and
// completion.
type voicePortsStub struct {
	selectionErr error // injected initial selection failure
	// selected determines the candidate ID and outcome position. released
	// counts each fixture release callback, while completed records nil-error
	// completion; serial tests relate these observations to the four-selection
	// limit.
	selected, released, completed int // candidate sequence number, release callback invocations and successful completion calls
	// outcomes retains one entry for each selected candidate. The test
	// supplies sufficient entries, and ForwardVoice returns their result
	// references without copying them.
	outcomes  []VoiceOutcome // shared ordered voice outcome script
	immediate []bool         // immediate-slot selection observations
}

// capacityVoicePortsStub refuses the first target before any upstream execution.
type capacityVoicePortsStub struct {
	*voicePortsStub // embedded existing success and cleanup fixture
}

// SelectVoice advances selection count and returns that count as provider
// ID and captures immediate-slot context. Exclusions do not influence the
// fixture target, while configured selection failures end before forwarding.
func (p *voicePortsStub) SelectVoice(ctx context.Context, _ map[int64]struct{}) (provider.ProviderSnapshot, bool, error) {
	if p.selectionErr != nil {
		return provider.ProviderSnapshot{}, false, p.selectionErr
	}
	p.selected++
	p.immediate = append(p.immediate, scheduler.RequiresImmediateProviderSlot(ctx))
	return provider.ProviderSnapshot{ID: int64(p.selected)}, true, nil
}

// AcquireVoice returns a callable release that increments the fixture
// observation count. Admission succeeds for each candidate, and the
// callback owns no real provider resource in these serial tests.
func (p *voicePortsStub) AcquireVoice(context.Context, provider.ProviderSnapshot) (func(), bool, error) {
	return func() { p.released++ }, true, nil
}

// ForwardVoice returns the scripted outcome for the preceding selection
// count. The caller supplies a long enough script, and this fixture ignores
// request content because the test measures attempt accounting.
func (p *voicePortsStub) ForwardVoice(context.Context, provider.ProviderSnapshot, VoiceRequest) VoiceOutcome {
	return p.outcomes[p.selected-1]
}

// CompleteVoice increments the fixture observation count for successful
// voice completion.
func (p *voicePortsStub) CompleteVoice(context.Context, provider.ProviderSnapshot, VoiceRequest, *VoiceResult) {
	p.completed++
}

// TestVoiceRetryUsesOriginalFourAttemptBudget exhausts four retryable
// outcomes and compares selection and release totals. A second script
// succeeds after one failure and checks two releases with a single
// completion.
func TestVoiceRetryUsesOriginalFourAttemptBudget(t *testing.T) {
	failure := VoiceOutcome{Err: errors.New("upstream"), RetryNext: true}
	ports := &voicePortsStub{outcomes: []VoiceOutcome{failure, failure, failure, failure}}
	result := RunVoice(context.Background(), VoiceRequest{Endpoint: "tts"}, ports)
	require.NotNil(t, result)
	require.ErrorIs(t, result.Last, failure.Err)
	require.Equal(t, 4, ports.selected)
	require.Equal(t, 4, ports.released)
	require.Zero(t, ports.completed)
	success := &voicePortsStub{outcomes: []VoiceOutcome{failure, {Result: &VoiceResult{RequestID: "audio"}}}}
	require.Nil(t, RunVoice(context.Background(), VoiceRequest{Endpoint: "tts"}, success))
	require.Equal(t, 2, success.released)
	require.Equal(t, 1, success.completed)
}

// AcquireVoice returns a local queue refusal before admitting the next target.
func (p *capacityVoicePortsStub) AcquireVoice(ctx context.Context, selected provider.ProviderSnapshot) (func(), bool, error) {
	if p.selected == 1 {
		return nil, false, &scheduler.WaitQueueFullError{SlotType: "provider"}
	}
	return p.voicePortsStub.AcquireVoice(ctx, selected)
}

// TestVoiceQueueFullReselects verifies that the four-candidate voice budget
// includes local admission refusal and still completes on an idle replacement.
func TestVoiceQueueFullReselects(t *testing.T) {
	p := &capacityVoicePortsStub{voicePortsStub: &voicePortsStub{outcomes: []VoiceOutcome{{}, {Result: &VoiceResult{}}}}}
	require.Nil(t, RunVoice(context.Background(), VoiceRequest{}, p))
	require.Equal(t, 2, p.selected)
	require.Equal(t, 1, p.released)
	require.Equal(t, 1, p.completed)
}

// TestVoiceRateLimitSelectsIdleReplacement receives a recoverable voice rate
// limit before output. Selection must require an immediately available next
// account and complete only after both provider slots have been released.
func TestVoiceRateLimitSelectsIdleReplacement(t *testing.T) {
	p := &voicePortsStub{outcomes: []VoiceOutcome{{Err: &forwardcore.UpstreamFailoverError{StatusCode: 429}, RetryNext: true, StatusCode: 429}, {Result: &VoiceResult{RequestID: "audio"}}}}
	require.Nil(t, RunVoice(context.Background(), VoiceRequest{Endpoint: "tts"}, p))
	require.Equal(t, []bool{false, true}, p.immediate)
	require.Equal(t, 2, p.released)
	require.Equal(t, 1, p.completed)
}

// TestVoiceInitialCapacityFailurePreservesTimeout supplies a typed provider
// timeout before any candidate is returned. The loop retains that exact error
// for HTTP 429 rendering instead of replacing it with provider exhaustion.
func TestVoiceInitialCapacityFailurePreservesTimeout(t *testing.T) {
	failure := &scheduler.ConcurrencyError{SlotType: "provider", IsTimeout: true}
	p := &voicePortsStub{selectionErr: failure}
	result := RunVoice(context.Background(), VoiceRequest{}, p)
	require.NotNil(t, result)
	require.ErrorIs(t, result.Last, failure)
	require.False(t, result.NoProviders)
}
