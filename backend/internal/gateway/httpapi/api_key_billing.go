package httpapi

import (
	"math"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// api_key_billing.go reports token multipliers to downstream Sub2API clients.
// Gateway authentication identifies the payer and the key's bound groups.
// The request selects no model or provider, so the declaration covers
// balance rates and the daily peak window. A subscription plan or model card
// can price an individual request differently.
//
// One lookup supplies current group rates, display text and payer overrides
// for all eligible bindings. This keeps ordinary and expanded queries consistent
// after a rate edit while the authentication cache still holds an earlier rate.
// All groups use the same observation time for their peak windows.
// Results for several bindings stay separate so a client cannot mistake
// the first permitted prefix for a rate that applies to the whole key.

// keyBillingSchemaVersion identifies the response format for both single and
// composite key declarations.
const (
	keyBillingSchemaVersion = 1
)

// KeyBillingHandler reads token rate declarations without starting model execution.
type KeyBillingHandler struct {
	rates    billing.KeyBillingRateReader  // current group and payer rates
	prices   *routing.PricingConfigService // shared peak pricing policies
	calendar timezone.Calendar             // gateway billing timezone and clock
}

// NewKeyBillingHandler binds both required readers and the gateway calendar.
// Each poll reads stored multipliers independently of the completion caches
// and uses the same peak pricing source as settlement.
func NewKeyBillingHandler(
	rates billing.KeyBillingRateReader,
	prices *routing.PricingConfigService,
	calendar timezone.Calendar,
) *KeyBillingHandler {
	return &KeyBillingHandler{rates: rates, prices: prices, calendar: calendar}
}

// Billing writes the key's token rate declaration after gateway authentication.
// Team keys use the authenticated payer's overrides. Only the saved bindings
// determine which groups the client can query, even when the URL contains
// another group or user identifier.
//
// A key with several configured groups keeps its composite shape even if only
// one binding passes the current permissions and subscription checks. No
// permitted bindings yields a denial. A failed dependency read rejects the
// entire declaration so probes cannot save a partial or invented rate.
// @project-doc docs/interfaces/http_api.md#key_billing_probe
func (h *KeyBillingHandler) Billing(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	key, ok := keyhttp.GetAPIKeyFromContext(c)
	if !ok || key == nil || key.User == nil || key.User.ID <= 0 {
		keyhttp.AbortWithError(c, http.StatusUnauthorized, "INVALID_API_KEY", "Invalid API key")
		return
	}
	bindings := key.CompositeGroups
	if !key.IsComposite {
		if key.GroupID == nil {
			keyhttp.AbortWithError(c, http.StatusForbidden, "GROUP_REQUIRED", "Select a group for this API key")
			return
		}
		bindings = []apikey.APIKeyCompositeGroup{{GroupID: *key.GroupID, Group: key.Group}}
	}

	subscription, _ := SubscriptionFromContext(c)
	eligible := make([]apikey.APIKeyCompositeGroup, 0, len(bindings))
	groupIDs := make([]int64, 0, len(bindings))
	for _, binding := range bindings {
		if CompositeGroupAvailableToUser(key, subscription, binding.Group) && binding.Group.ID == binding.GroupID {
			eligible = append(eligible, binding)
			groupIDs = append(groupIDs, binding.GroupID)
		}
	}
	if h == nil || h.rates == nil {
		abortKeyBillingUnavailable(c)
		return
	}
	ctx := c.Request.Context()
	rates, err := h.rates.GetKeyGroupRates(ctx, key.User.ID, groupIDs)
	if err != nil {
		abortKeyBillingUnavailable(c)
		return
	}
	includeGroup := c.Query("include") == "group"
	now := h.calendar.Now()
	mappings := make([]gin.H, 0, len(groupIDs))
	for _, binding := range eligible {
		// A group can become exclusive while the authenticated view is cached.
		// Recheck the current visibility before returning any prices or names.
		rate, ok := rates[binding.GroupID]
		if !ok || !key.User.CanBindGroup(binding.GroupID, rate.IsExclusive) {
			continue
		}
		settings, snapshot := h.prices.GroupBillingSettingsSnapshot(ctx, binding.GroupID)
		// A failed snapshot load also returns default settings. Reporting those
		// defaults would falsely tell the probe that peak pricing is disabled.
		info := tokenBillingInfo(rate, settings, now)
		if snapshot == 0 || info == nil {
			abortKeyBillingUnavailable(c)
			return
		}
		if includeGroup {
			info["group_name"] = rate.Name
			info["group_description"] = rate.Description
		}
		if len(bindings) == 1 {
			c.JSON(http.StatusOK, info)
			return
		}
		mappings = append(mappings, gin.H{
			"prefix":   binding.Prefix,
			"group_id": binding.GroupID,
			"billing":  info,
		})
	}
	if len(mappings) == 0 {
		keyhttp.AbortWithError(c, http.StatusForbidden, "GROUP_NOT_ALLOWED", "No group is available for this API key")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"object":         "sub2api.composite_key_billing",
		"schema_version": keyBillingSchemaVersion,
		"mode":           "multi_group",
		"mappings":       mappings,
	})
}

