# Codex 指纹收敛：2026-11-30 当前工作树复核

本轮从 `aa960ef46629fafb40a136412dbd849007f059ef` 加开工时未提交修改开始。比较基准是固定文件副本，而非干净 HEAD，也不是历史 8.1.4。目标是修复已有收敛和必要接入；没有增加配置项、HTTP 接口、外部依赖、账号体系或存储基础设施。跨包私有归属复用现有 Auth，并增加两个不持久化的只读 scope getter。

已完成源码审查、缺陷修复、最终全仓/race/fuzz、固定版本服务前后对照和独立性能测量。最终代码输入为 `candidate-accepted`；该快照之后只更新文档，Go源码/测试和模块文件哈希一致。完整原始证据目录：`/Users/ceng/Downloads/CPA-fingerprint-audit-20261130-current`。配套：[行为合同](contract.md) · [验证记录](verification.md) · [性能结果](performance.md) · [变更归属](changes.md)。

## 输入和证据边界

开工时间为北京时间 2026-11-30 20:55:57。`starting-head.txt`、`starting-status.txt`、`starting.diff`、`starting-tree.json` 记录了实际输入；`baseline/` 固定了 3116 个 tracked/untracked 非 ignored 文件。开工已有 config/example、功能及管理文档、panel/service 脚本、文件凭据生命周期及选择测试、convergence/revalidation 等改动；本轮不撤销这些改动。最终必须按 baseline 与候选的文件哈希差异确定本次贡献，不能用 `git diff HEAD` 代替。

参考源码 `/Users/ceng/Downloads/sub2api-0.2.26` 和历史源码 `/Users/ceng/Downloads/CLIProxyAPI-8.1.4` 均没有 Git 元数据，可验证输入在 `reference-sources.json`；不为它们虚构 HEAD。参考项目用于理解原始身份、attempt 快照、产物兼容和连接归属；历史版本用于解释演进，未用于大范围回滚。8.1.4 本轮只做源码对照，没有作为本次性能/报文 A/B 的旧端，也未重跑其全套测试。

早期两份新测试曾误放进 baseline，生产源码未改。已移至 `baseline-probes/`，恢复后的完整性清单为 `checks/baseline-integrity-restored.json`。污染期间的全仓 retry 日志不作为干净基线认证；最终红测均用外部 `go -overlay` 注入新探针。详细披露见 `checks/baseline-probe-disclosure.txt`。

## 实际阅读与调用链

三个分工记录包含逐模块阅读范围：证据目录的 `identity/report.md`、`session/report.md`、`service/report.md`。主复核补读原始请求/turn、普通 HTTP 请求准备、压缩、缓存来源、协议转换边界和最终规则，并交叉审查三个分工修改。

| 链路 | 核实的关键连接 |
|---|---|
| 配置与热更新 | config 类型/迁移/YAML/API 校验 → watcher config reload/diff → Service 配置快照及 executor 重绑 → 实际文件覆盖策略 |
| 文件与凭据 | filestore/管理导入 → 原始文件来源绑定 → watcher synthesizer → Manager Register/Update/Load → 选择/prepare/refresh → 三向保存合并 → 替换/禁用/删除及 scoped cleanup |
| 原始身份与尝试 | 公共 handler/SDK Options → CodexTurnSource → Manager 实际选中凭据及 before/after 拦截器 → resolver 的普通/SIWC 分支 → 当次正文/头/压缩回退共享准备结果 |
| HTTP/协议 | 原生 Responses、Chat、Messages 转换 → cache prefill/payload finalize → ordinary HTTP 专用投影 → credential/model 最终头 → execute/stream/compact；图片直发与已有 Responses 转换 helper 分开核查 |
| WS/duplex | 公共 normalization/tool plan → selected attempt owner → 内建 auto/WS executor → 连接及 response receipt → instructions/tool/reasoning → 目标 response interrupt/steer → 重试/升级失败/取消/释放 |
| 公共影响范围 | auth conductor 和结果记录、SDK executor wrappers、公共 Responses forward、watcher lifecycle；Claude/Gemini/xAI/配置供应商经真实 service 及内建 executor 做前后对照 |

