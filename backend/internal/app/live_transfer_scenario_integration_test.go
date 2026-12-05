//go:build integration

package app

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gatewaylive "github.com/TokenFlux/TokenRouter/internal/gateway/live"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	schedulerredis "github.com/TokenFlux/TokenRouter/internal/scheduler/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
)

// live_transfer_scenario_integration_test.go checks gateway/live/create.go,
// scheduler/concurrency.go and scheduler/rediscache/concurrency_live_leases.go
// together. An upstream failure consumes ordinary ownership before retry, so
// fresh user admission and the surviving Live session must account for exactly
// one provider/user pair after the original request cleanup finishes.

// liveTransferStore counts persisted Live calls without external session storage.
type liveTransferStore struct {
	session.LiveCallStore     // unused session controller operations
	saves                 int // successful call record persistence
}

// liveTransferRuntime binds isolated Redis lease state and call-store observations.
type liveTransferRuntime struct {
	gatewaylive.Ports                                // unused controller and observer operations
	cache             scheduler.LiveConcurrencyCache // production Redis lease adapter
	store             *liveTransferStore             // observed successful call persistence
}

// liveTransferCreation retries one failed upstream while using production ordinary admission.
type liveTransferCreation struct {
	gatewaylive.CreatePorts                               // unused creation adapter operations
	slots                   *scheduler.ConcurrencyService // tracked ordinary capacity service
	calls                   int                           // attempted upstream creations
	ids                     int                           // generated unique capacity identities
	observed                int                           // persisted session observer requests
}

// SaveLiveCall records successful call persistence after the lease transfer finishes.
func (s *liveTransferStore) SaveLiveCall(context.Context, *session.LiveCallRecord, time.Duration) error {
	s.saves++
	return nil
}

// Store returns the persistence fixture used after upstream call creation succeeds.
func (p *liveTransferRuntime) Store() (session.LiveCallStore, error) { return p.store, nil }

// Leases returns the isolated production Redis lease adapter for Live creation.
func (p *liveTransferRuntime) Leases() (scheduler.LiveConcurrencyCache, error) { return p.cache, nil }

// PrepareAttestation supplies fixed protected and plaintext values without external calls.
func (p *liveTransferCreation) PrepareAttestation(context.Context) (string, string, error) {
	return "plain", "cipher", nil
}

// Select acquires a fresh provider through the scheduler for each upstream attempt.
// The returned cleanup remains required even after Redis transfer consumes its
// physical member, because the scheduler still tracks that callback's lifecycle.
func (p *liveTransferCreation) Select(ctx context.Context, _ *int64, _ string, _ map[int64]struct{}) (*gatewaylive.Candidate, error) {
	id := int64(10 + p.calls)
	acquired, err := p.slots.AcquireProviderSlot(ctx, id, 1)
	if err != nil {
		return nil, err
	}
	return &gatewaylive.Candidate{ID: id, Concurrency: 1, Acquired: acquired.Acquired, ReleaseFunc: acquired.ReleaseFunc, Target: p}, nil
}

// ResolveModel retains the requested model for routing and upstream execution.
func (p *liveTransferCreation) ResolveModel(_ context.Context, model string) (string, string, error) {
	return model, model, nil
}

// AllowsClient accepts the fixed trusted identity used by this integration fixture.
func (p *liveTransferCreation) AllowsClient(context.Context, session.LiveCallIdentity) bool {
	return true
}

// TraceModels accepts model observations without altering this capacity-focused fixture.
func (p *liveTransferCreation) TraceModels(context.Context, string, string) {}

// NewLeaseID generates distinct Live and retry user member identities per request.
func (p *liveTransferCreation) NewLeaseID() string {
	p.ids++
	return fmt.Sprintf("live-transfer-%d", p.ids)
}

// Create fails the first upstream attempt and succeeds on the second provider.
// Both attempts execute after their lease exchange, keeping failure recovery
// separate from the ordinary provider selection that precedes each transfer.
func (p *liveTransferCreation) Create(context.Context, *session.LiveCallRequest, string) (*gatewaylive.Created, error) {
	p.calls++
	if p.calls == 1 {
		return nil, errors.New("first upstream unavailable")
	}
	return &gatewaylive.Created{CallID: "call", SDP: []byte("answer")}, nil
}

// ShouldFailover permits the first upstream failure to select another provider.
func (p *liveTransferCreation) ShouldFailover(error) bool { return p.calls == 1 }

// ModelTrace returns the original requested model and an empty mapping description.
func (p *liveTransferCreation) ModelTrace(_ context.Context, _ *int64, model, _ string) (string, string) {
	return model, ""
}

// Observe records observation only after the successful call has been persisted.
func (p *liveTransferCreation) Observe(*session.LiveCallRecord) { p.observed++ }

// TestLiveTransferRetryRetainsExactlyOneRedisSession fails the first upstream
// call after ordinary ownership transfers into Live membership. A second attempt
// must obtain fresh user capacity and leave exactly one saved Live session after
// original HTTP request cleanup releases its already consumed ordinary member.
func TestLiveTransferRetryRetainsExactlyOneRedisSession(t *testing.T) {
	client := rediscontainer.New(t)
	cache := schedulerredis.NewConcurrencyCache(client, 2, 30)
	leases, ok := cache.(scheduler.LiveConcurrencyCache)
	require.True(t, ok)
	slots := scheduler.NewConcurrencyService(cache)
	t.Cleanup(slots.Stop)
	ctx := scheduler.WithAdmissionBudget(t.Context())
	user, err := slots.AcquireUserSlot(ctx, 20, 1)
	require.NoError(t, err)
	require.True(t, user.Acquired)
	t.Cleanup(user.ReleaseFunc)
	store := &liveTransferStore{}
	ports := &liveTransferCreation{slots: slots}
	core := gatewaylive.New(&liveTransferRuntime{cache: leases, store: store}, time.Second, 1024)
	created, err := gatewaylive.NewCreator(core, ports, time.Hour).Create(ctx, &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
	require.NoError(t, err)
	require.EqualValues(t, 11, created.ProviderID)
	require.Equal(t, 1, store.saves)
	require.Equal(t, 1, ports.observed)
	// Independent Live cleanup still owns the successful session even if a later
	// assertion fails; old ordinary cleanup cannot remove this different identifier.
	t.Cleanup(func() {
		require.NoError(t, leases.ReleaseLiveLease(context.Background(), 11, 20, 30, "live-transfer-3"))
	})
	user.ReleaseFunc()
	count, err := cache.GetUserConcurrency(ctx, 20)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	count, err = cache.GetProviderConcurrency(ctx, 10)
	require.NoError(t, err)
	require.Zero(t, count)
	count, err = cache.GetProviderConcurrency(ctx, 11)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.NoError(t, leases.ReleaseLiveLease(ctx, 11, 20, 30, "live-transfer-3"))
	count, err = cache.GetUserConcurrency(ctx, 20)
	require.NoError(t, err)
	require.Zero(t, count)
	count, err = cache.GetProviderConcurrency(ctx, 11)
	require.NoError(t, err)
	require.Zero(t, count)
}
