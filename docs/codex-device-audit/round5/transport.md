# 第五轮 WebSocket 注册归属与控制帧

同一进程中，两个独立 SDK Manager 可以注册同名凭证。各自的首轮注册都得到 epoch 1。两个默认 Codex executor 又共享进程内的 WS 会话表。通过普通 SDK 执行接口显式使用同一会话 ID 时，B 将两份注册视为同一物理连接的所有者。本轮还发现，调用方携带自己的实时注册检查器复用连接时，部分出站路径只检查了其中一方。使用相同夹具，B 的 18 个叶项有 12 个失败、6 个对照通过。C 的 18 个全部通过。[可移植回环夹具](../../../internal/runtime/executor/codex_device_fingerprint_manager_owner_test.go) · [逐项结果和源码 SHA-256](transport-checks.json) · [原始 Go JSON](transport-evidence.tar.gz)

专题归档中的 C 固定在传输修复完成时。最终累计候选还更新了 `sdk/cliproxy/auth/conductor_lifecycle.go` 和 `sdk/cliproxy/service_auth.go` 的文件删除与调度接入。累计候选使用同一套传输回归，两个阶段的源码指纹分别保留。[累计候选指纹](sources.json) · [累计候选检查](checks.json)

## 两个独立的本地注册表

两个 Manager 各自执行 Register 和 RegisterExecutor，启用 device、关闭缺项注入、选择 gpt-5.4。两边的合成 OAuth、账号、显式安装 UUID、精确文件 ID 和注册 epoch 均相同。SDK 通过 Manager → CodexAutoExecutor → WS 发送。接收端为每条物理连接独立签发 `wire-连接号-轮次` 并拒绝来自其他连接的 parent。具名和匿名拨号用同步信号停在接收升级请求和返回 101 之间。[接收端](../../../internal/runtime/executor/codex_device_fingerprint_connection_lifetime_test.go) · [调用与断言](../../../internal/runtime/executor/codex_device_fingerprint_manager_owner_test.go)

| 事件 | B 实际观测 | C 实际观测 |
| --- | --- | --- |
| A 得到真实 parent，B 持该 parent 续接 | 第 2 帧进入 A 的 #1，成功返回 | B 收到要求回放的 426，未发帧或重拨。A 随后在 #1 成功续接 |
| B 发完整请求，同步与 duplex 启动各一次 | 两例都在 A 的 #1 发出第 2 帧，同步返回 `wire-1-2` | 两例各建立自己的 #2，两条连接共收到 2 帧 |
| A 已获 101，在第一帧发送前取消。B 发完整请求 | B 是 #1 的第一帧，返回 `wire-1-1` | B 在 #2 发出唯一业务帧 |
| 仅 B 建立连接并得到 parent。A 删除自己的同名注册 | B 的合法续接收到 426 | B 在原 #1 成功发第 2 帧 |
| B 正等候 101，A 删除自己的同名注册。具名和匿名各一次 | 两例各一次升级请求、零业务帧，B 均收到 426 | 两例各一次升级请求、一帧，B 成功 |
| 仍由 A 执行，在两轮之间换上相同配置的新 executor | 1 次握手，第二轮成功 | 1 次握手，保留真实 parent，返回 `wire-1-2` |

在 device 模式下，握手、首帧和续接都比较精确凭证 ID、适用注册 epoch、最终上游身份。有两个可识别的本地 Manager 时，比较签发注册的 Manager 指针。完整输入可以在现有同名会话上替换物理连接。已有连接的续接和 session-instructions 探测携带同一注册归属。活跃匿名请求、在途拨号和最后一次握手的清理键都包含 Manager 的弱引用。Manager 删除已确认的本地记录时传递实际签发者和被删除的 epoch。Service 发起的后续清理也携带同一个签发者。[连接与清理](../../../internal/runtime/executor/codex_websockets_session.go) · [session-instructions](../../../internal/runtime/executor/codex_websockets_request.go) · [AutoExecutor](../../../internal/runtime/executor/codex_websockets_executor.go) · [SDK Manager](../../../sdk/cliproxy/auth/conductor_lifecycle.go) · [Service](../../../sdk/cliproxy/service_auth.go)

## 不同 SDK 检查器复用一条活连接

另一组测试先用检查器 P 建立 socket，再用检查器 R 发送同一凭证。P 和 R 是两个独立、不可比较的 Go 函数值，只读各自的原子开关。每个 case 只撤回一方。append、steer 和 interrupt 均携带本例实际返回的响应 ID。local-summary 走兼容模型的压缩输入和本地 HTTP/SSE 接收端。interrupt 使用独立 context，接收端在连接关闭后统计实际读到的帧。

