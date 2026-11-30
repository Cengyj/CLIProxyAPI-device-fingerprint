# 第五轮真实服务回放

基线 B 和最终候选 C 各完成 52 个单凭证场景、1,400 笔并发账号请求。先将每版的 device、inject 与该版的 off 比较，再按场景或会话、轮次逐笔比较 B 与 C。两版各 28 项开关差分符合下表，52 对单凭证结果、1,400 对多账号结果的未解释差异均为 0。四次探针日志均包括所选测试及其全部预期子项的 PASS。[原始捕获、日志、差分与可执行比较器](service-evidence.tar.gz)

## 出站字段

单凭证的 off、device、inject 各有 14 项，覆盖 HTTP、SSE、compact、WS 首帧及续帧。热回退后重复 HTTP 和 WS 双轮共 4 项，另有同凭证进程重启、四次换主体及管理员最终规则共 6 项。前三阶段保持相同的前端测试 key、凭证文件与版本、模型、输入、工具、传输及重试设置。表内的「安装头」指 `X-Codex-Installation-Id`。这批夹具的 off 出站已经省略客户端的独立安装头，合法 header turn 含客户端的 `installation_id`。每个差异的原值、终值和完整字段路径都存放在包内 `results/matrix-diff.jsonl`。[服务夹具](../service/service_test.go) · [逐字段比较器](../service/compare.py)

| 同场景的 off 出站 | device，inject=false | device，inject=true |
| --- | --- | --- |
| 完整 body 与 header turn，HTTP Responses、SSE、compact、WS | 替换 body 独立安装字段、body 与 header turn 内的安装 ID | 同左，并新增安装头 |
| body 缺 metadata、为 null 或标量 | body 保留原状，更新 header turn 内的安装 ID | 创建含独立安装字段的 body 对象，新增安装头，更新 header turn |
| body turn 只有 `turn_id` | body 保持原值，更新 header turn | 保留 `turn_id`，补 body 安装字段、turn 内安装 ID 和安装头，更新 header turn |
| body turn 是非法串、空串或字符串化 null | 删除无效 turn，更新 header turn | 恢复成只含安装 ID 的 JSON 字符串，补 body 安装字段和安装头，更新 header turn |
| body turn 直接传入数组 | 删除该 turn，更新 header turn | 删除该 turn，补 body 安装字段和安装头，更新 header turn |
| 管理员规则单独启用 | 此项只在 inject=true 运行 | 最终 body 无 `client_metadata`，安装头为 `admin-header`，`audit` 只含一个 `once` |

两版各自的回退 4 项均与相应 off 输出一致。单凭证重启前后，成员 one 的自动安装 ID 都是 `58983c6b-edd0-42c5-905c-5a3b3beb2175`，换同工作区成员 two 后变为 `f660b42f-b9d8-4b90-adb9-eff1c26b212d`。五次选中的合成账号/成员共有五个不同的自动 ID。比较包括 session、thread、turn、prompt-cache、业务字段、嵌套 JSON 字符串外层类型、多值头顺序及精度，完整 turn 中的 `9007199254740993` 在 CPA 的开关前后均保留。[单凭证回放与恢复](../service/service_test.go) · [比较器的 11 个变异用例](../service/test_compare.py)

## 账号、连接和协议引用

并发夹具使用 5 个凭证别名。每个阶段每个别名开启 2 个 HTTP 和 2 个 WS 会话。off、device、inject、rollback 分别产生 40、40、1,280、40 笔，每个别名共 280 笔。每版 80 个会话完成 700 次双轮工具往返。700 次 HTTP 出站各使用一条 TCP 连接，700 个 WS 业务帧由 40 条连接承载，每条 WS 只属于一个会话。one、two 的自动 ID 各自稳定，three 的凭证级 off 保留客户端值。four 与 outside 属于不同工作区，显式使用同一设备 UUID `9cc86741-75d5-42ba-a9fc-28599768d29e`。两者在全局回退 off 后继续执行凭证覆盖，使用各自认证及连接。包内 `results/summary.json` 给出 B/C 各阶段、每个别名的四个安装载体实值及独立断言。[并发夹具](../service/isolation_test.go) · [账号与连接比较器](../round3/compare_accounts.py)

