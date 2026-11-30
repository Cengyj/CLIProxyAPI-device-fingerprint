# WebSocket 握手与写入时的设备身份

本轮 B 为第二轮交付后冻结的源码，C 为本轮候选。Go 1.27.1、macOS 27.2.1 arm64、Apple M6。用同步或流式 Codex executor 访问回环 WS 接收端，使用合成 OAuth、gpt-5.4 和 device/inject=false。所有先后关系以通道、真实上游终止事件或现有串行写入口测试钩子建立。两次测试使用同一份夹具。[新增回归](../../../internal/runtime/executor/codex_device_fingerprint_write_commit_test.go)

| 独立复现 | B | C |
|---|---|---|
| 冷连接 101 已成功，生命周期 Bind 取消了带最终安装值 B 的首个业务请求。再提交最终安装值 A 的完整请求，分别走 Execute、ExecuteStream | 被取消的帧未发送，但原 socket 已绑定 B。两种入口的第二次请求都新建连接，共两次握手 | 两种入口均只有一次握手。原 socket 上第一个真正发送的帧带最终值 A |
| 已有无安装字段的连接和父响应 r0。等待发送携带 B 的续接时取消，再用 A 和原父响应续接 | 两种入口都先写入本地绑定，合法续接误报 426 | 两次试验均保留同一 socket 和父引用，接收端仅收到已确认的原请求及携带 A 的续接 |
| 已开启 duplex，完成第一轮后发 append 或 steer。实际取得写锁时，模拟调度器撤回已选记录 | 两个试验的上游都多收到 1 帧，调用随后才报告凭证禁用 | 两个上游都只收到初始请求，撤回后的业务帧为 0 |
| interrupt 获得写锁时取消调用，或由上游发出所指响应的真实 completed 并等待本地读循环确认 | 两种情况下各发送 1 个过期 interrupt，并把该帧的安装值记入连接 | 取消返回 context.Canceled，终止已到达时返回已处理。两个上游均收到 0 个 interrupt，同一物理 socket 可继续使用，均未记录未发送的值 |

八个叶子用例在 B 全部失败，在 C 全部通过。另对新引入的 live auth 回调补了两条确定性回归。中间候选在回调内取消请求但仍返回启用时，同步及流式入口各错误发送一帧。最终 C 在回调返回后再检查 context，两个入口都仅收到后续健康请求的一帧，且仍只用原握手。回环接收端统计业务帧，interrupt 接收端在同一 TCP 连接上另收一条屏障消息，确认此前的控制帧数量。

## 生产修改

* `codex_websockets_session.go` 在 101 成功时保存已发送的认证和设备头。连接上的一个布尔量记录是否仍等待第一个业务帧。冷连接和复用连接均在串行写入前比对同一物理指针、注册记录和最终身份。连接解绑时这些状态随快照一起清除。代码沿用现有每会话锁和读循环。[物理连接状态](../../../internal/runtime/executor/codex_websockets_session.go)
* `helps/codex_device_fingerprint_connection.go` 分别处理已成功握手与尚未发送的 body。只有新握手且候选确有 body 身份时才额外提取已发送的头值，复用原来的认证摘要。用户规则可以有意在首帧设置与安装头不同的值，首帧一旦开始写入，后续请求按原有兼容约束比较已知值。[只读身份](../../../internal/runtime/executor/helps/codex_device_fingerprint_connection.go)
* `codex_websockets_connection.go` 统一设备帧的写入入口。在现有 writer 锁内检查 context、实时凭证状态，再提交当前帧的身份及其必要记录，最后写入。这一区分也传递给 interrupt 的错误收尾。尚未写入的拒绝可保留 socket，已开始的写失败继续按可能的部分写入处理。实时查询期间仅持有当前 socket 的串行写锁，未持有 store、connMu、activeMu 或 duplex 元数据锁。当前服务的查询只读 Manager。RemoveIf 释放 Manager 锁与 mutation gate 之后才回调关闭执行会话，关闭路径无需取得写锁。[公共写入口](../../../internal/runtime/executor/codex_websockets_connection.go)
* `codex_websockets_execute.go` 和 `codex_websockets_stream.go` 的首次请求与既有单次重试都在实际写入前提交 body 绑定和 session-instructions receipt。`codex_websockets_duplex.go` 的 follow-up create/append/steer 在同一阶段提交其待确认记录。`codex_websockets_executor.go` 的 interrupt 在获得写锁后重新读取该物理连接的响应终态。[Execute](../../../internal/runtime/executor/codex_websockets_execute.go) · [ExecuteStream](../../../internal/runtime/executor/codex_websockets_stream.go) · [duplex](../../../internal/runtime/executor/codex_websockets_duplex.go) · [interrupt](../../../internal/runtime/executor/codex_websockets_executor.go)

