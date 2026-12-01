# 本轮身份与载体复核

本轮起点是 `/Users/ceng/Downloads/CPA-session-full-review-20261130/baseline` 中冻结的工作树，不能用 HEAD 或旧 convergence 报告代替。冻结时 session/full 的身份和载体实现已经存在。本页记录 2026-11-30 的重新检查，不把此前的修复算作本轮新发现。

`internal/runtime/executor/helps/codex_device_fingerprint_contract_test.go` 增加三组保护；同一测试通过 Go overlay 在冻结起点和当前源码各运行一次，两次均通过。overlay 只增加测试输入，没有修改冻结源码。

随后全仓基线触发了起点已存在的 `TestCodexSessionPersonalBearerPlanOnWire`：合成文件经过真实 synthesizer 和 HTTP executor 后，已清空成员的两个旧 ID token 仍断言同一个 S，冲突的两个套餐别名也断言 S，而能由当次 bearer 证明的新成员却降级。定向重跑和冻结源码重跑都复现了同一失败。

原因是安装解析为维持 device 既有行为，会读取旧 ID token 和 synthesizer 投影到 Attributes 的套餐。公开 S 直接复用此中间结果，未能区分“安装补缺线索”和“当前可靠主体”。修复在 `codex_device_fingerprint_session.go` 单独准备公开身份：先读显式字段，再合并被允许的当前凭据声明；已撤回的成员不借旧 ID token，显式套餐别名冲突降级。`codex_device_fingerprint.go` 将此结果接入 session/full，安装解析、synthesizer 和其他 provider 均未改。

相邻回归还覆盖 canonical `id_token` 或 `plan_type` 显式空值与残留 Attributes 的冲突：原实现和冻结源码失败，修复后保留 installation 并降级公开会话。具体为新增 `TestCodexSessionClearedEvidenceDisownsPlanAttribute`。这个第四组测试与前三组“既有正确实现保护”区分记录。

| 检查 | 本轮结果 | 覆盖边界 |
|---|---|---|
| 原始根与父线程 | 通过 | 正文内父线程、头内父线程在只有子线程时回到同一根；正文平级 session、正文 turn.session 和独立会话头仍按既有固定优先级胜过父线程提示。经验证的续传继承属于执行器和连接层。 |
| 对外统一与内部指令归属 | 通过 | full 的对外 S/T 跨调用方相同，指令存储键却随调用方、执行实例、注册重建而分离。相同显式安装 ID 的两个成员仍有不同 S 和私有凭据主体。这里直接检测存储键，实际工具、取消与续传由服务探针检验。 |
| 近似字段和协议关联 | 通过 | 不改写 `session-id`、`thread-id`、平级 `window_id`、`X-Session-Id`、`Thread_id` 等近似字段。缓存及 response/call/item 关联原值保留；嵌套未知大整数及合法时间 `9007199254740993` 精确保留。 |
| 既有身份/安装/指令测试 | 通过 | `go test -count=1 ./internal/runtime/executor/helps -run 'Codex(Session\|Device\|Instruction)'`。 |
| 定向 race | 通过 | `Codex(Session\|Instruction\|DeviceFingerprint)`。 |
| session 载体 fuzz | 通过 | `FuzzCodexSessionTurnCarriers`，30 秒，2 workers，178,041 次执行；未发现失败样本。 |
| 真实文件合成与 HTTP 接收端 | 起点失败，修复后通过 | 每版 52 次请求（13 个输入 × 四模式）。两版 off/device 原值一致，52 个 installation 全部相同。session/full 的旧声明和别名冲突降级；当次 bearer 证明的成员与完整文件得到同一个 S。 |
| 最终身份相关集合与 race | 通过 | helpers、executor、synthesizer 三包的 `Codex(Session\|DeviceFingerprint\|Instruction\|Converged)`；最终 race 含已有接收端失败用例和新增清空用例。 |

上述生产修复只调整公开身份的证据来源。继续使用原有显式安装优先级、限频原因日志、未知主体降级及 JSON 局部修改。载体 fuzz 在修改前运行；修改没有触及载体写入，最终相关集合和 race 则在修改后运行。

证据位于 `/Users/ceng/Downloads/CPA-session-full-review-20261130/identity`：`starting-tests.log`、`baseline-contract-tests.log`、`contract-tests.log`、`race.log`、`starting-fuzz.log`、`sources.json` 和 `baseline-overlay.json` 保留第一次复核；`personal-before.log`、`personal-baseline-repeat.log`、`personal-final.log`、`personal-receiver-comparison.json` 保留真实接收结果；`clear-baseline.log`、`clear-before.log`、`clear-after.log` 记录相邻问题；`after-targeted.log`、`final-race.log` 和 `sources-final.json` 记录最终验证和源码摘要。没有公网 OAuth、刷新或真实凭据参与。
