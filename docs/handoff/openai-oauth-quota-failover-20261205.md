# OpenAI OAuth 额度耗尽换号方案

**目标**　当生产网关收到明确的上游账号额度耗尽错误时，为可安全重放的文本请求在同分组换号一次，降低用户收到的 429。

**生产基线**　TokenRouter `551980dac9`，共享准入预算 30 秒。北京时间 2026-12-05 21:06–21:21，客户端收到 17 笔 OpenAI OAuth 上游 429。10 笔为用量额度耗尽，其中 9 笔走 HTTP Responses，1 笔走 HTTP Chat Completions。普通上游限流占另外 7 笔。额度耗尽的账号随后有未来的重置时间，故障发生在请求命中该账号的这一轮。

## 一、触发条件与请求结果

| 情况 | 处理 |
| --- | --- |
| OpenAI OAuth 真实上游返回 HTTP 429，结构化 `error.type` 或 `error.code` 精确为 `usage_limit_reached`，且按现有模型和凭据规则判定为账号级额度 | 标记账号冷却。若这笔请求能换号，立即在当前有效分组选择有空槽的 OpenAI OAuth 账号 |
| HTTP 200 的 SSE 中出现结构化 `error` 或 `response.failed`，嵌套错误对象同样明确为账号额度耗尽 | 采用同一分类。根据是否已提交业务事件决定换号还是结束流 |
| 普通 `rate_limit_exceeded`、只有 `Retry-After` 或一段提示文字、API Key 上游 429、Spark 模型额度、本地并发或 RPM 限制 | 走现有分类、冷却和重试处理 |
| 上游确认额度耗尽，但已提交内容或需原账号续接 | 写入该账号的冷却状态，并将原上游失败交给原协议的错误输出 |
| 同组没有符合条件且有空槽的备用账号，或剩余准入预算耗尽 | 保留首笔额度 429。HTTP 返回原分类与已校验的 `Retry-After`。已提交 HTTP 200 的 SSE 用现有流内终态呈现逻辑 429 |

首版覆盖经 OpenAI OAuth 转发的普通 HTTP 文本 Responses、Chat Completions、Messages。HTTP 客户端使用 SSE 与服务端 WebSocket 上游是不同路径。WebSocket 入站的 OAuth 额度换号安排在第二阶段，单独核验连接和逐轮续接能力。

允许换号的请求须保持客户端连接可用，供重放的请求体仍完整，且这一轮未向下游发送正文、工具调用、上游响应 ID 或其他绑定原响应的业务事件。网关自己发的等待心跳允许使用现有的心跳扣除判定。已有可结算部分用量、账号所属的文件或加密状态、依赖原账号的 `previous_response_id`、Guardian 父线程绑定、固定上游、Compact 和生图工具继续按各自路径处理。首版把带 `previous_response_id` 的请求留在原账号，便于验证重放边界。

备用选择复用同分组的权限、协议、计价、模型资格和 Redis 原子槽位检查。按提供商 ID 和已知的 OAuth 凭据归属排除失败账号及其别名或影子。业务请求最多因额度耗尽换号 **1 次**，消耗已有的 `MaxSwitches`，并继续使用该请求剩余的 30 秒准入预算。备用账号须能立即占槽，选路失败时返回原额度错误。

## 二、代码改动

### 1. 让 HTTP 和 SSE 传递同一种额度证据

- 在 `backend/internal/upstream/openai/usage_limit_error.go` 复用结构化错误解析。识别 `error` 和 `response.error` 对象里的固定标记。在 `response_error_rules.go` 把该 SSE 终态识别为逻辑 429。分类以真实上游响应和已验证的 OAuth 路线为前提。
- 在 `backend/internal/gateway/forward/failure.go` 增加稳定原因 `openai_account_quota_exhausted`，通过 `UpstreamFailoverError.RetryFailure()` 传入 `failover.FailureInfo` 的明确标志，例如 `OpenAIAccountQuotaExhausted`。这个标志用来区分普通 429 和额度换号，现有 `IsOpenAIRateLimit` 的判断继续保留。
- 在 `gateway/provider/openai_failure_policy.go` 集中填充标志。盘点所有直接构造错误的入口。至少覆盖 `openai_forward_http_adapter.go::HTTPFailover`、`openai_text_failure.go::httpFailover`、`openai_response_errors.go` 和 `output_openai_anthropic_output_adapter.go`。调用位置可共用一处分类，也可复用单次的提供商感知标记函数。SSE 必须在 `NewStreamPolicyFailureWithModel` 重建对外错误正文前保存额度信息。
- 额度耗尽标记关闭原账号重试，原始响应头和脱敏后的错误信息继续交给现有错误输出。确认耗尽所需的是明确结构化错误。重置时间供冷却使用，有效未来时间优先，缺失或不可用时走现有有界冷却。解析时校验整数、秒单位和受支持的额度窗口范围，忽略过期时间与溢出值。

### 2. 复用现有冷却与多节点发布

- 在 `backend/internal/provider/provider/openai_response_health.go` 复用 `OpenAIResponseHealth.Observe` 和 `markOAuth429`。确认额度后立即安装当前进程冷却，按原流程记录并发布账号状态。现有模型、Spark 和请求级错误的优先级应保持各自作用范围。
- 跨节点持久化复用 `backend/internal/provider/postgres/provider_states.go::SetRateLimitedIfLater` 和既有调度快照发布。多个回包并发写入时，以较晚的有效重置时间为准。账号是否可被选中由 `rate_limit_reset_at` 等有效状态决定，管理端的 `schedulable` 开关保持管理员的设置。
- 如果持久化或快照发布失败，这笔请求依然排除已经失败的账号。记录发布失败以便核对其他节点何时收到冷却。整个换号流程复用已有的健康观察，每次实际失败只应用一次冷却处理。