初版候选对首个 body 也应用了已发送过业务帧的冲突规则。已有的 header 切换、Home 自定义头，以及 5 种非对象 metadata、两种 WS 入口的最终覆盖，共 14 个叶子因此误报 426。最终实现将成功 101 与首个业务帧分开记录，这 14 个回归全部恢复。

## 本地验证与复现

涵盖所有匹配的 device 用例、duplex、interrupt、已开始写入后的连接丢失及 Codex/XAI 压缩冒烟。helps 包 53 顶层、336 子项，executor 包 126 顶层、961 子项，全部通过。另选 15 个顶层做三次 race 运行，累计 45 个顶层、132 个子项全部通过，无跳过或竞态告警。off 模式验证了脱离连接后的既有行为，XAI 继续使用原有写路径。对守门检查已通过后与网络写并发发生的撤回，已有帧仍可能部分送达。通过现有连接失效和下游恢复契约处理。此处没有修改终态 ID 记录策略、重试上限或凭证状态。

将上级目录基线补丁还原至临时 B，并用同一新增夹具在 B/C 重放。B 预期退出 1，八个叶子均有具体接收端观测。两个版本回归选择器、最终专项与三重复 race 命令如下。运行以下命令前将 `baseline` 指向临时 B，将 `candidate` 指向当前项目。

```sh
fixture=internal/runtime/executor/codex_device_fingerprint_write_commit_test.go
cp "$candidate/$fixture" "$baseline/$fixture"
cases='^TestCodexDeviceFingerprint(UnsentCreateDoesNotBind|WithdrawnControlAtWriter)$'
for tree in "$baseline" "$candidate"
do
  (cd "$tree" && go test -mod=readonly ./internal/runtime/executor -list "$cases")
  (cd "$tree" && go test -mod=readonly ./internal/runtime/executor -run "$cases" -count=1 -timeout=45s -json)
done
cd "$candidate"
go test -mod=readonly ./internal/runtime/executor -run '^TestCodexDeviceFingerprintCancelledDuringWriteAuthCheck$' -count=1 -json
go test -mod=readonly ./internal/runtime/executor/helps ./internal/runtime/executor -run 'CodexDeviceFingerprint|InterruptExecutionSession|CodexDuplex|CodexWebsocketWriteLoss|WebsocketCompressionRoundTrip' -count=1 -timeout=180s -json
race_cases='^(TestCodexDeviceFingerprint(CancelledDuringWriteAuthCheck|UnsentCreateDoesNotBind|WithdrawnControlAtWriter|WebsocketDisabledTransportLoss|WebsocketDisabledSteerDetachParity|AcceptanceWebsocketConcurrentInterruptClose|AcceptanceWebsocketCompetingDial|AcceptanceDuplexControlSequence|CancelledBeforeCreate|WithdrawnHandshake|WebsocketInterruptWriteFailureClearsSnapshot|AcceptanceWebsocketHeaderTransitions)|TestInterruptExecutionSession(CompletesDuringAuthCheck|AfterTerminal)|TestWebsocketCompressionRoundTrip)$'
go test -race -mod=readonly ./internal/runtime/executor -run "$race_cases" -count=3 -timeout=140s -json
```

本轮原始 `go test -json` 的 SHA-256 分别为 B 新回归 `393aa5ad5129a3106c84f32383394b807ebb34aee7f3059013ad1b694284cca8`，C 全专项 `1cafed50c2bd541d9a7652bcdc164de3ded4a28bd23a5b2570692582486ed22c`，C 三重复 race `333f8424d1825444665ba683978d2c1d255308532aaeb6be618f181210bf8d41`。这些哈希指向本次含时间戳的原始输出。复现应比对测试选择、终态及接收端结果。

## 完整请求在同一物理连接上的往返

B/C 分别运行既有 `BenchmarkCodexDeviceFingerprintWebsocketReuse`。一条合成 OAuth 记录，一个同步客户端，118 字节请求、同一会话和模型，回环 peer 对每个业务帧返回 `response.completed`。每个样本先成功预热一次，再计时 300 次完整 Execute。基准同时断言 301 个入站业务帧、1 次实际握手，所有请求成功收到完成事件。off/device/注入共 30 个计时样本，均只有首次握手、0 重拨。五对 B/C 交替先后，GOMAXPROCS=2。单位为 ns/op，括号是五次的最小与最大值。[原始测量与构建指纹](ws-reuse.txt)

