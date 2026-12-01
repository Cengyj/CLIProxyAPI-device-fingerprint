# 服务接收端复核

基线取自干净工作树 `371ad7f58ba59c9636e6ad46e8a611ad07c340ac`。基线服务器 SHA-256 为 `37631aae8b53f909774f6a06f31093482237e4ee01e7b6befd4cde67bfe5b45b`，包含普通 OAuth 套餐及 watcher 事件修复的最终服务器为 `78673392fb0afd1379bb553f8c0a6376af840cf79c4ab895e4c50b2a2c244e13`。两者使用 `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -buildvcs=false -mod=readonly ./cmd/server` 构建。scope 探针为 `8a10a84290f0b710c00d55ab303ce4c554c402c9dbf8e7c1b7bec2030527fb99`，callers 与 isolation 探针为 `1795503558b33a39fbee206bc366428759a54759230f09eb5e0b74f96682f91c`。

每份源码分别运行 `docs/codex-device-audit/service/run.sh` 的 `scope`、`isolation`、`callers`。探针在 Docker 的独立 network-none 容器内启动服务与本地 TLS 接收端，使用合成文件凭据、两把实验接入 key 和容器内的回环域名映射。每个 selector 的 `build.sha256` 记录服务器、探针、镜像摘要和 Go 版本。探针完成后停止服务并移除容器。证据目录内的身份头已替换为标签或摘要。

|探针|每个版本实收|判定依据|
|---|---:|---|
|多上游账户与成员并发|1,360|五份凭据交错，按两轮上游签发的 parent 与 call 匹配助手回执，下一轮原工具输出归到原连接，包含文件覆盖与 off 回滚。|
|两调用方热重载|24|同一原始会话各自使用两个执行实例，off、device、回滚各产生八次发送。|
|碰撞的 call_id 与活动响应|48|四模式各四个物理执行，所有调用的 call_id 字面相同，各连接接收自己的工具参数及终止回执。探针向另一执行引用活动响应时收到 error，接收端仅观察到四个所属响应的 interrupt。|
|非适格路径|20|Codex API key、Claude API key、Claude 文件 OAuth、OpenAI-compatible 各在 off、device、session、full、off 下请求一次。两版本逐轮核对完整上游报文和下游返回，以单独验证的 Claude 随机请求 ID、翻译时间与独立容器的临时源端口归一。每轮自定义缓存键、目标路由和上游选中凭据均由探针检测。|
|上传、成员替换、禁用、恢复、删除|五阶段|相应业务响应为 200、200、400、200、400，禁用和删除后接收端收到零次业务发送。探针检测旧 WS、登记状态、未选凭据内容及修改时间。|

`summary.json` 按物理连接保存各模式的会话和线程实值。针对 session/full 的四个执行，caller-1、caller-2 使用第一把 key，caller-3、caller-4 使用第二把。检查两轮的平级正文、头、嵌套 turn 中的 S/T/W，以及四条终态与所属 response。session 中同一 key 两条连接的 T 相等，跨 key 的 T 不同。full 中 S 与 T 相等，且各自等于 session 模式的 S。

`parallel-timeouts/` 保存了中间候选（服务器 `c0421693453499d325058baaee16d9277d0854fe9e9f9223334b71921e199165`）三个探针与全仓构建、矩阵同时执行时的首次超时。此次 scope 和 callers 未在期限内完成模型注册，isolation 未在客户端等待时限内收到 HTTP 头。串行重跑时的 lifecycle 注册超时保存在 `serial-timeouts/scope.log`。中间候选随后串行通过全部三项，当时 20 对请求和响应的归一化原始记录逐字段相等。

最终服务器独立重建并串行通过全部三项。20 对请求和响应与已归档基线复核，其中认证字段使用相同的别名或 SHA-256 摘要，其余字段逐值核对。压缩后的两版本接收端文件、构建摘要及全部计数可在[本仓摘要](summary.json)或[本机持久验收目录](/Users/ceng/Downloads/CPA-session-full-20261130.Miyb4f/verification/service-final-receipts/summary.json)中复查。普通 OAuth 与 SIWC 的选中套餐、一次 HTTP 调用里的真实安装/session 值见[主体定向记录](../identity/README.md)。

在仓库根目录运行下列命令，两份源码各执行一次，再比较接收端文件。每个输出参数必须指向一个新的目录。

```sh
for probe in scope isolation callers; do
    docs/codex-device-audit/service/run.sh "$CPA_SOURCE" "$OUTPUT_DIR/$probe" "$probe"
done
python3 docs/codex-device-audit/convergence/service/verify.py "$BASELINE_OUTPUT" "$CANDIDATE_OUTPUT" "$SUMMARY_OUTPUT"
```
