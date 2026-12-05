package provider

import (
	"context"
	"crypto/sha256"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// openai_quota_replacement.go carries the failed OAuth account's identity
// through the one selection that may replace it. The request loop controls
// eligibility to replay and retains the first failure. Selectors use their
// normal group and model checks alongside this additional identity policy.
//
// Provider IDs and explicit account metadata can rule out an alias before
// capacity is claimed. Credential digests cover duplicate records whose
// account metadata is absent or differs. Lightweight scheduler records may
// omit those credentials, so the same check also applies to full records
// during execution revalidation. The context retains digests and account
// identifiers for selection without storing an extra copy of raw tokens.

// openAIQuotaOwnerKey identifies selection-scoped OAuth account ownership evidence.
type openAIQuotaOwnerKey struct{}

// openAIQuotaOwner captures the identities available on the failed execution record.
type openAIQuotaOwner struct {
	providerID   int64             // failed provider identifier
	accountID    string            // upstream ChatGPT account identifier
	userID       string            // upstream ChatGPT user identifier
	accessToken  [sha256.Size]byte // access token digest
	refreshToken [sha256.Size]byte // refresh token digest
}

// WithOpenAIQuotaReplacement restricts one selection to another OpenAI OAuth
// account. Pass the failed execution record before releasing its attempt state.
// The derived context is for backup selection and must not be reused for
// subsequent ordinary retries.
func WithOpenAIQuotaReplacement(ctx context.Context, failed *ExecutionProvider) context.Context {
	value := failed.View()
	return context.WithValue(ctx, openAIQuotaOwnerKey{}, openAIQuotaOwner{
		providerID:   value.ID,
		accountID:    strings.TrimSpace(value.GetChatGPTAccountID()),
		userID:       strings.TrimSpace(value.GetCredential("chatgpt_user_id")),
		accessToken:  quotaTokenDigest(value.GetOpenAIAccessToken()),
		refreshToken: quotaTokenDigest(value.GetOpenAIRefreshToken()),
	})
}

// OpenAIQuotaReplacementActive reports whether selection is restricted to a
// different OAuth account. Snapshot readers use the result to load identity
// evidence only for requests that are actually considering a quota replacement.
func OpenAIQuotaReplacementActive(ctx context.Context) bool {
	_, restricted := ctx.Value(openAIQuotaOwnerKey{}).(openAIQuotaOwner)
	return restricted
}

// OpenAIQuotaReplacementAllowed checks whether the candidate can back up the
// failed account. Ordinary selection has no extra restriction. A recovery
// candidate must be an independent OpenAI OAuth record with no matching
// identity evidence. Call again after loading complete credentials so stale
// or lightweight metadata does not authorize a known alias.
func OpenAIQuotaReplacementAllowed(ctx context.Context, value *provider.Record) bool {
	if ctx == nil {
		return true
	}
	owner, restricted := ctx.Value(openAIQuotaOwnerKey{}).(openAIQuotaOwner)
	if !restricted {
		return true
	}
	if value == nil || !value.IsOpenAIOAuth() || value.IsShadow() || value.IsOpenAIPersonalAccessToken() || value.ID == owner.providerID {
		return false
	}
	accountID := strings.TrimSpace(value.GetChatGPTAccountID())
	userID := strings.TrimSpace(value.GetCredential("chatgpt_user_id"))
	// An account match remains ambiguous if either record lacks the user ID.
	// Within a shared workspace, two distinct known users may own separate credentials.
	if owner.accountID != "" && owner.accountID == accountID && (owner.userID == "" || userID == "" || owner.userID == userID) {
		return false
	}
	if (owner.accountID == "" || accountID == "") && owner.userID != "" && owner.userID == userID {
		return false
	}
	return (owner.accessToken == [sha256.Size]byte{} || owner.accessToken != quotaTokenDigest(value.GetOpenAIAccessToken())) &&
		(owner.refreshToken == [sha256.Size]byte{} || owner.refreshToken != quotaTokenDigest(value.GetOpenAIRefreshToken()))
}

// quotaTokenDigest hashes a known token for in-memory equivalence checks.
// An empty token uses a zero sentinel so incomplete records cannot appear to
// share a credential solely because both omit it.
func quotaTokenDigest(token string) [sha256.Size]byte {
	if token == "" {
		return [sha256.Size]byte{}
	}
	return sha256.Sum256([]byte(token))
}
