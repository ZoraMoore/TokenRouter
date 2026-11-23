// Package ops records request failures, ingress rejections, system logs, and
// sampled health so administrators can diagnose traffic and background jobs.
// Its services apply monitoring settings, query stored observations, evaluate
// alerts, send scheduled summaries, and plan historical cleanup; app binds
// dependencies and starts the owned runtimes.
//
// Reading entry points:
//   - service.go: error persistence, queries, and runtime settings snapshots.
//   - metrics_collector.go: periodic host, connection pool, and provider concurrency sampling.
//   - dashboard.go: overview queries and health summaries.
//
// 文件分组：
//   - cluster_resources.go：各节点的资源心跳、在线状态和容量汇总。
//   - alert*.go、scheduled_report_service.go：告警规则、阈值评估和邮件报告。
//   - cleanup*.go、historical_ingress_cleanup.go：清理计划、保留期限和历史入口拒绝清理。
//   - error*.go、ingress_reject.go、upstream*.go：错误分类、异步入库和入口拒绝计数。
//   - dashboard*.go、health_score.go、histograms.go、trends.go、token_stats*.go：历史监控查询和统计结果。
//   - realtime*.go、concurrency.go、provider_availability.go：实时流量、并发和提供商可用性。
//   - request_details*.go、models.go、user_error.go：请求明细、阶段耗时和用户错误视图。
//   - settings*.go、admin_settings_read.go、composite_settings.go、ignored_status.go：运行设置及其解析。
//   - system_log*.go、log_runtime.go：系统日志写入、查询和运行日志配置。
//   - aggregation_service.go、query_mode.go：监控数据预聚合与查询数据源选择。
//   - options.go、port.go、collector_ports.go、runtime_ports.go、auth_health.go：依赖接口、构造参数和认证健康查询。
//   - release_query.go：版本信息与回退候选查询。
package ops
