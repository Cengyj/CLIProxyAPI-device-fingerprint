# Codex session/full：固定工作树重新验收

本轮基线为 2026-11-30 开工时的实际工作树，HEAD 为 `371ad7f58ba59c9636e6ad46e8a611ad07c340ac`，但已有 28 个跟踪文件修改及一批未跟踪实现、测试和旧报告。所有既有修改均保留。不能以干净 HEAD 或 17:25 实验的二进制代替本轮起点。

证据根目录：`/Users/ceng/Downloads/CPA-session-full-review-20261130`。`starting-tree.json`、`starting-status.txt`、`starting.diff` 固定起点；`candidate-final-tree.json` 固定本轮最终构建输入。两份完整源码分别在 `baseline/`、`candidate-final/`；交叉审查前的中间候选另存为 `candidate/`，其证据没有被覆盖。已有部署的实际运行二进制、镜像和启动信息在 `matrix/existing-services.json`；本轮没有改动或停止这些部署。

验收文档在源码冻结后补全；结束时所有生产 Go 文件、测试及模块文件与最终副本再次核对一致，记录为 `final-go-source-verification.json`。本轮相对起点新增修改的生产文件只有 `internal/runtime/executor/codex_logical_turn.go`、`internal/runtime/executor/helps/codex_device_fingerprint.go`、`internal/runtime/executor/helps/codex_device_fingerprint_session.go`。

## 本轮修复与已有正确行为

| 项目 | 固定起点实收 | 本轮结果与修改范围 |
|---|---|---|
| 普通 Responses 头、正文平级和两个 turn 故意冲突 | 三成员四模式 1,200 轮已满足 S/T/W 合同；不是旧报告的 0/150 | 保留既有实现，重跑同输入矩阵、管理员规则和字段逐值比较。 |
| WS 同步/流式首帧，再用真实 response ID 续接 | 通过，首帧一致且后续 turn 不引起重拨 | 保留既有实现；追加同/异 caller、相同原始标识与 call_id 的两个并发执行回归。 |
| zstd 被拒后发送明文 | 通过，同轮定稿正文、两个 turn、时间和显式 request ID 均一致 | 保留既有实现；重跑接收端和最终 filter 检查。 |
| Chat 的 `conversation` 与显式 `prompt_cache_key` 并存，或 `conversation_id` 与 `metadata.user_id` 并存 | JSON、SSE 各三轮得到三个 T；重复缓存字段也会遮蔽根 | `codex_logical_turn.go` 在私有视图中排除遮蔽会话的缓存、账号字段的全部重复项，再提取原始根。实际出站缓存键、重复字段的原处理语义及其他 provider 不变。最终接收端覆盖三种形状共 18 轮。 |
| 文件合成后清除成员或套餐信息，保留旧 ID token/属性 | 已有 `TestCodexSessionPersonalBearerPlanOnWire` 在本轮全仓测试失败；旧声明可能生成 S，当前 bearer 证明的成员反而降级 | 两个 fingerprint helper 文件分开读取公开主体与安装恢复提示。显式冲突降级；已清除的旧提示不再证明主体；当前授权仍能证明成员。52 轮/版实收验证 off/device 与所有安装值逐值相同。 |

`docs/codex-device-audit/convergence` 是开工前已有的历史资料，本轮没有重写其证据。17:25 实验仅用于找输入形状，file-scope 报告用于理解来源和注册边界。本轮所有通过、失败与二进制身份由本目录及上述新证据路径确定。

最终 CPA 与 sub2api 各 1,200 轮，硬断言失败为0；另重跑起点1,200轮。普通 Responses 的1,200条候选与起点报文逐字段相同，证明这部分已有正确实现被保留。device/session/full 各模式每成员的安装出现/不同值数为100/1、100/1、50/1、50/1；session 为1个S、20个T，full 为同一S且T=S。session/full 各模式的三成员两处turn的session/thread一致性分别为150/150。

最终全仓110包通过、28包无测试；商业检查九项退出码均为0。全仓额外vet仍有两项起点既存告警，16个条件skip也按原样列出。[检查、失败及未运行清单](checks.md)

