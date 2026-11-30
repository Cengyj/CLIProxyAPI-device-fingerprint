# Codex off/device 本地验收，2026-11-30

当前版本的普通 Codex OAuth 请求只使用 `device-fingerprint-mode`。设为 `device` 即补齐安装 ID。下面五轮报告记录的是提交 `82a8e612` 及以前的实现，复算当时的数据请使用该提交中的探针和比较器。[当前配置与协议范围](../codex-device-fingerprint.md#configuration) · [当前服务验收](service/README.md)

单开关版本的代码地图、五组回环复现和本地验证见[第六轮审查](round6/README.md)。

本页保留第一轮的源码地图、协议字段表和短测数据。第二轮补充三版本长负载对照。第三轮以第二轮交付为基线，修复凭证保存和 WebSocket 写入问题，并复核多账号并发及性能。[第二轮报告](commercial/README.md) · [第三轮报告](round3/README.md)

第四轮修复配置与凭证更新交错时设备 ID 漂移、旧注册收尾干扰新成员，以及撤回后的 WS 续接与写帧；补充最终产物的服务对照和资源测量。[第四轮报告与复现入口](round4/README.md)

第五轮核对不同 SDK Manager 共用 WS 存储时的连接归属、文件删除与成员注册交错，以及大请求和 WS 握手准备的分配成本。长连接压测按进程保留逐笔延迟，同时复查第四轮出现过的尾延迟升高。[第五轮报告与复现入口](round5/README.md)

本轮修复了稀疏凭证更新时恢复旧成员、旧格式文件保存时拼接不同凭证身份的问题。WS 续接现会识别另一条注册记录、已失效的连接和最终握手值反序。完整凭证继续派生原有 v2 安装 ID。配置默认仍为 `off`。

**本地验证结果。** 实际运行的 CPA 服务完成三组相邻的修改前后回放，每组 52 对，合计 156 对。相同配置下，三组常规场景均无未解释差异。缺陷触发条件另在真实 executor、Manager、FileTokenStore 和回环接收端上单独重现了修改前失败、修改后通过。每版另有 576 笔服务压力请求，均为零错误。局部内存分配下降，启用 device 的 HTTP 服务短测吞吐中位数也下降，全库测试另有一项 AIStudio 超时。专项、全库和服务性能结果分别列在下文。

### 版本与复现入口

| 参与者 | 本轮用途与固定条件 |
|---|---|
| CPA 修改前 | 当前仓库 `codex/device-acceptance-main` 起始提交 `b1d1f46e04c7afce1951712fe5af9b6cb4f40d71`，开始时工作树干净。用 `git archive` 建独立副本，缺陷复现仅加入候选测试夹具。 |
| CPA 候选 | 同一提交上的工作树差异。模块声明 Go 1.26.10，实用 Go 1.27.1，macOS 27.2.1 arm64、Apple M6。容器内运行从源码编译的 linux/arm64 服务。三对服务使用相同探针、精确镜像和资源配额。归档后再次从最终源码构建 Linux 服务与探针，两份 SHA-256 均与实际回放相同。[改动源码与探针 SHA-256](source.sha256) · [修改前构建](service/before-build.txt) · [候选构建](service/after-build.txt) |
| CLIProxyAPI-8.1.4 | 本地历史源码用于追溯旧的 access-only 合并、终态响应 ID 集合等行为。该版本没有这套 off/device 实现。本轮所有性能“前”值取自上列当前仓库起始提交。 |
| sub2api 0.2.26 | 本地 backend 使用 Go 1.27.4。正常 admin 创建、编辑账号并初始化 seed，再调用真实 Forward 实现，通过回环 TCP 观察普通及 passthrough HTTP。48 条独立对照记录。参考项目的 Web UI、数据库迁移、WS 池另作源码检查。[对照结果与源码指纹](reference/README.md) |

仓库原有的 [Codex device 说明与历史验收](../codex-device-fingerprint.md) 保留了早期分支、提交与测试数量。本轮的具体命令、实际匹配数、skip 和失败见 [本轮检查记录](checks.json)。本轮的 source.sha256 校验第一轮工作树。第二轮交付以其[逐文件指纹](commercial/go-sources.json)和实际服务构建指纹为准。

### 从配置到最终出站

| 顺序 | 真实代码入口与契约 |
|---|---|
| 1. 加载与更新 | `internal/config/config_types.go`、`config_yaml.go`、`config_v8.go` 读写全局配置。watcher 读取并确认有效配置，Service 发布快照后更新 Manager 和 executor。原子替换、符号链接、空或截断文件、删除可选项、启动前配置变化均有测试。坏配置保留最后一次有效快照。 |
| 2. 选定凭证 | auth 文件经 `internal/watcher/synthesizer/file.go` 合成。Manager Register/Update 维护注册 epoch、凭证版本与 generation。自动执行器按实际选中凭证、OAuth/SIWC 路由以及本次目标 URL 分派。重新选凭证会重新解析。登录、refresh receipt、磁盘接管、Home 消费端与普通保存的入口及逐文件依据见[生命周期地图](lifecycle/README.md)。 |
| 3. 解析并写入 | `internal/runtime/executor/helps/codex_device_fingerprint.go` 的 Resolve 产出单次 attempt 的策略。HTTP `cacheHelperDoc` 与 WS 的 Execute/stream preparation 使用同一份策略处理 body、headers。原始 JSON 歧义检查、同一 moego Doc 上的内置处理、最终序列化后的只读检查分别有自己的输入边界。[核心源码与回归](core/README.md) |
| 4. 管理员规则 | 内置 body 改写 → `helps.FinalizePayloadDoc` 的 default/override/filter，规则每次构造执行一次。在 header 链中，内置处理之后才应用凭证自定义头及既有模型覆盖。最终用户规则可有意让 body 与 header 不同，后续不补写。 |
| 5. 发送与恢复 | HTTP 发送最终请求，压缩失败重试沿用该 attempt 的策略。WS 在最终头之后读取握手身份，只将真正建立连接时的握手登记为已发送。完整请求可在兼容边界重连，增量、指令链、required socket 和 active duplex 继续调用原有的 replay/recovery。[逐出口、锁与控制帧地图](transport/README.md) |

| 配置或身份来源 | 优先级与缺失时行为 |
|---|---|
| 启用模式 | 凭证非空 `Attributes.codex_device_fingerprint` → Metadata 同名字段 → 全局 `oauth.providers.codex.device-fingerprint-mode`。忽略首尾空白及大小写，未知值关闭。显式安装 ID 单独存在时仍须满足模式与路由条件。 |
| 注入缺项 | 全局可选布尔 `device-fingerprint-inject-missing`。未设置与 false 的运行行为相同，保存时区分两种状态。SIWC 以及 steer/interrupt 控制处理只改已有项。 |
| 显式安装 ID | 实际走 SIWC 时先试其 `siwc.device_id`，然后试 Attributes、Metadata 的 `codex_installation_id`。无效 UUIDv4 落到下一来源。显式共享 UUID 会共享对外显示值。物理连接另行校验凭证主体。 |
| 自动安装 ID | canonical `Metadata.account_id/chatgpt_user_id/id_token` 的存在性优先于辅助 Attributes。匹配账号的 ID token 可补缺。plan 识别显式值、同一来源的 `plan_type_defaulted` 及 claim 别名。工作区计划白名单使用账号加成员，其他计划使用账号。工作区缺少可信成员或无账号时使用稳定 `auth.ID` 后备，两者均缺则跳过。生成沿用 `cli-proxy-api:codex:device-fingerprint:v2:` 与原 UUID 格式。 |
| 缓存与物理身份 | 各 resolver 按精确记录 ID 和注册 epoch 缓存兼容的缺失提示，版本与 generation 防止迟到快照反写。新 bearer 的已知账号/成员可否决不兼容的旧提示。已建立的 WS 另核对实际注册、凭证主体、最终 Authorization/账号头和各处有序安装值。 |

普通 HTTP Execute、SSE ExecuteStream、HTTP Responses/compact，以及同步/流式 WS Responses 均进入上述链。已转换为 Responses 的图片请求按最终出口处理。独立 images、API-key 凭证、其他 provider、Live、alpha/search、通用插件 HttpRequest 不进入。CountTokens 为本地计算。duplex 的本地 summary 单独建立 HTTP attempt，回到 WS 的 append 使用该物理连接冻结的策略。对应测试名称、源码和失败恢复分支列于[传输报告](transport/README.md)。

### 字段差分

下表为普通 OAuth 请求、最终用户覆盖之前的实际行为。服务主样本固定 `selected.json`、`workspace-a/member-one`、模型、前端 key 及零次额外重试。表中 **D** 为其自动安装 ID `58983c6b-edd0-42c5-905c-5a3b3beb2175`。修改前后常规字段行为相同。[三轮请求、原始 headers/body/frames 和字段差分](service/README.md)

| 输入载体 | off | device，inject=false | device，inject=true |
|---|---|---|---|
| `client_metadata.x-codex-installation-id` 为 `client-device` | 保留输入值 | 替换为 D | 替换为 D |
| 缺独立 body 字段，包括空对象、缺整个 metadata | 沿用原请求 | 保持缺失 | 补独立字段 D，必要时建立 metadata |
| metadata 为 null、数组或其他标量 | 沿用原形状 | 保留原形状 | 替换为仅含独立安装字段 D 的对象 |
| body 的 `x-codex-turn-metadata` 为编码对象的字符串 | 保留输入字符串语义 | 已有 `installation_id` 替换为 D，缺失则保留 | 已有则替换，缺失则补入 D。外层仍是字符串 |
| body turn 是空字符串、非法 JSON 或编码了非对象 | 沿用原值 | 删除 turn 字段 | 重建仅含 `installation_id=D` 的 JSON 字符串 |
| body turn 本身是非字符串或整个 turn 缺失 | 沿用原值或缺失 | 删除非字符串，缺失则保持 | 删除非字符串，缺失则保持 |
| `X-Codex-Installation-Id` | 本组普通 OAuth 的原有转发不发送此客户端头 | 不发送 | 只发一个 D |
| `X-Codex-Turn-Metadata` | 本组合法值保留客户端安装值 | 每个合法对象替换其已有安装值，合法对象缺键则保留 | 每个合法对象替换或补入 D |
| turn header 存在空值、非法值、非对象，或整头缺失 | 沿用既有头处理 | 逐值删除无效项，保留其余值的次序。整头缺失则保持 | 同左 |

完整样本的 turn 中 `turn_id`、中文“雪”和整数 `9007199254740993` 均保留。device 路径拒绝有歧义的重复外层 metadata。目标重复键、转义键、未知键和最终多值顺序另由原始字节夹具覆盖。用户 filter 删除整个 metadata 的服务样本中，最终安装 header 为 `admin-header`。组件检查也覆盖删除单一字段、头覆盖和业务规则只执行一次。[载体与顺序回归](core/README.md)

服务回放显示，同一成员跨 HTTP/WS、会话和重启仍为 D。同工作区另三名成员分别得到 `f660b42f…`、`a275e066…`、`68669095…`，切换工作区后得到 `6d70f8dd…`。两轮对话由各实例自己签发 response、item、call ID。HTTP 的既有转换移除 parent 并携带完整历史，WS 在同一连接提交真实 parent 和增量工具输出。独立 WS 接收端还验证错误 call、陌生 parent、跨账号与重复输出均被拒绝。比较器验证引用归属后才别名化动态 ID。其余 session/thread/window/turn、prompt cache、工具内容与事件次序相对 off 未出现额外改写。[服务证据](service/README.md) · [协议负例](transport/README.md)

### 修复与验证

| 修改前可复现的现象 | 候选行为及证据 |
|---|---|
| 同一注册记录稀疏更新后，新 bearer 明确属于成员 B 或另一工作区，温缓存却给 A 的安装 ID | 冲突否决旧提示，采用与冷启动相同的公开 ID。相同成员或无法判断的兼容续期仍可恢复。HTTP/WS、同步/流式出站均核对真实 bearer 与 body/headers。[缓存与出站证据](core/README.md) |
| 最终规则保留有冲突的安装值，`[A,B]` 与 `[B,A]` 被视为同一握手。混合 bearer 类型的 Authorization 反序也可漏检 | 保留每个载体的值顺序、重复次数和真实字段行次序，增量请求在反序时进入恢复，完整请求重新握手。[字段基线与候选](core/README.md) |
| 仅尾部空格不同的记录或同一 ID 重注册，在显式设备 ID 相同时复用了旧认证 socket。device 连接断开后切 off 可能向陌生连接发送旧 parent | 连接按确切记录及已知注册 epoch 校验。未知 epoch 仍兼容同主体的文件/Home 续期。断线时保留上一握手模式供恢复判断。竞争 dial、append、steer、interrupt 复核同一连接归属。基线九个叶子用例失败。[WS 回归及重跑](transport/README.md) |
| 旧格式 Metadata-only、磁盘只有 access token 的保存会将新凭证与旧账号、成员、ID token 或默认 plan 标记拼在一起，冷热加载都可能出错 | 分开处理替换、显式清除与同主体稀疏保存。已有 refresh 来源的磁盘轮换契约和独立 SIWC 分区保持原行为。基线 17 个新场景中 13 个失败，候选 17 个通过，保存返回及冷重载都实测 HTTP 出站。[生命周期回归及字段证据](lifecycle/README.md) |

分项报告列出了每个 Go 变更文件的入口、对应缺陷和测试。生产改动落在 resolver、握手身份比较、六个 WS 接入文件以及 access-only 凭证合并。无需改配置 schema、派生算法、HTTP 传输或通用调度。`.gitignore` 仅放行本审查目录。原有功能说明增加本轮入口。服务/参考探针、比较器与捕获均在本目录。初版比较器曾把嵌套字符串和直接对象视为相同，现显式保留外层类型。每份候选捕获的 11 种篡改均被拒绝。[比较器与篡改测试](service/README.md)

### 相同环境的开销

Core 微基准固定 `GOMAXPROCS=4`、每次至少 250 ms，各五对相邻 A/B。160,798 B、无 metadata 的历史从 83,195 降至 66,570 ns/op，从 655,536 降至 164,016 B/op，从 5 降至 2 allocs/op。原因是消除三次整段字节复制。温 JWT 解析从 1,620 降至 1,160 ns/op，从 2,211 降至 1,450 B/op，从 20 降至 12 allocs/op。完整元数据跳过不需要的全量 claim 解码。off、大 metadata、冷淘汰、并发多账号和最终握手的全部结果均保留。[原始基准与完整表](core/README.md)

实际 WS 共享一个本地物理连接，各模式五对、每次 300 个往返。额外握手均为 0。device 与 inject 的分配分别从 218 降至 209、233 降至 221 allocs/op。各模式耗时区间重叠。[逐轮 WS 数据](transport/README.md)

隔离服务以 4 并发、每版每模式每轮 64 笔、三轮交替次序采样。下表是三轮各自指标的中位数，p99 并非把三轮请求合并后的百分位。RPS 计入波次之间的 pprof 采样时间，延迟记录客户端 HTTP 往返。

| 模式 | RPS 前 → 后 | p50 毫秒前 → 后 | p95 毫秒前 → 后 | p99 毫秒前 → 后 |
|---|---:|---:|---:|---:|
| off | 824.775 → 801.402 | 4.107 → 3.849 | 7.475 → 7.718 | 10.543 → 8.258 |
| device，inject=false | 890.628 → 622.274 | 3.716 → 5.722 | 6.785 → 8.855 | 7.807 → 10.673 |
| device，inject=true | 823.301 → 688.799 | 4.121 → 4.793 | 8.028 → 9.252 | 10.648 → 13.542 |

启用 device 的两组在本次服务短测中吞吐中位数下降、延迟中位数上升。以 device/false 为例，候选三轮吞吐分别为 491.7、970.1、622.3 RPS，尚不能从这些样本归因或推断生产吞吐。每版共 576 笔，错误和压测期间的 WS 握手均为 0。各模式所有采样点的进程 VmRSS 范围从 63,580–85,808 KiB 变为 63,296–83,200 KiB，goroutine 从 45–47 变为 45–46。较早与其他测试同时运行的探索轮未计入配对表。[修改前逐波数据](service/before-load.jsonl) · [候选逐波数据](service/after-load.jsonl)

每个 resolver 有 512 条 LRU 和 8 KiB 固定淘汰位表。条目字符串长度取决于输入。淘汰碰撞会保守限制跨版本恢复，完整可信身份可重新派生。热提示消失时，材料不完整的凭证可能退回 auth.ID。WS 新状态为每条物理连接的记录 ID、epoch 与上一握手模式位。既有长连接的 `terminalResponseIDs` 随不同终态 ID 累积，早于本功能。通用 Manager 的 `RemoveIf` 对带空白 ID 的删除规则与精确登记规则也有差异。两者按范围记录在[传输报告](transport/README.md)。

### 参考实现取舍

sub2api 真实 Forward 回放覆盖两条转发路径、同一账号与内部 key ID 41，以同一持久 seed 切换 off → device → off → device。CPA 保留按账号/成员派生、可选缺项注入与 compact 覆盖。参考实现的独立账号命名空间在 off 已能改写 session 等字段，普通 Responses 的嵌套大数在 off 已发生舍入，compact 跳过该项目的 fingerprint stage。CPA 沿用自己的 ID 语义与整数精度。借鉴的是以同一账号往返切换、检查最终已发送的握手与续接，而无需引入 seed 表、账号池或 UI。各项差异、动态 compact session、参考探针回传 call 前缀遇到的 HTTP 400 和随后使用的真实签发格式均有记录。[参考字段差分与复现](reference/README.md)

### 开启和回退

```yaml
oauth:
  providers:
    codex:
      device-fingerprint-mode: device
      device-fingerprint-inject-missing: false
```

如需补齐独立安装字段、合法 turn 对象内的缺项，按字段表设置注入为 `true`。关闭时将全局 mode 改为 `off` 或删除该键。若凭证上设置了 `codex_device_fingerprint=device`，也需删除它或将值改为 `off`。新 HTTP 请求使用最后一次成功加载的配置。active duplex 固定已建立连接的策略。要使这些会话也立即切换，结束并重新建立连接。已经发出的握手头只能在新握手时改变。若要回退本轮实现，用上述固定基线源码构建。已被旧程序混写的凭证需根据可信来源重新保存或登录，单靠旧文件无法还原未保留的成员信息。

### 检查状态与未覆盖边界

| 检查 | 本轮结果 |
|---|---|
| Codex 专项 | 起始 9 包、156 个顶层及 1,125 个子用例通过。候选 9 包、164 个顶层及 1,175 个子用例通过，无 skip。 |
| 最终规则与并发 | 五个指定 barrier 顶层及 9 个子例实际执行通过。最终 race 覆盖 10 包、189 个顶层及 1,222 个子例，全部通过，无 skip。另有凭证存储/GitStore 的独立 race。 |
| Fuzz、vet、构建 | payload fuzz 30 秒、3 个 worker、263,406 次执行通过。11 包 vet 与原生服务编译通过。临时编译产物已清理。 |
| 全仓与失败 | 最终 `go test -mod=readonly -json ./... -count=1` 报告 109 包 pass（其中 `internal/translator` 没有可运行的测试）、1 包失败、28 包无测试文件。11,530 个顶层通过、16 个跳过。相同参数的起始基线报告 110 包 pass、28 包无测试文件。失败为 AIStudio 的 `TestAIStudioExecutorClaudeMalformedFunctionCallCancelAfterErrorRecordsConductorFailure/stream_end`，等待 conductor result 3 秒超时。各 skip 名称及原因见[完整检查记录](checks.json)。 |

针对 AIStudio 超时，未插桩的独立十次复查是基线 10/10、候选 9/10 通过。在固定单核、AB/BA 交替的二十对中，两版均 20/20 通过。仅测试使用的同步屏障使 executor 在客户端取消并关闭公开流后才发出终止错误，两版的原断言均等不到 Manager 的结果回调。该路径的七个相关源文件在两版逐字节相同。受控实验说明起始版本也有这个时序窗口。自然样本不足以判断发生率是否改变。此次没有改动 AIStudio 或通用 conductor。[复现日志与测试屏障](lifecycle/aistudio-cancel.json.gz)

中间候选曾令两项 GitStore 字节恢复测试失败，原因是对从无身份历史的纯 bearer 记录补写了空字段，已修复并用原用例复验。WS 首轮还发现未知 epoch 的兼容回归，已补测。早期临时 import、overlay 无匹配，以及参考探针、比较器的问题均与计入通过的最终结果区分记录。[生命周期记录](lifecycle/README.md) · [核心记录](core/README.md) · [参考记录](reference/README.md)

实际 CPA 服务使用 `--network none` 容器、临时 auth/HOME、合成凭证和本机 TLS/WS 接收端。从失效导出只核对字段结构、计划与相等关系，测试没有使用原始 token。未部署生产服务，未修改真实业务配置或原凭证。真实上游的接受行为和远端 CLIProxyAPIHome 生产者的字段完整性仍待独立验证。Home 消费端已测。生产者需保证同一版本的 `access_token/id_token/account_id/chatgpt_user_id/plan_type/chatgpt_plan_type/plan_type_defaulted` 一致，并区分省略、显式清除与独立 SIWC 分区。[Home 字段契约](lifecycle/README.md) · [本地服务重跑与清理](service/README.md)
