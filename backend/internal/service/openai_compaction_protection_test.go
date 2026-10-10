package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 两种上游压缩项必须具有相同的首输出语义，空占位项不能提交当前尝试。
func TestOpenAICompactionProtectionFailureBeforeOutputRemainsRetryable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, itemType := range []string{"compaction", "compaction_summary"} {
		for _, passthrough := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/passthrough=%t", itemType, passthrough), func(t *testing.T) {
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/responses", nil)
				MarkOpenAINativeCompactionV2(c)
				account := &Account{ID: 7414, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
				body := fmt.Sprintf("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_private\"}}\n\n"+
					"data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":%q,\"id\":\"cmp_private\",\"status\":\"in_progress\"}}\n\n"+
					"data: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_private\",\"status\":\"failed\",\"error\":{\"code\":\"upstream_error\",\"type\":\"internal_error\",\"message\":\"response protection is unavailable\"}}}\n\n", itemType)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"X-Request-Id": []string{"private-attempt"}}, Body: io.NopCloser(strings.NewReader(body))}
				var err error
				if passthrough {
					_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				} else {
					_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				}
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Empty(t, rec.Body.String(), "失败尝试的压缩项和响应 ID 不得泄露到客户端")
				require.False(t, c.Writer.Written())
				require.Empty(t, rec.Header().Get("X-Request-Id"))
			})
		}
	}
}

// 真正的加密压缩内容仍需及时提交；之后的失败不可拼接另一个账号的响应。
func TestOpenAICompactionProtectionFailureAfterEncryptedOutputDoesNotRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, itemType := range []string{"compaction", "compaction_summary"} {
		t.Run(itemType, func(t *testing.T) {
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/responses", nil)
			MarkOpenAINativeCompactionV2(c)
			body := fmt.Sprintf("data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":%q,\"encrypted_content\":\"opaque-summary\"}}\n\n"+
				"data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"upstream_error\",\"type\":\"internal_error\",\"message\":\"response protection is unavailable\"}}}\n\n", itemType)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
			_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 7414, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
			require.Error(t, err)
			var failover *UpstreamFailoverError
			require.NotErrorAs(t, err, &failover)
			require.Contains(t, rec.Body.String(), "opaque-summary")
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.failed"`))
		})
	}
}
