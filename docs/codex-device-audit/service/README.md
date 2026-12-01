# 运行中的 CPA 服务回放

## 当前版本

`matrix` 和 `isolation` 在同一凭证下依次切换 off → device → off，核对重启、账号隔离和最终管理员规则。单凭证共 38 个场景，多账号共 1,360 笔请求。夹具生成的配置只写 `device-fingerprint-mode`。

`callers` 包含配置热更新的已有回归，以及分别使用 off、device、session、full 启动服务的 WebSocket 执行归属测试。后者用两把下游 API key 各开两个连接，所有连接提交相同 session 和 thread。本地上游给每个连接签发相同的 `call_id` 和不同的工具参数，再按物理连接验证父响应和工具输出。同 key 跨连接和跨 key 的 interrupt 都应在代理内被拒绝，合法 interrupt 应只终止本连接的目标响应。每种配置的实际收发记录保存在 `caller-ownership.jsonl`。[调用方探针](caller_isolation_test.go)

`scope` 在同一 CPA 进程加载 Codex 文件、Claude OAuth 文件、两个厂商各自配置的上游 API key 和一条 OpenAI-compatible 路由，依次热更新为 off、device、session、full、off。客户端始终用同一 CPA key，从 Responses 入口发起请求。每个阶段分别检查实际选中的上游凭据、四个排除路径的整份请求和翻译后的响应、三个配置路由的连接复用，以及首次 off 请求之后两份认证文件的内容与修改时间。Claude OAuth 自有的每请求 UUID 和 Claude 响应的生成时间单独校验。OpenAI-compatible 接收端核对 Chat Completions 路径、上游模型和独立的自定义缓存键。该路径的五份完整报文存于 `compatible-scope.jsonl`，另外三条路径的十五份报文存于 `scope.jsonl`。[混合提供方探针](provider_scope_test.go)

`scope` 也会另起一台服务，通过 v8 管理接口上传、替换成员、禁用、恢复和删除 Codex 文件。在每一步验证列表、下载内容、实际 Responses 路由及 Claude 文件字节与修改时间。禁用和删除时，已有工具续传必须在到达上游前终止。五步结果写入 `credential-lifecycle.jsonl`。[管理生命周期探针](credential_lifecycle_test.go)

在仓库根目录运行，使用本机已有的 Alpine 镜像和合成凭证。

```sh
out=$(mktemp -d)
svc=docs/codex-device-audit/service
sh "$svc/run.sh" "$PWD" "$out/matrix" matrix
python3 -B "$svc/test_compare.py" "$out/matrix/wire.jsonl" -v
sh "$svc/run.sh" "$PWD" "$out/accounts" isolation
sh "$svc/run.sh" "$PWD" "$out/callers" callers
sh "$svc/run.sh" "$PWD" "$out/providers" scope
```

## 当前独立入口和四模式矩阵

`native-scope` 使用真实服务的直接 Claude Messages、Gemini `generateContent` / `streamGenerateContent`、xAI Responses SSE / WS 入口，并另测公共 Responses 转 Gemini / xAI。每个 off → device → session → full → off 阶段都先用实际文件 Codex 请求验证安装、公开 S/T 和头投影，配置 reload marker 仅负责等待。公共 Responses 转换还核对 400、工具关联、真实发送次数与连接复用。`compare_native.py` 同时比较单版模式和前后同模式的完整捕获；只在验证格式及关联关系后归一化动态 trace、日期、WS nonce 和 xAI 自动会话 ID，正文、事件顺序、状态、头值及连接拓扑仍比较。

`convergence` 对同一个已启动服务热切换全部四模式并切回 off，执行 HTTP 完整历史、WS 真实 parent 与仅 tool output 续接、compact、多事件 SSE、缺失/错误类型 metadata，以及 Chat/Messages 的 JSON 和 SSE 转换入口。每阶段有实际生效的 Codex 正向对照。另验证下游 WS 回退 HTTP 时，客户端仅提交实际签发的 parent/call ID 与 output，由代理恢复唯一且匹配的工具调用和参数。这个模式不含负载测试，不能从耗时推导容量。

