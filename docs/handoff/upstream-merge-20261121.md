# 合并上游 TokenFlux/TokenRouter main 的方案

继续实施请读[2026-12-02 合并方案](upstream-merge-20261202.md)。下文保留 M6c 及以前的合并记录。

日期：2026-11-23
Claude 于 2026 年 11 月 24 日完成 M6c。二开提交为 `d77836d32`，已合入上游 `cf33fbe55`。原定目标为 `4ced45bb1`，最后一段 M6d 含 30 个待合入的上游提交。

## 在本地接手

先跑 M6c 的前后端全量测试，再合并 M6d。M6c 的后端编译和前端类型检查已通过，`go vet` 留有一条 `copylocks` 报告。继续补齐 35 个二开管理路由的 MCP 操作描述，并为与二开编号冲突的上游迁移重新编号。数据库迁移和配置 v2 仍待演练。

合并前可拉取原定的上游目标，并核对尚未合入的提交。

```bash
git fetch https://github.com/TokenFlux/TokenRouter.git 4ced45bb1854eb3296015fb4b092b64a8c263b46
git log --oneline HEAD..FETCH_HEAD
```

下文保留原方案和各阶段记录。第 3 节的 Git 命令记录了建分支时的操作，当前的遗留事项见末尾的 M6c 进度。

## 1. 目标和规模

把上游 `TokenFlux/TokenRouter` main 的 `4ced45bb1`（2026-11-21）合入二开分支，二开分支以线上提交 `bd230553b` 为起点，合并后保留全部二开功能。

| 项目 | 数值 |
| --- | --- |
| 线上镜像 | `tokenrouter:0.2.10-client-items-20261123-bd230553b` |
| 二开实际的上游基线 | `e9cb04e13`（2026-10-10，v0.2.10） |
| 上游待合入的提交 | 502 个，改动 7084 个文件 |
| 二开相对基线改动的文件 | 1090 个 |
| 两边都改过的文件 | 741 个：前端 223，gateway 89，provider 68，app 34，payment 28，billing 25，routing 23，其他 251 |
| 上游新增迁移 | 20 个（上游编号 297 至 316） |
| 生产已应用的最高迁移 | `313_pelican_iq_recheck.sql` |

上游有三个提交会让冲突数量大幅增加：

- `b011b8b5f`（10-12）：后端 Go 注释全部改写为英文，改动 3785 个文件。
- `05daa07ba`（10-22）：前端模块、格式和注释统一整理，改动 1359 个文件，约 27 万行。
- `3ed25e15f`（11-05）：配置文件改为 `config_version: 2`，应用不再读取 `GATEWAY_*` 等环境变量覆盖。

## 2. 需要先决定的事项

| 编号 | 事项 | 建议 |
| --- | --- | --- |
| D1 | 注释语言。二开 AGENTS.md 要求中文注释，上游已全部改为英文，并在 AGENTS.md 里要求英文。 | 采用上游的英文注释规则，二开新增代码的注释也改为英文。保留中文会让每次同步上游时，741 个重叠文件都在注释上冲突。 |
| D2 | 停机窗口。迁移 298 删除 `usage_logs.first_token_ms`，迁移 304 在生产大表 `usage_logs` 上增加 CHECK 约束，需要实测锁表时间。 | 三个节点同时停机切换，时长以演练实测为准。 |
| D3 | 演练数据。需要和生产同结构、同数据量的数据库，才能测出迁移耗时和约束是否通过。 | 授权用生产数据副本在隔离环境演练，或者指定一个已有的副本。 |
| D4 | 数据库回退点。迁移 298 删除列，旧镜像无法在迁移后的库上写使用记录。 | 切换前做 PostgreSQL 备份，并验证可读。没有备份时只能向前修复。 |
| D5 | 合并分支的 GitHub 推送目标。 | 推送到 `ZoraMoore/TokenRouter`。在本地完成后续合并，再按需开 PR。 |

## 3. Git 历史的前置处理

二开有两条内容相同、祖先不同的历史：

