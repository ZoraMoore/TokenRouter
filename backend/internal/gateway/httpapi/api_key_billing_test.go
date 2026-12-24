package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/testkit"
)

// keyBillingRows records each read and returns only requested group rates.
type keyBillingRows struct {
	rows    map[int64]billing.KeyGroupRate // current rates by group
	err     error                          // simulated read failure
	payerID int64                          // most recent payer ID
	groups  []int64                        // requested group IDs in order
	calls   int                            // total rate reads
}

// GetKeyGroupRates captures the authenticated selection for one synchronous
// request. Tests may replace rates between requests and inject an error to
// check that even a populated result is discarded on failure.
func (s *keyBillingRows) GetKeyGroupRates(_ context.Context, payerID int64, groups []int64) (map[int64]billing.KeyGroupRate, error) {
	s.calls++
	s.payerID = payerID
	s.groups = groups
	out := make(map[int64]billing.KeyGroupRate, len(groups))
	for _, id := range groups {
		if rate, ok := s.rows[id]; ok {
			out[id] = rate
		}
	}
	return out, s.err
}

// queryKeyBilling runs the handler with the supplied authenticated views.
// Omitting the key or subscription leaves its context entry absent so tests
// can exercise missing credentials and unavailable grants.
func queryKeyBilling(t *testing.T, handler *KeyBillingHandler, key *apikey.APIKey, subscription *billing.UserSubscription, query string, status int) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/sub2api/billing"+query, nil)
	if key != nil {
		c.Set(keyhttp.ContextKeyAPIKey, key)
	}
	if subscription != nil {
		c.Set(ContextKeySubscription, subscription)
	}
	handler.Billing(c)
	require.Equal(t, status, w.Code, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return body
}

// TestKeyBillingPayerRates polls one team key across live changes to group
// and user rates. Only the authenticated payer and binding may select prices,
// and an equal override remains distinguishable from inheritance.
func TestKeyBillingPayerRates(t *testing.T) {
	group := &routing.Group{ID: 7, Status: "active", RateMultiplier: 0.9}
	key := &apikey.APIKey{
		UserID: 11, User: &identity.User{ID: 12}, ActorUser: &identity.User{ID: 11},
		GroupID: &group.ID, Group: group, Key: "fixture-credential",
	}
	rate := billing.KeyGroupRate{GroupRate: 0.07, Name: "Basic", Description: "Default price"}
	store := &keyBillingRows{rows: map[int64]billing.KeyGroupRate{group.ID: rate}}
	prices := testkit.NewPricingConfigService(testkit.ConfigRows{}, nil)
	clock := timezone.NewCalendarWithClock(time.UTC, func() time.Time {
		return time.Date(2026, 12, 25, 1, 30, 0, 0, time.UTC)
	})
	h := NewKeyBillingHandler(store, prices, clock)
	want := map[string]any{
		"object": "sub2api.key_billing", "schema_version": float64(1), "billing_scope": "token",
		"group_rate_multiplier": 0.07, "resolved_rate_multiplier": 0.07,
		"peak_rate_enabled": false, "effective_rate_multiplier": 0.07,
		"observed_at": "2026-12-25T01:30:00Z",
	}
	got := queryKeyBilling(t, h, key, nil, "?user_id=11&group_id=99&include=all", http.StatusOK)
	require.Equal(t, want, got)
	require.Equal(t, key.User.ID, store.payerID)
	require.Equal(t, []int64{7}, store.groups)

	rate.UserRate = new(0.03)
	store.rows[group.ID] = rate
	want["user_rate_multiplier"] = 0.03
	want["resolved_rate_multiplier"] = 0.03
	want["effective_rate_multiplier"] = 0.03
	require.Equal(t, want, queryKeyBilling(t, h, key, nil, "", http.StatusOK))

	rate.GroupRate = 0.03
	store.rows[group.ID] = rate
	want["group_rate_multiplier"] = 0.03
	want["group_name"] = rate.Name
	want["group_description"] = rate.Description
	require.Equal(t, want, queryKeyBilling(t, h, key, nil, "?include=group", http.StatusOK))
	rate.UserRate = nil
	store.rows[group.ID] = rate
	delete(want, "user_rate_multiplier")
	require.Equal(t, want, queryKeyBilling(t, h, key, nil, "?include=group", http.StatusOK))
	require.Equal(t, 4, store.calls)
}