```sh
sh docs/codex-device-audit/service/run.sh "$baseline" "$out/before-native" native-scope
sh docs/codex-device-audit/service/run.sh "$candidate" "$out/after-native" native-scope
python3 docs/codex-device-audit/service/compare_native.py "$out/before-native" "$out/after-native"
sh docs/codex-device-audit/service/run.sh "$candidate" "$out/convergence" convergence
```

这些探针由 `linux && codexdeviceaudit` build tag 控制，macOS 下普通 `go test ./...` 不会执行它们。`run.sh` 按本地镜像架构构建 Linux server/probe，输出两个二进制 SHA-256、镜像 ID、run.txt 中的实际 selector/build tag/构建参数，以及 container.id，随后在 `--network none` 容器内运行指定 selector。每个 selector 的 `test.log` 必须包含对应 `=== RUN` 和 `PASS`，不能把没有选到用例的成功退出当作通过。

## 历史实验

下面的捕获、三种模式和命令对应双开关版本。重放历史记录前，请在独立目录还原当时的代码、探针和比较器，再从该目录执行本节命令。

```sh
historical=$(mktemp -d)
git archive 82a8e612 | tar -xf - -C "$historical"
cd "$historical"
```

三对本地运行各比较 52 个场景，共 156 对。每对均通过完整字段及协议引用检查，未解释差异为 0。基线提交为 `b1d1f46e04c7afce1951712fe5af9b6cb4f40d71`。每轮包含三种模式下 14 个场景、全局关闭后的 4 个多轮场景，以及重启、成员/账号切换和管理员过滤共 6 个场景。独立的定向失败样本与修复回归见 [核心实验](../core/README.md) 和 [WS 实验](../transport/README.md)。

| 重复编号 | 实际运行顺序 | 基线原始记录 | 候选原始记录 |
| --- | --- | --- | --- |
| 1 | 基线 → 候选 | [before-wire.jsonl.gz](before-wire.jsonl.gz) | [after-wire.jsonl.gz](after-wire.jsonl.gz) |
| 2 | 候选 → 基线 | [before-wire-2.jsonl.gz](before-wire-2.jsonl.gz) | [after-wire-2.jsonl.gz](after-wire-2.jsonl.gz) |
| 3 | 基线 → 候选 | [before-wire-3.jsonl.gz](before-wire-3.jsonl.gz) | [after-wire-3.jsonl.gz](after-wire-3.jsonl.gz) |

每对的两行模式内字段差分和一行同配置跨版本汇总均带 `rep` 编号，共九行。三轮使用同一个探针和容器镜像，两个版本的服务二进制分别记录。每版九条压力记录包含 `rep`、模式、延迟分位数、吞吐、错误数、内存和 goroutine 采样。[逐字段差分](delta.jsonl.gz) · [基线构建](before-build.txt) · [候选构建](after-build.txt) · [基线压力数据](before-load.jsonl) · [候选压力数据](after-load.jsonl)

## 核对归档结果

在项目根目录运行，需 Python 3。比较器接受 gzip 或未压缩的原始记录。每对结果末行应为 52 对、0 个未解释差异。

```bash
set -e
svc=docs/codex-device-audit/service
for suffix in '' -2 -3
do
  python3 "$svc/compare.py" "$svc/before-wire$suffix.jsonl.gz" "$svc/after-wire$suffix.jsonl.gz"
done
PYTHONDONTWRITEBYTECODE=1 python3 "$svc/test_compare.py" "$svc/after-wire.jsonl.gz" -v
```

测试会复制真实记录，在内存中依次制造 15 种变异。覆盖 turn 从 JSON 字符串变为对象、大整数丢失最低位、重复 JSON 键、增加同名 header 的值、客户端 usage 被改、上游事件错序、下游 WS 丢事件、下游 WS 状态被改、使用其他对话签发的 parent、使用其他对话签发的 call ID，以及凭证 SHA-256 被改。另验证普通 HTTP 双会话头冲突、同一缓存键的标识变化、投影误用 compact 和原缓存键变化。每种都必须被拒绝，原始归档可继续比对。[变异回归](test_compare.py)

## 从源码重跑

