# 实际 CPA 双向 WebSocket 服务的工具往返

最终服务开启 `response-steering`，四个独立客户端通过公开 WS URL 和同一测试 API key 进入 handler、Manager、Codex executor。每个会话先提交完整输入，由上游签发 response ID 和 call ID，再经同一连接回传对应工具结果。两笔请求构成一次计量的工具往返。接收端逐帧断言成员、设备字段、会话和 parent/call，客户端核对收到的消息类型。在任一波中出现多余握手、上下文错配、帧数错误或请求失败，探针即失败。[服务探针](../service/ws_load_test.go) · [接收端和公开协议](service.md)

基线 B 和最终 C 在同一 Apple M6 上编译，Go 1.27.1，Linux/arm64 容器，两核、768 MiB，CPA 的 GOMAXPROCS=2。B 服务 SHA-256 为 `2bb535e652e14cb0acc674850a8b785f9db21ec38888abf0c8f091c200eab9c1`，C 为 `8b8e7ae4dd0ff792faacbc68b19cd1748f11befdc56f1bd6a71e23b56c9260a4`，与多账号服务验收的可复现构建一致。两版共用相同的探针和离线镜像。容器以 `--network none` 启动，合成凭证只发送至容器自己的回环 TLS 接收端。[启动与隔离](../service/run.sh) · [构建指纹](service-runs.json)

每种模式每次使用独立的服务进程，每条连接预热 8 次工具往返，再运行四波，每波每条连接 64 次。每个进程计量 1,024 个完整往返、2,048 个上游业务帧。三种模式取全部六种排列，B/C 先后在相邻配对里交替。第一次六对出现明显慢窗后，用同一源码、探针、配额和输入再运行六对，每一对颠倒 B/C 先后。共 72 个服务进程、**147,456 个计量帧**；计入预热共 152,064 帧。探针和实际双向转发日志的计数均相符，已发请求错误为 0。每进程的四条连接均只握手一次，额外重拨为 0。关闭四条下游连接后，72 次内核检查都从 4 条已建立的上游连接变为 0。[正序原始样本、日志和 profile](ws-paired-evidence.tar.gz) · [反序原始样本、日志和 profile](ws-reverse-evidence.tar.gz)

| 六对的版本次序 | 模式 | 业务帧/秒 B → C | 完整工具往返 p50 / p95 / p99 毫秒，B → C | 同对吞吐变化中位数 |
| --- | --- | ---: | --- | ---: |
| 第一组 | off | 12,877 → 12,799 | 0.526 / 1.035 / 1.490 → 0.521 / 1.014 / 1.443 | +0.2% |
| 第一组 | device | 11,518 → 12,491 | 0.578 / 1.243 / 1.823 → 0.536 / 1.042 / 1.354 | +8.7% |
| 第一组 | device + inject | 11,903 → 12,223 | 0.560 / 1.131 / 1.575 → 0.558 / 1.079 / 1.653 | +1.9% |
| 颠倒先后 | off | 13,021 → 12,982 | 0.520 / 1.010 / 1.356 → 0.515 / 1.002 / 1.305 | −0.3% |
| 颠倒先后 | device | 12,301 → 12,163 | 0.548 / 1.058 / 1.347 → 0.551 / 1.081 / 1.632 | −1.9% |
| 颠倒先后 | device + inject | 12,197 → 12,300 | 0.564 / 1.096 / 1.473 → 0.546 / 1.066 / 2.060 | +1.8% |

吞吐取四波总帧数除以四波实际墙钟总时长；每次运行用最近秩取延迟分位。表中按版本取六次运行的中位数，最右列按同一对的 C/B 算变化再取中位数。每次运行有 1,024 个样本，p99 受最慢约 11 次往返影响。第一组第 3 对 B 的 off、inject 各有连续四个慢窗，每窗 219–336、469–702 毫秒，同期各自的 CPU 配额节流增量均为零。保留了这些样本；现有观测无法将慢窗归因到具体宿主任务。第二组没有超过 150 毫秒的计量窗。[各对变化和 CPU 采样](ws-load.json) · [颠倒版本顺序后的结果](ws-load-reverse.json)

device 单独启用时，两组的服务吞吐和 p99 变化方向均反转。inject 启用时，两组吞吐略增；两组 p99 的六次中位数均上升，第二组高 0.587 毫秒。12 对中有 7 对 inject 的候选 p99 更高，同一对的 p99 差值中位数为 +0.182 毫秒。局部优化降低了确定可测的分配，端到端尾延迟仍是要继续观测的指标。第三轮另有三分钟定速 HTTP 大小混合流量，这是另一种负载。[状态检查基准](auth-check.md) · [载体基准](carriers.md) · [定速 HTTP 对照](../round3/sustained.md)

### 稳态与关停

两组测量中，B/C 每波活跃 goroutine 数都为 89。每组第一对在建立连接前、负载结束且连接仍活跃时、关闭连接后三次分别抓了强制 GC 的堆快照。两版在全部三种模式的这三个观察点均为 **45 → 89 → 45 个 goroutine**。最终 C 的 inject 两次 GC 后 HeapAlloc 分别为 8.16 → 10.29 → 8.73 MiB，9.24 → 10.39 → 8.78 MiB。两组 C 的 inject 各波、GC 前 VmRSS 范围分别为 47,460–70,356 KiB、51,648–70,704 KiB。每个 mode 共 5 个波次采样，RSS 及堆的瞬时峰值可能处于采样点之间。会话内长历史对既有终态响应 ID 表的影响另用 1,024 个连续 parent 验证。[精确堆样本随原始归档提供](ws-reverse-evidence.tar.gz) · [长会话资源检查](transport.md)

### 重放与离线复算

从仓库根目录按主报告还原 B，并设置试验目录 `trial`。只复算归档无需 Docker。

```sh
suite=docs/codex-device-audit/round4
mkdir "$trial/paired" "$trial/reverse"
tar -xzf "$suite/ws-paired-evidence.tar.gz" -C "$trial/paired"
tar -xzf "$suite/ws-reverse-evidence.tar.gz" -C "$trial/reverse"
(cd "$trial/paired" && shasum -a 256 -c SHA256SUMS)
(cd "$trial/reverse" && shasum -a 256 -c SHA256SUMS)
python3 -B "$suite/ws_load.py" "$trial/paired" | cmp - "$suite/ws-load.json"
python3 -B "$suite/ws_load.py" "$trial/reverse" | cmp - "$suite/ws-load-reverse.json"
```

重新部署时使用新的输出目录。每次服务关闭后容器自动删除，两组都结束后可清理本次临时目录。[基线还原](README.md#重建开启与回退) · [运行器及离线比较器](ws_load.py)

```sh
python3 -B "$suite/ws_load.py" "$trial/new-paired" --baseline "$trial/B" --candidate "$PWD"
python3 -B "$suite/ws_load.py" "$trial/new-reverse" --baseline "$trial/B" --candidate "$PWD" --candidate-first
```
