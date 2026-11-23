// Package postgres persists billing balances, plans, subscriptions and
// redemption codes, and settles request and task funds. Settlement owns its
// complete SQL transaction, while explicit Ent participants join caller-owned
// entitlement transactions with their supplied connection.
//
// Reading entry points:
//   - settlement.go: charges requests and reserves, captures, and releases task funds.
//   - plans.go: reads plans and updates plan/group mappings in transactions.
//   - user_subscription_repo.go: queries subscriptions and writes status, validity, and quota windows.
//
// 文件分组：
//   - balance.go、available_balance.go：余额更新、初始余额写入和可用余额扣减。
//   - settlement.go、usage_dedup_retention.go：资金结算、任务写入接口和结算去重记录归档。
//   - key_usage.go、member_usage.go：API Key 与团队成员的用量累计和窗口重置。
//   - provider_usage.go、provider_usage_store.go、provider_quota_expressions.go：提供商用量写入、额度周期和提交后通知。
//   - plans.go、user_subscription_repo.go、subscription_transactions.go、user_group_rate_repo.go：套餐、订阅、分组倍率及发放事务。
//   - redeem_code_repo.go、redeem_administration.go、redeem_claim_limit.go、redeem_transactions.go、redeem_writers.go、redeem_update_builder.go、recharge_coupons.go：兑换码存储、限领、优惠券领取和权益写入。
//   - participants.go、registration_invitation.go：外层事务中的余额、订阅、兑换和注册邀请操作。
//   - entity_helpers.go：事务客户端读取、数据库错误转换和实体转换。
package postgres
