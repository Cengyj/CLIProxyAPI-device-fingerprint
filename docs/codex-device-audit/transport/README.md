# Codex 发送链与 WebSocket 注册隔离

本次修改前版本为 `b1d1f46e04c7afce1951712fe5af9b6cb4f40d71`。下列协议测试使用进程内 HTTP/WS 回环接收端执行真实 executor。经公开服务路由的独立记录在上级目录的 `service/`。测试凭证、账号和响应均为合成数据。

## 请求出口与身份检查点

| 入口 | 调用与最终出口 | 已验证的边界 |
|---|---|---|
| `CodexAutoExecutor.Execute/ExecuteStream` | 选择 HTTP/WS、解析所选凭证及 SIWC 路由，将同一条 attempt 的身份传给 body/header | `AutoTransportIdentityHints`、`HTTPManagerReselection` 和原生/SIWC 同成员刷新 |
| HTTP、SSE、`/responses/compact` | `codex_executor_execute.go`/`codex_executor_stream.go` → `cacheHelperDoc` → `Resolve/ValidateInput/ApplyDoc` → `FinalizePayloadDoc` → `ApplyHeadersFromSource` → 凭证/模型头 → `doCodexRequest` | 最终规则仅执行一次。zstd 回退沿用请求 context 中的身份和已完成的 body。HTTP 自有的 `previous_response_id` 删除先于 device，完整历史由调用方重放。compact 的流式调用被原路由拒绝。 |
| WS 同步和流式 | `codex_websockets_execute.go` 或 `prepareCodexWebsocketStreamWithDevice` → 原始输入检查、目标 Doc 改写 → `prepareSessionInstructions` → 用户规则 → 只读检查 → 凭证/模型头 → `FinalizeCodexWebsocketHeaders` → `IdentityForHandshake` → `ensureUpstreamConnWithSIWC`/指定物理连接 → `response.create` | 续接、指令链、required socket 无可用兼容连接时返回既有 replay/丢失连接错误。普通完整请求可以重握手。新申请的安装头需要真实握手才能生效。 |
| 已开始的 duplex | `streamCodexDuplex` 固定物理连接、所选凭证和策略。create/append 仍走最终规则。steer 使用物理身份处理已有字段。interrupt 取连接与正在执行响应快照，局部改写后直接发送 | create/append 复核握手及注册归属，steer/interrupt 在 `connMu` 内复核同一 `conn`、注册与最终业务字段。控制帧没有独立上游凭证选择，也不会凭空生成安装字段。interrupt 不走普通 payload 规则。 |
| duplex 触发本地 summary | `executeCodexResponsesCompaction` 单独选路建立 HTTP attempt，后续 append 用合成 compact parent 重建输入，再回到已固定的 WS 策略 | `AcceptanceDuplexLocalSummary` 覆盖开关切换、显式 ID 改变、SIWC 与字段缺失。 |
| 非目标出口 | `HttpRequest/PrepareRequest`、原生 images、Live、alpha/search、API-key、`CountTokens` | 通用发送、独立图片、本地计数均绕开 device 的 Responses 构造。图片翻译后使用 Responses 时按最终出口进入。`HTTPScopeAndCloaking`、`HTTPDirectImagesAndLocalCount`、`HTTPMultipartResponsesImage`、`ExcludedInheritedContext` 覆盖实际边界。 |

## 修复与基线差分

