package live

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// createLeaseFixture controls acquisition timing and counts cleanup after a
// late grant. Embedded operations remain unused by the admission-only tests.
type createLeaseFixture struct {
	acquireErr                     error                        // storage response failure after grant
	scheduler.LiveConcurrencyCache                              // unused session lease methods
	delay                          time.Duration                // simulated lease storage latency
	releases                       int                          // detached release calls
	userAcquires                   int                          // fresh retry user admissions
	userReleases                   int                          // retry user cleanup attempts
	userDelay                      time.Duration                // retry user storage latency
	userDenied                     bool                         // retry user admission refuses capacity
	cancel                         context.CancelFunc           // optional cancellation after grant
	proofs                         []scheduler.LiveSlotTransfer // observed transfer identities
}

// createRuntimeFixture supplies storage and controlled lease acquisition for creation.
type createRuntimeFixture struct {
	Ports                                 // unused controller operations
	leases scheduler.LiveConcurrencyCache // creation lease fixture
}

// createAdmissionFixture supplies one admitted target and records execution calls.
type createAdmissionFixture struct {
	CreatePorts                        // unused successful call observation operations
	calls           int                // upstream creation attempts
	releases        int                // ordinary provider release calls
	retry           bool               // permit one failed creation retry
	executionDelay  time.Duration      // simulated upstream execution duration
	executionErrors []error            // execution context cancellation observations
	ids             int                // generated unique member sequence
	cancel          context.CancelFunc // optional cancellation during execution
}

// liveRateLimitFixture keeps real creation lease lifecycle operations while
// exposing an OpenAI upstream rate-limit decision and two selectable accounts.
type liveRateLimitFixture struct {
	*createAdmissionFixture                       // ordinary identity, cleanup and user retry behavior
	selectedIDs             []int64               // accounts reached by upstream creation
	currentID               int64                 // account selected for this serial creation attempt
	failure                 *failover.FailureInfo // classified known upstream rejection
	busy                    bool                  // first retry proves local account capacity unavailable
}

// AcquireLiveLease simulates a storage grant arriving after its caller deadline.
// Ignoring cancellation deliberately verifies that Creator rejects a late result
// rather than relying on every cache adapter to stop its operation promptly.
func (f *createLeaseFixture) AcquireLiveLease(_ context.Context, _ int64, _ int, _ int64, _ int, _ int64, _ string, proof scheduler.LiveSlotTransfer) (bool, error) {
	f.proofs = append(f.proofs, proof)
	time.Sleep(f.delay)
	if f.cancel != nil {
		f.cancel()
	}
	return true, f.acquireErr
}

// ReleaseLiveLease counts cleanup only when it receives a usable context.
// Late-grant cleanup must detach from the expired admission context so the
// underlying datastore can return capacity even after the request has stopped.
func (f *createLeaseFixture) ReleaseLiveLease(ctx context.Context, _ int64, _ int64, _ int64, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.releases++
	return nil
}

// Store returns optional persistence used only after successful upstream creation.
func (f *createRuntimeFixture) Store() (session.LiveCallStore, error) { return nil, nil }

// Leases returns the controlled acquisition and detached-cleanup test adapter.
func (f *createRuntimeFixture) Leases() (scheduler.LiveConcurrencyCache, error) { return f.leases, nil }

// PrepareAttestation supplies fixed plaintext and ciphertext without external work.
func (f *createAdmissionFixture) PrepareAttestation(context.Context) (string, string, error) {
	return "attestation", "cipher", nil
}

// Select returns one already-admitted provider with observable ordinary cleanup.
func (f *createAdmissionFixture) Select(ctx context.Context, _ *int64, _ string, _ map[int64]struct{}) (*Candidate, error) {
	return &Candidate{ID: 10, Concurrency: 1, Acquired: true, ReleaseFunc: func() { f.releases++ }, Target: f}, nil
}

// ResolveModel retains the requested model for routing and upstream creation.
func (f *createAdmissionFixture) ResolveModel(_ context.Context, model string) (string, string, error) {
	return model, model, nil
}

