package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// rejectedProviderQueueCache models an occupied provider whose final queue
// position was taken after the selector returned its wait plan.
type rejectedProviderQueueCache struct {
	scheduler.ConcurrencyCache // unused operations require no fixture behavior
}

// TestSelectedProviderSlotOwnsOnlyAcquiredResource supplies an already acquired
// selection with a release counter and no sticky service. The acquired hook
// runs once and repeated returned releases invoke underlying cleanup once.
func TestSelectedProviderSlotOwnsOnlyAcquiredResource(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	var released atomic.Int32
	acquired := 0
	hooks := ProviderSlotHooks{Acquired: func(*gin.Context) { acquired++ }, CapacityLimited: func(*gin.Context) { t.Fatal("unexpected capacity failure") }}
	started := false
	release, ok, err := AcquireSelectedProviderSlot(c, nil, "session", &SelectedProviderSlot{ProviderID: 12, Acquired: true, ReleaseFunc: func() { released.Add(1) }}, false, &started, zap.NewNop(), func(int, string, string, string) { t.Fatal("unexpected HTTP error") }, nil, nil, hooks)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 1, acquired)
	require.Zero(t, released.Load())
	release()
	release()
	require.EqualValues(t, 1, released.Load())
}

// TestSelectedProviderSlotMissingWaitPlanKeepsErrorShape supplies a selection
// with no acquired slot or wait plan. It requires the capacity observation and
// unchanged 503 error category, message and empty code.
func TestSelectedProviderSlotMissingWaitPlanKeepsErrorShape(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	limited := false
	status := 0
	kind, message := "", ""
	started := false
	release, ok, err := AcquireSelectedProviderSlot(c, nil, "", &SelectedProviderSlot{ProviderID: 12}, false, &started, zap.NewNop(), func(s int, k, code, m string) { status = s; kind = k; message = m; require.Empty(t, code) }, nil, nil, ProviderSlotHooks{Acquired: func(*gin.Context) { t.Fatal("unexpected acquired") }, CapacityLimited: func(*gin.Context) { limited = true }})
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, release)
	require.True(t, limited)
	require.Equal(t, 503, status)
	require.Equal(t, "api_error", kind)
	require.Equal(t, "No available providers", message)
}

// AcquireProviderSlot reports occupied capacity without creating owned resources.
func (*rejectedProviderQueueCache) AcquireProviderSlot(context.Context, int64, int, string) (bool, error) {
	return false, nil
}

// IncrementProviderWaitCount rejects admission without incrementing a shared counter.
func (*rejectedProviderQueueCache) IncrementProviderWaitCount(context.Context, int64, int) (bool, error) {
	return false, nil
}

// TestSelectedProviderQueueFullDefersHTTPError reproduces queue admission losing
// a race after selection. The helper leaves the response unwritten so the
// execution loop can select another account before choosing a final status.
func TestSelectedProviderQueueFullDefersHTTPError(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	service := scheduler.NewConcurrencyService(&rejectedProviderQueueCache{})
	concurrency := NewConcurrencyHelper(service, SSEPingFormatNone, 0)
	started := false
	selection := &SelectedProviderSlot{ProviderID: 12, WaitPlan: &scheduler.ProviderWaitPlan{
		ProviderID: 12, MaxConcurrency: 1, MaxWaiting: 1, Timeout: time.Second,
	}}
	writeError := func(status int, _, _, message string) {
		c.JSON(status, gin.H{"message": message})
	}
	release, acquired, err := AcquireSelectedProviderSlot(c, nil, "", selection, false, &started, zap.NewNop(), writeError, concurrency, nil, ProviderSlotHooks{
		Acquired:        func(*gin.Context) { t.Fatal("unexpected admission") },
		CapacityLimited: func(*gin.Context) {},
	})
	var queueFull *scheduler.WaitQueueFullError
	require.ErrorAs(t, err, &queueFull)
	require.Equal(t, "provider", queueFull.SlotType)
	require.False(t, acquired)
	require.Nil(t, release)
	require.False(t, c.Writer.Written())
}
