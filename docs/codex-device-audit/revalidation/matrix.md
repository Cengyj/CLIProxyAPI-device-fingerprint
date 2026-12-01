# 本轮隔离 Responses 矩阵与参考入口

本轮起点是 `/Users/ceng/Downloads/CPA-session-full-review-20261130/baseline`，即收到任务时的完整工作树快照，并非 `git archive HEAD`。起点已有未提交的 session/full 实现。用该快照新构建的 Linux arm64 程序 SHA-256 为 `176b8dc896366f07f9b073c38c73e82e97c64da86c713721df2a277a33ef6e26`。它恰好等于旧 convergence 报告的最终候选程序；所以不能把旧报告中针对干净 HEAD 的红色结果称为本轮起点结果。

所有新部署记录在 `/Users/ceng/Downloads/CPA-session-full-review-20261130/matrix`。接收端拥有 `network=none`，CPA、sub2api、PostgreSQL、Redis 和客户端加入它的 network namespace，只使用 loopback。没有宿主端口发布。合成 OAuth 无 refresh token，实验独立下游 key、证书、账号和工作区均只用于本地。既有容器只读取了 image、命令与 `/proc/1/exe` 摘要，见 `existing-services.json`；未修改或重启它们。

## 当前起点与接收端复现

冻结起点已经通过普通 Responses/SSE 的 1,200 轮硬断言：三成员、四模式、每模式每成员 20 段五轮对话；每轮使用实际收到的助手回执构造下一轮。每成员每模式有 50 轮同时包含两处 turn。头/体冲突短样本在 session/full 已共用 S/T/W；管理员单侧 override/filter 和按原字段存在性决定的 default 也已正确。这些既有行为以本轮实收保护。

本轮另在公开 `/v1/chat/completions` 入口复现了缓存遮蔽会话的问题。固定已认证调用方和 `conversation.id`，三轮分别提供 `cache-1`、`cache-2`、`cache-3` 及不同显式请求 ID。冻结起点的 JSON、SSE 各得到三个不同 T；三轮缓存键仍各自保留。原始请求、接收端报文和完整终态见 `final-lab/baseline-chat.jsonl.gz`。这个结果与旧 17:25 普通 Responses 的失败不同。

## 参考项目的本轮实收

sub2api 的 3,698 个后端文件先记录 SHA-256，再用本地已有 Go 1.27.4 重新构建，`GOPROXY=off GOSUMDB=off`，未改源码。新程序摘要为 `bfb9d032672db0ec91bcf5d05ae03accaa8c10818b5b7e536c552d0fe3a393af`，新导入器摘要为 `a9942dae471942a7edba9192e7a4dc79e2fef32ba6eb6ade9a95cd85087db3db`。两者与历史可执行文件逐字节一致，但本次运行的是新构建文件。参考主矩阵也完整运行 1,200 轮。目录名为0.2.26的这份源码，其 `cmd/server/VERSION` 实际嵌入0.2.25；构建记录保留这一差别。

以下计数对每位成员都成立；斜线表示出现次数/不同值数。CPA 栏由本轮冻结起点和最终候选分别实收通过。

| 项目/模式 | 安装：独立头、平级体、头turn、体turn | 独立 S | 独立 T | W | 显式请求ID的最终值 | 缓存键 |
|---|---|---:|---:|---:|---:|---:|
| CPA off | 0/0、25/5、25/5、25/5 | 100/20 | 100/20 | 100/20 | 100/100 | 100/20 |
| CPA device | 100/1、100/1、50/1、50/1 | 100/20 | 100/20 | 100/20 | 100/100 | 100/20 |
| CPA session | 100/1、100/1、50/1、50/1 | 100/1 | 100/20 | 100/20 | 100/100 | 100/20 |
| CPA full | 100/1、100/1、50/1、50/1 | 100/1 | 100/1 | 100/1 | 100/100 | 100/20 |
| sub2api off | 50/10、25/5、25/5、25/5 | 100/20 | 0/0 | 100/20 | 0/0 | 100/20 |
| sub2api device | 100/1、100/1、50/1、50/1 | 100/20 | 0/0 | 100/20 | 0/0 | 100/20 |
| sub2api session | 100/1、100/1、50/1、50/1 | 100/1 | 100/20 | 100/20 | 100/20 | 100/10 |
| sub2api full | 100/1、100/1、50/1、50/1 | 100/1 | 100/1 | 100/1 | 100/1 | 100/10 |

计数之外，`matrix_analyze.py` 逐轮断言 CPA 的 S 在 session/full 同主体逐字一致、不同成员不同；T 每段五轮相同、session 段间不同；full 的 T=S；W=T+`:0`；四处安装相同；两处 turn 与独立字段相同；缓存、工具关联及显式请求 ID 与自身 off 的值一致。所有原始头多值均保留在实收记录，逐字段新增/替换/删除另存，不以计数相同代替值比较。