// AllowsClient accepts the fixed identity used by these admission tests.
func (f *createAdmissionFixture) AllowsClient(context.Context, session.LiveCallIdentity) bool {
	return true
}

// TraceModels accepts route observation without changing this fixture's state.
func (f *createAdmissionFixture) TraceModels(context.Context, string, string) {}

// NewLeaseID returns the fixed identity used to observe late-grant cleanup.
func (f *createAdmissionFixture) NewLeaseID() string {
	f.ids++
	return fmt.Sprintf("lease-%d", f.ids)
}

// Create records upstream execution and stops before persistent session saving.
func (f *createAdmissionFixture) Create(ctx context.Context, _ *session.LiveCallRequest, _ string) (*Created, error) {
	f.calls++
	time.Sleep(f.executionDelay)
	f.executionErrors = append(f.executionErrors, ctx.Err())
	if f.cancel != nil {
		f.cancel()
	}

	return nil, errors.New("upstream attempted")
}

// ShouldFailover keeps this test's upstream error terminal instead of retrying.
func (f *createAdmissionFixture) ShouldFailover(error) bool { return f.retry && f.calls < 2 }

// TestCreateRejectsLiveLeaseAfterAdmissionDeadline delivers a successful lease
// grant after the shared allowance expires. No upstream call may start, and
// both the late Live reservation and ordinary selection must be released.
func TestCreateRejectsLiveLeaseAfterAdmissionDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		leases := &createLeaseFixture{delay: scheduler.AdmissionLimit + time.Second}
		ports := &createAdmissionFixture{}
		core := New(&createRuntimeFixture{leases: leases}, time.Second, 1024)
		ctx := scheduler.WithAdmissionBudget(t.Context())
		_, err := NewCreator(core, ports, time.Hour).Create(ctx, &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
		require.Error(t, err)
		require.Zero(t, ports.calls)
		require.Equal(t, 1, ports.releases)
		require.Equal(t, 1, leases.releases)
		require.Zero(t, scheduler.AdmissionRemaining(ctx))
	})
}

// AcquireUserSlot counts fresh retry ownership and simulates its storage latency.
// The fixture can report a late grant or denial, allowing Creator cleanup and
// deadline checks to be observed without opening an external datastore.
func (f *createLeaseFixture) AcquireUserSlot(context.Context, int64, int, string) (bool, error) {
	f.userAcquires++
	time.Sleep(f.userDelay)
	return !f.userDenied, nil
}

// ReleaseUserSlot counts retry cleanup only with a detached usable context.
// The same callback may run after its ordinary member has already transferred;
// Redis's owned-member deletion makes that repeated lifecycle transition harmless.
func (f *createLeaseFixture) ReleaseUserSlot(ctx context.Context, _ int64, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.userReleases++
	return nil
}

// TestCreateAccountsLeaseTimeOutsideUpstreamExecution spends two hundred
// milliseconds transferring capacity and two seconds executing upstream work.
// Only the transfer reduces the shared admission allowance, and execution keeps
// the original request's uncancelled lifetime after admission finishes.
func TestCreateAccountsLeaseTimeOutsideUpstreamExecution(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		leases := &createLeaseFixture{delay: 200 * time.Millisecond}
		ports := &createAdmissionFixture{executionDelay: 2 * time.Second}
		core := New(&createRuntimeFixture{leases: leases}, time.Second, 1024)
		ctx := scheduler.WithAdmissionBudget(t.Context())
		_, err := NewCreator(core, ports, time.Hour).Create(ctx, &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
		require.Error(t, err)
		require.Equal(t, []error{nil}, ports.executionErrors)
		require.Equal(t, scheduler.AdmissionLimit-200*time.Millisecond, scheduler.AdmissionRemaining(ctx))
		require.Equal(t, 1, leases.releases)
	})
}