| 实际输入与可观察字段 | 修改前 | 候选 | 回归 |
|---|---|---|---|
| Manager 登记 `record.json` 和 `record.json `。同一个账号/显式安装 UUID，不同合成 bearer。第二条记录请求 `previous_response_id` | 旧连接收到续接。握手仍是第一条记录的 bearer | 返回 replay，未写帧。下一条完整请求在连接 2 发送第二条记录的 bearer | `WebsocketRecordOwnsHandshake/distinct-record`，同步与流式 |
| 同一记录再次 `Register`，public ID/账号相同，epoch 增大 | 两笔注册共用一个认证连接 | 已知 epoch 变化需要新的握手。增量请求保持原恢复语义 | `WebsocketRecordOwnsHandshake/new-registration`、`DuplexRegistrationChange` |
| 直接 SDK/文件加载的记录 epoch 为 0，同一成员更新后再次取得已登记快照 | 既有同成员的刷新续接可用 | 精确 ID、主体和有效握手相容时继续使用物理连接。首次得知非零 epoch 后保留它，后续不同非零 epoch 被隔离 | `WebsocketRecordOwnsHandshake/initially-unversioned`、`HomeSIWCWebsocketSubject` |
| 启用 device 的旧连接失效，重载为 off，然后发带 parent 的增量请求 | 向连接 2 发送旧 parent | 上一条实际握手的模式位保留到下次成功握手。增量请求要求完整重放，完整请求可在连接 2 使用 off | `WebsocketPreviousAfterLossAndReload`，同步与流式 |
| 竞争拨号同时完成 | 已有设备/目标相同的竞争者可复用赢者。仅注册不同的候选身份无法区分 | 不同确切记录或已知 epoch 的输家关闭，赢者保持唯一负责业务帧。相同注册复用赢者 | `AcceptanceWebsocketCompetingDial`，用 channel 控制两个握手的完成次序 |

注册比较只增加每条连接的确切记录标识和 `uint64` 序号。断线后保留一个布尔位，无需存储历史设备 ID、已删除凭证或响应 ID。每次实际新握手覆盖此位。没有 epoch 的外部 SDK 记录，只能用它提供的记录 ID、主体与最终头判断兼容性。现有 `terminalResponseIDs` 从 8.1.4 起随长连接收到的不同终态 ID 数增长，服务整体内存上界不能由 device 组件的固定状态推出。另有通用 `Manager.RemoveIf` 主动去除记录 ID 两端空白，而 `Register/GetByID` 使用原键，直接 SDK 删除这类特殊记录的行为在 device 模式外也存在。

## 涉及的文件

| 文件，路径前缀为 `internal/runtime/executor/` | 与缺陷或验证的关系 |
|---|---|
| `codex_websockets_session.go` | 物理连接记录归属、区分未知 epoch、断线后保留上一握手模式。existing、detach、竞争拨号和绑定在相应锁下复核。上述四组回归覆盖。 |
| `codex_websockets_execute.go`、`codex_websockets_stream.go` | 同步/流式候选快照来自实际选择的记录。断线与热切换走已有的续接恢复分支。 |
| `codex_websockets_request.go` | 指令链获得连接证据前，使用与最终发送相同的注册归属判断。覆盖 `CodexSessionInstructionsWebsocket`、`WebsocketSessionInstructions`。 |
| `codex_websockets_duplex.go`、`codex_websockets_executor.go` | append 复核冻结连接的归属。steer、interrupt 从物理快照产生仅更新有效字段的绑定，保留原始注册信息。覆盖 `DuplexRegistrationChange`、`AcceptanceDuplexControlSequence`、`AcceptanceWebsocketConcurrentInterruptClose`。 |
| `codex_device_fingerprint_transport_test.go`、`codex_device_fingerprint_acceptance_ws_test.go` | 记录新旧注册、竞争拨号、旧连接失效后切换模式的可观察回归。接收端核查帧、实际握手和连接编号。 |
| `codex_device_fingerprint_conversation_test.go` | 每种模式新建独立 peer，生成不可预知的 response/call ID，核对账号、连接、逻辑 session、工具输出与重复执行。 |
| `codex_device_fingerprint_websocket_bench_test.go` | 合成 OAuth、同一凭证/会话的真实 WS 往返。精确检查一个握手和每轮一帧，报告客户端与回环服务在同一进程的总开销。 |

## 重放

