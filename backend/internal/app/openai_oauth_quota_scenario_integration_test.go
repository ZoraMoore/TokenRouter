//go:build integration

package app

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	providerpostgres "github.com/TokenFlux/TokenRouter/internal/provider/postgres"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	schedulerredis "github.com/TokenFlux/TokenRouter/internal/scheduler/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/rediscache/codec"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
)

// openai_oauth_quota_scenario_integration_test.go covers the HTTP loops,
// openai_response_health.go, and provider_states.go against PostgreSQL and
// Redis. The two assembled nodes have independent runtime blocks and retained
// candidate records. Their provider-state writes and physical slots share
// storage, so the test can hold a stale in-flight attempt past publication.

// TestOpenAIOAuthQuotaMultiNodeCooldown sends two requests that selected the
// exhausted account before publication. Both replace it using real Redis slots,
// while the second node's shorter observation cannot shorten the PostgreSQL or
// published Redis deadline.
func TestOpenAIOAuthQuotaMultiNodeCooldown(t *testing.T) {
	f := newDatabaseFixture(t)
	rdb := rediscontainer.New(t)
	cache := schedulerredis.NewConcurrencyCache(rdb, 2, 5)
	snapshots := schedulerredis.NewSnapshotCache(rdb, codec.ProviderCodec{})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	// Cancel requests before upstream cleanup can wait on an unreleased test barrier.
	t.Cleanup(cancel)
	store := providerpostgres.NewProviderStore(f.client, f.db, providerpostgres.ProviderStoreOptions{})
	store.SetEvents(newProviderEvents(store, snapshots))
	primary := &provider.Record{Name: "quota-primary", Platform: "openai", Type: "oauth", Status: "active", Schedulable: true, Concurrency: 2}
	require.NoError(t, store.Create(ctx, primary))
	spare := &provider.Record{Name: "quota-spare", Platform: "openai", Type: "oauth", Status: "active", Schedulable: true, Concurrency: 2}
	require.NoError(t, store.Create(ctx, spare))
	options := labOptions{
		Providers:        []labProvider{quotaLabProvider(primary.ID, 0, ""), quotaLabProvider(spare.ID, 1, "")},
		ConcurrencyCache: cache,
		NewProviderHealth: func(blocks *provider.RuntimeBlockState) *provideradapter.UpstreamHealth {
			return provideProviderHealthRuntime(store, nil, &config.Config{}, nil, nil, nil, nil, blocks).Observer
		},
	}
	options.Providers[0].Concurrency = 2
	options.Providers[1].Concurrency = 2
	later := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	earlier := later.Add(-time.Hour)
	arrived := make(chan struct{}, 2)
	allowFirst := make(chan struct{})
	allowSecond := make(chan struct{})
	first := newOpenAIQuotaLab(t, options, heldQuotaLab429(arrived, allowFirst, later), nil)
	second := newOpenAIQuotaLab(t, options, heldQuotaLab429(arrived, allowSecond, earlier), nil)
	var requests sync.WaitGroup
	outputs := [2]*httptest.ResponseRecorder{}
	// Join after canceling so a failed assertion releases both in-flight
	// requests before the upstream servers close idle and active connections.
	t.Cleanup(func() {
		cancel()
		requests.Wait()
	})
	for n, node := range []*openAIQuotaLab{first, second} {
		requests.Go(func() {
			outputs[n] = node.request(ctx, quotaLabRoutes[0].path, quotaLabRoutes[0].body)
		})
	}
	for range 2 {
		select {
		case <-arrived:
		case <-ctx.Done():
			t.Fatal("both requests did not reach the primary")
		}
	}
	close(allowFirst)
	// Confirm the first process published the longer window before the stale
	// second attempt is allowed to write the shorter reset it observed.
	require.Eventually(t, func() bool {
		record, err := snapshots.GetProvider(ctx, primary.ID)
		if err != nil || record == nil {
			return false
		}
		value, err := codec.RecordValue(record)
		return err == nil && value.RateLimitResetAt != nil && later.Equal(*value.RateLimitResetAt)
	}, 3*time.Second, 10*time.Millisecond)
	require.False(t, second.router.blocks.Blocked(primary.ID, nil))
	close(allowSecond)
	requests.Wait()
	for n, node := range []*openAIQuotaLab{first, second} {
		rec := outputs[n]
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "spare completed")
		require.EqualValues(t, 1, node.primaryCalls.Load())
		require.EqualValues(t, 1, node.spareCalls.Load())
		require.Eventually(t, func() bool { return len(node.router.UsageLogs()) == 1 }, time.Second, time.Millisecond)
		require.Equal(t, spare.ID, node.router.UsageLogs()[0].ProviderID)
	}
	value, err := store.GetByID(ctx, primary.ID)
	require.NoError(t, err)
	require.NotNil(t, value.RateLimitResetAt)
	require.Equal(t, later.Unix(), value.RateLimitResetAt.Unix())
	require.True(t, value.Schedulable)
	cached, err := snapshots.GetProvider(ctx, primary.ID)
	require.NoError(t, err)
	published, err := codec.RecordValue(cached)
	require.NoError(t, err)
	require.NotNil(t, published.RateLimitResetAt)
	require.Equal(t, later.Unix(), published.RateLimitResetAt.Unix())
	for _, id := range []int64{primary.ID, spare.ID} {
		active, err := cache.GetProviderConcurrency(ctx, id)
		require.NoError(t, err)
		require.Zero(t, active)
	}

	// The separate node observers can also finish exchanges simultaneously.
	// Start both persistence calls together and check PostgreSQL's final reset
	// after both mutations, independent of which SQL update wins the race.
	concurrent := make(chan struct{})
	longest := later.Add(10 * time.Minute)
	for n, reset := range []time.Time{later.Add(5 * time.Minute), longest} {
		runtime := []*provider.RuntimeBlockState{first.router.blocks, second.router.blocks}[n]
		observer := &provideradapter.OpenAIResponseHealth{Health: options.NewProviderHealth(runtime), Runtime: runtime}
		record := provider.CloneRecord(primary)
		requests.Go(func() {
			<-concurrent
			observer.Apply(ctx, record, provideradapter.OpenAIResponseHealthInput{Observation: provideradapter.HealthObservation{
				Status: http.StatusTooManyRequests,
				Body:   fmt.Appendf(nil, `{"error":{"type":"usage_limit_reached","resets_at":%d}}`, reset.Unix()),
			}})
		})
	}
	close(concurrent)
	requests.Wait()
	value, err = store.GetByID(ctx, primary.ID)
	require.NoError(t, err)
	require.NotNil(t, value.RateLimitResetAt)
	require.Equal(t, longest.Unix(), value.RateLimitResetAt.Unix())
}

