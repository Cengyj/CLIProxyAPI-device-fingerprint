# Codex device 第三轮本地验收

本轮以第二轮交付时的工作树为基线 B，最终工作树为 C。相对 B 共改动 **9 个生产 Go 文件、6 个 Go 测试文件**。生产变更解决了旧凭证保存后沿用错误账号、已取消的 WebSocket 帧污染连接身份、凭证撤回后仍发控制帧三个问题，并降低了身份解析和活动连接复核的开销。[逐文件 SHA-256](sources.json)

## 本轮目标与验收办法

目标是让实际选中的凭证、已完成的握手与即将发出的请求始终属于同一账号和成员，同时减少每次解析和发送的成本。第一轮验证了四个设备字段、用户最终规则及多轮协议。第二轮处理拨号期间撤回、磁盘版本和长负载。第三轮把观察点移到普通保存后的第一次冷读、取得写锁的时刻，以及多条凭证在同一个进程同时工作时的出站流量。[第一轮](../README.md) · [第二轮](../commercial/README.md)

后续改动可沿用同一验收办法。先冻结当时的生产源码，在该版本复现错误出站或通过 profile 确认热点，再用相同夹具做版本对照。身份修复须在最终出站验证。性能分别记录每次操作的分配、真实连接的往返和服务尾延迟。协议或身份断言失败时回到对应调用链，负载结果随顺序波动时保留各次原始数据。全仓的首次失败、复核与跳过分别记账。

## 哪些行为变了

| 生产调用链 | 可观察结果 |
|---|---|
| FileTokenStore 普通保存 → 旧式 access-only 凭证合并 → 冷加载 → HTTP 出站 | B 在 6 个场景将旧账号头与另一份 bearer 同时发送，其中 5 个还发送旧成员设备 ID。C 在可解析的账号或成员明确冲突时清除冲突 token 及隐式提示，保留显式顶层身份的优先级。没有可用账号时省略账号头，设备退到记录级 ID。37 个子例中 B 失败 7 个，C 全部通过。[磁盘与出站证据](lifecycle.md) |
| WS Execute/ExecuteStream → 成功握手 → 实际写首帧或续接 | 握手完成时先保存已发的头，写入开始时再提交该帧的 body 身份和指令回执。B 会为从未发送的帧多拨一次，或使同一 socket 上的合法续接误报 426。C 可继续用原 socket 及其实际签发的父响应。同步、流式各自有接收端计数。[连接修复与复现](transport.md) |
| active duplex 的 create/append/steer 和 interrupt → 同一物理连接的串行写入口 | 写锁内复核凭证、取消、连接归属，interrupt 另查目标响应是否已结束。B 在可控撤回或取消窗口仍发帧，C 的上游只收到此前有效的业务帧。WS 合计有 8 个 B 失败子例。开发中发现的回调期间取消另有 2 个子例，最终 C 均通过。已开始的网络写仍可能部分到达，沿用断线恢复。[写入与收尾](transport.md) |
| 每个启用的 HTTP/WS attempt → resolver → 缓存与握手身份 | 对未持久化的连接主体使用有边界的字段编码，普通 opaque token 避开无效解析，LRU 原位更新及复用已淘汰的节点。264 组策略、69,696 次有方向的握手比较，B/C 相同。公开 v2 安装 ID 沿用原派生方式。[实现、边界与 profile](resolver.md) |
| 已有 duplex 的当前凭证复核 | 将新请求的 mode 选择与启用后的身份解析拆开。连接使用自己的冻结策略与当前只读凭证，省去整张 Attributes map 的复制以及临时配置。新请求即时读取最新 mode。[单项改动与微基准](frozen.md) |

配置、实际选凭证和路由、HTTP/SSE/compact、用户最终规则、WS/replay、持久化与 watcher 的完整调用图和优先级沿用第一轮记录。本轮的变化位于上表列出的调用链。四个设备载体仍是 body 独立字段、body 的嵌套 turn 字符串、独立安装头、turn 头中的安装字段。最终用户覆盖生效后的值供物理连接检查。第一轮另用 sub2api 0.2.26 的真实 forwarding 实现和正常 seed 生命周期捕获了 48 条 HTTP 出站。本轮沿用该次对照，保留 CPA 的注入开关、compact 处理与凭证派生方式。[源码地图与字段表](../README.md) · [参考项目实测与逐项决策](../reference/README.md)