| 下一次出站 | 在 B 只撤回 P | 在 B 只撤回 R | C 的两个方向 |
| --- | --- | --- | --- |
| 同步 create 续接 | 多收到 1 帧 | 拒绝 | 均要求回放，无新帧 |
| 活跃 duplex 的 append | 多收到 1 帧 | 拒绝 | 均要求回放，无新帧 |
| 活跃 duplex 的 steer | 拒绝 | 多收到 1 帧 | 均要求回放，无新帧 |
| 活跃 duplex 的 local-summary | 拒绝 | 多收到 1 次 HTTP | 均要求回放，无新 HTTP |
| 当前响应的 interrupt | 拒绝 | 返回成功，多收到 1 个中断帧 | 均要求回放，无中断帧 |

同步、流式和写失败后重拨都把这次选定的注册绑定到活跃请求，在读取结束时释放。控制帧使用物理连接的冻结策略和实际最终安装字段，同时保留该请求的实时检查。序列化写入口分别核验调用方和物理所有者。同一 Manager、同一精确 ID 和相同 epoch 只需一次注册查询。未知类型的 SDK 检查器按各自的谓词求值，避免比较动态接口值。回调运行时已释放连接状态锁和活动读锁，返回后重新检查请求取消状态才提交首帧、控制帧和身份。duplex 内独立 HTTP 摘要在调用 HTTP 执行器前作同样的归属核验。[物理写入口](../../../internal/runtime/executor/codex_websockets_connection.go) · [同步](../../../internal/runtime/executor/codex_websockets_execute.go) · [流式](../../../internal/runtime/executor/codex_websockets_stream.go) · [控制与本地摘要](../../../internal/runtime/executor/codex_websockets_duplex.go)

## 适用边界和回归

本地公开 WS 网关为每个下游连接生成随机会话 ID。两个嵌入式 SDK 调用者可以显式选同一个 ID，因而能实际命中上述冲突。按会话 ID 关闭、查找和中断仍遵循现有的全局会话寻址契约。共享同一 ID 的完整请求可能替换原物理连接。按凭证删连接时，新接口可区分两个签发者。显式旧接口仍可按 ID，或按 ID 及 epoch 清理。off 沿用原传输契约。Home 或裸 SDK 的未登记记录没有可查的本地注册 epoch，仍依赖其调度生命周期、实时授权和实际握手身份。已受管物理连接被没有检查器的 SDK 调用复用时，写入口仍检查物理所有者。[网关会话生成](../../../sdk/api/handlers/openai/openai_responses_websocket.go) · [Home 的真实首次派发](../../../internal/runtime/executor/codex_device_fingerprint_home_dispatch_test.go) · [受管转裸 SDK 回归](../../../internal/runtime/executor/codex_device_fingerprint_ephemeral_store_test.go)

C 的 executor 定向检查覆盖 device、duplex、interrupt、写失败和压缩，141 个顶层与 1,024 个子项通过。关键连接生命周期用例重复三次运行 race，共 51 个顶层与 156 个子项通过，两组均无跳过。C 还重新执行了每个模式 1,024 轮的严格父 ID 会话。off、device、device+inject 各一次握手、1,024 帧，采样点均无在途拨号和活动读通道，关闭后均观察到 store 计数为 0、会话可回收。通用层历史终态 ID 仍随响应数增长。新注册状态占每会话固定字段，所有者清理键保留弱引用。[完整命令、各检查点堆与 goroutine 原值](transport-checks.json)

## 重放

在当前仓库根目录执行下列命令，保留 C 工作区和 B 临时目录。B 的公共夹具预期退出 1，具体 12 个失败叶与 6 个成功对照见归档。C 同一选择器预期退出 0。所有凭证由测试现场构造，HTTP 与 WS 均只连接本机临时端口。[第五轮 B 冻结补丁](baseline-go.patch.gz) · [两版运行原文](transport-evidence.tar.gz)

```sh
candidate=$(pwd)
trial=$(mktemp -d)
mkdir "$trial/B"
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial/B"
gzip -dc docs/codex-device-audit/round5/baseline-go.patch.gz | (cd "$trial/B" && git apply -)
fixture=internal/runtime/executor/codex_device_fingerprint_manager_owner_test.go
cp "$candidate/$fixture" "$trial/B/$fixture"
common='^TestCodexDeviceFingerprint(IndependentManager(Sockets|Pending)|PhysicalAndRequestedChecks|InterruptChecksActiveRegistration)$'
(cd "$trial/B" && go test -mod=readonly ./internal/runtime/executor -run "$common" -count=1 -timeout=75s -json)
(cd "$candidate" && go test -mod=readonly ./internal/runtime/executor -run "$common" -count=1 -timeout=75s -json)
```