- 本地 `main`（`792557c52`）保留了真实的上游合并记录，和上游的合并基点是 `e9cb04e13`。
- GitHub `main` 和线上提交 `bd230553b` 来自 11-18 的整体源码快照 `e633356a3`，它的父提交是 `7d7fb013e`（08-27）。Git 计算出的合并基点是 08-27，直接合并会把 1532 个上游提交都算作待合并内容，冲突远多于实际。

已核实 `792557c52` 和线上历史里的 `6c290b3c9` 树完全相同，`6c290b3c9` 是 `bd230553b` 的祖先。处理方法：

```bash
git switch -c merge/upstream-20261121 bd230553b
git merge -s ours --no-ff 792557c52 -m "chore(sync): 接入本地 main 的上游合并历史"
git merge-base HEAD 4ced45bb1   # 期望输出 e9cb04e13
```

这个提交的树和 `bd230553b` 相同，只增加祖先关系。之后 Git 只把 `e9cb04e13..4ced45bb1` 的 502 个提交算作待合并内容。

## 4. 执行步骤

### 阶段 0：准备

1. 在独立 worktree 工作。本地 main 工作区有 34 个文件未提交（scheduler、sticky、wire 等），保持原样。
2. 记录起点：`bd230553b`、上游 `4ced45bb1`、生产镜像标签和摘要、`schema_migrations` 最大值 313。
3. 仓库没有 secret 扫描工具，`make security` 只做依赖漏洞扫描。合并前按文件名和高置信度的凭据格式检查差异，确认没有凭据进入提交。合并后运行 `make security` 检查依赖漏洞。
4. 在合并前跑一次基线测试（`make test-go`、前端单测），记录已有失败，避免合并后把它们误算成新问题。
5. 主机只有 7 GB 内存和 4 核，并运行着生产节点。编译、lint、前端构建和镜像构建依次执行，Go 设置 `GOMAXPROCS=2`，Vitest 使用单 worker。

### 阶段 1：分段合并

按上游的大改动拆成 6 段，每段单独提交合并、编译和跑相关测试。出问题时只回到上一段。

| 段 | 上游范围 | 主要内容 | 冲突处理要点 |
| --- | --- | --- | --- |
| M1 | `e9cb04e13` 到 `b011b8b5f^`（50 个） | 10-10 至 10-12 的常规修复 | 常规冲突 |
| M2 | `b011b8b5f` | Go 注释改写为英文 | 按 D1 处理。采用英文时，重叠文件取上游注释，再把二开新增代码的注释翻译成英文 |
| M3 | 到 `8eb3e4343`（第 174 个） | 使用记录性能字段统一，TTFT 改为 `timings` | 合并前线上代码有 15 个后端文件引用 `first_token_ms`。合并后搜索残留引用，二开代码全部改用 `timings`，运维查询和技能里的 SQL 也一并改写 |
| M4 | 到 `05daa07ba^` | 10-17 至 10-22 的功能和修复 | 常规冲突 |
| M5 | `05daa07ba` | 前端整体格式化 | 先在二开侧对前端跑上游同一版本的格式化，再合并，前端冲突会只剩逻辑差异。二开前端改动有 287 个文件、约 1.7 万行，逐个核对 |
| M6 | 到 `3ed25e15f` 及之后至 `4ced45bb1` | 配置 v2、计费缓存写入、Qoder、Gemini 修复等 | 配置相关的二开项（TLS、支付、出站代理）按 v2 结构迁移 |

### 阶段 2：迁移重新编号

二开在 v0.2.10 合并时已经插入自己的 259，并把上游 259 至 296 顺延为 260 至 297。本次沿用同一规则：上游新增的 297 至 316 按顺序改为 314 至 333。