// TestCreateReacquiresUserForFailedTransferRetry fails the first upstream
// call after ordinary capacity has transferred. The second attempt must use a
// fresh user member, and creation must own cleanup independently of HTTP cleanup.
func TestCreateReacquiresUserForFailedTransferRetry(t *testing.T) {
	leases := &createLeaseFixture{}
	ports := &createAdmissionFixture{retry: true}
	core := New(&createRuntimeFixture{leases: leases}, time.Second, 1024)
	ctx := scheduler.WithAdmissionBudget(t.Context())
	_, err := NewCreator(core, ports, time.Hour).Create(ctx, &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
	require.Error(t, err)
	require.Equal(t, 2, ports.calls)
	require.Equal(t, 2, ports.releases)
	require.Equal(t, 2, leases.releases)
	require.Equal(t, 1, leases.userAcquires)
	require.Equal(t, 1, leases.userReleases)
	require.Len(t, leases.proofs, 2)
	require.NotEmpty(t, leases.proofs[1].UserRequestID)
}

// TestCreateRetryUserRejectsLateGrant exceeds the remaining budget while
// reacquiring user capacity after an upstream failure. The newly acquired member
// is returned, and no second provider selection or upstream call can proceed.
func TestCreateRetryUserRejectsLateGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		leases := &createLeaseFixture{userDelay: scheduler.AdmissionLimit + time.Second}
		ports := &createAdmissionFixture{retry: true}
		core := New(&createRuntimeFixture{leases: leases}, time.Second, 1024)
		ctx := scheduler.WithAdmissionBudget(t.Context())
		_, err := NewCreator(core, ports, time.Hour).Create(ctx, &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
		require.Error(t, err)
		require.Equal(t, 1, ports.calls)
		require.Equal(t, 1, leases.userAcquires)
		require.Equal(t, 1, leases.userReleases)
		require.Zero(t, scheduler.AdmissionRemaining(ctx))
	})
}

// TestCreateCancelledGrantReleasesWithoutExecution cancels the original
// request while storage grants its Live lease. Late cleanup must release the
// unique lease and ordinary callback without allowing any upstream creation.
func TestCreateCancelledGrantReleasesWithoutExecution(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	leases := &createLeaseFixture{cancel: cancel}
	ports := &createAdmissionFixture{}
	core := New(&createRuntimeFixture{leases: leases}, time.Second, 1024)
	ctx := scheduler.WithAdmissionBudget(parent)
	_, err := NewCreator(core, ports, time.Hour).Create(ctx, &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, ports.calls)
	require.Equal(t, 1, leases.releases)
	require.Equal(t, 1, ports.releases)
}

// TestCreateCancelledFailureDoesNotReacquireUser cancels execution before an
// eligible failover. The spent user member is never restored, and no fresh user
// acquisition runs after cancellation has ended the original request lifetime.
func TestCreateCancelledFailureDoesNotReacquireUser(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	leases := &createLeaseFixture{}
	ports := &createAdmissionFixture{retry: true, cancel: cancel}
	core := New(&createRuntimeFixture{leases: leases}, time.Second, 1024)
	ctx := scheduler.WithAdmissionBudget(parent)
	_, err := NewCreator(core, ports, time.Hour).Create(ctx, &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, ports.calls)
	require.Zero(t, leases.userAcquires)
	require.Equal(t, 1, leases.releases)
}

