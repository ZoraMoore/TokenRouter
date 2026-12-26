//go:build integration

package billing_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/billing/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
)

// key_windows_scenario_integration_test.go compares direct increments with
// settlement writes and Redis projections. Each scenario checks both the
// effective charge and the next anchor at spending window boundaries.

// TestKeyRateLimitWindowWrites applies direct and settlement costs to empty,
// expired, and active spending windows. New windows use fresh starts and
// calendar midnight alignment; active windows retain their timestamps.
func TestKeyRateLimitWindowWrites(t *testing.T) {
	for _, writer := range []string{"key_store", "settlement"} {
		for _, state := range []string{"empty", "expired", "active"} {
			t.Run(writer+"/"+state, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				db := integrationDB
				// Both writers sample the application clock. The container has an
				// independent clock and its SQL session deliberately uses UTC.
				before := time.Now().Truncate(time.Microsecond)
				var start sql.NullTime
				used, want := 0.0, 1.25
				switch state {
				// Eight elapsed days make every configured
				// spending window expired.
				case "expired":
					start = sql.NullTime{Time: before.Add(-8 * 24 * time.Hour), Valid: true}
					used = 3
				case "active":
					start = sql.NullTime{Time: before.Add(-time.Hour), Valid: true}
					used, want = 3, 4.25
				}
				var userID, keyID int64
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,balance) VALUES($1,'fixture',10) RETURNING id`, t.Name()+"@test.local").Scan(&userID))
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO api_keys
					(user_id,key,name,usage_5h,usage_1d,usage_7d,window_5h_start,window_1d_start,window_7d_start)
					VALUES($1,$2,'fixture',$3,$3,$3,$4,$4,$4) RETURNING id`, userID, t.Name(), used, start).Scan(&keyID))
				if writer == "key_store" {
					require.NoError(t, postgres.NewKeyUsageStore(nil, db).IncrementRateLimitUsage(ctx, keyID, 1.25))
				} else {
					result, err := newSettlementFixture(db).Apply(ctx, &billing.UsageBillingCommand{
						RequestID: t.Name(), APIKeyID: keyID, UserID: userID,
						APIKeyBillingMode: billing.APIKeyBillingModeBalance,
						BillableAmountUSD: 1.25, APIKeyRateLimitCost: 1.25,
					})
					require.NoError(t, err)
					require.True(t, result.Applied)
				}
				after := time.Now().Add(time.Microsecond)
				var usage5h, usage1d, usage7d float64
				var start5h, start1d, start7d time.Time
				require.NoError(t, db.QueryRowContext(ctx, `SELECT usage_5h,usage_1d,usage_7d,
					window_5h_start,window_1d_start,window_7d_start
					FROM api_keys WHERE id=$1`, keyID).Scan(&usage5h, &usage1d, &usage7d, &start5h, &start1d, &start7d))
				require.Equal(t, want, usage5h)
				require.Equal(t, want, usage1d)
				require.Equal(t, want, usage7d)
				if state == "active" {
					// An active window preserves its original start down to the
					// microsecond precision supported by PostgreSQL.
					for _, got := range []time.Time{start5h, start1d, start7d} {
						require.True(t, start.Time.Equal(got))
					}
				} else {
					require.False(t, start5h.Before(before))
					require.False(t, start5h.After(after))
					local := start5h.In(time.Local)
					midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)
					require.True(t, start1d.Equal(midnight))
					require.True(t, start7d.Equal(midnight))
				}
			})
		}
	}
}

// TestKeyRateLimitRedisPostgresCalendar applies identical charges in Shanghai
// time to a Redis hash and a PostgreSQL row. Crossing midnight, five hours
// and seven days must replace only the expired windows in both stores.
func TestKeyRateLimitRedisPostgresCalendar(t *testing.T) {
	ctx := t.Context()
	location, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	cal := timezone.NewCalendar(location)
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback()) }()
	var keyID int64
	require.NoError(t, tx.QueryRowContext(ctx, `WITH payer AS (
		INSERT INTO users(email,password_hash,balance) VALUES ($1,'fixture',10) RETURNING id
	) INSERT INTO api_keys(user_id,key,name,quota_used,usage_5h,usage_1d,usage_7d)
	SELECT id,$2,'calendar',17.5,9,9,9 FROM payer RETURNING id`, t.Name()+"@test.local", t.Name()).Scan(&keyID))
	store := postgres.NewKeyUsageStore(nil, tx)
	cache := rediscache.NewBillingCache(rediscontainer.New(t))
	require.NoError(t, cache.SetAPIKeyRateLimit(ctx, keyID, &billing.APIKeyRateLimitCacheData{
		Usage5h: 9, Usage1d: 9, Usage7d: 9,
	}))
	opening := time.Date(2026, 6, 1, 22, 0, 0, 0, location)
	midnight := cal.StartOfDay(opening)
	for _, tc := range []struct {
		when  time.Time    // simulated accounting event in local time
		usage [3]float64   // expected five-hour, daily and seven-day costs
		start [3]time.Time // expected window start instants
	}{
		{opening, [3]float64{1.25, 1.25, 1.25}, [3]time.Time{opening, midnight, midnight}},
		{opening.Add(2 * time.Hour), [3]float64{2.5, 1.25, 2.5}, [3]time.Time{opening, midnight.AddDate(0, 0, 1), midnight}},
		{opening.Add(5 * time.Hour), [3]float64{1.25, 2.5, 3.75}, [3]time.Time{opening.Add(5 * time.Hour), midnight.AddDate(0, 0, 1), midnight}},
		{midnight.AddDate(0, 0, 7), [3]float64{1.25, 1.25, 1.25}, [3]time.Time{midnight.AddDate(0, 0, 7), midnight.AddDate(0, 0, 7), midnight.AddDate(0, 0, 7)}},
	} {
		anchors := billing.APIKeyRateLimitAnchors(tc.when, cal)
		require.NoError(t, store.IncrementRateLimitUsageAt(ctx, keyID, 1.25, anchors))
		require.NoError(t, cache.UpdateAPIKeyRateLimitUsageAt(ctx, keyID, 1.25, anchors))
		row, err := store.GetRateLimitData(ctx, keyID)
		require.NoError(t, err)
		view, err := cache.GetAPIKeyRateLimit(ctx, keyID)
		require.NoError(t, err)
		require.Equal(t, tc.usage, [3]float64{row.Usage5h, row.Usage1d, row.Usage7d})
		require.Equal(t, tc.usage, [3]float64{view.Usage5h, view.Usage1d, view.Usage7d})
		cacheStarts := [3]int64{view.Window5h, view.Window1d, view.Window7d}
		for index, stamp := range []*time.Time{row.Window5hStart, row.Window1dStart, row.Window7dStart} {
			require.NotNil(t, stamp)
			require.True(t, stamp.Equal(tc.start[index]))
			require.Equal(t, tc.start[index].Unix(), cacheStarts[index])
		}
	}
	var cumulative float64
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT quota_used FROM api_keys WHERE id=$1`, keyID).Scan(&cumulative))
	require.Equal(t, 17.5, cumulative)
}