## 已定位的问题与修改

1. **Manager 注册归属冲突。** 两个 Manager 的同 ID/epoch 文件凭据可相互提交 prepared/refresh 结果，共用 resolver 也可借到对方稀疏 member hint。新增私有注册 namespace 作为现有归属的一部分，保存前拒绝外来注册；resolver 只在同注册内恢复提示。没有改变公开 `S/T`。
2. **私有会话缓存碰撞。** instructions、工具、reasoning 原 key 在不同 Manager 同 ID/epoch 下碰撞。复用现有文件 lifetime scope 加入三处私有 owner hash。instructions/工具沿既有session/full门控；reasoning沿既有Enabled门控包含device，当前仅支持Claude协议转换来源；clone/同生命周期保持，替换/禁用/重建隔离。没有新建第二套缓存。
3. **文件替换后旧请求越界。** 迟到 401 可给新成员标记 rejected 或使用其 token 重试；原有回归本身缺 `fmt` 导入，修正夹具后实证。刷新入口、锁内再检查和提交边界验证选中 lifetime；完整 Manager 的结果记录也绑定该 lifetime，包含流式输出后错误、计数成功、401 特殊记账及 ResultPolicy 重建结果的情况。模式/禁用切换期间真正成功的 token 轮转仍按相同注册/secret/version/主体三向保存，但不授权旧 dispatch 重试。
4. **禁用再恢复持续 503。** 用过的文件禁用时 aggregate 置 unavailable，模型 registry 清理后 ModelStates 为空，恢复缺少重算。只在真实 Codex 文件 disabled→enabled 边界重新计算，并覆盖保存后并发结果合并；已有拒绝 bearer、终止认证错误和有效模型阻断仍保留。
5. **迟到 response 事件混用当前状态。** A 完成、B 已创建后，旧 A terminal 会结束 B 的活动状态/receipt，公共 forward 还可能把 B 工具填入 A。仅在实际合格session/full的执行中，按 response ID 保留目标设置并隔离旧 terminal、item、delta 和 in_progress/queued 状态事件，旧事件仍转发；旧 401/403/429 继续原凭据健康与连接终止语义。新增测试使用实际上游 response/call ID 续接，未预填完整 call/output 冒充恢复。
6. **验证脚本过期。** 旧 device 报文比较器把 aa960ef 已有效的普通 HTTP 五头投影当回归；旧 selector 漏掉 session/控制/工具测试。限定普通 HTTP 修正比较规则，补入变异拒绝测试；扩大实际专项/race selector，并为每种模式加入真正生效的 Codex 正向对照。探针的认证 marker 曾早于执行器重载完成；改为等待本轮配置日志的完整 client load 结束，再发被测请求，不重试或放宽原始断言。新旧探针对固定基线的报文比较无漂移。

中间候选的回归也保留记录：resolver 一度按 lifetime 隔离，破坏同注册稀疏提示恢复；过严提交检查一度丢掉设置切换期间已轮转 token。另有过严的 stale patch 判断误拒绝独立 SIWC/outer 成功分区，以及全部分区已过期时原有 SDK no-op 返回契约。最终按已有分区版本规则筛选结果，以当前快照保存安全分区，保留必要错误并丢弃旧主体副作用。原有效断言与新有文件来源的实证均保留；这些中间失败不能写成开工缺陷或仅修改测试期待值。

7. **原始 Unicode 证据失真。** 独立 fuzz 找到裸无效 UTF-8 cache；旧解析器保留字节而标准 JSON decoder 替换为 U+FFFD。新增显式有效性检查，不让它构成身份依据；含转义的 cache/session 只对该字符串标准解码，避免异常 surrogate 吞掉后续字符。保存失败种子及基线红测，不改业务正文。

## 保留的实现

