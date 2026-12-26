package provider

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// managed_reauthorization.go handles interactive administrator authorization.
// A bound OpenAI membership uses the same credential-only patch and original
// identity checks as a Revive callback. The interactive form also sends
// profile metadata. Retaining the provider's current Extra keeps those values
// from replacing business settings or recent consumption during login.
//
// Other platforms have distinct authorization formats. They merge credential
// settings, apply optional Extra updates and run their platform recovery.
// Those writes have separate outcomes, so a failed cleanup can leave an
// already committed grant in storage. An OpenAI authentication incident
// instead requires a matching grant and error before recovery.

// ManagedReauthorizationInput holds submitted type, credentials and Extra for
// administrative OAuth reauthorization.
type ManagedReauthorizationInput struct {
	// Type must match an OpenAI OAuth owner. Other platforms use the
	// requested authorization kind in their administrative update.
	Type string
	// Credentials carries the grant and any available account identifiers.
	// Platform sanitizers can remove temporary login material in place.
	Credentials map[string]any
	// Extra carries optional platform settings. A bound OpenAI provider keeps
	// its existing configuration. Other platforms can normalize this map in place.
	Extra map[string]any
}

// Reauthorize saves administrator-selected credentials on the supplied
// provider. A bound OpenAI account must prove the current membership even
// when an interactive client omits the external callback's idempotency key.
// Its credentials and any observed 401 are checked separately under lock.
//
// Other credential formats use the configuration patch followed by optional
// Extra and platform cleanup. Callers keep both input maps writable because
// sanitization can remove temporary sign-in material and deprecated keys.
// Failures in auxiliary cleanup retain earlier successful writes.
func (s *ManagedRefreshService) Reauthorize(ctx context.Context, existing *Record, req ManagedReauthorizationInput) (*Record, error) {
	if existing == nil {
		return nil, ErrProviderNotFound
	}
	providerID := existing.ID
	if existing.Platform == PlatformOpenAI {
		if req.Type != ProviderTypeOAuth || existing.Type != ProviderTypeOAuth || existing.IsCredentialShadow() {
			return nil, apperror.Conflict("IDENTITY_MISMATCH", "expected an OpenAI OAuth credential owner")
		}
		if existing.GetCredential("chatgpt_account_id") != "" || existing.GetCredential("chatgpt_user_id") != "" ||
			req.Credentials["chatgpt_account_id"] != nil || req.Credentials["chatgpt_user_id"] != nil {
			return s.reauthorizeOpenAI(ctx, existing, req)
		}
	}
	DiscardDeprecatedProviderExtra(req.Extra)
	if !existing.IsOAuth() {
		return nil, apperror.BadRequest("NOT_OAUTH", "cannot apply oauth credentials to non-OAuth provider")
	}
	if err := ValidateUpstreamRequestIDHeaderExtra(req.Extra); err != nil {
		return nil, err
	}

	// Remove temporary authentication inputs before patching credentials so
	// passwords, SSO and cookie material cannot become saved credentials while
	// unselected routing and error-rule settings remain intact.
	req.Credentials = SanitizeStoredCredentials(existing.Platform, req.Credentials)
	updatedProvider, err := s.options.Store.UpdateProvider(ctx, providerID, &UpdateProviderInput{
		Type:             req.Type,
		Credentials:      req.Credentials,
		PatchCredentials: true,
	})
	if err != nil {
		return nil, err
	}

	// Credential replacement has already succeeded before this independent Extra
	// merge. Log merge failure and continue later cleanup rather than treating the
	// saved tokens as rolled back.
	if len(req.Extra) > 0 {
		if extraErr := s.options.Store.UpdateProviderExtra(ctx, providerID, req.Extra); extraErr != nil {
			extraKeys := make([]string, 0, len(req.Extra))
			for k := range req.Extra {
				extraKeys = append(extraKeys, k)
			}
			s.options.Error("apply_oauth_credentials.update_extra_failed",
				"provider_id", providerID,
				"extra_keys", extraKeys,
				"err", extraErr,
			)
		}
	}

	// Reset Grok's reauthorization markers through another Extra call after saving
	// credentials. A failure is observed independently and does not discard the
	// successful replacement record.
	if existing.Platform == PlatformGrok {
		if clearErr := s.options.Store.UpdateProviderExtra(ctx, providerID, map[string]any{
			"grok_needs_reauth":        false,
			"grok_needs_reauth_reason": "",
			"grok_needs_reauth_at":     "",
		}); clearErr != nil {
			s.options.Warn("apply_oauth_credentials.clear_grok_reauth_failed",
				"provider_id", providerID,
				"err", clearErr,
			)
		}
	}

	// Health cleanup follows credential and Extra attempts. A successful nonnil
	// result becomes the response record; failure is logged and leaves the earlier
	// configuration result selected.
	if existing.Platform != PlatformOpenAI {
		if cleared, clearErr := s.options.Store.ClearProviderError(ctx, providerID); clearErr != nil {
			s.options.Warn("apply_oauth_credentials.clear_error_failed",
				"provider_id", providerID,
				"err", clearErr,
			)
		} else if cleared != nil {
			updatedProvider = cleared
		}
	}

	// Invalidate only after choosing the final response record and confirming
	// OAuth eligibility. Log a token-cache failure while retaining every earlier
	// successful administrative write.
	if s.options.Invalidate != nil && updatedProvider != nil && updatedProvider.IsOAuth() {
		if invalidateErr := s.options.Invalidate(ctx, updatedProvider); invalidateErr != nil {
			s.options.Warn("apply_oauth_credentials.invalidate_token_failed",
				"provider_id", providerID,
				"err", invalidateErr,
			)
		}
	}

	return updatedProvider, nil
}

// reauthorizeOpenAI verifies an interactive grant against the original
// provider before saving it. The user's selected configuration stays intact
// even when the authorization form also includes profile metadata. An active
// Revive job rejects this separate writer.
//
// Recovery follows a fresh read of the applied grant. If an administrator
// or another exchange changed it before that read, the original error
// remains untouched. A successful recovery still leaves quota windows,
// unrelated cooldowns and the scheduling switch in effect.
func (s *ManagedRefreshService) reauthorizeOpenAI(ctx context.Context, existing *Record, req ManagedReauthorizationInput) (*Record, error) {
	// The interactive form includes profile defaults that are independent
	// of the selected OAuth authorization. Retain the stored provider metadata.
	req.Extra = nil
	update, err := openAICredentialPatch(existing, req)
	if err != nil {
		return nil, err
	}
	id, err := s.ApplyRelogin(ctx, existing, update)
	if err != nil {
		return nil, err
	}
	current, err := s.options.Store.GetProvider(ctx, id)
	if err != nil {
		return nil, err
	}
	if !update.target.MatchesProvider(current) || !update.alreadyApplied(current) {
		return nil, apperror.Conflict("SUPERSEDED", "the stored authorization has changed")
	}
	if !verifiedRelogin401(existing) {
		return current, nil
	}
	// A matching interactive exchange supplies its own direct confirmation.
	// The recovery writer checks the current generation again before clearing.
	state := newReloginCheckpoint(existing)
	state.Receipt = &ReloginReceipt{Version: reloginCredentialVersion(current)}
	if err := s.options.Relogin.RecoverRelogin(ctx, state); err != nil {
		return nil, apperror.Conflict("RELOGIN_TARGET_CHANGED", "authentication recovery could not be confirmed")
	}
	return s.options.Store.GetProvider(ctx, id)
}
