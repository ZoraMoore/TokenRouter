# API 端点

大多数客户端在配置时都需要填写一个 API 地址（Base URL）。云桥词元 API 使用统一的默认域名，根据客户端协议选择对应格式即可。

## 端点一览

| 用途 | OpenAI 格式 | Anthropic 格式 |
| --- | --- | --- |
| 默认 | `https://api.scienceedu.me/v1` | `https://api.scienceedu.me` |

新配置请使用以上默认端点。云桥词元 API 没有需要切换的备用或加速域名。

::: tip 请求量较大时也使用默认端点

无论请求量大小，都请使用 `api.scienceedu.me`。客户端侧可通过合理的超时、有限重试和错误记录提高稳定性，详见[错误处理与排查](/api/errors)。

:::

默认端点也可在 [API 密钥页面](https://api.scienceedu.me/keys) 中查看和复制。

## 该选哪个格式

看客户端要求，不是看模型。

- **OpenAI 格式**（以 `/v1` 结尾）：绝大多数客户端使用，例如 Cherry Studio、RikkaHub、OpenCode、WorkBuddy，以及任何标注“OpenAI 兼容”的工具。
- **Anthropic 格式**（不带 `/v1`）：`Claude Code` 等原生走 Anthropic 协议的客户端使用。
- **Gemini 原生格式**（不带 `/v1`）：Gemini SDK、Gemini CLI 等客户端使用 `https://api.scienceedu.me`，客户端会请求 `/v1beta/models/...`。

如果客户端配置项是 `ANTHROPIC_BASE_URL`，使用 Anthropic 格式；配置项是 `OPENAI_BASE_URL` 或 `Base URL` 时，一般使用 OpenAI 格式。各客户端教程均已注明具体填写方式。

::: warning 不要重复添加路径

OpenAI 兼容客户端通常会在 Base URL 后自动追加 `chat/completions`、`responses` 等路径；请不要手动添加。若最终请求变成 `/v1/v1/...`，请去掉其中一个 `/v1`。

:::

## 接口列表

| 方法与路径 | 协议 / 用途 |
| --- | --- |
| `GET /v1/models` | 查询当前 Key 可见模型 |
| `GET /v1/sub2api/billing` | [查询 Token 倍率](#key-billing) |
| `GET /v1/usage` | [查询余额、Key 额度与计费来源](#key-billing) |
| `POST /v1/responses` | OpenAI Responses API |
| `POST /v1/chat/completions` | OpenAI Chat Completions |
| `POST /v1/embeddings` | OpenAI Embeddings；仅在分组与上游支持时可用 |
| `POST /v1/images/generations` | OpenAI 风格图片生成 |
| `POST /v1/images/edits` | OpenAI 风格图片编辑 |
| `POST /v1/messages` | Anthropic Messages API |
| `POST /v1/messages/count_tokens` | 消息 token 预估 |
| `GET /v1beta/models` | Gemini 原生模型列表 |
| `POST /v1beta/models/{model}:generateContent` | Gemini 非流式生成 |
| `POST /v1beta/models/{model}:streamGenerateContent` | Gemini 流式生成 |
| `POST /v1beta/models/{model}:countTokens` | Gemini token 统计 |

图片、视频、实时语音等能力只对匹配的平台、模型与分组开放。返回 `404` 不一定表示地址拼错，也可能表示该分组不支持该能力。

## 鉴权

推荐统一使用 Bearer Token：

```http
Authorization: Bearer sk-YOUR_API_KEY
```

Anthropic SDK 常使用：

```http
x-api-key: sk-YOUR_API_KEY
anthropic-version: 2023-06-01
```

Gemini SDK 也可使用：

```http
x-goog-api-key: sk-YOUR_API_KEY
```

## 查询倍率和余额 {#key-billing}

下游探针可用同一把 API Key 查询倍率和余额，无需网站账号、密码或人机验证。要自动同步一个倍率和钱包余额，[创建密钥](/guide/api-key)时选一个分组，结算方式选「仅使用余额」。下面的命令从环境变量 `API_KEY` 读取密钥。

```bash
curl -fsS 'https://api.scienceedu.me/v1/sub2api/billing' \
  -H "Authorization: Bearer $API_KEY"

curl -fsS 'https://api.scienceedu.me/v1/usage?days=1&start_date=2026-12-25&end_date=2026-12-25' \
  -H "Authorization: Bearer $API_KEY"
```

### 读取倍率

例如分组倍率为 `0.07`，该用户在此组有 `0.03` 的专属倍率，第一条请求会返回以下格式。

```json
{
  "object": "sub2api.key_billing",
  "schema_version": 1,
  "billing_scope": "token",
  "group_rate_multiplier": 0.07,
  "user_rate_multiplier": 0.03,
  "resolved_rate_multiplier": 0.03,
  "peak_rate_enabled": false,
  "effective_rate_multiplier": 0.03,
  "observed_at": "2026-12-25T01:30:00Z"
}
```

| 想查什么 | 读取方式 |
| --- | --- |
| 下游同步的倍率 | 读 `resolved_rate_multiplier`。有专属倍率就用专属值，未设置时用分组值，响应中省略 `user_rate_multiplier`。 |
| 当前时段的倍率 | 读 `effective_rate_multiplier`，它已计入高峰因子。启用高峰计价时，`timezone`、`peak_start`、`peak_end` 和 `peak_rate_multiplier` 给出时区、窗口与倍率。 |
| 分组名称与描述 | 在倍率路径后加 `?include=group`，读取 `group_name`、`group_description`。 |
| 一把 Key 绑定多个分组 | `mode=multi_group` 时按 `mappings[].prefix` 读取对应的 `billing`，顶层没有统一倍率。 |

管理员在「分组管理」中点「编辑」，修改「费率倍数」，就能调整所有沿用分组价的用户。只给一个用户改价时，点该分组的「更多」→「专属倍率」，选择用户并保存。探针下次查询就能读取已保存的值。

这里声明的是余额支付的 Token 倍率，具体模型的价卡、订阅套餐和图片计价另按请求计算。

### 读取余额

当第二条请求返回 `billing.source=balance` 时，读顶层 `balance` 和 `balance_unit`。例如 `"balance": 18.125`、`"balance_unit": "USD"` 表示钱包余额为 18.125 美元。日期参数只筛选使用统计。

没有额度限制时，`remaining` 和 `balance` 相等。设置了 Key 总额度后，`remaining` 表示这把 Key 还能用多少，只有滚动限额时该字段可省略。若 `billing.source=subscription`，接口显示订阅余量，钱包余额不会出现在响应里。

## 请求关联 ID

遇到问题时保存响应中的 `X-Request-ID`。应用也可以主动传入合法的 `X-Request-ID` 或 `X-Client-Request-ID`，便于把客户端日志与服务端请求对应起来。

```bash
curl https://api.scienceedu.me/v1/models \
  -H "Authorization: Bearer sk-YOUR_API_KEY" \
  -H "X-Request-ID: my-test-20260820-001" \
  -i
```

不要在工单或群聊中提供完整 API Key。排查通常只需要时间、接口、模型、HTTP 状态码、Request ID 和脱敏后的错误体。

## 相关入口

- [创建 API Key](/guide/api-key)：先获取密钥；
- [快速开始](/guide/quickstart)：按客户端选择接入方式；
- [常见问题](/help/faq)：连接与使用中的常见问题；
- [错误处理与排查](/api/errors)：HTTP 错误与请求失败处理。

## MiniMax 与 DeepSeek 工具

分组开放 MiniMax 模型后，可用 Chat Completions、Responses 或 Messages。具体可用模型和协议以当前分组为准。

DeepSeek 独立工具用普通 API Key。每个接口都使用 `POST`，请求省略 `model`。分组需要开放对应的工具权限。

| 接口 | 请求内容 | 计量单位 |
| --- | --- | --- |
| `/v1/tools/search` | 网页搜索或文搜图传 `query`，以图搜图传 `image` | 有结果的调用次数 |
| `/v1/tools/fetch` | 网页地址 `url` | 提取到正文的调用次数 |
| `/v1/tools/ocr` | 表单文件 `file` 和识别用途 `purpose` | 页数 |
| `/v1/tools/tts` | 文字 `text` 和音色 `voice_id` | 字符数 |
| `/v1/tools/asr` | 表单音频文件 `file` | 音频时长 |

搜索的 `type` 可选 `text`、`text_to_image`、`image_to_image`。搜图返回匹配的已有图片和来源页。以图搜图时使用 `image.url` 或 `image.base64`，二选一。Base64 内容不带 Data URL 前缀。
