package httpclient

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	servertiming "github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
)

// DNS-validation fixtures replace the package validator and transport clock
// to observe cache reuse and expiry without network lookup. These tests run
// serially because the validator is shared; validation failure is checked
// before any request reaches the fake base transport.

// roundTripFunc adapts a test-owned callback to the HTTP transport interface.
type roundTripFunc func(*http.Request) (*http.Response, error)

// closableRoundTripper records CloseIdleConnections calls alongside RoundTrip.
type closableRoundTripper struct {
	roundTripFunc
	closed atomic.Int32 // number of forwarded idle-close calls
}

// RoundTrip delegates the fixture request to its supplied function and
// returns that function's response and error. Each test owns the callback and
// any captured counters or response body.
func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// CloseIdleConnections counts cleanup calls forwarded by the wrapping transport.
func (c *closableRoundTripper) CloseIdleConnections() {
	c.closed.Add(1)
}

// TestValidatedTransport_CacheHostValidation sends two same-host requests at
// a fixed clock value through a fake base transport. It requires one
// validation call and two base calls, protecting successful-host cache reuse.
func TestValidatedTransport_CacheHostValidation(t *testing.T) {
	// Restore the shared validator after this serial test so later fixtures
	// and production-default cases do not inherit the injected DNS decision.
	originalValidate := validateResolvedIP
	defer func() {
		validateResolvedIP = originalValidate
	}()

	var validateCalls int32
	validateResolvedIP = func(host string) error {
		atomic.AddInt32(&validateCalls, 1)
		require.Equal(t, "api.openai.com", host)
		return nil
	}

	var baseCalls int32
	base := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		atomic.AddInt32(&baseCalls, 1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{}`)),
			Header:     make(http.Header),
		}, nil
	})

	now := time.Unix(1730000000, 0)
	transport := newValidatedTransport(base)
	transport.now = func() time.Time {
		return now
	}

	req, err := http.NewRequest(http.MethodGet, "https://api.openai.com/v1/responses", nil)
	require.NoError(t, err)

	_, err = transport.RoundTrip(req)
	require.NoError(t, err)
	_, err = transport.RoundTrip(req)
	require.NoError(t, err)

	require.Equal(t, int32(1), atomic.LoadInt32(&validateCalls))
	require.Equal(t, int32(2), atomic.LoadInt32(&baseCalls))
}

// TestValidatedTransport_ExpiredCacheTriggersRevalidation advances its
// injected clock beyond the stored validation lifetime. It requires a second
// validator call on the next same-host request, protecting lazy expiry
// revalidation.
func TestValidatedTransport_ExpiredCacheTriggersRevalidation(t *testing.T) {
	// This serial fixture owns the package validator until its deferred restore.
	// The injected clock makes expiry independent of wall-clock scheduling.
	originalValidate := validateResolvedIP
	defer func() {
		validateResolvedIP = originalValidate
	}()

	var validateCalls int32
	validateResolvedIP = func(_ string) error {
		atomic.AddInt32(&validateCalls, 1)
		return nil
	}

	base := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{}`)),
			Header:     make(http.Header),
		}, nil
	})

	now := time.Unix(1730001000, 0)
	transport := newValidatedTransport(base)
	transport.now = func() time.Time {
		return now
	}

	req, err := http.NewRequest(http.MethodGet, "https://api.openai.com/v1/responses", nil)
	require.NoError(t, err)

	_, err = transport.RoundTrip(req)
	require.NoError(t, err)

	now = now.Add(validatedHostTTL + time.Second)
	_, err = transport.RoundTrip(req)
	require.NoError(t, err)

	require.Equal(t, int32(2), atomic.LoadInt32(&validateCalls))
}

// TestValidatedTransport_ValidationErrorStopsRoundTrip injects a validator
// failure for an outbound host. It requires the identical error and zero base
// transport calls, protecting rejection before the request is sent.
func TestValidatedTransport_ValidationErrorStopsRoundTrip(t *testing.T) {
	// Hold the injected package validator for this serial failure case and
	// restore it before later tests can perform their own host checks.
	originalValidate := validateResolvedIP
	defer func() {
		validateResolvedIP = originalValidate
	}()

	expectedErr := errors.New("dns rebinding rejected")
	validateResolvedIP = func(_ string) error {
		return expectedErr
	}

	var baseCalls int32
	base := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		atomic.AddInt32(&baseCalls, 1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})

	transport := newValidatedTransport(base)
	req, err := http.NewRequest(http.MethodGet, "https://api.openai.com/v1/responses", nil)
	require.NoError(t, err)

	_, err = transport.RoundTrip(req)
	require.ErrorIs(t, err, expectedErr)
	require.Equal(t, int32(0), atomic.LoadInt32(&baseCalls))
}

