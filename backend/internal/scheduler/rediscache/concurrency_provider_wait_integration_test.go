//go:build integration

package rediscache

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// concurrency_provider_wait_integration_test.go verifies FIFO scripts against
// a real Redis server with independent client connections. The test owns its
// namespace, so queue and slot cleanup cannot touch production or other tests.

// TestProviderWaitRealRedisClients races three independent clients for one
// provider slot. Redis enqueue order determines the winner and repeated cleanup
// preserves subsequent owners.
func TestProviderWaitRealRedisClients(t *testing.T) {
	ctx := context.Background()
	prefix := fmt.Sprintf("it:%s:%d:", t.Name(), time.Now().UnixNano())
	clients := make([]*concurrencyCache, 0, 3)
	for range 3 {
		rdb := redis.NewClient(&redis.Options{Addr: integrationRedis.Options().Addr})
		rdb.AddHook(prefixHook{prefix: prefix})
		// Each connection belongs to this test and closes after the later
		// namespace cleanup has removed any slots surviving a failed assertion.
		t.Cleanup(func() { require.NoError(t, rdb.Close()) })
		cache, ok := NewConcurrencyCache(rdb, 2, 30).(*concurrencyCache)
		require.True(t, ok)
		clients = append(clients, cache)
	}
	t.Cleanup(func() {
		// Explicit keys cover this test's ordinary admissions and queue writes;
		// prefixHook confines cleanup to the same isolated namespace as acquisition.
		require.NoError(t, clients[0].rdb.Unlink(context.Background(),
			providerSlotKey(10), providerActiveIndexKey, providerWaitKey(10),
			providerWaitOrderKey(10), providerWaitExpiryKey(10),
		).Err())
	})
	owners := []string{"z-first", "m-second", "a-third"}
	for i, owner := range owners {
		admitted, err := clients[i].EnqueueProviderWait(ctx, 10, owner, 3, time.Second)
		require.NoError(t, err)
		require.True(t, admitted)
	}
	count, err := clients[0].GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 3, count)
	start := make(chan struct{})
	var workers sync.WaitGroup
	results := make([]bool, len(clients))
	errors := make([]error, len(clients))
	for i, client := range clients {
		// Workers write separate result cells and finish before assertions;
		// the channel barrier makes all clients contend for the same free slot.
		workers.Go(func() {
			<-start
			results[i], errors[i] = client.AcquireProviderSlot(ctx, 10, 1, owners[i])
		})
	}
	close(start)
	workers.Wait()
	for _, err := range errors {
		require.NoError(t, err)
	}
	require.Equal(t, []bool{true, false, false}, results)
	require.NoError(t, clients[0].ReleaseProviderSlot(ctx, 10, owners[0]))
	require.NoError(t, clients[0].RemoveProviderWait(ctx, 10, owners[0]))
	acquired, err := clients[2].AcquireProviderSlot(ctx, 10, 1, "newcomer")
	require.NoError(t, err)
	require.False(t, acquired)
	require.NoError(t, clients[1].RemoveProviderWait(ctx, 10, owners[1]))
	acquired, err = clients[2].AcquireProviderSlot(ctx, 10, 1, owners[2])
	require.NoError(t, err)
	require.True(t, acquired)
}
