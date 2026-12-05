package selection

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// admission_test.go checks provider queue cleanup and late-result rejection
// while a request polls its existing candidate scope. Storage failure must end
// waiting immediately, and cancellation must return acquired capacity before
// exposing an error to the execution caller.

// admissionReadRepository counts physical full-record reads during a request-scoped admission sweep.
type admissionReadRepository struct {
	selectionProviderFixture               // prepared provider record fixture
	reads                    map[int64]int // full record reads by provider
}

// admissionReadSnapshot counts candidate list and full snapshot reads independently.
type admissionReadSnapshot struct {
	mixedSnapshot               // source candidate snapshot fixture
	lists         int           // candidate bucket read count
	reads         map[int64]int // snapshot reads by provider
}

// GetByID records the requested identifier before delegating to the prepared fixture.
// The counter observes final credential and parent validation without changing
// which mutable test record the repository returns.
func (r *admissionReadRepository) GetByID(ctx context.Context, id int64) (*gatewayprovider.ExecutionProvider, error) {
	r.reads[id]++
	return r.selectionProviderFixture.GetByID(ctx, id)
}

// ListProviders records candidate pool reads without calling a real external store.
// The returned metadata retains the fixture membership and policy fields used
// to distinguish initial ranking from current database reads.
func (s *admissionReadSnapshot) ListProviders(ctx context.Context, id *int64, platform string, mixed bool) ([]providercore.Record, bool, error) {
	s.lists++
	return s.mixedSnapshot.ListProviders(ctx, id, platform, mixed)
}

// GetProvider records snapshot lookups and delegates to the fixed candidate fixtures.
// Snapshot values remain separate from the repository records so tests can
// revoke current parent health while leaving cached observations unchanged.
func (s *admissionReadSnapshot) GetProvider(ctx context.Context, id int64) (*providercore.Record, error) {
	s.reads[id]++
	return s.mixedSnapshot.GetProvider(ctx, id)
}

// TestProviderAdmissionRejectsLateCapacity cancels the request inside its retry
// callback before an acquired result arrives. Queue ownership and the late slot
// must both be released, and execution receives the original cancellation.
func TestProviderAdmissionRejectsLateCapacity(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	ctx := withProviderAdmission(schedulercore.WithAdmissionBudget(parent))
	ctx, finish := schedulercore.BeginAdmission(ctx)
	defer finish()
	capacity := &admissionMigrationCache{}
	service := schedulercore.NewConcurrencyService(capacity, schedulercore.Diagnostics{})
	released := false
	selected, err := awaitProviderSelection(ctx, &schedulercore.FlowSelection{
		Provider: &schedulercore.FlowProvider{ID: 1},
		WaitPlan: &schedulercore.ProviderWaitPlan{ProviderID: 1, MaxConcurrency: 1, MaxWaiting: 3},
	}, service, func(context.Context) (*schedulercore.FlowSelection, error) {
		cancel()
		return &schedulercore.FlowSelection{Acquired: true, ReleaseFunc: func() { released = true }}, nil
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, selected)
	require.True(t, released)
	require.Equal(t, int64(1), capacity.removedID)
}

// TestOpenAIRetryUsesLatestSlotGrant exercises two capacity checks in the same
// pinned selection. Once the account acquires its slot, an older refusal must
// not release the new grant or authorize migration to an idle peer.
func TestOpenAIRetryUsesLatestSlotGrant(t *testing.T) {
	const id = int64(41)
	ctx := schedulercore.WithOpenAIRateLimitProvider(schedulercore.WithAdmissionBudget(t.Context()), id)
	ctx = withProviderAdmission(ctx)
	outcomes := map[int64]bool{id: false}
	var released []int64
	capacity := schedulercore.NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: outcomes, releasedIDs: &released}, schedulercore.Diagnostics{})
	_, err := acquireRetryAwareSlot(ctx, capacity, id, 1)
	require.ErrorIs(t, err, schedulercore.ErrOpenAIRetryProviderBusy)
	outcomes[id] = true
	slot, err := acquireRetryAwareSlot(ctx, capacity, id, 1)
	require.NoError(t, err)
	require.True(t, slot.Acquired)
	selected, err := awaitProviderSelection(ctx, &schedulercore.FlowSelection{Acquired: true, ReleaseFunc: slot.ReleaseFunc}, capacity, nil)
	require.NoError(t, err)
	require.Empty(t, released)
	selected.ReleaseFunc()
	require.Equal(t, []int64{id}, released)
}

