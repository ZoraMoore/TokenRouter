# Astra 6.3 本地开发验收记录

[原始方案](astra-6.3-local-development.md)以 `240a14ba54` 为程序基线。本次在 `production/v0.8.1-20261217` 的 `4c9832c38a` 上开发。两者的差异只有 README 和交接文档。以下记录限于本机，未部署到生产。

## 验收范围

| 阶段 | 已验证 | 待完成或待验证 |
| --- | --- | --- |
| 1. Persistent | HTTP、WS 策略测试，普通及复合 Key 的目录与请求分组，降级、拒绝、模拟期限信号和实际用量落库 | 真实公开 API 与 Codex OAuth 的期限、工具续接、新用户回合、客户端预设显示。模型列表扩展字段无法证明客户端识别，期限信号未单独持久化 |
| 2. 音频 | Chat 到 Responses 的 WAV 和 MP3 字节、顺序、重编码、错误输入。模拟上游按实际请求返回 SSE | 中文数字、升降调、无声对照、原生音频文件引用。当前拒绝音频文件 ID |
| 3. MP4 | 两个进程交叉访问，共享 Redis 和同一个私有临时目录。两个独立目录与 S3 SDK 客户端另用模拟对象服务验证。租约、定时过期、回收、重新清理、Redis 不可用 | 真实私有 S3 桶、对象存储生命周期、进程被杀后的孤立文件清理、完整内存与延迟压测 |
| 4. 视频 | API Key 线路的能力筛选、单文件托管上传、引用替换、请求与远端删除。确认单次模型调用按文本用量结算 | 真实账号的画面理解、失败远端副本的自动重清理 |
| 4. OAuth 桥接 | 模拟工具预检、共享能力缓存、上传、指定时段取帧、审核和回放、失败用量、重复响应去重、分轮计价和单次结算 | 真实 OAuth 工作区是否提供工具、真实模型画面识别与生产账单 |

## 测试环境与观测

1. 初始 4 个 Go 包和 80 项前端测试通过。Docker 守护进程未运行，使用本机 Go 1.27.4 构建服务，启动隔离的 PostgreSQL 18、Redis 和两个网关实例。模型和远端文件均由本地模拟服务响应。没有使用生产配置、账号或数据。
2. 两个网关的 `/health` 均返回 `{"status":"ok"}`。复合 Key 的 `alpha/gpt-6.3-astra` 命中放开组，`beta/gpt-6.3-astra` 命中上限组。模型目录仅在前者声明 `supports_persistent_reasoning`。数据库保留两个完整前缀，分别记录 `persistent → persistent` 和 `persistent → max`。拒绝组返回 403，缺时钟、档位冲突或后台请求返回 400。
3. 用 FFmpeg 生成 WAV、MP3 和红黄蓝三段 MP4。模拟上游的 `audio_url` 解码后与源文件逐字节相同。视频回包里的工具调用和帧时间戳由模拟端提供。模型回答固定为 `mock-ok`，未测量识别效果。
4. 节点 A 上传、B 引用成功，A 删除后 B 引用返回 404。另一 Key 删除返回 404，所属 Key 删除返回 200，重复删除返回 404。用 WAV 冒充 MP4 返回 400，32 MiB 多一个字节返回 413。
5. 32 MiB 样本在小视频末尾添加合法的 MP4 空闲区，验证传输和配额。首轮脚本端口选择错误，已舍弃。修正后只对两个网关端口发起请求。网关 A、B 约每 25 毫秒采样的 RSS 最大值分别为 303872、296432 KiB。这些数据包含进程本身，未分离 Go 堆和原生分配。

| 同一用户同时发起的上传数 | 上传、跨节点推理和删除均成功 | 429 | 整批秒数 | 结束时文件数 / 字节数 |
| --- | --- | --- | --- | --- |
| 1 | 1 | 0 | 0.157 | 0 / 0 |
| 2 | 2 | 0 | 0.185 | 0 / 0 |
| 4 | 2 | 2 | 0.201 | 0 / 0 |

三批共有 5 次推理成功，数据库新增 5 条用量，`video_count` 均为 0。每次模拟返回 100 个输入和 5 个输出 Token。上传、删除和拒绝的请求均未新增推理账单。

## 回归入口

按原方案生成 `tones.wav` 和 `clip.mp4`，在同一终端补齐 MP3。样本测试需要 `ffprobe` 在 PATH 中。缺少 `ASTRA_SAMPLE_DIR` 时，依赖样本的测试会跳过。

```bash
ffmpeg -v error -i "$media_dir/tones.wav" "$media_dir/tones.mp3"
export ASTRA_SAMPLE_DIR="$media_dir"
go -C backend test -p 3 -tags=unit ./internal/gateway/{requeststate,ws,ws/httpapi,httpapi,httpapi/openaiattempt,video,provider,provider/selection,forward,completion} \
  ./internal/{routing,provider,billing,scheduler/rediscache/codec,protocol,protocol/convert,protocol/codec/chat,protocol/codec/responses}
pnpm --dir frontend exec vitest run src/components/admin/group \
  src/views/admin/providers/operations/__tests__/BulkEditProviderModal.spec.ts \
  src/views/admin/providers/form-model src/views/admin/__tests__/GroupsView.tabs.spec.ts \
  src/views/user/__tests__/KeysView.spec.ts src/views/user/__tests__/UsageView.spec.ts
make check-docs
make check BASE=240a14ba54343bbdca8984a3f558ef9a15807c64
```

定向回归覆盖 18 个 Go 包和 272 项前端测试。全仓前端注释检查使用相同的检查器对比基线与工作区，基线 239 条，当前 235 条，本次改动的前端文件从 4 条降为 0 条。未执行 Docker 集成套件和 `make verify`。

## OAuth 桥接移植验证

来源是 [Sub2API v0.2.32](https://github.com/Wei-Shaw/sub2api/tree/998890b2d8841464191cea06a297b27d39adb2f6/backend/internal/pkg/openaivideo)。核对时 main 与版本标签解引用到同一提交。TokenRouter 保留原有 Redis 和 S3 文件服务，使用独立的 OAuth 视频开关。配置见 [Astra 视频理解](../interfaces/openai_upstream.md#astra_video)。

| 验证入口 | 结果 |
| --- | --- |
| `TestCodexVideoLoop` | 实际 Responses 转发器和模拟传输完成一次上传、两次取帧和三轮推理。累计 30 输入、9 输出、6 缓存读取。缺少工具时未上传 |
| `TestProbeAcrossNodes` | 两个存储实例共享预检结果，十个同时请求只执行一次远端检查。分别验证正负缓存、瞬时失败和身份切换 |
| `TestVideoPreflightThenPartialSettlement` | 无能力账号被排除，第二个账号失败时只触发一次部分结算 |
| `TestVideoRoundsUseSeparateContextWindows` | 两个 15 万 Token 窗口未触发单轮长上下文加价，财务仓库替身只收到一次结算调用 |

用前述 MP4 样本设置 `ASTRA_SAMPLE_DIR` 后执行 `go -C backend test -tags=unit ./internal/gateway/video/... ./internal/gateway/httpapi ./internal/gateway/text ./internal/gateway/completion`。模拟传输用固定帧校验工具协议，未连接真实 OAuth 账号，未验证真实上游返回画面或语音。
