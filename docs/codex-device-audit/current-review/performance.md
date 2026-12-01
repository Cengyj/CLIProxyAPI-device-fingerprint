# 本轮性能测量

被测生产源码是固定 `baseline` 与 `candidate-accepted`，不是旧报告/历史8.1.4。Go 1.27.1、darwin/arm64、Apple M6、CGO=1，`-trimpath -buildvcs=false -mod=readonly -p=2`；所有二进制先构建，再停止编译、race/fuzz及服务负载后运行。原有用户服务保留，未把本机背景活动误称为独占机器。

证据目录：`/Users/ceng/Downloads/CPA-fingerprint-audit-20261130-current/performance`。`accepted-builds.json`、`auth-builds.json`、`binaries.json`、overlay和探针源码记录构建输入；`run.py/commands.json` 记录每次命令、时间、退出码。新增探针两版一致，overlay不修改baseline；既有benchmark使用两版各自源码。三轮顺序A/B、B/A、A/B，共48个进程，约288秒，全部exit0。

- identity parser：小正文/128KiB，cache在首部/末尾/缺失、普通/转义值；每项500ms。
- resolver：opaque、不同JWT、稀疏、SIWC、版本更新；并发容量1/512/513/1024，测试既有锁与LRU边界。
- HTTP：既有200次回环；新增持续并发小/128KiB/64条历史/415拒绝zstd再发送。`-test.cpu=2`、parallelism4，即8个worker，每场景至少1秒。
- WS：每模式250次真实socket复用，另因短样本波动进行每模式2秒、三轮反向交错复核。
- 取消：每模式8worker，132KiB输入，收到真实上游事件后取消并等关闭；不是只调用context cancel而不验证释放。
- 公共非资格路径：Codex API Key在全局full的HTTP负向；既有Gemini 1000凭据选择+MarkResult及通用并发MarkResult benchmark。

[57项完整耗时和分配表](performance-table.md) 与 [并发分位数/资源表](performance-latency.md) 保留全部模式。原始三轮数值、最小最大范围在 `summary.json`；表格中位数不是显著性检验。

## 直接收益与成本

| 原始cache证据解析 | baseline | candidate | 说明 |
|---|---:|---:|---|
| 128KiB，cache末尾 | 8.938µs | 6.835µs | −23.5%，省一次metadata扫描 |
| 128KiB，cache首部 | 4.897µs | 4.845µs | 基本持平 |
| 128KiB，cache缺失 | 1.979µs | 1.986µs | +0.4%，保留缺失快路径 |
| 小正文，cache末尾 | 224.3ns | 193.6ns | −13.7% |
| 小正文，cache缺失 | 30.39ns | 32.94ns | +2.55ns；不隐藏这项增加 |
| 转义cache/session值 | 260.9ns / 64B / 4分配 | 422.1ns / 160B / 10分配 | 标准Unicode解码的正确性成本，+161.2ns、96B、6分配 |

普通无转义cache证据两版均0B/0分配。没有为了减少分配而跳过Unicode原始证据校验。曾测试完全单遍方案，其128KiB缺cache路径约慢21%，因此未采用；`cache-decision`保留三方案原始数据和决定。该早期选择实验发生在Unicode补丁之前，不能代替上述最终测量。

## 整链路与资源

新增并发HTTP20场景，三轮中位ns/op变化范围−1.9%到+4.0%，分配数基本相同（个别每次±1），不能把这些小幅波动解释为普遍提速。所有上游发送数精确为N，415压缩回退为2N；API Key不压缩仍N。共执行candidate 960,508次、baseline 961,570次逻辑调用。每个场景实际建立8–13条连接（baseline8–12），连接可复用；没有重试放大。完整150个并发/取消计数核验在 `wire-accounting.json`。

取消实验candidate 75,409次、baseline 74,415次，每次都核对上游请求释放。candidate取消p95约0.66–0.97ms，p99约1.00–1.34ms；不同模式和尾部分布完整列于分位数表。取消会关闭尚未读完的HTTP/1.1连接，不把一请求一连接误报为池泄漏。

进程最大RSS：并发HTTP三轮中位baseline83.75MiB、candidate83.59MiB；取消约67MiB；WS约53MiB。末尾HeapAlloc受GC相位影响，不能当作存活内存增长或单请求峰值。没有数小时耐久性实验，不据此断言长期无增长。

非资格API Key大正文初测ns/op约+4.0%，p99约+10.9%；session大正文p99约+10.9%，因此另做2秒反向交错复核，结果下附。Gemini 1000凭据选择+MarkResult中位124.191→122.805µs，89分配不变；通用并发MarkResult49.930→49.708µs，449分配不变。这只覆盖本地公共管理路径，不代表所有非Codex真实网络性能。

## WS波动复核

250次短样本device中位55.038→66.583µs（+21.0%），但p95基本不变、p99反而下降，存在调度/样本波动迹象。没有忽略该结果；随后保持同二进制、每模式2秒三轮交错复测：

| 模式 | baseline µs/op | candidate µs/op | baseline/candidate p99 µs | 分配/重连 |
|---|---:|---:|---:|---|
| off | 48.450 | 48.497 | 131.7 / 140.6 | 164 / 0 |
| device | 54.396 | 53.080 | 156.2 / 150.8 | 188 / 0 |
| session | 61.749 | 62.962 | 166.3 / 167.6 | 258 / 0 |
| full | 60.405 | 63.353 | 156.5 / 176.2 | 256 / 0 |

device的21%上升未重现。full中位约+4.9%、p99约+12.6%，表中保留；各模式分配一致且零重连，不能据此断言毫无尾延迟差异，也不能把短样本结果外推为上游容量。原始记录为 `ws-confirm/`。

## 大请求与回退复核

`concurrent-confirm/` 对API Key及session的大正文/回退场景使用相同二进制，每项2秒，三轮反向交错；全部通过真实发送计数断言。

| 场景 | baseline/candidate µs/op | baseline/candidate p95 µs | baseline/candidate p99 µs |
|---|---:|---:|---:|
| API Key大正文 | 175.823 / 175.898 | 2489 / 2456 | 3092 / 3103 |
| API Key回退输入（不压缩、不重试） | 47.872 / 47.673 | 765.5 / 753.2 | 970.5 / 960.6 |
| session大正文 | 192.169 / 194.333 | 2769 / 2758 | 3387 / 3490 |
| session压缩回退 | 182.554 / 185.192 | 2384 / 2442 | 2856 / 3051 |

API Key大请求原先约+4%的中位差异未稳定重现；session大正文约+1.1%、回退约+1.4%，回退p99仍约+6.8%，完整保留。没有为降低这些数值削弱身份/归属断言，也未据此扩展改造通用调度或压缩机制。

可以确认的优化是原始cache证据扫描减少；整链路延迟以基本持平和局部尾部波动描述更准确。所有本地数据都不直接推断远程上游性能或生产持续并发容量。
