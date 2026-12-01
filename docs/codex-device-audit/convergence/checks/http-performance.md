# HTTP 执行与压缩回退的本机实测

在 darwin/arm64 上用两个具名测试可执行文件运行同一 `BenchmarkCodexSessionHTTPReceiver`。每个模式和路径包含三次独立试验，每次向同进程回环接收端完成 200 个同步 Execute，固定 `-test.cpu=2`。版本执行顺序依次为基线→候选、候选→基线、基线→候选。普通路径直接返回真实 SSE 终态，回退路径先读取完整 zstd 正文并返回 415，再读取第二次正文并返回 SSE 终态。每个试验独立统计实际连接和上游发送数。

三个延迟值分别是每次试验内部 p50、p95、p99 在三次试验间的中位数。分配包含 Go 执行器、HTTP 连接、回退时的 zstd 压缩和同进程接收端。主机同时有编译和系统进程在运行，分位数反映这次运行的环境。

| 模式 / 路径 | 版本 | p50 / p95 / p99 (µs) | bytes/op | allocs/op | 上游发送 / 连接 |
|---|---|---:|---:|---:|---:|
| off/plain | baseline | 185.00 / 417.10 / 853.70 | 132744 | 298 | 200 / 1 |
| off/plain | candidate | 172.00 / 349.30 / 670.60 | 132999 | 298 | 200 / 1 |
| off/fallback | baseline | 638.30 / 1284.00 / 3307.00 | 3130657 | 475 | 400 / 1 |
| off/fallback | candidate | 946.40 / 2437.00 / 4404.00 | 3130692 | 475 | 400 / 1 |
| device/plain | baseline | 141.00 / 282.00 / 386.70 | 135412 | 319 | 200 / 1 |
| device/plain | candidate | 173.20 / 401.10 / 814.30 | 135396 | 319 | 200 / 1 |
| device/fallback | baseline | 582.80 / 1028.00 / 1173.00 | 3134067 | 502 | 400 / 1 |
| device/fallback | candidate | 668.70 / 1659.00 / 3660.00 | 3133539 | 502 | 400 / 1 |
| session/plain | baseline | 199.10 / 430.70 / 674.80 | 154079 | 343 | 200 / 1 |
| session/plain | candidate | 160.80 / 361.10 / 566.20 | 145303 | 373 | 200 / 1 |
| session/fallback | baseline | 631.80 / 1483.00 / 2847.00 | 3154364 | 534 | 400 / 1 |
| session/fallback | candidate | 655.10 / 1245.00 / 2260.00 | 3149152 | 541 | 400 / 1 |
| full/plain | baseline | 194.40 / 560.90 / 654.90 | 154904 | 350 | 200 / 1 |
| full/plain | candidate | 162.20 / 315.30 / 458.60 | 145021 | 370 | 200 / 1 |
| full/fallback | baseline | 620.10 / 1417.00 / 2830.00 | 3161738 | 551 | 400 / 1 |
| full/fallback | candidate | 793.50 / 1481.00 / 2024.00 | 3147863 | 539 | 400 / 1 |

[基线原始数据](http-baseline-bench.log) · [候选原始数据](http-candidate-bench.log) · [运行二进制及探针 SHA-256](http-probe.sha256) · [415 与 503 实收基线](http-baseline.log) · [415 与 503 实收候选](http-candidate.log)

WS 报告中的重跑脚本同时构建 HTTP 探针、执行所有采样。以下命令从 CPA 根目录运行，用现有的逐次原始数据重新生成表格。

```sh
report=docs/codex-device-audit/convergence
python3 "$report/ws/summarize_bench.py" "$report/checks/http-baseline-bench.log" "$report/checks/http-candidate-bench.log"
```
