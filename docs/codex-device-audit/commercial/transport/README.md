# WebSocket 撤回、记录隔离与最终握手开销

本轮 B 是开始商业化审查时冻结的工作区，C 是本轮候选。回归测试通过真实 Codex Execute 和 ExecuteStream 访问 IPv4 回环接收端。配置为 device、inject=false、模型 gpt-5.4，凭证和安装 ID 均为合成值。18 个叶子用例在 B 全部失败，在 C 全部通过，两端均无跳过。双方生产源码、同一份测试夹具的 SHA-256 和 B 的逐例观测已归档。[逐例结果](regressions.json)

| 复现条件 | B 的接收端或调用者观测 | C 的观测 |
|---|---|---|
| 收到 WS 请求，暂缓 101，关闭执行会话或移除其凭证，再返回 101。两种入口各测一次 | 4 次各发出一个 create，调用正常结束 | 上游业务帧均为 0，调用返回已有的 replay-required，旧会话没有 socket |
| 在 101 前取消请求 context，分别使用保留会话和无会话 ID 的请求，两种入口各测一次 | 4 次均已发出帧，调用报取消。两个保留会话仍持有 socket | 两种入口和会话方式都返回 context.Canceled，业务帧均为 0 |
| 移除凭证后释放迟到的 HTTP 426，两种入口各测一次 | 普通回退分别向 HTTP 接收端发送一笔相同请求 | HTTP 请求均为 0，返回 replay-required |
| 直连上游、HTTP CONNECT 代理、SOCKS5 代理分别接收真实协议前导，再停止响应 | 三个 peer 都等满 2 秒看门狗，仍无 EOF | 关闭凭证后均收到 TCP EOF。调用返回 replay-required，peer 没有提供 101 或代理成功应答 |
| 执行生命周期 Bind 在取得物理连接后取消 context，分别使用冷连接与已完成过一轮的连接，两种入口各测一次 | 取消的 turn 仍各发一帧，其中一次流式调用正常结束 | 四个 turn 均返回 context.Canceled，各自新增帧数为 0 |
| record.json 和末尾多一个空格的独立记录各有活动 socket，关闭前者后在后者续接 | 邻记录丢失连接，返回 426 | 后者仍使用原连接，接收端共 2 次握手 |

## 调用链、关闭顺序与回退

* `codex_websockets_session.go` 的 `ensureUpstreamConnWithSIWC` 在设备模式冷拨号期间登记精确 auth.ID，持有 `connMu` 再检查撤回状态并发布物理连接。按记录关闭从 store 短锁取得快照，逐会话匹配并按对象指针摘除。网络关闭和生命周期回调在锁外。已有物理连接按实际握手的 device 模式匹配记录。off 的既有 trim 语义继续适用。
* `codex_websockets_connection.go` 在 device 冷拨号期间给原始连接安装取消回调。HTTP CONNECT 和升级响应读可由实际关闭 socket 中断，SOCKS5 使用支持 context 的拨号方法。握手函数返回前停止回调，已正常交付的 socket 可以跨请求使用。Gorilla 的原有握手上限为 30 秒。
* `codex_websockets_execute.go` 和 `codex_websockets_stream.go` 的首次发送与单次写重试都经过 `writeCodexWebsocketCreate`。设备请求取得写锁后检查取消及会话是否已撤回，此后才生成指令链 receipt、标记已尝试发送并开始物理写入。写入已经开始时，可能送达的帧沿用原有的中断、部分写入和回放契约。尚未写入的取消保留原 socket 的父响应证明。无执行会话 ID 的公开入口创建临时会话，context 取消同样生效。这些临时会话由请求与其执行生命周期管理，凭证级关闭扫描的对象是已在执行会话 store 登记的连接或在途拨号。
* `helps/codex_device_fingerprint_connection.go` 只读最终认证头，用户规则之后提取 `handshakeAuth`。固定顺序处理 Authorization 与 ChatGPT-Account-ID，各自内部按实际大小写 key 的发送顺序与值切片顺序计算。每个值写入一个类别字节和一个 32 字节摘要，区分账户头、原始 Authorization、选中不透明令牌、JWT 主体。没有点号的令牌跳过 JWT 解码。可解析 JWT 继续依据现有 issuer/sub/account/member 语义识别更新。摘要只用于进程内物理握手，没有磁盘或配置迁移。
* 每个保留会话的公开请求由 `reqMu` 串行化。每个进行中的 device 冷拨号持有一条临时登记，结束即删除，最后一条删除后释放 map。复用连接不会创建该登记或取消回调。按凭证关闭扫描的临时快照占用 O(当时会话数)，这个扫描不持有全局锁等待代理、101 或 socket 关闭。普通配置回退按全局/凭证模式和 active duplex 的既有边界执行。[第一轮连接及控制帧契约](../../transport/README.md)

