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
// lifetime after a stage finishes. A completed stage subtracts its elapsed
// duration once, so repeated cleanup cannot consume the next stage's allowance.

// AdmissionLimit is the cumulative allowance for choosing and waiting for capacity.
const AdmissionLimit = time.Second

// admissionBudgetKey and admissionScopeKey isolate request budget and active stage ownership.
type (
	admissionBudgetKey struct{}
	admissionScopeKey  struct{}
)

// admissionBudget retains remaining admission time, queue identities, and ordinary transfer ownership.
type admissionBudget struct {
	// mu serializes remaining, waiters, and ordinarySlots. Deadline accounting,
	// stable wait identities, and Live ownership snapshots share one request-wide
	// lock; datastore operations run after unlocking.
	mu        sync.Mutex       // protects all admission state
	remaining time.Duration    // admission time available to later stages
	waiters   map[int64]string // provider IDs mapped to this request's FIFO members
	// ordinarySlots tracks confirmed request members until matching release
	// cleanup forgets them; Redis independently validates physical ownership.
	ordinarySlots map[ordinarySlotIdentity]string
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
// calls finish after I/O and cleanup, before upstream execution begins.
//
// The finisher subtracts elapsed time once and cancels only the temporary
// admission context. Repeated calls leave the remaining allowance unchanged.
// Acquired execution leases must use AdmissionParent so finishing selection
// does not cancel work already admitted by the scheduler.
func BeginAdmission(ctx context.Context) (context.Context, func()) {
	if _, ok := ctx.Value(admissionScopeKey{}).(*admissionScope); ok {
		return ctx, func() {}
	}
	ctx = WithAdmissionBudget(ctx)
	// WithAdmissionBudget installs this private key before retrieval, so the
	// assertion is guaranteed for contexts following the context.Context contract.
	budget, _ := ctx.Value(admissionBudgetKey{}).(*admissionBudget)
	budget.mu.Lock()
	remaining := max(budget.remaining, 0)
	budget.mu.Unlock()
	started := time.Now()
	bounded, cancel := context.WithTimeout(ctx, remaining)
	bounded = context.WithValue(bounded, admissionScopeKey{}, &admissionScope{parent: ctx})
	var once sync.Once
	return bounded, func() {
		// Charge the outer stage once before cancellation, keeping repeated cleanup
		// from deducting time that belongs to a later stage.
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