| 模式 | B 中位耗时 | C 中位耗时 | B/op，B → C | allocs/op，B → C |
|---|---:|---:|---:|---:|
| off | 55,900（50,432–99,203） | 65,543（52,897–89,327） | 247,068 → 247,059 | 164 → 164 |
| device，inject=false | 60,320（53,921–93,394） | 58,769（55,427–75,411） | 249,216 → 248,440 | 198 → 188 |
| device，inject=true | 61,224（53,350–78,391） | 78,481（55,221–88,926） | 250,614 → 249,846 | 210 → 200 |

C 包含同轮其他 device 改进，此端到端结果描述整版。注入关闭和开启每次都减少 10 次分配。inject=true 的耗时中位数高 17.26 µs，五对中四对 C 较慢。三个模式的范围均重叠，短样本不足以推断线上延迟。两边使用相同的 benchmark 文件，复现步骤如下，在空临时目录放置二进制，按 POSIX sh 或 Bash 执行。

```sh
ws_bench='^BenchmarkCodexDeviceFingerprintWebsocketReuse$'
out=$(mktemp -d)
for phase in B C
do
  tree=$candidate
  if [ "$phase" = B ]; then tree=$baseline; fi
  (cd "$tree" && GOMAXPROCS=2 go test -mod=readonly -c -o "$out/$phase.test" ./internal/runtime/executor)
  GOMAXPROCS=2 "$out/$phase.test" -test.list "$ws_bench"
done
for order in 'B C' 'C B' 'B C' 'C B' 'B C'
do
  for phase in $order
  do
    (cd "$out" && GOMAXPROCS=2 "./$phase.test" -test.run '^$' -test.bench "$ws_bench" -test.benchtime=300x -test.benchmem -test.count=1)
  done
done
rm "$out/B.test" "$out/C.test"
rmdir "$out"
```

### 轮换配置后的十二对复核

初次五对的注入开启样本出现较大的延迟差，本次沿用**完全相同的测试二进制和夹具**。定速服务和其他计划计时均已结束。按六种排列轮换三个模式，每种排列使用两次，每个模式有 6 对 B→C 和 6 对 C→B。每个进程仅执行一个模式，先运行 2,000 次预热，再运行 2,000 次作为正式样本。72 个独立进程的 144 份预热及计时结果均通过，每份样本计 1 次握手、2,001 个已完成 turn（包含建连首笔），没有额外握手。[原始输出、进程与主机资源记录](ws-reuse-warmed.json.gz) · [可复现的采样程序](ws_reuse_benchmark.py)

| 模式 | B / C ns/op 中位数 | 每对耗时变化的中位数 | 配对几何均值变化（95% 区间） | C 耗时较高 | B/op 中位数，B → C | allocs/op，B → C |
|---|---:|---:|---:|---:|---:|---:|
| off | 51,973.5 / 53,183.5 | +1.2% | +2.5%（−13.9% 至 +22.0%） | 7/12 | 247,069 → 247,067.5 | 164 → 164 |
| device，inject=false | 65,919 / 60,978.5 | −1.0% | −2.8%（−14.0% 至 +9.9%） | 5/12 | 249,211 → 248,445.5 | 198 → 188 |
| device，inject=true | 64,959 / 70,744 | +6.2% | +10.2%（−4.0% 至 +26.6%） | 9/12 | 250,615 → 249,844 | 210 → 200 |

每对先取 C/B，取对数后用 12 个配对值的均值、样本标准差和 t 分布（自由度 11）计算近似区间，再换回百分比。五对短测与十二对复核中，inject=true 均是 C 耗时较高的配对占多数。扩大样本后，中位耗时差从 17.26 µs 降至 5.79 µs。两组均观察到 inject 开启与关闭后各少 10 次分配。

主机有 12 个逻辑 CPU，采样开始前至结束后的 1 分钟负载均值在 3.25–3.55 之间。inject=true 的 B/C 整个子进程 CPU 用量（含相同预热、接收端和启动，按 4,000 次摊分）中位数分别为 82.4 和 85.0 µs/次。同期主机总忙碌占比中位数为 29.5% 和 36.6%，包含测试本身。B 单份正式样本范围 53.84–96.26 µs，C 为 54.36–101.88 µs。相邻次序降低了部分时间漂移，但负载和调度仍有差异。per-process 原始采样同时保存用户态/内核态 CPU、墙钟、主动/非主动切换及完整基准原文。

从项目根目录在独立计时窗口复现，输出路径须为新文件。程序自动删除临时二进制及运行目录。