| 上游 | 二开 | 上游 | 二开 |
| --- | --- | --- | --- |
| 297_provider_balance_alert_state | 314 | 307_plugin_install_overrides | 324 |
| 298_unify_usage_performance | 315 | 308_user_balance_recharge_multiplier | 325 |
| 299_custom_video_resolution | 316 | 309_image_gif_frames | 326 |
| 300_mcp_access_tokens | 317 | 310_mcp_tool_result_redaction | 327 |
| 301_mcp_confirmation_policy | 318 | 311_subscription_refund_hold | 328 |
| 302_mcp_oauth | 319 | 312_usage_export_tasks | 329 |
| 303_model_price_references | 320 | 313_api_key_force_claude_1h_cache | 330 |
| 304_system_model_usage | 321 | 314_gpt_cache_write_lifetimes | 331 |
| 305_plugins | 322 | 315_api_key_force_ultrafast | 332 |
| 306_redeem_code_validity_days | 323 | 316_cache_write_5m_and_anomaly | 333 |

同步更新迁移测试、`migrations.go` 里按文件名的例外、`docs/operations/upgrade_notes.md` 和所有精确引用文件名的位置。已应用的 1 至 313 号迁移，文件名和内容保持原样。

### 阶段 3：冲突处理原则

保留二开的产品、支付、安全和部署语义，同时接受上游的结构重构。按领域核对：

- **gateway 和 protocol**：保留 Codex 客户端条目的结构识别（`IsCodexClientItem`、`NormalizeCodexClientItems`），上游 `codex_bootstrap.go` 的白名单逻辑不能覆盖它。保留 Responses 中断流的结束处理、调用编号合并、托管工具搜索的 call_id 修正、GPT-6.2 Codex 指令进缓存前缀、Edu 账号关闭加速档位。上游 11-19 的 `refactor(gateway): slim forwarding ports` 和 `forward ResponsesExecutor hooks` 改了执行器接口，二开的改动按新接口重新接入。
- **provider**：保留 401 重登、一键重登、多分组推流、账号复检和测智定时任务、鹈鹕测智、EDU 和 Gmail 推流来源筛选。上游 11-19 统一了提供商和分组表单，前端对应页面需要重新接入二开字段。
- **billing**：保留 Fast 长上下文档位换算、图片独立倍率、本人账号倍率预览。上游新增的 5 分钟缓存写入、GPT 缓存写入生命周期和异常检测（迁移 331、333）会改变计费口径，合并后用固定样例对比新旧价格。
- **payment 和 redeem**：保留余额充值满减券、取消订单退券、按时段限制领取。上游 `f5863df50` 加强了 EasyPay 确认和退款，和二开支付代码一起核对。
- **site 和 ops**：保留公开首页统计开关、按节点显示资源和集群容量。
- **文档**：两边都维护 Project Doc，按 `docs/index.md` 的分类合并。`website-docs/` 和 `skills/tokenrouter-custom-upgrade` 是二开独有目录，原样保留。
- **配置**：二开的配置项按上游 v2 结构加入 schema 和升级器，确保 v1 升级时不会被当作未知键删除。

### 阶段 4：验证

1. `git diff --check`、`make fmt-check`、`make lint`。
2. `make test-go`、`make test-integration`（Testcontainers 启动 PostgreSQL 和 Redis）、`make test-frontend`、前端生产构建、`website-docs` 构建。
3. 迁移测试：313 号库上依次执行 314 至 333，校验和检查通过。
4. 二开功能回归清单：Codex call_id 和中断流、鹈鹕测智、重登和推流、优惠券支付、兑换限制、公开统计、TLS 指纹校验、长上下文和图片计费、Edu 档位。
5. 配置演练：用 `tokenrouter -migrate-config` 把三个节点各自的 `config.yaml` 加上 `.env` 离线转为 v2，逐项核对 `GATEWAY_IMAGE_CONCURRENCY_*` 等原本由环境变量提供的值都写进了新文件。
6. 迁移演练（需要 D3 授权）：在副本库上执行 314 至 333，记录总耗时和 `usage_logs` 锁表时间，确认 321 号的 CHECK 约束对历史数据成立。约束要求 `request_source = 'user'` 的行 `user_id`、`billing_user_id`、`api_key_id` 都不为空，历史数据有空值时迁移会失败，需要先补数据或改写迁移。
7. 构建镜像：使用不可变标签，例如 `tokenrouter:0.2.x-upstream-20261121-<commit>`，传入 `VERSION`、`COMMIT`、`DATE`，再用 `--version` 核对。

