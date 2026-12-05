//go:build integration

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	schedulerredis "github.com/TokenFlux/TokenRouter/internal/scheduler/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
)

// gateway_fair_admission_scenario_integration_test.go checks one provider shared by
// three HTTP gateway processes. Each process has its own scheduler, request
// prefix and Redis connection. The parent supplies the upstream server and
// observes physical occupancy there, including while a new gateway initializes.
//
// An external holder keeps the slot busy until all three requests appear in
// the real Redis queue. Each new process starts before the parent issues any requests. All three compete using the
// same provider record and configured limit. Upstream request bodies record the admission order
// independently of HTTP response delivery and Redis's own accounting.

// TestThreeGatewayFairAdmission observes three processes competing for a single
// provider. The recorded upstream order must match Redis admission order and
// concurrent requests must never exceed the provider's configured limit.
func TestThreeGatewayFairAdmission(t *testing.T) {
	client := rediscontainer.New(t)
	cache := schedulerredis.NewConcurrencyCache(client, 2, 5)
	mock := mockupstream.New(testkit.Script{Name: "admission", Default: testkit.Reply{Raw: "wire/openai_responses/stream/text_basic.sse"}})
	var active, overlaps atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		if n > 1 {
			overlaps.Add(1)
		}
		// Hold the upstream briefly so overlapping grants remain observable even
		// when all three local requests complete on an otherwise idle development host.
		time.Sleep(10 * time.Millisecond)
		mock.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	nodes := make([]string, 3)
	for i := range nodes {
		nodes[i] = startAdmissionTestNode(t, client.Options().Addr, upstream.URL)
	}
	ctx := t.Context()
	// Check the first request on each node independently before measuring a
	// queued burst. Node initialization is not part of that burst's arrival spacing.
	for i, node := range nodes {
		require.NoError(t, sendAdmissionProbe(ctx, node, fmt.Sprintf("cold-%d", i)))
	}
	// The seed request occupies capacity without entering the HTTP observer's
	// request count. Only its explicitly released member may open the first slot.
	ok, err := cache.AcquireProviderSlot(ctx, 101, 1, "occupied-before-burst")
	require.NoError(t, err)
	require.True(t, ok)

	var releaseAt time.Time
	started := time.Now()
	results := make(chan error, len(nodes))
	for i, node := range nodes {
		go func() { results <- sendAdmissionProbe(ctx, node, fmt.Sprintf("queued-%d", i)) }()
		// Observe each enqueue before starting the next arrival. HTTP goroutine
		// launch order alone would not establish the FIFO order that Redis accepted.
		require.Eventually(t, func() bool {
			waiters, readErr := cache.GetProviderWaitingCount(ctx, 101)
			return readErr == nil && waiters == i+1
		}, time.Second, 3*time.Millisecond)
		if i == 0 {
			releaseAt = time.Now().Add(600 * time.Millisecond)
		}
		t.Logf("node=%d registered at %s", i, time.Since(started))
	}
	// This interval exercises the plan's delayed-capacity case while leaving
	// time for three independent polling loops inside their original one-second budgets.
	time.Sleep(time.Until(releaseAt))
	t.Logf("releasing occupied slot at %s", time.Since(started))
	require.NoError(t, cache.ReleaseProviderSlot(ctx, 101, "occupied-before-burst"))
	for range nodes {
		require.NoError(t, <-results)
	}
	calls := mock.Requests()
	require.Len(t, calls, 6)
	for i, call := range calls[3:] {
		require.Contains(t, string(call.Body), fmt.Sprintf("queued-%d", i))
	}
	for i := range 12 {
		require.NoError(t, sendAdmissionProbe(ctx, nodes[i%len(nodes)], fmt.Sprintf("idle-%d", i)))
	}
	// Release three senders together against one idle slot. Arrival order is
	// unspecified here; every successful request must invoke upstream exactly once.
	start := make(chan struct{})
	for i, node := range nodes {
		go func() {
			<-start
			results <- sendAdmissionProbe(ctx, node, fmt.Sprintf("race-%d", i))
		}()
	}
	close(start)
	for range nodes {
		require.NoError(t, <-results)
	}
	require.Len(t, mock.Requests(), 21)
	require.Zero(t, overlaps.Load(), "concurrent upstream executions exceeded the shared limit of one")
	waiters, err := cache.GetProviderWaitingCount(ctx, 101)
	require.NoError(t, err)
	require.Zero(t, waiters)
	t.Log("cold=3 queued=3 available=12 simultaneous=3 HTTP_200=21 upstream_calls=21 max_concurrency=1")
}

// startAdmissionTestNode runs the current test executable as an independent
// loopback gateway. Closing its control pipe requests clean HTTP and Redis
// shutdown; the process context also ends the child if the parent aborts.
func startAdmissionTestNode(t *testing.T, addr, upstream string) string {
	t.Helper()
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	program, err := os.Executable()
	require.NoError(t, err)
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	cmd := exec.CommandContext(ctx, program, "-test.run=^TestFairAdmissionNode$", "-test.v")
	cmd.Env = append(os.Environ(), "TR_ADMISSION_CHILD_READY="+ready)
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		// Closing the pipe wakes the server's lifetime reader before waiting for
		// child cleanup, which also makes its buffered timing observations safe to read.
		_ = stdin.Close()
		err := cmd.Wait()
		stop()
		if t.Failed() {
			t.Log(output.String())
		}
		if err != nil {
			t.Errorf("gateway subprocess: %v\n%s", err, output.String())
		}
		for line := range bytes.SplitSeq(output.Bytes(), []byte("\n")) {
			if bytes.Contains(line, []byte("admission_metrics")) {
				t.Log(string(line))
			}
		}
	})
	require.NoError(t, json.NewEncoder(stdin).Encode([2]string{addr, upstream}))
	var url []byte
	require.Eventually(t, func() bool {
		url, err = os.ReadFile(ready)
		return err == nil && len(url) > 0
	}, 10*time.Second, 10*time.Millisecond)
	return string(url)
}

