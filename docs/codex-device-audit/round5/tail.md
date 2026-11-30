# 同一 CPA 公开 WS 路径的长连接测量

在同一 Linux/arm64 镜像中，从本地源码分别运行冻结 B 和累计 C。每版每个模式起一个独立 CPA 进程。测试 API key、合成 OAuth、模型、客户端输入及本地 TLS 上游相同。四个并发会话各自保留一条连接。一次计量从创建第一轮输入开始，到使用服务实际签发的 parent 和 call ID 发送工具结果、读完第二轮响应为止。每个会话先预热 64 个双轮往返，再运行 16 个窗口，每窗每个会话 128 个双轮往返。每进程 8,192 个计量样本。六对的 B/C 先后交替，三种模式的全部六种先后次序各用一次。全仓测试在本组开始前已经结束，独立 CPU profile 在计时组之外。[运行探针](../service/ws_load_test.go) · [配对驱动与校验](tail.py)

每模式、每版本 49,152 个计量往返，三模式、两版合计 **294,912 个往返、589,824 个上游业务帧**。波次间的 JSON 断言、pprof 和 RSS 采样均在计时窗外。探针逐帧校验设备与会话归属，并用内核连接状态检查关闭。离线程序再用 CPA 转发日志独立核对帧数、每个会话的发送数及各条连接上请求的起止关系。表中的 p50、p95、p99 是先在每个进程按最近秩计算，再取六次中位数。配对 p99 差则先逐对相减，再取中位数。吞吐按两个业务帧除以对应双轮计量时间换算。[各对完整汇总](final-tail.json) · [逐笔时序、资源、握手及服务日志](final-tail-evidence.tar.gz)

## 测量结果

| 模式 | 业务帧/秒 B → C | 双轮 p50 ms B → C | p95 ms B → C | p99 ms B → C | 六对 p99 差的中位数 C−B |
|---|---:|---:|---:|---:|---:|
| off | 12,261 → 12,574 | 0.530 → 0.517 | 1.028 → 0.996 | 1.602 → 1.497 | −0.036 ms |
| device | 12,030 → 11,961 | 0.549 → 0.554 | 1.029 → 1.056 | 1.557 → 1.876 | +0.185 ms |
| device + inject | 11,919 → 11,495 | 0.543 → 0.556 | 1.038 → 1.089 | 1.901 → 2.038 | +0.578 ms |

off 的六对中四对 p99 下降。device 有四对上升，inject 有五对上升。inject 的逐对差为 +0.825、+0.330、+0.043、−0.838、+6.020、+6.639 ms。同轮不同模式也出现长尾，第 5 对的 off 两版 p99 为 10.913 / 12.861 ms。第 6 对为 1.341 / 11.087 ms。完整 C 在本轮启用 device 的两组均观察到 p99 上升，局部准备阶段的分配收益没有带来可确认的整链路提速。[36 个进程及全部计量样本](final-tail.json)

每个进程均为 4 次初始握手、零额外握手、零错误，关闭后内核上游连接数从 4 降至 0。B / C 活跃采样的 VmRSS 范围为 52,020–79,044 / 52,004–78,032 KiB。四条并发连接的实际 CPA goroutine 均为 89。第 1 对另做 GC 后采样，三种模式均从启动时 45 个 goroutine 增至 89，再回到 45。活跃时 HeapAlloc 从 B 三模式的 13.25–13.35 MiB 到 C 的 13.30–13.35 MiB。关闭后分别为 8.90–8.95 / 8.91–8.96 MiB。单独回环夹具中，通用终态 response ID 集合在一条连接的 1,024 响应里增至 1,024 条，关闭后该会话可回收。这段本地负载不能证明长期开启单会话时占用恒定。[计时进程与堆采样](final-tail-evidence.tar.gz) · [终态 ID 和释放记录](transport-checks.json)