参考项目 session/full 把独立请求 ID 改为 T，并在部分缓存键等于其捕获的原正文 session 时改写该键。它的 conflict 样本在四模式（包括自身 off）将嵌套 `9007199254740993123` 变为 `9007199254740993000`；CPA 冻结起点四模式保持精确。这里记录参考行为，不将其当作 CPA 的目标。

## 入口和阶段的证据范围

| 入口 | 本轮验证层级 | 结果/源码关系 |
|---|---|---|
| 两项目普通 Responses JSON/SSE | 本地端到端 | JSON 各模式两轮、SSE 主矩阵；检查合成选中成员、工作区、上游路径、真实回执、唯一成功终态。 |
| 两项目 compact | 本地端到端 | `/v1/responses/compact` 收单个 JSON。sub2api 四模式上游正文均只有 input/instructions/model，安装头不随模式收敛。CPA 按自身 compact 路径记录。 |
| sub2api 公开 WSv2 | 本地端到端 | 四模式各两轮；续帧引用首轮真实 response ID。每模式一条上游连接、两帧，ctx_pool 在续帧提交含真实助手回执的完整历史。首帧安装沿用客户端值，续帧无安装。 |
| sub2api 启用 WS 账号的公开 HTTP | 本地端到端 | 四模式各一次，实际仍走 HTTP 上游。`openai_gateway_forward.go:113` 经 `resolveOpenAIWSDecisionByClientTransport` 限制公开 HTTP 的传输。 |
| sub2api 内部 Forward 转 WS | 源码说明 | `openai_gateway_forward.go:575` 每次尝试先清空 staged IDs，非 compact 才为本账号准备一套值；`openai_ws_forwarder_v2.go:74` 合并 turn 后应用该套值。这里没有把公开 HTTP 误称为 HTTP→WS 的实收。 |
| sub2api 公开 ctx_pool WS | 源码说明与上面实收相互验证 | `openai_ws_forwarder_ingress.go:787` 直接构造 WS 头，未经过普通 Forward 的 staged IDs 准备阶段。`openai_ws_forwarder_payload.go:148` 只应用已存在的 staged IDs。 |
| CPA 8.1.4 历史行为 | 只读源码追溯 | `codex_executor_request.go:158` 的 cacheHelperDoc 已处理显式 prompt_cache_key、ProviderSessionUUID 和入口回退；第242行以 cache.ID 预填 Session-Id；第536行的 SIWC 与第562行的普通路径对请求 ID 有不同既有处理。历史项目未运行或修改。 |

参考文件摘要和实际读取的 Git 状态位于 `reference-reading.json`。未对真实上游、真实缓存命中或计费效果作推断。

## 可复现命令与停止

从 CPA 根目录运行，所有输出目录都应是新目录。冻结起点应使用任务开始时保存的工作树，而非 HEAD 导出。构建命令及环境记录于各 `build.json`。

```sh
probe=docs/codex-device-audit/revalidation
lab=/absolute/new/lab
python3 "$probe/matrix_run.py" start "$lab"
python3 "$probe/matrix_run.py" baseline "$lab" --binary /absolute/frozen-baseline/server
python3 "$probe/chat_probe.py" baseline "$lab" /absolute/frozen-baseline/server
python3 "$probe/matrix_run.py" sub "$lab" --reference-build /absolute/rebuilt-reference
python3 "$probe/matrix_run.py" sub-ws "$lab" --reference-build /absolute/rebuilt-reference
python3 "$probe/matrix_run.py" stop-reference "$lab"
python3 "$probe/matrix_run.py" candidate "$lab" --binary /absolute/candidate/server
python3 "$probe/chat_probe.py" candidate "$lab" /absolute/candidate/server
python3 "$probe/matrix_analyze.py" "$lab" /absolute/results
python3 "$probe/matrix_run.py" stop "$lab"
```

`--reference-build` 目录包含本次重建的 sub2api、labfixture 和与只读源码对应的 `source-manifest.sha256`；其父目录 `scripts/ws_receiver.py` 是历史本地 RFC6455 接收器的副本。此脚本会校验参考源码与已知确定性构建摘要，不拉取 Docker 镜像。

## 最终候选结果与证据

最终候选来自 `/Users/ceng/Downloads/CPA-session-full-review-20261130/candidate-final` 固定副本，Linux arm64 程序 SHA-256 为 `7c92d0fee584bcf24fc2ecb5c3a2182e6ea741944337ee6807b3332f99dd91a3`。主矩阵最终候选 1,200 轮与参考 1,200 轮均成功；另有起点 1,200 轮。候选各成员四模式的 100 条报文，与起点配对后全部上游字段逐值相同。完整逐字段差异（含空差异）在 `final-results/baseline-candidate-deltas.jsonl.gz`，各自对 off 的差异在 `final-results/candidate-and-reference/paired.jsonl.gz`。

