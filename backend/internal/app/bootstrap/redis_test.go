package bootstrap

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/config"
)

// redis_test.go verifies deployment-derived connection settings and request
// deadline enforcement on actual Redis sockets. Option assertions cover
// credentials, database selection, timeout units, pool sizes, and TLS server
// names; a delayed response distinguishes context deadlines from network limits.

// TestBuildRedisOptions supplies explicit deployment settings and compares the
// derived Redis options. A second TLS-enabled configuration must supply TLS
// settings with the configured host as ServerName.
func TestBuildRedisOptions(t *testing.T) {
	cfg := &config.Config{
		Redis: config.RedisConfig{
			Host:                "localhost",
			Port:                6379,
			Username:            "app-user",
			Password:            "secret",
			DB:                  2,
			DialTimeoutSeconds:  5,
			ReadTimeoutSeconds:  3,
			WriteTimeoutSeconds: 4,
			PoolSize:            100,
			MinIdleConns:        10,
		},
	}

	opts := buildRedisOptions(cfg)
	require.Equal(t, "localhost:6379", opts.Addr)
	require.Equal(t, "app-user", opts.Username)
	require.Equal(t, "secret", opts.Password)
	require.Equal(t, 2, opts.DB)
	require.Equal(t, 5*time.Second, opts.DialTimeout)
	require.Equal(t, 3*time.Second, opts.ReadTimeout)
	require.Equal(t, 4*time.Second, opts.WriteTimeout)
	require.Equal(t, 100, opts.PoolSize)
	require.Equal(t, 10, opts.MinIdleConns)
	require.True(t, opts.ContextTimeoutEnabled)
	require.Nil(t, opts.TLSConfig)

	cfgTLS := &config.Config{
		Redis: config.RedisConfig{
			Host:      "localhost",
			EnableTLS: true,
		},
	}
	optsTLS := buildRedisOptions(cfgTLS)
	require.NotNil(t, optsTLS.TLSConfig)
	require.Equal(t, "localhost", optsTLS.TLSConfig.ServerName)
}

// TestRedisCommandHonorsAdmissionDeadline delays a real TCP Redis reply beyond
// the request's one-second allowance. The shared client must interrupt its
// socket read before the longer configured network timeout permits a reply.
func TestRedisCommandHonorsAdmissionDeadline(t *testing.T) {
	fixture := miniredis.RunT(t)
	port, err := strconv.Atoi(fixture.Port())
	require.NoError(t, err)
	client := InitRedis(&config.Config{Redis: config.RedisConfig{
		Host: fixture.Host(), Port: port, DialTimeoutSeconds: 3,
		ReadTimeoutSeconds: 3, WriteTimeoutSeconds: 3,
	}})
	// Complete connection negotiation before delaying the application command,
	// so the assertion measures command I/O rather than authentication or dialing.
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.NoError(t, client.Ping(context.Background()).Err())
	require.NoError(t, fixture.Set("budget", "ready"))
	releaseReply := make(chan struct{})
	defer close(releaseReply)
	fixture.Server().SetPreHook(func(_ *server.Peer, command string, _ ...string) bool {
		if command == "GET" {
			// Delay beyond the admission deadline but below the configured socket
			// timeout. Deferred release also prevents fixture teardown from blocking.
			select {
			case <-releaseReply:
			case <-time.After(2500 * time.Millisecond):
			}
		}
		return false
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	started := time.Now()
	_, err = client.Get(ctx, "budget").Result()
	elapsed := time.Since(started)
	require.Error(t, err)
	require.GreaterOrEqual(t, elapsed, 900*time.Millisecond)
	// The socket deadline can wake before the context callback runs. Observe
	// that same expired deadline before checking its cancellation cause.
	<-ctx.Done()
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
	// A small host-dispatch margin avoids interpreting scheduling latency as a
	// renewed budget; the delayed server response remains a full second later.
	require.Less(t, elapsed, 1500*time.Millisecond)
}