### 阶段 5：上线（需要单独授权）

迁移 315 删除列，旧版本节点会在使用记录写入时报错，所以三个节点需要同时停机切换：

1. 公告维护窗口，HAProxy 把三个节点设为 drain，等待现有 SSE 连接结束或超时。
2. 停掉三个节点的应用容器。按 D4 的决定做数据库备份并验证。
3. 替换每个节点的配置为演练时生成的 v2 文件，保留 `.v1.bak`。
4. 先启动主节点，由它执行 314 至 333 号迁移，观察迁移日志和耗时。
5. 主节点健康后，启动 secondary 和 tertiary，HAProxy 恢复分配。
6. 冒烟测试：健康检查、首页、管理后台、使用无效 Key 的网关请求返回 401、Ops 和用量页面能读出 `timings`。真实付款和付费上游请求需要授权后再测。
7. 观察 24 小时：报错率、call_id 报错、stream closed 报错、计费金额和上线前对比。

### 回退

- 迁移执行前出问题：恢复旧配置，用旧镜像 `bd230553b` 重启即可。
- 迁移执行后出问题：旧镜像依赖已删除的 `first_token_ms` 列，直接换回旧镜像会让使用记录写入失败。可选方案是恢复切换前的数据库备份（会丢失切换后的写入），或者在新版本上向前修复。没有备份时只能向前修复。
- 配置：恢复各节点的 `config.yaml.v1.bak` 和原 `.env`。

## 5. 风险

| 风险 | 影响 | 应对 |
| --- | --- | --- |
| 迁移 315、321 在大表上锁表 | 停机时间不确定 | 演练实测，必要时把建索引改为 CONCURRENTLY 的 `_notx` 迁移，CHECK 约束改为 `NOT VALID` 后再单独验证 |
| 历史使用记录不满足 321 号的约束 | 启动时迁移失败，应用无法启动 | 演练时提前发现，补数据或调整迁移 |
| 配置 v2 丢失环境变量里的设置 | 生图并发等行为改变 | 离线迁移后逐项对比 |
| 计费口径变化 | 用户账单金额变化 | 用固定样例对比新旧价格，变化需你确认 |
| 上游默认行为变化 | 号池模式默认重试 502 和 503（`14905f935`），API Key 默认过期时间（`d4952be6a`） | 上线前确认这些默认值是否符合你的运营规则 |
| 冲突解决遗漏二开功能 | 功能静默丢失 | 按第 4 节的回归清单逐项测试 |
| 主机内存小 | 构建时影响生产节点 | 依次执行，限制并发，必要时在其他机器构建 |

## 6. 工作量估计

- 历史处理和 M1：半天。
- M2 和 M5（两次大规模改写）：各 1 至 2 天，取决于 D1 的选择。
- M3、M4、M6 和迁移重新编号：2 至 3 天。
- 验证和演练：1 至 2 天。
- 上线：一个维护窗口，时长由演练结果决定。

合计约 6 至 9 个工作日。

## 7. 不在本次范围

- 线上非 GPT 渠道的 403 和余额问题属于渠道配置，单独处理。
- 上游的插件系统、MCP OAuth 等新功能合并后默认是否开启，上线后再按需决定。

## 执行进度（2026-11-24 记录）

- 合并分支为 `merge/upstream-20261121`，起点是 `bd230553b`。
- 已完成并提交：
  - `chore(sync): 接入本地 main 的上游合并历史`（ours 合并 792557c52，合并基点变为 e9cb04e13）
  - M1 `978c22b56`：合并到 b2255391d
  - M2 `b631ab640`：合并上游 Go 英文注释改写 b011b8b5f
  - M3 `1aee74b01`：合并到 8eb3e4343（timings 统一）
  - M4 `6739354f6`：合并到 99cbf5049
  - 预格式化 `5e5a58c80`、M5 `7d7944325`：合并上游前端整理 05daa07ba
  - 移除被上游取代的用量批量合并测试
