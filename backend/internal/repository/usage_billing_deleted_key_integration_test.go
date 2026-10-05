//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/service"
)

// 已鉴权请求的结算不能因客户端删除 Key 而回滚；三个资金来源都必须保持幂等。
func TestUsageBillingRepositoryApply_AfterAPIKeyDeleted(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        string
		quota       bool
		rateLimit   bool
		subLimit    float64
		wantSub     float64
		wantBalance float64
	}{
		{name: "balance_quota", mode: service.APIKeyBillingModeBalance, quota: true, wantBalance: 1.25},
		{name: "balance_rate_limits", mode: service.APIKeyBillingModeBalance, rateLimit: true, wantBalance: 1.25},
		{name: "auto_subscription", mode: service.APIKeyBillingModeAuto, quota: true, rateLimit: true, subLimit: 10, wantSub: 1.25},
		{name: "locked_subscription", mode: service.APIKeyBillingModeSubscription, quota: true, rateLimit: true, subLimit: 10, wantSub: 1.25},
		{name: "subscription_overflow", mode: service.APIKeyBillingModeSubscription, quota: true, rateLimit: true, subLimit: 0.5, wantSub: 0.5, wantBalance: 0.75},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client := testEntClient(t)
			repo := NewUsageBillingRepository(client, integrationDB)
			keyRepo := NewAPIKeyRepository(client, integrationDB)
			user := mustCreateUser(t, client, &service.User{
				Email:   "deleted-key-billing-" + uuid.NewString() + "@example.com",
				Balance: 0.1,
			})
			key := mustCreateApiKey(t, client, &service.APIKey{
				UserID: user.ID, Key: "sk-deleted-billing-" + uuid.NewString(), Name: "deleted-billing",
				Quota: 1, RateLimit5h: 1, RateLimit1d: 1, RateLimit7d: 1,
			})
			cmd := &service.UsageBillingCommand{
				RequestID: uuid.NewString(), APIKeyID: key.ID, UserID: user.ID,
				APIKeyBillingMode: tc.mode, BillableAmountUSD: 1.25,
			}
			if tc.quota {
				cmd.APIKeyQuotaCost = 1.25
			}
			if tc.rateLimit {
				cmd.APIKeyRateLimitCost = 1.25
			}
			var subscriptionID int64
			if tc.subLimit > 0 {
				plan := mustCreatePlan(t, client, &service.SubscriptionPlan{
					Name: "deleted-key-plan-" + uuid.NewString(), Price: 1, ValidityDays: 30, ValidityUnit: "day",
					DailyLimitUSD: float64Ptr(tc.subLimit), WeeklyLimitUSD: float64Ptr(tc.subLimit), MonthlyLimitUSD: float64Ptr(tc.subLimit),
				})
				sub := mustCreateSubscription(t, client, &service.UserSubscription{
					UserID: user.ID, PlanID: plan.ID,
					DailyLimitUSD: float64Ptr(tc.subLimit), WeeklyLimitUSD: float64Ptr(tc.subLimit), MonthlyLimitUSD: float64Ptr(tc.subLimit),
				})
				subscriptionID = sub.ID
				if tc.mode == service.APIKeyBillingModeSubscription {
					cmd.PreferredSubscriptionID = &subscriptionID
				}
			}

			// 先通过真实鉴权仓储取到 Key，再模拟模型运行期间的删除接口。
			_, err := keyRepo.GetByKeyForAuth(ctx, key.Key)
			require.NoError(t, err)
			require.NoError(t, keyRepo.DeleteWithAudit(ctx, key.ID))
			_, err = keyRepo.GetByKeyForAuth(ctx, key.Key)
			require.ErrorIs(t, err, service.ErrAPIKeyNotFound)

			result, err := repo.Apply(ctx, cmd)
			require.NoError(t, err)
			require.True(t, result.Applied)
			require.InDelta(t, tc.wantBalance, result.BalanceAmountUSD, 1e-8)
			require.InDelta(t, tc.wantSub, result.SubscriptionAmountUSD, 1e-8)
			duplicate, err := repo.Apply(ctx, cmd)
			require.NoError(t, err)
			require.False(t, duplicate.Applied)

			var balance, quota, usage5h, usage1d, usage7d float64
			var deletedAt time.Time
			var storedKey string
			require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT balance FROM users WHERE id = $1", user.ID).Scan(&balance))
			require.InDelta(t, 0.1-tc.wantBalance, balance, 1e-8)
			require.NoError(t, integrationDB.QueryRowContext(ctx,
				"SELECT quota_used, usage_5h, usage_1d, usage_7d, deleted_at, key FROM api_keys WHERE id = $1", key.ID).
				Scan(&quota, &usage5h, &usage1d, &usage7d, &deletedAt, &storedKey))
			require.InDelta(t, cmd.APIKeyQuotaCost, quota, 1e-8)
			for _, used := range []float64{usage5h, usage1d, usage7d} {
				require.InDelta(t, cmd.APIKeyRateLimitCost, used, 1e-8)
			}
			require.False(t, deletedAt.IsZero())
			require.Contains(t, storedKey, "__deleted__")
			_, err = keyRepo.GetByKeyForAuth(ctx, key.Key)
			require.ErrorIs(t, err, service.ErrAPIKeyNotFound, "结算不得恢复已删除凭据的鉴权能力")
			if subscriptionID != 0 {
				var daily, weekly, monthly float64
				require.NoError(t, integrationDB.QueryRowContext(ctx,
					"SELECT daily_usage_usd, weekly_usage_usd, monthly_usage_usd FROM user_subscriptions WHERE id = $1", subscriptionID).
					Scan(&daily, &weekly, &monthly))
				for _, used := range []float64{daily, weekly, monthly} {
					require.InDelta(t, tc.wantSub, used, 1e-8)
				}
			}
			var dedupCount int
			require.NoError(t, integrationDB.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM usage_billing_dedup WHERE request_id = $1 AND api_key_id = $2", cmd.RequestID, key.ID).Scan(&dedupCount))
			require.Equal(t, 1, dedupCount)
		})
	}
}