// TestProviderAdmissionStopsOnStorageFailure simulates a metadata callback that
// returns no candidate after a database failure. Its original error must stop
// polling immediately instead of consuming the remaining capacity allowance.
func TestProviderAdmissionStopsOnStorageFailure(t *testing.T) {
	ctx := withProviderAdmission(schedulercore.WithAdmissionBudget(t.Context()))
	ctx, finish := schedulercore.BeginAdmission(ctx)
	defer finish()
	capacity := &admissionMigrationCache{}
	service := schedulercore.NewConcurrencyService(capacity, schedulercore.Diagnostics{})
	failure := errors.New("provider read failed")
	calls := 0
	selected, err := awaitProviderSelection(ctx, &schedulercore.FlowSelection{
		Provider: &schedulercore.FlowProvider{ID: 1},
		WaitPlan: &schedulercore.ProviderWaitPlan{ProviderID: 1, MaxConcurrency: 1, MaxWaiting: 3},
	}, service, func(retryCtx context.Context) (*schedulercore.FlowSelection, error) {
		calls++
		rememberAdmissionReadError(retryCtx, failure)
		return nil, schedulercore.ErrNoAvailableProviders
	})
	require.ErrorIs(t, err, failure)
	require.Nil(t, selected)
	require.Equal(t, 1, calls)
	require.Equal(t, int64(1), capacity.removedID)
}

// TestProviderAdmissionTimeoutCountsOnlyQueueSleep leaves every provider busy
// until the shared request allowance expires. The helper reports provider
// timeout, releases its queue position, and records actual polling sleep time.
func TestProviderAdmissionTimeoutCountsOnlyQueueSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var waited time.Duration
		ctx := schedulercore.WithAdmissionBudget(t.Context())
		ctx = schedulercore.WithWaitObservation(ctx, func(_ string, elapsed time.Duration) { waited += elapsed })
		ctx = withProviderAdmission(ctx)
		ctx, finish := schedulercore.BeginAdmission(ctx)
		defer finish()
		capacity := &admissionMigrationCache{}
		service := schedulercore.NewConcurrencyService(capacity, schedulercore.Diagnostics{})
		started := time.Now()
		selected, err := awaitProviderSelection(ctx, &schedulercore.FlowSelection{
			Provider: &schedulercore.FlowProvider{ID: 1},
			WaitPlan: &schedulercore.ProviderWaitPlan{ProviderID: 1, MaxConcurrency: 1, MaxWaiting: 3},
		}, service, func(context.Context) (*schedulercore.FlowSelection, error) {
			return nil, schedulercore.ErrNoAvailableProviders
		})
		var concurrencyErr *schedulercore.ConcurrencyError
		require.ErrorAs(t, err, &concurrencyErr)
		require.True(t, concurrencyErr.IsTimeout)
		require.Nil(t, selected)
		require.Equal(t, schedulercore.AdmissionLimit, time.Since(started))
		require.Greater(t, waited, schedulercore.AdmissionLimit-time.Second)
		require.Equal(t, int64(1), capacity.removedID)
	})
}

