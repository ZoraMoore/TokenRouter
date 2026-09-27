# Excel Codex Bridge Sidecar

本文记录私有部署把 `excel-codex-bridge` 作为 OpenAI Responses 上游接入 TokenRouter 的运行契约。基于 v0.4.6 的本地版本 `0.4.6+multi.5` 支持一个 sidecar 导入多个 Sub2API 格式账号；TokenRouter 仍把该池作为一个 API Key 上游调度，不把池内 OAuth 凭据写入 TokenRouter 数据库。

## 架构与安全边界

请求路径为 `Responses 客户端 -> TokenRouter -> excel-sub2api -> bps.openai.com`。sidecar 与 TokenRouter 位于同一个私有 Docker 网络，不发布宿主机端口；容器以非 root 用户运行，根文件系统只读，删除全部 Linux capabilities，并使用两个独立文件密钥：数据面 API key 只交给 TokenRouter，管理 key 只供容器回环控制面使用。

管理端点 `/admin/session` 和 `/admin/accounts` 同时要求真实回环来源和管理 key。可以从 Excel 电脑执行 `push-session`，也可以在服务器使用 `import-accounts` 从标准输入导入已有 `.sub2.json` 文件。不得把管理端点接到反向代理、SSH HTTP 转发或公网入口。凭据只驻留 sidecar 内存，容器重启后必须重新导入；每个容器只运行一个 worker。

账号池面向同一部署者管理的多个账号，当前 TokenRouter 分组继续保持专属，只授权实际使用者。池内的账号隔离不构成独立租户认证或权限系统。

## TokenRouter 账号契约

TokenRouter 使用 OpenAI API Key 账号连接 sidecar：

- `credentials.base_url` 指向 `http://excel-sub2api:8000/v1`；
- `credentials.openai_workload_capabilities` 仅包含 `text_generation`；
- `extra.openai_passthrough=true`，保留 Responses 转发路径；API Key 的 custom/tool_search 兼容转换仍会运行，不能视为工具声明逐字节透传；
- `extra.openai_text_route_mode=force_responses`，避免降级到 sidecar 未实现的 Chat Completions；
- `extra.openai_responses_continuation_supported=false`，因为 sidecar 不承诺 HTTP continuation；
- 每个导入账号的并发默认 1，允许 1–32；TokenRouter 上游账号的并发是整个池的入站上限，需结合池容量设置，避免低于期望总并发。
- 四个 `-excel` 模型在账号中使用恒等映射，分组模型列表只保留这些模型；分组只允许 `openai_responses` 协议。

Responses 能力探测记录为 `supported` 只说明端点存在，不代表凭据可推理。以 `accounts-status` 检查有效期、暂停、冷却、在途请求和请求计数，再通过真实响应内容验证上游。

批量导入最多 100 个 OpenAI OAuth 账号、2 MiB，按 JWT 中的 workspace 与 member 身份组合去重更新，同一 workspace 的不同成员可独立入池。整批先校验 JWT 声明的账号一致性、`exp` 和并发，再原子合并；任一无效或重复项导致整批拒绝。JWT 解码不验证签名，上游仍是最终认证者。外层账号 `expires_at`、代理、分组、倍率和 refresh token 不导入；不会自动刷新 access token。

每个账号拥有独立 reader、HTTP client、图片和工具历史缓存。按并发占用与最久未使用轮换，有显式会话头或正文缓存键时维护最多 4096 条、一小时亲和；繁忙的亲和账号不自动切换。401/402/403 暂停账号直到重新导入，并只记录固定长度的脱敏错误类型；429 根据 `Retry-After` 冷却，瞬时 5xx 短暂冷却。仅在响应头尚未发送时尝试最多三个不同账号；SSE 开始后不换号重放。无可用账号统一返回 503，不把池内账号失效映射成网关 key 的 401/402。

当 `accounts-status.available_count=0` 时，TokenRouter 中对应上游账号应保持不可调度，避免无意义重试。导入新凭据后必须先通过 sidecar 真实请求验证响应内容，再恢复 TokenRouter 调度；仅有 HTTP 200、token 计数或导入成功都不足以证明模型输出可用。

## 会话同步与检查

在装有 Microsoft Excel 和官方 ChatGPT 加载项的电脑上登录后，使用与服务器匹配的 SSH 主机名执行：

```sh
excel-sub2api push-session --ssh operator@your-vps --sudo
excel-sub2api push-session --ssh operator@your-vps --sudo --watch 60
```