// TestOpenAIOAuthQuotaBusyBackup retains the first 429 with Retry-After when
// an independent Redis lease already occupies the backup. No backup request
// or queue membership is created, and the user and original slots are released.
func TestOpenAIOAuthQuotaBusyBackup(t *testing.T) {
	ctx := t.Context()
	client := rediscontainer.New(t)
	cache := schedulerredis.NewConcurrencyCache(client, 2, 5)
	lab := newOpenAIQuotaLab(t, labOptions{ConcurrencyCache: cache}, func(w http.ResponseWriter, _ *http.Request) {
		writeQuotaLab429(w, "usage_limit_reached", time.Now().Add(time.Hour), "90")
	}, nil)
	acquired, err := cache.AcquireProviderSlot(ctx, lab.spareID, 1, "held-by-peer")
	require.NoError(t, err)
	require.True(t, acquired)
	rec := lab.request(ctx, quotaLabRoutes[0].path, quotaLabRoutes[0].body)
	require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	require.Equal(t, "90", rec.Header().Get("Retry-After"))
	require.Zero(t, lab.spareCalls.Load())
	waiting, err := cache.GetProviderWaitingCount(ctx, lab.spareID)
	require.NoError(t, err)
	require.Zero(t, waiting)
	active, err := cache.GetProviderConcurrency(ctx, lab.primaryID)
	require.NoError(t, err)
	require.Zero(t, active)
	users, err := cache.GetUserConcurrency(ctx, 7)
	require.NoError(t, err)
	require.Zero(t, users)
	require.NoError(t, cache.ReleaseProviderSlot(ctx, lab.spareID, "held-by-peer"))
}

// TestOpenAIOAuthQuotaWriteFailure still permits replacement when the
// PostgreSQL health connection is closed. The same node later avoids the
// exhausted account via the block installed before attempting persistence.
func TestOpenAIOAuthQuotaWriteFailure(t *testing.T) {
	db, err := sql.Open("postgres", "")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	store := providerpostgres.NewProviderStore(client, db, providerpostgres.ProviderStoreOptions{})
	lab := newOpenAIQuotaLab(t, labOptions{
		NewProviderHealth: func(blocks *provider.RuntimeBlockState) *provideradapter.UpstreamHealth {
			return provideProviderHealthRuntime(store, nil, &config.Config{}, nil, nil, nil, nil, blocks).Observer
		},
	}, func(w http.ResponseWriter, _ *http.Request) {
		writeQuotaLab429(w, "usage_limit_reached", time.Now().Add(time.Hour), "90")
	}, nil)
	for range 2 {
		rec := lab.request(t.Context(), quotaLabRoutes[0].path, quotaLabRoutes[0].body)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	require.EqualValues(t, 1, lab.primaryCalls.Load())
	require.EqualValues(t, 2, lab.spareCalls.Load())
	require.True(t, lab.router.blocks.Blocked(lab.primaryID, nil))
}

// heldQuotaLab429 holds an admitted upstream response until the test opens its
// publication barrier. Upstream request cancellation also releases the handler
// so failed assertions cannot keep the loopback connection alive.
func heldQuotaLab429(arrived chan<- struct{}, release <-chan struct{}, reset time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case arrived <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		select {
		case <-release:
			writeQuotaLab429(w, "usage_limit_reached", reset, "60")
		case <-r.Context().Done():
		}
	}
}
