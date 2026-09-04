# 上游传输安全

本文描述 TokenRouter 到模型上游的代理、连接池、TLS 指纹、目标校验和直连回退边界；同时定义入站观测何时有资格成为出站 TLS 模板。入站抓包、可信 Nginx 头和 HTTP 限制的具体部署边界由边缘安全专题拥有。

## 章节导航

- [代理生命周期](#代理生命周期)：修改代理协议、健康、过期或回退时读取。
- [连接池隔离](#连接池隔离)：修改 client cache、HTTP/2 或账号隔离时读取。
- [TLS 指纹路由](#tls-指纹路由)：修改 profile、router 或采集器时读取。
- [目标与重定向校验](#目标与重定向校验)：修改 base URL、DNS 或 SSRF 防护时读取。
- [Header 与凭据边界](#header-与凭据边界)：修改 override 或认证传递时读取。
- [诊断与降级](#诊断与降级)：排查代理、TLS、直连和上游失败时读取。

<a id="upstream_proxy_lifecycle"></a>
## 代理生命周期

代理支持 `http`、`https`、`socks5` 和 `socks5h`，可保存过期时间、健康状态和延迟结果。管理端测试与周期健康检查使用真实代理链，但不得把代理密码写入日志或响应。

代理到期后，维护服务按配置选择：

- `none`：保持账号原绑定，调度仍按不可用代理处理。
- `proxy`：沿显式 fallback proxy 链寻找未过期目标。
- `direct`：允许账号解除代理并转为直连。

fallback 链循环、全部过期或目标缺失时保留可诊断失败，不能无限递归。代理替换或解绑后必须失效受影响账号的调度快照和 HTTP client 缓存；`direct` 是明确配置的降级，不是任意代理错误后的自动绕过。

## 连接池隔离

HTTP client 池可按 `proxy`、`account` 或 `account_proxy` 隔离，并有最大条目、空闲过期和逐出策略。隔离键还包含 TLS profile 等传输身份，防止不同账号或指纹错误复用连接。池配置变化要关闭/逐出旧 transport，不能只修改后续 key。

普通与 TLS 指纹上游传输都显式限制 DNS/TCP 建连和 TLS 握手阶段，当前默认各为 10 秒；TCP keepalive 探测间隔为 30 秒。HTTP 代理保留调用方的建连拨号器，SOCKS5/SOCKS5H 因会覆盖 `Transport.DialContext`，其 forward dialer 必须自行携带同等上限并响应请求 context。`ResponseHeaderTimeout` 只约束建连后的响应头等待，不能替代这些阶段超时。

直连、HTTP 和 SOCKS 可以使用 TLS profile。HTTPS 代理存在单独 transport 限制；OpenAI 等路径可在代理不支持 HTTP/2 时使用受控的 HTTP/1 回退。任何回退都只改变传输协商，不改变目标 allowlist、认证和账号归属。

<a id="upstream_tls_routing"></a>
## TLS 指纹路由

TLS fingerprint profile 描述 ClientHello/HTTP 行为，账号可以直接绑定 profile，也可以绑定 router。Router 依据平台、请求和配置选择 profile、User-Agent 或 originator；结果进入连接池隔离键。创建、批准、撤回、修改或删除会先失效共享缓存并发布跨实例通知；每个实例还会每 30 秒强制从数据库刷新一次，通知或缓存失败时清空本地自定义模板并 fail-close，避免撤回事件丢失后无限沿用旧批准状态。

TLS collector 把匿名公网观察与可发布模板严格分开。Nginx/TShark 日志属于 `anonymous_passive`，只用于聚合候选和版本趋势，不能自动标记为 Codex/Node、迁移到验证证据、写入模板库或绑定账号。可发布来源有两种：管理员创建的 `controlled_connect` 短期会话固定声明客户端族、版本、runtime、OS、架构、冷启动状态和 `chatgpt.com`/`api.openai.com` 之一；收集器作为 HTTPS CONNECT 终点只读取隧道内 ClientHello，随后主动断开，不连接目标、不转发 HTTP、Authorization、Cookie 或请求体。

`authenticated_ingress` 则从直接访问本站 Nginx 的正常 API 流量形成可发布候选，客户不需要配置代理、CA 或采集命令。Linux AF_PACKET observer 重组完整 ClientHello，以 HMAC 五元组摘要提交去敏结构；Nginx 用另一个 secret 覆盖注入同连接元组、连接请求序号、session reuse、ALPN 与 HTTP 协议，主服务只在 API Key 完整鉴权成功后消费并删除这些头。API Key 原文、IP/端口、flow ID 和客户映射都只在短 TTL 内用于配对，不持久化。每条连接只接受首个已认证请求，无法识别出受支持客户端族和版本、TLS 恢复连接或重复连接都不累计；采集链路任何失败均 fail-open，不改变客户 API 请求结果。

两种可发布来源都至少需要三个独立连接产生相同模板摘要，并通过当前 uTLS 构造器的本地回放。校验逐项比较 JA3、cipher、extension 顺序与长度、groups、签名算法、ALPN、supported versions、key-share 组/长度、PSK mode、session ID 长度和 compression；random、session ID 内容、key-share 公钥和具体 GREASE 值既不保存也不比较。未知扩展、无法表达的 padding/certificate-compression/ALPS、PSK resumption 和非空 session ticket fail-close，不能退化为空 `GenericExtension`。本地回放通过后，`controlled_connect` 只验证会话固定目标；`authenticated_ingress` 默认要求 `chatgpt.com` 与 `api.openai.com` 两个目标都完成无凭据 TLS-only 握手并立即关闭，任一失败都不建模板。两条路径都不发送 HTTP 或业务请求。

自定义模板持久化验证来源、客户端分类证据、本站观察 SNI、独立连接数、校验器版本、模板字段摘要、采集/回放 JA3、目标握手结果和时间。`authenticated_ingress` 验证成功且启用自动创建时只向模板库增加或匹配 `verified` 记录；自动记录默认 `approved_for_use=false`、`random_pool_eligible=false`，管理员通过审批接口明确发布前不会进入可绑定列表、账号、Router 或随机池。只有已批准、摘要仍匹配的 `verified` 模板才有资格进入这些运行时配置；手工/YAML与迁移前模板是 `draft`，修改已验证握手字段会变为 `stale`。ID 为 `0` 的代码内置 Node.js 模板不经过数据库模板门禁。TLS 验证只证明 ClientHello 可复现和目标 TLS 可连接；当前不采集或复现 HTTP/2 SETTINGS、伪头顺序、WINDOW_UPDATE、PRIORITY、TCP、连接复用或请求时序，不能把模板解释为完整 Codex/Claude Code/Node 网络栈，也不能据此承诺不会触发上游风控。

验证目标也是运行时边界：OpenAI OAuth/Codex 只能解析在 `chatgpt.com` 验证的自定义模板，不能使用只在 `api.openai.com` 验证的模板。验证 `api.openai.com` 只生成该目标的证据，不会自行扩大账号类型能力；当前 OpenAI API Key 账号仍不启用自定义 TLS Profile。

OAuth token/reset 等特殊请求可以使用专用 profile/UA，但仍遵守目标、验证状态和代理校验。

## 目标与重定向校验

自定义 base URL 在转发和账号测试等使用入口至少经过格式与 scheme 校验。启用 `security.url_allowlist` 后，入口还要求目标命中对应 host allowlist，并按 `allow_private_hosts` 决定是否允许本地或私网字面量地址；关闭 allowlist 时只保留最小格式校验，HTTP 还必须由 `allow_insecure_http` 显式放行，启动日志会提示 SSRF 检查已关闭。

只有在 allowlist 已启用且 `allow_private_hosts=false` 时，上游 HTTP client 才会在发起请求前解析目标 host，并对后续重定向重新执行解析后 IP 校验。允许私网或关闭 allowlist 都会跳过这层检查，因此不能把该配置状态描述成无条件的 DNS rebinding 防护。

平台默认端点、管理员允许的兼容上游和对象/媒体下载可能使用不同 allowlist，但都不能直接信任上游返回的任意 URL。默认上游 host 包含 Kimi/Moonshot、Zhipu/Z.ai 和 DeepSeek 官方域名；CN 周期监控只对这些官方 host 直接运行，自定义中继即使可用于手动请求，也必须在 allowlist 已启用且显式命中时才能被后台周期访问。Grok 视频 content 等下载通过服务端凭据代理时仍需验证任务归属和最终目标。

## Header 与凭据边界

Header override 只对 Anthropic/OpenAI/Kimi/Zhipu/DeepSeek 的 API Key 账号，以及 Grok 的 API Key/OAuth 账号生效。保存时会规范化名称和值并拒绝重复或非法条目，读取旧数据时还会再次过滤。Authorization、API Key、Proxy-Authorization、Host、Cookie、会话隔离头、hop-by-hop 和 transport 控制头都在禁止名单中，不能通过账号字段覆盖。OpenAI 的 `x-codex-routing-hint` 也属于网关自有控制头：出站构造会先删除调用方与账号覆盖提供的所有大小写变体，再仅为 OAuth 请求按最终模型和有效服务层级生成，API Key 路径不得透传。

构建器通常先写入平台认证、客户端身份和会话头，再在末尾应用允许的 override；因此允许项可以有意覆盖 User-Agent 等内置头，而禁止项不会遮蔽真实凭据或固定会话身份。新增转发路径时必须复用同一套过滤与应用函数，不能直接遍历原始 credentials。

代理 URL、API Key、OAuth token、AWS/Google 凭据和 TLS 采集内容不得进入普通错误、Ops body 或前端公开设置。错误日志只记录代理/TLS/profile ID、目标 host、阶段和脱敏分类。

## 诊断与降级

排障顺序应区分 DNS/目标拒绝、代理连接、代理认证、TLS 握手、HTTP 协商、上游状态码和响应解析。代理健康测试成功不证明特定 TLS profile/目标可用；账号测试失败也不应立刻把共享代理永久判死。

直连回退只在代理策略允许时发生。发生回退时记录原代理、选择结果和调度失效；如果安全目标校验失败，不得通过换代理或关闭指纹绕过。

相关文档：[边缘与 HTTP 入口安全](edge_security.md)、[账号维护](account_maintenance.md)、[网关错误响应策略](../interfaces/gateway_error_policy.md)。