// TestCreateCleansUncertainLiveGrant simulates a committed transfer whose
// storage response is lost. Creator returns the storage error, attempts exact-ID
// Live cleanup with a detached context, and never starts upstream execution.
func TestCreateCleansUncertainLiveGrant(t *testing.T) {
	failure := errors.New("lease response lost")
	leases := &createLeaseFixture{acquireErr: failure}
	ports := &createAdmissionFixture{}
	core := New(&createRuntimeFixture{leases: leases}, time.Second, 1024)
	ctx := scheduler.WithAdmissionBudget(t.Context())
	_, err := NewCreator(core, ports, time.Hour).Create(ctx, &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
	require.ErrorIs(t, err, failure)
	require.Zero(t, ports.calls)
	require.Equal(t, 1, leases.releases)
	require.Equal(t, 1, ports.releases)
}

// Select retains a pinned account and reports only an explicit local slot refusal as busy.
func (f *liveRateLimitFixture) Select(ctx context.Context, _ *int64, _ string, excluded map[int64]struct{}) (*Candidate, error) {
	id := int64(10)
	if _, ok := excluded[id]; ok {
		id = 11
	}
	if pin := scheduler.OpenAIRateLimitProvider(ctx); pin > 0 {
		if f.busy {
			return nil, scheduler.ErrOpenAIRetryProviderBusy
		}
		id = pin
	}
	f.currentID = id
	return &Candidate{ID: id, Platform: "openai", RetryLimit: 1, Concurrency: 1, Acquired: true, ReleaseFunc: func() { f.releases++ }, Target: f}, nil
}

// Create records actual account use and returns the same known upstream rejection.
func (f *liveRateLimitFixture) Create(context.Context, *session.LiveCallRequest, string) (*Created, error) {
	f.calls++
	f.selectedIDs = append(f.selectedIDs, f.currentID)
	return nil, errors.New("upstream 429")
}

// RetryFailure exposes the known rejection without granting replay for unrelated creation errors.
func (f *liveRateLimitFixture) RetryFailure(error) *failover.FailureInfo { return f.failure }

// TestLiveOpenAIRateLimitRetainsAccount exercises same-account creation recovery
// after persistent lease transfer. Only an explicit local capacity refusal may
// move the next call to the idle peer; user ownership is freshly acquired.
func TestLiveOpenAIRateLimitRetainsAccount(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprintf("busy=%t", busy), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				leases := &createLeaseFixture{}
				ports := &liveRateLimitFixture{createAdmissionFixture: &createAdmissionFixture{retry: true}, busy: busy, failure: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond}}
				core := New(&createRuntimeFixture{leases: leases}, time.Second, 1024)
				_, err := NewCreator(core, ports, time.Hour).Create(scheduler.WithAdmissionBudget(t.Context()), &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
				require.Error(t, err)
				if busy {
					require.Equal(t, []int64{10, 11}, ports.selectedIDs)
				} else {
					require.Equal(t, []int64{10, 10}, ports.selectedIDs)
				}
				require.Equal(t, 1, leases.userAcquires)
				require.Equal(t, 2, leases.releases)
			})
		})
	}
}

// TestLiveOpenAIRateLimitStopsWithoutReplayAuthority rejects missing retry opt-in
// and waits exceeding the shared allowance. Neither outcome can execute the
// idle peer or reacquire an unnecessary user member after the failed lease.
func TestLiveOpenAIRateLimitStopsWithoutReplayAuthority(t *testing.T) {
	for _, permit := range []bool{false, true} {
		t.Run(fmt.Sprintf("permit=%t", permit), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				leases := &createLeaseFixture{}
				ports := &liveRateLimitFixture{createAdmissionFixture: &createAdmissionFixture{retry: true}, failure: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: permit, RetryAfterMinimum: scheduler.AdmissionLimit + time.Second}}
				core := New(&createRuntimeFixture{leases: leases}, time.Second, 1024)
				_, err := NewCreator(core, ports, time.Hour).Create(scheduler.WithAdmissionBudget(t.Context()), &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
				require.EqualError(t, err, "upstream 429")
				require.Equal(t, []int64{10}, ports.selectedIDs)
				require.Zero(t, leases.userAcquires)
				require.Equal(t, 1, leases.releases)
			})
		})
	}
}

// TestLiveOpenAINonReplayableRateLimitStops retains an explicit terminal
// creation policy even when retry metadata permits local backoff. A known
// upstream response alone cannot override the request's nonreplayable decision.
func TestLiveOpenAINonReplayableRateLimitStops(t *testing.T) {
	leases := &createLeaseFixture{}
	ports := &liveRateLimitFixture{createAdmissionFixture: &createAdmissionFixture{retry: true}, failure: &failover.FailureInfo{StatusCode: 429, RetryableOnSameProvider: true}}
	core := New(&createRuntimeFixture{leases: leases}, time.Second, 1024)
	_, err := NewCreator(core, ports, time.Hour).Create(scheduler.WithAdmissionBudget(t.Context()), &session.LiveCallRequest{SDP: "v=0", Session: []byte(`{}`)}, session.LiveCallIdentity{UserID: 20, APIKeyID: 30}, 1)
	require.EqualError(t, err, "upstream 429")
	require.Equal(t, []int64{10}, ports.selectedIDs)
	require.Zero(t, leases.userAcquires)
}
