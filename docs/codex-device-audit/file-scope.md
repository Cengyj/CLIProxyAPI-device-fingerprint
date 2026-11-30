# Codex 文件凭据适用范围验证

本次基线为 `76ac4d4513316323b8add45bd8a9e519cdf1c71d` 加上 2026-11-30 开工时的工作区改动，包括 15 个已跟踪文件和 1 个未跟踪的回放归属测试。两版使用相同的服务探针、合成凭据和本地上游。服务运行在 Linux arm64 的 Alpine 容器中，网络限定为容器回环，使用 2 个 CPU、768 MiB 内存。

历史版本 CLIProxyAPI-8.1.4 的 Codex 请求构造已支持显式 `prompt_cache_key` 和从内部会话元数据取得的缺省缓存键，reasoning 回放已通过 `call_id` 关联工具请求与结果。本轮沿用开工版本的协议处理。历史源码只用于确认这些行为的来源。

## 实现和覆盖范围

| 环节 | 本次修改及实测 |
|---|---|
| 文件来源 | watcher、管理导入、文件存储读取和显式登录保存从原始文件记录来源。运行时注入、伪造路径、序列化的 Home 记录、独立 API Key 和混合了 key 的 JSON 均无法通过检查。普通 SDK 自动保存后，原内存记录仍按运行时凭据处理。重新从文件读取可建立新的文件来源。 |
| 发送资格 | Codex 执行器使用实际选中的凭据和 Responses 或 compact 路径判定资格。每次发送查询内存中的注册状态。已退役快照在发送前、压缩降级重发前和 WS 写入检查处失效。离开管理器直接调用 executor 的 SDK 文件观察没有注册撤销信号。 |
| 内部归属 | 管理器为每个已发布的文件注册维护独立生命周期。Codex 回放依据调用方、凭据主体、原始会话及父子线程区分。普通新尝试按当前模式检查连接。要求旧连接的续传遇到模式冲突时返回既有的重放错误。已在执行的 duplex 使用其冻结握手，发送控制帧时仍检查注册有效性。 |
| 长标识 | 现有按客户端输入派生的 ID 改为散列完整输入。两个源标识共享前 256 字节时，各自的后缀仍参与散列。短 session 和 thread 有原编码的固定向量回归。 |
| 配置 | 文件设置优先于全局默认。无效非字符串覆盖关闭处理。控制面仍接受四种模式。Claude 的配置与执行器沿用自身逻辑。 |
| 本次验收边界 | off 保持原有请求处理。device 的文件凭据安装字段通过实服对比。session、full 的文件边界和内部隔离已测试，现有对外会话仍可能随原始输入变化，HTTP 头与体可能不一致，普通 WS 与流式 WS 的覆盖有差异。全模式对外字段一致性未验收。 |

## 三轮检查

1. 适用范围检查复现了空提供方和运行时 OAuth 记录误启用。回归矩阵覆盖六种不适用凭据形状、四种配置和五条传输路径，并额外检查异常文件设置、转义键及重复凭据字段。
2. 生命周期与并发检查复现了首次请求持久化后的 1012。文件存储保存时会把身份元数据复制到属性中，watcher 重读使用另一组属性。修复比较逻辑后，同一主体的二次工具调用继续复用原连接。删除、禁用、注册替换及旧快照降级重发均有独立用例。
3. 交错部署起点与当前服务，四对运行各比较 38 组 HTTP、SSE、WS 和 compact 报文，共 152 对，未解释差异为 0。并发账号探针记录 1,360 条。调用方探针记录 48 条四模式工具、续传和 interrupt 报文，以及 24 条热更新并发报文。混合实例按 off、device、session、full、off 热更新，共核对 15 组 Claude OAuth、Claude API Key 和 Codex 上游 API Key 的请求与响应。Claude 的逐请求 UUID 和响应生成时间分别校验并归一。两个独立 key 路径的连接复用和两个认证文件在首个 off 请求后的内容、mtime 均检查。

