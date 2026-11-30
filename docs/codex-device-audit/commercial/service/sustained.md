# 单个 CPA 进程的三分钟定速负载

B 和 C 分别用一个 CPA 进程连续受理 180 秒请求。顺序为先 B 后 C，各一次。使用与六区组测试相同的正式服务二进制和本地镜像，容器禁用外网并限 2 vCPU、768 MiB。服务及探针各设 `GOMAXPROCS=2`，模型、前端 key、合成工作区账号、路由及零次额外重试均沿用此前的服务回放。整个定速阶段使用 `device`、`inject=false`。[配对实验与基线重建](../README.md) · [独立夹具](sustained_test.go.in)

两版各收到 **36,000 笔完成响应**，其中 2,117 笔为大历史。每个窗口的 6,000 笔均通过响应断言，上游逐窗收到同样数量的请求，错误与错过时隙均为零。B 的计量时长为 180.00091 秒，C 为 180.00033 秒。两版各建立 36,000 条上游 TCP 连接，业务请求均使用 HTTP。按 36,000 个原始样本合并计算，B 的 p50/p95/p99 为 1.846/3.390/4.210 毫秒，C 为 1.823/3.391/4.241 毫秒。[逐时隙延迟、各窗口指标、退出码与二进制指纹](sustained-evidence.tar.gz)

| 截止时间 | 成功数 B / C | p50 毫秒 B / C | p95 毫秒 B / C | p99 毫秒 B / C | CPA VmRSS KiB B / C | goroutine B / C |
|---|---:|---:|---:|---:|---:|---:|
| 开始 | — | — | — | — | 57,792 / 60,972 | 45 / 45 |
| 30 秒 | 6,000 / 6,000 | 1.890 / 1.831 | 3.349 / 3.256 | 4.794 / 4.389 | 159,864 / 159,944 | 49 / 49 |
| 60 秒 | 6,000 / 6,000 | 1.834 / 1.789 | 3.377 / 3.366 | 4.138 / 4.199 | 160,012 / 160,528 | 49 / 49 |
| 90 秒 | 6,000 / 6,000 | 1.836 / 1.867 | 3.424 / 3.506 | 4.212 / 4.224 | 160,180 / 160,768 | 48 / 48 |
| 120 秒 | 6,000 / 6,000 | 1.815 / 1.797 | 3.388 / 3.445 | 4.138 / 4.290 | 160,244 / 160,440 | 48 / 48 |
| 150 秒 | 6,000 / 6,000 | 1.822 / 1.822 | 3.364 / 3.393 | 4.161 / 4.194 | 160,276 / 160,480 | 48 / 48 |
| 180 秒 | 6,000 / 6,000 | 1.853 / 1.820 | 3.423 / 3.403 | 4.151 / 4.254 | 160,304 / 161,060 | 48 / 48 |

从第 30 秒到第 180 秒，B 的 RSS 采样增加 440 KiB，C 增加 1,116 KiB，中间有回落。两版末次样本均有 48 个 goroutine，各窗口所在 cgroup 的 `oom` 与 `oom_kill` 都为零。资源表给出每 30 秒的观察点。三分钟、单账号、固定速率的实验可以比较这一负载下的趋势，长期留存与更高并发需要不同观测窗口。[停流后的独立堆采样](heap.md)

### 请求与采样

四个客户端各使用独立 HTTP 连接池，交错占用每 5 毫秒一个的发送时隙，共计每秒目标 200 笔。每第 17 个时隙提交一份 137,033 B 的请求，携带 128 条历史并省略 metadata。其余时隙提交 323 B 的完整 metadata 请求。每个客户端最多有一笔在途。客户端迟到至少一个自己的周期（20 毫秒）就跳过该时隙。每 30 秒等待该窗口已经发送的请求收尾，核对上游计数、采样资源，下一窗口继续使用同一进程、连接池和原始时钟。启动时的三笔探测单独计数。

预检分别在上游核对两种输入的历史与安装字段。测量中的每笔都核对实际 HTTP 200、完整 JSON、`status=completed` 和接收端签发的响应 ID 前缀。服务端零错误时，客户端收到的完成响应数应与本地上游接受数一致。接收端处理的是带合成凭证的真实 CPA 请求。协议续接与工具引用另在带状态的服务回放中验证。[上游接收端](../../service/sink_test.go) · [响应断言](../../service/commercial_test.go)

每个窗口保留 6,000 个时隙的原始耗时，落盘前同时驻留的两个延迟切片各不超过 6,000 个整数。测量阶段接收端只计数，这类请求不生成工具状态，也不会累积请求体记录。CPA 的逐请求控制台日志写入容器的 `/dev/null`。测试退出码、探针输出、进程与 cgroup 采样作为独立证据保留。

### 重跑

从仓库根目录执行。先按配对实验说明重建 B，以下沿用其中的 `work_dir`。三分钟夹具由 Go overlay 单独编译，已有短测和空闲堆实验继续使用原探针。输出目录须尚未存在。两个隔离容器依次退出后自动清理，输出仅保留合成测试的计数、测量和构建指纹。[重跑驱动](sustained.py)

```sh
suite_dir=docs/codex-device-audit/commercial/service
study_dir=$(mktemp -d)
python3 -B "$suite_dir/sustained.py" --baseline "$work_dir/B" --candidate "$PWD" --output "$study_dir/run"
cat "$study_dir/run/candidate/windows.jsonl"
```

`windows.jsonl` 首行是启动样本，随后每个窗口有一行请求计数和一行资源采样。`latencies-ns.jsonl.gz` 每行对应一个窗口，按计划时隙顺序记录纳秒，零表示跳过，负数表示请求失败。百分位从已发出的请求按最近秩法计算。每版使用同一套公开 URL、凭证和负载。六区组实验另测不设目标速率时的吞吐。[六区组原始数据](paired-evidence.tar.gz)

下列命令从归档独立复算十二个窗口的计数、上游发送数和三个分位数，可在同一 shell 运行。

```sh
mkdir "$study_dir/archived"
tar -xzf "$suite_dir/sustained-evidence.tar.gz" -C "$study_dir/archived"
python3 - "$study_dir/archived" <<'PY'
import gzip, json, sys
from pathlib import Path

for version in ("baseline", "candidate"):
    run = Path(sys.argv[1]) / version
    assert (run / "exit.txt").read_text().strip() == "0"
    rows = [json.loads(line) for line in (run / "windows.jsonl").read_text().splitlines()]
    windows = [r for r in rows if r["phase"] == "window"]
    with gzip.open(run / "latencies-ns.jsonl.gz", "rt") as f:
        samples = [json.loads(line) for line in f]
    assert len(windows) == len(samples) == 6
    for row, ns in zip(windows, samples):
        sent = sorted(abs(t) for t in ns if t)
        assert len(ns) == 6000 and len(sent) == row["attempts"] == row["upstream"]
        assert ns.count(0) == row["skipped_slots"] and sum(t < 0 for t in ns) == row["errors"] == 0
        for p in (50, 95, 99):
            assert sent[(p * len(sent) + 99) // 100 - 1] == row[f"p{p}_ns"]
    print(version, sum(row["attempts"] for row in windows))
PY
```