`codex_device_fingerprint_pending_test.go` 承载上表回归，`codex_websockets_connection_test.go` 的压缩握手用例显式选择原 off 拨号行为。先前已有的握手头大小写、多值顺序、同主体 JWT 更新、不同成员、账户/认证头覆盖与竞争拨号仍作为兼容回归。

## 握手微基准

macOS 27.2.1 / arm64，Apple M6，12 逻辑 CPU，Go 1.27.1，GOMAXPROCS=2，单调用者顺序运行。每例每版 25,000 次，五对相邻采样，先运行 B/C 的顺序交替。输入只含最终认证头，选中的不透明 bearer 为 25 字节、JWT 为 258 字节，混合例有 3 个 Authorization 值和 2 个账号头值。每轮提取相同输入的握手身份并与已绑定身份检查兼容；不含实际握手 I/O。表中耗时是中位数，括号为最小与最大值。[基线原始样本](handshake-before.txt) · [候选原始样本](handshake-after.txt)

| 输入 | B ns/op | C ns/op | B/op，B → C | allocs/op，B → C |
|---|---:|---:|---:|---:|
| off | 25.70（25.41–27.26） | 25.27（24.09–25.85） | 0 → 0 | 0 → 0 |
| 选中不透明 bearer | 724.2（701.8–737.1） | 215.8（209.9–220.1） | 696 → 0 | 11 → 0 |
| 用户覆盖为其他不透明 bearer | 794.7（758.6–815.2） | 254.7（251.6–264.4） | 704 → 0 | 10 → 0 |
| 选中 JWT | 1,004（997.5–1,046） | 568.2（555.8–675.6） | 1,048 → 496 | 12 → 5 |
| 大小写变体、JWT 和不透明值混合 | 2,020（1,961–2,051） | 704.2（689.5–732.7） | 2,552 → 496 | 26 → 5 |

## 复现

从仓库根目录按上级文档创建临时 B 源码目录并应用冻结生产补丁。将当前 checkout 的三份测试从 C 复制至该临时 B。两版执行相同断言、夹具和基准。B 的四个回归测试按表中预期返回失败。商用服务压力、完整验收、race 与 vet 由上级记录汇总。[基线重建与总验收](../README.md)

