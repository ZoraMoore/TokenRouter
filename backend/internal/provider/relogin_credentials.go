package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/provider/operation"
)

// relogin_credentials.go binds credential callbacks to their original OpenAI
// workspace and separates token publication from recovery of a 401. The
// callback owns only authorization fields. A provider can accumulate costs,
// change proxies or receive a new model mapping while the remote login runs.
// Comparing just the OAuth generation lets those independent changes survive.
//
// A receipt couples the callback key and payload to the version actually
// stored. It contains digests only. Under the provider lock a repeated
// callback can acknowledge that version without writing it again. Another
// authorization or a changed incident prevents the old job from clearing
// a later failure, even if the email and workspace still match.

// ReloginReceipt records one accepted callback without storing its credentials.
type ReloginReceipt struct {
	KeyHash     string `json:"key_hash"`     // hashed callback key
	PayloadHash string `json:"payload_hash"` // canonical request digest
	Version     string `json:"version"`      // committed OAuth generation
}

// ReloginCredentialUpdate is a checked, credential-only request for one row.
// Its private fields prevent storage callers from constructing arbitrary patches.
type ReloginCredentialUpdate struct {
	target      ReviveAccountIdentity // selected account identity
	expected    string                // observed authorization digest
	patch       map[string]any        // allowed OAuth fields
	keyHash     string                // hashed callback key
	payloadHash string                // hashed callback payload
}

// ReloginCredentialWriter commits a conditional credential patch and its receipt.
type ReloginCredentialWriter interface {
	// ApplyReloginCredentials checks the provider and active operation under
	// lock before writing. It returns the original ID on success and never
	// admits an absent or reassigned provider.
	ApplyReloginCredentials(context.Context, ReloginCredentialUpdate) (int64, error)
	// RecoverRelogin rechecks the observed incident and applied grant under
	// the same provider lock. Call only after confirming the original
	// membership and the authorization result.
	RecoverRelogin(context.Context, ReloginCheckpoint) error
}

// newReloginCheckpoint freezes the current membership and the observed 401.
// Only a digest of each sensitive value is persisted. Other cooldowns
// remain independent and need no restoration snapshot.
func newReloginCheckpoint(record *Record) ReloginCheckpoint {
	return ReloginCheckpoint{
		ReviveAccountIdentity: reloginIdentity(record),
		Protocol:              ReloginProtocol,
		CredentialVersion:     reloginCredentialVersion(record),
		ErrorVersion:          reloginDigest(record.ErrorMessage),
		CooldownVersion:       reloginCooldownVersion(record),
	}
}

// reloginDigest returns a stable digest for private comparison data.
func reloginDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// reloginCredentialVersion identifies one OAuth grant independently of mutable
// routing settings. Each token and the local version stamp participates so a
// concurrent refresh supersedes the original job even within one workspace.
func reloginCredentialVersion(record *Record) string {
	parts := []string{
		record.GetCredential("access_token"), record.GetCredential("refresh_token"),
		record.GetCredential("id_token"), record.GetCredential("_token_version"),
		record.GetCredential("expires_at"), record.GetCredential("expires_in"),
		record.GetCredential("client_id"), record.GetCredential("organization_id"),
		record.GetCredential("plan_type"), record.GetCredential("subscription_expires_at"),
	}
	// Length-delimited string encoding prevents two different sets of token
	// values from comparing equal merely because their concatenated bytes match.
	raw, _ := json.Marshal(parts)
	return reloginDigest(string(raw))
}

// reloginCooldownVersion fingerprints only a recognized authentication pause.
// A later deadline or changed reason identifies a separate incident, even
// when the provider's persistent authentication message has stayed the same.
func reloginCooldownVersion(record *Record) string {
	if !HasMaintenance401Cooldown(record) {
		return ""
	}
	return reloginDigest(record.TempUnschedulableUntil.UTC().Format(time.RFC3339Nano) + "\n" + record.TempUnschedulableReason)
}

// matchesIncident checks the original persistent 401 before submission or recovery.
func (s ReloginCheckpoint) matchesIncident(record *Record) bool {
	return verifiedRelogin401(record) && reloginDigest(record.ErrorMessage) == s.ErrorVersion
}

// Recovery checks whether the locked provider still carries this operation's
// grant and incident. A previous recovery may have committed just before
// the worker stopped, so an active provider can have just the pause left.
//
// A different error or a newer credential version belongs to another
// operation. Leave that observation untouched. A temporary pause is cleared
// only when both its reason and deadline still identify the original 401.
// The administrative scheduling switch and quota windows never participate.
func (s ReloginCheckpoint) Recovery(current *Record) (clearError, clearCooldown bool, err error) {
	if !s.MatchesProvider(current) {
		return false, false, operation.Failure("IDENTITY_MISMATCH：原账号身份已改变，已停止认证恢复")
	}
	if s.Receipt == nil || s.Receipt.Version != reloginCredentialVersion(current) {
		return false, false, operation.Failure("SUPERSEDED：凭据已改变，已保留最新状态")
	}
	clearCooldown = s.CooldownVersion != "" && s.CooldownVersion == reloginCooldownVersion(current)
	if current.Status == StatusActive && current.ErrorMessage == "" {
		return false, clearCooldown, nil
	}
	if !s.matchesIncident(current) {
		return false, false, operation.Failure("SUPERSEDED：原认证错误已改变，已保留最新状态")
	}
	return true, clearCooldown, nil
}