参考项目的本地 HTTP 转发探针另行运行，取得 48 条捕获和 36 条相对于其自身 off 的差分。CPA 沿用自身的认证文件、Manager、`*ojson.Doc` 和执行器。参考实现的账号随机种子、数据库和 WS 连接池没有移植到 CPA。该比较覆盖 off 和 device。CPA 保留原有 turn、时间字段和 prompt cache 处理，未实现参考项目的每次尝试 turn/时间快照或有条件替换默认 prompt cache key 的逻辑。

额外用同一服务二进制实测了两条链路。第一条通过 v8 管理接口上传凭据、替换成员、禁用、恢复、删除。上传、替换和恢复的业务请求均为 200，替换后 installation 随成员变化，恢复后保持稳定。禁用和删除的业务请求均为 400，旧工具续传 WS 返回 1012，接收端收到零次请求。Claude 文件在五步中的哈希和修改时间都一致。第二条从 Codex 客户端 Responses 入口实际路由到 OpenAI-compatible 的 Chat Completions 接收端，覆盖四模式及回滚的五条完整报文，保持目标模型、自定义缓存键、响应内容和连接复用。[管理生命周期探针](service/credential_lifecycle_test.go) · [跨厂商探针](service/provider_scope_test.go)

## 四种配置的实际行为

| 有效设置 | 当前可观察到的行为 | 验证边界 |
|---|---|---|
| off | 指纹模块不额外写字段。CPA 仍执行自身的会话、缓存和协议转换。 | 本地最终报文与开工版本对比，包含紧凑请求、工具引用和关闭后回滚。 |
| device | installation 按实际 SIWC、显式安装 ID、账号/成员及凭据记录 ID 的既有优先级解析。常规请求写头与体。SIWC 和 duplex 控制帧只处理协议允许的已有字段。内置处理沿用客户端 session、thread、自定义缓存键和有效 turn 字段。 | 最终规则可以删除或覆盖内置值。实服验证了同主体重启稳定、成员和工作区变更隔离以及协议引用保持。 |
| session | session 仍由主体和原始客户端 session 决定。现有代码计算 thread，但没有在该模式写出派生的 thread。 | 通过了共享原始标识的调用方隔离测试。账号级 session、不同客户端会话到对外 thread 的映射未交付。 |
| full | session 和 thread 仍受原始客户端输入影响。已有 window 沿用输入，缺失时独立请求头使用派生 thread 加 `:0`。 | 通过了内部工具、续传和取消归属测试。同一成员的所有调用方共用对外 thread、window 跨字段一致性未交付。 |

在尚未完成的两种模式中，有效原始 session 缺失时现有派生使用主体加空串。采集识别连字符头的首值，未覆盖下划线输入别名，也未确定大小写变体冲突时的选取顺序。HTTP 的头和体分别取源。流式 WS create 可共用一组标识，普通 WS Execute 仅应用设备处理。内嵌 turn 请求头未同步 session/thread，正文与独立头的 window 可不同。有效 turn ID 和开始时间继续沿用输入。参考程序仅在缓存键等于捕获的原正文 session 时改写，CPA 现有的自定义键在本轮报文中保留。

参考程序区分账号对外标识、调用方内部状态和物理连接复用。本轮在 CPA 采用后两项原则。参考程序对共享 OAuth 的描述明确以减少上游可见设备和会话为目的。本轮修复凭据授权范围、撤销和内部隔离，跨独立调用方隐藏共享使用的对外会话合并未交付。

## 性能和资源释放

第一组配对测量里，off HTTP 吞吐中位数从 1,168 降至 1,073 请求/秒，p95 从 6.375 升至 7.654 ms。独立微基准确认关闭模式仍在核对凭据类型。改为有效配置明确为 off 时直接返回，仍仅对符合文件条件的凭据报告异常配置。五次单独测量的 resolver 中位耗时为开工版 52.64 ns、优化前 171.3 ns、优化后 18.14 ns，每次分配均为零。该微基准不能说明端到端延迟变化的原因。