```sh
candidate=$(pwd)
baseline="$work_dir/B"
for fixture in internal/runtime/executor/codex_device_fingerprint_pending_test.go \
  internal/runtime/executor/helps/codex_device_fingerprint_bench_test.go \
  internal/runtime/executor/helps/codex_device_fingerprint_handshake_bench_test.go
do
  cp "$candidate/$fixture" "$baseline/$fixture"
done
cases='^TestCodexDeviceFingerprint(WithdrawnHandshake|CloseOnlyExactRecord|WithdrawalAbortsHandshakeIO|CancelledBeforeCreate)$'
bench='^BenchmarkCodexDeviceFingerprintFinalAuth$'
for tree in "$baseline" "$candidate"
do
  (cd "$tree" && go test -mod=readonly ./internal/runtime/executor -list "$cases")
  (cd "$tree" && go test -mod=readonly ./internal/runtime/executor -run "$cases" -count=1 -timeout=65s -json)
done
(cd "$baseline" && go test -mod=readonly -c -o "$work_dir/before.test" ./internal/runtime/executor/helps)
(cd "$candidate" && go test -mod=readonly -c -o "$work_dir/after.test" ./internal/runtime/executor/helps)
for binary in before after
do
  "$work_dir/$binary.test" -test.list "$bench"
done
for order in 'before after' 'after before' 'before after' 'after before' 'before after'
do
  for binary in $order
  do
    GOMAXPROCS=2 "$work_dir/$binary.test" -test.run '^$' -test.bench "$bench" -test.benchmem -test.benchtime=25000x -test.count=1
  done
done
```

以上循环使用 POSIX sh 或 Bash。测试服务只监听随机回环端口并在测试结束关闭，正常及失败路径均会释放测试连接。基准不启动网络服务。

## 最终候选复用同一 WS 的完整往返

沿用 `BenchmarkCodexDeviceFingerprintWebsocketReuse` 的 118 字节请求、合成 OAuth、gpt-5.4 和同一逻辑会话。一个客户端顺序调用真实 `Execute`，上游每读到一帧即回 `response.completed`。每份 300x 样本计时前先完成一次预热请求。断言要求共 1 次物理握手、301 个业务帧，且所有同步调用均成功。两版、三种配置、每种五份样本全部满足这三个条件，均为 0 次额外握手。[B 原始样本](ws-reuse-before.txt) · [C 原始样本](ws-reuse-after.txt)

同主机和 Go 版本，GOMAXPROCS=2，串行采五对，B/C 交替先后。下表数值为中位数，括号为耗时范围。

| 模式 | B ns/op | C ns/op | B/op，B → C | allocs/op，B → C |
|---|---:|---:|---:|---:|
| off | 53,042（52,420–76,715） | 52,966（51,716–55,588） | 247,064 → 247,068 | 164 → 164 |
| device，inject=false | 54,773（54,208–62,758） | 56,095（54,201–76,079） | 249,943 → 249,207 | 209 → 198 |
| device，inject=true | 56,490（55,918–57,032） | 55,021（54,167–55,539） | 251,340 → 250,616 | 221 → 210 |

两种 device 配置每次完整往返都少 11 次分配。inject=false 的耗时中位数高 1.32 µs，五对中有升有降，C 最慢样本为 76.08 µs；inject=true 的五对均缩短。本基准包括回环收发、响应翻译和已有读通道。上游返回固定测试 ID，多轮引用正确性的验收见单独的实际服务回放。[服务回放](../../service/README.md)

按前文重建 B，使用相同夹具和选择器，在 POSIX sh 或 Bash 中复现。原始样本头部包含两版测试二进制及夹具的 SHA-256。

```sh
ws_fixture=internal/runtime/executor/codex_device_fingerprint_websocket_bench_test.go
cp "$candidate/$ws_fixture" "$baseline/$ws_fixture"
ws_bench='^BenchmarkCodexDeviceFingerprintWebsocketReuse$'
(cd "$baseline" && GOMAXPROCS=2 go test -mod=readonly -c -o "$work_dir/ws-before.test" ./internal/runtime/executor)
(cd "$candidate" && GOMAXPROCS=2 go test -mod=readonly -c -o "$work_dir/ws-after.test" ./internal/runtime/executor)
for binary in before after
do
  GOMAXPROCS=2 "$work_dir/ws-$binary.test" -test.list "$ws_bench"
done
for order in 'before after' 'after before' 'before after' 'after before' 'before after'
do
  for binary in $order
  do
    GOMAXPROCS=2 "$work_dir/ws-$binary.test" -test.run '^$' -test.bench "$ws_bench" -test.benchtime=300x -test.benchmem -test.count=1
  done
done
```
