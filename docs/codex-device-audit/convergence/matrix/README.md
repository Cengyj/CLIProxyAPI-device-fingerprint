# Responses 接收端复核

主矩阵在 Linux arm64 的私有 Docker network namespace 内运行，网络模式为 `none`。客户端、CPA、sub2api、私有 PostgreSQL/Redis 和 TLS 上游通过 loopback 通信。实验进程使用本次创建的本地证书。三个文件 OAuth 包含相同合成工作区和三个不同成员，无 refresh token。两个项目使用独立生成的实验接入 key。客户端与接收端分别验证每一轮的唯一成功终态、响应 ID、助手回执和前序对话。接收端以精确匹配的合成 bearer 确认成员，并检查普通 Codex 路由的工作区头。

## 普通 Responses/SSE

每组有 20 段独立对话，每段 5 轮，50 轮同时包含头内和正文内 turn。第三轮加入一组工具调用及其输出，后续请求保留两者。每个成员均得到下表计数。每格依次为出现次数和不同值数。独立 session 读取当前协议实际输出的 `session_id` 或 `session-id`。逐轮差异另外保留两个头名和全部值。

| 项目和模式 | 独立安装头 | 平级安装 | 头内安装 | 正文内安装 | 独立 session | 独立 thread | window | request ID | cache key |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| CPA off | 0/0 | 25/5 | 25/5 | 25/5 | 100/20 | 100/20 | 100/20 | 100/100 | 100/20 |
| CPA device | 100/1 | 100/1 | 50/1 | 50/1 | 100/20 | 100/20 | 100/20 | 100/100 | 100/20 |
| CPA session | 100/1 | 100/1 | 50/1 | 50/1 | 100/1 | 100/20 | 100/20 | 100/100 | 100/20 |
| CPA full | 100/1 | 100/1 | 50/1 | 50/1 | 100/1 | 100/1 | 100/1 | 100/100 | 100/20 |
| sub2api off | 50/10 | 25/5 | 25/5 | 25/5 | 100/20 | 0/0 | 100/20 | 0/0 | 100/20 |
| sub2api device | 100/1 | 100/1 | 50/1 | 50/1 | 100/20 | 0/0 | 100/20 | 0/0 | 100/20 |
| sub2api session | 100/1 | 100/1 | 50/1 | 50/1 | 100/1 | 100/20 | 100/20 | 100/20 | 100/10 |
| sub2api full | 100/1 | 100/1 | 50/1 | 50/1 | 100/1 | 100/1 | 100/1 | 100/1 | 100/10 |

`analyze.py` 按项目、成员、段和轮配对。它同时核对两个项目各组的入站原文和头，检查 CPA 每段五轮的 T、每轮 W=T+`:0`、full 的 T=S、同成员两模式 S 逐字一致、三个成员 S 互异、四处安装值和独立请求 ID。CPA session 和 full 各有 150/150 的双侧 turn.session_id 相等、150/150 的双侧 turn.thread_id 相等。合法 turn_id 和开始时间的双侧原值也逐轮匹配。内置模式改变后，CPA 每轮显式缓存键、含助手及工具结果的输入、工具调用关联与自身 off 相同。sub2api session/full 每成员有 55 轮改变 cache key，另外 45 轮沿用该产品 off 的值。真实模型的缓存命中率和计费未测量。

## 短复现与协议入口