保留 aa960ef 普通原生 Responses HTTP 的五头投影、有条件原缓存转换和每逻辑调用 turn/time；不按旧文档恢复成“所有 session/cache 一律不变”。保留按实际选中尝试准备工具、插件顺序、payload/credential/model 最终规则、已验证 parent、连接 receipt 与 session instruction baseline 的区别、reasoning 兼容性校验、SDK wrapper 自身清理和 scoped 转发。现有安装身份解析、四模式配置和 SIWC 选择没有另建一套策略。

## 三阶段复核

- 第一阶段固定输入，检查历史记录/selector/构建条件，以 baseline + 新探针重现归属、401、迟到事件及服务恢复问题。
- 第二阶段局部修复并跑关联单测与真实回环服务；对中间回归保留红绿证据，复测原有效断言。
- 第三阶段交叉只读审查完整公共调用链，检查 MarkResult 等后续边界、旧非终止事件、非 Codex 影响，再以最终输入执行全仓、race/fuzz、部署对照与独立性能测量。

## 可复现的检查入口

```sh
# 固定输入、实际 selector、build tag 与全部退出码均另有文件记录。
GOFLAGS=-p=2 GOPROXY=off GOMAXPROCS=2 \
  sh docs/codex-device-audit/commercial/verify.sh /absolute/new-result-directory
GOPROXY=off GOMAXPROCS=2 go test -p=2 -mod=readonly \
  ./sdk/cliproxy/session -run '^$' \
  -fuzz '^FuzzCodexResponsesOriginalCacheEvidence$' -fuzztime=30s -parallel=2
GOPROXY=off GOMAXPROCS=2 go test -p=2 -mod=readonly \
  ./internal/runtime/executor/helps -run '^$' \
  -fuzz '^FuzzCodexSessionTurnCarriers$' -fuzztime=30s -parallel=2
GOFLAGS=-p=2 GOPROXY=off GOMAXPROCS=2 \
  sh docs/codex-device-audit/service/run.sh "$fixed_source" "$new_output" convergence
# service 的 scope、native-scope、callers、isolation、matrix 分别执行，不互相代替。
```

`verify.sh` 实际 feature selector 为 `Codex|Responses(Websocket|.*Interrupt|Steer)|PrepareRequestAfterAuthPreservesOriginalRequestSession`，race 在此基础上包含刷新、持久化、连接清理和配置热更。增加了 session/cache 包；最终是否命中以 JSONL 的 run/pass 事件为准，不能只看命令存在。普通 `go test ./...` 不会执行带 Linux/service tag 的独立服务探针。

新增缓存 fuzz 用标准库流式 decoder 保留重复键建立独立 oracle；不复制被测算法。新增慢接收测试通过实际有界输出队列及上游终止事件建立暂停点，在不先 drain 队列的情况下取消，验证上游关闭、producer 退出、单次发送与 WS 状态/锁释放。它覆盖四模式 × HTTP SSE/WS stream/duplex，属于真实 loopback，不冒充独立部署的慢客户端容量实验。

## 明确边界

- 实验采用专用目录、合成凭据和本地可控上游；没有调用真实 OAuth/SIWC 刷新服务，没有证明真实厂商的缓存命中率、计费或网络性能。
- SIWC、图片转 Responses、失败/取消的许多组合由内建 executor/Manager/公共 handler 的真实 loopback 或局部测试证明；独立服务没有穷举这些维度的笛卡尔积。公共图片直发与 Responses 转换 helper 不混称同一路径。
- 远程存储、多节点协调和任意第三方插件未实网部署；保留现有相关回归，不把测试数量等同这些覆盖。
- 无 response ID 的乱序消息无法可靠推断归属；保留原行为。旧 failed/error 超出既有 16 个 response settings 的保留窗口时不强猜历史归属。其他明确旧 ID 的 item/delta 不写入当前状态。
- 性能数据限于本机、给定输入/并发与本地接收端。64 条历史输入不是数小时真实对话；短测不是生产容量或内存长期稳定性证明。

## 最终服务结果

最终生产候选为 `candidate-accepted`。主服务比较使用相同冻结探针 `probe-reload-barrier-v2`：开工基线 `service/linux-baseline-barrier-v2` 对最终 `service/linux-accepted`，不是历史8.1.4。六组实际运行均通过。