上游接收端先核对选中的合成认证和账号，记录稳定别名。它持有签发记录，校验工具引用、账号、会话、是否已消费及 WS 物理连接。HTTP 第二轮回放完整工具历史，WS 第二轮将该连接刚收到的响应 ID 作为 parent。离线比较器先校验每次运行的 response、call、item、上下游事件顺序和原始 nonce 形状，再将会变化的签发值归一。每版对捕获注入 11 类错误，覆盖大整数丢位、重复键、额外头值、字符串变对象、错误 parent/call 与损坏的响应等，全部被拒绝。四份 CPA 及一份参考捕获逐一检查了授权别名、工作区别名，以及明文 Bearer、常见 JWT 前缀、电子邮件和列举的令牌字段，命中数均为 0。[签发与归属校验](../service/sink_test.go) · [捕获和离线自检](service-evidence.tar.gz)

## 构建与首次 HTTP 短测

宿主 Go 1.27.1 darwin/arm64 交叉编译 Linux/arm64。隔离容器使用同一个已有镜像、2 vCPU 配额及 768 MiB 内存，CPA 设 `GOMAXPROCS=2`、`--local-model`，额外重试 0。进程使用临时 HOME、auth 目录和合成文件，前端 key 别名为 `alias:front-key-1`，模型为 `gpt-6-luna`。探针经 `127.0.0.1:8317` 的公开接口发请求，既有上游域名在无外网容器内指向回环 TLS 接收端。[容器运行器](../service/run.sh) · [配置与凭证生成](../service/README.md)

| 实验 | B 服务 SHA-256 | 最终 C 服务 SHA-256 |
| --- | --- | --- |
| 单凭证矩阵 | `68dd064785d3ebc18132a533ff3c1ddc7c1414dce6bb17fa92a0036b3e057ef2` | `8e14600c06efa2ce2bcd0dc22b0f04e55645ab47e1c6fb1ea0c9f38e24f45a93` |
| 并发账号 | `8b8e7ae4dd0ff792faacbc68b19cd1748f11befdc56f1bd6a71e23b56c9260a4` | `d38c5eabb072d34b3ee2c0f6a92e493f52045fa7eb8637c1d835315f22944b7d` |

矩阵保留 Go 默认编译路径及 VCS 标记，不同源码目录也可能改变二进制指纹。并发账号构建为服务与探针都指定 `-trimpath -buildvcs=false`，其 B 服务与第四轮可复现构建 C 逐字节同指纹。每种夹具的 B/C 探针相同，矩阵和并发探针的 SHA-256 分别以 `750c511c`、`770ada58` 开头。归档含四份完整 build 文件、两组探针原始日志和源码清单。B 的源文件集合为 `195cf6d1…`，本次最终 C 为 `356a5d52…`。[本轮完整源码指纹](sources.json) · [第四轮构建记录](../round4/service-runs.json)

每版每模式以四并发完成 64 笔 HTTP 请求，分四波，开始及每 16 笔后采样一次。RPS 分母含波后的资源采样时间。共 384 请求，错误 0，测量期间新增 WS 握手 0。下表保留首次记录。最终 C 与全仓工程检查同时运行，B/C 的外部负载未固定，三个模式在此次 C 的吞吐均较低且 p99 均较高。由这次短测无法区分代码和外部负载各自的影响。随后串行完成六对交替版本顺序的 HTTP 测量。[五次原始采样与构建](service-evidence.tar.gz) · [六对 HTTP 延迟与吞吐](http.md)

| 版本、模式 | 请求/秒 | p50 ms | p95 ms | p99 ms | VmRSS 最小–最大 KiB | goroutine |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| B off | 676.3 | 4.241 | 9.408 | 17.454 | 59,484–65,664 | 45–46 |
| C off | 309.5 | 10.987 | 22.199 | 28.825 | 59,944–64,984 | 45–46 |
| B device | 456.2 | 6.317 | 17.055 | 21.277 | 69,196–73,984 | 46 |
| C device | 303.4 | 9.666 | 20.432 | 23.976 | 67,584–74,484 | 46 |
| B inject | 487.9 | 6.054 | 13.604 | 17.159 | 74,532–77,332 | 46 |
| C inject | 409.9 | 6.950 | 15.965 | 20.308 | 75,168–82,128 | 46 |

## sub2api 同账号开关对照

Go 1.27.4 的 `OpenAIGatewayService.Forward` 使用正常账号创建与更新代码、同一内存账号行 1、固定前端 key ID 41。首次启用由参考项目初始化 seed，之后按 off→device→off→device 切换，普通和 passthrough 各走六个 CPA 逻辑输入，共 48 次 HTTP 实发。48 份输入逐一对照了本轮 B 的 off 请求，其中八次历史输入换成参考接收端刚签发的真实 ID。36 行相对各路线初次 off 的差分复算后与原记录逐字节一致。此轮两次启用得到的自动安装 ID 均为 `89caffef-cc71-4516-9143-4f22281f4622`。[本轮参考原物](reference-evidence.tar.gz) · [实际转发探针](../reference/forward_test.go.txt)

