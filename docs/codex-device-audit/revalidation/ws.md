# 本轮 WS 重新验证

本轮基线是 `/Users/ceng/Downloads/CPA-session-full-review-20261130/baseline` 中冻结的工作树，含开工时已有的 session/full 实现；不是仅有同一 HEAD 的干净检出。最终候选由 `/Users/ceng/Downloads/CPA-session-full-review-20261130/candidate-final` 的冻结副本重建。原始本轮证据在 `/Users/ceng/Downloads/CPA-session-full-review-20261130/ws`。没有将 `convergence/ws` 中历史红灯当成本轮起点。

## 源码复核与接收端

同步 Execute 与流式 ExecuteStream 已共用 `prepareCodexWebsocketIdentity`；在 translator 和缓存预填之前捕获的 logical turn 通过请求连续性上下文复用。已验证的父 response 只继承原始根，新业务帧保持自己的 turn 和时间。物理握手比较最终稳定身份，只有第一帧还校验 turn 与时间；首帧后正常轮次不因 turn 变化重拨。注册归属、实际 socket 与 response ledger 是续接和控制边界，公开 S/T 不作为执行键。

固定起点的 `baseline-suite.log` 中 226 个顶层 WS、duplex、reasoning replay、instructions 与控制测试全部通过。此次没有确认需要新增 WS 生产修改，已有用户修改保留。

| 本轮样本 | 起点 | 候选 | 证据性质 |
|---|---|---|---|
| session/full × 同步/流式，两次请求，第二次用第一次实际 response ID | 每组 1 socket、2 帧；头/体一致；新 turn 正常保留 | 同起点 | 本机回环接收端 |
| 101 已发但没有业务首帧 | 新 turn 替换空 socket；之后两轮复用新 socket | 同起点 | 本机回环接收端 |
| 426 退回 HTTP | 同一匿名逻辑轮 T、turn、时间和显式 request ID 保持 | 同起点 | 本机回环接收端 |
| 公开下游 WS 转上游 HTTP SSE，真实回执续接与新原始根 | 续接保留 T，新根改变 T；turn 分别保留 | 同起点 | 实际公共 handler + 本机接收端 |
| foreign response、错 caller、已丢失连接 | 续接拒绝且没有上游发送；独立新调用新建 socket | 同起点 | 接收端与局部控制测试 |
| 新增并发回归：session/full × 同/不同 caller × 同步/流式 | 8 组通过 | 8 组通过 | 同一新探针经 Go overlay 加入冻结基线 |

新增 `TestCodexConvergedWebsocketConcurrentExecutions` 同时运行两次独立执行，原始 session/thread/call_id 完全相同。接收端给不同连接发不同 response ID 和工具回执，下一轮使用执行器真实返回的回执。每组只接收 4 个合法帧、建立 2 条连接，两次跨连接 response 引用在 CPA 内拒绝。session 在不同 caller 下 T 不同，同 caller 下 T 相同；full 中 S/T 相同仍保有两份执行。接收端逐字比较自己的工具结果；探针另比较最终返回的工具回执。调用方值是已认证后的内部 scope 夹具，HTTP key 认证和公开控制协议由主服务矩阵另行覆盖。

## 检查过程记录

最初新探针将原生同步 Execute 的 `response.completed` envelope 当作裸 response，四个同步子用例失败。修正探针解析后通过；原记录为 `concurrent-probe-envelope-error.log`，不算产品缺陷。

最初 race 夹具把同一个可变 `*Auth` 指针并发交给两个直接 SDK 调用，触发现有 usage reporter 的 `Auth.EnsureIndex` 写竞争，记录为 `concurrent-shared-auth-race.log`。Manager 的真实选择路径为每次执行提供独立凭据 snapshot；最终探针也在每次 invoke 使用 `auth.Clone()`，保留相同的凭据身份和来源。此次没有扩大修改通用 `Auth`；直接 SDK 复用同一可变指针的通用并发行为不在本测试承诺内。最终两版都以三次 race 重复验证。

