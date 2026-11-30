# 第四轮真实服务回放

本轮冻结基线 B 与最终候选 C 各运行同一组容器夹具。两版各自通过 52 个单凭证场景、1,400 笔并发账号请求，跨版本逐字段比较均为 **0 个未解释差异**。两组 C 运行器退出码均为 0。B 保留了完整探针日志，顶层与全部预期子项均为 PASS，外层退出码未单独记录。[构建、日志、摘要与短测采样](service-runs.json)

| 实验 | 每版场景与观测 | 原始输入、出站及响应 | B/C 差分 |
| --- | --- | --- | --- |
| 单凭证 | off、device、inject 各 14 个场景，回退后的 HTTP 和 WS 双轮对话共 4 笔，另有同凭证重启、4 次成员/账号切换、最终规则共 6 个场景 | [B 捕获](baseline-matrix.jsonl.gz) · [C 捕获](candidate-matrix.jsonl.gz) | [逐字段差分](matrix-diff.jsonl.gz) |
| 多账号 | 4 个阶段、每阶段 5 个凭证别名同时各走 2 条 HTTP 和 2 条 WS 会话。inject 阶段每会话执行 32 次双轮工具往返，其他阶段各 1 次 | [B 捕获](baseline-accounts.jsonl.gz) · [C 捕获](candidate-accounts.jsonl.gz) | [配对结果](accounts-diff.json) |

## 字段和会话

每版的 28 项模式内差分都使用同场景的 off 捕获作对照。下表的独立安装头指 `X-Codex-Installation-Id`。合法 turn 在 body 和 header 中均保存为 JSON 字符串，其内部设备字段名为 `installation_id`。本组请求中，CPA 的 off 出站已经省略客户端提供的独立安装头，device 的差分从该出站值计算。[字段路径与前后值](matrix-diff.jsonl.gz)

| 输入/路由 | device、inject=false 相对 off | device、inject=true 相对 off |
| --- | --- | --- |
| HTTP Responses、SSE、compact 和 WS 首帧/续帧的完整载体 | 改写 body 的独立安装字段，以及 body/header 既有 turn 内的安装 ID | 同样改写三个既有位置，并补独立安装头 |
| 缺失、null、标量 metadata | 保留该 body 形状，改写既有合法 header turn 的安装 ID | 创建含独立安装字段的 body metadata，补独立安装头 |
| 仅含 turn_id 的合法 body turn | 保留 turn_id，既有 body 缺项继续缺省 | 保留 turn_id，补 body 安装字段、turn 内的安装 ID 和独立安装头 |
| 非法字符串、空串或字符串化 null 的 body turn | 移除无效 turn | 将 turn 恢复为含安装 ID 的 JSON 字符串，补 body 安装字段和独立安装头 |
| 直接为数组的 body turn | 移除 turn | 移除 turn，补 body 安装字段和独立安装头 |
| 用户最终规则 | 单独的管理员用例在 inject=true 运行 | 最终出站 body 已删除整个 metadata，独立安装头为 `admin-header`，自定义追加项只出现一次 |

两套夹具均执行 off→device→inject→rollback，原子替换配置后等待实际出站体现新状态。单凭证沿用完整凭证重启，公开安装 ID 保持一致，切换同工作区成员或换账号后得到各自的 ID。并发夹具中，`one` 和 `two` 的自动 ID 分别为 `58983c6b-edd0-42c5-905c-5a3b3beb2175` 和 `f660b42f-b9d8-4b90-adb9-eff1c26b212d`。`three` 的凭证级 off 在全局 device 下继续保留客户端原值。`four` 和 `outside` 位于两个合成工作区，凭证均显式指定同一 UUID 且开启 device。全局回退 off 后，这两个别名仍保留各自覆盖，并使用各自的认证与物理连接。[并发夹具与字段断言](../service/isolation_test.go)

每版 80 个会话完成 700 组真实工具往返。四个阶段依次捕获 40、40、1,280、40 笔，每个别名 280 笔。700 次 HTTP 出站由模拟端记录为 700 条 TCP 连接，700 个 WS 业务帧归属 40 条 WS 连接，每条连接只属于一个会话。接收端签发的 response、call 与 item 在同一次运行内校验。HTTP 第二轮以完整历史回放，WS 第二轮携带刚签发的 parent 并沿用原连接。校验覆盖上下游事件顺序、工具回传、会话、账号头和 body、header 的其余字段。离线比较器在校验动态值后才将其配对，逐值保留多值 header 的顺序、嵌套 turn 的外层类型和 JSON 整数。对 C 捕获注入 11 种错误的比较器自检亦已通过。[本地接收端](../service/sink_test.go) · [单凭证比较器](../service/compare.py) · [账号比较器](../round3/compare_accounts.py) · [比较器自检](../service/test_compare.py)

