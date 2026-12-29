# 云桥词元二开功能与上游合并指南

云桥词元基于 TokenFlux/TokenRouter。做功能优化或同步上游前，先按下表找到受影响的行为，再到对应实现和测试核对。上次整版比对以二开 `3dbd1abb33` 和官方 `72943f4ee5` 为准。官方基线包含 `v0.8.1`（`14f8cb902b`）及标签后的三个提交。两棵源码树相差 1,074 个路径，其中包括迁移改名、生成代码和界面素材。[二开与官方源码差异](https://github.com/ZoraMoore/TokenRouter/compare/72943f4ee5bfa51ff6c730792949c29b11271a98...3dbd1abb33d206ec5739ffe6921bc9253eded683) · [该轮合并和验收记录](handoff/upstream-merge-20261202.md)

| 这次准备改什么 | 先读哪里 |
| --- | --- |
| 新增、修改或删除二开功能 | [每次二开如何维护本清单](#maintain_customizations) |
| 收费、报价、充值、兑换 | [计费与支付](#billing_and_payment) |
| Codex、HTTP/WS、协议转换、流式用量 | [网关与协议](#gateway_and_protocol) |
| 号池、重登、推流、维护计划、鹈鹕测智 | [账号与智能运维](#provider_operations) |
| 前端、用户可见范围、集群监控、镜像和文档站 | [站点与部署](#site_and_operations) |
| SQL、配置升级、旧部署兼容 | [数据与迁移](#data_compatibility) |
| 官方实现与本地扩展共用的代码 | [上游实现与二开接入点](#upstream_ownership) |
| 选择新的官方提交、判断冲突、更新本清单 | [下一次上游合并](#upstream_merge) |

<a id="maintain_customizations"></a>
## 每次二开如何维护本清单

每次二开或合并上游前，先读当前分支的这份清单，对照本次改动找出受影响的功能和回归用例。

1. 新增二开时，在同一次变更中写入与上游的差异、实现入口和验证方法。
2. 修改二开时，在同一次变更中更新原条目，写明现在的行为，并更新实现和测试链接。
3. 删除二开时，在同一次变更中从本清单删除对应条目、专属目录项和失效链接。只删除部分行为时，保留仍然生效的部分。

每次合并完成后，用最终代码和测试复核受影响的条目。上游已完整覆盖的功能，在确认本分支没有额外差异后移出清单。意外丢失的二开行为先按回归排查。删除原因和历史取舍可从 Git 提交或当次交接记录追溯。

<a id="billing_and_payment"></a>
## 计费与支付

| 功能 | 相对官方基线要保留的行为 | 核对入口 |
| --- | --- | --- |
| 下游倍率与余额查询 | 用网关 Key 读取本站 Token 倍率和钱包余额。核对同组不同用户、同值专属倍率、改价后复查、高峰边界和复合 Key 权限。保留原有 Key 配额、订阅余量和主动探测上游的停用状态。 | [接口约定](interfaces/http_api.md#key_billing_probe) · [倍率实现](../backend/internal/gateway/httpapi/api_key_billing.go) · [倍率用例](../backend/internal/gateway/httpapi/api_key_billing_test.go) · [余额用例](../backend/internal/usage/httpapi/public_handler_test.go) |
| 两个 Fast 开关 | 提供商启用 `openai_default_fast_pricing_enabled` 后，API Key 提供商最终按 Fast 做 Token 结算且目录有价时，用户费用取模型目录 Fast 价，涵盖客户端和网站 Key 等策略开启的 Fast。OAuth 提供商还要求客户原始请求明确选择 Fast。其他情况按分组规则处理，`free_openai_fast` 让符合条件的 OpenAI Fast 按同组 Standard 结算。提供商统计取分组成本，重试按最终提供商选择规则。 | [结算规则](domains/routing_and_billing.md#openai_fast_settlement) · [双开关、强制提档与缺价用例](../backend/internal/gateway/completion/record_external_test.go) |
| 响应档位、Ultra Fast 与长上下文 | 保留 EDU 的加速限制及提供商选配的响应档位计费。关闭响应档位计费时，API Key 的 `priority`/`fast` 请求遇到 `default` 回显仍按出站 Fast 结算，涵盖客户端和网站 Key。Ultra Fast 的 Token 费用按命中档的标准价乘 6。长上下文分别按输入、输出和缓存各自的目录比例换算，显式零价有效。公开报价和实际结算共用换算规则。 | [档位准入](interfaces/openai_upstream.md#openai_fast_policy) · [长上下文价格用例](../backend/internal/billing/pricing/models_dev_test.go) |
| 独立图片倍率 | `image_rate_independent` 开启时，图片使用价格配置的 `image_rate_multiplier`，覆盖普通分组、用户和套餐倍率。改价需一起核对公开报价、同步图片结算、创作台和批量任务的预占快照。 | [计费设置](domains/routing_and_billing.md#group_model_pricing) · [报价](../backend/internal/billing/public_quote.go) · [结算](../backend/internal/gateway/completion/settlement.go) |
| 易支付查单 | 官方基线使用 POST 查单。本分支主动查单使用 `GET /api.php`，下单和退款仍走 POST。传输失败保留取消和超时语义，其余错误返回固定说明，避免携带含商户凭据的 URL。回调沿用签名、金额校验与幂等处理。 | [查单实现](../backend/internal/payment/provider/easypay.go) · [传输与回调用例](../backend/internal/payment/provider/easypay_test.go) |
| 满减券、限领和迟到付款 | 达门槛的充值订单在下单事务中占券，按折后实付计渠道费用，按充值面额算到账权益。取消或过期按渠道确认结果退券。迟到付款时原券已被另一订单占用或核销，订单进入 `PAYMENT_REVIEW`。余额码和充值券共用同一时段的主动领取额度。 | [支付与权益](domains/payments_and_entitlements.md) · [竞争占券、迟付、跨类型限领集成测试](../backend/tests/integration/payment/recharge_coupons_integration_test.go) |
| 个人倍率显示和 CSV | 特定付款用户与分组的使用明细、倍率浮层、个人及本人团队的 Key 页面沿用展示倍率。用户使用记录页的前端 CSV 与页面取同一展示值，余额、订单金额、后台和服务端使用实际账务数据。 | [展示规则](../frontend/src/utils/userRatePreview.ts) · [用户用量页与导出](../frontend/src/views/user/UsageView.vue) |

<a id="gateway_and_protocol"></a>
## 网关与协议

| 功能 | 上游与二开的分工 | 核对入口 |
| --- | --- | --- |
| Astra OAuth 视频桥接 | 按分组开启，按账号预检视频工具，绑定同一账号取帧，分轮计价，父请求结算一次。 | [规则](interfaces/openai_upstream.md#astra_video) · [桥接](../backend/internal/gateway/httpapi/astra_codex.go) · [回归](../backend/internal/gateway/httpapi/astra_codex_test.go) · [计价](../backend/internal/gateway/completion/video_pricing.go) |
| Astra 托管视频 | 仅为通过能力筛选的 API Key 账号上传，推理结束后删除远端文件。 | [转发](../backend/internal/gateway/video/hosted.go) · [验证](../backend/internal/gateway/video/hosted_test.go) |
| Astra MP4 文件 | 共享配额与租约，按原始 Key 校验归属。 | [入口](../backend/internal/gateway/httpapi/astra_files.go) · [存储](../backend/internal/gateway/video/store.go) · [验证](../backend/internal/gateway/video/store_test.go) |
| Astra 音频 | 按分组开启音频输入，Chat 转 Responses 保持音频字节与顺序。 | [编码](../backend/internal/protocol/codec/responses/legalize.go) · [样本验证](../backend/internal/gateway/httpapi/astra_media_test.go) |
| Astra 持久推理 | 分组独立控制公开和 Codex 持久推理，按固定上限降级或拒绝，保留请求档位。 | [分组权限](interfaces/openai_upstream.md#astra_group_permissions) · [表单测试](../frontend/src/views/admin/__tests__/GroupsView.tabs.spec.ts) · [策略](../backend/internal/gateway/requeststate/persistent.go) · [验证](../backend/internal/gateway/requeststate/persistent_test.go) |
| Gemini 原生内联图片 | 部分上游会忽略下划线写法的图片字段。网关转发前统一使用 `inlineData` 和 `mimeType`，兼容客户端混用两种写法。 | [字段规则](interfaces/gemini_upstream.md#gemini_protocol_dispatch) · [请求处理](../backend/internal/protocol/gemini/empty_parts.go) · [双图转发测试](../backend/internal/gateway/provider/googleforward/gemini_attempts_external_test.go) |
| Codex 独立条目与 `call_id` 配对 | HTTP 配对校验前先运行二开的 `NormalizeCodexClientItems`，按结构把跨任务、自动化等独立条目改写为用户消息。随后运行上游的 `NormalizeCodexBootstrapsForClient`，对官方 Codex 客户端剩余符合条件的缺号 `function_call_output` 做兜底。WebSocket 的缺号转写入口使用上游归一化。二开保留服务端托管搜索的配对例外，允许 `execution: "server"` 且显式 `call_id: null`。普通工具结果仍按调用编号或有效续接引用配对。 | [HTTP 处理顺序](../backend/internal/gateway/httpapi/openai_text_responses.go) · [WebSocket 转写](../backend/internal/gateway/ws/normalize.go) · [二开归一化用例](../backend/internal/gateway/requeststate/codex_client_items_test.go) · [上游兜底用例](../backend/internal/gateway/requeststate/codex_bootstrap_test.go) · [工具适配与终态还原](../backend/internal/protocol/convert/tools_responses_test.go) |
| 指令与缓存前缀 | OAuth 按最终出站模型选择生产模板，覆盖映射、Compact 与生图主控。GPT-6.2 系列在适用的全量历史请求中将默认基础指令放到首条 `developer` 消息，保留显式指令和续接语义。 | [按模型选模板](../backend/internal/upstream/openai/constants_test.go) · [OpenAI 接口约定](interfaces/openai_upstream.md) |
| 会话身份与生图 | 下游 Key 轮换可沿用设备身份，会话、线程和缓存键按 Key 隔离。OAuth 生图及编辑为同一请求的重试保留会话种子，图片工具模型和文字主控各自接受资格检查。 | [会话隔离用例](../backend/internal/upstream/openai/provider_identity_test.go) · [生图请求入口](../backend/internal/gateway/httpapi/openai_images_responses_execution.go) |
| 提供商队满回退 | 提供商本地等待队列满时，可迁移请求在本次排除该账号，按现有切换次数重选同组合格账号。回退目标需要取得原子并发名额，满并发候选继续跳过。候选耗尽输出队满错误，普通粘性、账号归属及用量由现有执行流程处理。 | [调度与等待](architecture/provider_scheduling_and_cache.md#粘性与等待) · [Responses 回归](../backend/internal/gateway/text/responses_test.go) · [选择回归](../backend/internal/gateway/provider/selection/compatible_test.go) |
| 搜索历史、原生压缩与流终态 | 回放搜索历史时按需补工具声明。原生 Compact 核对压缩输出并保留原有条目。收到 `[DONE]` 却缺少正式终态时，尚未交付业务事件的请求按预算处理重试，已写出内容的流在可写时发送一次失败终态。日志区分终态缺失与发送失败。 | [搜索回放](../backend/internal/upstream/openai/web_search_history_test.go) · [原生压缩场景](../backend/internal/gateway/httpapi/native_compaction_scenario_test.go) · [终态处理](architecture/gateway_request_lifecycle.md) |
| Gemini 缓存用量 | 早到的缓存计数、结束帧和中途断流由官方共用读流器处理。二开在同一读取结果上补充 `audit.gemini_usage` 有界数值审计，以便对照最终结算与流是否完整。审计只记录数值和状态。 | [缓存用量矩阵](../backend/internal/upstream/gemini/cache_usage_scenario_test.go) · [审计实现](../backend/internal/upstream/gemini/response_usage_audit.go) · [审计回归](../backend/internal/upstream/gemini/execute_test.go) |

<a id="provider_operations"></a>
## 账号与智能运维

| 功能 | 本分支保留的行为 | 核对入口 |
| --- | --- | --- |
| OAuth 模型策略与导入导出 | 全局最终型号白名单按映射后的 ID 检查，账号自己的名单、原生协议与 Spark 模型限制继续生效。生图路线同时核对主控和图片型号。新建、复制、导入及 CRS 同步要采用相应默认值。Sub2API 账号文件支持可选代理引用，目标实例管理分组。 | [OAuth 全局名单](interfaces/openai_upstream.md#oauth_final_model_whitelist) · [名单回归](../backend/internal/provider/openai_model_whitelist_test.go) · [导入格式用例](../backend/internal/provider/transfer/archive_test.go) |
| OpenAI OAuth 跨节点限流恢复 | 429 写入成功后由共享状态管理长期限流。一个节点确认额度恢复后，其他节点的旧限流不能继续阻挡账号到原定重置日。回归覆盖写入失败、并发新限流和独立停调。 | [调度规则](architecture/provider_scheduling_and_cache.md) · [限流处理](../backend/internal/provider/health_rate_limit_observation.go) · [双节点恢复](../backend/internal/provider/health_rate_limit_observation_test.go) · [上游响应回归](../backend/internal/provider/provider/openai_response_health_test.go) |
| 401 重登与维护计划 | 单个、批量和定时重登均在原提供商上更新 OAuth 凭据。按提供商 ID、邮箱、工作区和用户核对唯一档案，保留原配置、额度、用量、费用和计划目标。重试沿用同一任务，旧版替换任务转人工核对。定时复检须收到完整的 HTTP 200 才清理原认证错误。 | [重登执行器](../backend/internal/provider/relogin.go) · [Revive 合同测试](../backend/internal/provider/provider/revivetoken_test.go) · [用量与费用集成测试](../backend/tests/integration/provider/relogin_integration_test.go) · [暂停与复检](../backend/internal/provider/postgres/maintenance_integration_test.go) |
| 保存后推流 | 可从多个启用分组迁移符合模型资格的普通 HTTP Responses 粘性会话，保留剩余 TTL，执行中的请求留在原账号。按 EDU/Gmail 来源配对、目标并发和新请求实测结果继续加量。WS 续接归属有独立约束。 | [账号操作与进度](operations/provider_maintenance.md#provider_operations) · [推流选择](../backend/internal/provider/operation/traffic/push_test.go) · [原子迁移与重试](../backend/internal/scheduler/rediscache/sticky_move_test.go) |
| 测智、复检与作品展示 | 单账号和群体测试均可选择探针、题目或 ModelTrace 指纹。分组鹈鹕、糖果及自定义题保留题面、原始回答和历史判定。绘图完成后在隔离预览中显示。糖果初错触发定向复检，确认答错才停调，限流或上游错误保留未判定。网页和 Key 读取作品分别受展示开关与分组权限控制。 | [群测操作](operations/provider_maintenance.md#provider_iq_tests) · [群测回归](../frontend/src/views/admin/providers/__tests__/ProvidersView.selectAllResults.spec.ts) · [分组计划与画廊](operations/provider_maintenance.md#pelican_group_tests) · [复检集成测试](../backend/internal/provider/postgres/maintenance_recheck_integration_test.go) · [作品访问用例](../backend/internal/routing/pelican_showcase_test.go) |
| 邀请、次数与额度重置 | 管理员可查询合资格 OpenAI OAuth 主账号的活动与可用次数，确认后邀请或消费重置次数。发送结果不确定时保留状态供核对，重置成功后的恢复尊重人工调度开关。 | [提供商运维](operations/provider_maintenance.md) · [邀请与重置用例](../backend/internal/provider/provider/codex_invite_test.go) |
| OpenAI API Key 的 BPS 认证错误 | 上游返回 401 且命中指定的 Excel BPS 错误码和消息时，当前请求可以换用其他提供商，账号保留原状态和调度开关。其他 401 继续走凭据错误处理。 | [提供商错误处理](operations/provider_maintenance.md) · [调度资格回归](../backend/internal/provider/provider/upstream_health_test.go) |
| OpenAI Cyber 模型授权拒绝 | 上游 HTTP 403 明确拒绝当前模型的 Cyber 访问计划时，网关向客户端返回拒绝，并跳过重试、换号和账号健康更新。 | [OpenAI 上游错误处理](interfaces/openai_upstream.md) · [授权拒绝回归](../backend/internal/gateway/httpapi/openai_response_errors_test.go) |

上述自定义管理操作同时登记到上游的 MCP 管理操作目录。新增或移动路由时一并核对权限、确认流程及路由清单，确保应用可完成启动。[路由登记回归](../backend/internal/app/http_routes_registration_scenario_test.go) · [MCP 接口约定](interfaces/mcp_management.md)

<a id="site_and_operations"></a>
## 站点与部署

| 范围 | 本分支保留的行为 | 核对入口 |
| --- | --- | --- |
| 首页、模型广场与控制台 | 匿名首页只显示已开启的统计项，保存其他设置须保留原选择。模型广场按当前可见分组展示型号和价格，支持桌面及移动切组。管理端模型候选和图标动画按需加载。 | [首页场景](../frontend/src/views/__tests__/HomeView.spec.ts) · [广场场景](../frontend/src/views/__tests__/ModelMarketplaceView.spec.ts) · [界面规范](architecture/frontend_ui_conventions.md) |
| 活跃用户与集群容量 | API 活跃人数按真实调用用户跨 Key 和节点去重，覆盖在途长请求。节点资源快照分别统计整机、应用额度及去重后的磁盘，集群 CPU 按核心数加权。下线节点和缺失指标单独表示。 | [活跃人数用例](../backend/internal/identity/api_activity_test.go) · [容量聚合用例](../backend/internal/ops/cluster_resources_test.go) |
| 出站 TLS 模板 | 出站模板区分扩展 13 和扩展 50 的签名算法。历史入站及 CONNECT 来源的采集模板须经验证和批准才进入候选列表及运行缓存。管理员的显式采集和手工模板仍可使用。 | [传输规则](operations/upstream_transport_security.md) · [模板存储筛选](../backend/internal/egress/postgres/tls_profile_repo.go) |
| 镜像、静态资源与用户文档 | 定制镜像由根 Dockerfile 构建，前端构建堆 4096 MiB。独立 `website-docs/` 使用 VitePress 单独发布，排除在主镜像构建上下文之外。多节点共用数据库与 Redis，UI 静态资源按内容校验后增量发布，滚动更新前先排空节点。 | [用户文档站](../website-docs/README.md) · [多节点部署](operations/deployment_and_migrations.md#multi_node_deployment) · [资源发布回归](../deploy/tests/publish-ui-assets-test.sh) |
| 网关滚动启动 | 共享 Redis 的节点启动时按到期时间回收并发槽，保留其他节点持有的有效用户槽、提供商槽和等待计数。 | [滚动切换](operations/upgrade_notes.md) · [启动并发回归](../backend/internal/app/scheduler_test.go) |

<a id="data_compatibility"></a>
## 数据与迁移

| 官方变更 | 二开账本及验收点 |
| --- | --- |
| 迁移文件按编号顺序执行 | 二开 `259` 记录 TLS 模板验证元数据。官方 `259–296` 对应二开 `260–297`。二开 `298–313` 包含独立图片倍率、鹈鹕题库和计划、充值券、账号操作、限领和重登复检。保留已经执行的文件名与内容。 |
| 官方 `297–322` | 对应二开 `314–339`。迁移按完整文件名和校验和识别。后续先核对分支已有编号与目标库账本，再为新增文件按顺序分配编号，并同步测试、执行器的文件名例外及升级说明。[完整映射](handoff/upstream-merge-20261202.md#数据迁移与配置-v2) |
| 选择性合并 `341` 至 `344` | 依次对应官方 `324`、`327`、`342`、`350`。保留本地免费 Fast、独立图片倍率、鹈鹕测智版本判断和已停用计划的测试历史。见[升级与回退](operations/upgrade_notes.md#provider_protocol_upgrade)、[旧库回归](../backend/tests/integration/migrations/provider_protocol_upgrade_integration_test.go)和[价卡读写](../backend/internal/routing/postgres/pricing_config_integration_test.go)。 |
| 二开 `340` | [迁移 340](../backend/migrations/340_retire_astra_group_discount.sql) 清理旧分组的 Astra 单模型折扣。核对[升级范围](operations/upgrade_notes.md#retire_astra_discount)、[价卡迁移](../backend/internal/routing/postgres/pricing_config_models_integration_test.go)和[报价与扣费](../backend/internal/gateway/completion/record_external_test.go)。 |
| 用量字段与计费配置 | 二开 `315` 将旧延迟字段保存在 `legacy_*` 列，`321` 添加用量归属约束，`339` 验证历史记录。官方 `320` 删除 `free_openai_fast`，本分支 `337` 保留列和已有值。空库安装、从旧账本升级及存量布尔值各有独立验收。[升级说明](operations/upgrade_notes.md) · [迁移 337 回归](../backend/migrations/pricing_config_free_openai_fast_migration_test.go) |
| 配置 v2 | 沿用官方配置升级器，核对各节点身份、集群成员、生图并发、支付配置和重登环境引用。使用同一配置副本比较升级前后生效值。[配置 v2](operations/upgrade_notes.md#config_version_2) |

<a id="upstream_ownership"></a>
## 上游实现与二开接入点

| 归属 | 同步时如何处理 |
| --- | --- |
| 首批修复 | 在 `2e996d5d1` 与本地原 ID 重登上选取官方 [v0.10.3](https://github.com/TokenFlux/TokenRouter/releases/tag/v0.10.3) 中的额度窗口、幂等、OAuth 观测身份、缓存键、工具回放、面板会话、创作台、HTTP 连接池、支付审计、旧支付配置和搜索计数修复。按下方接入点检查行为，保留本地网关与配置 v2。 |
| 写入和重放 | [官方幂等](https://github.com/TokenFlux/TokenRouter/commit/8539ae3f2c338790e4682ebf6526aa4ddbb71359) 按操作者和路由区分新键。先检查保留期内的旧回执，重登仍核对路径 ID、完整身份和授权版本。[回调回归](../backend/tests/integration/provider/relogin_integration_test.go) · [幂等规则](interfaces/http_api.md#write_idempotency) |
| 缓存键和额度 | 仅取 [GPT-6.x 识别](https://github.com/TokenFlux/TokenRouter/commit/7d3794a610e1083e90e7fc5442c1b7435ef7ea3f) 和 [多轮前缀稳定性](https://github.com/TokenFlux/TokenRouter/commit/860400430b9f18c8e0707e0821749f6ff080f2ea)。保留显式键、调用方隔离和 Astra 指令布局。Key 窗口按业务时区核对两种存储，提供商重登保留累计。[提示缓存](interfaces/openai_upstream.md#openai_session_identity) · [跨存储回归](../backend/tests/integration/billing/key_windows_scenario_integration_test.go) |
| 独立工具与平台 | 上游 [DeepSeek 搜索和抓取](https://github.com/TokenFlux/TokenRouter/commit/ad03e0dc5541bd3d99c580d8abf8abfa8683f05d)、[OCR 和语音](https://github.com/TokenFlux/TokenRouter/commit/2f0c409b11a3be7181d28a74300f1ccde07f88dc)、[搜图](https://github.com/TokenFlux/TokenRouter/commit/2cdc2e475316c781e213871b4da6385b69af70b8) 与 [MiniMax](https://github.com/TokenFlux/TokenRouter/commit/f8b263509fd1cda38589a924ff78c427597ac149) 接入本地 v2 配置和网关。测智按分组选号时，MiniMax 探针使用所选原生文字端点。复核[测智路由](../backend/internal/app/routing_pelican_test.go)、[分组准入](interfaces/protocol_capabilities.md)、[搜图费用](../backend/internal/app/gateway_deepseek_tools_test.go)和 [M Plan 用量](../backend/internal/upstream/minimax/usage_test.go)。 |
| OpenAI 账号与推流 | 承接官方 [Spark 影子下线](https://github.com/TokenFlux/TokenRouter/commit/fa3395d9d4dfb12e8392fd98a71766445b5f121f) 和 [Live 下线](https://github.com/TokenFlux/TokenRouter/commit/caaff336ab314f6302e3007c75b0583e1c8023dd)。普通提供商直接持有凭据，重登继续核对原 ID 和完整身份。推流按普通并发槽核算剩余容量。复核[原 ID 重登](../backend/tests/integration/provider/relogin_integration_test.go)和[粘性迁移](../backend/internal/scheduler/rediscache/sticky_move_test.go)。 |
| 官方实现 | 协议转换 IR、插件、MCP 框架、Infini 支付和 DeepSeek Harness 随官方主线维护。涉及协议重构时将本分支的工具回放接到新入口，涉及 MCP 的管理操作继续覆盖自定义路由。[协议转换](architecture/protocol_conversion.md) · [插件系统](architecture/plugin_system.md) |
| 两边已有相同行为 | 在这两个基线提交中，PostgreSQL 请求快照批写的实现相同，分支仍保留相关集成测试。Gemini 读流同样使用官方实现，二开维护的是审计扩展。[快照集成测试](../backend/internal/requestlog/postgres/store_integration_test.go) · [Gemini 读流器](../backend/internal/upstream/gemini_stream.go) |

<a id="upstream_merge"></a>
## 下一次上游合并

1. **固定两个提交。** 在二开工作分支上确认 `git remote -v`，区分 `TokenFlux/TokenRouter` 与 `ZoraMoore/TokenRouter`。获取选定的官方标签或提交，记录其完整 SHA 和改动前的二开 SHA。下面的示例以官方 `main` 为目标，只获取对象和查看两侧差异。

   ```sh
   git fetch --no-tags https://github.com/TokenFlux/TokenRouter.git refs/heads/main
   fork_before=$(git rev-parse HEAD)
   upstream_target=$(git rev-parse 'FETCH_HEAD^{commit}')
   common_base=$(git merge-base "$fork_before" "$upstream_target")
   git diff --name-status --find-renames "$common_base" "$fork_before"
   git diff --name-status --find-renames "$common_base" "$upstream_target"
   ```

2. **按行为审查两侧改动。** 既看同名文件，也沿输入、结算、存储及前端调用检查自动合并和文件移动。二开专有功能保留整条入口，上游重构按新接口接回业务规则。官方已有等价实现时保留业务回归用例，记录取代旧实现的提交。Ent 和 Wire 先处理输入，再根据合并后的源码重新生成。[同步工作流](operations/development_workflow.md#同步上游)
3. **用相同样例验收。** 计费对照用户扣款、提供商成本及 Key 配额，迁移核对券状态、Fast 开关、用量归属及历史延迟。以下是计费与支付的定向回归，支付集成测试使用 Docker。其他改动按上表选用例，再执行 `make verify` 和 `make security`。现有定制检查脚本只检查列出的约定，需要在 `.git` 为目录的普通克隆中运行。[验证矩阵](../skills/tokenrouter-custom-upgrade/references/validation.md)

   ```sh
   go -C backend test ./internal/gateway/completion -run '(ProviderDefaultFastPricing|FreeOpenAIFastChargesStandard)$' -count=1
   go -C backend test -tags=integration ./tests/integration/payment -run 'Test(RechargeCouponOrderCompetitionAndLatePayment|RedeemClaimLimitAcrossTypesAndPaidFulfillment)$' -count=1
   make check-docs
   ```

4. **更新二开记录。** 按[清单维护规则](#maintain_customizations)复核本次增改和删除，和代码一并提交。目标 SHA、冲突取舍、实测结果和待验证项记入交接文档。2026-12-02 的本地验收覆盖空库和合成 313 夹具升级，`make verify` 当时停在前端注释检查。Docker 集成套件和生产副本对账在该次交接中列为待办。[该次验收范围](handoff/upstream-merge-20261202.md#实施记录2026-12-02)

下一次合并时按提交内容核对已移植的功能。新迁移从本分支最大编号之后分配，跳过已完成映射的官方迁移。后续接入多币种支付时同时核对官方 `323`、`325`，对照充值券折扣、实付与退款金额。
