package selection

import (
	"context"
	"errors"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/provider"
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

// admissionReadError retains storage failure across callbacks that return nil metadata.
// One selection scope invokes these callbacks serially and keeps the first failure.
type admissionReadError struct {
	err error // first provider read failure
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
	if enabled {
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
	if errors.Is(err, provider.ErrProviderNotFound) {
		return
	}
	state, _ := ctx.Value(admissionReadErrorKey{}).(*admissionReadError)
	if state != nil && state.err == nil && err != nil {
		state.err = err
	}
}

// providerSelectionReadError returns the first recorded provider storage failure.
func providerSelectionReadError(ctx context.Context) error {
	state, _ := ctx.Value(admissionReadErrorKey{}).(*admissionReadError)
	if state == nil {
		return nil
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
		if readErr := providerSelectionReadError(ctx); readErr != nil {
			// A prior provider read failed even if another callback found capacity.
			// Return any acquired result before propagating the storage failure to callers.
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
		if readErr := providerSelectionReadError(ctx); readErr != nil {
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