新增 Chat 判别样本包含普通 conversation、原始重复 prompt_cache_key、metadata.user_id 与 legacy conversation_id 共存三种形状；JSON、SSE 各三轮，共18次。六组起点样本均出现三个 T，最终每组得到一个稳定 T；显式三种缓存键和每次独立请求 ID 保留，重复键维持既有第一个 cache 值的行为。比较 `final-lab/baseline-chat.jsonl.gz` 与 `final-lab/candidate-chat.jsonl.gz`。这说明本轮修复的是兼容入口被缓存优先级遮蔽的根会话，而不是改变已通过的原生 Responses 语义。

管理探针共 42 条记录：缺少/错误管理 key 及误用下游 key 均返回 401（3条）；成功管理读写返回200（23条）；过期 ETag 返回412（5条）；新非法模式返回422（5条）；另有6条上游效果记录。历史无效值在无关编辑后保留，能力头为 `off,device,session,full`，响应 no-store 和内容摘要 ETag 均检查。off→session→off→device→full 的保存与上游结果相符。这里只驱动面板所用 API，没有进行浏览器 DOM/鼠标测试。

文件与调用方边界在 Linux tmpfs 和 macOS host-bind 上各运行31条。覆盖两把已认证 key 的 T 分离、full 对外同值、根和子线程、512字节共同前缀、重复头和两个别名、精确大整数、匿名新调用、相同显式安装的不同成员、换文件与合成token刷新、无效文件覆盖、真正选用内层SIWC、来源不足降级、删除/同名重建/禁用及回滚。tmpfs 两次删除首次观察拒绝为229/231 ms，禁用222 ms；host-bind 为291/296 ms、禁用248 ms，均在第一次探针轮询得到400。时间含客户端启动与请求往返，不能当作精确watcher内部延迟。

最终三个实验目录的 `containers.json` 均为空，本轮所有实验容器已停止。早先中间候选的 `lab`、`candidate-build`、`evidence` 目录原样保留，其二进制 `a055803e…` 的记录不用于宣称最终代码通过；最终证据统一位于 `final-*` 目录。结束后再次核对参考项目3,698个文件，无内容变化。可重复执行以下停止命令（不会选择其他部署）：

```sh
python3 docs/codex-device-audit/revalidation/matrix_run.py stop /Users/ceng/Downloads/CPA-session-full-review-20261130/matrix/final-lab
python3 docs/codex-device-audit/revalidation/matrix_run.py stop /Users/ceng/Downloads/CPA-session-full-review-20261130/matrix/final-boundary-tmpfs
python3 docs/codex-device-audit/revalidation/matrix_run.py stop /Users/ceng/Downloads/CPA-session-full-review-20261130/matrix/final-boundary-bind
```

完整脱敏报文包为 `/Users/ceng/Downloads/CPA-session-full-review-20261130/matrix/final-evidence/wire.tar.gz`，SHA-256 `2120862185159d853a17629e696a63c997e0a84dab99159b111bd71998b01e7a`。其中保存原始输入、上游头多值及正文、完整终态、运行进程摘要、构建参数、停止状态和取证脚本。打包前按所有实验key、合成token和内部管理秘密逐字节扫描；部署config和秘密文件不入包。计数、配对结论及退出状态分别是 `final-results/summary.json`、`final-results/candidate-and-reference/counts.json`、`final-status.json`，均位于上述matrix目录。

配置和文件边界重跑使用同一个最终二进制，各自创建新的lab，避免覆盖记录：

```sh
legacy=docs/codex-device-audit/convergence/matrix
python3 "$legacy/management.py" /absolute/candidate/server /absolute/main-lab
python3 docs/codex-device-audit/revalidation/matrix_run.py start /absolute/new-tmpfs-lab
python3 "$legacy/discriminators.py" /absolute/candidate/server /absolute/new-tmpfs-lab
python3 docs/codex-device-audit/revalidation/matrix_run.py stop /absolute/new-tmpfs-lab
python3 docs/codex-device-audit/revalidation/matrix_run.py start /absolute/new-bind-lab
python3 "$legacy/discriminators.py" /absolute/candidate/server /absolute/new-bind-lab --storage host-bind
python3 docs/codex-device-audit/revalidation/matrix_run.py stop /absolute/new-bind-lab
```

最终离线分析首次遇到一项探针兼容错误：宿主Python 3.9不支持 `zip(strict=True)`。改为显式等长断言后使用普通zip，按原始记录完整重跑通过；服务原始记录未重写。失败日志为 `final-analyze-python39-before.log`，最终成功输出为 `final-analyze.log`。此项在 `final-status.json` 单列为分析器失败及修复，不记为产品失败。最终包还包含逐字段配对结果、源文件清单和这份失败记录。