- 验证结果：M4 后端 `go test ./...` 全部通过；M5 前端 vue-tsc 0 错误，vitest 978 个文件、3212 个用例中 2 个失败（见下）。M5 之后未重跑后端全量测试。
- 已知失败（上游测试，与二开结构改动有关，待修）：
  - `frontend/src/views/admin/__tests__/groupsModelsListLayout.spec.ts`：模型列表面板子元素数量与上游预期不同。
  - `frontend/src/views/admin/providers/__tests__/ProvidersView.cacheLifecycle.spec.ts`：列表刷新没有按上游方式携带 ETag，需核对二开提供商列表加载改动。
- M6（合并到 4ced45bb1）：试合并后有 204 个冲突文件，自动处理 36 处，剩 397 处、186 个文件需手工处理，另有 10 个移动或删除冲突。已中止，待下次执行。
- 后续步骤：M6 → 迁移重新编号（314–333）→ 二开中文注释改写为英文（前端 check:comments 也会检查）→ wire/ent 生成、lint、全量测试 → 迁移演练 → 向用户汇报停机窗口。
- 工具脚本在会话临时目录，可能被清理：冲突自动处理规则为“去掉注释、分号、逗号、引号差异后，两侧相同或只有一侧改了代码时取改动侧”，前端三方合并前先用上游 Prettier 格式化基线版本。

### M6 分段进度（2026-11-24 更新）

- M6 拆为四段：M6a 到 `22f34e48b`、M6b 到配置 v2 `3ed25e15f`、M6c 到 `cf33fbe55`、M6d 到 `4ced45bb1`。
- M6a `dd16380de`、M6b `e63298f9f` 已提交。后端全量测试只剩 `TestNativeRouteInventory`（二开 35 个管理路由缺 MCP 操作描述，待最后统一补齐）；前端 vue-tsc 0 错误，vitest 全部通过。
- 已处理的要点：易支付查单保留 GET 和“订单不存在即未付款”；测智逻辑移植到上游 text_apikey/native 执行器；透传流在上游心跳过滤循环上保留 [DONE] 前缺终止事件的断流处理；配置 v2 登记 `OPS_NODE_ID`、`OPS_NODE_NAME`、`OPS_CLUSTER_NODE_IDS`；deploy/Dockerfile 按上游删除，改用根目录 Dockerfile。
- Claude 在共享服务器执行编译和测试时使用 `systemd-run --user --scope -p MemoryMax=...` 限制内存。Go 用 `-p 2` 和 `GOMAXPROCS=2`，Vitest 用 `--maxWorkers=2`。
- 剩余：M6c、M6d → 补 MCP 描述 → 迁移重新编号（上游已用到 300 多号，与二开 297–313 冲突）→ 中文注释改英文、lint、全量测试 → 迁移和配置 v2 升级演练 → 汇报停机窗口。

### M6c 进度（2026-11-24，额度用尽前停止）

- M6c 已提交（合并到 `cf33fbe55`）。后端 build 通过，前端 vue-tsc 0 错误。前后端全量测试尚未执行。
- 用户使用记录页继续用前端的 `exportToCSV`，CSV 沿用二开的展示倍率。
- 已知遗留：后端 `TestNativeRouteInventory` 缺二开 35 个管理路由的 MCP 操作描述，缺了服务启动会报错，必须补；`internal/app/provider_testing.go` 的 copylocks vet 提示是上游原有代码。
- 下一步：跑 M6c 全量测试并修复 → M6d（合到 `4ced45bb1`，`git merge-tree` 预估约 25 个冲突文件）→ 补 MCP 描述 → 迁移重新编号（上游已用到 315 号）→ 中文注释改英文、lint、全量测试 → 迁移与配置 v2 升级演练 → 汇报停机窗口。
- 冲突处理脚本存放在 Claude 会话的服务器临时目录，未随分支提交。