## 实现边界

现有生产实现已经把公开 S、原始逻辑根、内部执行归属和缓存分区分开。S 来自可证明的账号或工作区成员，与 installation、下游 key 和原会话无关；session 的 T 包含已认证 caller 和原始根，full 的 T=S。两个模式同主体 S 逐值相同。缺少可靠主体时仅保留 device 能力；无认证 caller 或无会话标识的新请求只承诺本次调用内的临时根。

同一发送尝试共享已准备的身份，payload 最终规则和凭据/模型头规则保留原优先级。压缩回退使用定稿结果；重选凭据重新派生身份。WS 仅以实际发送的稳定握手字段和注册归属绑定连接，turn 与时间只额外参与首帧匹配。内部工具、reasoning、指令及控制仍按 caller、原始根、执行实例、注册和 socket 约束。

更换接入凭据导致认证 scope 改变时，session 的 T 可能改变。完整载体表、写入/补缺限制及全局/文件优先级见[功能文档](../../codex-device-fingerprint.md)。公开 S/T 相同不授予跨执行访问权。

## 证据与复现

- [三成员主矩阵、参考项目、管理配置与异常入口](matrix.md)。每个项目每个模式每成员 20 段五轮对话，后续输入使用上轮真实助手回执。每个版本和项目均与自己的 off 逐值配对。
- [可靠主体、清除/冲突与精确 JSON 载体](identity.md)。区分文件合成的接收端证据与 helper 定向测试。
- [WS、并发执行、真实续接与控制](ws.md)。区分 SDK 执行器、公开 handler 和完整独立服务。
- [隔离服务复核](service.md)：`service/` 保存 `docs/codex-device-audit/service/run.sh` 的 scope、isolation、callers 两版本原始结果与比较。
- [HTTP、回退与 Chat 来源性能](http.md)：`http/` 保存首次红绿、415/503及race；`http-final/` 保存最终双版本探针和三次等负载结果。128KiB且带缓存的Chat来源提取增加约22.5µs、140,752字节和12次分配，原始正文保持不变。
- [质量检查](checks.md)：`checks/` 保存起点全仓与候选 `commercial/verify.sh` 原始日志、状态及构建摘要。

所有测试只使用合成文件 OAuth 和实验 key。服务实验的接收端使用 `network=none` 容器回环，其他实验进程共享该隔离网络命名空间；没有修改主机 DNS、根证书或参考项目，也没有公网登录或刷新。

在 CPA 根目录运行，输出目录必须是新的：

```sh
base=/Users/ceng/Downloads/CPA-session-full-review-20261130/baseline
sh docs/codex-device-audit/revalidation/http-reproduce.sh "$base" /tmp/cpa-http-recheck
sh docs/codex-device-audit/revalidation/ws-reproduce.sh "$base" /tmp/cpa-ws-recheck
GOFLAGS=-p=2 GOPROXY=off GOMAXPROCS=2 \
  sh docs/codex-device-audit/commercial/verify.sh /tmp/cpa-commercial-recheck
```

完整部署命令和停止命令见矩阵说明。Go 接收端测试退出时自行关闭 listener/socket；`service/run.sh` 使用 `docker run --rm`，结束时移除容器。

本轮所有实验服务已经停止，既有部署仍在原处运行。最终 Linux 矩阵服务为 `matrix/candidate-final-build/server`（准确路径及构建参数以该目录的 `build.json` 为准）；本机可执行文件是 `bin/cli-proxy-api`。这些路径均相对证据根目录。最终脱敏包为 `matrix/final-evidence/wire.tar.gz`，SHA-256：`2120862185159d853a17629e696a63c997e0a84dab99159b111bd71998b01e7a`。

真实上游的接受情况、缓存命中率、计费和公网延迟没有验证。本轮回环性能不能代替生产容量测试。直接 SDK 同时共享可变 `*Auth` 指针会触发已有 `EnsureIndex` 写竞争；生产 Manager 每次选择提供独立 snapshot，本轮执行隔离回归按该实际边界运行，未扩大修改共享 Auth 层。