## 实际进程中的隔离和续接

同一 CPA 进程、同一个前端测试 key，配置五条合成 OAuth 凭证，以模型前缀固定实际选中的记录。前两条是同工作区不同成员，第三条强制 off，另两条跨账号共享同一个显式安装 UUID 并强制 device。通过本地公开 HTTP 和 WS 入口发请求，使用同一个隔离容器中的 TLS 上游记录真实出站。[服务夹具](../service/isolation_test.go) · [接收端归属校验](../service/sink_test.go)

| 验证 | 每版实际样本与结果 |
|---|---|
| 多账号、并发上下文与热重载 | 全局 off → device → device+注入 → off，每阶段 10 个 HTTP 和 10 个 WS 对话。共 80 个对话、700 组完整工具往返、1,400 笔出站。注入阶段每条 WS 在同一上游连接处理 64 帧。每版共有 40 次上游 WS 握手，阶段内复用时重拨 0 次。 |
| 工具结果、返回、字段与 socket 的归属 | 客户端回传本实例签发的 response/call ID。HTTP 提交实际工具历史，WS 在原 socket 发送增量。接收端检查账号、会话、父引用、工具归属、重复提交。离线比较器核对实体关系、原始 header 多值、嵌套 turn、输入、出站和返回事件。1,400 对无未解释差异。[B 原始记录](baseline-accounts.jsonl.gz) · [C 原始记录](candidate-accounts.jsonl.gz) · [差分](accounts-diff.json) |
| 单凭证字段与模式回退 | 原 52 个场景也在新的 B/C 进程重放，涵盖 HTTP、SSE、compact、WS 和异常 metadata。两版各自对照 off 和回退后的实际字段，再比较对应行。52 对无未解释差异。另有每版每模式 64 笔 HTTP 冒烟，均零错误。[B 记录](baseline-matrix.jsonl.gz) · [C 记录](candidate-matrix.jsonl.gz) · [字段级差分](matrix-diff.jsonl.gz) |

两组服务使用的 Go 为 1.27.1，宿主为 macOS arm64、Apple M6，容器为 linux/arm64，2 vCPU、768 MiB、禁用外网。并发探针的两版服务使用 `-trimpath -buildvcs=false`，B 的 SHA-256 为 `d0f806571d3788ab78be37cfc645e7f9e5f9f5689f356d1f0e86e19a9fc67eb8`，C 为 `2bb535e652e14cb0acc674850a8b785f9db21ec38888abf0c8f091c200eab9c1`。52 场景使用既有驱动默认构建参数，其二进制指纹单独记录。并发回放计数用于检验业务归属。[每次部署的构建指纹、探针输出与冒烟负载](service-runs.json)

## 性能与资源

| 测量对象 | 基线 B → 候选 |
|---|---|
| 单次 resolver，access/ID 使用不同 JWT 载荷 | 六次各版中位 1,251.5 → 960.85 ns/op，1,456 → 976 B/op，12 → 10 次分配。关闭模式约 54.5 ns/op，两版均零分配。[十四种负载的原始数据](resolver.md) |
| 同一 resolver，上限 512 条，16 个 worker 轮转 513 份 opaque 凭证 | 420.4 → 213.2 ns/op，1,120 → 323 B/op，14 → 4 次分配。每个 resolver 最多保留 512 个提示，另有首次淘汰时分配的 8 KiB 位表。字符串占用随输入长度变化。[缓存和迟到快照](resolver.md) |
| 已建立 duplex 的当前凭证检查，64 个附加属性 | 五次各版中位 2,351 → 890 ns/op，5,976 → 1,024 B/op。此候选只含冻结策略改动，可与 resolver 的整版结果区分。[隔离该改动的五组对照](frozen.md) |

完整 WS 复用请求在 5 对短测中，inject 的中位数从 61.2 升至 78.5 µs。随后独占本任务的计时窗口，在三个 mode 下各做 12 对交错复核，每个进程先预热 2,000 次，再测 2,000 次。inject 在 12 对中有 9 对较慢，配对耗时变化中位数 +6.2%。device、不注入为 −1.0%，off 为 +1.2%。每次 device 往返均少 10 次堆分配，预热和计时均无重拨。单独对两版各采样 50,000 次 inject 往返，设备身份函数所在栈占 0/318、2/317 个 CPU 样本，WS/socket 读写占 47.8%/52.7%。这个采样精度不足以将较慢的往返归因到某个设备函数。[复用基准及原始输出](transport.md) · [CPU 采样记录](ws-inject-profile.json)