// TestValidatedTransport_CloseIdleConnectionsForwards stacks timing and host
// validation wrappers over a transport. Closing idle connections must reach
// the base once and tolerate a missing closer or receiver.
func TestValidatedTransport_CloseIdleConnectionsForwards(t *testing.T) {
	var nilTransport *validatedTransport
	nilTransport.CloseIdleConnections()

	plain := newValidatedTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))
	plain.CloseIdleConnections()

	base := &closableRoundTripper{
		roundTripFunc: func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		},
	}
	client := &http.Client{Transport: servertiming.WrapRoundTripper(newValidatedTransport(base))}
	client.CloseIdleConnections()
	require.Equal(t, int32(1), base.closed.Load())
}

// TestCloseSharedIdleConnectionsForwardsToCachedClients caches clients with
// wrapped transports. A shared idle connection sweep must reach the underlying
// closer on every cached client.
func TestCloseSharedIdleConnectionsForwardsToCachedClients(t *testing.T) {
	original := sharedClients
	defer func() {
		sharedClients = original
	}()

	cache := newSharedClientCache(4, time.Minute)
	var bases []*closableRoundTripper
	cache.build = func(_ Options) (*http.Client, error) {
		base := &closableRoundTripper{}
		bases = append(bases, base)
		return &http.Client{Transport: servertiming.WrapRoundTripper(newValidatedTransport(base))}, nil
	}
	sharedClients = cache

	_, err := GetClient(Options{Timeout: time.Second})
	require.NoError(t, err)
	_, err = GetClient(Options{Timeout: 2 * time.Second})
	require.NoError(t, err)
	require.Len(t, bases, 2)

	CloseSharedIdleConnections()
	require.Equal(t, int32(1), bases[0].closed.Load())
	require.Equal(t, int32(1), bases[1].closed.Load())
}

// TestSharedClientCache_BoundedEvictionAndIdleTTL advances the cache clock and
// touches a hot entry before adding another client. Eviction must honor
// recency and idle deadlines and close every removed transport.
func TestSharedClientCache_BoundedEvictionAndIdleTTL(t *testing.T) {
	now := time.Unix(1730002000, 0)
	cache := newSharedClientCache(2, 5*time.Minute)
	cache.now = func() time.Time { return now }

	transports := make(map[string]*closableRoundTripper)
	buildCount := 0
	cache.build = func(opts Options) (*http.Client, error) {
		buildCount++
		base := &closableRoundTripper{}
		transports[opts.ProxyURL] = base
		return &http.Client{Transport: servertiming.WrapRoundTripper(base)}, nil
	}

	c1, err := cache.get(Options{ProxyURL: "http://proxy-1:8080"})
	require.NoError(t, err)
	base1 := transports["http://proxy-1:8080"]

	now = now.Add(time.Minute)
	_, err = cache.get(Options{ProxyURL: "http://proxy-2:8080"})
	require.NoError(t, err)
	base2 := transports["http://proxy-2:8080"]

	// Touch proxy-1 so proxy-2 becomes the least-recently-used entry.
	now = now.Add(time.Minute)
	c1Again, err := cache.get(Options{ProxyURL: "http://proxy-1:8080"})
	require.NoError(t, err)
	require.Same(t, c1, c1Again)

	// Inserting proxy-3 must evict proxy-2 and close its idle connections.
	now = now.Add(time.Minute)
	_, err = cache.get(Options{ProxyURL: "http://proxy-3:8080"})
	require.NoError(t, err)
	base3 := transports["http://proxy-3:8080"]
	require.Len(t, cache.entries, 2)
	require.Equal(t, int32(0), base1.closed.Load())
	require.Equal(t, int32(1), base2.closed.Load())
	require.Equal(t, int32(0), base3.closed.Load())

	// Advance past idleTTL and confirm remaining stale entries are evicted and rebuilt.
	now = now.Add(6 * time.Minute)
	c1Rebuilt, err := cache.get(Options{ProxyURL: "http://proxy-1:8080"})
	require.NoError(t, err)
	require.NotSame(t, c1, c1Rebuilt)
	require.Equal(t, int32(1), base1.closed.Load())
	require.Equal(t, int32(1), base3.closed.Load())
	require.Equal(t, 4, buildCount)
	require.Len(t, cache.entries, 1)
}

// TestBuildClientKey_HashesProxyURL compares two proxy URLs and a whitespace
// variant. Equivalent URLs must share one key, distinct routes must differ and
// the key must omit plaintext credentials.
func TestBuildClientKey_HashesProxyURL(t *testing.T) {
	keyA := buildClientKey(Options{ProxyURL: "http://alice:s3cr3t@proxy.example:8080"})
	keyATrimmed := buildClientKey(Options{ProxyURL: "  http://alice:s3cr3t@proxy.example:8080  "})
	keyB := buildClientKey(Options{ProxyURL: "http://bob:other@proxy.example:8080"})
	keyEmpty := buildClientKey(Options{})

	require.Equal(t, keyA, keyATrimmed)
	require.NotEqual(t, keyA, keyB)
	require.NotEqual(t, keyA, keyEmpty)
	require.NotContains(t, keyA, "alice")
	require.NotContains(t, keyA, "s3cr3t")
	require.NotContains(t, keyA, "proxy.example")
	require.True(t, strings.HasPrefix(keyA, "sha256:"))
	require.True(t, strings.HasPrefix(keyEmpty, "|"))
}
