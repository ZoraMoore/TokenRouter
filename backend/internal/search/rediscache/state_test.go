package rediscache

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// state_test.go verifies supplier key construction and the Redis scripts
// used for quota compensation. Tests exercise both concurrent releases and
// late cleanup after the counter's lifetime has ended.

// TestQuotaRedisKey_Format formats a Brave supplier counter key without a Redis
// client. Its exact string matches the namespace used by live reservation and
// administrator reset operations.
func TestQuotaRedisKey_Format(t *testing.T) {
	key := quotaRedisKey("brave")
	require.Equal(t, "websearch:quota:brave", key)
}

// TestState_DecrementDoesNotCreateNegativeKey releases missing, exhausted and
// positive counters. Missing keys must stay absent, zero cannot become
// negative and a positive counter must keep its remaining lifetime.
func TestState_DecrementDoesNotCreateNegativeKey(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	state := New(rdb)
	ctx := context.Background()
	key := quotaRedisKey("brave")

	require.NoError(t, state.Decrement(ctx, "brave"))
	require.False(t, mr.Exists(key), "decrement on missing key must not create -1 key")

	require.NoError(t, mr.Set(key, "0"))
	require.NoError(t, state.Decrement(ctx, "brave"))
	val, err := mr.Get(key)
	require.NoError(t, err)
	require.Equal(t, "0", val)

	mr.Del(key)
	count, err := state.Increment(ctx, "brave", time.Minute)
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	require.NoError(t, state.Decrement(ctx, "brave"))
	used, err := state.Usage(ctx, "brave")
	require.NoError(t, err)
	require.Equal(t, int64(0), used)
	require.Greater(t, mr.TTL(key), time.Duration(0))
}

// TestState_ConcurrentQuotaRelease sends more concurrent releases than
// confirmed reservations. Cleanup must stop at zero, preserve the TTL and
// leave an expired counter absent after a late release.
func TestState_ConcurrentQuotaRelease(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { require.NoError(t, rdb.Close()) })
	state := New(rdb)
	ctx := t.Context()
	key := quotaRedisKey("brave")
	for range 7 {
		_, err := state.Increment(ctx, "brave", time.Minute)
		require.NoError(t, err)
	}
	mr.FastForward(10 * time.Second)
	remaining := mr.TTL(key)
	require.Positive(t, remaining)
	const callers = 32
	release := make(chan struct{})
	results := make(chan error, callers)
	for range callers {
		go func() {
			<-release
			results <- state.Decrement(ctx, "brave")
		}()
	}
	close(release)
	for range callers {
		require.NoError(t, <-results)
	}
	used, err := state.Usage(ctx, "brave")
	require.NoError(t, err)
	require.Zero(t, used)
	require.Equal(t, remaining, mr.TTL(key))
	mr.FastForward(remaining + time.Second)
	require.False(t, mr.Exists(key))
	require.NoError(t, state.Decrement(ctx, "brave"))
	require.False(t, mr.Exists(key))
}
