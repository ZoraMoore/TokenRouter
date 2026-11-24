package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/provider"
	response "github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// codex_invite_reset.go exposes Codex invitation status, invitation sending,
// and reset-credit consumption over HTTP.
// Codex invitation eligibility and reset-credit consumption have different
// upstream operations and outcomes. Administrator handlers parse the provider
// identifier first, bind operation-specific input and pass domain failures
// through the shared error mapping before returning the service result.

// CodexInviteResetCommands supplies invitation status, invitation sending and
// reset-credit consumption operations.
type CodexInviteResetCommands interface {
	// GetStatus prepares provider credentials and reads invitation eligibility and
	// reset-credit observations. Eligibility failure can disable invitation while
	// other credit queries continue; the result summarizes each available upstream
	// observation.
	GetStatus(context.Context, int64) (*provider.CodexInviteResetStatus, error)
	SendInvite(context.Context, int64, provider.CodexInviteRequest) (*provider.CodexInviteResetInviteResult, error)
	Consume(context.Context, int64, string) (*provider.CodexInviteResetConsumeResult, error)
}

// CodexInviteResetHandler binds administrator requests to provider invitation
// and reset-credit operations.
type CodexInviteResetHandler struct {
	service CodexInviteResetCommands // borrowed invitation reset use case
}

// NewCodexInviteResetHandler 创建 Codex 邀请重置管理处理器。
func NewCodexInviteResetHandler(service CodexInviteResetCommands) *CodexInviteResetHandler {
	return &CodexInviteResetHandler{service: service}
}

// GetStatus returns invitation eligibility and available reset-credit
// observations for a decimal provider identifier. Path parsing and use-case
// failures end the request before the status result is encoded.
func (h *CodexInviteResetHandler) GetStatus(c *gin.Context) {
	providerID, ok := parseCodexInviteResetProviderID(c)
	if !ok {
		return
	}
	result, err := h.service.GetStatus(c.Request.Context(), providerID)
	if response.ErrorFrom(c, err) {
		return
	}
	response.Success(c, result)
}

// codexInviteResetConsumeRequest documents the optional reset-credit selection
// accepted by Consume. The handler decodes a strict object so explicit nulls and
// unknown fields cannot trigger consumption.
type codexInviteResetConsumeRequest struct {
	CreditID string `json:"credit_id,omitempty"` // optional upstream credit identifier
}

// SendInvite binds a required email collection and requests invitations for the
// path-selected provider. The use case validates addresses and upstream
// eligibility, and this handler returns its result with the shared response
// envelope.
func (h *CodexInviteResetHandler) SendInvite(c *gin.Context) {
	providerID, ok := parseCodexInviteResetProviderID(c)
	if !ok {
		return
	}
	var req provider.CodexInviteRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if err := response.BindJSONStrict(c, &req); err != nil {
		response.BadRequest(c, "Invalid request")
		return
	}
	result, err := h.service.SendInvite(c.Request.Context(), providerID, req)
	if response.ErrorFrom(c, err) {
		return
	}
	response.Success(c, result)
}

// Consume binds an optional reset-credit ID and delegates its consumption for
// the path-selected provider. An empty identifier lets upstream choose a
// credit; use-case failures are returned before success encoding.
func (h *CodexInviteResetHandler) Consume(c *gin.Context) {
	providerID, ok := parseCodexInviteResetProviderID(c)
	if !ok {
		return
	}
	// 空对象让上游选择一次可用机会。显式的空值和未知字段不能触发消费。
	var req map[string]any
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if err := response.BindJSONStrict(c, &req); err != nil || req == nil || len(req) > 1 {
		response.BadRequest(c, "Invalid request")
		return
	}
	var creditID string
	if len(req) == 1 {
		creditID, ok = req["credit_id"].(string)
		if !ok || strings.TrimSpace(creditID) == "" || len(creditID) > 256 {
			response.BadRequest(c, "Invalid request")
			return
		}
	}
	result, err := h.service.Consume(c.Request.Context(), providerID, creditID)
	if response.ErrorFrom(c, err) {
		return
	}
	response.Success(c, result)
}

// parseCodexInviteResetProviderID parses the decimal path identifier and
// reports whether binding can continue. Parse failures write 400 and return
// false; zero or negative parsed values reach service validation unchanged.
func parseCodexInviteResetProviderID(c *gin.Context) (int64, bool) {
	c.Header("Cache-Control", "private, no-store")
	providerID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || providerID <= 0 {
		response.BadRequest(c, "Invalid provider ID")
		return 0, false
	}
	return providerID, true
}