在 Linux arm64 回环容器中，两版服务各编译一次，共用一份探针，基线先跑与当前版本先跑各两对。每版每模式实测 256 次 HTTP 请求、4,096 次双轮 WS 工具交换，并发均为 4。表内为四次运行的中位数。HTTP 吞吐包含探针资源采样时间，p95 单位为毫秒。

| 模式 | HTTP 请求/秒，起点 → 当前 | HTTP p95 | WS 交换/秒 | WS p95 | HTTP 峰值 RSS（KiB） | WS 峰值 RSS（KiB） |
|---|---:|---:|---:|---:|---:|---:|
| off | 1,342 → 1,160 | 4.212 → 5.475 | 6,711 → 6,624 | 0.961 → 0.954 | 65,736 → 65,420 | 54,402 → 53,684 |
| device | 1,397 → 1,425 | 3.681 → 3.683 | 6,320 → 5,805 | 1.001 → 1.179 | 72,036 → 74,242 | 54,694 → 54,182 |

off 的 HTTP 吞吐中位数下降约 13.6%，device 的 WS 交换吞吐中位数下降约 8.1%。off HTTP 起点四次在 1,083–1,459 请求/秒之间，当前版本在 1,057–1,293 之间。对应 p95 的区间为 3.71–7.33 ms 和 4.26–7.02 ms。这组短载不足以确定下降原因。两版、两种模式、全部运行都保持四条物理 WS 连接，关闭后为零，goroutine 在连接前、活跃和关闭后分别为 45、89、45。关闭后 HeapAlloc 的中位数，off 为 9,146,980 → 9,049,040 字节，device 为 9,204,356 → 9,162,896 字节。

Darwin arm64 的微基准使用同一文件凭据夹具，每组 3 次、每次 1,000 次操作。两版的 WS 准备分别为 off 104、device 125 次分配，复用分别为 162、186 次分配，每组重拨均为零。性能配对只覆盖 off、device。

另用相同服务二进制进行两对较长负载测试。每版每模式 2,048 次 HTTP 请求、16,384 次双轮 WS 工具交换。请求内容、并发度和 HTTP 的五个采样节点均相同。76 对额外报文无未解释差异，HTTP 错误为零，所有 WS 运行均为四条连接，关闭后归零。

| 模式 | HTTP 请求/秒，起点 → 当前 | HTTP p95（ms） | WS 交换/秒 | WS p95（ms） |
|---|---:|---:|---:|---:|
| off | 1,267 → 1,148 | 4.006 → 5.037 | 6,376 → 6,448 | 1.002 → 0.963 |
| device | 1,191 → 1,226 | 4.526 → 4.241 | 5,769 → 6,183 | 1.110 → 1.023 |

较长负载下，off HTTP 吞吐再次下降，约为 9.4%。其 p95 起点区间为 3.95–4.06 ms，当前区间为 4.17–5.90 ms。单独的 resolver 已提速，端到端下降的原因仍未定位。device WS 的短载下降在较长测试中未复现。

## 质量检查与环境边界

最终全仓测试以 `-p 2 -count=1 -timeout=4m` 执行，110 个包通过，28 个包无测试。六个相关包的定向 race 通过，覆盖完整源标识、管理器删除、WS 注册和续传检查。JSON payload fuzz 使用两个 worker，10 秒配置，执行 113,749 次。原地字节写审查清单删除了已移除函数中六处旧记录，逐项审查断言继续生效。构建了本机服务和 Linux 测试服务。受影响包 vet 通过。

全仓 vet 在起点和当前版本均报告 `internal/pluginhost/host_test.go:1684` 复制 `sync.Once`、`internal/translator/interactions/claude/interactions_claude_response.go:237` 不可达代码。中间全仓运行还遇到 AIStudio 调度超时、Antigravity credits 恢复和 Home heartbeat 超时。三项均在本次起点副本单独复现，最终全仓运行通过。相关业务模块未作修补。

