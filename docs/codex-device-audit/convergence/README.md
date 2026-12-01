# Codex session 与 full 本地验收

本轮在干净的 `371ad7f58ba59c9636e6ad46e8a611ad07c340ac` 上开始。以工作树文件内容固定基线，在隔离服务收到原始失败后实施修改。起点清单、候选清单、参考源码和构建参数见[构建记录](checks/source-and-build.json)。完整逐轮证据见[Responses 主矩阵](matrix/README.md)、[连接与调用方实验](service/README.md)、[主体与指令实验](identity/README.md)和[WebSocket 实验](ws/README.md)。

## 接收端结果

| 实验 | 固定起点 | 候选 |
|---|---|---|
| 头、正文平级与两个 turn 故意使用不同 session | M1 的 session/full 各有 20 个对外 S，两侧 turn.session_id 各 0/50 相等，full 的 turn.thread_id 为 0/50 | 三成员每种模式各 150 个双 turn 样本。session 与 full 的 session_id、thread_id 各 150/150 相等。管理员单侧改写单列。 |
| 上游 WS 同步或流式执行，首帧后用接收端签发的 response ID 再发一条输入 | 两种执行器均发出两帧，身份字段的首轮一致性、续传根与 full 等式断言失败 | 两种执行器使用同一逻辑语义。已验证续传沿用原根，新业务帧沿用自己的 turn。未写首帧的 101、丢连接与独立新调用分别测试。 |
| 接收端拒绝 zstd 后改发明文 | 显式请求 ID 与正文在两次发送间相同，头内 session 与正文内不同，turn ID 和时间缺失 | 415 后重发相同定稿正文及身份头，两个 turn、开始时间及显式请求 ID 一致。原精确大整数与最终 filter 均保留。 |
| 第一个凭据 503，同轮改选另一个凭据 | 入站 turn 被 after-auth 拦截器的替换正文覆盖 | 同显式 installation 的两个账号得到不同 S/T，同轮保留入站 turn 和生成时间。切到 off 时按该次正常报文发送。 |
| 同 key、相同会话头的 session instructions | 首次写入的指令可出现在另一个执行/凭据的开发者消息中。仅增加执行归属时，同头不同正文根仍会命中同一基线。 | 指令按调用方、原始根、凭据登记、执行及父子上下文隔离。已有 WS 续传还验证 socket 与 response。 |
| 实际经公共入口转入其他提供方 | 使用该提供方自己的翻译、缓存和凭据 | 两版本逐轮比较正常报文、响应及不合格凭据错误。直接 SDK、JSON key 与纯运行时来源另有定向测试。 |
| 明确个人套餐的普通文件 OAuth | 中间候选从文件读取 plus 时用账号派生 S，仅从同一授权的 bearer 读到 plus 时用成员派生 S | 在 HTTP 接收端以六种授权形状各运行四模式。能证明是同一个人账号的文件得到相同 S，授权声明冲突或成员撤销后仅剩旧声明时沿用既有会话行为。[主体实验](identity/README.md) |
| 同一路径原子替换，随后在 watcher 去抖窗口内删除 | 定向重放文件系统事件序列，Codex 与 Claude 都丢失已登记替换文件的 delete 更新 | 保留对已知文件的实际存在性检查，两个提供方的回归及 race 均通过。最终容器使用 Linux tmpfs 和 macOS bind mount 分别实收删除、禁用后拒绝发送。[撤销实验](matrix/README.md) |

三位合成成员各自经历四模式、20 段对话、每段 5 轮。每轮验证选中凭据和真实助手回执，并将回执用于下一轮。CPA 与 sub2api 各 1,200 轮。CPA 每成员的安装四处出现次数与不同值数分别为 100/1、100/1、50/1、50/1。session 得到 1 个 S、20 个 T、20 个 W。full 得到同一个 S、1 个 T、1 个 W。两种模式都保留每成员 100 个独立显式请求 ID。每个 T 的值、每个 W 的后缀、两模式的同主体 S、自定义缓存键和工具引用均逐轮核对。

17:25 的历史实验用于寻找输入形状。后来的 file-scope 报告用于定位文件登记和撤销边界。本轮的红绿结果使用上述固定起点、合成工作区和本地接收端。

## 修改和兼容边界

