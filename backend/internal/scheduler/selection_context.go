package scheduler

import (
	"context"
	"errors"
)

// selection_context.go carries select-only and sticky-binding preservation
// flags and immediate-capacity requirements through scheduler request contexts.
// Auxiliary requests can choose providers while leaving request slots and
// session registration untouched. Selection markers travel with the request
// context. A separate marker lets advanced selection temporarily escape an
// unhealthy sticky provider while retaining its stored binding.

// ErrOpenAIRetryProviderBusy identifies an observed physical slot refusal for
// the original OpenAI account. It is distinct from a failed eligibility check,
// missing credentials, storage failures and cancellation.
var ErrOpenAIRetryProviderBusy = errors.New("original OpenAI provider has no immediate capacity")

// Selection context keys distinguish one-account recovery from auxiliary selection,
// retained affinity and ordinary requests that may wait for provider capacity.
type (
	// openAIRateLimitProviderKey restricts one retry selection to its original account.
	openAIRateLimitProviderKey struct{}
	// immediateProviderSlotKey identifies capacity recovery requiring a physical slot.
	immediateProviderSlotKey struct{}
	// selectOnlyKey identifies slot-free selection at the scheduler call
	// site.
	selectOnlyKey struct{}
	// preservedStickyKey identifies request-scoped retention of the
	// existing provider binding.
	preservedStickyKey struct{}
)

// WithSelectOnly marks ctx for provider selection that skips slot and session
// acquisition. Nil ctx uses a background context, and derived contexts retain
// the marker for nested selection calls.
func WithSelectOnly(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, selectOnlyKey{}, true)
}

// IsSelectOnly reports whether ctx contains the slot-free selection marker.
// Nil contexts and absent or differently typed values return false, allowing
// ordinary requests to use the usual resource acquisition path.
func IsSelectOnly(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(selectOnlyKey{}).(bool)
	return v
}

// WithPreservedSticky marks ctx to retain the existing sticky provider binding
// during selection. Nil ctx uses a background context; the request can still
// select another eligible provider for this attempt.
func WithPreservedSticky(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, preservedStickyKey{}, true)
}

// PreserveStickyFromContext reports whether selection should retain the
// existing provider binding. Nil contexts and missing or differently typed
// markers return false, leaving the ordinary sticky update policy to callers.
func PreserveStickyFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(preservedStickyKey{}).(bool)
	return v
}

// WithImmediateProviderSlot requires selection to return acquired provider capacity.
// Busy candidates are skipped instead of returning waiting plans. The marker
// remains scoped to the derived request context and preserves its deadline.
func WithImmediateProviderSlot(ctx context.Context) context.Context {
	return context.WithValue(ctx, immediateProviderSlotKey{}, true)
}

// RequiresImmediateProviderSlot reports whether selection must acquire capacity now.
// Unmarked contexts retain normal waiting behavior. A nil context carries no
// recovery requirement and returns false.
func RequiresImmediateProviderSlot(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	required, _ := ctx.Value(immediateProviderSlotKey{}).(bool)
	return required
}

// WithOpenAIRateLimitProvider restricts one immediate selection to the account
// that returned a throttle. Callers derive this context for one attempt so later
// capacity recovery can use the original request and its remaining allowance.
func WithOpenAIRateLimitProvider(ctx context.Context, id int64) context.Context {
	if id <= 0 {
		return ctx
	}
	return context.WithValue(WithImmediateProviderSlot(WithPreservedSticky(ctx)), openAIRateLimitProviderKey{}, id)
}

// OpenAIRateLimitProvider returns the original account required for this retry.
// Zero identifies ordinary selection with the usual candidate set and eligibility checks.
func OpenAIRateLimitProvider(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	id, _ := ctx.Value(openAIRateLimitProviderKey{}).(int64)
	return id
}
