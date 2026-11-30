# 第四轮 WebSocket 连接归属和资源留存

B 为第三轮结束后冻结的当前 CPA，C 为第四轮候选。测试用同一台 Apple M6、macOS 27.2.1 arm64、Go 1.27.1，在回环地址运行真正的 Gorilla WebSocket 客户端与接收端。使用本地合成 OAuth、gpt-5.4、单一调用方，只有重新注册和换设备的用例会有意改变凭证。版本的各传输文件 SHA-256、实际执行的命令、测试清单、失败叶名称和堆采样值均已记录。[机器结果](transport-checks.json) · [原始回环测试输出及 race/专项状态](transport-evidence.tar.gz)

## 已复现的连接边界

| 触发与实际观测 | B | C |
|---|---|---|
| 连接 #1 在真实收到的响应中签发父 ID。改用新设备，连接 #2 收到 101，但在绑定生命周期时取消，首帧未发。下一笔分别带旧 parent 或要求已有 upstream socket，同步/流式各一次 | previous 两例都在 #2 多发一帧，被严格接收端以 409 拒绝。required 两例也在 #2 发帧并成功返回 | 四例在本地要求回放，无额外握手/业务帧。随后完整输入安全使用 #2，接收其独有父 ID 并成功续接 |
| 已删除的 OAuth 快照再次发起临时请求，调用方提供现有实时授权检查，同步/流式 | 两例都发出 WS 握手，写前授权才拒绝，业务帧为零 | 登记请求后先查授权，无握手/帧 |
| 无执行会话 ID，发出请求头后、收到 101 或 426 前删除实际 Manager 记录。另在第一帧送达后删除、再由上游返回完成事件 | 101 两例仍发一帧；426 两例都向已删凭证发起一次 HTTP 回退；已送达场景两例仍成功接受迟到响应 | 待握手和回退均取消，业务帧及 HTTP 回退为零。已发首帧的两例在删除后结束，迟到事件无法让请求成功 |
| 128 KiB 以上的临时请求被拆成多块。在 peer 已真实读到前 8,192 字节、writer 尚未写第二块时删除同一凭证 | 同步/流式都完成整帧，均返回成功 | writer 与 peer 都观察到失败。每例只有 1 次握手，未重发请求 |
| 无会话 ID 的 active duplex，两个 executor 共享 store。全局配置由 device 改为 off，再按凭证删除或由继任 executor 关闭全部会话 | 两例的旧 duplex 均仍会接受 append、返回完成事件 | 两例均关闭原 socket，追加帧为零，生命周期只结束一次。只热重载的对照继续沿用原连接的冻结 device |
| 同一会话中同名凭证的两个真实冷拨号分别属于旧/新注册；旧删除回调在“两端均等 101”或“旧已获 101、新仍等待”时才抵达 | 两例都取消较新的注册，无法发送 | 仅撤回旧注册，较新拨号的真实握手和业务帧均成功，保留同一 store 条目 |

同一组可移植夹具 B 为 6 个顶层、23 个叶子，18 个叶子按上述预期失败，5 个对照通过。C 的对应 23 个叶子全部通过；另用 6 个候选专有子项验证临时会话登记的数据结构，以独立请求 context 发出 interrupt，并在两个入口检查受管连接随后被 SDK 快照复用的情况。C 共 9 个顶层、31 个子项通过。三重复 race 为 54 个顶层执行、174 个子项；含既有 duplex、interrupt、写入失败、压缩和所有 device 命名用例的 executor 定向为 136 个顶层、1,002 个子项。三组 C 均无跳过。[可复现的回环夹具](../../../internal/runtime/executor/codex_device_fingerprint_connection_lifetime_test.go) · [临时资源释放检查](../../../internal/runtime/executor/codex_device_fingerprint_ephemeral_store_test.go)

## 传输接入点

