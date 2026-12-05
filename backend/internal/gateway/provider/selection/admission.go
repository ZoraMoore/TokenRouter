package selection

import (
	"context"
	"errors"
	"time"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// admission.go waits for provider capacity while keeping the admitted pool
// available for migration. The first selection examines immediate capacity;
// only a real request with an existing admission budget enters a queue when
// that selection produces a wait plan. Auxiliary callers retain the deferred
// wait-plan interface, and explicit immediate-capacity recovery never queues.
//
// A queued request retains one position on its selected provider while polling
// the same invocation-scoped selector for any eligible free slot. Successful
// migration releases that position before forwarding. Candidate snapshots are
// reused within the scope, while successful acquisition still triggers current
// eligibility and credential checks. Cancellation consumes the shared request
// allowance and releases any late capacity result before returning an error.

// providerAdmissionKey retains whether the outer caller supplied a request budget.
// Nested selectors reuse this marker even when BeginAdmission creates a budget.
type providerAdmissionKey struct{}

// admissionReadErrorKey separates mutable read-failure state from request policy markers.
type admissionReadErrorKey struct{}

// admissionReadError retains errors hidden by optional reads or candidate fallback.
// Storage failure takes precedence over a pinned account's observed capacity refusal.
type admissionReadError struct {
	err           error // first provider storage failure
	retrySlotBusy bool  // latest physical admission result for the pinned account
}

// admissionPoolKey identifies the admitted candidate bucket within one selection scope.
type admissionPoolKey struct {
	groupID  int64  // admitted persistent group
	platform string // requested platform filter
	forced   bool   // platform was forced
}

// admissionPool retains one snapshot listing while admission polls physical capacity.
// Final provider freshness stays with the acquisition callbacks, outside this cache.
type admissionPool struct {
	providers []schedulercore.FlowProvider // candidate snapshot metadata slice
	mixed     bool                         // mixed platform listing
}

// withProviderAdmission records real-request admission before a temporary scope
// creates a budget. Existing markers survive nested preferred-provider selection
// so auxiliary calls cannot accidentally start waiting inside a nested wrapper.
func withProviderAdmission(ctx context.Context) context.Context {
	if _, ok := ctx.Value(providerAdmissionKey{}).(bool); ok {
		return ctx
	}
	enabled := schedulercore.HasAdmissionBudget(ctx)
	ctx = context.WithValue(ctx, providerAdmissionKey{}, enabled)
	if enabled || schedulercore.OpenAIRateLimitProvider(ctx) != 0 {
		ctx = context.WithValue(ctx, admissionReadErrorKey{}, &admissionReadError{})
	}
	return ctx
}

// rememberAdmissionReadError retains the first storage failure for admission retries.
// Metadata callbacks otherwise represent both unavailable records and storage failures
// as nil, so polling needs this distinction before deciding to continue waiting.
func rememberAdmissionReadError(ctx context.Context, err error) {
	// A deleted provider invalidates one stale candidate rather than indicating
	// storage failure; eligible peers must remain available to the same selection.
	if err == nil || errors.Is(err, provider.ErrProviderNotFound) || errors.Is(err, schedulercore.ErrOpenAIRetryProviderBusy) {
		return
	}
	state, _ := ctx.Value(admissionReadErrorKey{}).(*admissionReadError)
	if state != nil && state.err == nil {
		state.err = err
	}
}

// providerSelectionFailure returns the first storage failure or, if all reads
// succeeded, the most recent physical slot refusal for a pinned account.
func providerSelectionFailure(ctx context.Context) error {
	state, _ := ctx.Value(admissionReadErrorKey{}).(*admissionReadError)
	if state == nil {
		return nil
	}
	if state.err == nil && state.retrySlotBusy {
		return schedulercore.ErrOpenAIRetryProviderBusy
	}
	return state.err
}

// providerAdmissionError distinguishes client cancellation from admission timeout.
// A live parent with an expired temporary scope receives a provider concurrency
// timeout, allowing HTTP callers to report capacity rejection consistently.
func providerAdmissionError(ctx context.Context) error {
	if err := schedulercore.AdmissionParent(ctx).Err(); err != nil {
		return err
	}
	return &schedulercore.ConcurrencyError{SlotType: "provider", IsTimeout: true}
}

// awaitProviderSelection turns a real request's wait plan into acquired capacity.
// The retry callback reuses the same candidate scope and must preserve all hard
// ownership constraints while accepting the immediate-capacity context marker.
// Auxiliary and immediate-only callers receive their original selection unchanged.
//
// One bounded queue position remains attached to the original provider while
// all eligible candidates are polled. Only pool exhaustion is retried; storage
// errors terminate admission. A successful peer receives normal sticky binding
// publication through selection, and queue cleanup precedes the returned result.
func awaitProviderSelection(ctx context.Context, initial *schedulercore.FlowSelection, capacity *schedulercore.ConcurrencyService, retry func(context.Context) (*schedulercore.FlowSelection, error)) (*schedulercore.FlowSelection, error) {
	requestScoped, _ := ctx.Value(providerAdmissionKey{}).(bool)
	if requestScoped {
		if readErr := providerSelectionFailure(ctx); readErr != nil {
			// Nested callbacks can hide a storage failure or a pinned slot refusal.
			// Return any outstanding grant before surfacing the final decision.
			if initial != nil && initial.ReleaseFunc != nil {
				initial.ReleaseFunc()
			}
			return nil, readErr
		}
	}
	if !requestScoped || schedulercore.RequiresImmediateProviderSlot(ctx) || initial == nil || initial.WaitPlan == nil || capacity == nil {
		return initial, nil
	}
	plan := initial.WaitPlan
	wait, err := capacity.EnterProviderWait(ctx, plan.ProviderID, plan.MaxWaiting)
	if err != nil {
		return nil, err
	}
	if !wait.Allowed {
		return nil, &schedulercore.WaitQueueFullError{SlotType: "provider"}
	}
	// Keep the original FIFO position while looking for a newly idle peer.
	// Releasing it on every outcome prevents migration from leaving stale queue pressure.
	defer wait.Release()
	var waited time.Duration
	defer func() {
		// Only sleeping for capacity contributes queue time. Candidate rechecks
		// remain selection work even when they occur between polling intervals.
		schedulercore.ObserveProviderWait(ctx, waited)
	}()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for {
		if ctx.Err() != nil {
			return nil, providerAdmissionError(ctx)
		}
		selected, err := retry(schedulercore.WithImmediateProviderSlot(ctx))
		if ctx.Err() != nil {
			// A reader may finish after its deadline. Return late acquired capacity
			// before exposing admission failure so expired requests cannot start execution.
			if selected != nil && selected.ReleaseFunc != nil {
				selected.ReleaseFunc()
			}
			return nil, providerAdmissionError(ctx)
		}
		if readErr := providerSelectionFailure(ctx); readErr != nil {
			if selected != nil && selected.ReleaseFunc != nil {
				selected.ReleaseFunc()
			}
			return nil, readErr
		}
		if err != nil && !errors.Is(err, schedulercore.ErrNoAvailableProviders) {
			return nil, err
		}
		if selected != nil && selected.Acquired {
			return selected, nil
		}
		waitStarted := time.Now()
		select {
		case <-ctx.Done():
			waited += time.Since(waitStarted)
			return nil, providerAdmissionError(ctx)
		case <-poll.C:
			waited += time.Since(waitStarted)
		}
	}
}

// openAIRetryPool restricts the normal group query before eligibility and
// capacity ranking. A missing original provider leaves an empty pool: group
// membership and health changes cannot be mistaken for physical contention.
func openAIRetryPool(ctx context.Context, pool []gatewayprovider.ExecutionProvider) []gatewayprovider.ExecutionProvider {
	id := schedulercore.OpenAIRateLimitProvider(ctx)
	if id == 0 {
		return pool
	}
	for i := range pool {
		if pool[i].Record.ID == id && pool[i].Record.Platform == capability.PlatformOpenAI {
			return pool[i : i+1 : i+1]
		}
	}
	return nil
}

// acquireRetryAwareSlot reserves the candidate's actual provider capacity.
// For a pinned retry, a negative atomic acquisition is the only signal
// permitting a different account. Retain that signal across scheduler paths
// that ordinarily convert busy slots into pool exhaustion or wait plans.
func acquireRetryAwareSlot(ctx context.Context, service *schedulercore.ConcurrencyService, id int64, limit int) (*schedulercore.AcquireResult, error) {
	pinned := schedulercore.OpenAIRateLimitProvider(ctx)
	if pinned != 0 && pinned != id {
		return nil, schedulercore.ErrNoAvailableProviders
	}
	if schedulercore.IsSelectOnly(ctx) || service == nil {
		return &schedulercore.AcquireResult{Acquired: true, ReleaseFunc: func() {}}, nil
	}
	result, err := service.AcquireProviderSlot(ctx, id, limit)
	if pinned != 0 && err == nil && result != nil {
		// Ranking may probe the same account twice. A newer grant supersedes
		// the earlier refusal while preserving any independent read failure.
		if state, _ := ctx.Value(admissionReadErrorKey{}).(*admissionReadError); state != nil {
			state.retrySlotBusy = !result.Acquired
		}
		if !result.Acquired {
			return result, schedulercore.ErrOpenAIRetryProviderBusy
		}
	}
	return result, err
}