| 参考路径实测 | CPA 决策与理由 |
| --- | --- |
| 两种非 compact 路径的 device 都写入 body、独立安装头及既有 turn 安装字段，非法非空 body turn 重建 | 保留 CPA 显式注入开关和非法载体处理方式，客户端既有缺省具备独立语义 |
| 普通 compact 三次相对 off 的差分均为空。透传 compact 的三次差异都只在独立命名空间的随机 `session_id`，第二次 off 也变化 | 保留 CPA 的 compact 设备覆盖，独立会话命名空间不进入设备功能 |
| 参考普通转发的嵌套大整数在 off 时已经由 `9007199254740993` 变成 `9007199254740992`。普通历史转发带完整输入，透传沿用本轮签发的 parent | CPA 继续保留大整数精度，并分别验证本项目 HTTP 完整历史和 WS 原连接续接。文件凭证的确定性派生沿用既有设备 ID，参考项目的账号表、随机 seed 与 WS 池留在参考侧 |

参考项使用内存 repository 和真实 HTTP 回环接收端。本次实发覆盖转发实现，参考数据库/Redis、管理 UI、公开 URL 鉴权及 WS 池未部署。真实上游验收待有效凭证。[参考调用链与适用范围](../reference/README.md)

## 离线复算和真实服务重放

归档中的 `B/`、`C/` 各含原始单凭证及多账号 JSONL、短测、构建、探针与自检日志。`reference/` 含本轮参考捕获、原差分、构建及日志。这四个文件与单独参考归档的相应文件逐字节相同。`results/` 含两版字段级开关及跨版结果、参考差分和每组输入/出站摘要。`provenance.json` 说明各 SHA-256 的字段和顺序约定。以下命令在仓库根目录执行，用默认 Python 断言复算。归档 SHA-256 为 `832e7e39fce8ac46a517120b1e8bda384ff354746f1847c1aa8bf2db8c1ad8b7`。[完整离线归档](service-evidence.tar.gz)

```sh
set -eu
suite=docs/codex-device-audit/round5
svc=docs/codex-device-audit/service
ref=docs/codex-device-audit/reference
trial=$(mktemp -d)
mkdir "$trial/saved"
tar -xzf "$suite/service-evidence.tar.gz" -C "$trial/saved"
(cd "$trial/saved" && shasum -a 256 -c SHA256SUMS && python3 -B verify.py)
```

从本地源码重跑时，先还原冻结 B，再在独立副本上应用 B→C 补丁。每次重新启动服务时会生成独立证书、临时配置和合成凭证。下述两套实验分别使用各自接收端签发的 ID。Docker 退出时移除容器，构建临时目录自动清理。复查完毕可删除 `$trial`。[冻结 B](baseline-go.patch.gz) · [B 到 C 的补丁](candidate-go.patch.gz) · [真实 CPA 运行器](../service/run.sh) · [参考项目运行器](../reference/run.sh)

```sh
mkdir "$trial/B"
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial/B"
gzip -dc "$suite/baseline-go.patch.gz" | (cd "$trial/B" && git apply -)
cp -R "$trial/B" "$trial/C"
gzip -dc "$suite/candidate-go.patch.gz" | (cd "$trial/C" && git apply -)
export CPA_AUDIT_IMAGE=sha256:44a6f7553c8c781e866bff55925265f24b20949ef5bfc318aa3280c90ee499d5
sh "$svc/run.sh" "$trial/B" "$trial/B-matrix" matrix
sh "$svc/run.sh" "$trial/B" "$trial/B-accounts" isolation
sh "$svc/run.sh" "$trial/C" "$trial/C-matrix" matrix
sh "$svc/run.sh" "$trial/C" "$trial/C-accounts" isolation
python3 -B "$svc/compare.py" "$trial/B-matrix/wire.jsonl" "$trial/C-matrix/wire.jsonl"
python3 -B docs/codex-device-audit/round3/compare_accounts.py "$trial/B-accounts/isolation.jsonl" "$trial/C-accounts/isolation.jsonl"
bash "$ref/run.sh" /Users/ceng/Downloads/sub2api-0.2.26/backend "$trial/B-matrix/wire.jsonl" "$trial/reference"
python3 -B "$ref/compare.py" "$trial/reference/wire.jsonl"
```
