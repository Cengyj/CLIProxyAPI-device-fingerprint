# 压测结束后的堆与常驻内存

第一组配对运行在每种模式各自的 CPA 进程中完成 4,096 笔小请求和 256 笔大请求。最后一波结束后触发一次 Go GC。候选 C 的 `off`、`device`、`device+inject` 分别读到 204.1、205.1、184.2 MiB `HeapAlloc`，同阶段的 Linux `VmRSS` 分别为 502.2、539.4、498.0 MiB。B 的三种模式也出现了类似的高水位。快照记录在各模式的 `heap.jsonl` 与 `*-heap.pprof` 中。[配对原始记录](paired-evidence.tar.gz)

### 停流后的变化

另用 B 和 C 的正式服务二进制分别启动一个 `device`、`inject=false` 实例。每版各跑一轮相同的小、大请求和预热，均使用四个客户端、单个合成账号。停止业务流量后，于 0、5、30、65 秒通过 Go 的 `/debug/pprof/heap?gc=1` 触发 GC 并保存 `inuse_space` profile。随后读取该服务的 `runtime.MemStats`、`/proc/<pid>/status` 和 goroutine 数。启动点读取普通快照，计时从最后一波执行和结果写出结束时开始。[停流探针](../../service/commercial_idle_test.go) · [计量实现](../../service/commercial_test.go) · [停流原始记录](idle-evidence.tar.gz)

| 时点 | B `HeapAlloc` MiB | C `HeapAlloc` MiB | B `VmRSS` MiB | C `VmRSS` MiB | B / C goroutine |
|---|---:|---:|---:|---:|---:|
| 启动 | 9.48 | 9.76 | 56.39 | 58.75 | 45 / 45 |
| 停流 0 秒 | 204.98 | 204.93 | 551.65 | 513.89 | 46 / 46 |
| 5 秒 | 9.74 | 9.73 | 238.18 | 343.02 | 46 / 46 |
| 30 秒 | 9.71 | 9.66 | 52.84 | 52.86 | 46 / 46 |
| 65 秒 | 9.71 | 9.67 | 52.45 | 50.73 | 46 / 46 |

候选在第 5 秒时已接近启动时的堆占用，仍有 339.76 MiB Go 空闲堆页尚未归还操作系统（`HeapIdle − HeapReleased`）。第 30 秒该值降到 5.35 MiB，`HeapReleased` 从 152.09 升至 488.50 MiB。运行时保留的堆地址空间 `HeapSys` 此时仍约 507 MiB。`HeapAlloc` 的读数还包含查询本身产生的短期分配。分别读取各计数器有微小时间差。

### 哪些调用栈分配了存活对象

停流 0 秒的抽样堆中，分配栈经过 `utlsRoundTripper.createConnection` 或 `roundTripUtlsConnection` 的对象占 B 样本字节的 75.60%，占 C 的 81.05%。其中包括握手密钥、连接读写缓冲区、HTTP/2 framer 和头部压缩表。C 在第 5 秒时这个过滤条件仅剩约 0.5 MiB 的系统根证书解码样本。停流 0 秒时，分配栈经过 `CodexDevice` 或 `codexDevice` 命名函数的对象在两版各约占 0.25%。这些数值按 profile 实际采样，并按过滤表达式对每个样本计数一次。

当前 HTTP 出口为每笔上游请求创建 uTLS 连接，协商出 HTTP/2 时直接调用 `NewClientConn` 和该连接的 `RoundTrip`，响应体关闭时调用连接的 `Close`。本次运行的 `golang.org/x/net v0.62.0` 在 Go 1.27 下经 `http2/transport_wrap.go` 进入标准库。Go 1.27.1 的 `net/http/internal/http2/transport.go` 中，`clientConnReadLoop.cleanup` 在 `atomicReused` 为零、连接最近活跃、且未因空闲关闭时，使用定时闭包持有 `ClientConn` 并最迟约 5 秒后调用 `MarkDead`。CPA 直接使用 `ClientConn.RoundTrip`，标记 `atomicReused` 的代码位于标准传输从连接池选取连接的路径。该机制与观测到的分配栈及停流 5 秒后的下降相符。堆 profile 观测的是分配栈，无法从中还原每个对象的实际引用链。[CPA 出站与关闭实现](../../../../internal/runtime/executor/helps/utls_client.go)

本次配置省略 `request-log` 与 `usage-statistics-enabled`，两者的有效值均为 false。HTTP 中间件仍为单次请求备存错误诊断，成功回包在 `Finalize` 中清理。管理密码和 Home 均未启用，Redis 用量队列由服务初始化关闭。resolver 只处理一个测试凭证，此轮没有容量淘汰。多账号的 512 项上限、首次淘汰分配的 8 KiB 位表与迟到版本已在单独的容量测试中覆盖。这组停流结果仅覆盖上述负载与 65 秒观测窗口。连续高并发或长时间运行下的进程峰值需另行测量。[默认配置](../../../../internal/config/parse.go) · [日志收尾](../../../../internal/api/middleware/response_writer.go) · [队列启用条件](../../../../internal/api/server.go) · [resolver 容量验证](../core/README.md)

### 复查

按上级说明重建 B 并使用当前工作树作为 C，在仓库根目录运行。输出目录须尚未创建。两个版本使用不同目录，目录内的 `1-baseline` 是驱动对单版本的统一命名。结束后可删除本次新建的 `heap_work` 目录。[基线重建](../README.md)

```sh
heap_suite=docs/codex-device-audit/commercial/service
heap_work=$(mktemp -d)
python3 "$heap_suite/run.py" --retention --baseline "$work_dir/B" --output "$heap_work/B"
python3 "$heap_suite/run.py" --retention --baseline "$PWD" --output "$heap_work/C"
cat "$heap_work/C/1-baseline/heap.jsonl"
go tool pprof -top -nodefraction=0 -nodecount=0 -sample_index=inuse_space \
  -focus='utlsRoundTripper.*createConnection|roundTripUtlsConnection' \
  "$heap_work/C/1-baseline/idle-0-heap.pprof"
```
