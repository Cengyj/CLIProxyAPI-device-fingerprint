# 本轮 CPA 服务的三分钟定速负载

### 第一组先运行冻结版 B，再运行候选版 C

在 `device`、`inject=false`、每秒目标 200 笔的固定负载下，本轮冻结版 B 完成 36,000 笔，候选版 C 完成 35,984 笔。两边已发出的请求均通过响应断言，上游逐窗计数也相符。C 有 16 个计划时隙因客户端迟到而跳过，15 个小输入、1 个大输入。B 和 C 的探针均以 0 退出。[原始证据与离线复算器](sustained-evidence.tar.gz)

| 180 秒总计 | B | C |
|---|---:|---:|
| 计划时隙 / 实际成功 | 36,000 / 36,000 | 36,000 / 35,984 |
| 已发请求错误 / 错误率 | 0 / 0% | 0 / 0% |
| 实际发送小输入 / 大输入 | 33,883 / 2,117 | 33,868 / 2,116 |
| 墙钟计量时间（秒） | 180.000908 | 180.000367 |
| 每秒成功响应 | 199.999 | 199.911 |
| 客户端 p50 / p95 / p99（毫秒） | 1.860 / 3.525 / 4.768 | 1.868 / 3.676 / 5.288 |
| 上游接受的 HTTP 请求 / 新 TCP 连接 | 36,000 / 36,000 | 35,984 / 35,984 |
| 上游 WS 握手 | 0 | 0 |

本次 C 的 p99 比 B 高 0.520 毫秒。拆分后，小输入 p99 为 3.985 / 4.418 毫秒（B / C），大输入为 8.496 / 8.918 毫秒。两版按 B、C 的顺序部署在同一宿主上。本次吞吐衡量给定速率下的完成情况。WS 连接复用另有专门测量。[WS 复用与连接回归](transport.md)

| 窗口结束 | 成功 B / C | 跳隙 B / C | p95 毫秒 B / C | p99 毫秒 B / C | CPA VmRSS KiB B / C | goroutine B / C |
|---|---:|---:|---:|---:|---:|---:|
| 开始 | — | — | — | — | 57,836 / 60,308 | 45 / 45 |
| 30 秒 | 6,000 / 5,999 | 0 / 1 | 3.374 / 3.452 | 4.486 / 5.098 | 159,464 / 158,516 | 49 / 49 |
| 60 秒 | 6,000 / 6,000 | 0 / 0 | 3.527 / 3.459 | 4.692 / 4.348 | 159,768 / 159,128 | 49 / 49 |
| 90 秒 | 6,000 / 6,000 | 0 / 0 | 3.530 / 3.563 | 4.466 / 4.371 | 159,868 / 159,520 | 48 / 48 |
| 120 秒 | 6,000 / 6,000 | 0 / 0 | 3.510 / 3.676 | 4.386 / 5.123 | 159,976 / 160,520 | 48 / 48 |
| 150 秒 | 6,000 / 6,000 | 0 / 0 | 3.608 / 3.862 | 4.752 / 5.644 | 160,080 / 160,616 | 48 / 48 |
| 180 秒 | 6,000 / 5,985 | 0 / 15 | 3.651 / 3.950 | 5.576 / 6.383 | 160,112 / 161,004 | 48 / 48 |

从第 30 秒到第 180 秒，B 的 RSS 样本增长 648 KiB，C 增长 2,488 KiB。两版从第 90 秒起的各次采样均为 48 个 goroutine。七个采样点的 cgroup `oom`、`oom_kill` 均为零。首末 CPU 计数之差为 3,722 / 3,955 ticks。观测范围为单账号持续发请求的三分钟，更长时间的资源留存及峰值需要更长或更密的采样。

第 6 窗的 15 个跳隙正好是窗内下标 0–14。夹具在两个窗口之间同步编码压缩延迟样本、写出计数并读取进程与 cgroup 数据，再沿原有时钟启动下一个窗口。这 15 个时隙在窗口起步时均已迟到。第 1 窗跳过下标 5562。同一客户端上一次发送在下标 5558，耗时 22.365250 毫秒。逐请求记录只有发送到响应完成的耗时，采样、线程调度和进程停顿各占多少无法从这份记录区分。