// NewReloginCredentialUpdate checks the path identity and builds an allowlisted
// OAuth patch. The caller supplies a current provider and the callback's stable
// idempotency key. Only the access token and the complete membership are
// required from the authorization result. Optional fields remain unchanged
// when omitted.
//
// Identity fields prove ownership but never replace the stored binding.
// Invalid types, empty token strings and unknown business settings fail
// before storage. Timestamps accept integral JSON numbers and decimal strings
// so both supported OAuth expiration encodings survive the round trip.
func NewReloginCredentialUpdate(existing *Record, req ManagedReauthorizationInput, key string) (ReloginCredentialUpdate, error) {
	if strings.TrimSpace(key) == "" {
		return ReloginCredentialUpdate{}, apperror.BadRequest("RELOGIN_TARGET_REQUIRED", "idempotency key required")
	}
	update, err := openAICredentialPatch(existing, req)
	if err != nil {
		return ReloginCredentialUpdate{}, err
	}
	update.keyHash = reloginDigest(key)
	return update, nil
}

// openAICredentialPatch checks an OpenAI authorization result against the
// original workspace. Both interactive authorizations and Revive callbacks
// use this field selection, so omitting a callback header cannot change a
// bound provider's identity or overwrite unrelated routing settings.
//
// Only explicitly supplied grant fields enter the patch. Numeric lifetimes
// must represent positive integral seconds. The three identity values are
// compared with their existing counterparts and remain unchanged in storage.
func openAICredentialPatch(existing *Record, req ManagedReauthorizationInput) (ReloginCredentialUpdate, error) {
	var update ReloginCredentialUpdate
	if existing == nil {
		return update, apperror.NotFound("RELOGIN_PROVIDER_NOT_FOUND", "original provider not found")
	}
	if req.Type != ProviderTypeOAuth || existing.Platform != PlatformOpenAI || existing.Type != ProviderTypeOAuth || existing.IsCredentialShadow() {
		return update, apperror.Conflict("IDENTITY_MISMATCH", "expected an independent OpenAI OAuth provider")
	}
	target := reloginIdentity(&Record{ID: existing.ID, Credentials: req.Credentials})
	if target.ValidateBinding() != nil || reloginIdentity(existing).ValidateBinding() != nil {
		return update, apperror.BadRequest("RELOGIN_TARGET_REQUIRED", "complete original membership required")
	}
	if !target.MatchesProvider(existing) {
		return update, apperror.Conflict("IDENTITY_MISMATCH", "OAuth identity differs from the original provider")
	}
	if len(req.Extra) != 0 {
		return update, apperror.BadRequest("RELOGIN_INVALID_CREDENTIALS", "relogin cannot change provider settings")
	}
	patch := make(map[string]any)
	invalid := apperror.BadRequest("RELOGIN_INVALID_CREDENTIALS", "invalid or unsupported OAuth credential field")
	for field, value := range req.Credentials {
		switch field {
		case "email", "chatgpt_account_id", "chatgpt_user_id":
			continue
		case "access_token", "refresh_token", "id_token", "plan_type", "organization_id", "client_id", "subscription_expires_at":
			text, ok := value.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return update, invalid
			}
		case "expires_at", "expires_in":
			// Accept decimal seconds without coercing fractional values through
			// Record.GetCredential, which truncates floating-point values for display.
			raw, err := json.Marshal(value)
			if err != nil {
				return update, invalid
			}
			n, err := strconv.ParseInt(strings.Trim(string(raw), "\""), 10, 64)
			if err != nil || n <= 0 {
				return update, invalid
			}
		default:
			return update, invalid
		}
		patch[field] = value
	}
	if _, ok := patch["access_token"]; !ok {
		return update, invalid
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return update, invalid
	}
	return ReloginCredentialUpdate{
		target: target, expected: reloginCredentialVersion(existing), patch: patch,
		payloadHash: reloginDigest(string(raw)),
	}, nil
}

// String omits private OAuth material from log and test diagnostics.
func (ReloginCredentialUpdate) String() string { return "ReloginCredentialUpdate{redacted}" }

// GoString also protects diagnostic formatting that includes private struct fields.
func (u ReloginCredentialUpdate) GoString() string { return u.String() }

// ProviderID returns the original row selected for this credential patch.
func (u ReloginCredentialUpdate) ProviderID() int64 {
	return u.target.ProviderID
}

