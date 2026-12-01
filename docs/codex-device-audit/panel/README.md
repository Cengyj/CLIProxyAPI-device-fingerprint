# Codex OAuth 面板与连接隔离验收

## 镜像内置面板（2026-12-01）

指纹镜像现在包含 `management-ui/` 中带四模式选择器的单文件面板及其来源清单。
`MANAGEMENT_BUNDLED_PATH` 指向镜像内资源；默认官方面板来源使用它，不受旧
`static/management.html` 或后台官方面板更新覆盖。明确的 `MANAGEMENT_STATIC_PATH`
或自定义 `management.panel-github-repository` 仍按原配置选择面板。

构建先校验压缩包，发布前从实际服务读取 `/management.html` 并核对内容摘要及
认证后的四模式能力头。重建和来源见 [management-ui 说明](../../../management-ui/README.md)。
下文是历史面板实验，不代表镜像曾经自动包含这些前端改动。

2026-11-30，从后端 `f45f577bdb4279072ce973f6e1c5f6b5dc460058` 和独立管理前端 v1.29.2（`3866a16878b04c19627ef0db06a33f5cd79878cf`）开始，两处初始 Git 状态均干净。已运行的旧后端镜像为 `cpa-local/cliproxyapi:device-82a8e6125544`。只读请求本地端口 8318 的 `/management.html`，其 SHA-256、容器现有静态文件和官方 v1.29.2 资产三者均为 `b1b2785807c91cfea418fb0ae36607405140c639deef993174d62ba6cd6bcd74`。新产物在另起的网络隔离服务验收。[官方发布记录](https://github.com/router-for-me/Cli-Proxy-API-Management-Center/releases/tag/v1.29.2)

上述提交和下表是当时的面板实验记录。当前后端可保存四档，当前行为及接收端结果见[会话收敛验收](../convergence/README.md)。

## 当时的交付范围

| 选项 | 状态 | 实际行为 |
|---|---|---|
| 关闭 off | 支持、默认 | 沿用 CPA 的格式翻译、缓存及头部处理 |
| 仅设备 device | 支持 | Codex OAuth Responses 请求使用既有稳定安装 ID，普通 OAuth 自动补齐安装字段 |
| 设备+会话 session | 禁用 | 历史值仍按关闭执行 |
| 完全收敛 full | 禁用 | 历史值仍按关闭执行 |

参考项目的设计说明将后两档用于使共享 OAuth 的多个真实客户端在上游呈现为单一会话或线程。本次交付未包含这种跨调用方身份掩盖能力，四档整体验收未达成。管理 API 新写不支持值返回 422；修改其他设置时保留原值。历史 session/full 在本次升级时不会激活。

全局下拉对应 `oauth.providers.codex.device-fingerprint-mode`。按凭证非空 Attributes → 凭证顶层非空 Metadata → 全局默认取模式，忽略大小写与外围空白。凭证 `codex_device_fingerprint: off` 可以单独关闭该凭证。显式 `codex_installation_id` 只在设备处理已经开启时参与解析。API-key 凭证沿用独立路径。

普通 OAuth 平面安装字段、已有 JSON 字符串 turn 中的安装值、独立安装头和已有多值 turn 头均沿用原规则。SIWC 和 WS 控制帧只处理已有且受其协议支持的载体。平面和嵌套 session、thread、window、turn、开始时间及 X-Client-Request-Id 没有新增写入；Conversation、ProviderSessionUUID、prompt_cache_key 沿用原语义。内置处理先于管理员最终覆盖与删除。更多字段、异常输入、HTTP 重试及路由限制见[设备协议说明](../../codex-device-fingerprint.md)。

## 调用链、变更和保护

| 实际入口 | 改变 | 回归覆盖 |
|---|---|---|
| 面板搜索 → Codex 组 → SelectSetting → visualConfigAdditions → useConfigDocument | 单个下拉读取全局文档值。未编辑不补默认，七语种、单项禁用、键盘导航接入现有控件。视觉编辑会对无法保真的共享锚点修改定位到字段，引导进入源码模式 | UI、映射、并发与语言测试；真实 Chrome 保存和刷新。逐前端文件清单见《面板交付说明》 |
| ConfigV8 GET YAML → CORS → 配置客户端 | 在同一认证 GET 中读取能力头 X-CPA-Codex-Fingerprint-Modes、ETag 和文档。能力绑定当前管理连接 revision。旧后端未声明时冻结下拉 | 管理响应与 CORS、三种新旧组合 |
| 预览 → 可视化 PATCH 或源码 PUT → 文件 CAS → 配置热重载 | 比较更新前后有效字段，复用 YAML 别名、合并解析；条件写携带 If-Match，多步保存推进 ETag，冲突复用草稿恢复 | 字段级 422、未触碰旧值、锚点、删除、大小写；真实并发保存与读回失败恢复 |
| watcher diff、选定 OAuth → CodexDeviceResolver.Resolve → WS 冻结主体 | 运行时、日志和管理校验共用值域。工作区无法确认成员时，更换 opaque bearer 要重新确认连接归属；显式清空成员后，重复旧 ID token 不能单独证明连续性 | 两项新增 frozen 回归；流/非流真实 WS 不兼容续接与完整请求重握手。沿用 v2 安装 ID 向量 |
| 公开 WS 升级 → 每轮鉴权 → 工具缓存写入/修复/提交 | 连接绑定认证提供商和调用方 principal；身份变化的帧返回 401。原先有明确会话 hint 的请求改用该 socket 的执行 UUID 访问工具缓存，关闭时释放 | 两条相同原始会话 ID、同 call_id 的下游连接分别经 native 和 fallback 分支续接和清理，两个调用方的真实 Linux 服务回放另验物理握手 |
| 配置快照、凭证刷新和持久化 → HTTP/WS 准备 → FinalizePayloadDoc → 实际发送/续接 | 文件合成、refresh patch、filestore、调度、出站请求构造和返回引用沿用既有实现。没有新增 seed 或逐请求写盘 | 36 个持久化顶层测试、100 个子项；公开 HTTP/SSE、compact、WS、管理员规则、重启、成员替换和 401 专项 |

稀疏冷热探针中，同一工作区凭证移除身份材料后，热 resolver 恢复原成员安装 ID `2d1c341a-5607-4894-ae5e-6cf59c2e7dde`，冷 resolver 回退到凭证 ID 派生值 `e1adc2d3-5830-4ecd-b4ad-dcc4dd155b9a`。指定已有安装 UUID 后冷热相同。不同已知成员共用该 UUID 时，物理连接归属校验仍拒绝复用。512 项 hint 缓存提供有界恢复，身份材料全缺时无法据此证明两条记录属同一人员。

## 协议实测与检查

- Linux CPA、临时配置和合成凭证在 Docker `--network none` 中运行，受控 TLS 接收端在容器内回环。浏览器经宿主回环转接进入真实面板；托管响应字节与指定构建完全相同。每种新旧组合记录 3 阶段 × 4 个 HTTP/WS 交互，包含完整工具历史、增量 previous_response_id 及真正签发的 call ID。新前后端由视觉编辑器 PATCH；新后端+旧面板用原源码编辑器 PUT；旧后端+新面板保留历史 full 并冻结控件，测试控制器切换已有 off/device。
- 基线与候选首次比较 38 对，交替负载的六轮另逐字段复验，均无未解释差异。包括非法、空、非字符串 turn、未知字段、大整数、多值头、最终管理员过滤。比较器拒绝全部 11 种故意引入的错误。
- 两把合成 API key、同一 OAuth、相同原始 session/request/cache，每把 key 同时两条 WS，三阶段共 24 帧、12 次真实上游握手和 12 组各自正确的 parent/call 工具回传。无凭证升级返回 401。五凭证探针另完成 1,360 笔，其中包含不同工作区成员和相同显式安装 UUID。
- 参考项目使用同一账号和正常初始化的 seed，运行真实 Forward 与 passthrough、内存 repository、同一内部 key ID。off/device 切换及回退共 48 条出站记录、36 条差分。参考在 off 已有账户命名空间改写；compact 会跳过指纹 stage，CPA 对普通 OAuth compact 仍沿用安装处理。未运行参考项目的跨调用方共享会话流程、完整公开网关、PostgreSQL 或 Redis。
- 最终专项 race 通过 250 个顶层 Test、1,335 个子项。公开 WS handler 全包通过 421 个顶层 Test、362 个子项。payload fuzz 完成 89,217 次执行；服务编译、相关十包 vet、两仓 diff --check 通过。
- 全仓候选有 11,582 个顶层 Test、20,030 个子项通过，另有 4 个 fuzz 目标通过种子检查。一项 Antigravity 配额恢复测试期望额度 Known=true/2516，却读到 unknown；基线同一顶层的两个分支失败，候选只有 execute 分支失败。16 个顶层 skip 与基线一致，涉及 Devin 实时凭证、外部签名样本、Claude TLS 采集、插件子进程辅助入口及外部 PostgreSQL。全仓 vet 两个版本均报告 interactions/claude 第 237 行不可达和 pluginhost 测试第 1684 行复制 sync.Once。未修改对应模块。失败与跳过逐测试见证据目录 backend/go-checks.json。

## 性能与资源

同一 Apple M6、Go 1.27.1，微基准 GOMAXPROCS=4，每例 100 ms。基线与候选以 B、C、C、B、B、C 顺序各三轮，表内取三轮中位数。服务使用同一 Linux/arm64 Alpine 镜像、2 CPU、768 MiB。HTTP 每档每轮 64 笔、并发 4；WS 每档每轮 4 条连接，预热 32 次，测量 1,024 次工具交换。先按单次运行的逐笔数据求分位数，再取三轮中位数。

| 微基准 | 基线 ns/op | 候选 ns/op | B/op 基线 → 候选 | allocs/op |
|---|---:|---:|---:|---:|
| off resolver | 50.21 | 52.21 | 0 → 0 | 0 |
| WarmJWT | 954.7 | 953.8 | 960 → 963 | 10 |
| SparseJWT | 1435 | 1444 | 1688 → 1688 | 16 |
| Parallel64 | 375.6 | 373.3 | 971 → 972 | 10 |
| 160,925 B 历史 body 改写 | 69901 | 70161 | 165376 → 165376 | 13 |
| WS 握手比较 | 780.8 | 772.1 | 720 → 720 | 11 |
| device WS 请求准备 | 13456 | 13484 | 14068 → 14067 | 125 |
| device WS 复用 | 50250 | 51283 | 249200 → 249199 | 186 |

| 服务场景 | 吞吐/秒，基线 → 候选 | p50 ms | p95 ms | p99 ms |
|---|---:|---:|---:|---:|
| HTTP off | 1281 → 1435 | 2.626 → 2.406 | 4.356 → 3.943 | 6.088 → 4.872 |
| HTTP device | 1360 → 1340 | 2.477 → 2.528 | 4.162 → 4.016 | 5.037 → 4.580 |
| WS off | 5945 → 6070 | 0.575 → 0.546 | 1.153 → 1.207 | 2.061 → 1.967 |
| WS device | 5881 → 5774 | 0.575 → 0.571 | 1.155 → 1.201 | 1.988 → 2.381 |

所有 HTTP 阶段错误数为 0。两版 WS 每档每轮均为 4 次物理握手，关闭后存活连接从 4 变为 0。候选 device WS 各测量波次均为 89 个 goroutine，RSS 67,684–70,484 KiB；基线为 89 个、67,980–70,848 KiB。候选 device HTTP 为 46 个、68,620–76,968 KiB。性能变化方向不一致，device WS p99 上移，未确认整体加速。短期采样不足以判断长寿命连接的内存上界。

大历史用例的分配 profile 中，约 98% 分配量来自 ojson Doc.Bytes 序列化。并发 resolver 的 mutex profile 中，约 94% 采样等待在 remember 路径。保留有界 hint LRU 和最终身份校验。原始多轮数据、profile、汇总脚本和逐场景捕获在交付目录。

## 复现与回退

在后端仓库根目录使用已安装的 Alpine 镜像。探针生成合成凭证和上游证书，退出后移除测试容器及临时 auth；输出目录保留审查记录。

```sh
audit_dir=$(mktemp -d)
svc=docs/codex-device-audit/service
sh "$svc/run.sh" "$PWD" "$audit_dir/matrix" matrix
python3 -B "$svc/test_compare.py" "$audit_dir/matrix/wire.jsonl" -v
sh "$svc/run.sh" "$PWD" "$audit_dir/owners" callers
sh "$svc/run.sh" "$PWD" "$audit_dir/accounts" isolation
sh "$svc/run.sh" "$PWD" "$audit_dir/wsload" wsload
```

重建基线可在独立空目录使用 `git archive f45f577b | tar -xf - -C "$baseline_dir"`，把 run.sh 的第一个参数换成基线目录。使用同一 compare.py 比较两个 matrix 的 wire.jsonl。面板单文件构建、真实浏览器驱动、不同前后端组合及截图见交付目录的《面板交付说明》。手动入口为 `sh "$svc/run_panel.sh" "$delivery/management.html" "$audit_dir/panel"`。使用打印的回环 URL 和测试管理 key，按 stages.jsonl 依次保存 device、off。Ctrl-C 可提前清理面板夹具。确认实验记录无需保留后删除自己创建的 audit_dir。

交付目录含后端与前端补丁、macOS arm64 服务、单 HTML 及源文件校验值。补丁基于本页的两个完整提交。转移到另一份干净基线时，分别在对应仓库运行 `git apply --check` 后应用补丁。隔离启动用 `MANAGEMENT_STATIC_PATH` 指向交付的 management.html，并在临时配置中开启 `management.disable-auto-update-panel`。

保存后等待 Service 发布配置快照，新的请求按当前凭证覆盖和全局默认执行。活动 duplex 保持握手策略和主体，后续轮次核对注册、调用方和实际响应引用。需要立即切换时关闭并重建原连接；不兼容的增量续接按原协议回放或恢复。功能回退可将全局及相关显式凭证设置为 off；版本回退需恢复原服务与原面板，或在只包含这份变更的两个源码副本上反向应用相应补丁。