// abortKeyBillingUnavailable rejects the complete declaration without exposing
// storage errors or publishing a partial list of group prices.
func abortKeyBillingUnavailable(c *gin.Context) {
	keyhttp.AbortWithError(c, http.StatusServiceUnavailable, "BILLING_UNAVAILABLE", "Billing information is unavailable")
}

// tokenBillingInfo reports the payer's ordinary and peak-adjusted token rates.
// The group must be authorized and now must use the billing timezone. The
// resolved rate stays independent of the time of day so clients can retain
// the configured base while a peak window is active.
//
// The observation time marks the same instant in UTC. When peak pricing is
// enabled, clients also receive the configured window and the factor actually
// applied at that instant, including a factor of one outside the window.
// Invalid rates or windows return nil so callers can reject the whole response.
func tokenBillingInfo(rate billing.KeyGroupRate, settings pricing.BillingSettings, now time.Time) gin.H {
	info := gin.H{
		"object":                "sub2api.key_billing",
		"schema_version":        keyBillingSchemaVersion,
		"billing_scope":         "token",
		"group_rate_multiplier": rate.GroupRate,
		"peak_rate_enabled":     settings.PeakRateEnabled,
		"observed_at":           now.UTC(),
	}
	// Presence distinguishes an explicit override from inheritance even when
	// both numbers match. An RPM-only override has a null rate.
	resolved := rate.GroupRate
	if rate.UserRate != nil {
		resolved = *rate.UserRate
		info["user_rate_multiplier"] = resolved
	}
	peak := settings.PeakMultiplierAt(now)
	effective := resolved * peak
	// PostgreSQL numeric columns accept NaN. Reject invalid multipliers before
	// Gin commits a successful status that JSON encoding cannot complete.
	if !validTokenMultiplier(rate.GroupRate) || !validTokenMultiplier(resolved) || !validTokenMultiplier(effective) {
		return nil
	}
	info["resolved_rate_multiplier"] = resolved
	info["effective_rate_multiplier"] = effective
	if settings.PeakRateEnabled {
		// Probes may apply the advertised window later, even when the current
		// observation falls outside it and the applied factor is one.
		if !validTokenMultiplier(settings.PeakRateMultiplier) ||
			routing.ValidatePeakRateConfig(true, settings.PeakStart, settings.PeakEnd, settings.PeakRateMultiplier) != nil {
			return nil
		}
		info["peak_start"] = settings.PeakStart
		info["peak_end"] = settings.PeakEnd
		info["peak_rate_multiplier"] = settings.PeakRateMultiplier
		info["applied_peak_multiplier"] = peak
		info["timezone"] = now.Location().String()
	}
	return info
}

// validTokenMultiplier accepts finite nonnegative factors, including free periods.
func validTokenMultiplier(value float64) bool {
	return value >= 0 && value <= math.MaxFloat64
}