// TestKeyBillingPeakWindow exercises both edges of the site's local peak
// window. The same UTC observation drives the applied factor and the wire
// timestamp while the base rate stays fixed.
func TestKeyBillingPeakWindow(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	group := &routing.Group{ID: 7, Status: "active"}
	key := &apikey.APIKey{User: &identity.User{ID: 12}, GroupID: &group.ID, Group: group}
	store := &keyBillingRows{rows: map[int64]billing.KeyGroupRate{7: {GroupRate: 0.07, UserRate: new(0.03)}}}
	for _, tc := range []struct {
		utc        string  // probe observation in UTC
		configured float64 // stored peak factor
		applied    float64 // expected multiplier at observation
	}{
		{"2026-12-25T00:59:59Z", 2, 1},
		{"2026-12-25T01:00:00Z", 2, 2},
		{"2026-12-25T09:59:59Z", 0, 0},
		{"2026-12-25T10:00:00Z", 2, 1},
	} {
		t.Run(tc.utc, func(t *testing.T) {
			observed, err := time.Parse(time.RFC3339, tc.utc)
			require.NoError(t, err)
			clock := timezone.NewCalendarWithClock(loc, func() time.Time { return observed })
			prices := testkit.PricingConfig(group.ID, "openai", testkit.Configuration{
				ID: 1, Status: "active",
				BillingSettings: &pricing.BillingSettings{
					PeakRateEnabled: true, PeakStart: "09:00", PeakEnd: "18:00", PeakRateMultiplier: tc.configured,
				},
			})
			got := queryKeyBilling(t, NewKeyBillingHandler(store, prices, clock), key, nil, "", http.StatusOK)
			require.Equal(t, tc.utc, got["observed_at"])
			require.Equal(t, "Asia/Shanghai", got["timezone"])
			require.Equal(t, true, got["peak_rate_enabled"])
			require.Equal(t, "09:00", got["peak_start"])
			require.Equal(t, "18:00", got["peak_end"])
			require.Equal(t, tc.configured, got["peak_rate_multiplier"])
			require.Equal(t, tc.applied, got["applied_peak_multiplier"])
			require.Equal(t, 0.03, got["resolved_rate_multiplier"])
			require.Equal(t, 0.03*tc.applied, got["effective_rate_multiplier"])
		})
	}
}

// TestKeyBillingCompositeVisibility checks prefix order, authorization and
// subscription coverage. Filtering a multi-group key to one available group
// must never turn the surviving price into a key-wide rate.
func TestKeyBillingCompositeVisibility(t *testing.T) {
	key := &apikey.APIKey{
		User: &identity.User{ID: 12}, IsComposite: true,
		CompositeGroups: []apikey.APIKeyCompositeGroup{
			{GroupID: 9, Prefix: "B", Group: &routing.Group{ID: 9, Status: "active"}},
			{GroupID: 8, Prefix: "A", Group: &routing.Group{ID: 8, Status: "active"}},
			{GroupID: 7, Prefix: "hidden", Group: &routing.Group{ID: 7, Status: "active", IsExclusive: true}},
			{GroupID: 6, Prefix: "disabled", Group: &routing.Group{ID: 6, Status: "disabled"}},
			{GroupID: 5, Prefix: "changed", Group: &routing.Group{ID: 5, Status: "active"}},
			{GroupID: 4, Prefix: "deleted"},
		},
	}
	store := &keyBillingRows{rows: map[int64]billing.KeyGroupRate{
		9: {GroupRate: 0.1}, 8: {GroupRate: 0.2}, 5: {GroupRate: 0.3, IsExclusive: true},
	}}
	prices := testkit.NewPricingConfigService(testkit.ConfigRows{}, nil)
	h := NewKeyBillingHandler(store, prices, timezone.NewCalendar(time.UTC))
	got := queryKeyBilling(t, h, key, nil, "", http.StatusOK)
	require.Equal(t, 1, store.calls)
	require.Equal(t, []int64{9, 8, 5}, store.groups)
	require.Equal(t, "sub2api.composite_key_billing", got["object"])
	require.Equal(t, "multi_group", got["mode"])
	require.NotContains(t, got, "resolved_rate_multiplier")
	mappings, ok := got["mappings"].([]any)
	require.True(t, ok)
	require.Len(t, mappings, 2)
	var observed any
	for i, prefix := range []string{"B", "A"} {
		entry, ok := mappings[i].(map[string]any)
		require.True(t, ok)
		require.Equal(t, prefix, entry["prefix"])
		info, ok := entry["billing"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, []float64{0.1, 0.2}[i], info["resolved_rate_multiplier"])
		require.NotEmpty(t, info["observed_at"])
		if i == 0 {
			observed = info["observed_at"]
		}
		require.Equal(t, observed, info["observed_at"])
	}

	key.BillingMode = apikey.APIKeyBillingModeSubscription
	sub := &billing.UserSubscription{Plan: &billing.SubscriptionPlan{GroupIDs: []int64{8}}}
	got = queryKeyBilling(t, h, key, sub, "", http.StatusOK)
	require.Equal(t, "multi_group", got["mode"])
	require.Equal(t, []int64{8}, store.groups)
	require.Len(t, got["mappings"], 1)
	require.Nil(t, key.GroupID)
	queryKeyBilling(t, h, key, nil, "", http.StatusForbidden)

	key.CompositeGroups = key.CompositeGroups[1:2]
	got = queryKeyBilling(t, h, key, sub, "", http.StatusOK)
	require.Equal(t, "sub2api.key_billing", got["object"])
	require.Equal(t, 0.2, got["resolved_rate_multiplier"])
}

