package mediaentry

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/media"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// openai_embeddings_test.go verifies terminal local capacity responses after candidate
// recovery is exhausted. The adapter presents provider queue rejection before
// upstream failure classification, keeping the HTTP status and machine-readable
// queue code available to clients without constructing an upstream attempt.

// TestEmbeddingRequestAdapterQueueFullResponse preserves the provider queue error format
// after replacement selection or the switch allowance is exhausted.
func TestEmbeddingRequestAdapterQueueFullResponse(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/test", nil)
	started := false
	adapter := &embeddingRequestAdapter{c: c, streamStarted: &started}
	adapter.renderFailure(&media.EmbeddingFailure{Stage: "capacity", Err: &scheduler.WaitQueueFullError{SlotType: "provider"}})
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Contains(t, rec.Body.String(), "gateway_queue_full")
}
