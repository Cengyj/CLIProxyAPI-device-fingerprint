# 本轮核实的行为合同

本表描述内建处理；管理员最终 payload、凭据及模型 header 规则随后生效。`S` 是选中凭据可靠主体的公开 session，`T` 在 session 模式来自已认证调用者与原始逻辑 root，在 full 模式等于 `S`；`I` 是安装标识。公开 `S/T` 不作为私有工具、指令、reasoning、连接或 response 控制状态的共享键。

## 来源和资格

- 必须复用 `Auth.IsActiveCodexFileCredential` 与 `CodexDeviceResolver`：真实文件加载、导入、watcher 合成所得来源，实际 Codex OAuth 类型，当前生命周期未撤销且未禁用。模型名、Provider 文本、路径名字或全局开关本身均不足以启用。
- 选中普通 OAuth 或实际 SIWC 分支后再解析对应 bearer/主体。文件带有 SIWC 但本次未选中它，不使用其身份。
- 有效 Codex 文件自定义上游地址仍按同一资格处理；配置型自定义供应商、OpenAI-compatible、Codex API Key、纯内存/运行时凭据及其他厂商无资格。来源检查不能由域名代替。
- 全局缺省 off；非空文件覆盖优先，属性投影先于同名 metadata。空/缺失继承，未知或错误类型关闭。有效值忽略大小写和首尾空白。有效安装覆盖可共享，但不能把不同成员的 `S` 合并。
- 注册 namespace 在同注册刷新/稀疏更新中稳定；文件 lifetime 在替换、禁用、影响出站身份的设置变化后更新。前者用于安装提示缓存；后者用于私有会话状态。它们不持久化、不出站、不向无资格凭据赋予资格。

## 入口 × 模式 × 字段

| 实际入口/凭据 | off | device | session | full |
|---|---|---|---|---|
| 合格普通 OAuth，原生 Responses HTTP JSON/SSE | 保持原有 CPA 处理 | 正文/头安装 `I`；应用下表普通 HTTP 专用头投影；不改正文 session/thread/window/turn/cache | `I,S,T,T:0`；专用新 turn/时间、原缓存条件转换及头投影 | 同 session，但 `T=S` |
| 合格普通 OAuth，Chat/Messages 转 Responses | 原有转换 | 安装处理 | 同源会话 `S/T`，保留/补齐通用 turn 规则 | 同左，`T=S` |
| 合格普通 OAuth，WS 同步/流式/duplex；下游 WS 的 HTTP 回退 | 原有 WS/回退 | 安装处理 | 同源会话及按 response 的续接/控制，通用 turn | 同左，`T=S` |
| 合格普通 OAuth，compact | 原有 compact | 安装处理 | 通用 session 规则 | 同左，`T=S` |
| 实际选中合格 SIWC | SIWC 原有处理 | 只替换已有的安装字段；不补普通独立安装头 | 按 SIWC 已有载体规则改写 session；不套普通 HTTP 专用投影 | 同左，`T=S` |
| WS interrupt/steer | 原有控制 | 只替换已有安装载体 | 使用目标 response 保存的设置和 turn，不拿当前 response 冒充；不补业务载体 | 同左 |
| 现有图片转 Responses helper 分支 | 原有转换 | 对实际 Responses 分支检查资格后处理 | 同该分支 Responses 通用规则 | 同左 |
| 公共图片直发 `/images`；无资格来源/其他厂商 | 原有处理 | 不启用收敛 | 不启用收敛 | 不启用收敛 |

“普通 HTTP 专用”必须同时满足原生 Responses 来源、普通 OAuth、实际 HTTP 执行；SIWC、compact、转换入口、WS 及 WS 回退不得借用。

| 普通 HTTP 专用字段 | device | session/full，可靠主体 | 原始证据/最终优先级 |
|---|---|---|---|
| `Session-Id` | 删除 | `S` | 先删除所有五类旧投影头，再重建 |
| `Session_id` | 有可靠缓存证据时为 conversation digest，否则删除 | `S` | 不是 `Session-Id` 的 HTTP 大小写别名；下划线与连字符分开处理 |
| `Conversation_id` | 有证据时为 digest，否则删除 | 同左 | 原始唯一非空且 UTF-8 有效的 string cache + 已认证调用者 + 可靠选中主体；digest 为 64字符小写十六进制（256 bit） |
| `Thread-Id`、`X-Client-Request-Id` | 删除 | `T` | 管理员最终 header 可以覆盖，单边覆盖不被强制重新统一 |
| `prompt_cache_key` | 不转换 | 只有原始 cache 与原始平级 `client_metadata.session_id` 精确相等、载体唯一且最终候选仍相同，才换为 `S` | 不 trim 正文比较值；缓存 digest 源可 trim；插件/最终 payload 不能伪造原始证据 |
| 普通 turn 与 turn 时间 | device 只处理已有 turn 中安装字段 | 同次逻辑调用一次 UUIDv7/毫秒时间；重试、换凭据和压缩回退使用同一逻辑快照，新调用更新 | 原始/最终业务近似字段不改；管理员最终规则优先 |

