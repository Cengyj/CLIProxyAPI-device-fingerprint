# 主体、逻辑轮与内部指令

普通文件 OAuth 从当前凭据的账号、成员与一致的身份声明确定 S。明确的个人计划按账号，工作区按账号和成员。只有 issuer 与 sub 足以识别所选 OIDC 主体时，也可用这组声明与已知账号建立作用域。实际选用 SIWC 时读取所选的嵌套授权。凭据改名、移动、安装 ID 覆盖与已证明的同主体 token 轮换均不参与 S 计算。不能证明成员时，设备仍可采用 CPA 有界安装缓存中的提示，公开会话降级；内部连接对不能辨认的授权要求 bearer 完全一致。诊断按原因在每个执行器中首次出现时记录，无凭据原文。

普通 Responses 根优先取原正文平级 session、正文字符串 turn 内 session、Session-Id、Session_id，然后取合格头内 turn 的 session。只有 thread 时可沿父线程回到根；线程回退、执行回退与显式 session 使用不同的来源标签。相同头名大小写变体按字典序，同一键的多个值按原顺序取第一个非空值。匿名调用或缺失可信调用方的 SDK 请求得到每调用独立的根。WS 续传只有验证其 response 与执行归属后才继承根。更换接入凭据导致认证作用域变化时，session 的 T 可能随之变化，full 的 S/T 保持主体级。

带 turn 的入站优先保留正文嵌套 turn_id 与整数毫秒，其次采用已有平级 turn_id 和头内 turn；缺失的值在逻辑轮对象中一次生成。普通 OAuth 在已有 turn 容器内补 S/T/W 与轮次字段；平级 turn_id 仅改已有。SIWC 和控制使用其原有载体，能写的位置由实际所选传输决定。缺失整个 turn 容器时不添加。独立头与嵌套 JSON 按已有设备处理阶段与最终管理员规则的顺序执行。所有证据使用合成授权。

`cpa_session_instructions` 的显式 session/full 内部 v2 键含认证调用方、原始根、原显式会话头、所选凭据、注册 epoch、执行 ID 和父子作用域。WS 的增量复用还要通过物理连接与已确认的 response 检查。升级前已建立的 v1 baseline 不能证明这些新字段，首次进入 v2 时应用使用带完整输入的 start 重建指令。没有执行 ID 的 HTTP 可在相同调用方、选定凭据与原始会话中继续 reuse。

|证据|实际范围|
|---|---|
|[普通 OAuth 套餐修复前](personal-plan-before.log)、[清除 member 后的旧 ID 声明](personal-stale-id-before.log)、[最终接收端](personal-plan-after.log)、[定向 race](personal-plan-race.log)|六种文件形状在四模式发出 24 个 HTTP 请求。个人套餐声明只出现在当前选用 bearer 时，与完整文件得到同一 S。另一账号得到另一 S。当前 bearer 与文件的账号或套餐冲突、显式清除成员后仅有旧 ID token 时，接收端保留原会话和原设备行为。普通 OAuth 与实际选用的 SIWC 都在同一组账号和成员证据内合并套餐。|
|`comparison-before.log` 与 `comparison-after.log`|相同输入的帮助函数定向比较，原始源码会产生多个 S、头与正文 turn 分裂及 full 的 T≠S。|
|`instruction-before.log`、`instruction-root-before.log`、`instruction-after.log`|本机接收端实际捕获 HTTP developer 前缀。起点在多个执行、凭据及注册代间错用。中间修订对同头不同根仍错用。候选七种归属分别 start/reuse、两模式共 28 轮。|
|`instruction-continuation.log`|上游 WS 实收，第一轮真实 response 返回后，传入冲突根的增量继续在相同 socket 与 T 下发送。分别覆盖 Execute 和 ExecuteStream。|
|`session-tests.log`、`race.log`、`instruction-race.log`、`execution-ownership.log`|定向测试覆盖工作区、共享显式设备、token 冲突、选中 SIWC、逻辑轮、别名、任意大整数、多值头、首轮握手与后续复用，另验 reasoning replay 和指令终态作用域。|
|`session-fuzz.log` 与 `fuzz.log`|定向 fuzz 的输入含无效 JSON、重复或转义身份字段、非法 turn 类型和大整数。断言同一尝试重新写入后仍一致。|
|`carriers-before.log` 与 `carriers-after.log`|相同 full 原始报文各运行 5×200 次，包含一个头内 turn 与一个正文内 turn。单 CPU 软件微基准，以独立 SDK 调用构造和写入作为边界；实时网络数据见服务探针。|
