package provider

// codex_invite_reset.go defines Codex invitation status, reset-credit details,
// and invitation and consumption result values.
// Codex invitation eligibility and reset-credit availability are reported
// separately so an unavailable invitation entry point can coexist with usable
// credits. Optional upstream reward fields retain presence, and raw objects
// accompany normalized display fields for account operations and diagnostics.

// CodexInviteResetStatus combines invitation-query availability, reward hints,
// and existing reset credits. Raw maps remain borrowed from client responses;
// callers keep them stable or copy supported values before independently
// editing the display data.
type CodexInviteResetStatus struct {
	AvailableInvites *int     `json:"available_invites"`
	ReferralKey      string   `json:"referral_key"`
	EligibilityRules []string `json:"eligibility_rules,omitempty"`
	// ShouldShow 表示上游当前是否开放此邀请活动。
	ShouldShow *bool `json:"should_show,omitempty"`
	// GrantAction is trimmed converted reward-action text. GrantType combines
	// it with HasRewards, while this field remains available for administrator
	// diagnostics.
	GrantAction string `json:"grant_action,omitempty"`
	// GrantAmount retains a converted upstream reward amount when its key is
	// present. Missing key yields nil; present unsupported or nil input becomes
	// zero.
	GrantAmount *int `json:"grant_amount,omitempty"`
	// HasRewards preserves bool or string presence; other types yield nil.
	// Explicit false overrides recognized reward actions when GrantType is
	// selected.
	HasRewards *bool `json:"has_rewards,omitempty"`
	// GrantType is the administrator reward enum selected from HasRewards and
	// GrantAction. Explicit no-reward input wins; unresolved actions become
	// unknown.
	GrantType string `json:"grant_type,omitempty"`
	// InviteAvailable reports whether both invitation eligibility/rule queries
	// succeeded. It describes query availability and does not validate each
	// requested invitation.
	InviteAvailable bool `json:"invite_available"`
	// InviteUnavailableReason records the stable availability code when either
	// invitation request fails, while existing credit queries can still succeed.
	InviteUnavailableReason string `json:"invite_unavailable_reason,omitempty"`
	// InviteUnavailableMessage is a nonfatal explanation displayed to the administrator.
	InviteUnavailableMessage string                   `json:"invite_unavailable_message,omitempty"`
	RequiresConsent          bool                     `json:"requires_consent"`
	AvailableCount           int                      `json:"available_count"`
	Credits                  []CodexInviteResetCredit `json:"credits"`
}

// CodexInviteResetCredit carries normalized display metadata for one
// identified upstream credit.
type CodexInviteResetCredit struct {
	ID          string `json:"id"`
	Status      string `json:"status,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	ResetType   string `json:"reset_type,omitempty"`
	GrantedAt   string `json:"granted_at,omitempty"`
	ExpiresAt   string `json:"expires_at,omitempty"`
}

// CodexInviteRequest 记录管理员选择的活动、收件人和本次发送的同意状态。
type CodexInviteRequest struct {
	Emails    []string `json:"emails" binding:"required,min=1,max=5,dive,required,max=254"`
	ProgramID string   `json:"program_id" binding:"required,max=64"`
	Confirmed bool     `json:"confirmed"`
}

// CodexInviteResetInviteResult reports upstream invitation outcomes and
// retains their raw response.
type CodexInviteResetInviteResult struct {
	SentCount    int      `json:"sent_count"`
	FailedEmails []string `json:"failed_emails,omitempty"`
}

// CodexInviteResetConsumeResult associates consumption with its generated
// redeem request and remaining credits.
type CodexInviteResetConsumeResult struct {
	Code            string `json:"code,omitempty"`
	CreditID        string `json:"credit_id,omitempty"`
	RedeemRequestID string `json:"redeem_request_id"`
	WindowsReset    int    `json:"windows_reset"`
	AvailableCount  *int   `json:"available_count,omitempty"`
}
