# 第五轮 HTTP 六对短负载

六对基线 B / 候选 C 在 WS 试验结束后串行运行。每版每模式 384 个请求，共 **2,304 个 HTTP 请求，0 个错误，0 次新增 WS 握手**。inject 的六对 p95 和 p99 均下降，吞吐五对上升。off 的 p99 有四对上升，device 为三对。首次服务验证中 C 与全仓测试同时运行，其三条单次短测独立保留。[原始短测与离线比较器](http-evidence.tar.gz) · [首次真实服务与负载](service.md)

## 吞吐与延迟

每次启动独立容器，Apple M6、macOS 27.2.1、Go 1.27.1 darwin/arm64 交叉编译 Linux/arm64。容器分配 2 CPU、768 MiB，服务进程使用 `GOMAXPROCS=2`。试验对内的版本次序交替（B、C 或 C、B），每个进程内模式固定依次为 off、device、inject。每模式 4 个并发，经公开接口发送 4 波、共 64 笔无工具请求。每波后读进程样本，吞吐分母包含采样时间。同一对内相邻两次运行的服务二进制及整个探针均使用本轮冻结的 B/C 指纹，12 个探针均 PASS，六对采集命令退出 0。[负载实现](../service/service_test.go) · [构建参数](../service/run.sh) · [源码指纹](sources.json)

B 和 C 两列各取六次的中位数。配对变化先对每对计算 `100 × (C/B − 1)`，再取六个百分比的中位数和范围。最后一列统一计数 C 数值较大的次数。每组延迟按照 64 笔的实际耗时排序，p95 为第 61 笔，p99 为该组最大值。[全部六对原值和计算程序](http-evidence.tar.gz)

| 模式 | 指标 | B 中位数 | C 中位数 | 配对变化中位数 | 配对最小至最大 | C 数值较大 |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| off | 请求/秒 | 1,142.9 | 957.3 | -1.6% | -30.5% 至 +52.9% | 3/6 |
| off | p50 ms | 2.997 | 3.296 | +1.9% | -40.8% 至 +26.5% | 3/6 |
| off | p95 ms | 5.749 | 6.878 | +16.9% | -55.9% 至 +94.6% | 4/6 |
| off | p99 ms | 7.525 | 8.734 | +25.7% | -39.1% 至 +119.7% | 4/6 |
| device | 请求/秒 | 1,060.8 | 835.4 | -1.8% | -39.7% 至 +63.8% | 3/6 |
| device | p50 ms | 3.203 | 3.268 | -1.8% | -30.0% 至 +17.9% | 3/6 |
| device | p95 ms | 5.961 | 8.830 | +24.3% | -44.4% 至 +216.4% | 4/6 |
| device | p99 ms | 6.873 | 12.230 | +32.7% | -28.3% 至 +165.8% | 3/6 |
| inject | 请求/秒 | 970.6 | 1,199.0 | +12.7% | -4.7% 至 +97.3% | 5/6 |
| inject | p50 ms | 3.157 | 3.004 | -6.1% | -32.9% 至 +1.1% | 1/6 |
| inject | p95 ms | 8.123 | 4.827 | -24.9% | -61.7% 至 -5.6% | 0/6 |
| inject | p99 ms | 11.643 | 5.756 | -44.8% | -69.6% 至 -14.1% | 0/6 |

off、device 的吞吐均各有三对上升、三对下降。inject 的配对 p99 中位变化为 −44.8%，六次变化从 −69.6% 到 −14.1%。两版吞吐在后几对均可见较大的跨轮波动，原始记录保留了版本运行顺序与各对值。这一输入的采样量支持比较各短测的观测方向，长期尾延迟仍需更长的同负载数据。

## 资源采样

每版每模式有 30 个采样点（6 次 × 每次开始和四波后各一次），总计 180 点。表内为全部采样的实测范围。每次进程顺序执行三种模式，单个模式的 RSS 同时包含先前阶段累积的内存。每次开始与结束的 RSS 差值也保存在包内 `results.json`。

| 模式 | B VmRSS KiB | C VmRSS KiB | B goroutine | C goroutine |
| --- | ---: | ---: | ---: | ---: |
| off | 62,696–69,940 | 62,048–69,936 | 45–47 | 45–46 |
| device | 69,936–76,604 | 68,480–78,736 | 46 | 46–47 |
| inject | 76,480–83,052 | 76,472–82,816 | 46–47 | 46–47 |

## 离线复核与重跑

归档保留 12 次各自的原始 `load.jsonl`、`test.log` 和 `build.sha256`，以及原始文件写完时间所核对的串行次序、比较程序及结果。文件 SHA-256 为 `342062e2ac4f0688baa8ba70518bd5089e9352cbfb8294bc3acd3a46cb0c3c96`。解包后可执行下列命令复算 36 组结果。[六对 HTTP 证据](http-evidence.tar.gz)

```sh
set -eu
suite=docs/codex-device-audit/round5
trial=$(mktemp -d)
mkdir "$trial/saved"
tar -xzf "$suite/http-evidence.tar.gz" -C "$trial/saved"
(cd "$trial/saved" && shasum -a 256 -c SHA256SUMS && python3 -B verify.py)
```

实际重跑可在同一 shell 还原两个源码副本，沿之前的版本次序执行。矩阵默认编译参数会将源码目录计入二进制指纹。新运行的 `--replay` 会分别锁定两个新服务指纹和共同探针，检查同版六次的构建一致性并输出新统计。临时结果核对完可删除 `$trial`。[还原补丁与源文件清单](README.md#重建与回退) · [容器运行器](../service/run.sh)

```sh
mkdir "$trial/B" "$trial/http"
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial/B"
gzip -dc "$suite/baseline-go.patch.gz" | (cd "$trial/B" && git apply -)
cp -R "$trial/B" "$trial/C"
gzip -dc "$suite/candidate-go.patch.gz" | (cd "$trial/C" && git apply -)
export CPA_AUDIT_IMAGE=sha256:44a6f7553c8c781e866bff55925265f24b20949ef5bfc318aa3280c90ee499d5
for pair in 1 2 3 4 5 6; do
  case "$pair" in 1|3|5) set -- B C ;; *) set -- C B ;; esac
  for version in "$@"; do
    sh docs/codex-device-audit/service/run.sh "$trial/$version" "$trial/http/$pair-$version" matrix
  done
done
python3 -B "$trial/saved/verify.py" --replay "$trial/http" > "$trial/replayed.json"
```
