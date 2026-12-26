package httpapi

import (
	"context"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	response "github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// management_refresh.go handles administrator refresh and credential
// callbacks. Existing interactive authorization flows submit platform-specific
// configuration. A keyed Revive callback instead proves its complete OpenAI
// membership and receives the original provider identifier. Its authorization
// material stays out of the saved idempotency response.
//
// The route template is shared across all providers, so the request fingerprint
// must include the numeric path ID. Checking the current membership before
// replay prevents an acknowledgement for a provider that has disappeared or
// been rebound since the original request. The writer repeats the identity
// check under the provider lock before applying any credential patch.

// ApplyOAuthCredentialsRequest carries required authorization values and
// optional Extra updates from reauthorization.
type ApplyOAuthCredentialsRequest struct {
	Type        string         `json:"type" binding:"required,oneof=oauth setup-token"` // replacement authorization kind
	Credentials map[string]any `json:"credentials" binding:"required"`                  // exchanged authorization values
	// Extra supplies a selected patch after the credential update. ManagedRefreshService
	// merges these values separately, retaining unrelated stored configuration when
	// the patch is absent.
	Extra map[string]any `json:"extra"` // additional reauthorization settings
}

// Refresh loads a provider before managed credential exchange and returns the
// resulting runtime view. Every lookup failure returns 404; the missing-project
// warning instead produces the dedicated message and warning response.
// POST /api/v1/admin/providers/:id/refresh
func (h *ManagementHandler) Refresh(c *gin.Context) {
	providerID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid provider ID")
		return
	}

	// Provider lookup failures return 404.
	provider, err := h.adminService.GetProvider(c.Request.Context(), providerID)
	if err != nil {
		response.NotFound(c, "Provider not found")
		return
	}

	updatedProvider, warning, err := h.managed.Refresh(c.Request.Context(), provider)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	if warning == "missing_project_id_temporary" {
		response.Success(c, gin.H{
			"message": "Token refreshed successfully, but project_id could not be retrieved (will retry automatically)",
			"warning": "missing_project_id_temporary",
		})
		return
	}

	response.Success(c, h.presenter.Present(c.Request.Context(), updatedProvider))
}

// ApplyOAuthCredentials updates an existing provider selected by path ID.
// The keyed OpenAI callback takes a credential-only path. Both its initial
// acknowledgement and its replay expose just the confirmed provider ID.
// Other interactive authorization requests retain their provider presentation.
//
// Strict binding errors use fixed text because invalid input can include
// credentials or arbitrary field names. Lookups distinguish an absent row
// from a transient storage failure before the idempotency coordinator admits
// the request or returns a stored result.
// @project-doc docs/interfaces/http_api.md#provider_relogin
// POST /api/v1/admin/providers/:id/apply-oauth-credentials
func (h *ManagementHandler) ApplyOAuthCredentials(c *gin.Context) {
	providerID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || providerID <= 0 {
		response.BadRequest(c, "Invalid provider ID")
		return
	}
	var req ApplyOAuthCredentialsRequest
	if err := response.BindJSONStrict(c, &req); err != nil {
		response.BadRequest(c, "Invalid OAuth credential request")
		return
	}
	ctx := c.Request.Context()
	existing, err := h.adminService.GetProvider(ctx, providerID)
	if apperror.IsNotFound(err) || err == nil && existing == nil {
		response.ErrorFrom(c, apperror.NotFound("RELOGIN_PROVIDER_NOT_FOUND", "original provider not found"))
		return
	}
	if err != nil {
		response.ErrorFrom(c, apperror.ServiceUnavailable("PROVIDER_READ_FAILED", "could not read provider"))
		return
	}
	if existing.ID != providerID {
		response.ErrorFrom(c, apperror.Conflict("IDENTITY_MISMATCH", "provider does not match the requested ID"))
		return
	}

	input := providercore.ManagedReauthorizationInput{Type: req.Type, Credentials: req.Credentials, Extra: req.Extra}
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if key != "" && (existing.Platform == providercore.PlatformOpenAI || req.Credentials["chatgpt_account_id"] != nil || req.Credentials["chatgpt_user_id"] != nil) {
		update, err := providercore.NewReloginCredentialUpdate(existing, input, key)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		// Include the path ID in the fingerprint. Persisting only this ID on
		// success prevents both first responses and replays from carrying tokens.
		payload := gin.H{"provider_id": providerID, "request": req}
		h.ExecuteAdminIdempotentJSON(c, "admin.providers.apply_oauth_credentials", payload, h.DefaultWriteIdempotencyTTL(), func(ctx context.Context) (any, error) {
			id, err := h.managed.ApplyRelogin(ctx, existing, update)
			if err != nil {
				return nil, err
			}
			return gin.H{"id": id}, nil
		})
		return
	}
	updated, err := h.managed.Reauthorize(ctx, existing, input)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if updated == nil || updated.ID != providerID {
		response.ErrorFrom(c, apperror.Conflict("IDENTITY_MISMATCH", "authorization returned an unexpected provider"))
		return
	}
	response.Success(c, h.presenter.Present(ctx, updated))
}
