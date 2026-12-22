package video

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/video/openaivideo"
)

// TestProbeAcrossNodes exercises simultaneous misses and positive and negative
// expiry. A transient probe failure must leave the next attempt free to retry.
func TestProbeAcrossNodes(t *testing.T) {
	server := miniredis.RunT(t)
	var nodes []*Store
	for range 2 {
		db := redis.NewClient(&redis.Options{Addr: server.Addr()})
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		nodes = append(nodes, NewLocalStore(t.TempDir(), db))
	}
	var n atomic.Int32
	remote := Connector{ProviderID: 7, Revision: 1, Remote: openaivideo.Remote{AccountID: "one", Token: "fixture"}}
	key := remote.cacheKey()
	require.NotContains(t, key, "fixture")
	ok := func(context.Context) (bool, error) {
		n.Add(1)
		time.Sleep(10 * time.Millisecond)
		return true, nil
	}
	var group sync.WaitGroup
	results := make(chan error, 10)
	for i := range 10 {
		group.Go(func() { results <- nodes[i%2].probe(t.Context(), key, ok) })
	}
	group.Wait()
	close(results)
	for err := range results {
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, n.Load())
	server.FastForward(30 * time.Minute)
	require.ErrorIs(t, nodes[0].probe(t.Context(), key, func(context.Context) (bool, error) { return false, nil }), openaivideo.ErrVideoToolUnsupported)
	require.ErrorIs(t, nodes[1].probe(t.Context(), key, ok), openaivideo.ErrVideoToolUnsupported)
	server.FastForward(15 * time.Minute)
	require.ErrorIs(t, nodes[0].probe(t.Context(), key, func(context.Context) (bool, error) { return false, errors.New("timeout") }), ErrProbe)
	require.NoError(t, nodes[1].probe(t.Context(), key, ok))
	require.EqualValues(t, 2, n.Load())
	remote.Remote.AccountID = "two"
	require.NotEqual(t, key, remote.cacheKey())
	remote.Remote.AccountID = "one"
	remote.Remote.Token = "next"
	require.NotEqual(t, key, remote.cacheKey())
	remote.Remote.Token = "fixture"
	remote.Revision++
	require.NotEqual(t, key, remote.cacheKey())
}