- `internal/runtime/executor/helps/codex_device_fingerprint*.go` 复用执行器凭据资格和安装解析。公开 S 使用可证明的主体，T 使用调用方与入站根或 full 的 S。稳定握手摘要保存最终发出的字段。turn ID 和开始时间只在握手与第一帧之间参与比较。
- `sdk/cliproxy/session/codex_turn.go`、conductor 和公共入口保留原始帧及同一调用的轮次。Codex HTTP、compact、同步 WS、流式 WS 和 duplex 使用选凭据后的结果。HTTP 压缩回退沿用定稿数据。凭据或模型头规则使用各自原有的管理员优先级。
- reasoning replay 使用既有调用方、凭据与执行归属。控制帧验证当前连接、已认证调用方和已观察到的 response。session instructions 在 session/full 使用带归属的内部存储键。旧基线缺少归属材料，升级后首次 reuse 遇到缺失响应时需用完整指令 start。
- 两个文件的安装 UUID 可以相同。成员不足或凭据身份声明冲突时保留安装能力，并记录限频的原因。无认证作用域的 SDK 调用、无原始标识也无续接证据的匿名请求，只承诺本次逻辑调用内的根。更换下游接入凭据可能改变 session 模式的 T。
- 管理 API 继续公布四个可保存值。凭据级非空覆盖优先于全局。管理权限、条件写 ETag、历史无效值、默认 off、已存在的缓存/会话关联按各自入口验收。[配置与载体说明](../../codex-device-fingerprint.md)

## 等负载性能

本机回环 HTTP 的三次试验均在普通路径用一条连接完成 200 次发送，在强制 415 路径用一条连接完成 400 次发送。WS 各模式每次均为一次握手、251 帧。与起点比较，session 普通 HTTP 每轮分配从 343 增到 373 次，full 从 350 增到 370 次；相应 bytes/op 从 154,079 降至 145,303、从 154,904 降至 145,021。WS 分配从 186 增到 258、256 次。主机上同时有其他编译和系统进程。每模式的三次试验、p50/p95/p99 和连接数见 [HTTP 与压缩回退](checks/http-performance.md)及 [WS 复用](ws/README.md)。

## 参考调用链

CPA 8.1.4 的 `cacheHelperDoc` 先处理显式缓存键及 ProviderSessionUUID。普通 HTTP 转发显式 X-Client-Request-Id，SIWC 和 WS 各自有根据现有 session/cache 预填的路径。本轮保留这些协议阶段。参考项目 sub2api 的普通 Responses 同一尝试共享已准备的标识，重选账号时清除旧值；其 compact 跳过这一阶段。公开 WSv2 与普通 HTTP 走不同入口，公开 HTTP 即使选择启用 WS 的账号仍由客户端传输决策限制为 HTTP。各路径的源码说明与实收范围见[协议入口对照](matrix/README.md)。

## 重跑与停止

在 CPA 根目录执行。Go 测试会使用合成凭据和临时服务。

```sh
go test -mod=readonly -count=1 ./internal/runtime/executor/... ./sdk/cliproxy/auth ./sdk/api/handlers/openai -run 'Codex(Session|Converged|Websocket|PublicWebsocket)|NonCodexTurnInterception'
go test -mod=readonly -race -count=1 ./internal/runtime/executor/... ./sdk/cliproxy/auth -run 'CodexSession|CodexConverged|NonCodexTurnInterception'
go test -mod=readonly ./internal/runtime/executor/helps -run '^$' -fuzz '^FuzzCodexDeviceFingerprintPayload$' -fuzztime=30s -parallel=3
out=$(mktemp -d)
GOFLAGS=-p=3 GOPROXY=off sh docs/codex-device-audit/commercial/verify.sh "$out/commercial"
```

主矩阵重建、部署和指定实验的停止命令在[矩阵脚本说明](matrix/README.md)。服务探针各自使用 `docker run --rm --network none`，退出即释放容器。CPA Linux arm64 矩阵二进制 SHA-256 为 `176b8dc896366f07f9b073c38c73e82e97c64da86c713721df2a277a33ef6e26`。scope、isolation、callers 使用未剥离符号的构建参数，服务器 SHA-256 为 `78673392fb0afd1379bb553f8c0a6376af840cf79c4ab895e4c50b2a2c244e13`。公开证据使用凭据标签或摘要。真实上游的缓存命中、计费和网络时延未测量。