### 请求和计量

同一台 Apple M6 使用 Go 1.27.1 从指定源码交叉编译 Linux/arm64 服务。两版共用同一探针和本地 Alpine 镜像，容器配额均为 2 vCPU、768 MiB。探针和 CPA 各设 `GOMAXPROCS=2`。容器禁用外网，上游域名指向容器内的回环 TLS 接收端。服务以 `--local-model` 启动，使用临时 auth 目录中的同一合成工作区成员、测试 API key、`gpt-6-luna` 和 `POST /v1/responses`。额外重试次数为零。两份服务二进制的 SHA-256 与本轮多账号并发回放分别一致。[基线构建](baseline-build.txt) · [候选构建](candidate-build.txt) · [服务启动与配置](../service/service_test.go)

四个客户端轮流占用每隔 5 毫秒的发送时隙，每客户端最多一笔在途。迟到至少 20 毫秒时跳过该时隙。第 17、34、51……个时隙使用带 128 条历史且缺少 metadata 的 137,033 B 请求，其余时隙为携带完整 metadata 的 323 B 请求。预检在上游核对两种请求的实际安装字段及历史，正式测量对每笔实际响应核对状态码、完整 JSON、`completed` 状态和模拟端签发的 response ID 前缀。每版各有 3 笔前置请求，表中从计时开始计数。[请求与响应断言](../service/commercial_test.go) · [定速夹具](../commercial/service/sustained_test.go.in)

延迟从客户端开始发送计到完整响应通过检查。原始样本按计划时隙顺序保存纳秒，零表示跳过，负值表示发出后失败。三个分位数按最近秩法从全部已发请求合并计算，保留长尾和原始顺序。每窗独立复核了成功、错误、跳隙、大输入数、上游计数和各分位。CPU ticks 与 VmRSS 属于 CPA 进程，goroutine 数来自同一进程的 pprof，OOM 事件计数属于容器 cgroup。[原始样本、进程采样、退出状态、构建记录及复算器](sustained-evidence.tar.gz)

### 复算与重跑

在仓库根目录使用 POSIX sh 或 Bash。以下先从归档复算两版，再按固定提交和本轮冻结补丁还原 B。最后一条命令会依次启动两个隔离容器，每版测量三分钟。容器和证书在运行结束后清理，结果留在 `$trial/new`。本地需存在构建记录中的镜像。

```sh
suite="$PWD/docs/codex-device-audit/round3"
trial=$(mktemp -d)
mkdir "$trial/evidence" "$trial/B"
tar -xzf "$suite/sustained-evidence.tar.gz" -C "$trial/evidence"
(cd "$trial/evidence" && shasum -a 256 -c SHA256SUMS)
python3 -B "$trial/evidence/verify.py" "$trial/evidence" > "$trial/recomputed.json"
cmp "$trial/evidence/recomputed.json" "$trial/recomputed.json"

git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial/B"
gzip -dc "$suite/baseline-go.patch.gz" | (cd "$trial/B" && git apply -)
CPA_AUDIT_IMAGE=sha256:44a6f7553c8c781e866bff55925265f24b20949ef5bfc318aa3280c90ee499d5 \
  python3 -B "$suite/../commercial/service/sustained.py" \
  --baseline "$trial/B" --candidate "$PWD" --output "$trial/new"
```

### 第二组先运行候选版 C，再运行冻结版 B

反序驱动的原始目录 `baseline/` 放候选 C（服务 SHA-256 以 `2bb535e6` 开头），`candidate/` 放冻结 B（`d0f80657`）。两组使用完全相同的两个服务二进制和同一个测试探针。反序的两个探针进程均以 0 退出。归档保留驱动的原始目录名，`version-map.json` 单列两版完整 SHA-256 及两组的顺序和目录映射。[反序原始样本、标签与跨组复算结果](sustained-reverse-evidence.tar.gz)