```sh
go test -mod=readonly ./internal/runtime/executor/helps ./internal/runtime/executor -run '^TestCodexDeviceFingerprint(HomeSIWCWebsocketSubject|WebsocketRecordOwnsHandshake|DuplexRegistrationChange|WebsocketPreviousAfterLossAndReload|WebsocketConversation|AcceptanceWebsocketCompetingDial)$' -count=1
go test -mod=readonly ./internal/runtime/executor -list '^BenchmarkCodexDeviceFingerprintWebsocketReuse$'
GOMAXPROCS=2 go test -mod=readonly ./internal/runtime/executor -run '^$' -bench '^BenchmarkCodexDeviceFingerprintWebsocketReuse$' -benchtime=300x -benchmem -count=5
```

复现修改前失败时，把本次 `codex_device_fingerprint_transport_test.go`、`codex_device_fingerprint_conversation_test.go`、`codex_device_fingerprint_websocket_bench_test.go` 复制到独立的上述基线 checkout 对应目录。`WebsocketConversation` 自身在两版均通过。每种模式的四条连接收到五次有效请求，包括一次真实工具输出续接。接收端拒绝四笔坏输入（重复输出、另一账户/连接的 parent、错误的 call ID 和未知 parent），每笔返回 HTTP 等价状态 400 和匹配的上游 code。字段矩阵的固定 `r1` 未用于此测试。

## WS 往返开销

Apple M6（12 个逻辑 CPU），macOS 27.2.1 arm64，Go 1.27.1，`GOMAXPROCS=2`，一个同步客户端，单个保留的本地 socket，无网络代理，日志阈值 Warn。原始客户端 JSON 为 118 B，包含已有独立安装字段。握手输入带 turn JSON。每个样本先完成一次预热握手，再计时 300 次端到端往返。采集五对样本，同一对内按相邻次序运行，三对先基线、两对先候选。原始工具输出见同目录 `ws-before.txt` 和 `ws-after.txt`。以下为五次中位数，区间是样本中的最小/最大值。

| 模式 | 修改前 ns/op（范围） | 候选 ns/op（范围） | B/op 前 → 后 | allocs/op 前 → 后 | 每个样本的额外握手 |
|---|---:|---:|---:|---:|---:|
| off | 86,910 (72,312–94,363) | 90,599 (85,816–94,460) | 247,062 → 247,058 | 164 → 164 | 0 |
| device | 65,428 (61,161–71,005) | 67,158 (61,317–82,179) | 252,111 → 249,951 | 218 → 209 | 0 |
| inject | 58,386 (56,261–64,605) | 62,547 (55,440–74,135) | 254,235 → 251,348 | 233 → 221 | 0 |

启用时的分配数量减少，样本耗时区间有重合。端到端 B/op 同时计入现有 WS 读通道、传输、翻译和模拟端。此样本的返回 ID 固定，适于测复用开销。随机多轮 ID 的正确性由独立协议测试验证。

参考源码指纹可在两个版本重算。排序后拼接每个仓库相对路径的 UTF-8 字节、一个 NUL、该文件的二进制 SHA-256，再对拼接结果做 SHA-256。文件集合为 `internal/runtime/executor/codex_websockets_*.go` 的非测试文件、`internal/runtime/executor/helps/codex_device_fingerprint{,_connection}.go` 和 `internal/auth/codex/jwt_parser.go`。

- 修改前 `1f0635c7d40847440e5b613c0adbb5d7744a71872e00af140248e34756921c86`
- 候选 `85387f3433f25fdc4cfecfd343c20146857d6a74dbba9d47c616d1e1fcde2d9c`

`regressions.json` 保留本轮定向测试的命令、实际运行的顶层测试、原始失败断言和 skip。最终基线失败发生在九个叶子用例（注册归属六个、duplex append 一个、断线切换两个）。候选定向六个顶层测试通过。独立 `-race` 选择还包括控制序列、竞争拨号、旧生命周期回调、interrupt/close、绑定与写失败、指令链和 payload barrier，两个包合计 14 个顶层测试通过，没有 skip。真实外部 OAuth/模型服务未参与本实验。
