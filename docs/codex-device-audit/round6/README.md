# 单开关版本的 Codex device 审查

基线为本地 `main` 的 `8a05e79ce173a5e0b13d2bebaa509fd161aa636b`。这个版本已经移除了独立的注入开关。本轮检查从凭证文件、模型选择一直跟到回环上游实际收到的 Authorization、安装 ID、响应引用和物理连接。实验使用合成凭证。以下路径均相对于项目根目录。

## 五组有复现的遗漏

| 触发条件 | 基线的实际表现 | 修复与回归 |
|---|---|---|
| 两个本地 Codex 凭证仅差一个前导空格，分别声明不同模型前缀和排除规则 | A 独有的模型请求用 B 的 bearer 和设备 ID 发出；B 独有的模型可能返回 `auth_not_found`。内置与自定义 selector 都能复现。 | 具体注册记录按登记时的完整文件名查模型；公开 SDK 的字符串查询仍按原有规则处理。通过两组 selector、两个实际模型及 SSE 接收端验证；WS 能力预检也按成员自己的模型目录判断。[WS 模型资格回归](../../../sdk/api/handlers/openai/openai_responses_websocket_test.go) ·[模型登记](../../../internal/registry/model_registry.go) · [Manager 选择](../../../sdk/cliproxy/auth/conductor_selection.go) · [WS 能力预检](../../../sdk/api/handlers/openai/openai_responses_websocket_session.go) · [Service 回归](../../../sdk/cliproxy/codex_device_fingerprint_selection_test.go) |
| B 首次出站收到 401；其文件已轮换，邻近文件 A 拥有另一个 bearer | 重试从 A 的记录读到不同 token，把它当作 B 已完成刷新，再发出 A 的 bearer 和安装 ID。 | 按本次实际选中的完整凭证键查找、加锁和重试。接收端现在见到 B 的旧、新 bearer 和相同的 B 安装 ID；只有 B 的版本从 1 前进到 2。另测同名文件在 401 返回前已重新登记：基线会采用新成员的不同 token 重试，或把恰好相同的 token 标成已拒绝。现在按选中时的注册 epoch 核对，过期的回调无法修改新记录。[401 刷新](../../../sdk/cliproxy/auth/conductor_refresh.go) · [回环 401 夹具](../../../sdk/cliproxy/codex_device_fingerprint_test.go) · [文件与重试回归](../../../sdk/cliproxy/codex_device_fingerprint_selection_test.go) |
| 下游 WS 连续两轮，较高优先级的本地凭证文件名带前导空格；另有同名无空格成员 | 调度探针见到第二轮换成员。真实 executor 的物理连接校验挡住了这次错配，客户端收到 1012 并被要求完整重放。 | 从 Manager 选择回调到 handler 记忆、模型核验、下一轮固定/排除和重试都保留本地注册键。Home 继续使用远端会话索引的规范化 ID，普通 SDK 输入保留原有去空白行为。真实上游两轮收到同一个合成 bearer 和安装 ID，第二帧引用第一轮真正返回的 response ID，仅一次 101。[公开入口](../../../sdk/api/handlers/openai/openai_responses_websocket.go) · [真实双轮测试](../../../sdk/api/handlers/openai/openai_responses_websocket_auth_check_test.go) · [输入契约回归](../../../sdk/cliproxy/auth/selected_auth_metadata_test.go) |
| 管理员最终规则改变模型握手头或 JSON 安装字符串两侧的空白 | 不透明的安装头仅差 HTTP 边缘空格或 Tab 时，上游实际值相同，基线建立了两条连接；JSON 安装字符串带空格与裸 UUID 实值不同，基线却复用一条。 | 只读比较按载体提取最终值。HTTP 去除实际传输会去掉的空白，JSON 保留字符串内容；配置里的显式 UUID 仍允许两端留白。对应场景的真实连接数分别从 2 到 1、从 1 到 2。[最终值提取](../../../internal/runtime/executor/helps/codex_device_fingerprint.go) · [四类载体回归](../../../internal/runtime/executor/helps/codex_device_fingerprint_handshake_auth_test.go) |
| 通过 WS 流入口触发独立的本地 HTTP 摘要 | 仅做 HTTP 摘要且未显式关闭的具名 SDK 调用留下空 WS 索引；已有同名会话时，摘要收尾可能清掉其他注册的连接，或在摘要过程中注册检查已被撤回后仍清理原连接。 | 以同一把请求锁串行化摘要与首次握手。只为摘要建立的入口在最后一个摘要退出时清理；同名 WS 或断线订阅可以接管。收尾前再次核对原物理连接和注册归属。成功完成的本注册摘要、HTTP 错误及撤回各有对照。跨 Manager 清理用隔离句柄验证；同一注册的继续对话用真实 101 和后续帧验证。[流入口](../../../internal/runtime/executor/codex_websockets_stream.go) · [会话归属](../../../internal/runtime/executor/codex_websockets_session.go) · [摘要回归](../../../internal/runtime/executor/codex_device_fingerprint_manager_owner_test.go) |

