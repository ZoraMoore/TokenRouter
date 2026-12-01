# TokenRouter 上游更新与二开合并方案（2026-12-02）

在 `merge/upstream-20261121` 上完成了截至 `72943f4ee5bf` 的上游源码合并，生产二开已接入候选代码，功能验收结果见末尾。源码合并、数据库演练和生产切换分别记录结果。M6c 及以前的操作见[上一份交接](upstream-merge-20261121.md)。

## 合并从哪里开始

| 用途 | 已核实的版本 |
| --- | --- |
| 当前二开分支 | `4b31d0ebb345427d97e82e7def9bd99c4e08b08f`，其中最后一次源码合并是 `d77836d32`。当前 `VERSION` 为 `0.7.4`。 |
| 已合入的上游 | `cf33fbe55e5710e5617a5fe47660167915b9446b`，即当前分支与本次上游目标的共同祖先。 |
| 上游正式版 | [v0.8.1](https://github.com/TokenFlux/TokenRouter/releases/tag/v0.8.1)，标签指向 `14f8cb902bad0b044710d6fd0e3a3c203d41e285`。 |
| 本次上游终点 | [72943f4ee5bf](https://github.com/TokenFlux/TokenRouter/commit/72943f4ee5bfa51ff6c730792949c29b11271a98)，含正式版之后的 3 个提交。 |
| 生产二开 | 主节点镜像 `tokenrouter:0.2.10-fast-pricing-20261130-83402c304138`。镜像修订标识为 `7108af6641311a8a704cd0b9239f3f881655a012+fast-pricing.83402c304138`。后半段是补丁摘要。 |

从共同祖先到目标，上游有 270 个提交，改动 2,373 个文件。从当前二开分支直接试合 M6d 有 43 个冲突文件，直接试合本次目标有 89 个。分段解决冲突后，后续各段应按当时的工作树重新计算。

在仓库根目录可复核本次范围。审核期间若上游继续更新，追加新的提交区间，保留本次核对过的终点。

```sh
fork_base=4b31d0ebb345427d97e82e7def9bd99c4e08b08f
upstream_target=72943f4ee5bfa51ff6c730792949c29b11271a98
git fetch --no-tags https://github.com/TokenFlux/TokenRouter.git "$upstream_target"
git merge-base "$fork_base" "$upstream_target"
git rev-list --count "$fork_base..$upstream_target"
```

## 先补齐上游

| 合入顺序 | 本段提交数 | 合并重点和验收依据 |
| --- | ---: | --- |
| M6d，到 `4ced45bb1` | 30 | 合并提供商及分组表单、设置加载、缓存写入计费、API Key 默认过期和号池重试。核对表单保存只提交可编辑字段，重登、多分组推流及公开统计的入口仍可访问。 |
| 协议转换重构，到 `0a16bd4f7` | 196 | 按上游批次审查各协议的编解码、工具调用和流式事件。网关在 `3a440aced` 切换到统一的中间表示（IR）。原先接在 `protocol/bridge` 的二开行为，按 HTTP、转换请求及 WebSocket 的实际入口分别验收。 |
| 正式版，到 `14f8cb902` | 41 | 合入用量转换记录、Ops 错误状态、Fast 报价、缓存和数据库查询改动。覆盖长会话历史、HTTP/WS 续接归属、取消后的部分用量结算。OpenAI API Key 的 HTTP 续接默认关闭，部署前盘点依赖 `previous_response_id` 的提供商。 |
| 版本号回写 `a8b9a89bb` | 1 | 核对 `backend/cmd/server/VERSION` 为 `0.8.1`。构建定制镜像时另记最终二开提交。 |
| [Infini 支付 `fd4c12f80`](https://github.com/TokenFlux/TokenRouter/commit/fd4c12f807fa51635067fdf4dbcfff4ace79b33a) | 1 | 合入 Acquiring v2 托管收银台、管理配置和回调。用测试商户夹具核对 Ed25519 请求签名、HMAC-SHA256 回调、币种与金额、迟到及重复付款只入账一次。Infini 自动退款维持上游的“不支持”结果。 |
| [DeepSeek Harness `72943f4ee`](https://github.com/TokenFlux/TokenRouter/commit/72943f4ee5bfa51ff6c730792949c29b11271a98) | 1 | 合入 DSH `0.2.2-rc.5` 语料及 Codex、Claude Code、Pi 的版本锁定。验收 Messages 解码接受省略 `budget_tokens` 的已启用思考请求，仍拒绝显式非正预算。非自适应 Anthropic、Bedrock、Vertex Messages 路线按原始 effort、模型目录和输出上限补入正预算，使其低于 `max_tokens`。 |

每段保留上游父提交，审查冲突文件及两侧自动合并的支付、网关和计费代码。Wire 装配或 Ent schema 冲突时，先合并输入，再重新生成并检查差异。每段记录终点、冲突取舍和测试结果。M6d 引入 `make check-docs` 时，给 `docs/handoff/` 增加与库外指南相同的索引例外，交接文件中的相对链接继续受检查。[上游文档检查器](https://github.com/TokenFlux/TokenRouter/blob/72943f4ee5bfa51ff6c730792949c29b11271a98/tools/check_docs.py)

## 再合生产二开

构建机 `/home/ubuntu/worktrees/upstream-merge` 的 Git 对象库中有 `bd230553b..7108af664` 的 6 个生产提交。12 月 2 日核实，这 6 个提交均未进入当前分支的 Git 历史。实施前在仓库外取好这段历史和原始补丁，完成上游合并后按下表移植。上游已有等价实现的部分保留对应回归用例。

核对更早的二开时，用 `git diff --name-status e9cb04e13 bd230553b` 比较原上游基线与二开代码树，再叠加这 6 个提交和补丁。按功能登记当前入口、候选版本入口和验收用例。已由上游实现的功能记录对应提交，已退役的功能记录原退役提交；其余未验证项留在合并交接清单中。

| 生产来源 | 移植及验收 |
| --- | --- |
| `ed68c8e29`、`519f6143f`、`e9720eaec`、`bc2f6b7c3` | Gemini 流式分片先返回的缓存用量要保留到结算。用分片、晚到的结束事件和中途错误核对用量记录、完成状态及客户端收到的流式错误。 |
| `78ffb9625`、`7108af664` | Codex OAuth 根据最终出站模型选择基础提示词。按生产模型样例对照提示词内容、HTTP 转发和缓存前缀，再覆盖模型重写或回退的路径。 |
| `fast-pricing.patch`，21 个文件 | 构建机留有同名草稿。取 `/mnt/data/sub2api-build-cache/fast-pricing-20261130.snapshot.Cnc2Bea2/fast-pricing.patch`，SHA-256 应为 `83402c304138a76a88433a394643557f9b91dc6f44c93d4366863c4c00de5d82`。逐项接入提供商编辑、调度快照、HTTP、Messages、WS 每一轮和最终结算。 |

### 收费与报价

12 月 2 日主库有 2 个可调度的 OpenAI 提供商开启了 `openai_default_fast_pricing_enabled`，14 个价格配置中有 3 个开启了 `free_openai_fast`。两种设置各有用途。用生产基线和候选版本对同一组固定请求分别记账，逐笔比较用户扣款、提供商成本、订阅分配和 Key 额度。

| 条件 | 生产行为及候选版本应通过的断言 |
| --- | --- |
| 提供商开关开启，客户主动请求 Fast，最终按 Fast/priority 计费 | Token 费用按模型目录 Fast 单价计算用户侧基础金额。取到目录价且两个开关同时命中时，优先采用这条规则。提供商统计仍用分组价计算。另用缺目录价的样例核对回退结果。 |
| 上述规则未命中，价格配置开启免费 Fast，且满足现有 OpenAI Fast 条件 | 请求仍走 Fast。提供商成本计 Fast，用户按同一分组的 Standard 价格结算。单测须区分客户主动选择与网关策略强制提档。 |
| 普通请求、EDU 账号、长上下文或图片 | 覆盖未开开关、实际降档、EDU 禁用 Fast 和长上下文阈值。普通图片、公开报价、创作台与批量任务分别核对独立图片倍率，核对个人用量及 CSV 的展示倍率。 |

上游 `320_drop_pricing_config_free_openai_fast.sql` 会删除正在使用的列。二开接入这项变更时保留列、存量布尔值、管理端读写及结算分支。模型广场可以从分组和价格配置确定的报价，应与相同条件下的用户结算相符；依赖最终选中提供商的价格规则，用请求结算样例验证。[现有计费规则](../domains/routing_and_billing.md) · [上游迁移 320](https://github.com/TokenFlux/TokenRouter/blob/v0.8.1/backend/migrations/320_drop_pricing_config_free_openai_fast.sql)

### 支付接口和充值券

同日主库只读检查发现 1 个启用的易支付实例和另 1 个停用的支付实例。启用实例的 PID、商户密钥、接口地址、通知地址和返回地址均有值。升级前后在同一隔离副本按实例 ID 对比配置和启用状态，对账只输出一致性结果。

- 管理页继续读取 `payment_provider_instances.config`，编辑时留空的已有密钥保持原值。保留旧实例 ID、支付渠道、自定义支付方式、回调地址和渠道 CID。用夹具验证旧 JSON 及历史密文的读取。新建 Infini 实例时，已有易支付订单的渠道绑定保持有效。[配置字段](../../frontend/src/components/admin/payment/providerConfig.ts) · [配置合并](../../backend/internal/payment/configuration_providers.go)
- 易支付主动查单使用 `GET /api.php`，下单和退款使用 POST。覆盖查无订单、取消、超时、错误脱敏和重复回调。确认未付款后退回充值券，按时段限领仍生效，迟到付款只履约一次。支付文档中将主动查单写为 POST 的段落须与实现一致。[查单实现](../../backend/internal/payment/provider/easypay.go) · [支付与权益](../domains/payments_and_entitlements.md)
- 支付宝手机预下单深链原可由 `ALIPAY_MOBILE_PRECREATE_DEEP_LINK` 环境变量覆盖。M6c 从数据库读取，主节点该变量未设置、数据库为关闭。演练时核对每个节点旧值，有差异的先确定迁移后的有效设置。历史支付密文同时依赖原加密密钥。[配置 v2 的键迁移](../../backend/internal/config/upgrade_v2.go)

### 智能运维、网关和站点

| 功能 | 合并后怎样验证 |
| --- | --- |
| 运维计划与账号操作 | 同日主库有 2 条启用的维护计划和 3 条启用的测智计划（鹈鹕 2、糖果 1），已有执行、复检和账号操作记录。对照同一份副本里的计划 ID、启用状态、下次执行时间及历史记录，验证到期调度、断点恢复、EDU/Gmail 来源筛选、多分组推流。 |
| 401 重登和糖果测智 | 新导入的替换账号取得完整的 HTTP 200 验证结果后启用调度并发布状态更新。另测原账号自行恢复的情况。糖果初测错答进入定向复检，确认错答才停调，429 和上游错误按未判定处理。验证轮转、过期租约和中断恢复。[维护执行器](../../backend/internal/provider/maintenance_runner.go) |
| 运维展示及管理设置 | 核对鹈鹕作品发布与可见范围、账号限流恢复倒计时、告警和计划报告。保存 OAuth 模型白名单后重新读回，并用允许及未列入的模型分别验证。 |
| 管理路由 | M6c 实测 35 条路由缺操作描述，应用挂载 MCP 目录时会退出。逐条补充与原权限、审计和敏感操作要求一致的描述。基线包括定时任务 8 条、鹈鹕 12 条、提供商操作 9 条，以及分组选项、活动统计、限领和 OAuth 白名单共 6 条。最终以候选版本的实际路由清单和应用启动为准。[路由校验](../../backend/internal/server/adminapi/catalog.go) · [启动入口](../../backend/internal/app/http_bindings.go) |
| Codex 与 Responses | 覆盖 HTTP、WS 和协议转换，逐项验证桌面客户端独立条目、托管搜索 `call_id`、工具结果配对、原始事件还原、断流终态与部分用量。旧客户端和新版客户端各跑一组。 |
| 站点与部署定制 | 修复后台保存无关设置时写入首页统计开关或默认指标的回归。验证匿名首页只展示勾选项、多节点容量按节点汇总、出站 TLS 模板筛选和独立 `website-docs/` 构建。根 `Dockerfile` 的前端堆为 4096 MiB，定制检查脚本仍引用已移除的 `deploy/Dockerfile`，需更新路径。自动入站 TLS 采集在二开基线前已退役。 |

## 数据迁移与配置 v2

主库最高已记账迁移为 `313_pelican_iq_recheck.sql`。369 条历史记录中，当前分支有 349 个同名 SQL，校验和全部一致。另 20 条较早记录在本轮合并前的二开源码中也没有同名文件，保留数据库中的历史账本。

M6c 已引入上游 297 至 315，其中 297 至 313 有 17 组编号与二开历史重叠。执行器按完整文件名查校验和、按字典序运行。实施时保留已执行 SQL 的文件名和内容，只给上游新增的 26 个文件分配二开编号。下表以演练起点仍为 313 为前提。[迁移执行器](../../backend/internal/infra/postgres/migrations_runner.go)

| 上游 SQL | 二开编号 | 上游 SQL | 二开编号 |
| --- | ---: | --- | ---: |
| `297_provider_balance_alert_state.sql` | 314 | `310_mcp_tool_result_redaction.sql` | 327 |
| `298_unify_usage_performance.sql` | 315 | `311_subscription_refund_hold.sql` | 328 |
| `299_custom_video_resolution.sql` | 316 | `312_usage_export_tasks.sql` | 329 |
| `300_mcp_access_tokens.sql` | 317 | `313_api_key_force_claude_1h_cache.sql` | 330 |
| `301_mcp_confirmation_policy.sql` | 318 | `314_gpt_cache_write_lifetimes.sql` | 331 |
| `302_mcp_oauth.sql` | 319 | `315_api_key_force_ultrafast.sql` | 332 |
| `303_model_price_references.sql` | 320 | `316_cache_write_5m_and_anomaly.sql` | 333 |
| `304_system_model_usage.sql` | 321 | `317_usage_protocol_conversion.sql` | 334 |
| `305_plugins.sql` | 322 | `318_ops_error_logs_client_status_code.sql` | 335 |
| `306_redeem_code_validity_days.sql` | 323 | `319_ops_error_log_status_fallback.sql` | 336 |
| `307_plugin_install_overrides.sql` | 324 | `320_drop_pricing_config_free_openai_fast.sql` | 337 |
| `308_user_balance_recharge_multiplier.sql` | 325 | `321_drop_unused_indexes_notx.sql` | 338 |
| `309_image_gif_frames.sql` | 326 | `322_validate_usage_source_attribution.sql` | 339 |

同步更新按文件名匹配的执行器例外、迁移测试和升级说明。315 把旧首 Token 延迟和旧聚合字段改名为 `legacy_*`，再添加新字段。这样可在副本核对非空记录和原值，无需重写历史表。321 先以 `NOT VALID` 加入用量归属约束，339 才扫描历史记录做验证；提前核查不合规行，实测扫描和锁等待时间。337 使用 `337_preserve_pricing_config_free_openai_fast.sql` 保留已有开关值，338 保留 `_notx` 执行方式。[旧延迟字段](../../backend/migrations/315_unify_usage_performance.sql) · [上游历史用量验证](https://github.com/TokenFlux/TokenRouter/blob/v0.8.1/backend/migrations/322_validate_usage_source_attribution.sql)

分别跑一次空库全新安装和一次从 313 副本升级。用各节点的配置副本离线运行 `-migrate-config`，核对节点 ID、集群列表、生图并发、支付加密及订单恢复配置。验证重登服务能从预期位置取得 `REVIVE_API_KEY`，用本地服务替身执行重登。迁移前后对照支付实例、订单和券、计划与历史、余额、价格设置、用量及延迟记录。演练结果记录行数、差异项和耗时，商户参数及密钥留在隔离环境内。[配置升级说明](../operations/upgrade_notes.md) · [数据库恢复](../operations/deployment_and_migrations.md)

## 验收与交付

12 月 2 日在 M6c 的基线检查中，7 组前端测试共 129 项通过，前端类型检查通过。易支付、维护计划、测智、Codex、图片倍率和迁移包的定向测试通过。未通过项包括管理路由清单、首页统计的两个部分更新测试，以及 `go vet ./internal/app` 报告的 `AntigravityRetry` 锁复制。这些结果只对应 `4b31d0ebb345`。

审核后在候选代码上从仓库根目录执行以下检查。Infini、DSH 对应用例和 `test-clientlab` 目标由上游提交引入。测试改名或迁包时，按同一业务断言找到新入口，记录实际执行的用例。

```sh
git merge-base --is-ancestor 72943f4ee5bfa51ff6c730792949c29b11271a98 HEAD
go -C backend test ./internal/app -run '^(TestNativeRouteInventory|TestUpdateSettingsPublicHomeStats|TestUpdateSettingsPublicHomeStatsMetrics)$' -count=1
go -C backend vet ./internal/app
go -C backend test ./internal/payment/provider ./internal/payment ./internal/payment/postgres -run 'Test(EasyPay|Infini|NewInfini|ProviderDraftTest|UpdatePaymentConfig)' -count=1
go -C backend test ./internal/gateway/provider -run '^TestApplyModelAttributeParametersAnthropicEnabledThinkingBudget$' -count=1
go -C backend test -tags=integration ./internal/provider/postgres ./tests/integration/payment -run 'Test(MaintenanceStoreTracksReloginAcrossPauseAndReplacement|MaintenanceRunnerChecksAllAccountsAndSuspendsOnlyConfirmedWrongAnswer|RechargeCouponOrderCompetitionAndLatePayment|InfiniConcurrentAndLatePaymentCreditsOnce)$' -count=1
TOKENROUTER_CLIENTLAB_MODE=scripted make test-clientlab
```

每个合并提交按仓库规则做格式检查。最终运行前端类型检查、`make check-docs`、`make verify`、`make security` 和修正路径后的定制检查脚本。交付记录附各阶段提交、未采用的上游行为及原因、测试结果和副本对账结果。候选镜像使用最终提交标识，启动后核对版本、管理路由和健康状态。[开发与验证流程](../operations/development_workflow.md)

生产切换另行安排。先验证可恢复的 PostgreSQL 备份、各节点的旧配置和旧镜像，再排空请求、停旧节点，由一个新节点完成迁移后接入其余节点。315 执行后旧版本仍依赖已改名的列，此时回退需要恢复数据库和配置，单独换回旧镜像不足以恢复写入。


## 实施记录（2026-12-02）

| 阶段 | 提交及实际检查 |
| --- | --- |
| M6d | `1779cd4c6`。合并 30 个上游提交。补齐 35 条管理路由的操作描述，修复首页省略字段的写入。路由、首页、Qoder 和前端类型检查通过。 |
| 协议转换 | `4c8b8a7bb`。迁移 Responses 工具编号修复，保留命名空间和终态重建。协议转换、HTTP、WebSocket、Qoder 及 Antigravity 定向测试通过。正式版阶段继续处理托管搜索历史。 |
| 正式版 | `505d8d4af`。保留 Fast 按 Standard 配置、独立图片倍率和首页/运维定制。迁移 314 至 339 已通过本机 PostgreSQL 18 的空库和合成 313 夹具升级，夹具保留支付字段、Fast 开关、维护/鹈鹕计划与历史延迟，历史用量约束完成校验。 |
| 上游 main | `a20dc1111`。包含 Infini 和 DeepSeek Harness。验收用合成订单和本地协议夹具。 |
| 生产二开 | 候选代码已接入按模型选择的提示词、Gemini 用量审计和 Fast 计费。九份模板与生产源文件的 Git blob 一致。完整前端 488 个文件、3963 项通过。应用与网关、WebSocket、计费和协议包回归通过，嵌入前端的生产构建与安全扫描通过。隔离空库实际启动成功，`/health` 返回 200，无凭据访问 `/v1/models` 返回 401。 |

最终本地验收中，后端 244 个单测包、前端 3963 项和脚本化客户端实验室的 751 个通过项均成功。Go 集成标签静态检查为零问题。工具测试、嵌入检查、文档检查和独立文档站构建均通过。三个合成节点的配置已迁至 v2，核对了节点身份、集群成员、生图并发及支付密钥配置项。

`make verify` 停在前端注释检查。M6c 基线有 286 条违规，候选代码有 239 条，按文件和诊断类别对照没有新增。本机未运行基于 Docker 的集成套件。数据库升级使用按 313 源码构建的合成夹具，生产数据副本上的对账、用量约束耗时和切换仍待演练。
