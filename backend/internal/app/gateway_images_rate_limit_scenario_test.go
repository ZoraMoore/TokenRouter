package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// gateway_images_rate_limit_scenario_test.go drives Images HTTP requests through
// application routing, provider selection, media retries, and real local HTTP
// exchanges. Two upstream accounts expose actual dispatch order, while a
// capacity fixture records physical ownership to distinguish rate limits from
// local slot refusal and prevent reuse of a released execution lease.

// This assertion keeps the test's physical capacity fixture assignable to the
// production scheduler cache interface used by the application router.
var _ scheduler.ConcurrencyCache = (*imageRetryCapacity)(nil)

// imageRetryCapacity tracks one request's ordinary provider memberships.
// Its mutex coordinates the HTTP exchange and synchronous admission callbacks.
type imageRetryCapacity struct {
	fakeConcurrencyCache                // unchanged user and statistics admission
	mu                   sync.Mutex     // protects physical provider memberships
	held                 map[int64]bool // provider occupancy visible to transport
	grants               map[int64]int  // number of distinct physical grants
	busyAfterFirst       bool           // model another request winning A before replay
}

// AcquireProviderSlot grants free capacity unless the scripted competitor owns A.
// Each successful grant receives a matching explicit release before retry selection.
func (c *imageRetryCapacity) AcquireProviderSlot(_ context.Context, id int64, _ int, _ string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held[id] || c.busyAfterFirst && id == 1 && c.grants[id] > 0 {
		return false, nil
	}
	c.held[id] = true
	c.grants[id]++
	return true, nil
}

// ReleaseProviderSlot removes only the physical membership held by this fixture.
// Release happens before the media loop reports failure or attempts another account.
func (c *imageRetryCapacity) ReleaseProviderSlot(_ context.Context, id int64, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.held, id)
	return nil
}

// TestImagesHTTP429UsesOriginalAccountUntilLocallyBusy runs the actual Images
// handler against two loopback upstreams. A throttle retries A, sustained
// throttling ends on A, and only a confirmed local refusal permits B.
func TestImagesHTTP429UsesOriginalAccountUntilLocallyBusy(t *testing.T) {
	for _, scenario := range []string{"success", "persistent", "busy", "retry_after"} {
		t.Run(scenario, func(t *testing.T) {
			capacity := &imageRetryCapacity{held: map[int64]bool{}, grants: map[int64]int{}, busyAfterFirst: scenario == "busy"}
			var mu sync.Mutex
			var calls []int64
			upstream := func(id int64) *httptest.Server {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					calls = append(calls, id)
					count := len(calls)
					mu.Unlock()
					capacity.mu.Lock()
					held := capacity.held[id]
					capacity.mu.Unlock()
					if !held {
						t.Errorf("upstream account %d executed without a physical grant", id)
					}
					_, _ = io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", "application/json")
					if id == 1 && (count == 1 || scenario == "persistent" || scenario == "retry_after") {
						if scenario == "retry_after" {
							// The upstream delay must exceed the entire shared allowance
							// so this case still exits before dispatching a second attempt.
							w.Header().Set("Retry-After", fmt.Sprint(int((scheduler.AdmissionLimit+time.Second)/time.Second)))
						}
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"rate limited"}}`)
						return
					}
					_, _ = io.WriteString(w, `{"created":1,"data":[{"b64_json":"aGVsbG8="}]}`)
				}))
				t.Cleanup(server.Close)
				return server
			}
			a, b := upstream(1), upstream(2)
			creds := map[string]any{"pool_mode": true, "pool_mode_retry_count": 1, "pool_mode_retry_status_codes": []int{429}}
			lab := newProtocolLabRouter(t, labOptions{ConcurrencyCache: capacity, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations}, Providers: []labProvider{
				{ID: 1, Platform: "openai", BaseURL: a.URL, Model: "gpt-image-2", Priority: 0, Concurrency: 1, Credentials: creds, EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations}},
				{ID: 2, Platform: "openai", BaseURL: b.URL, Model: "gpt-image-2", Priority: 1, Concurrency: 1, Credentials: creds, EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations}},
			}})
			lab.group.AllowImageGeneration = true
			req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewBufferString(`{"model":"gpt-image-2","prompt":"draw","response_format":"b64_json"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer lab-api-key")
			response := httptest.NewRecorder()
			lab.ServeHTTP(response, req)
			want := []int64{1, 1}
			switch scenario {
			case "busy":
				want = []int64{1, 2}
			case "retry_after":
				want = []int64{1}
			}
			require.Equal(t, want, calls, fmt.Sprintf("response=%d %s", response.Code, response.Body.String()))
			if scenario == "persistent" || scenario == "retry_after" {
				require.Equal(t, http.StatusTooManyRequests, response.Code)
			} else {
				require.Equal(t, http.StatusOK, response.Code)
			}
			capacity.mu.Lock()
			defer capacity.mu.Unlock()
			require.Empty(t, capacity.held)
		})
	}
}