| 入口或场景 | 验证方式 | 本轮实收或源码行为 |
|---|---|---|
| CPA 冲突样本 | 本地端到端，基线与候选 | 同一原会话在独立头、平级正文、两处 turn 提供四种字面值。基线两模式中独立头为 `6ada798e…`，平级正文与正文 turn 为 `ef574bd2…`，头内 turn 保留 `incoming-header-turn`。基线 full 的两处 turn.thread_id 也不同。候选统一内置 S/T/W，并保留 turn 字符串内的转义和大整数 `9007199254740993123`。 |
| CPA 管理规则 | 本地端到端 | session/full 各测原平级 thread 存在和缺失。原值存在时 default 保留内置 T，缺失时使用 `admin-default`。override 改正文 session，凭据头规则改独立 window，filter 删平级 window。四条管理样本独立计数。 |
| CPA v8 配置编辑器 API | 本地端到端 | GET config.yaml 在缺失管理 key、错误管理 key、使用下游接入 key 时返回 401。认证 GET 返回四模式能力头、no-store 和文件 SHA 对应的 ETag。允许原 HISTORIC 随无关字段更新保留；会拒绝新未知值。按 ETag 依次保存 off、session、off、device、full，每次保存都到上游核验实效，旧 ETag 的写入返回 412，新无效值返回 422。此探针使用面板调用的 API。浏览器 DOM 和实际鼠标操作未在本探针内驱动。 |
| 两项目普通 JSON | 本地端到端 | 四模式每模式两轮，普通下游 `stream=false` 聚合上游 SSE。下一轮带上一轮实际返回的助手回执。 |
| 两项目 compact | 本地端到端 | 分别调用 `/v1/responses/compact`，上游返回单个 JSON。CPA 走 compact 自身的入站和上游规则。sub2api 四模式的上游正文均只有 model、instructions、input，实际安装头未随模式替换。 |
| 两项目非法 turn 输入 | 本地端到端 | 对坏 JSON、数组、空对象和空字符串分别保存头和正文。CPA session/full 遇非法 turn 头时省略它，按既有正文修复路径产生对象。现有合法空对象两处共享本轮标识。 |
| 实际 SIWC 与普通 OAuth | 本地端到端 | 同一 `use_siwc` 文件配置外层 M1 和内层 M2。Codex UA 命中普通 `chatgpt.com/backend-api/codex/responses`。普通 SDK UA 命中 `api.openai.com/v1/responses`，接收端匹配 M2，S 与普通 M2 相同，平级现有安装值采用嵌套 SIWC device_id。省略元数据的样本保留 SIWC 协议允许的独立会话头，未新增独立 thread/window 或安装字段。 |
| CPA 调用方、文件和配置重载 | 本地端到端 | 两把认证 key 带完全相同的原 session 时，session 的 T 不同，full 的 S/T 相同。同一 key 更换子线程仍保有根 T。两个匿名新请求有不同 T。前 512 个字节相同的原 session 在不同后缀下得到不同 T。两个成员显式共享同一安装 UUID 后仍有各自 S。相同成员在文件搬迁并更换合成 bearer 字节后保有 S。记录删除、禁用、同名重建、无效文件覆盖、全局 off 与文件 session、全局 session 与文件 off 的观察时间。 |
| sub2api 公开 WSv2 | 本地端到端 | 每模式两轮，客户端发送首轮真实 response_id 加一条新输入。每模式的两次业务发送都使用同一上游物理连接，次帧含首轮实际助手回执的完整三消息。ctx_pool 可复用既有握手。该样本中四模式均保有客户端安装输入。 |
| sub2api 启用 WSv2 时的公开 HTTP | 本地端到端 | 额外四次公开 HTTP 调用实际到 HTTP 上游并成功完成。公开 HTTP 的 transport 判定在 `openai_gateway_forward.go` 及 `openai_client_transport.go` 中选择 HTTP。 |
| sub2api 内部 Forward 转 WSv2 | 源码核对 | 普通 Forward 会先清空本尝试 staged IDs，再按本次账号设置相同对象给正文及头。内部 `forwardOpenAIWSV2` 合并 turn 元数据后应用 staged IDs，随后建立握手。公开 ctx_pool WS 入口直接调用 `buildOpenAIWSHeaders`，绕过普通 Forward 的准备步骤。compact 分支跳过普通的 staged IDs 计算。 |
| CPA 8.1.4 缓存与请求头 | 源码追溯 | `internal/runtime/executor/codex_executor_request.go` 的 cacheHelperDoc 接受显式 prompt_cache_key、ProviderSessionUUID 及格式特定的后备源。已有 cache.ID 可预置 Session-Id。SIWC 根据既有 session 头设自己的请求 ID。两项目的每轮 cache 对照保留这种协议差异。 |

旧 17:25 样本的工作树、运行二进制和凭据与本次不同。本轮从干净 `371ad7f58ba59c9636e6ad46e8a611ad07c340ac` 的快照重新构建了冲突、管理规则的基线，另外在同一固定基线发出 M1 的四组 100 轮，基线 session/full 的独立 session 都有 20 个值，嵌套 turn.session_id 均为 0/50 相等，full 的 turn.thread_id 也是 0/50。候选 off/device 与起始树各自配对的 100 轮完整上游字段均相同。主矩阵使用本轮候选。sub2api 只读校验历史构建清单内的 3,698 个后端文件，匹配已构建二进制，在新建私有 PostgreSQL/Redis 实例重新导入合成账号并运行。运行进程 `/proc/1/exe` SHA-256 为 `bfb9d032672db0ec91bcf5d05ae03accaa8c10818b5b7e536c552d0fe3a393af`。

## 证据与重跑

最终 CPA Linux arm64 运行文件 SHA-256 是 `176b8dc896366f07f9b073c38c73e82e97c64da86c713721df2a277a33ef6e26`。2,993 个源码清单项目的摘要是 `f117634a35051d13e61fcd7a1586e0337f79cbe86f2e3eeebad910de64ccad31`。同参数起始二进制的摘要是 `e17d49de3aa86072573b158a19a8c444edc4d030c501dc8436b8d8457c28f9fe`。最初中间候选的 M1/off 第 44 轮在并行回归期间超过探针原 12 秒上限。主机重启后原临时目录消失，本报告使用持久实验目录，用 60 秒上限、同一个全新接收端完整重跑基线、参考、最终候选与管理 API。