容器含 CPA、客户端和回环上游。各窗口以 cgroup 的 `usage_usec`、`throttled_usec` 和 CPU PSI 累计量的差进行核对。对每个进程的 16 个计量窗口合计，三种模式 B 的 CPU some 等待占比范围为 0.16%–4.62%，C 为 0.17%–5.00%。部分进程的配额节流为零，其他进程出现节流。两核配额以周期计量，短窗平均用量可稍高于两核。各连接起止时间、墙钟、CPU 及节流独立保存在同一波次。[原始窗口与进程统计](final-tail-evidence.tar.gz)

第 5、6 对恰好都从 inject 开始，先运行的版本分别是 B、C。第 5 对 C 有 15/16 个窗口超过 150 ms，最慢窗口为 482.219 ms，四条连接各自的 p99 在 15.29–18.97 ms。同对 B 只有一窗超过 150 ms。第 6 对 C 的前 10 窗连续超过 150 ms，最慢窗口为 360.521 ms。同对 B 全部小于 150 ms。这两个 C 慢窗的配额节流均为零，平均约 0.64 / 0.63 核，CPU PSI some 仅增 0.740 / 0.497 ms。连接时序确认多个往返同时变慢。这些数值无法定位客户端、CPA、模拟上游或宿主在哪个位置等待。[逐连接时序和窗口计数器](final-tail-evidence.tar.gz)

## 进程 profile

另起一对相同服务与探针，在独立的 inject 实验中采集 CPU 和堆。表中的六对时延均未运行 CPU profile。两版各完成 8,448 个双轮交换，含预热。1 秒 CPU profile 分别采到 1,200 / 1,220 ms 的 CPU 时间。累积栈中 `prepareCodexWebsocketStreamWithDevice` 为 340 / 370 ms，另外可见 duplex 收发、日志和系统调用。两版的设备写函数累计均为 50 ms。C 的注册核验函数没有可见 CPU 样本。独立采样没有命中上述慢窗，也无法测得阻塞等待。当前测量无法把 p99 差异归因到注册核验。

在最新同探针的活动堆累计分配样本里，B 的 WS 准备路径经 `WithCodexDevicePolicy` 约分配 1 MiB、19,115 个对象，C 上同名栈没有样本。早期探索性 B profile 的估计为约 2 MiB、4.1 万个对象，其探针尚未增加窗口起点和 PSI。归档区分了这两次 B 测量。固定 4,000 次准备、单独改变传参的基准给出的每次精确差为 −112 B / −2 次分配。[原始 CPU/堆与 pprof 输出](profile-evidence.tar.gz) · [隔离头构造改动的对照](headers.md)

## 重放与离线复算

从仓库根目录执行，B 与 C 的独立重建步骤在主报告。原始归档内所有样本均使用同一探针，`build.sha256` 同时记录服务、探针、镜像及 Go 版本。纯离线重算与存档 JSON 可逐字节比较。[构建与回退](README.md) · [第四轮历史反验](historical.md)

```sh
suite=docs/codex-device-audit/round5
mkdir "$trial/recorded"
tar -xzf "$suite/final-tail-evidence.tar.gz" -C "$trial/recorded"
(cd "$trial/recorded" && shasum -a 256 -c SHA256SUMS)
python3 -B "$suite/tail.py" "$trial/recorded" > "$trial/recorded.json"
cmp "$trial/recorded.json" "$suite/final-tail.json"
python3 -B "$suite/tail.py" "$trial/new-load" --baseline "$trial/B" --candidate "$trial/C"
CPA_AUDIT_WS_MODES=inject CPA_AUDIT_WS_HEAP=1 sh docs/codex-device-audit/service/run.sh "$trial/C" "$trial/c-profile" wsprofile
go tool pprof -top -cum "$trial/c-profile/inject-cpu.pprof"
go tool pprof -top -cum -sample_index=alloc_space -focus=WithCodexDevicePolicy "$trial/c-profile/inject-active-heap.pprof"
```