| 180 秒总计 | C（先运行） | B（后运行） |
|---|---:|---:|
| 计划时隙 / 实际成功 / 上游接受 | 36,000 / 35,962 / 35,962 | 36,000 / 35,957 / 35,957 |
| 已发请求错误 / 错误率 | 0 / 0% | 0 / 0% |
| 跳过小输入 / 大输入 | 34 / 4 | 37 / 6 |
| 实际发送小输入 / 大输入 | 33,849 / 2,113 | 33,846 / 2,111 |
| 墙钟计量时间（秒） | 180.000622 | 180.000800 |
| 每秒成功响应 | 199.788 | 199.760 |
| 客户端 p50 / p95 / p99（毫秒） | 1.727 / 3.430 / 5.852 | 1.764 / 3.740 / 7.443 |
| 上游新 TCP 连接 / WS 握手 | 35,962 / 0 | 35,957 / 0 |
| CPA VmRSS（KiB，开始 / 30 秒 / 180 秒） | 59,220 / 158,472 / 161,976 | 61,028 / 159,508 / 162,228 |
| 第 30 秒至第 180 秒的 VmRSS 增量（KiB） | 3,504 | 2,720 |
| CPA CPU 计数增量（ticks） | 3,836 | 4,343 |
| CPA goroutine（开始 / 30 秒 / 180 秒） | 45 / 49 / 48 | 45 / 49 / 48 |
| cgroup OOM / OOM kill | 0 / 0 | 0 / 0 |

反序 C 跳过 38 个时隙。第 4、5、6 窗分别有 7、3、5 个集中在窗首，其余 23 个在窗内。第 3 窗的窗内跳隙集中在下标 3962–3969 和 4320–4324。第 6 窗下标 664 的同一客户端前笔耗时 81.52 毫秒。反序 B 跳过 43 个时隙。第 2 至 5 窗各有 1、6、4、3 个集中在窗首，另有 29 个位于第 3、4、6 窗内部。以第 4 窗为例，14 个窗内跳隙分布在 937–942、947–953、958。每个窗内跳隙的下标与前一同客户端时隙耗时均列在归档 `two-orders.json`。这些耗时同时包含两端和宿主调度，无法再从端到端样本定位到具体代码路径。

两组合计安排 144,000 个时隙，上游接受 143,903 笔且客户端全部成功，97 个未发。按版本算，首组 C 减 B 的 p50 / p95 / p99 差值为 **+0.008 / +0.151 / +0.520 毫秒**，反序为 **−0.037 / −0.311 / −1.591 毫秒**。两组都是第二位运行者的 p99 更高，CPU 差值也从 C 多 233 ticks 变成少 507 ticks。这两组未呈现稳定的版本性尾延迟变化。从第 30 秒到第 180 秒，C 的 RSS 采样增量在首组比 B 多 1,840 KiB，在反序比 B 多 784 KiB。四次运行结束时均为 48 个 goroutine。两次顺序对照能核实本次的方向变化，长期内存留存和运行次序影响的原因仍超出这四次观测。[首组样本](sustained-evidence.tar.gz) · [反序样本与两组差值](sustained-reverse-evidence.tar.gz)

### 反序复算与重跑

沿用上文解出的首组 `$trial/evidence` 和还原的冻结源码 `$trial/B`。反序归档中的 `verify.py` 与首组逐字节相同，仍按驱动的原始目录名汇总。两组比较器按服务二进制 SHA-256 映射 B、C，并核对两组的镜像、探针、夹具、驱动及配额相同。输出的 `missed` 列出每个受影响窗口从开头连续跳过的数量及其余跳隙的下标。下标从零开始。

```sh
mkdir "$trial/reverse"
tar -xzf "$suite/sustained-reverse-evidence.tar.gz" -C "$trial/reverse"
(cd "$trial/reverse" && shasum -a 256 -c SHA256SUMS)
python3 -B "$trial/reverse/verify.py" "$trial/reverse" > "$trial/recomputed-reverse.json"
cmp "$trial/reverse/recomputed.json" "$trial/recomputed-reverse.json"
python3 -B "$trial/reverse/compare_order.py" "$trial/evidence" "$trial/reverse" > "$trial/two-orders.json"
cmp "$trial/reverse/two-orders.json" "$trial/two-orders.json"

CPA_AUDIT_IMAGE=sha256:44a6f7553c8c781e866bff55925265f24b20949ef5bfc318aa3280c90ee499d5 \
  python3 -B "$suite/../commercial/service/sustained.py" \
  --baseline "$PWD" --candidate "$trial/B" --output "$trial/new-reverse"
```