Linux 容器的原生 tmpfs 与 macOS 主机 bind mount 各接收 31 个边界样本。tmpfs 上两次删除分别在 367、256 ms 时首次观测到 400，禁用为 316 ms。host-bind 上对应时间为 247、369、289 ms。两个部署都在第一次轮询确认撤销，回滚 off 后收到 200。时间包含客户端启动和本地 HTTP 往返。旧试次在 host-bind 的第二次删除后曾连续收到 200 约 46.38 秒。重启后，修复前一次重跑同一场景也按期撤销。另用 watcher 的 Rename→Remove 事件序列在原始代码复现了已注册同名替换文件丢失删除通知。修复后 Codex、Claude 的对应回归均通过。旧进程当时的具体事件序列没有留存。两种部署的最终请求和实际二进制摘要均随证据归档。

参考 WS 的探针调试阶段有两次失败。一次在第二个 TLS 监听器就绪前拨号，一次把真实公开 HTTP 请求送到了仅实现 WS handshake 的接收器，应用返回 502。复现脚本现会等待两个监听器并在第二个接收器实现 HTTP 响应，留下四模式的公开 HTTP/WS 实收。

当前 `evidence/wire.tar.gz` 的 SHA-256 为 `ec8b6c0161d1f0e8a8e06e499184a29d8e02bf9185089a329dfc7d12a676f2ff`。归档含脱敏接收端原文、头值顺序、客户端原始输入和完整终态、实际运行进程摘要、构建参数与源码清单。`evidence/counts.json` 按成员列出计数及硬断言失败项。`evidence/paired.jsonl.gz` 保存与自身 off 每一轮的新增、替换、移除及两侧字面值。`evidence/field-counts.json.gz` 按字段汇总这些动作及相等次数。`evidence/admin.json` 单列管理员有意改写的四次请求。

在 CPA 仓库根目录，使用已安装的 Go、Docker、OpenSSL、Python 3.9+ 及 websocket-client。实验复用旧实验的已验证 sub2api 可执行文件、账号导入工具及 WS 接收器。脚本核对本地镜像，不会拉取新镜像。每次复现使用新目录。下列命令运行主矩阵和补测，并停止对应实验服务。

```sh
repo=$(pwd)
probe="$repo/docs/codex-device-audit/convergence/matrix"
out=$(mktemp -d)
mkdir "$out/baseline-src"
git archive 371ad7f58ba59c9636e6ad46e8a611ad07c340ac | tar -xf - -C "$out/baseline-src"
(cd "$out/baseline-src" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 GOPROXY=off go build -mod=readonly -buildvcs=false -trimpath -ldflags='-s -w' -o "$out/baseline-linux" ./cmd/server)
python3 "$probe/build.py" "$repo" "$out/candidate"
python3 "$probe/deploy.py" start "$out/matrix-run"
python3 "$probe/deploy.py" baseline "$out/matrix-run" "$out/baseline-linux"
python3 "$probe/deploy.py" baseline-main "$out/matrix-run" "$out/baseline-linux"
python3 "$probe/deploy.py" sub "$out/matrix-run"
python3 "$probe/deploy.py" sub-ws "$out/matrix-run"
python3 "$probe/deploy.py" cpa "$out/matrix-run" "$out/candidate/server"
python3 "$probe/management.py" "$out/candidate/server" "$out/matrix-run"
python3 "$probe/deploy.py" start "$out/boundary-run"
python3 "$probe/discriminators.py" "$out/candidate/server" "$out/boundary-run"
python3 "$probe/deploy.py" start "$out/bind-run"
python3 "$probe/discriminators.py" "$out/candidate/server" "$out/bind-run" --storage host-bind
python3 "$probe/bundle.py" "$out/matrix-run" "$out/boundary-run" "$out/candidate" "$out/evidence" --bind-lab "$out/bind-run"
python3 "$probe/deploy.py" stop "$out/bind-run"
python3 "$probe/deploy.py" stop "$out/boundary-run"
python3 "$probe/deploy.py" stop "$out/matrix-run"
```

本次实际运行目录是 `/Users/ceng/Downloads/CPA-session-full-20261130.Miyb4f/verification/matrix`。该目录下的 `matrix-run`、`boundary-final`、`bind-final` 中各自的 `containers.json` 均为空；重复执行 `deploy.py stop` 可复核。去抖用例修复前后的测试输出为 `deletion-red.log`、`deletion-green.log`、`deletion-race.log`。生产二进制的实际编译环境另外设置了 `GOFLAGS=-p=2`，限制同时编译的包数量。打包时另记录最终取证脚本的摘要，编译时摘要保留在 `build.json`。