// TestProviderSelectionSharesShadowParentReads gives twenty shadow candidates one
// shared parent and leaves only the last candidate idle. Ranking reuses its parent
// snapshot while accepted capacity still checks current parent eligibility in the database.
func TestProviderSelectionSharesShadowParentReads(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		for _, shadow := range []bool{true} {
			t.Run(fmt.Sprintf("advanced=%t/shadow=%t", advanced, shadow), func(t *testing.T) {
				groupID := int64(76)
				ctx := schedulercore.WithAdmissionBudget(t.Context())
				ctx = requeststate.WithClientProtocol(ctx, protocol.ProtocolOpenAIResponses)
				if advanced {
					ctx = withAdvancedSchedulerTestGroup(ctx, groupID)
				}
				providers := []gatewayprovider.ExecutionProvider{}
				outcomes := map[int64]bool{}
				parentID := int64(1000)
				for id := int64(1); id <= 20; id++ {
					record := providercore.Record{ID: id, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Status: billing.StatusActive, Schedulable: true, Concurrency: 1, Priority: int(id), GroupIDs: []int64{groupID}, Credentials: map[string]any{"model_whitelist": []string{"*"}}}
					if shadow {
						record.Type = capability.ProviderTypeOAuth
						record.ParentProviderID = &parentID
						record.QuotaDimension = providercore.QuotaDimensionSpark
					}
					providers = append(providers, gatewayprovider.ExecutionProvider{Record: record})
					outcomes[id] = id == 20
				}
				if shadow {
					providers = append(providers, gatewayprovider.ExecutionProvider{Record: providercore.Record{ID: parentID, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth, Status: billing.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{999}, Credentials: map[string]any{"model_whitelist": []string{"*"}}}})
				}
				repo := &admissionReadRepository{selectionProviderFixture: selectionProviderFixture{providers: append([]gatewayprovider.ExecutionProvider(nil), providers...)}, reads: map[int64]int{}}
				snapshots := &admissionReadSnapshot{mixedSnapshot: mixedSnapshot{values: providers}, reads: map[int64]int{}}
				var acquired []int64
				capacity := schedulerTestConcurrencyCache{acquireResults: outcomes, acquiredIDs: &acquired}
				cfg := &config.Config{}
				cfg.Scheduling.LoadBatch.Enabled = true
				cfg.Scheduling.Advanced.LBTopK = 1
				cfg.Scheduling.Advanced.ScoreWeights.Priority = 1
				svc := newCompatibleSelectionForTest(CompatibleDependencies{Reads: Reads{Providers: repo, Snapshot: snapshots}, Shared: Shared{Concurrency: schedulercore.NewConcurrencyService(capacity, schedulercore.Diagnostics{})}}, cfg)
				started := time.Now()
				var selected *gatewayprovider.SelectionResult
				var err error
				if advanced {
					selected, _, err = svc.SelectProviderWithScheduler(ctx, &groupID, "", "", "", nil, "", false)
				} else {
					selected, err = svc.SelectProviderWithLoadAwareness(ctx, &groupID, "", "", nil)
				}
				require.NoError(t, err)
				require.NotNil(t, selected)
				require.True(t, selected.Acquired)
				selected.ReleaseFunc()
				totalDB, totalSnapshots := 0, 0
				for _, count := range repo.reads {
					totalDB += count
				}
				for _, count := range snapshots.reads {
					totalSnapshots += count
				}
				t.Logf("list=%d database_get=%d parent_database_get=%d snapshot_get=%d acquire=%d selected=%d elapsed=%s", snapshots.lists, totalDB, repo.reads[parentID], totalSnapshots, len(acquired), selected.Provider.Record.ID, time.Since(started))
				require.Equal(t, 1, snapshots.reads[parentID], "ranked shadows share one parent snapshot")
				require.Equal(t, 4, repo.reads[parentID], "accepted provider retains uncached parent health and protocol checks")
				require.Equal(t, 1, repo.reads[20])
				for id := int64(1); id < 20; id++ {
					require.Zero(t, repo.reads[id], "busy candidates do not need execution records")
				}
				// Revoke the database parent while its snapshot stays healthy. Cached
				// ranking must never authorize execution after the current parent fails validation.
				repo.providers[len(repo.providers)-1].Record.Status = providercore.StatusError
				if advanced {
					selected, _, err = svc.SelectProviderWithScheduler(ctx, &groupID, "", "", "", nil, "", false)
				} else {
					selected, err = svc.SelectProviderWithLoadAwareness(ctx, &groupID, "", "", nil)
				}
				require.ErrorIs(t, err, schedulercore.ErrNoAvailableProviders)
				require.Nil(t, selected)
				require.Greater(t, repo.reads[parentID], 4)
			})
		}
	}
}

// TestProviderAdmissionSkipsRemovedProvider removes an old candidate while an
// eligible peer acquires capacity. Missing provider records represent stale
// candidates and must not be promoted to a storage outage that rejects the peer.
func TestProviderAdmissionSkipsRemovedProvider(t *testing.T) {
	ctx := withProviderAdmission(schedulercore.WithAdmissionBudget(t.Context()))
	ctx, finish := schedulercore.BeginAdmission(ctx)
	defer finish()
	capacity := &admissionMigrationCache{}
	service := schedulercore.NewConcurrencyService(capacity, schedulercore.Diagnostics{})
	selected, err := awaitProviderSelection(ctx, &schedulercore.FlowSelection{
		Provider: &schedulercore.FlowProvider{ID: 1},
		WaitPlan: &schedulercore.ProviderWaitPlan{ProviderID: 1, MaxConcurrency: 1, MaxWaiting: 3},
	}, service, func(retryCtx context.Context) (*schedulercore.FlowSelection, error) {
		rememberAdmissionReadError(retryCtx, providercore.ErrProviderNotFound)
		return &schedulercore.FlowSelection{Provider: &schedulercore.FlowProvider{ID: 2}, Acquired: true, ReleaseFunc: func() {}}, nil
	})
	require.NoError(t, err)
	require.NotNil(t, selected)
	require.Equal(t, int64(2), selected.Provider.ID)
	selected.ReleaseFunc()
	require.Equal(t, int64(1), capacity.removedID)
}