```sh
python3 docs/codex-device-audit/round3/ws_reuse_benchmark.py \
  --baseline "$baseline" --candidate "$candidate" --output "$work_dir/ws-reuse-warmed.json.gz"
```

### inject=true 的单组 CPU 采样

沿用前两组实测的 B/C 二进制、118 字节请求、回环 WS 接收端和 `GOMAXPROCS=2`。B 和 C 各先用独立进程预热 2,000 次，随后用新进程对 50,000 次同步往返进行 100 Hz 的 CPU 采样。两版正式样本均验证 1 次握手、50,001 个完成的业务帧（含首帧）、0 重拨。进程级 profile 还覆盖 Go 测试框架的 `N=1` 初始校准、运行时和同进程上游。此夹具直接调用 executor，使用基准的 context，未安装 Service 层的凭证检查回调。[基线 profile](ws-inject-B.pprof) · [候选 profile](ws-inject-C.pprof) · [构建哈希、原始输出与栈筛选规则](ws-inject-profile.json)

| 命中同一条采样栈的函数 | B（318 个样本） | C（317 个样本） |
|---|---:|---:|
| 设备身份解析、改写或握手匹配 | 0（0%） | 2（0.63%） |
| 写前凭证检查、绑定或提交回调 | 0（0%） | 0（0%） |
| Gorilla WS 或底层 socket 读写 | 152（47.80%） | 167（52.68%） |
| Go 网络轮询，含 Darwin `kevent` | 75（23.58%） | 76（23.97%） |
| Go GC 标记或清扫 | 52（16.35%） | 58（18.30%） |
| 上一行中剔除同时进入网络轮询的栈 | 28（8.81%） | 25（7.89%） |
| JSON 库，含 moego 的 JSON SIMD 校验 | 5（1.57%） | 6（1.89%） |

每个样本代表 10 ms。每行内按样本计数，行间存在交集，例如 GC 的空闲标记线程会检查网络事件。C 的两条设备栈分别经过 `IdentityForHandshake` 调用的 JSON 编码和 resolver 读取 metadata 的 map 查询，两版都没有直接落在设备函数上的采样点。`writeCodexWebsocketCreate` 之下的 127/135 个样本全部同时进入实际 WS/socket I/O。B/C 直接落在 Darwin `syscall.rawsyscalln` 上的比例为 47.48%/52.37%，落在 `runtime.kevent` 为 23.58%/23.97%。这些栈包含客户端与回环服务端，无法用来切分单个请求的网络等待时长。

两版分别累计 3.18/3.17 秒采样 CPU，计入启动和收尾的实际用户态加内核态 CPU 为 3.519/3.479 秒，主机忙碌比例为 24.1%/21.5%。本次带采样的 B/C 耗时是 55,485/54,428 ns/op，每次 250,612/249,842 B、210/200 次分配。五对和十二对的注入开启样本都以候选较慢的配对居多。这一组 profile 没有定位到可以解释该延迟差的设备函数。写前回调零命中仅说明此次采样的分辨率和夹具覆盖。

在本机从上文的 `$baseline` 和 `$candidate` 复现，`$out` 保留二进制与采样文件供检查。

```sh
out=$(mktemp -d)
ws_inject='^BenchmarkCodexDeviceFingerprintWebsocketReuse$/^inject$'
for phase in B C
do
  tree=$candidate
  if [ "$phase" = B ]; then tree=$baseline; fi
  (cd "$tree" && GOMAXPROCS=2 go test -mod=readonly -c -o "$out/$phase.test" ./internal/runtime/executor)
done
for phase in B C
do
  (cd "$out" && GOMAXPROCS=2 "./$phase.test" -test.run '^$' -test.bench "$ws_inject" -test.benchtime=2000x -test.benchmem -test.count=1)
  (cd "$out" && GOMAXPROCS=2 "./$phase.test" -test.run '^$' -test.bench "$ws_inject" -test.benchtime=50000x -test.benchmem -test.count=1 -test.cpuprofile="$out/$phase.pprof")
done
```

也可从项目根目录直接复核归档的 CPU 栈。命令显示 C 中两条设备栈所占的 20 ms。更换 JSON 里的规则名可复核相应行，含 `ignore` 的两项同时传给 pprof。

```sh
profile_dir=docs/codex-device-audit/round3
rule=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["rules"]["device_identity"]["focus"])' "$profile_dir/ws-inject-profile.json")
go tool pprof -top -nodecount=0 -nodefraction=0 -focus="$rule" "$profile_dir/ws-inject-C.pprof"
```