## 按调用顺序阅读源码

| 阶段 | 代码负责什么 |
|---|---|
| 1. 配置进入运行时 | `internal/config/config_types.go` 定义模式，`config_v8.go` 映射 `oauth.providers.codex`，`config_yaml.go` 处理保存和删除旧值。watcher 的配置 diff 报告变更，文件 synthesizer 把具体凭证及元数据交给 Service；Service 使用当前配置创建或替换 Codex executor。[配置](../../../internal/config/config_types.go) · [v8 映射](../../../internal/config/config_v8.go) · [保存](../../../internal/config/config_yaml.go) · [变更摘要](../../../internal/watcher/diff/config_diff.go) · [文件合成](../../../internal/watcher/synthesizer/file.go) · [Service 凭证更新](../../../sdk/cliproxy/service_auth.go) · [executor 安装](../../../sdk/cliproxy/service_executors.go) |
| 2. 凭证身份如何跨刷新保留 | 登录生成 account、member、plan 及缺省 plan 的来源标记。刷新时分别处理 outer 和 SIWC，Manager 核对版本和注册 epoch，避免迟到更新覆盖已替换成员。文件存储再合成后仍能用于下一次请求。`sdk/auth/codex_device.go` 在这里相关的是 `buildAuthRecord`；同文件的用户设备码登录开关另有用途。[JWT](../../../internal/auth/codex/jwt_parser.go) · [OAuth](../../../internal/auth/codex/openai_auth.go) · [登录记录](../../../sdk/auth/codex_device.go) · [刷新执行](../../../internal/runtime/executor/codex_executor_auth.go) · [分区补丁](../../../internal/auth/codex/refresh_patch.go) · [刷新记录](../../../internal/auth/codex/refresh_journal.go) · [Manager 合并](../../../sdk/cliproxy/auth/metadata_merge.go) · [凭证持久化](../../../sdk/cliproxy/auth/codex_persist.go) · [文件保存](../../../sdk/auth/filestore.go) · [Home 返回字段](../../../internal/runtime/executor/helps/home_refresh.go) |
| 3. 选账号、路由和设备策略 | Manager、模型目录和 scheduler 选出具体记录。Auto executor 选择 HTTP/WS；两种传输共享本 executor 的 resolver。每次 attempt 根据实际 OAuth 凭证、实际 SIWC 选路和目标 URL 得到不可变的 `CodexDevicePolicy`。安装 ID 和用于判断连接能否复用的凭证主体各有用途。[模型选择](../../../sdk/cliproxy/auth/conductor_selection.go) · [调度器索引](../../../sdk/cliproxy/auth/scheduler.go) · [Auto executor](../../../internal/runtime/executor/codex_websockets_executor.go) · [Resolve、remember、ApplyDoc、ApplyHeaders](../../../internal/runtime/executor/helps/codex_device_fingerprint.go) |
| 4. HTTP、SSE、compact 出站 | 从原输入检查重复外层键，在翻译后的 Doc 上改写设备字段，执行一次最终 payload 规则。构造请求头后，凭证/模型头覆盖可以改变最终值。压缩回退沿用这次 attempt，重选凭证重新取快照。同步 `/responses/compact` 有自身出口，streaming compact 会被入口拒绝。[同步与 compact](../../../internal/runtime/executor/codex_executor_execute.go) · [流式](../../../internal/runtime/executor/codex_executor_stream.go) · [构造与头覆盖](../../../internal/runtime/executor/codex_executor_request.go) · [最终规则](../../../internal/runtime/executor/helps/payload_finalizer.go) |
| 5. WS 握手、业务帧和控制帧 | 下游 handler 保留本轮实际注册；同步与流式准备最终 body/header。用最终承载值、出站授权主体、记录和注册归属核对物理连接。完整请求可重新握手；携带真实 parent 的增量请求需要兼容的原连接。duplex 冻结握手策略，普通帧仍按协议执行最终规则；steer/interrupt 在物理连接上校验，仅改已有安装字段。[WS 请求](../../../internal/runtime/executor/codex_websockets_request.go) · [同步](../../../internal/runtime/executor/codex_websockets_execute.go) · [流式](../../../internal/runtime/executor/codex_websockets_stream.go) · [最终握手头](../../../internal/runtime/executor/helps/codex_websocket_headers.go) · [握手身份](../../../internal/runtime/executor/helps/codex_device_fingerprint_connection.go) · [物理写入](../../../internal/runtime/executor/codex_websockets_connection.go) · [会话状态](../../../internal/runtime/executor/codex_websockets_session.go) · [duplex](../../../internal/runtime/executor/codex_websockets_duplex.go) |
| 6. 公开 handler 与共享 SDK 的改动 | `handlers_context.go` 与 `handlers.go` 传递已选记录的固定与排除条件。`executor/types.go` 标明需要保留的注册键。`conductor_execution.go` 向 handler 发布实际选择；`conductor_stream.go` 在本地 retry 再次发布。Home 执行入口显式沿用其远端 ID 规则，连续性检查按相同身份排除失败成员。[handler context](../../../sdk/api/handlers/handlers_context.go) · [执行元数据](../../../sdk/api/handlers/handlers.go) · [SDK 类型](../../../sdk/cliproxy/executor/types.go) · [Manager 执行](../../../sdk/cliproxy/auth/conductor_execution.go) · [stream 重试](../../../sdk/cliproxy/auth/conductor_stream.go) · [连续性](../../../sdk/cliproxy/auth/conductor_continuity.go) · [Home](../../../sdk/cliproxy/auth/conductor_home.go) · [Home 执行](../../../sdk/cliproxy/auth/conductor_home_execution.go) |
| 7. 出口边界 | API-key、通用 HttpRequest、独立图片 API、本地 CountTokens、Live、alpha/search 在本功能的改写范围外；图片若经过 Responses 出站则按该出口处理。已有负向测试覆盖从父 context 意外继承 device 的情况。[图片](../../../internal/runtime/executor/codex_openai_images.go) · [令牌计数](../../../internal/runtime/executor/codex_executor_tokens.go) · [各实际出口及对应测试](../transport/README.md) |