实际部署使用合成凭据、回环 TLS 和本地接收端。真实 OAuth 与外部上游、远程 Home、Git/对象存储/Postgres 和生产长时间负载未实测。直接读取 SQL 行不会建立文件来源。watcher 从对应本地文件读取后可以建立。直接把 SDK 读取的文件对象交给执行器时，调用方需要自行管理撤销。该对象只在进入 Manager 后才关联注册撤销信号。Gemini、Antigravity、Kimi 等有四模式适用性排除及全仓回归。本轮逐报文实测的厂商见混合实例记录。

## 复现

从当前仓库根目录运行。服务脚本需要本地已有的 `alpine:3.21` 镜像。每次使用新的输出目录。

```sh
out=$(mktemp -d)
svc=docs/codex-device-audit/service
for phase in matrix scope isolation callers; do
  sh "$svc/run.sh" "$PWD" "$out/$phase" "$phase"
done
CPA_AUDIT_WS_MODES=off,device CPA_AUDIT_WS_HEAP=1 \
  sh "$svc/run.sh" "$PWD" "$out/wsload" wsload
sh docs/codex-device-audit/reference/run.sh \
  /Users/ceng/Downloads/sub2api-0.2.26/backend "$out/matrix/wire.jsonl" "$out/reference"
go test -mod=readonly -p 2 -count=1 -timeout=4m ./...
go test -race -mod=readonly -count=1 \
  -run 'TestCodex(DeviceFingerprintModesAndScope|FileCredential|FingerprintCredentialScope|FingerprintMalformedCredentialMode|FingerprintIneligibleWire|FingerprintSourceIDBoundaries|RetiredFile|WebsocketModeSwitch|ReplayOwnerUses|OAuthReplayBelongs)' \
  ./sdk/cliproxy/auth ./sdk/auth ./internal/runtime/executor/helps ./internal/runtime/executor
go test -race -mod=readonly -count=1 \
  -run 'TestCodexDeviceFingerprint(WatcherDeleteDuringRegistration|WebsocketLiveAuthCheck|WebsocketContinuationKeepsRegisteredMember)$' \
  ./sdk/cliproxy ./sdk/api/handlers/openai
go test -mod=readonly ./internal/runtime/executor/helps -run '^$' \
  -fuzz '^FuzzCodexDeviceFingerprintPayload$' -parallel 2 -fuzztime=10s
go test -mod=readonly ./internal/runtime/executor -run '^$' \
  -bench '^BenchmarkCodexDeviceFingerprintWebsocket(Preparation|Reuse)$' \
  -benchmem -cpu 2 -benchtime=1000x -count=3
go test -mod=readonly ./internal/runtime/executor/helps -run '^$' \
  -bench '^BenchmarkCodexDeviceFingerprintResolve$/^Off$' \
  -cpu 2 -count=5 -benchtime=200ms
go build -mod=readonly -o "$out/server" ./cmd/server
```

跨版本报文比对需要用同一份探针在保留的起点源码上运行 `matrix`，再运行 `python3 docs/codex-device-audit/service/compare.py <起点 wire.jsonl> <当前 wire.jsonl>`。完整检查入口见 [服务探针说明](service/README.md) 和 [商业检查脚本](commercial/verify.sh)。

本次证据归档包含两版捕获的合成请求、逐轮延迟与资源采样、配对脚本、回归结果和参考项目采样。在新目录中解开归档，把开工源码副本放在同目录的 `baseline/` 下，可复用配对脚本。短载脚本使用 `paired-off-fast` 作为固定输出名，重跑前可先移走解包得到的同名历史结果。较长负载脚本接受新的输出目录作为第二个参数。[本轮原始证据与配对脚本](file-scope-evidence.tar.gz)
