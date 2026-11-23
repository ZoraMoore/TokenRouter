// Package postgres stores provider records, credentials, scheduling state, and usage observations in PostgreSQL.
//
// Reading entry points:
//   - provider_store.go constructs the store and supplies configuration and transaction context.
//   - provider_data.go creates and loads providers and converts Ent records.
//   - provider_queries.go implements filtering, pagination, and scheduler candidate queries.
//
// 文件分组：
//   - provider_*.go、configuration_write.go：提供商记录、分组关系和配置写入。
//   - credential_refresh.go、grok_credentials.go、refresh_*.go：凭据刷新、错误处置和冷却清理。
//   - usage_*.go、ollama_usage.go、cn_monitor_decision.go、managed_recovery.go：用量观测、平台额度与健康恢复。
//   - events.go、ops_projection.go：变更事件、快照传播和 Ops 负载读取。
//   - group_links.go、proxy_changes.go：分组绑定与代理变更。
//   - scheduled_plans.go：定时测试计划和结果存储。
//   - maintenance*.go：智能运维计划、账号处置和租约。
package postgres
