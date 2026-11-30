# sub2api 0.2.26 对照

选取与 CPA 相同的六个回放输入，经 sub2api 的 `OpenAIGatewayService.Forward` 分别走普通转发及 OAuth passthrough。使用 `adminServiceImpl.CreateAccount/UpdateAccount` 和项目自带的内存 repository 实现。两种路径的八组请求都使用同一行 OAuth 账号、同一 member、同一前端 key ID 41。按 UI 的保存约定移除模式字段表示 off，写入 `codex_fingerprint_mode=device` 表示启用。首次启用由正常服务端更新代码生成随机 seed，之后关闭、重启用和切换转发路径时持续比对该 seed。凭证不设 `openai_device_id`，因此观察到的是自动派生值。

`forward_test.go.txt` 用 Go 的 `-overlay` 编入参考项目测试包。它调用真实服务代码生成请求，以测试 transport 将目标连接到回环 HTTP 接收端，保留原路径及 headers/body。接收端返回自己刚生成的 response 和 call ID，第二轮使用本实例的返回值回放完整历史。归属校验涵盖账号、会话、call ID 以及重复提交。本次比较覆盖转发实现及实际出站 HTTP 字段。数据库迁移、管理 Web UI 和参考项目公开 URL 鉴权仅作源码检查。参考环境使用内存 repository，CPA 的公开 URL 与 key 实验由独立容器完成。[CPA 服务回放](../service/README.md)

| 相同输入或切换 | sub2api 实测 | CPA 决策 |
|---|---|---|
| 完整 metadata、缺 metadata、turn 仅有 turn_id | 正常转发和 passthrough 在 device 时写入独立头和 body 安装字段，填已有 turn 对象。两个 transport 分支首次启用、再次启用得到同一 ID。 | 保留显式注入开关。有安装字段则替换，无安装字段的请求只在 inject=true 时补齐。普通 HTTP 与 WS 的稳定性来自相同账号/成员的既有 v2 派生。 |
| 非空非法 turn 字符串 | off 保留 `broken`，device 重建只含 installation_id 的 JSON 字符串。 | 保留 CPA 的两种选择。inject=false 删除该字段，true 重建。非法 turn header 在 CPA 逐个移除。 |
| 两边都关闭 | 参考项目的独立账号命名空间已经改写安装、turn、window 和部分会话标识。嵌套 turn 的 `9007199254740993` 在普通 Responses 的 off 转发中成为 `9007199254740992`，device 与此值相同。 | CPA 四个安装身份载体的比较以自己的 off 为基线。保留 moego 局部 JSON 改写与整数精度。精度损失已归于参考项目的原有处理。 |
| compact | 两种转发的 fingerprint stage 都跳过 compact。普通转发保留输入的 body 安装字段。透传可执行独立账号命名空间改写。 | 保留 CPA 的 compact 覆盖，Response/compact 同一凭证应获得相同公共身份。 |
| compact 透传的 session_id | 输入有 `Session-Id`，缺参考实现查找的 `session_id`、`conversation_id` 和 context seed。`resolveOpenAICompactSessionID` 在此分支生成 UUID，随后才进入账号隔离。两次 off 也会产生不同值。 | 该字段的实际值保存在差分文件，归入已有动态值。CPA 未引入参考项目的会话命名空间。 |
| 工具与续接 | 普通转发移除 previous_response_id 并保留完整历史。透传带上本轮真实 parent。补充探针最初发出 `call_reference_1`，普通转发把回传前缀转成 `fc_reference_1`，严格接收端返回 400。以接收端签发的 `fc_reference_N` 重跑后，八组第二轮均通过。 | 保留两边既有协议处理。用各实例实际签发的 ID 检验，所有使用的输入和返回均可复查。 |
| seed、编辑与连接池 | 编辑器读取和保存 `extra.codex_fingerprint_mode`，后端及迁移维护有效 seed。WS 转发器/HTTP bridge 暂存 fingerprint IDs。池键在 device 模式下含安装身份。 | CPA 沿用现有文件凭证和物理连接生命周期。两边的开关往返都在同一账号上验证，CPA 另捕获实际 WS 握手与后续帧。 |

代码入口位于参考目录的 `backend/internal/service/openai_codex_{fingerprint,account_identity}.go`、`openai_gateway_{forward,passthrough}.go`、`openai_ws_{forwarder_v2,http_bridge,pool}.go`、账号管理与 `backend/migrations/225_backfill_codex_fingerprint_seed.sql`。前端入口为 `frontend/src/components/account/EditAccountModal.vue` 与 `frontend/src/i18n/locales/zh/admin/accounts.ts`。参考源码哈希及 Go 版本见 [build.txt](build.txt)。每行完整出站和接收端返回见 [wire.jsonl.gz](wire.jsonl.gz)，逐字段对照见 [delta.jsonl.gz](delta.jsonl.gz)。

## 复核与重跑

正式转发矩阵包含六种输入、两种转发路径和四次模式切换，共 48 条。每条记录同时包含 CPA 夹具提供的逻辑输入、上游实际收到的 raw body/headers/path、上游实际返回的 JSON 及客户端收到的 JSON。比较器先检查全部 48 条的唯一性。每条转发路径的 step 1、2、3 逐一对照各自的 step 0，共输出 36 行。每一行的 `off_delta` 保留字段位置及前后值，compact 透传的动态 `session_id` 也保留实值。返回 ID 先由本实例签发和引用关系校验，再用于比较完整响应。[比较器](compare.py) · [48 条捕获](wire.jsonl.gz) · [36 行差分](delta.jsonl.gz)

在 CPA 项目根目录从已归档记录复核，可逐字节核对解压后的比较器输出。

```bash
set -e
ref=docs/codex-device-audit/reference
ref_evidence="$(mktemp -d)"
PYTHONDONTWRITEBYTECODE=1 python3 "$ref/compare.py" "$ref/wire.jsonl.gz" > "$ref_evidence/verified.jsonl"
gzip -dc "$ref/delta.jsonl.gz" > "$ref_evidence/archived.jsonl"
cmp "$ref_evidence/verified.jsonl" "$ref_evidence/archived.jsonl"
```

从本地 sub2api 源码重新生成回放需要其 Go toolchain。将 CPA 夹具解压为 JSONL 传给探针，`run.sh` 的第二个参数读取未压缩文件。此处使用正式 CPA 的第一对基线。每次创建的测试账号有独立随机 seed，重跑时比较同一行账号开关前后的关系。新 run 会保留自己的出站值。[运行脚本](run.sh) · [参考转发探针](forward_test.go.txt)

```bash
set -e
ref=docs/codex-device-audit/reference
ref_evidence="$(mktemp -d)"
gzip -dc docs/codex-device-audit/service/before-wire.jsonl.gz > "$ref_evidence/cpa-wire.jsonl"
bash "$ref/run.sh" /Users/ceng/Downloads/sub2api-0.2.26/backend "$ref_evidence/cpa-wire.jsonl" "$ref_evidence/forward"
PYTHONDONTWRITEBYTECODE=1 python3 "$ref/compare.py" "$ref_evidence/forward/wire.jsonl" > "$ref_evidence/forward/delta.jsonl"
```

本次参考环境为 Go 1.27.4、darwin/arm64。运行输出目录包含 `build.txt`、`test.log` 和 `wire.jsonl`。上述命令另外生成 `delta.jsonl`。归档完成后可用 `rm -r "$ref_evidence"` 清理对应临时目录。
