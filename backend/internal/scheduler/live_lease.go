package scheduler

import "context"

// live_lease.go defines the cache operations used to acquire, renew, and
// release Live connection capacity, obtain fresh user capacity for retries, and
// retain ordinary member identities for transfer.
// Live sessions occupy lease memberships for a provider, user, and API key
// while their connection remains active. The cache supports acquisition,
// renewal, and removal of those memberships, including transfer from
// already-owned ordinary request slots during connection setup. Shared request
// state remembers only confirmed ordinary acquisitions; snapshots do not authorize
// a lease on their own because a concurrent release can invalidate a member.
//
// Redis checks ownership at the transfer boundary and consumes the old members
// with the new Live writes. The request map only routes the correct identities
// through gateway adapters, while matching cleanup prevents an old callback
// from forgetting a newer member for the same user or provider.

// LiveSlotTransfer identifies ordinary capacity owned by the creating request.
// Redis validates and consumes these members atomically, so a spent member cannot
// authorize another Live lease. Empty identities request fresh capacity admission.
type LiveSlotTransfer struct {
	// ProviderRequestID names the already-admitted member whose verified
	// presence preserves provider priority even when later requests have queued.
	ProviderRequestID string
	// UserRequestID names the user's ordinary capacity, which Redis consumes
	// in the same atomic operation as the provider transfer.
	UserRequestID string
}

// ordinarySlotIdentity distinguishes user and provider capacity inside one request.
type ordinarySlotIdentity struct {
	kind string // provider or user capacity
	id   int64  // underlying capacity owner ID
}

// LiveConcurrencyCache maintains long-session lease memberships alongside
// ordinary provider and user request slots. Live creation also uses its user-slot
// operations to obtain fresh capacity before retrying a failed upstream call.
type LiveConcurrencyCache interface {
	// AcquireLiveLease reserves long-session memberships under leaseID and
	// reports capacity admission. Callers supply positive provider, user, and API
	// key IDs and a nonempty lease ID. Provider and user limits at or below zero
	// disable their respective capacity checks. The caller renews a granted lease
	// and removes it when the session ends.
	//
	// A nonempty transfer must prove both ordinary memberships when their limits
	// are enabled. Successful transfer consumes them atomically and preserves
	// already-admitted provider priority. Reusing consumed members for a different
	// lease is rejected; retrying the same complete lease is idempotent. Callers
	// release late or uncertain acquisitions with a detached cleanup context.
	AcquireLiveLease(
		ctx context.Context,
		providerID int64,
		providerMax int,
		userID int64,
		userMax int,
		apiKeyID int64,
		leaseID string,
		transfer LiveSlotTransfer,
	) (bool, error)
	// RefreshLiveLease renews the provider, user, and API key memberships using
	// the acquisition identifiers. Callers treat renewal errors as unconfirmed
	// cache operations. With valid identifiers and no cache error, the Redis
	// adapter reports false after finding a missing membership; a nil cache or
	// empty lease ID also returns false. Session owners cancel or terminate after
	// confirmed loss.
	RefreshLiveLease(ctx context.Context, providerID, userID, apiKeyID int64, leaseID string) (bool, error)
	// ReleaseLiveLease removes this session's provider, user, and API key
	// memberships. Callers use the same identifiers as acquisition; removal
	// errors leave cleanup unconfirmed and the Redis adapter's remaining
	// memberships expire through their lease lifetime. Successful Redis cleanup
	// also fences the unique lease ID for one lifetime against delayed commands.
	ReleaseLiveLease(ctx context.Context, providerID, userID, apiKeyID int64, leaseID string) error
	// AcquireUserSlot reserves ordinary user capacity under the supplied unique
	// member. Confirmed callers own cleanup; an error leaves acquisition
	// uncertain, so callers still release that exact member.
	AcquireUserSlot(ctx context.Context, userID int64, maxConcurrency int, requestID string) (bool, error)
	// ReleaseUserSlot removes only the supplied ordinary user member. Callers pass
	// an independent context because cleanup can run after the request ends, and
	// removing a member already consumed by Live transfer leaves the Live
	// reservation intact.
	ReleaseUserSlot(ctx context.Context, userID int64, requestID string) error
}

// LiveSlotTransferFromContext copies the request's current ordinary slot identities.
// Only confirmed acquisitions recorded in the shared admission budget appear here;
// Redis remains responsible for proving that both memberships are still present.
func LiveSlotTransferFromContext(ctx context.Context, providerID, userID int64) LiveSlotTransfer {
	budget, ok := ctx.Value(admissionBudgetKey{}).(*admissionBudget)
	if !ok {
		return LiveSlotTransfer{}
	}
	budget.mu.Lock()
	defer budget.mu.Unlock()
	return LiveSlotTransfer{
		ProviderRequestID: budget.ordinarySlots[ordinarySlotIdentity{kind: "provider", id: providerID}],
		UserRequestID:     budget.ordinarySlots[ordinarySlotIdentity{kind: "user", id: userID}],
	}
}

// rememberOrdinarySlot records a confirmed acquisition and returns identity cleanup.
// Cleanup forgets only the same member, keeping a later acquisition independent
// from an older release callback that finishes after ownership has changed.
// The shared admission-budget mutex protects registration, snapshots, and
// removal, but callers release that lock before any datastore operation. Redis
// checks physical membership separately because a snapshot can race with
// cancellation and therefore cannot prove that capacity is still owned.
func rememberOrdinarySlot(ctx context.Context, kind string, id int64, member string) func() {
	budget, ok := ctx.Value(admissionBudgetKey{}).(*admissionBudget)
	if !ok {
		return func() {}
	}
	key := ordinarySlotIdentity{kind: kind, id: id}
	// Serialize the identity snapshot with release callbacks so a later owner
	// cannot be forgotten by cleanup belonging to an earlier acquisition.
	budget.mu.Lock()
	if budget.ordinarySlots == nil {
		budget.ordinarySlots = make(map[ordinarySlotIdentity]string)
	}
	budget.ordinarySlots[key] = member
	budget.mu.Unlock()
	return func() {
		budget.mu.Lock()
		defer budget.mu.Unlock()
		if budget.ordinarySlots[key] == member {
			delete(budget.ordinarySlots, key)
		}
	}
}