// TestKeyBillingRejectsUnavailableData covers incomplete authentication and
// failed rate or pricing reads. Errors must omit both internal details and
// any misleading successful rate fields.
func TestKeyBillingRejectsUnavailableData(t *testing.T) {
	store := &keyBillingRows{rows: map[int64]billing.KeyGroupRate{7: {GroupRate: 0.07}}}
	h := NewKeyBillingHandler(store, nil, timezone.NewCalendar(time.UTC))
	queryKeyBilling(t, h, nil, nil, "", http.StatusUnauthorized)
	key := &apikey.APIKey{User: &identity.User{ID: 12}}
	queryKeyBilling(t, h, key, nil, "", http.StatusForbidden)
	require.Zero(t, store.calls)
	key.Group = &routing.Group{ID: 7, Status: "active"}
	key.GroupID = &key.Group.ID
	for _, err := range []error{errors.New("private storage detail"), nil} {
		store.err = err
		got := queryKeyBilling(t, h, key, nil, "", http.StatusServiceUnavailable)
		require.Equal(t, "BILLING_UNAVAILABLE", got["code"])
		require.NotContains(t, got, "resolved_rate_multiplier")
		require.NotContains(t, got["message"], "private storage detail")
	}
}

// TestKeyBillingInvalidRate rejects stored values that cannot represent a
// usable multiplier. Clients must get an explicit failure before JSON encoding
// can commit a success status with an empty body.
func TestKeyBillingInvalidRate(t *testing.T) {
	key := &apikey.APIKey{User: &identity.User{ID: 12}, Group: &routing.Group{ID: 7, Status: "active"}}
	key.GroupID = &key.Group.ID
	store := &keyBillingRows{rows: make(map[int64]billing.KeyGroupRate)}
	prices := testkit.NewPricingConfigService(testkit.ConfigRows{}, nil)
	h := NewKeyBillingHandler(store, prices, timezone.NewCalendar(time.UTC))
	for _, rate := range []billing.KeyGroupRate{
		{GroupRate: math.NaN(), UserRate: new(0.03)},
		{GroupRate: 0.08, UserRate: new(math.Inf(1))},
		{GroupRate: 0.08, UserRate: new(-0.1)},
	} {
		store.rows[7] = rate
		got := queryKeyBilling(t, h, key, nil, "", http.StatusServiceUnavailable)
		require.Equal(t, "BILLING_UNAVAILABLE", got["code"])
	}
}

// TestKeyBillingInvalidPeakOutsideWindow observes the group before its peak
// begins. The neutral applied factor cannot make an invalid advertised
// window or future multiplier safe to publish.
func TestKeyBillingInvalidPeakOutsideWindow(t *testing.T) {
	key := &apikey.APIKey{User: &identity.User{ID: 12}, Group: &routing.Group{ID: 7, Status: "active"}}
	key.GroupID = &key.Group.ID
	store := &keyBillingRows{rows: map[int64]billing.KeyGroupRate{7: {GroupRate: 0.07}}}
	clock := timezone.NewCalendarWithClock(time.UTC, func() time.Time {
		return time.Date(2026, 12, 25, 1, 30, 0, 0, time.UTC)
	})
	for _, settings := range []pricing.BillingSettings{
		{PeakRateEnabled: true, PeakStart: "09:00", PeakEnd: "18:00", PeakRateMultiplier: math.NaN()},
		{PeakRateEnabled: true, PeakStart: "18:00", PeakEnd: "09:00", PeakRateMultiplier: 2},
	} {
		prices := testkit.PricingConfig(7, "openai", testkit.Configuration{
			ID: 1, Status: "active", BillingSettings: &settings,
		})
		h := NewKeyBillingHandler(store, prices, clock)
		got := queryKeyBilling(t, h, key, nil, "", http.StatusServiceUnavailable)
		require.Equal(t, "BILLING_UNAVAILABLE", got["code"])
	}
}
