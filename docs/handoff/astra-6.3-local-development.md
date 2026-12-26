# GPT-6.3 Astra 二次开发方案

从 `production/v0.8.1-20261217` 分支开始。程序基线是 [TokenRouter 0.8.1 定制版 `240a14ba54`](https://github.com/ZoraMoore/TokenRouter/commit/240a14ba54343bbdca8984a3f558ef9a15807c64)。下表列出建议的开发顺序和验收目标。基线尚未提供这些新增功能。

| 顺序 | 交付内容 | 完成标志 |
| --- | --- | --- |
| 1 | Persistent 模式、分组策略和用量显示 | 能区分用户选择、网关转发和上游确认。HTTP 与 WebSocket 执行同一策略 |
| 2 | Chat 音频转 Responses | WAV 和 MP3 到达上游，能分辨声音变化并转写中文 |
| 3 | MP4 上传、读取和删除 | 节点 A 上传的文件在节点 B 可用，删除和到期后两端都读不到 |
| 4 | 视频理解与调度 | 支持视频的线路读出画面顺序，缺少能力时明确报错，多轮只向用户结算一次 |

建议先给 Persistent 写策略测试，再改转发和界面。音频可以独立交付。视频先用测试账号确认能力，再开放上传。各阶段都要回归现有分组、Fast 计费、专属倍率、复合 Key 和调度缓存。

## 1. 在本地电脑启动

以下命令使用 Bash，适合 Linux、macOS 或 Windows 的 WSL2。准备 Git、Python 3 和带 Compose v2 或更高版本的 Docker。只跑整套容器时，根目录 Dockerfile 已指定 Go 和 Node.js 版本。

### 下载代码

```bash
git clone --branch production/v0.8.1-20261217 --single-branch \
  https://github.com/ZoraMoore/TokenRouter.git TokenRouter-astra
cd TokenRouter-astra
git merge-base --is-ancestor 240a14ba54343bbdca8984a3f558ef9a15807c64 HEAD
cat backend/cmd/server/VERSION
```

`git merge-base` 成功时没有输出，版本文件应显示 `0.8.1`。后续命令在仓库根目录执行。若已有其他开发检出，使用独立目录，避免混入本地未提交的修改。

### 第一次启动

在全新检出中执行一次。脚本生成本地密码，并关闭开发 Compose 默认指向宿主机 7897 端口的代理。两份文件均受 Git 忽略规则保护。已有文件时脚本会退出，重启直接执行下一段命令。

```bash
python3 - <<'PY'
from pathlib import Path
from secrets import token_hex
import os

os.umask(0o077)
env = Path("deploy/.env.astra.local")
overlay = Path("deploy/astra-compose.local")
if env.exists() or overlay.exists():
    raise SystemExit("本地配置已存在，请检查并复用")
values = {
    "BIND_HOST": "127.0.0.1",
    "SERVER_PORT": "8080",
    "ADMIN_EMAIL": "admin@tokenrouter.local",
    "ADMIN_PASSWORD": token_hex(16),
    "POSTGRES_PASSWORD": token_hex(24),
    "JWT_SECRET": token_hex(32),
    "TOTP_ENCRYPTION_KEY": token_hex(32),
}
with env.open("x", encoding="utf-8") as f:
    for name, value in values.items():
        f.write(f"{name}={value}\n")
with overlay.open("x", encoding="utf-8") as f:
    f.write('services:\n  tokenrouter:\n    environment:\n      HTTP_PROXY: ""\n      HTTPS_PROXY: ""\n')
PY
```

每次新开终端时重新定义 `dev` 数组。启动后访问 <http://127.0.0.1:8080>，从本地 `deploy/.env.astra.local` 读取管理员邮箱和密码。

```bash
dev=(docker compose -p tokenrouter-astra --env-file deploy/.env.astra.local \
  -f deploy/docker-compose.dev.yml -f deploy/astra-compose.local)
"${dev[@]}" config --quiet
"${dev[@]}" up -d --build --wait
"${dev[@]}" ps
curl -fsS http://127.0.0.1:8080/health
```

- 预期 PostgreSQL、Redis、TokenRouter 都健康，`/health` 返回 `{"status":"ok"}`。启动失败用 `"${dev[@]}" logs --tail=80 tokenrouter` 查看本地日志。
- [开发 Compose](../../deploy/docker-compose.dev.yml) 固定了容器名，并在 `deploy/` 下保存数据。首次启动后应用读取 `deploy/data/config.yaml`，仅修改环境文件不会重置管理员密码。
- 后端改动后运行 `"${dev[@]}" up -d --build --wait tokenrouter`。结束开发运行 `"${dev[@]}" down`，保留本地数据。只需本地测试分组、测试 Key 和模拟上游，生产数据库、账号和运行配置均无需复制。

### 单独开发和测试

主机工具版本取自 `backend/go.mod`、`.node-version`、`frontend/package.json`，基线分别为 Go 1.27.4、Node.js 26.12.1、pnpm 12.9.1。按[开发工作流](../operations/development_workflow.md)配置 golangci-lint 和 Git hooks。后端沿用上面的容器，前端可在另一个终端热更新。

```bash
make hooks
pnpm --dir plugin-sdk/web install --frozen-lockfile
pnpm --dir frontend install --frozen-lockfile
VITE_DEV_PROXY_TARGET=http://127.0.0.1:8080 VITE_DEV_PORT=3000 \
  pnpm --dir frontend run dev --host 127.0.0.1
```

浏览器打开 <http://127.0.0.1:3000>。先运行下面的基线测试，保存结果后再动代码。Go 测试建议在本地电脑执行，首次编译依赖消耗较多内存。

```bash
go -C backend test -p 2 -tags=unit ./internal/gateway/requeststate \
  ./internal/protocol/codec/chat ./internal/protocol/codec/responses \
  ./internal/scheduler/rediscache/codec
pnpm --dir frontend exec vitest run \
  src/components/admin/group/__tests__/groupsReasoningEffort.spec.ts \
  src/components/admin/group/__tests__/ReasoningEffortPolicyFields.spec.ts \
  src/views/user/__tests__/KeysView.spec.ts
```

## 2. 复现生产基线

2026-12-22 的两组测试都走了 Codex OAuth。独立 Key 用于分组实测，复合 Key 的前缀对应关系来自历史路由记录。分组名称无法证明上游类型。本地分别配置 OAuth 和 API Key 测试线路。单元测试先用 Go 的 `httptest.Server` 断言出站 JSON 并返回固定响应，真实模型验收再换成已配置的测试提供商。

| 测试 | 当前表现 | 二开后的目标 |
| --- | --- | --- |
| Responses 音频 | 两组均能分辨三声上升、四声下降。中文数字有误识别 | 保持原生音频，语音准确度单独记录 |
| Chat 标准音频 | 上游 400，缺少 `audio_url` | 转 Responses 时正确构造音频数据 URL |
| Chat `video_url` | HTTP 200，回答“未读取” | 第一版明确拒绝并提示走 Files + Responses，避免丢掉视频后继续计费 |
| Responses `input_video` 或 `input_file` 携带 MP4 | 上游 400 | 400 指明应使用 `input_video_reference` |
| `POST /v1/files` | 404 | 支持有归属、可删除、会到期的 MP4 |
| 直传 `video_read` | OAuth 返回 400，提示不支持该工具。服务端模式当时只有占位文件 ID | 分别实测完整的托管视频和 OAuth 桥接，记录可核验的帧信息 |
| Persistent | 缺少显式模式识别、目录声明和独立上限处理。原样透传是否生效未验证 | 模拟和真实回包分别验证，只有确认支持的线路才对外声明 |


## 3. Persistent 持久推理

### 两种入口

**公开 Responses API** 按 [OpenAI Persistent 指南](https://developers.openai.com/api/docs/guides/persistent-reasoning)发送。当前期限为 `24h`，带 `clock` 工具，省略固定 `effort`。下面是可用于模拟上游的请求体。

```json
{
  "model": "gpt-6.3-astra",
  "store": false,
  "include": ["reasoning.encrypted_content"],
  "tools": [{"type": "clock"}],
  "reasoning": {"experimental": {"persistent": {"deadline": "24h"}}},
  "input": "计算 17 乘以 23，检查一次后只返回结果。"
}
```

**Codex 客户端** 参考 [Sub2API 的兼容测试](https://github.com/Wei-Shaw/sub2api/blob/v0.2.32/backend/internal/service/openai_gpt63_test.go)。客户端预设名为 `persistent`，该版本 Codex 会发送 `reasoning.effort="disabled"`。仅在已识别的 Codex 协议、匹配 GPT-6.3 Astra 且支持该约定的上下文中采用此解释。其他模型维持原逻辑。不要把普通请求的 `disabled` 一律记成 Persistent，也不要直接发送 `effort="persistent"`。

### 按调用顺序改代码

| 步骤 | 生产分支入口 | 要改的行为 |
| --- | --- | --- |
| 识别和归属 | [复合 Key](../../backend/internal/gateway/httpapi/api_key_composite.go)、[推理参数读取](../../backend/internal/gateway/requeststate/reasoning_effort.go) | 保留原始模型和用户选择，解析分组前缀，再核对映射后的型号。只识别精确模型和已验证的日期快照 |
| 应用策略 | [分组规则](../../backend/internal/routing/reasoning.go)、[请求策略](../../backend/internal/gateway/requeststate/reasoning_effort_policy.go) | 将持久模式与固定档位分开。现有函数在没有上限和映射时会提前返回，模式识别和参数校验应在此之前完成 |
| HTTP 和 WS | [HTTP 入口](../../backend/internal/gateway/httpapi/openai_reasoning_effort_policy.go)、[WS 入口](../../backend/internal/gateway/ws/normalize.go)、[WS 用量](../../backend/internal/gateway/ws/usage_meta.go) | 首帧、后续 `response.create` 和按顺序出现的 `configuration_update` 共用策略。按最后一次有效设置计算本轮模式，拒绝的更新不能污染下一轮 |
| 出站与续接 | [Codex 请求转换](../../backend/internal/upstream/openai/codex_transform.go)、[首输出超时](../../backend/internal/gateway/httpapi/openai_response_timeout.go) | OAuth 路径会强制 `store=false`，审查工具过滤、加密推理、计时事件和续接逻辑。保留普通请求现有超时 |
| 用量展示 | [请求值](../../backend/internal/gateway/httpapi/reasoning_effort_usage.go)、[用量落库](../../backend/internal/gateway/completion/record.go)、[后台用量](../../frontend/src/components/admin/usage/UsageTable.vue)、[用户用量](../../frontend/src/views/user/UsageView.vue) | `requested_reasoning_effort` 记录请求意图，`reasoning_effort` 记录策略后实际发送值。两列均为 `VARCHAR(20)`，可存 `persistent`。同时检查 DTO、导出和过滤器 |
| 控制与发现 | [分组控件](../../frontend/src/components/admin/group/ReasoningEffortPolicyFields.vue)、[档位定义](../../frontend/src/components/admin/group/groupsReasoningEffort.ts)、[模型目录](../../backend/internal/gateway/httpapi/models.go)、[能力校验](../../backend/internal/modelcatalog/capabilities.go) | 单列“允许持久推理”及说明，固定档位保留原排序。区分普通 `/v1/models` 和 Codex 能力清单。后台开关、客户端选项和实际路由应一致 |

### 策略和验收

以下是拟采用的处理规则，沿用[现有超限动作](../interfaces/openai_upstream.md#openai_fast_policy)。

| 输入和条件 | 预期结果 |
| --- | --- |
| 功能开放、上游支持、未设置固定上限 | 保留 Persistent，两个用量字段均显示 `persistent` |
| 上限 `max` 且 `downgrade` | 请求值保留 `persistent`，出站值为 `max`。移除本次持久配置，保留 `summary`、其他实验字段和用户原有工具 |
| 已设固定上限且 `deny` | HTTP 403，WS 按现有策略拒绝。没有上游调用或成功用量 |
| 公开 API 同一设置同时提供固定档位和持久配置、缺少 `clock` 或期限非法 | 400 并定位错误字段。历史中的合法模式切换按回合处理 |
| 上游缺少能力或映射到其他型号 | 排除不兼容候选。没有可用线路时给出明确错误，禁止把普通完成标成持久推理成功 |

公开 API 首次启用要看到 `output[].type="reasoning_deadline"` 和截止时间。工具结果续接沿用原截止时间，显式更新和新用户回合单独核对。用模拟时钟测试 `incomplete_details.reason="reasoning_deadline_exceeded"`。Codex OAuth 需要独立验证上游信号和跨回合行为。缺少证据时只报告“已转发”，HTTP 200 和用量标签都不足以证明启用。

`24h` 表示推理期限。第一阶段验收在线请求与续接。当前 [Responses 路由](../../backend/internal/gateway/httpapi/routes.go) 的 GET 用于 WebSocket，后台任务查询、取消、断线恢复和最终结算需要另做适配。完成前明确拒绝未支持的 `background:true`，避免客户端一直轮询。不要把整个网关的超时统一改成 24 小时。

## 4. Chat 音频兼容

先在 [Chat 解码](../../backend/internal/protocol/codec/chat/request_decode.go) 给 `decodeInputAudioPart` 加回归测试。这里已经把 `input_audio.data` 和 `format` 转成内部媒体对象。问题出在 [Responses 编码](../../backend/internal/protocol/codec/responses/legalize.go) 的 `buildWireMediaPart`，它仍输出嵌套的 `input_audio` 对象。对照 [Chat 音频](https://developers.openai.com/api/docs/guides/audio-chat-completions)和 [Responses 音频](https://developers.openai.com/api/docs/guides/audio-understanding)检查最终出站请求。

| 方向 | 输入内容项 | 预期出站内容项 |
| --- | --- | --- |
| Chat → Astra Responses | `{"type":"input_audio","input_audio":{"data":"…","format":"wav"}}` | `{"type":"input_audio","audio_url":"data:audio/wav;base64,…"}` |
| Chat MP3 → Astra Responses | 同上，`format="mp3"` | 使用 `data:audio/mpeg;base64,` |
| 原生 Responses → Responses | `audio_url` 或可解析的 `file_id` | 单一来源透传，保留已有 URL 前缀，避免再次编码 |
| Chat → 支持音频的原生 Chat | 标准 Chat 内容项 | 保留 Chat 结构 |

1. 在 [Responses 类型](../../backend/internal/protocol/codec/responses/wire.go)和[解码器](../../backend/internal/protocol/codec/responses/request_decode.go)对齐读写。只有转到已确认支持该格式的 Responses 线路时才转换。检查请求经过跨协议、同协议直传、重试后都没有重复或丢失媒体。
2. 检查 Base64、媒体格式、尺寸和来源互斥。`audio_url` 仅接收内联数据 URL。引用文件时应核对归属和上游文件可见性。第一版 MP4 暂存服务不接收音频文件。输入非法返回 400，超限返回 413。
3. 断言解码后的音频字节与输入完全一致，并保留文本与多个音频片段的相对顺序。无音频对照、三声升调、四声降调和中文数字分开评分。语音转文字接口不参与音高测试。


## 5. MP4 暂存与双节点访问

### 存储选择

本地单机默认用独立临时目录。生产双节点建议使用私有的 S3 兼容对象存储，两个应用节点共用同一命名空间。Redis 只放文件元数据、租约和额度计数。已有备份模块的存储权限和生命周期独立，视频单独配置。尚未配置共享存储时，双节点部署保持视频功能关闭。

```mermaid
sequenceDiagram
    participant C as 客户端
    participant A as 网关 A
    participant R as 共享 Redis
    participant S as 对象存储
    participant B as 网关 B
    participant U as 视频上游
    C->>A: POST /v1/files
    A->>R: 校验归属并预占配额
    A->>S: 分块写入 MP4
    A->>R: 登记可用状态与过期时间
    A-->>C: 本地 file_id
    C->>B: POST /v1/responses 引用 file_id
    B->>R: 校验归属、有效期并取得读租约
    B->>S: 流式读取
    B->>U: 交给已选定的视频线路
    U-->>B: 按轮返回帧、回答和用量
    B->>R: 释放读租约
    B-->>C: 最终回答
    C->>A: DELETE /v1/files/{file_id}
    A->>R: 停止新读取
    A->>S: 已有读取结束后删除
```

参考版本的[文件暂存](https://github.com/Wei-Shaw/sub2api/blob/v0.2.32/backend/internal/pkg/openaivideo/files.go)在进程内完成，文件、在途上传和处理工作内存有不同计数。下表最后一列是拟议初值，需经压测再调整。

| 项目 | Sub2API v0.2.32 | 本项目建议初值 |
| --- | --- | --- |
| 单文件 | 32 MiB | 32 MiB，按实际收到的文件字节控制 |
| 单用户 | 64 MiB、64 文件 | 两节点合计沿用，跨 Key 汇总 |
| 总暂存 | 每进程 128 MiB、1,024 文件 | 全集群 128 MiB、1,024 文件，计入正在写入的预留量 |
| 有效期 | 15 分钟 | 上传完成后固定 15 分钟，读取不续期 |
| 并发读取与处理 | 每进程最多 8 路，工作预算 128 MiB | 每节点先开 2 路，共享 64 MiB 处理预算，单路流式复制缓冲 256 KiB |
| 画面读取 | 每轮最多 12 帧，最多 4 轮 | 沿用上限，另计最大累计帧字节和最后一轮回答 |

按 32 MiB 上限计算，一个用户最多同时占用两份满额文件，全集群最多四份。对象存储减少常驻内存，处理阶段仍会产生 TLS、分块、图片和 Base64 缓冲。64 MiB 是应用内主动记账的预算，实际进程 RSS 还要单独测量。检查反向代理、请求体中间件、日志、审核、重试队列及上游 SDK 是否复制整段视频。入口总请求上限需为 multipart 头留空间，文件本身仍严格限制在 32 MiB。

### 文件接口和生命周期

- 在 [网关路由](../../backend/internal/gateway/httpapi/routes.go)注册 `POST /v1/files` 和 `DELETE /v1/files/:file_id`。第一版仅接受 `purpose=user_data` 和单个 MP4，校验容器结构与视频轨。先做鉴权和限流，再流式读取。建议新增 `backend/internal/gateway/video/` 管理存储与读取，将 HTTP 解析留在现有入口层。
- 上传时无模型字段。为[复合 Key 路由](../../backend/internal/gateway/httpapi/api_key_composite.go)补文件端点规则，按原始 Key 归属暂存，推理时再解析模型前缀、判定分组和提供商资格。删除仍须校验归属，允许余额不足的原持有人清理文件。
- 用随机 `file_id` 映射私有对象，记录租户或团队、用户、原始 Key ID 和版本、对象路径、大小、状态、过期时间。文件名只作展示。拒绝跨用户和跨 Key 读取，统一返回 404。日志仅保留请求 ID、大小、耗时和错误类别。
- Redis 原子检查用户和全局配额。未知长度先按单文件上限预占，完成后按实际字节释放差额。令牌过期、取消、存储写失败均需回收临时对象和配额，定时核对孤立对象。文件写完并登记成功后才返回 ID。
- 生命周期为 `uploading → ready → deleting → deleted`。删除或过期立即阻止新读，已有读取持短租约并有最大时长。清理任务用幂等标记释放额度，删除失败保留可重试记录。不要仅依赖 Redis 键到期通知。配置对象存储生命周期作为兜底。
- 约定错误码为非法格式 400、无权访问或已过期 404、超大文件 413、用户额度耗尽 429、全局容量或共享存储不可用 503。元数据服务异常时暂停新上传，普通文本转发照常工作。

## 6. 视频理解与结算

首版只实现非流式 `POST /v1/responses`、一段视频、一个 `video_read` 工具和 `execution="server"`。明确处理 `stream=true`、多文件、工具混用和 `execution="client"` 的拒绝响应。客户端模式后续单独实现 `video_id`、元数据读取、`call_id` 对应、帧和音轨回传及断线重放。协议以 [OpenAI 视频指南](https://developers.openai.com/api/docs/guides/tools-video-understanding)为准。

| 线路 | 实现方法 | 能力证据 |
| --- | --- | --- |
| API Key，提供商显式开启 | 将暂存对象上传到所选上游，同一账号下替换引用中的文件 ID，转发 Responses，结束后回收远端副本 | 上传、视频读取和删除接口均验证。检查成对的 `video_read_call`、`video_read_call_output` 和实际帧时间戳 |
| Codex OAuth，允许桥接 | 先确认账号提供可用的视频理解工具，再参考[桥接实现](https://github.com/Wei-Shaw/sub2api/blob/v0.2.32/backend/internal/service/codex_video_read_bridge.go)和[多轮处理](https://github.com/Wei-Shaw/sub2api/blob/v0.2.32/backend/internal/pkg/openaivideo/turn.go)获取指定片段、检查帧并继续推理 | 记录成功读取的时间段和帧数，核对模型答案。首版只承诺画面理解，音轨另测 |
| 无可用视频能力 | 上传至上游前剔除不合格候选，返回明确的能力错误 | 不把文件发送给无能力的账号，不改成纯文本请求继续执行 |

**调度**。从 [Responses 选择和转发](../../backend/internal/gateway/httpapi/openaiattempt/responses_attempts.go)的 `Select → Acquire → Forward → Complete` 接入。新增全局紧急关闭开关、分组允许设置和提供商能力设置，默认关闭。平台、模型、白名单、分组和凭据类型都合格后才可选。提供商显式禁用优先，API Key 中继必须显式开启。后台新建、编辑和批量修改使用相同规则。

**缓存**。在[提供商配置](../../backend/internal/provider/openai_configuration.go)登记开关，检查[调度快照](../../backend/internal/scheduler/rediscache/codec/provider.go)和[数据库载入](../../backend/internal/provider/postgres/provider_data.go)是否保留必要字段。按提供商、工作区、凭据版本和工具版本缓存结果。建议成功 30 分钟、明确缺失 15 分钟，同一账号并发检查合并。临时超时单独处理。更换账号或开关后让两节点同时失效。延续现有缓存优化，只存小型能力标记。

**重试与计费**。选定账号并上传之后，所有视频读取轮次绑定该账号。出现部分结果、超时或中断时保留已产生用量和待清理对象，禁止跨账号重放已发生费用的轮次。用父请求 ID、上游响应 ID 和轮次去重，累计每轮实际用量，按[用量结算规则](../domains/routing_and_billing.md#usage_settlement)执行一次用户结算。保留缓存 Token、输入输出、Fast 和专属倍率逻辑。Astra 视频理解走推理用量，避免误用视频生成的按秒价格。上传和删除不产生模型用量。


## 7. 本地验收脚本

以下命令用于开发完成后的联调，运行环境为 Bash、curl、jq、Python 3 和支持 libx264 的 FFmpeg。先在本地后台配置一条测试提供商、测试分组和普通模型调用 Key。`BASE` 默认指向本机；转发到真实上游会产生用量。需要对照时用同一组样本分别测试 OAuth 线路和 API Key 线路。

### 生成样本

```bash
media_dir=$(mktemp -d)
ffmpeg -v error -f lavfi -i \
  "aevalsrc=if(lt(mod(t\,0.7)\,0.45)\,0.3*sin(2*PI*440*pow(2\,floor(t/0.7))*t)\,0):s=16000:d=2.1" \
  -c:a pcm_s16le "$media_dir/tones.wav"
ffmpeg -v error -f lavfi -i "color=red:s=320x240:r=10:d=1.5" \
  -f lavfi -i "color=yellow:s=320x240:r=10:d=1.5" \
  -f lavfi -i "color=blue:s=320x240:r=10:d=1.5" \
  -filter_complex "[0:v][1:v][2:v]concat=n=3:v=1:a=0" \
  -c:v libx264 -pix_fmt yuv420p -movflags +faststart "$media_dir/clip.mp4"
```

### 验证 Persistent 和 Chat 音频

在同一终端输入本地 Key。首次测试 Persistent 时，将第 3 节的 JSON 保存为 `$media_dir/persistent.json`。如果只测音视频，跳过 Persistent 请求即可。

```bash
BASE=http://127.0.0.1:8080/v1
read -rs -p '本地测试 Key ' TEST_KEY
echo
if test -f "$media_dir/persistent.json"; then
  curl -sS --fail-with-body "$BASE/responses" \
    -H "Authorization: Bearer $TEST_KEY" -H "Content-Type: application/json" \
    --data-binary "@$media_dir/persistent.json" |
    jq '{status,error,deadlines:[.output[]? | select(.type=="reasoning_deadline") | {deadline,reason}]}'
fi
python3 - "$media_dir/tones.wav" <<'PY' >"$media_dir/audio.json"
import base64, json, sys
from pathlib import Path
audio = base64.b64encode(Path(sys.argv[1]).read_bytes()).decode()
content = [
    {"type": "text", "text": "有几个分开的音？音高如何变化？听不到就回答未读取。"},
    {"type": "input_audio", "input_audio": {"format": "wav", "data": audio}},
]
print(json.dumps({"model": "gpt-6.3-astra", "stream": False,
                  "messages": [{"role": "user", "content": content}]}))
PY
curl -sS --fail-with-body "$BASE/chat/completions" \
  -H "Authorization: Bearer $TEST_KEY" -H "Content-Type: application/json" \
  --data-binary "@$media_dir/audio.json" | jq '.choices[0].message.content // .error'
```

应答为三声逐渐升高。将 `messages[0].content` 中的第二项移除再试，确认模型没有继续报告相同音高。用相同问题发原生 Responses，比较结果和上游实际收到的音频字节。

### 验证 MP4 上传、分析和清理

下面的子进程会在退出时尝试删除它上传的测试文件。`READ_BASE` 默认与 `BASE` 相同。测试双节点时，先分别将这两个变量设为本地两个应用实例的 `/v1` 地址，并让它们共用同一测试数据库、Redis 和文件存储。

```bash
(
  set -euo pipefail
  READ_BASE=${READ_BASE:-$BASE}
  file_id=$(curl -sS --fail-with-body "$BASE/files" \
    -H "Authorization: Bearer $TEST_KEY" -F purpose=user_data \
    -F "file=@$media_dir/clip.mp4;type=video/mp4" |
    jq -er '.id | select(type=="string" and test("^file[a-zA-Z0-9_-]+$"))')
  cleanup_astra_sample() {
    curl -sS --fail-with-body -X DELETE "$BASE/files/$file_id" \
      -H "Authorization: Bearer $TEST_KEY"
  }
  trap cleanup_astra_sample EXIT
  jq -n --arg id "$file_id" '{
    model:"gpt-6.3-astra", stream:false,
    tools:[{type:"video_read",execution:"server"}],
    input:[{role:"user",content:[
      {type:"input_video_reference",execution:"server",file_id:$id},
      {type:"input_text",text:"按时间顺序列出背景颜色。读不到就回答未读取。"}
    ]}]
  }' >"$media_dir/video.json"
  curl -sS --fail-with-body "$READ_BASE/responses" \
    -H "Authorization: Bearer $TEST_KEY" -H "Content-Type: application/json" \
    --data-binary "@$media_dir/video.json" |
    jq '{status,error,items:[.output[]?.type],text:[.output[]?.content[]?.text]}'
  cleanup_astra_sample
  trap - EXIT
  code=$(curl -sS -o /dev/null -w '%{http_code}' "$READ_BASE/responses" \
    -H "Authorization: Bearer $TEST_KEY" -H "Content-Type: application/json" \
    --data-binary "@$media_dir/video.json")
  echo "删除后读取 HTTP $code"
  test "$code" = 404
)
unset TEST_KEY
```

应读出红、黄、蓝，删除后再次引用返回 404。只看到 HTTP 200 时还需检查上游工具记录。样本、请求体均位于 `$media_dir`，完成验收后可清理该临时目录。

## 8. 提交与上线检查

| 场景 | 验收方法 |
| --- | --- |
| 推理策略 | 对无上限、降级、拒绝、复合 Key、模型映射、WS 中途更新和切回普通模式逐项断言。历史空值保持空值，不能反推为 Persistent |
| 媒体兼容 | 增加非法 Base64、空音频、双来源、多片段、无声视频、错误封装、超限及未知内容项测试。错误在计费前返回 |
| 隔离与清理 | 两个实例交叉上传和读取。另一个 Key 猜中 ID 仍为 404。模拟断流、重复删除、租约超时、服务重启、Redis 故障及到期与读取并发 |
| 调度和计费 | 混合账号池中跳过无能力账号，缓存失效后重新选择。模拟两轮成功、第三轮失败、重复上报。核对账单等于已确认轮次，复用请求 ID 不重复扣款 |
| 内存与延迟 | 固定文本负载，依次加 1、2、4 路 32 MiB 上传和读取。记录每节点峰值 RSS、Go 堆、临时存储、限流、首输出和 5xx。达到预算时拒绝新增媒体任务，复查清理后租约与额度归零 |
| 回归 | 保持普通请求的模型映射、缓存、Fast 和用户分组下拉选择行为。按[统一倍率规则](../domains/routing_and_billing.md#group_model_pricing)核对 Astra 报价和结算。用 `make check-docs` 和 `make check BASE=240a14ba54343bbdca8984a3f558ef9a15807c64` 对照基线，单独记录基线已有失败 |

按阶段拆分提交。同步更新[二开清单](../fork_customizations.md)、[OpenAI 接口说明](../interfaces/openai_upstream.md)、[调度缓存说明](../architecture/provider_scheduling_and_cache.md)和[结算规则](../domains/routing_and_billing.md)。新增持久化字段前先检查现有配置和迁移账本，保留历史迁移和校验和。

灰度时先给本地测试分组开放，分别验证两类上游。进入生产前准备同版本旧镜像和独立开关。双节点逐台更新，先验证另一台健康、摘除目标节点，再更新并检查健康和业务请求，最后恢复原流量权重与各池状态。视频上传仅在所有接流节点均能识别文件 ID 后开放。回退时先停止新上传，保留已上传文件的清理能力，关闭对应功能并核对在途账单，再逐节点回退。

## 9. 参考实现

本项目基于 TokenFlux/TokenRouter。下表固定对照 [Wei-Shaw/sub2api v0.2.32](https://github.com/Wei-Shaw/sub2api/tree/998890b2d8841464191cea06a297b27d39adb2f6)，两个项目的网关和调度模块已经分开演进。按行为和测试移植，逐项核对接口、授权和许可。PR 状态核对于 2026-12-22。

| 功能 | 已合入参考版本 | 当时仍开放的 PR |
| --- | --- | --- |
| Persistent 与用量 | [#9376](https://github.com/Wei-Shaw/sub2api/pull/9376) 模型和策略、[#9445](https://github.com/Wei-Shaw/sub2api/pull/9445) 生效档位 | [#9464](https://github.com/Wei-Shaw/sub2api/pull/9464) Persistent 记录 |
| 音频 | [#8932](https://github.com/Wei-Shaw/sub2api/pull/8932) 能力声明 | [#7861](https://github.com/Wei-Shaw/sub2api/pull/7861) Chat 音频保留、[#9603](https://github.com/Wei-Shaw/sub2api/pull/9603) 独立转写 |
| 视频 | [#9496](https://github.com/Wei-Shaw/sub2api/pull/9496) MP4 暂存和 OAuth 桥接、[#9516](https://github.com/Wei-Shaw/sub2api/pull/9516) 管理开关与快照、[#9529](https://github.com/Wei-Shaw/sub2api/pull/9529) API Key 中继、[#9564](https://github.com/Wei-Shaw/sub2api/pull/9564) 能力预检 | [#9378](https://github.com/Wei-Shaw/sub2api/pull/9378) 调用 ID、[#9386](https://github.com/Wei-Shaw/sub2api/pull/9386) 回放 |
