// Package provider manages provider configuration, credential refresh, quota queries, and scheduling health.
//
// Start with:
//   - record.go: provider records and configuration accessors.
//   - admin_contracts.go: storage, group, and platform operations used by administration.
//   - refresh.go: request-time credential refresh, lock coordination, and conditional persistence.
//
// 文件分组：
//   - admin*.go、create*.go、management*.go：提供商的创建、编辑、查询和管理操作。
//   - archive*.go、codex_import*.go、crs_*.go：导入导出、凭据匹配和 CRS 同步。
//   - shadow.go、duplicate.go：影子提供商的凭据共享和提供商复制。
//   - credential*.go、token*.go：凭据身份、存储清理、缓存失效和刷新策略。
//   - refresh*.go、background*.go、managed*.go：刷新协调、后台扫描和故障恢复。
//   - openai*.go、claude*.go、antigravity*.go、gemini*.go：各平台的授权、令牌与额度操作。
//   - grok*.go、qoder*.go、vertex*.go：Grok、Qoder 和 Vertex 的凭据与用量操作。
//   - oauth_usage*.go、usage*.go、ollama_usage*.go：用量读取、缓存、窗口统计和数据转换。
//   - health*.go、runtime*.go、retry_cooldown.go：失败观测、运行状态和冷却设置。
//   - model*.go、protocol*.go、endpoint_rule.go：模型映射、协议选择和端点资格。
//   - threshold_settings.go、scheduling_threshold*.go、quota*.go：额度阈值和自动暂停规则。
//   - snapshot.go、clone.go、capacity_snapshot.go：记录副本和调度容量数据。
//   - testing.go、scheduled*.go、probe_runtime.go、import_probes.go：连接测试、定时计划和探测任务。
//   - maintenance*.go：401 周期复检、重登和逐账号测智。
//   - pelican_questions.go 准备内置题和自定义题，pelican.go 执行作答和判分，pelican_artwork.go 提取 SVG 供复核。
//   - iq.go 执行管理员选择的题目和质量检测，iq_modeltrace.go 收集三题输出并通过 modeltrace 子包归因。
//   - state_probe.go 检查 Codex 账号的会话续接结果。
//   - cn*.go、upstream_queries.go：国产供应商的用量监测和上游查询。
package provider
