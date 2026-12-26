// Package openai executes OpenAI and ChatGPT exchanges after gateway code has
// selected a provider and prepared its policy. HTTP response bodies, first-output
// staging, protocol dispatch, and auxiliary calls retain their own cleanup and
// error rules so callers can distinguish delivered output from served results.
//
// Request builders receive identity, transport, and header callbacks from the
// gateway adapters. Response readers preserve model and tool identities across
// Responses, Chat, and Messages conversions through the shared protocol packages.
// Provider registration and quota state stay with their owning use cases; this
// package supplies the vendor exchanges and the values those callers consume.
//
// Reading entry points:
//   - request_headers.go builds Responses HTTP requests and headers.
//   - response_stream.go reads Responses streams and emits client events.
//   - codex_transform.go normalizes Codex input, tools and instructions.
//
// 文件分组：
//   - agent_identity*.go、oauth*.go、pat_client.go：Agent Identity、OAuth 和个人访问令牌认证。
//   - codex_identity.go、provider_identity.go、fingerprint.go、allowed_client.go：客户端身份、提供商会话隔离和请求指纹。
//   - request*.go、responses_lite_tools.go、encrypted_content.go：HTTP 请求、Lite 工具和加密推理内容。
//   - response*.go、first_output_stage.go、silent_refusal.go：响应转换、首输出判断和静默拒绝检测。
//   - ws*.go handles WebSocket connections and replay payloads.
//   - images*.go、image*.go、embeddings.go、alpha_search*.go：图像、嵌入和搜索请求。
//   - privacy_client.go、quota_client.go、codex_usage_headers.go：账户信息、隐私设置和额度。
//   - tool_corrector.go、codex_tool_names.go、web_search_history.go：Codex 工具名称、参数、响应修正和搜索历史声明。
//   - test*.go、count_input_tokens.go、http_exchange.go：提供商测试报文、输入 token 计数和 HTTP 交换。
package openai