实际 HTTP 服务的定速负载使用单账号、device、不注入，每个进程持续 180 秒，每秒目标 200 笔。先做 B→C，再用相同二进制和探针按 C→B 复核。四次合计 144,000 个计划时隙，143,903 笔发出并完成，已发请求零错误。97 个时隙因客户端迟到跳过。[逐窗口数据、时隙位置及复算](sustained.md)

| 执行次序 | 成功数 B / C | 未发时隙 B / C | p50 毫秒 B / C | p95 毫秒 B / C | p99 毫秒 B / C | 第 30 至 180 秒 RSS 增量 KiB，B / C |
|---|---:|---:|---:|---:|---:|---:|
| B → C | 36,000 / 35,984 | 0 / 16 | 1.860 / 1.868 | 3.525 / 3.676 | 4.768 / 5.288 | 648 / 2,488 |
| C → B | 35,957 / 35,962 | 43 / 38 | 1.764 / 1.727 | 3.740 / 3.430 | 7.443 / 5.852 | 2,720 / 3,504 |

两组都是第二个运行的版本 p99 较高，分位数方向随运行顺序改变。这两组无法支持稳定的 HTTP 尾延迟提升或退化。候选从第 30 秒到第 180 秒的 RSS 增量两组均较大，四次结束均为 48 个 goroutine，容器无 OOM。三分钟采样只能描述该时段。[原始 B→C](sustained-evidence.tar.gz) · [原始 C→B](sustained-reverse-evidence.tar.gz)

## 工程检查

首次在最终 C 上跑全仓，109 包通过、1 包失败，28 包无测试文件。顶层 11,544 通过、16 跳过、1 失败。失败用例为 `TestAIStudioExecutorClaudeMalformedFunctionCallCancelAfterErrorRecordsConductorFailure/stream_end`，在 3 秒内未等到 conductor 结果。相同用例已在本轮 B 对应的上一轮交付上自然复现，该测试调用链的 7 个文件本轮逐字节相同。[本轮首次结果与所有跳过项](checks.json) · [此前的未插桩配对复现](../commercial/aistudio-recheck.json)

按预定安排，在 WS 配对计时结束后，以相同命令、同一份 C 只做一次全仓复核，退出码 0。110 包通过、28 包无测试文件，11,545 个顶层、19,985 个子项通过，16 个顶层跳过与首测相同。首次超时及先后两次结果均保留。[第二次全仓结果与日志 SHA-256](full-recheck.json)

| 其余检查 | 最终 C 的实测 |
|---|---|
| device 专项、用户最终规则、会话边界 | 10 包 device 专项 181 个顶层、1,259 个子项通过。另有 5 个顶层、9 个子项的最终规则与会话边界检查通过。 |
| race、静态检查与编译 | 11 包定向 race 的 220 个顶层、1,341 个子项通过，另有 `internal/auth` 全包 race 的 9 个顶层通过。以上专项无跳过。相关包 vet、原生服务编译、本轮 15 个 Go 文件 gofmt 及差异空白检查通过。 |
| payload fuzz | 3 个 worker，30 秒目标窗口，349,165 次执行，7 个新增覆盖输入，零失败。 |

额外复核了矩阵比较器和参考项目归档。矩阵比较器的变异夹具要求显式传入捕获路径。第一次误用通用 unittest discovery，11 个子项均因没有载入样本而报错。按夹具入口传入本轮 C 的捕获后，11 种损坏记录的拒绝断言均通过。参考项目既有 48 条 HTTP 捕获经原比较器重算，生成的 36 行差分与归档逐字节相同。[比较器变异用例](../service/test_compare.py) · [参考比较器](../reference/compare.py)

完整套件的 16 个跳过用例、28 个无测试文件的包和没有可运行测试的 `internal/translator` 列在检查记录中。生命周期的独立完整包检查还列出了 4 个 PostgreSQL 集成用例的环境条件以及一个选择器在一个包没有匹配项。[检查汇总工具](checks.py) · [生命周期记录](lifecycle-checks.json)