最终候选两包定向 race 在 `final-race.log`，新增探针起点/最终候选的三次 race 在 `baseline-concurrent-race.log` / `final-concurrent-race.log`。最终两版完整短复现与并发接收端日志是 `baseline-final-receivers.log` / `candidate-final-receivers.log`。当前结论只覆盖本地接收端、所列 Go 回归与受测公共 handler；不说明真实上游接入或公网延迟。

## 最终构建

`final-build.json` 记录源码目录、总源码清单摘要、所有生产 Go 源码的聚合摘要、测试二进制、探针和构建参数。起点的 overlay 仅加入本轮并发测试，产品源码保持冻结。构建使用 `GOPROXY=off GOMAXPROCS=2 go test -c -p 1 -mod=readonly -vet=off -trimpath -buildvcs=false`，Go 为 1.27.1 darwin/arm64。

- 起点测试二进制 SHA-256：`2cb85d8b63affdeeb4ec3846a56d5328d52771c95f213663e253da038521acf9`。
- 最终候选测试二进制 SHA-256：`5df91828847e4d2c0c351e71f1e797488bb4fff32f0f607706e4f653ef0b0e38`。

## 等负载 WS 复用

最终基准在主任务确认矩阵、身份服务、全仓检查均停止后运行，HTTP 基准安排在此后。使用上述最终二进制，按起点→候选、候选→起点、起点→候选的顺序，各模式每次 250 个计时轮次，外加 1 个预热轮次。三次指标分别取中位数，完整样本在 `baseline-bench.log`、`candidate-bench.log`，命令和时间在 `final-benchmark-run.json`。

| 模式 / 路径 | 版本 | p50 / p95 / p99 (µs) | bytes/op | allocs/op | 上游发送 / 连接 |
|---|---|---:|---:|---:|---:|
| off | baseline | 44.92 / 121.20 / 307.30 | 247204 | 164 | 251 / 1 |
| off | candidate | 42.92 / 135.00 / 257.00 | 247214 | 164 | 251 / 1 |
| device | baseline | 45.38 / 119.50 / 199.00 | 249420 | 188 | 251 / 1 |
| device | candidate | 46.33 / 110.80 / 189.00 | 249419 | 188 | 251 / 1 |
| session | baseline | 52.58 / 139.80 / 199.40 | 255255 | 258 | 251 / 1 |
| session | candidate | 51.75 / 123.00 / 184.70 | 255254 | 258 | 251 / 1 |
| full | baseline | 53.38 / 135.10 / 225.70 | 255160 | 256 | 251 / 1 |
| full | candidate | 52.54 / 132.30 / 193.20 | 255159 | 256 | 251 / 1 |

所有运行均为 1 次握手、251 个业务帧、0 次重拨；释放由测试清理执行。四模式分配次数逐项相同。off 的 p95 在这组短测中由 121.2 升到 135.0 µs，其他模式的尾延迟中位数下降；本机短回环测试不足以据此推断真实上游性能改善或回归。旧的预先测量单独保存在 `pre-identity-*`，`pre-review-*` 记录后续代码交叉检查前的构建与测试，不混入最终统计。

## 复现与停止

在仓库根执行，下列脚本将探针冻结到新输出目录，经 Go overlay 使用同一探针编译两版，不修改基线源码。

```sh
sh docs/codex-device-audit/revalidation/ws-reproduce.sh \
  /Users/ceng/Downloads/CPA-session-full-review-20261130/baseline \
  /Users/ceng/Downloads/CPA-session-full-ws-rerun
```

脚本运行接收端短复现、并发回归、三次 race 及交错三次 250 轮基准。测试自己关闭所有回环服务和 socket；没有驻留服务需要停止。中止正在执行的脚本或测试进程即可停止该次运行。