## 模式、身份和最终字段

`oauth.providers.codex.device-fingerprint-mode: device` 已足够使普通 Codex OAuth Responses 请求补齐安装 ID。默认 `off`。凭证的非空 `codex_device_fingerprint` Attributes 值优先，其次是顶层 Metadata，再读全局；空白和大小写经规范化，未知模式按关闭处理。凭证 `off` 可以覆盖全局 `device`。单独设置显式安装 ID 不开启模式。[完整配置与回退说明](../../codex-device-fingerprint.md#configuration)

启用后依序选择实际 SIWC 路由的有效 `device_id`、有效的显式 `codex_installation_id`（Attributes 再 Metadata）、从账号身份派生的 ID、最后从凭证 ID 回退。多成员工作区计划用账号和成员共同派生；该类计划缺成员时回退到凭证。可用身份全缺时跳过。自动 ID 使用原有 v2 命名空间。每个 resolver 的 LRU 最多保留 512 条身份提示，首次发生淘汰时另配 8 KiB 的顺序保护位表。[来源优先级与计划列表](../../codex-device-fingerprint.md#identity-selection-and-stability)

| 载体 | 普通 OAuth 的 device 行为 | 实际 SIWC 或控制帧 |
|---|---|---|
| body 的 `client_metadata.x-codex-installation-id` | 写入解析出的 ID；缺对象时创建，对非对象值按约定替换。歧义的重复外层 `client_metadata` 返回 400。 | 只改已有安装字段。 |
| body 的 `client_metadata.x-codex-turn-metadata` | 已有的 JSON 字符串内写 `installation_id`。非法字符串重建，非字符串字段移除；整个 turn 缺失时保持缺失。 | 仅改已有内层安装字段，异常 turn 按协议清理。 |
| `X-Codex-Installation-Id` | 建立唯一规范头。 | SIWC 内置逻辑不发送独立安装头；控制帧沿用握手。 |
| `X-Codex-Turn-Metadata` | 逐个处理已有值，有效对象写 ID，非法值丢弃，保持有效值顺序。 | SIWC 只更新已有的安装字段；控制帧没有独立握手头。 |

最终管理员规则仍可以覆盖或移除设备值。会话、thread、工具、response、continuation 和 prompt cache 的 ID 沿用项目自身协议。全局切回 `off` 后应同时检查凭证覆盖；要求现有活跃 duplex 立即切换时须结束这些连接。单开关在这次审查前已经生效。[HTTP/WS、重复键与最终覆盖规则](../../codex-device-fingerprint.md)

## 本轮验证结果

| 检查 | 实际结果 |
|---|---|
| 全仓与构建 | `go test -mod=readonly -json -count=1 ./...` 通过。11,578 个顶层 Test、20,010 个子测试通过，另有 4 个 fuzz 目标通过种子验证。16 个顶层 Test 跳过，涉及真实 Devin、外部签名样本、Claude TLS 采集、pluginhost 子进程辅助入口及 PostgreSQL 环境。相关包 vet、原生服务编译和差异空白检查通过。 |
| 并发与协议边界 | 11 个包的专项 race 通过 220 个顶层 Test、1,321 个子测试。最后补充的断线订阅接管、旧摘要结束时保留替换会话两项回归，随摘要测试单独跑了三次 race，全部通过。五个既有的最终 payload、HTTP/WS session instructions 与 steer 顺序测试通过。payload fuzz 约 30 秒完成 389,714 次执行。 |
| 公开服务 | 同配置下两个版本的 38 对场景均通过出站字段和协议引用比较。比较器拒绝了全部 11 种故意引入的错误。多账号测试实际完成 1,360 笔，off 40、device 1,280、回退到 off 40。 |
| 特殊条件与中间失败 | 模型、401 与 WS 模型资格共四个顶层回归在冻结基线上失败、修复后通过。摘要开发期间，先读连接再加锁和仅查已有会话的两个方案均会让并发请求越过对方，最终实现保留双向顺序。中间全仓与 race 还发现跨 Manager 测试复用了已经分配 epoch 的输入对象；改用独立副本后重新执行通过。 |

工作树底稿、服务二进制哈希、跳过的测试名和每组计数见机器可读结果。证据包包含两个版本的 HTTP/WS 捕获、字段差分、多账号记录、四轮 WS 压测波次和登录态均为合成值的 401 对照。[验证计数和文件指纹](checks.json) · [服务与凭证回放数据](service-evidence.tar.gz)

**性能。** Apple M6、Go 1.27.1、darwin/arm64，握手微基准使用单线程、每例 200 ms、两版交替各六次。普通 JWT 握手都是 720 B/op、11 allocs/op。仅头部两端空白不同的非 UUID 值从 40 降至 32 B/op；带空格的 JSON 安装值从 224 B/op、6 次分配降至 176 B/op、5 次分配。普通 JWT 握手耗时中位数为基线 995 ns、候选 1,152.5 ns，采样区间重叠。这次可确定的收益是两组实际握手的复用决定和特定输入的分配变化。[六组交替采样原始结果](wire-audit.tar.gz)

服务短测使用 linux/arm64 容器、2 CPU、768 MiB，在 off 和 device 下各维持 4 条连接。每版每种模式预热 32 次后计 1,024 次工具交换。device 的基线/候选分别为 5,095/5,941 次交换每秒，p50 为 0.659/0.572 ms、p95 为 1.582/1.172 ms、p99 为 2.194/1.843 ms；两版各 4 次初始握手、零重连，五个采样点都是 89 个 goroutine，候选 RSS 为 65,088 至 70,816 KiB。HTTP 每种模式每版另有 64 笔、并发 4、零错误，device p95 为 3.480/6.874 ms。两组短测变化方向不同，且有同机测试负载，只作为运行记录；整体性能提升尚无定论。[各轮分位数、吞吐和资源采样](checks.json)

## 回环复现与验证边界

在仓库根目录运行以下命令。服务探针使用本机已有的 Alpine 镜像、`--network none`、临时凭证目录和容器内回环上游；结束后移除测试容器。每个输出目录只使用一次。要做基线对照，可将 `git archive 8a05e79` 解压至空目录，作为 `run.sh` 的第一个参数，再用同一个 `compare.py` 比较两次的 `wire.jsonl`。

```sh
out=$(mktemp -d)
svc=docs/codex-device-audit/service
go test -mod=readonly ./sdk/cliproxy ./sdk/api/handlers/openai ./internal/runtime/executor ./internal/runtime/executor/helps -run 'CodexDeviceFingerprint(Member|WebsocketContinuationKeepsRegisteredMember|WebsocketMemberModelEligibility|StandaloneSummary|FinalInstallationWireValues)' -count=1
sh "$svc/run.sh" "$PWD" "$out/matrix" matrix
python3 -B "$svc/test_compare.py" "$out/matrix/wire.jsonl" -v
sh "$svc/run.sh" "$PWD" "$out/accounts" isolation
sh "$svc/run.sh" "$PWD" "$out/duplex" wsload
tar -xzf docs/codex-device-audit/round6/wire-audit.tar.gz -C "$out"
python3 "$out/wire-audit/replay.py"
```

真实双请求握手实验还可在上面的回放命令后加 `--bench`。包内含修改前 helper、模型级最终规则、接收端断言和逐轮微基准原始值。[真实握手及微基准回放包](wire-audit.tar.gz) · [公开服务启动及比较器](../service/README.md)

**仍需区分的边界。** 以下是有实际配置或代码依据的限制。

- 两个记录都缺少可用账号或工作区成员，且都走凭证 ID 回退时，历史 v2 算法会对凭证 ID 去首尾空白。因此仅靠这个空白区分的两条记录可以得出同一个公开安装 ID。此次修复用精确注册键保护选人和连接归属，保留历史派生向量。需要两个不同公开 ID 时可提供完整身份，或分别指定不同的合法 `codex_installation_id`。[既有向量测试](../../../internal/runtime/executor/helps/codex_device_fingerprint_registration_test.go)
- 普通 SDK 手工提交的凭证 ID 仍有去空白的输入约定，例如 `Modify`、`Remove` 等接口。此次覆盖实际选中记录的内部请求链路；手工管理这种特殊文件时，须区分接口接受的是用户输入还是精确注册键。[Manager 生命周期接口](../../../sdk/cliproxy/auth/conductor_lifecycle.go)
- 远端 Home 生产者的字段来源、真实上游 OAuth/路由行为、生产负载下的延迟仍需独立环境验证。短时压力和 512 项 LRU 只分别说明这次采样及设备提示缓存的上界。长寿命 WS 的终态响应记录随物理连接上的响应数增长，属于会话生命周期的另一处资源边界。[既有运输审查](../transport/README.md)
- 对照项目 sub2api 使用每账号持久化 seed；CPA 沿用现有账号/成员派生。两个实现都有在放行前改写设备载体的路径。本轮核对了参考项目八个关键源码文件的哈希，重新计算 48 条历史输入的 36 条差分，与归档逐字节一致。历史实验使用的双开关、旧 CPA 数值和参考环境均在原报告标明。[参考实验与原始回放](../reference/README.md)