## 开关、回退与验证边界

全局开关为 `oauth.providers.codex.device-fingerprint-mode`，取 `off` 或 `device`，默认 `off`。缺失字段的补齐由独立布尔项 `device-fingerprint-inject-missing` 控制。凭证级 `codex_device_fingerprint` 可覆盖全局。要完全关闭，须同时清除或关闭仍强制 device 的凭证。旧 duplex 保留其握手和冻结策略，要求立即生效时应结束并重建相关会话。[配置示例](../../../config.example.yaml) · [逐载体行为](../README.md#字段差分)

普通凭证保存的身份一致性修复在 off 下也有效。回退服务二进制可使用下方还原的 B，届时本轮已复现的保存和写帧缺陷也会恢复。历史文件中已经误写的身份需要从可信备份或重新登录恢复。若观察到跨成员、工具父引用或 socket 归属错误，应停用受影响的记录和连接，从保存后的冷读及真实握手核对归属。若仅有延迟回归，复测时应固定请求大小、并发、重用方式和 CPU 配额，并同时观察错误、重拨和 p95/p99。

测量使用本地合成凭证和可控上游。真实上游兼容、远端 Home 生产者的字段一致性和全天资源趋势尚待单独验证。长连接的既有 `terminalResponseIDs` 会随不同终态响应累积。本轮的有界结论适用于 device 提示缓存。上游已经收到的帧无法撤回。[历史传输行为及范围](../transport/README.md)

## 重建与复算

从仓库根目录运行。基线包含上一轮未提交的 Go 文件。按相对路径的 Path 组件排序，将每个相对路径、NUL、文件内容的二进制 SHA-256 依次送入 SHA-256。覆盖 `cmd/`、`internal/`、`sdk/` 下全部 Go 文件及根 `go.mod/go.sum`。B 为 2,489 个文件、`d8b86af493b87ee5660b5581e32e7dc443d5849681a98d1b236043a1120f963b`。C 为 2,492 个文件、`8e8c2462a0f5211c3add929ebe3774d2f7422253c48903a64b3f199eab633018`。独立还原的 B 与冻结副本逐文件相同。[H 到 B 的 Go 补丁](baseline-go.patch.gz) · [B 到 C 的生产和测试差异清单](sources.json)

```sh
trial=$(mktemp -d)
mkdir "$trial/B"
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial/B"
suite=docs/codex-device-audit/round3
svc=docs/codex-device-audit/service
gzip -dc "$suite/baseline-go.patch.gz" | (cd "$trial/B" && git apply -)

python3 -B "$suite/compare_accounts.py" "$suite/baseline-accounts.jsonl.gz" "$suite/candidate-accounts.jsonl.gz"
python3 -B "$svc/compare.py" "$suite/baseline-matrix.jsonl.gz" "$suite/candidate-matrix.jsonl.gz" > "$trial/matrix.jsonl"
gzip -dc "$suite/matrix-diff.jsonl.gz" | cmp - "$trial/matrix.jsonl"
```

重新部署需已安装的本地 Alpine 镜像、Docker、Go 和 OpenSSL。脚本从本地源码编译，容器完成即删除。每次启动生成独立的证书、配置和 auth 目录，前端使用相同的测试 key，观测文件写入 `trial` 下的新目录。复核后可删除该临时目录。[服务启动及销毁](../service/run.sh) · [合成凭证与公开 URL](../service/README.md)

```sh
sh "$svc/run.sh" "$trial/B" "$trial/B-accounts" isolation
sh "$svc/run.sh" "$PWD" "$trial/C-accounts" isolation
python3 -B "$suite/compare_accounts.py" "$trial/B-accounts/isolation.jsonl" "$trial/C-accounts/isolation.jsonl"
sh "$svc/run.sh" "$trial/B" "$trial/B-matrix"
sh "$svc/run.sh" "$PWD" "$trial/C-matrix"
python3 -B "$svc/compare.py" "$trial/B-matrix/wire.jsonl" "$trial/C-matrix/wire.jsonl"
sh docs/codex-device-audit/commercial/verify.sh "$trial/checks"
python3 -B "$suite/checks.py" "$trial/checks" > "$trial/checks.json"
```