| 比较 | 实际结果与证据 |
|---|---|
| 四模式协议、compact、Chat/Messages转换、真SSE、WS及WS→HTTP实际工具恢复 | `service/accepted-comparison/convergence.json`：117对记录；原始证据、最终规则及发送行为一致 |
| 旧矩阵按当前有效合同 | 38对记录；已过期的普通HTTP头规则修正有15种变异反证 |
| 非Codex及公共入口 | 65对：原生Claude Messages、Gemini generateContent/streamGenerateContent、xAI Responses SSE/WS；公共Responses转Gemini/xAI；另含Codex API Key、Claude OAuth/API Key及OpenAI-compatible |
| 多账号、调用者与控制 | 1360对账号隔离、24对caller transcript、四模式48条ownership；实际response/call引用、合法/越权interrupt及连接归属一致 |
| 生命周期 | Linux前后五阶段均通过，上游发送 `[1,1,0,1,0]`；无关Claude文件内容/mtime不变 |
| Mac恢复503实证 | 固定基线多次恢复后503；`candidate-release` 同probe、同CA overlay五阶段通过。随后accepted只改缓存Unicode取证，85个认证/必要服务集成生产文件哈希相同；见 `service/accepted-mac-auth-source-equivalence.json`，不冒称Mac重新跑了accepted |

路径、关键及多值头、完整正文、工具关联、下游响应头/事件顺序/状态码、发送数与连接拓扑都在比较范围内。结果证明本次所测场景没有引入非预期差异；不将其表述为任意供应商、任意故障组合都已穷尽。

普通最终Linux服务 SHA-256：`a6b0789094335dae7ac5758e986a591e98ee28c0a452b882e54d69d097b3a28b`。matrix的构建输入不同，其 SHA 为 `33f83ba416c85313e383aef1db76f8f2a1791a1e1d01e83269dc74c519b28df4`。所有组及probe、镜像、selector细节在 `service/accepted-builds.json`。

本次基线/最终12个实验容器均已移除，实验进程为0，原有服务保留。Docker因开工磁盘耗尽卡住，经用户授权按已记录PID停止/重启后恢复，175个原容器仍在，没有删卷/数据。最终原服务4399返回200，8318的未授权models请求返回预期401。详见 `service/checks/accepted-cleanup.json` 和 Docker恢复记录。

## 最终质量检查

完整命令、selector、构建输入、失败分类及跳过项见 [验证记录](verification.md)。最终全仓110包通过，专项和race通过；35个新增产品测试全部实际运行于全仓/专项/race，两个独立服务测试另有真实服务结果。三类30秒fuzz、macOS及Linux arm64构建通过。

全仓 `go vet ./...` 保留两个与基线相同的无关告警（plugin测试复制锁、Claude interactions转换器不可达代码）；受影响包vet通过。16个全仓测试跳过及2个race分配预算跳过均已逐项披露，没有把外部live/corpus/PostgreSQL缺失当作已通过。

## 性能结论

[完整测量与边界](performance.md) 使用相同输入、Go构建条件、8worker及三轮交错A/B；性能期间没有并行编译/race/服务压测。128KiB正文末尾cache取证从8.938降到6.835µs（−23.5%），普通字段仍零分配；无cache大正文基本持平。Unicode转义字段标准解码增加约161ns、96B和6次分配，这是明确保留的正确性成本。

并发HTTP20场景的每操作摊销耗时（ns/op）中位变化约−1.9%至+4.0%，分配基本持平，所有请求/回退次数符合合同。WS各模式均零重连；短样本device上升在较长复测未重现。较长复测full WS和session回退仍有尾延迟波动，已原样列出，不宣称整体提速或“性能零影响”。非资格API Key与公共Gemini/MarkResult基准也有前后数据。

本轮没有提交、推送或替换用户运行服务。改动已留在原工作区，开工改动保留；[变更归属](changes.md) 按固定开工副本区分。完整交付输入/证据清单和最终清理状态保存在证据根目录。
