package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
)

// TestOpenAIAccountQuotaReplayAllowed distinguishes self-contained text bodies
// from retained provider resources, continuation, and invalid JSON. Separate
// writer and Guardian checks protect already committed response ownership.
func TestOpenAIAccountQuotaReplayAllowed(t *testing.T) {
	const body = `{"input":[{"type":"message","content":"portable text"}],"tools":[{"type":"function","parameters":{"properties":{"file_id":{"type":"string"}}}}]}`
	for _, tc := range []struct {
		name    string             // replay constraint under test
		body    string             // admitted request bytes
		prepare func(*gin.Context) // optional request or writer preparation
		allowed bool               // expected replay decision
	}{
		{name: "portable", body: body, allowed: true},
		{name: "file", body: `{"input":[{"content":[{"type":"input_file","file_id":"file_account_local"}]}]}`},
		{name: "encrypted", body: `{"input":[{"type":"reasoning","encrypted_content":"opaque"}]}`},
		{name: "previous response", body: `{"previous_response_id":"resp_account_local","input":"continue"}`},
		{name: "image tool", body: `{"tools":[{"type":"image_generation"}],"input":"draw"}`},
		{name: "incomplete", body: `{"input":`},
		{name: "guardian", body: body, prepare: func(c *gin.Context) {
			c.Request = c.Request.WithContext(requeststate.WithGuardianParentAffinity(c.Request.Context(), requeststate.GuardianParentAffinity{CurrentSessionHash: "parent"}))
		}},
		{name: "already wrote an ID", body: body, prepare: func(c *gin.Context) {
			_, _ = c.Writer.WriteString(`data: {"type":"response.created","response":{"id":"resp_original"}}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", nil)
			if tc.prepare != nil {
				tc.prepare(c)
			}
			require.Equal(t, tc.allowed, OpenAIAccountQuotaReplayAllowed(c, []byte(tc.body)))
		})
	}
}
