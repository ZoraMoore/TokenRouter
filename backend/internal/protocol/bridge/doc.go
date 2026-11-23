// Package bridge adapts conversation formats whose tool calls, reasoning,
// usage, and completion markers occupy different request and event shapes.
// Conversions retain the relationships their target format can represent while
// applying caller-selected sampling, thinking, tool, and schema options.
//
// Request adapters prepare one attempt's payload, and stream adapters retain
// per-conversion state as text and tool arguments arrive separately. Callers
// supply timing or identity sources where generated metadata is needed and own
// transport, authentication, delivery, and retry decisions. Raw JSON helpers
// and typed reserialization have different preservation and validity limits;
// declaration comments identify those limits before the gateway chooses a path.
//
// Reading entry points:
//   - anthropic_to_responses.go converts Messages requests to Responses requests.
//   - chatcompletions_responses_bridge.go converts Chat/Responses messages and tool calls.
//   - gemini_native.go handles Gemini content, tool names, and usage.
//
// 文件分组：
//   - anthropic_to_responses*.go、responses_to_anthropic*.go：转换 Anthropic 与 Responses 请求、响应和流状态。
//   - chatcompletions*.go、responses_to_chatcompletions.go：转换 Chat Completions 请求、响应和流状态。
//   - gemini*.go：处理 Gemini 请求选项、内容与流事件。
//   - responses_client_tools.go、responses_namespace.go、responses_tool_adaptation.go：适配客户端工具和命名空间。
//   - responses_input_namespace.go、responses_tool_search_discoveries.go、client_tools_json.go：解析工具输入与发现结果。
//   - compat*.go：处理兼容请求的续接、回放和输出观察。
//   - response_format.go、response_forward_wire.go、response_output_items.go：整理响应格式和流终态输出。
//   - runtime.go、request_options.go、wire_types.go：定义调用方注入项、转换选项和协议类型。
package bridge