// TestFairAdmissionNode serves a gateway in a child process for the three-node
// regression. A private control pipe supplies test endpoints and its closure
// ends service before the child publishes its settled timing records.
func TestFairAdmissionNode(t *testing.T) {
	ready := os.Getenv("TR_ADMISSION_CHILD_READY")
	if ready == "" {
		t.Skip("subprocess fixture for TestThreeGatewayFairAdmission")
	}
	var endpoints [2]string
	require.NoError(t, json.NewDecoder(os.Stdin).Decode(&endpoints))
	client := redis.NewClient(&redis.Options{Addr: endpoints[0]})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{{
			ID: 101, Platform: "openai", Model: "gpt-5", BaseURL: endpoints[1], Concurrency: 1,
			EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses},
		}},
		ConcurrencyCache: schedulerredis.NewConcurrencyCache(client, 2, 5),
	})
	server := httptest.NewServer(lab)
	t.Cleanup(server.Close)
	// Publish the complete loopback URL atomically. The parent waits for this
	// file before dispatch and owns the control pipe for this server's lifetime.
	require.NoError(t, os.WriteFile(ready+".tmp", []byte(server.URL), 0o600))
	require.NoError(t, os.Rename(ready+".tmp", ready))
	_, err := io.Copy(io.Discard, os.Stdin)
	require.NoError(t, err)
	for _, row := range lab.UsageLogs() {
		if row.Timings != nil {
			t.Logf("admission_metrics request=%s select_ms=%d wait_ms=%d", row.RequestID, row.Timings.Values["scheduler_select_ms"], row.Timings.Values["provider_slot_wait_ms"])
		}
	}
}

// sendAdmissionProbe issues one streaming Responses call through the registered
// HTTP route. A terminal success event is required because a premature stream
// failure can follow successful delivery of the HTTP status.
func sendAdmissionProbe(ctx context.Context, url, label string) error {
	body, err := json.Marshal(map[string]any{"model": "gpt-5", "input": label, "stream": true})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/v1/responses", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer lab-api-key")
	// Bound the entire HTTP exchange separately from scheduler admission. Race
	// instrumentation can spend several seconds on first-use response processing
	// after the slot is granted and the one-second admission interval has ended.
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	reply, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK || !bytes.Contains(reply, []byte("response.completed")) {
		return fmt.Errorf("probe %s returned HTTP %d: %.300s", label, resp.StatusCode, reply)
	}
	return nil
}

// TestOpenAIRateLimitRetryHonorsRedisQueue sends an OpenAI throttle through
// the HTTP gateway while a second account is idle. A retries once unless an
// earlier Redis waiter has claimed priority during its first upstream call.
func TestOpenAIRateLimitRetryHonorsRedisQueue(t *testing.T) {
	client := rediscontainer.New(t)
	for i, queued := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued=%t", queued), func(t *testing.T) {
			cache := schedulerredis.NewConcurrencyCache(client, 2, 5)
			id := int64(101 + 2*i)
			healthy := mockupstream.New(testkit.Script{Name: "rate-limit-recovery", Default: testkit.Reply{Raw: "wire/openai_responses/stream/text_basic.sse"}})
			var callsA, callsB atomic.Int32
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if callsA.Add(1) == 1 {
					if queued {
						// Register the earlier waiter before replying, so the retry probes
						// an unoccupied slot with a real competing Redis FIFO member.
						queue, supported := cache.(scheduler.OrderedProviderWaitQueue)
						if !supported {
							t.Error("fixture requires FIFO queue")
							return
						}
						ok, err := queue.EnqueueProviderWait(r.Context(), id, "earlier", 2, 3*time.Second)
						if err != nil || !ok {
							t.Errorf("enqueue: allowed=%t err=%v", ok, err)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"temporarily busy"}}`)
					return
				}
				healthy.ServeHTTP(w, r)
			}))
			t.Cleanup(first.Close)
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				callsB.Add(1)
				healthy.ServeHTTP(w, r)
			}))
			t.Cleanup(peer.Close)
			credentials := map[string]any{"pool_mode": true, "pool_mode_retry_count": 1, "pool_mode_retry_status_codes": []any{float64(429)}}
			providers := []labProvider{
				{ID: id, Platform: "openai", Model: "gpt-5", BaseURL: first.URL, Concurrency: 1, Priority: 1, Credentials: credentials, EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}},
				{ID: id + 1, Platform: "openai", Model: "gpt-5", BaseURL: peer.URL, Concurrency: 1, Priority: 2, Credentials: credentials, EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}},
			}
			gw := httptest.NewServer(newProtocolLabRouter(t, labOptions{ConcurrencyCache: cache, MaxProviderSwitches: 1, Providers: providers}))
			t.Cleanup(gw.Close)
			require.NoError(t, sendAdmissionProbe(t.Context(), gw.URL, "retry-account"))
			if queued {
				require.EqualValues(t, 1, callsA.Load())
				require.EqualValues(t, 1, callsB.Load())
				count, err := cache.GetProviderWaitingCount(t.Context(), id)
				require.NoError(t, err)
				require.Equal(t, 1, count)
			} else {
				require.EqualValues(t, 2, callsA.Load())
				require.Zero(t, callsB.Load())
			}
		})
	}
}
