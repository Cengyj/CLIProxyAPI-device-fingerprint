# Codex WS 接收端验收

基线取自干净工作树 `371ad7f58ba59c9636e6ad46e8a611ad07c340ac`。在快照中加入 WS 接收、HTTP 压缩与凭据重选探针，以及两个相同的负载夹具。基线快照略过三个使用新增私有 API 的单测，接收端用例保留原样。两份 Go 测试可执行文件的 SHA-256、实际源路径和夹具 SHA-256 见 [probes.sha256](probes.sha256)。Go 1.27.1，darwin/arm64，构建参数为 `GOPROXY=off GOMAXPROCS=2 go test -c -p 1 -mod=readonly -vet=off -trimpath -buildvcs=false`。接收端仅监听随机回环端口，用合成文件凭据。测试返回即关闭 listener 与 socket。

| 探针 | 本轮基线 | 冻结候选 | 接收证据 |
|---|---|---|---|
| SDK Execute / ExecuteStream，各走 session 和 full。第一帧的平级、正文 turn、头、头 turn 故意冲突。第二帧提交实际返回的 response ID 和新输入 | 四组均失败。同步保留入站 turn 身份，流式重算续接帧标识；首帧握手 turn 与帧内 turn 不一致 | 四组共 8 帧。每组只拨一次，同一 member/caller/root 下同步与流式逐值相等。续接稳定，轮次 ID 独立 | [基线](baseline-receiver.log) · [候选](candidate-receiver.log) |
| 公开下游 WS → 上游 HTTP SSE，实际回执续接和独立新根 | 三次上游发送均缺少收敛的独立 thread 头 | 第一、二帧用同一 T，独立新根用新的 T。各轮保留自己的 turn ID，接收端正文与完整终态可复查 | [基线](baseline-public-http.log) · [候选](candidate-public-http.log) |
| 无 manager 上下文的 SDK，服务先拒绝 WS upgrade 为 426，再接收 HTTP | 同步、流式均失败 | 两个入口都收到 upgrade 和一次 HTTP。匿名 T、window、头 turn、开始时间及显式 request ID 在同轮两次尝试中相同 | [基线](baseline-426.log) · [候选](candidate-426.log) |
| 保留已经返回 101 且尚无业务帧的 socket，随后发送新的 turn，再发送第三轮 | 第二轮仍沿用第一轮的 101 | 第二轮实际新拨号，首帧与新握手匹配；第三轮仍在第二条连接，保留第三轮 turn | [基线](baseline-101.log) · [候选](candidate-101.log) |
| 外部 full 会话共享，实际执行按 caller/response/连接归属控制 | 基线 receiver 仅验证上述四项 | 合格模式下未知目标、不同 caller、空 caller 在专属控制检查被拒绝。另一调用方／未知 response／丢失连接的续接没有发送帧；新的独立调用实际拨第二条连接。公开双 key 四 socket 的工具/中断实验见服务验收 | [定向状态](candidate-test-status.log) · [服务证据](../service) |

物理连接先绑定实际 101 声明的稳定字段和凭据注册。业务首帧还核对已发握手 turn ID 与时间；后续轮次允许改变这两个字段。活跃 duplex 保留其物理策略。独立选凭据的调用按当前注册及配置重新计算。控制帧更新允许的现有字段并验证目标归属。缺少已认证作用域的 SDK 调用独立分配原始根，使用同一个 execution 字符串不能证明调用方身份。

服务仅在每条物理连接内保留最近 64 个 response 的根摘要。只有一个根时还能根据已有 terminal/active response 记录证明旧回执。若一条连接实际承载多个根，超出保留窗口的回执没有足够归属证据时走 replay-required。公开 WS→HTTP 的 transcript fallback 仅继承可核对的本连接上一实际回执，或可验证的隐式 append。公开其他 provider 入口由原有路由选取，在本轮用 xAI 的增量 WS 回归验证。

复现时从 CPA 根目录执行下列命令。输出目录必须尚不存在。脚本在指定目录保存基线源快照、两个具名可执行探针、逐组接收日志和每轮基准统计。执行阶段仅监听随机回环端口。

```sh
docs/codex-device-audit/convergence/ws/reproduce.sh /tmp/cpa-ws-receivers-new
```

本轮最终具名探针保存在 `/Users/ceng/Downloads/CPA-session-full-20261130.Miyb4f/verification/ws-bin/`。单次接收试验与 benchmark 的监听进程会随测试退出；无需在本机另行关闭部署。相同版本的 HTTP 正常请求与 415 回退成本见[同负载 HTTP 测量](../checks/http-performance.md)。

## 同负载物理复用

每个模式、每个可执行文件均跑三次 250 轮的同步 Execute，固定 Go 并行度为 2。版本顺序交替为基线→候选、候选→基线、基线→候选。每次先做一个 warm-up。接收端逐次断言共 251 个 create 帧且只有一次 101。下表列三次测量的中位数；分位数按一次试验内部的往返延迟计算。分配包含执行器、WS 客户端和同进程 loopback peer。

| 模式 / 路径 | 版本 | p50 / p95 / p99 (µs) | bytes/op | allocs/op | 上游发送 / 连接 |
|---|---|---:|---:|---:|---:|
| off | baseline | 101.20 / 477.10 / 1491.00 | 246965 | 162 | 251 / 1 |
| off | candidate | 95.83 / 242.00 / 424.80 | 247202 | 164 | 251 / 1 |
| device | baseline | 103.10 / 297.70 / 887.20 | 249169 | 186 | 251 / 1 |
| device | candidate | 100.50 / 223.80 / 353.20 | 249410 | 188 | 251 / 1 |
| session | baseline | 101.90 / 277.60 / 772.80 | 249171 | 186 | 251 / 1 |
| session | candidate | 114.60 / 298.60 / 433.40 | 255257 | 258 | 251 / 1 |
| full | baseline | 87.83 / 241.00 / 382.60 | 249175 | 186 | 251 / 1 |
| full | candidate | 111.80 / 277.80 / 386.50 | 255157 | 256 | 251 / 1 |

原始数据包含每个 trial 的 ns/op 与三个延迟分位。每次试验都复用了同一 socket。这组数据包含本机执行器完整往返和同机接收开销。主机同时运行其他编译与系统进程，尤其是 p99 会随负载波动。公共 API 吞吐和上线延迟需要在对应部署上测量。[基线](baseline-bench.log) · [候选](candidate-bench.log)

最终候选的 8 个执行器测试和 1 个公开 xAI 原生 WS 续接回归均连续两次通过 race。早期并行编译因同机资源争用主动终止，最终用 `GOMAXPROCS=2 -p 1` 串行编译。[测试摘要](race-summary.txt)