- 同步和流式的已有连接查找只接受已经开始发送首个业务帧的 device socket。已经成功握手、尚未用过的 socket 仍可接收完整请求。4 个冷连接续接用例覆盖这两个入口。[会话选择与拨号](../../../internal/runtime/executor/codex_websockets_session.go) · [同步](../../../internal/runtime/executor/codex_websockets_execute.go) · [流式](../../../internal/runtime/executor/codex_websockets_stream.go)
- 临时请求不对外生成新 session ID。启动 device WS 时在现有 executor store 以会话指针登记精确凭证 ID 和注册 epoch，直到请求/流结束。每个启用 device 的活跃临时请求最多一条，完成、取消、写失败和执行器停机后清除，最后一个退出时释放 map。登记和移除各有一次短临界区，删除凭证时需检查当前活跃会话。已命名会话、临时 off 的正常收发沿用原有 store 行为。移除时先在锁内分离具体连接，再在锁外关闭 socket、结束生命周期。[临时会话、删除与停机](../../../internal/runtime/executor/codex_websockets_session.go)
- 执行器保留注册 epoch 直到下一次物理握手。按已删除 epoch 收尾时处理这次及更早的同名注册，保留后来的注册；旧的显式“按 ID 全关”方法仍可用。Manager 和 Service 将被删除凭证的 epoch 带到传输侧；临时会话、在途拨号和已建立连接都采用同一规则。[Codex auto executor](../../../internal/runtime/executor/codex_websockets_executor.go) · [Manager](../../../sdk/cliproxy/auth/conductor_lifecycle.go) · [Service](../../../sdk/cliproxy/service_auth.go)
- 本地 Manager 选定的版本可能在构造请求期间变化。device 连接在可能摘取旧 socket 前、在途拨号登记后，以及首帧/重试/控制写入前，调用从本地 Manager 执行选项保存到物理连接的实时注册检查。426 转 HTTP 和 duplex 本地摘要的 HTTP 出口也核对已选版本。中间候选曾只查当前调用方。同一 socket 原有受管注册已被替换，后续 SDK 快照省略检查器时，两种入口都发出额外业务帧并成功返回。最终写入口在该调用方未携带检查器时查询物理连接所有者，两例都在本地要求回放，新注册通过独立 socket 发送的完整请求成功。Home 或独立 SDK 的未登记快照依赖其实际所有者与请求 context；epoch 为 0 或调用方未安装检查时，无法从一个孤立快照推断随后发生的凭证生命周期。管理回调均在 session 的连接/活动锁外运行。[共享 WS 写入口](../../../internal/runtime/executor/codex_websockets_connection.go) · [duplex](../../../internal/runtime/executor/codex_websockets_duplex.go) · [受管检查接口](../../../sdk/cliproxy/executor/types.go)

## 长会话中的留存

每个模式各做 1,024 次真实同步 Execute。客户端逐次使用本实例上次收到的 response ID，接收端按物理连接拒绝错误 parent，并逐帧检查安装字段。输入原有独立 body 值 `client`，无独立安装 header。off 保留该输入；device 将 body 改为测试 UUID，inject=true 还补齐握手 header。B/C 共 6,144 次往返，每一组都只握手一次，没有错误 parent、错误 device 字段和额外握手。

| 模式 | 活跃时 B/C 堆字节，1,024 轮 | 关闭后 B/C 堆字节 | 活跃/关闭 goroutine，B/C 相同 |
|---|---:|---:|---:|
| off | 5,799,248 / 5,795,680 | 5,696,592 / 5,692,880 | 7 / 5 |
| device，inject=false | 5,809,672 / 5,796,288 | 5,707,032 / 5,696,256 | 7 / 5 |
| device，inject=true | 5,814,864 / 5,802,280 | 5,709,304 / 5,700,096 | 7 / 5 |

第 1、256、1,024 轮均查到一个稳定的物理设备快照，待拨号为零，当前 turn 的 channel 已清空。off 连接的 device 开关一直为 false。三个模式都保留了相应数量的终态 response ID；CPA 8.1.4 的同一通用中断链已经建立并逐个写入这张表，超长单会话的这部分历史仍随不同的响应数增长。具名设备会话内新增的注册轮次和这次传输固定字段不随轮数增长。

主动关闭后，每组的回环 peer 均退出，store 无会话，连接、reader、配置与设备绑定已清空。随后强制 GC，通过 Go 的 `weak.Pointer` 确认包括整张响应 ID 表的原会话对象可回收。候选另在临时 Execute/ExecuteStream 的完成、写前取消和写失败后验证 map 回到 nil，原会话可回收。表内堆值为整个测试进程 `HeapAlloc`，包含同进程接收端、注册表与运行时，用于说明这组实测规模。[各检查点原数值](transport-checks.json)

## 复现

从第四轮基线补丁还原 B，将当前项目的可移植测试复制到 B。两边都使用原项目 Go 版本、同一输入，命令从各自项目根目录运行。候选专有测试引用新增的 store 字段和注册检查接口，参加最终 C 的额外检查，也保留此次中间候选中的两项独立失败记录。[冻结基线补丁](baseline-go.patch.gz)

```sh
fixture=internal/runtime/executor/codex_device_fingerprint_connection_lifetime_test.go
cp "$candidate/$fixture" "$baseline/$fixture"
common='^TestCodexDeviceFingerprint(ContinuationNeedsUsedSocket|RemoveEphemeralWebsocket|RetainedWebsocketResources|EphemeralPartialWrite|EphemeralDuplexReload|OldRemovalKeepsNewDial)$'
(cd "$baseline" && go test -mod=readonly ./internal/runtime/executor -run "$common" -count=1 -timeout=60s -json)
(cd "$candidate" && go test -mod=readonly ./internal/runtime/executor -run "$common|^TestCodexDeviceFingerprint(EphemeralOwnerReleased|InterruptKeepsRegistrationOwner|UnmanagedReuseKeepsPhysicalOwner)$" -count=1 -timeout=60s -json)
```

上面的 B 命令预期退出 1；具体失败观测和 C 对应的通过记录见归档。race 和扩展回归命令在 JSON 的 `tests.race.command` 与 `tests.targeted-final.command`。所有测试均只使用合成数据和本机端口，测试结束即关闭资源。[完整命令和构建指纹](transport-checks.json)
