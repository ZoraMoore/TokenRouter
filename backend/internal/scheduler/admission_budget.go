package scheduler

import (
	"context"
	"sync"
	"time"
)

// admission_budget.go shares the admission allowance across a request's serial
// selection and waiting stages. Completed upstream execution runs outside these
// scopes, while later recovery consumes the remaining allowance. Nested stages
// share their active deadline and only their outer scope accounts elapsed time.
//
// Provider waiter identities live with this request so polling uses the same
// FIFO member as queue admission. Scope cancellation bounds admission I/O;
// acquired execution leases use AdmissionParent and retain the original request
// lifetime after a stage finishes.

// AdmissionLimit is the cumulative allowance for choosing and waiting for capacity.
const AdmissionLimit = time.Second

// admissionBudgetKey and admissionScopeKey isolate request budget and active stage ownership.
type (
	admissionBudgetKey struct{}
	admissionScopeKey  struct{}
)

// admissionBudget retains remaining serial stage time and active provider waiter identities.
type admissionBudget struct {
	mu        sync.Mutex       // protects remaining allowance and queue identities
	remaining time.Duration    // admission time available to later stages
	waiters   map[int64]string // provider IDs mapped to this request's FIFO members
}

// admissionScope holds the parent lifetime outside a temporary admission deadline.
type admissionScope struct {
	parent context.Context // execution lifetime restored for acquired leases
}

// WithAdmissionBudget installs one allowance when the context has none. Existing
// callers retain the same mutable allowance across user, image, and provider stages.
func WithAdmissionBudget(ctx context.Context) context.Context {
	if _, ok := ctx.Value(admissionBudgetKey{}).(*admissionBudget); ok {
		return ctx
	}
	return context.WithValue(ctx, admissionBudgetKey{}, &admissionBudget{remaining: AdmissionLimit, waiters: make(map[int64]string)})
}

// NewAdmissionBudget starts a fresh request or WebSocket-turn allowance, replacing
// inherited admission state while keeping all other context values and cancellation.
func NewAdmissionBudget(ctx context.Context) context.Context {
	ctx = AdmissionParent(ctx)
	return context.WithValue(ctx, admissionBudgetKey{}, &admissionBudget{remaining: AdmissionLimit, waiters: make(map[int64]string)})
}

// BeginAdmission bounds a serial admission stage by the request's remaining time.
// Nested calls reuse the active deadline and return a no-op finisher. The owner
// calls finish exactly once after I/O and cleanup, before upstream execution begins.
func BeginAdmission(ctx context.Context) (context.Context, func()) {
	if _, ok := ctx.Value(admissionScopeKey{}).(*admissionScope); ok {
		return ctx, func() {}
	}
	ctx = WithAdmissionBudget(ctx)
	budget := ctx.Value(admissionBudgetKey{}).(*admissionBudget)
	budget.mu.Lock()
	remaining := max(budget.remaining, 0)
	budget.mu.Unlock()
	started := time.Now()
	bounded, cancel := context.WithTimeout(ctx, remaining)
	bounded = context.WithValue(bounded, admissionScopeKey{}, &admissionScope{parent: ctx})
	var once sync.Once
	return bounded, func() {
		once.Do(func() {
			budget.mu.Lock()
			budget.remaining = max(0, budget.remaining-time.Since(started))
			budget.mu.Unlock()
			cancel()
		})
	}
}

// AdmissionParent returns the execution context preceding admission cancellation.
// Unscoped contexts retain their own values and lifetime without modification.
func AdmissionParent(ctx context.Context) context.Context {
	if scope, ok := ctx.Value(admissionScopeKey{}).(*admissionScope); ok {
		return scope.parent
	}
	return ctx
}

// AdmissionRemaining returns time left in the current admission deadline or budget.
// It is used for waiter expiry, so expired requests cannot install fresh queue time.
func AdmissionRemaining(ctx context.Context) time.Duration {
	if _, ok := ctx.Value(admissionScopeKey{}).(*admissionScope); ok {
		deadline, _ := ctx.Deadline()
		return max(0, time.Until(deadline))
	}
	if budget, ok := ctx.Value(admissionBudgetKey{}).(*admissionBudget); ok {
		budget.mu.Lock()
		defer budget.mu.Unlock()
		return max(0, budget.remaining)
	}
	return AdmissionLimit
}

// providerWaiter reads or creates the stable FIFO member for one provider.
// The caller supplies the shared request budget before registering a queue entry.
func providerWaiter(ctx context.Context, id int64, create bool) string {
	budget, ok := ctx.Value(admissionBudgetKey{}).(*admissionBudget)
	if !ok {
		return ""
	}
	budget.mu.Lock()
	defer budget.mu.Unlock()
	if budget.waiters[id] == "" && create {
		budget.waiters[id] = GenerateRequestID()
	}
	return budget.waiters[id]
}

// clearProviderWaiter forgets only the registration owned by this cleanup call.
// A later registration for the same account remains independent of stale cleanup.
func clearProviderWaiter(ctx context.Context, id int64, member string) {
	budget, ok := ctx.Value(admissionBudgetKey{}).(*admissionBudget)
	if !ok {
		return
	}
	budget.mu.Lock()
	defer budget.mu.Unlock()
	if budget.waiters[id] == member {
		delete(budget.waiters, id)
	}
}

// HasAdmissionBudget identifies request-scoped admission, separating production
// requests from standalone diagnostic selection that returns an unconsumed plan.
func HasAdmissionBudget(ctx context.Context) bool {
	_, ok := ctx.Value(admissionBudgetKey{}).(*admissionBudget)
	return ok
}