通用安装规则：普通 OAuth 可创建/替换 `client_metadata` 容器并填入安装；重复外层 `client_metadata` 由于歧义返回 400。已有 string turn 以字符串形式保留/修复，错误类型的 turn 移除。SIWC/控制帧只改已有载体。未知字段、近似名称、业务关联 ID 和 JSON 大整数保持语义/精度，不把 JSON 解为 float64 后重写整份业务正文。

通用 session 规则：普通 OAuth 填/改支持的平级 session/thread/window 及嵌套 turn 载体；SIWC/控制保留只处理已有载体的边界。`Conversation_id` 的新增 digest 只来自专用普通 HTTP 规则，不向所有入口扩散。

## 精确载体与非目标字段

| 概念 | 已支持载体 | 处理边界 |
|---|---|---|
| installation | `client_metadata.x-codex-installation-id`；string `x-codex-turn-metadata` 中 `installation_id`；独立 `X-Codex-Installation-Id` 与 turn header | 普通填补，SIWC/控制按已有载体改写 |
| session/thread | `client_metadata.session_id/thread_id`；turn JSON 的 `session_id/thread_id`；支持的独立 session/thread header | session/full 才改；普通 HTTP 另按专用五头表重建 |
| window | 平级 `x-codex-window-id`；turn 内 `window_id`；`X-Codex-Window-Id` | 值为 `T:0` |
| turn | 平级和 turn 内 `turn_id` | 普通 HTTP session/full 补平级新 turn；通用路径只在原载体需要时生成/保留，不向所有入口扩散 |
| turn 时间 | turn 内 `turn_started_at_unix_ms` | 嵌套载体处理；平级同名近似字段不由此规则改写 |
| 非目标 | message/item/call/response/event ID、业务 `metadata`、未知和近似拼写 | 不作为公开收敛身份，不为“统一”而改写 |

## 原始会话与执行边界

`CodexTurnSource` 从 `Options.OriginalRequest`（缺失才用本次 request payload）、原始 headers、source format 和认证 caller/execution metadata 取证，按逻辑调用持有只读切片和惰性快照，不额外复制整份正文。插件得到独立 header，可返回替代正文；缓存预填或 payload 改写不能反过来修改原始证据。

原生逻辑 root 的 session 来源依次为平级 body session、body turn session、独立 session header、有效 turn header session；有 session 时优先于父线程提示，再到原线程和已认证执行 ID。Chat 使用其已明确的会话载体规则。普通父线程提示不是已验证续接。实际 response receipt 校验通过的 parent root 可以继承；最终插件/payload 改写 parent 后必须重新验证。缺少可重现来源时使用本次调用私有 root，不能用 prompt cache、账号 ID 或每次 request ID 代替原会话。

模式边界：instructions、工具owner与下述response事件状态隔离仅用于合格的session/full；reasoning owner沿既有Enabled门控包含device，当前reasoning replay只支持Claude协议转换来源。off维持原有缓存策略。

一个逻辑调用可有多个尝试；每个尝试依据实际选中凭据重新解析身份和工具 plan。一个物理连接可有多个逻辑 root/response；每个 response 保留自身设置，旧 terminal、item 或 delta 不得把当前响应的工具、usage、指令 receipt 或控制状态覆盖。明确 response_id 的迟到事件仍转发；无 ID 不猜测归属。已知旧 failed/error 使用保留窗口证明，401/403/429 仍执行凭据健康与连接终止流程。

缺少可靠主体或身份冲突时，保留可验证的安装行为并放弃强行构造 `S/T`；不能以共享 `I` 合并成员。同注册、同 secret/version/主体的成功 token 轮转可在模式或 disabled 编辑后保存，但已撤销的旧 dispatch 不获得重试权。

原始 cache/session 字符串含转义时，仅对该字符串使用标准 JSON 解码；无效 UTF-8 的 cache 不构成证据，非法 session 不可与 U+FFFD 误判相等。业务正文不改。异常 surrogate 在最终候选的快速解码与原始证据不一致时，保守跳过缓存替换，不强行宣称两者相等。