### 3. 在 HTTP 请求循环执行一次备用尝试

- 在 `backend/internal/gateway/text/responses.go::RunResponses` 的 `RetryReady` 后、普通 OpenAI 429 原账号重试前，分出额度耗尽处理。原生 Responses 和复用这一循环的 OpenAI 兼容入口一起验证。
- 在 `backend/internal/gateway/text/messages.go::RunMessages` 覆盖通用 Messages 的 OpenAI OAuth 路线。复用同一额度决策，并按实际重试类型设置 `openAIRetryID`。通用 `FailoverState.HandleFailoverError` 继续支持现有平台及其行为。
- 在 `gateway/httpapi/openaiattempt` 复用 `RetryReady`、`PrepareRetry(failure, false)` 和 `WithImmediateProviderSlot`，补齐各入口的会话检查和换号准备。额度专用判定要求业务输出为零，通用的 `SafeToFailoverAfterWrite` 仍用于它原来的场景。
- 由现有 attempt 清理释放首个提供商槽位和未完成的会话登记，用户级请求租约随整笔请求保留。锁定首次额度失败，避免备用账号选择错误、满槽、兼容性跳过或准入耗尽覆盖它。备用账号成功则走现有完成与记账入口，沿用原请求 ID 和幂等计费键。备用已开始执行且返回明确的其他业务错误时，交给该入口现有的失败规则。
- WebSocket、Live、图片和计数入口可以接收公共分类用于日志，首版保持这些循环的重试决策。WebSocket 已升级的请求没有独立的 HTTP 429 响应，生产样本中的客户端 HTTP 429 因此用来验收一期 HTTP 路线。后续 WebSocket 实施前分别验证原生池、透传、HTTP 桥、逐轮重放完整性与账号归属。

常规执行顺序如下。

```text
A 返回上游额度 429
    → 记录账号冷却并排除 A
    → 检查当前请求可以重放
        失败 → 发送原额度失败
        成功 → 释放 A 的尝试资源，消耗现有换号次数并选择可立即占槽的 B
                无合格 B 或准入时间耗尽 → 发送原额度失败
                B 可执行 → 转发同一请求，按最终结果结算
```

## 三、回归用例与发布

- [x] **先更新失败用例**。用合成 OAuth 账号 A、B 还原真实 429。A 返回 `usage_limit_reached` 后，当前行为直接结束。实现后验证 A 只收一次，进入冷却，B 完成请求，用户只看到成功且只结算一次。
- [x] **覆盖输入与协议**。原生 Responses HTTP、兼容 Chat、Messages 各验证一条。SSE 覆盖 HTTP 200 下的 `error` 与 `response.failed` 嵌套额度事件、网关心跳前后和已提交业务输出后的处理。结构化标记缺失、普通限流或 Spark 额度仍走各自原有路径。
- [x] **覆盖退出和资源归属**。验证无备用、备用满载、预算用尽、客户端取消、原账号续接、Guardian 和带已消耗用量的流。确认首笔 429、终态格式、可用的重试提示、Redis 槽位释放与用量去重。保留 `TestOpenAIRateLimitExhaustionDoesNotSwitch`、`TestOpenAIRateLimitSwitchRequiresLocalCapacityProof` 和 `TestOpenAIMessagesRateLimitExhaustionRetainsAccount` 的普通 429 断言。
- [x] **覆盖持久化并发**。复用 `TestSetRateLimitedIfLaterDoesNotShortenReset`，补充两个网关同时写冷却、一个节点已发布而另一个节点仍持有旧快照、写入失败后请求级排除仍然生效的用例。保留 WebSocket 原账号重试测试。
- [x] **执行本地检查**。先跑相关 Go 单测，再用本地模拟上游和隔离的 Redis、PostgreSQL 跑双账号端到端测试。验证模型输出与正确的前置状态连线后构建镜像。

```bash
go -C backend test ./internal/upstream/openai ./internal/provider/provider \
  ./internal/gateway/provider ./internal/gateway/forward ./internal/gateway/failover \
  ./internal/gateway/text ./internal/gateway/httpapi/openaiattempt \
  ./internal/gateway/httpapi ./internal/gateway/ws

go -C backend test -tags=integration ./tests/integration/provider \
  -run 'TestProviderRepoSuite/TestSetRateLimitedIfLaterDoesNotShortenReset' -count=1
go -C backend test -tags=integration ./internal/app \
  -run '^TestOpenAIOAuthQuota(MultiNodeCooldown|BusyBackup|WriteFailure)$' -count=1
```

本地回归见 [HTTP、SSE 与结算用例](../../backend/internal/app/openai_oauth_quota_scenario_test.go)和[双节点冷却及 Redis 槽位用例](../../backend/internal/app/openai_oauth_quota_scenario_integration_test.go)。本地 `linux/arm64` 镜像 `tokenrouter:oauth-quota-failover-local` 已构建，容器版本检查返回 TokenRouter 0.8.1。生产单节点灰度待执行。

发布时先更新一个节点，沿用原生产镜像作为回退点。用同节点、同分组和模型的请求量作分母，观察明确额度失败数、可换号数、换号成功数、最终客户端 429 和换号请求的 P95。以请求 ID 对照上游 attempt 和最终结果，区分普通限流、账号额度和固定会话。观察到可换号样本实际完成且计费与会话归属符合预期后继续滚动切换。出现重复结算、错误续接或合格请求的 429 增加时，摘除试点节点并切回基线镜像。实现时同步更新 `docs/architecture/provider_scheduling_and_cache.md` 和 `docs/fork_customizations.md`。

本方案复用现有账号字段、共享 Redis 槽位、上游协议和 30 秒准入策略。预计无需数据库迁移。