## 构建与资源

两组均使用本地已有的 Linux/arm64 镜像 `sha256:44a6f7553c8c781e866bff55925265f24b20949ef5bfc318aa3280c90ee499d5`，由 Go 1.27.1 darwin/arm64 在宿主交叉编译。矩阵沿用无 `-trimpath` 的构建，源码路径及默认 VCS 信息会影响其二进制摘要。账号夹具给服务和探针均传 `-trimpath -buildvcs=false`。后者服务的 B SHA-256 为 `2bb535e652e14cb0acc674850a8b785f9db21ec38888abf0c8f091c200eab9c1`，C 为 `8b8e7ae4dd0ff792faacbc68b19cd1748f11befdc56f1bd6a71e23b56c9260a4`。每种夹具的 B/C 探针字节相同。归档还记录了原始 JSONL、输入字段投影、完整 wire 字段投影的 SHA-256 和计算约定。[两种构建及四组指纹](service-runs.json)

矩阵额外执行每模式 64 个 HTTP 请求，4 个并发、4 波次，每波后采样一次 VmRSS 和 goroutine，吞吐分母包含采样时间。B/C 各 192 请求均成功，期间新增 WS 握手为 0。B 三种模式中 goroutine 为 45–46，VmRSS 为 61,048–77,416 KiB。C 为 45–46 和 61,952–79,648 KiB。运行记录保留了单次短测的逐模式延迟、吞吐及五次进程采样原值。[短测原始结果](service-runs.json)

## 复算与重放

在仓库根目录可直接复核已归档的输入与出站。以下命令使用默认 Python 断言。

```sh
set -eu
suite=docs/codex-device-audit/round4
svc=docs/codex-device-audit/service
accounts=docs/codex-device-audit/round3/compare_accounts.py
trial=$(mktemp -d)
python3 -B "$svc/compare.py" "$suite/baseline-matrix.jsonl.gz" "$suite/candidate-matrix.jsonl.gz" > "$trial/matrix.jsonl"
gzip -dc "$suite/matrix-diff.jsonl.gz" | cmp - "$trial/matrix.jsonl"
python3 -B "$accounts" "$suite/baseline-accounts.jsonl.gz" "$suite/candidate-accounts.jsonl.gz" > "$trial/accounts.json"
cmp "$suite/accounts-diff.json" "$trial/accounts.json"
python3 -B "$svc/test_compare.py" "$suite/candidate-matrix.jsonl.gz" -v
```

若要从本地源码重跑，在同一 shell 运行以下命令。B 使用本轮冻结的 H→B 补丁，C 使用最终工作树。探针对两个版本传入相同的前端测试 key、模型 `gpt-6-luna`、额外重试次数 0 和协议输入，并在每次运行时新建证书、合成凭证、auth 目录和 HOME。容器为 `--network none`，既有上游域名仅解析到容器回环的 TLS 接收端，CPA 子进程使用 `--local-model`、2 vCPU 配额及 768 MiB 内存上限。探针通过 `127.0.0.1:8317` 的公开 URL 发出请求。容器退出时自动移除，构建临时目录与临时 auth 目录自动清理。[合成凭证和模型路由](../service/isolation_test.go) · [配置和请求](../service/service_test.go) · [容器运行器](../service/run.sh)

```sh
mkdir "$trial/B"
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial/B"
gzip -dc "$suite/baseline-go.patch.gz" | (cd "$trial/B" && git apply -)
export CPA_AUDIT_IMAGE=sha256:44a6f7553c8c781e866bff55925265f24b20949ef5bfc318aa3280c90ee499d5
sh "$svc/run.sh" "$trial/B" "$trial/B-matrix" matrix
sh "$svc/run.sh" "$trial/B" "$trial/B-accounts" isolation
sh "$svc/run.sh" "$PWD" "$trial/C-matrix" matrix
sh "$svc/run.sh" "$PWD" "$trial/C-accounts" isolation
python3 -B "$svc/compare.py" "$trial/B-matrix/wire.jsonl" "$trial/C-matrix/wire.jsonl"
python3 -B "$accounts" "$trial/B-accounts/isolation.jsonl" "$trial/C-accounts/isolation.jsonl"
```

原始出站保留本次运行签发的 response/call ID、随机握手 nonce 与并发连接编号。重新运行后可用相应比较器核对逻辑字段及连接归属，核对结束后可用 `rm -r "$trial"` 删除本次生成的临时副本与结果。