服务器侧检查：

```sh
docker exec -i excel-sub2api excel-sub2api import-accounts < 'accounts.sub2.json'
docker exec excel-sub2api excel-sub2api accounts-status
docker exec excel-sub2api excel-sub2api remove-account --id <状态返回的不透明账号ID>
docker inspect excel-sub2api --format '{{if .State.Health}}{{.State.Health.Status}}{{end}}'
docker compose config --quiet
```

多份文件分别导入会合并，重复导入同一账号会更新；更新/移除有在途请求的账号返回 409，结束后重试。旧 `import-session` 同样按账号合并，旧 `clear-session` 清空全部账号，旧 `session-status` 仅保留兼容汇总。`/healthz` 健康只代表进程存活。同步成功后应验证非流响应 `output` 中的实际文本和 SSE 终态，不能只凭 HTTP 200 或 token 计数宣称内容成功。

## 能力与限制

sidecar 提供 `/v1/models`、`/v1/responses`、SSE、工具调用和输入图片适配。没有开放 `/images/generations`、`/images/edits`、Chat Completions、Anthropic Messages、`/responses/compact` 或 WebSocket。请求须携带完整历史；`previous_response_id` 被显式拒绝。到期后需导入新 token。用量在 TokenRouter 中仍归属于单个上游账号，池内仅记录请求/失败次数，不提供逐账号费用结算。

该项目依赖非公开的 Excel 加载项后端，上游调整可能使其失效。在 Excel 以外使用该后端可能违反服务条款并导致账号受限；部署者应审阅代码、仅使用自己的账号，并接受这项运行风险。

<a id="excel_tool_relay"></a>
## 工具协议与失败处理

Excel 后端通过原生 `run_officejs` 携带客户端工具调用。sidecar 必须合并顶层 `tools` 与 Responses Lite 的 `input.additional_tools` 形成有效目录；additional_tools 是客户端声明元数据，写入工具提示后不再作为对话内容转发。两处重复完整名称以顶层声明为准。sidecar 在完整、成功的响应中验证传输封装、工具目录和参数，然后还原为客户端声明的 function/custom 调用；命名空间中的 custom 工具也要恢复独立的 namespace/name，并在工具历史缓存丢失后的回放中重建完整名称。`gpt-6-astra` 等无 `-excel` 后缀名称在 sidecar 入口会规范化，后缀不控制工具转换开关。

修复后的桥接对一批原生调用先整体校验，再发出可执行事件。目录缺失、封装错误、未声明工具、参数不匹配分别使用 `excel_tool_catalog_missing`、`excel_tool_envelope_invalid`、`excel_tool_not_declared`、`excel_tool_arguments_invalid`；未完成的调用或工具快照缺失使用 `excel_tool_stream_incomplete`。非流式转换失败返回 HTTP 502，流式转换失败发送 `response.failed`，日志只记录固定错误码。上游已经发送 failed/incomplete/cancelled 终态时保留其状态和用量，但删除原生工具调用。收到上游错误或未完整结束的工具项时不得补造可执行的成功响应。

即使客户端未声明工具，SSE 也必须经过拦截；任何中间快照、终态或断流收尾都不得放行未还原的原生工具。旧历史里的 `unsupported call: run_officejs` 仅能说明还原失败，不能据此断言 JSON 一定损坏；回放提示应要求检查目录、参数及封装。源码修复需要同时发布网关与 sidecar 才能覆盖整个链路，不能只重启客户端或修改模型后缀。发布前以隔离的模拟上游验证完整往返，真实桌面端工具执行仍需部署后验证。

## 回滚

工具协议修复同时替换 TokenRouter 主应用、TLS observer 与 Excel sidecar 镜像，不新增数据库迁移。发布前保留旧镜像、配置、数据库与 Redis 备份，以及与内存账号池的账号标识、有效期和并发一致的恢复凭据。sidecar 重建后必须重新导入全部账号，并比较账号数、成员身份、有效期与并发；不要仅凭健康检查成功恢复业务。

回滚时恢复备份中的主应用和 sidecar 镜像值，主应用与 observer 必须使用同一旧镜像。重新创建 sidecar 后用已验证的恢复凭据导入全部账号，再检查健康、成员数量和可用状态。此次没有 schema 变更，应用回滚通常无需恢复整站数据库，避免覆盖切换之后的业务写入；只有数据本身受损才按数据库恢复流程处理。
