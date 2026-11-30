# 第四轮 inject 尾延迟复核

第四轮使用每次 1,024 个工具往返的短负载，原始 12 对中有 7 对候选的 p99 更高，同对差值 C−B 的中位数为 **+0.182 ms**。第五轮保存的历史复验让相同的两个服务二进制各跑六次，每次扩大到 8,192 个往返。只有 2 对的候选 p99 更高，同对差值中位数为 **−0.239 ms**。两个采样长度给出了不同方向，现有测量不足以判定这两个版本之间有持续的 inject 尾延迟回归或收益。[第四轮短负载](../round4/ws-load.md) · [历史复验原始样本](historical-evidence.tar.gz)

复验 B 的服务 SHA-256 为 `2bb535e652e14cb0acc674850a8b785f9db21ec38888abf0c8f091c200eab9c1`，C 为 `8b8e7ae4dd0ff792faacbc68b19cd1748f11befdc56f1bd6a71e23b56c9260a4`，分别与第四轮的服务哈希相同。较长负载使用加了逐窗时间和 CPU 采样的探针，12 次运行的探针哈希均为 `85f07ec768ee52e47b24ec7a445be6cbf4066a77d47e5dab18bda33b734c8419`。全部使用同一 Linux/arm64 离线容器镜像、两核配额、768 MiB 内存和合成凭证。[构建指纹和逐次结果](historical-tail.json) · [探针](../service/ws_load_test.go)

每次运行有四条连接，每条先预热 64 个工具往返，再测 16 个窗口，每窗每连接 128 个。每个往返在同一连接上取得实际 response ID 和 call ID 后回传工具结果，产生两帧。12 次合计 98,304 个计量往返、196,608 个上游业务帧。接收端、服务日志计数和逐连接时间顺序均通过校验，每次运行握手 4 次，关闭后已建立的上游连接均为 0。[复算与完整性检查](tail.py)

| 配对 | 实际先后 | B p99，ms | C p99，ms | C−B，ms |
| ---: | :---: | ---: | ---: | ---: |
| 1 | B、C | 1.621 | 1.456 | −0.165 |
| 2 | C、B | 1.547 | 2.112 | +0.566 |
| 3 | B、C | 1.463 | 2.018 | +0.555 |
| 4 | C、B | 10.661 | 1.408 | −9.253 |
| 5 | B、C | 1.789 | 1.476 | −0.313 |
| 6 | C、B | 27.139 | 2.149 | −24.990 |

表中每个 p99 均由同一次运行的 8,192 个样本按最近秩计算。若分别取两列的六次中位数，B 为 1.705 ms、C 为 1.747 ms。这个统计量与逐对相减后取中位数的 −0.239 ms 口径不同。192 个计量窗中有 16 个用时超过 150 ms，均集中在第 4、第 6 对的 B，最长的 C 窗口为 143.719 ms。全部窗口纳入了上述统计。[逐次汇总](historical-tail.json) · [逐窗记录](historical-evidence.tar.gz)

**最慢的是第 6 对 B 的第 9 窗**。512 个往返耗时 1,738.721 ms，窗内 p99 为 68.458 ms，最长一次为 107.074 ms。按各连接保存的起止偏移，从第 826.931 ms 到第 863.530 ms，四条连接各有一个尚未结束的往返。在此窗的 17 个 CPU 配额周期中，cgroup 记录 0 次节流、0 µs 节流时间，共用 CPU 1,173.276 ms，折合平均 0.675 核。CPU PSI 的 some 和 full 增量分别为 8.391 和 7.803 ms。同对 C 的第 9 窗仅耗时 87.502 ms，记录了 23.576 ms 节流。最慢窗的长耗时无法由该容器的 CPU 配额节流解释。PSI 只记录容器内可运行任务等待 CPU 的时间，现有数据无法把剩余延迟分配到 CPA、探针、I/O 或宿主调度。[逐窗 CPU、PSI 与连接时序](historical-evidence.tar.gz)

在仓库根目录执行以下离线复算。归档内 80 个文件的 SHA-256 均已核对，生成的汇总与保留 JSON 逐字节相同。

```sh
suite=docs/codex-device-audit/round5
trial=$(mktemp -d)
tar -xzf "$suite/historical-evidence.tar.gz" -C "$trial"
(cd "$trial" && shasum -a 256 -c SHA256SUMS)
python3 -B "$suite/tail.py" "$trial" --historical | cmp - "$suite/historical-tail.json"
python3 - "$trial" <<'PY'
import json, sys
from pathlib import Path
root = Path(sys.argv[1])
windows = [(r["elapsed_ns"], path.parent, r) for path in root.glob("*-*/ws-windows.jsonl")
           for r in map(json.loads, path.read_text().splitlines()) if r["wave"]]
elapsed, run, window = max(windows, key=lambda row: row[0])
samples = next(r["exchange_ns"] for r in map(json.loads, (run/"ws-load.jsonl").read_text().splitlines())
               if r["wave"] == window["wave"])
print(run.name, window["wave"], elapsed / 1e6, sorted(samples)[(len(samples)*99 + 99)//100 - 1] / 1e6,
      max(samples) / 1e6, window["cgroup_cpu"], window["cpu_pressure_us"])
PY
```