需要 Go、Docker、已经安装的 `alpine:3.21` 镜像、支持 `-addext` 的 openssl、shasum 和 Python 3。可用 `CPA_AUDIT_IMAGE` 指定本地已有镜像。两版共用当前工作树的探针与同一镜像。[运行脚本](run.sh) · [服务探针](service_test.go) · [本地上游](sink_test.go)

```bash
set -e
root_dir="$(pwd)"
svc="$root_dir/docs/codex-device-audit/service"
evidence_dir="$(mktemp -d)"
mkdir "$evidence_dir/source-before"
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$evidence_dir/source-before"
for run in before-1 after-1 after-2 before-2 before-3 after-3
do
  case "$run" in
    before-*) source_dir="$evidence_dir/source-before" ;;
    after-*) source_dir="$root_dir" ;;
  esac
  "$svc/run.sh" "$source_dir" "$evidence_dir/$run"
done
for rep in 1 2 3
do
  python3 "$svc/compare.py" "$evidence_dir/before-$rep/wire.jsonl" "$evidence_dir/after-$rep/wire.jsonl" > "$evidence_dir/delta-$rep.jsonl"
done
PYTHONDONTWRITEBYTECODE=1 python3 "$svc/test_compare.py" "$evidence_dir/after-1/wire.jsonl" -v
```

每次运行将 `wire.jsonl`、`load.jsonl`、`build.sha256`、`server.log` 和 `test.log` 写入指定的新目录。容器退出即清理，临时证书、合成凭证和中间构建目录随之删除。审阅完输出后可运行 `rm -r "$evidence_dir"` 清理本轮证据及基线源码。[参考项目独立重跑说明](../reference/README.md)

## 固定条件与观察点

- 服务和探针在同一 `--network none` 容器中运行，CPA 在 `127.0.0.1:8317` 受理 API 请求，在 `127.0.0.1:8316` 提供 pprof。探针从 `/v1/models` 等待注册完成，再持测试 key 访问 `/v1/responses`、`/v1/responses/compact` 和 WS。容器将既有上游域名 `chatgpt.com` 指向回环 TLS 接收端。服务使用 `--local-model`、临时 HOME 和 auth 目录，信任证书仅传给 CPA 子进程。
- 四条导出记录提供同一账号、不同成员和 `self_serve_business_prolite` 计划的关系。测试仅使用合成样本，将 `credentials.chatgpt_account_id` 映射到 `account_id`，保留 `chatgpt_user_id`、显式 `plan_type` 和 `plan_type_defaulted=false`。主场景固定 `workspace-a/member-one`、`selected.json`、前端 key、模型 `gpt-6-luna` 和零次额外重试。各 mode 共用同一凭证文件 SHA-256。测试凭证过期时间为 2099 年，未配置 refresh token。JWT 的两种 aud、过期和刷新/保存路径在 Go 测试中验证。
- 配置通过原子替换从 off 切到 device/inject=false、device/inject=true，再回到 off，每次通过出站记录等待新状态生效。各状态使用新前端 WS。重启沿用同一完整凭证，再用同一文件名依次验证成员及 workspace 切换。最终规则场景删除整个 body metadata，保留管理员指定的 header，并检查追加规则只执行一次。
- 第一轮返回的 response、item 和 call ID 由该接收端签发。HTTP 第二轮提交完整用户输入、调用及工具结果，CPA 保留历史并去掉 HTTP parent。WS 第二轮仅提交该 parent 和工具结果，接收端核对账号、会话及物理连接。原始捕获保存每次上游请求、事件、客户端实际响应和下游 WS 的全部事件。比较器核实父子及调用引用后才为这些动态 ID 分配稳定别名，保留嵌套 turn 的外层类型、原始多值 header 的值序和整数精度。按报文字节检查 Content-Length，并验证 WS 握手随机 nonce。凭证头采用稳定别名。[字段比较器](compare.py)
- 真实服务每个模式执行 64 个请求，四个并发 worker 分四波发送。每 16 个请求采样一次 CPA 的 goroutine 数和 Linux VmRSS，吞吐的分母包含波次间的 pprof 采样。容器设 2 vCPU 配额和 768 MiB 内存，CPA 使用 `GOMAXPROCS=2`。这些数据描述同机短跑的开销和资源趋势。
