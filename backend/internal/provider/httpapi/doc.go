// Package httpapi binds administrator provider requests to management,
// authorization, usage and connection-test use cases. Transport binding and
// response encoding stay here, while provider use cases own credential
// persistence, runtime maintenance and upstream query lifetimes.
//
// Reading entry points:
//   - routes_admin.go registers administrator and platform authorization endpoints.
//   - management.go defines management dependencies and handlers.
//   - test_handler.go runs connection tests and streams their events.
//
// 文件分组：
//   - management*.go、archive.go、runtime_presenter.go：管理提供商、导入导出数据并生成状态响应。
//   - openai_oauth.go、claude_oauth.go、gemini_oauth.go、antigravity_oauth.go、grok_oauth.go、qoder_oauth.go：处理各平台授权请求。
//   - codex_import.go、codex_invite_reset.go、crs.go：导入 Codex 凭据并处理邀请和 CRS 操作。
//   - oauth_usage.go、ollama_usage.go、upstream_usage.go：查询授权账户和上游用量。
//   - runtime_settings.go、routes_settings.go、routes_admin.go：读取运行设置并注册路由。
//   - test_handler.go、iq_test_handler.go、test_events.go、scheduled_plans.go：执行连接测试、账号智商测试并管理测试计划。
package httpapi