// Prepare verifies the freshly locked provider and any active relogin before
// returning the exact JSONB patch and its receipt. A nil patch acknowledges
// an already applied callback. A competing key cannot publish a second
// authorization under the same operation.
//
// The worker can still be waiting for the POST acknowledgement when the
// callback arrives. Both submission and polling allow the first write. Later
// stages permit only a verified replay. Standalone administrative callbacks
// retain the observed provider generation as their conditional write guard.
func (u ReloginCredentialUpdate) Prepare(current *Record, job *operation.Job, now time.Time) (map[string]any, *ReloginReceipt, error) {
	if !u.target.MatchesProvider(current) {
		return nil, nil, apperror.Conflict("IDENTITY_MISMATCH", "provider identity changed before credential update")
	}
	version := reloginCredentialVersion(current)
	superseded := apperror.Conflict("SUPERSEDED", "a newer credential update or authentication state takes precedence")
	if job != nil && u.keyHash == "" {
		if job.State == operation.Queued || job.State == operation.Running {
			return nil, nil, apperror.Conflict("ACCOUNT_BUSY", "provider already has an active operation")
		}
		// A separate interactive login cannot claim a previous job's receipt.
		// Only active jobs exclude this explicitly selected administrative change.
		job = nil
	}
	if job != nil {
		var state ReloginCheckpoint
		if job.Kind != operation.Relogin || json.Unmarshal(job.Data, &state) != nil || state.Protocol != ReloginProtocol {
			return nil, nil, apperror.Conflict("ACCOUNT_BUSY", "provider has an incompatible active operation")
		}
		if job.ProviderID != u.ProviderID() || state.ReviveAccountIdentity != u.target ||
			state.Key != "tokenrouter:"+job.ID+":relogin" || !reviveIDPattern.MatchString(state.AccountID) {
			return nil, nil, apperror.Conflict("RELOGIN_TARGET_CHANGED", "provider binding changed since admission")
		}
		if receipt := state.Receipt; receipt != nil {
			if receipt.KeyHash != u.keyHash || receipt.PayloadHash != u.payloadHash || receipt.Version != version {
				return nil, nil, superseded
			}
			return nil, receipt, nil
		}
		if job.State != operation.Running && job.State != operation.Queued ||
			job.Stage != reloginSubmit && job.Stage != reloginPoll || !now.Before(state.Deadline) ||
			state.CredentialVersion != version || !state.matchesIncident(current) {
			return nil, nil, superseded
		}
	}
	if version != u.expected {
		return nil, nil, superseded
	}
	patch := maps.Clone(u.patch)
	if job == nil && u.alreadyApplied(current) {
		return nil, nil, nil
	}
	// Readers compare millisecond token versions to evict stale local snapshots.
	// Consecutive authorizations during the same millisecond still need distinct versions.
	patch["_token_version"] = max(now.UnixMilli(), current.GetCredentialAsInt64("_token_version")+1)
	if job == nil {
		return patch, nil, nil
	}
	next := &Record{Credentials: maps.Clone(current.Credentials)}
	maps.Copy(next.Credentials, patch)
	return patch, &ReloginReceipt{KeyHash: u.keyHash, PayloadHash: u.payloadHash, Version: reloginCredentialVersion(next)}, nil
}

// alreadyApplied checks the requested scalar fields against stored values.
// Decimal JSON numbers can decode into different numeric Go types, so
// compare the credential reader's canonical representations.
func (u ReloginCredentialUpdate) alreadyApplied(current *Record) bool {
	requested := &Record{Credentials: u.patch}
	for field := range u.patch {
		if current.GetCredential(field) != requested.GetCredential(field) {
			return false
		}
	}
	return true
}

// ApplyRelogin commits an identity-checked callback and evicts the access
// token after persistence. Storage error details remain internal because a
// database driver can include credential values in a diagnostic. The public
// response contains only the verified original provider ID.
func (s *ManagedRefreshService) ApplyRelogin(ctx context.Context, current *Record, update ReloginCredentialUpdate) (int64, error) {
	if !update.target.MatchesProvider(current) {
		return 0, apperror.Conflict("IDENTITY_MISMATCH", "credential update target changed")
	}
	if s.options.Relogin == nil {
		return 0, apperror.ServiceUnavailable("RELOGIN_STORE_UNAVAILABLE", "credential update storage unavailable")
	}
	id, err := s.options.Relogin.ApplyReloginCredentials(ctx, update)
	if err != nil {
		if apperror.IsNotFound(err) || errors.Is(err, ErrProviderNotFound) {
			return 0, apperror.NotFound("RELOGIN_PROVIDER_NOT_FOUND", "original provider not found")
		}
		if apperror.IsBadRequest(err) || apperror.CategoryOf(err) == apperror.CategoryConflict {
			return 0, err
		}
		return 0, apperror.ServiceUnavailable("RELOGIN_WRITE_FAILED", "credential update could not be confirmed")
	}
	if id != update.ProviderID() {
		return 0, apperror.Conflict("IDENTITY_MISMATCH", "credential update returned an unexpected provider")
	}
	if s.options.Invalidate != nil {
		// The change is durable before eviction. A lost response or cache
		// error may retry this same receipt without rotating credentials again.
		if err := s.options.Invalidate(ctx, current); err != nil {
			return 0, apperror.ServiceUnavailable("RELOGIN_CACHE_FAILED", "credential cache refresh failed")
		}
	}
	return id, nil
}
