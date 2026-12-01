# Codex device 第二轮商用审查

> 本页下面的测量和通过数量属于历史第二轮，不能代表当前源码。当前 `verify.sh` 的 feature/race selector 已包含所有 `Codex` 测试及公共 Responses WebSocket、interrupt、steer、attempt 工具回归，并纳入 `sdk/cliproxy/session` 与 `internal/cache`。实际选择器保存到每次输出的 `selectors.txt`；实际执行名称以 `device.jsonl` 和 `race.jsonl` 的 `Action=run` 为准。`linux && codexdeviceaudit` 的独立服务探针不在原生全仓测试中自动运行；必须另跑 `service/run.sh` 的 `native-scope`、`convergence` 等模式。

本页保留第二轮的基线、改动及实测。当前交付在该版本上进一步修复凭证身份与 WebSocket 写入，并验证多账号并发与性能。[第三轮报告](../round3/README.md)

本轮以第一轮交付时尚未提交的工作树为基线。先保存该版本的源码，再沿实际请求、凭证持久化和物理连接三个方向分别复现问题。随后将候选与这份基线、第一轮修改前的历史版本放在同一台机器上回放。三者使用相同模型、凭证、前端 key、工具历史、上游响应、构建参数及资源配额。

| 代号 | 来源 | 用途 |
|---|---|---|
| H，historic | 原仓库提交 `b1d1f46e04c7afce1951712fe5af9b6cb4f40d71` | 复查第一轮短测所见的变化 |
| B，baseline | H 加第一轮完成时的九个生产文件差异 | 本轮缺陷与性能的验收基线 |
| C，candidate | B 加本轮工作树变更 | 最终交付版本 |

B 的 `cmd/`、`internal/`、`sdk/` 全部 Go 文件及根 go.mod/go.sum 共 2,484 个，按路径排序，将每个仓库相对路径、NUL 和文件二进制 SHA-256 串联再求 SHA-256，结果为 `1f8fc8da4e5dc7b990ef3b57e31d0c09aeaf5b61221edad144642239f4c585e0`。九个生产文件的补丁已用 H 独立重建并逐字节比对。下列重建步骤只需要本仓库和归档补丁。夹具及基准使用当前 checkout，服务生产构建无需上一轮新增的测试文件。[第一轮记录](../README.md) · [B 的生产补丁](baseline-production.patch.gz)

## 身份和发送边界的修复

| 入口 | B 上实际复现 | C 的行为及覆盖 |
|---|---|---|
| 会话撤回、凭证删除、请求取消与 WS 握手并发 | 挂起代理 CONNECT、SOCKS 或上游 101 后再关闭，部分 Execute/Stream 仍会发业务帧或退回 HTTP。精确记录仅尾部空格不同，按一条记录关闭会误关另一条。复用连接时在生命周期绑定中取消也有机会发送首帧。 | 冷拨号在已知会话上登记确切凭证归属并可取消，候选连接提交前、业务写入前复核撤回状态。取消阻塞中的连接，进入既有恢复边界。18 个新叶子在 B 失败，在 C 全部通过。已上网的帧无法追回。无执行会话 ID 的临时请求覆盖 context 取消，按凭证关闭只定位持久 store 的会话及已登记拨号。[传输复现与锁范围](transport/README.md) |
| 磁盘轮换与 Metadata-only 保存 | 某些受支持的时间戳别名或数字时间戳被误认作旧式 access-only，保存后使用过时的 bearer。清除一项 plan 或账号时，旧别名或重签的旧账号 ID token 仍可能恢复原成员。 | 统一受支持的时间读取规则，保留旧 canonical 写法的既有兼容性。在同一凭证分区内同步 plan 及其来源，核对被清除账号与 token 主体。22 个输入分别经过 Save、冷加载和真实 HTTP，B 有 10 个失败，C 的 22 个均通过。[凭证证据、例外与完整包结果](lifecycle/README.md) |

业务改动由十个 Go 文件组成。HTTP 与 WS 通过既有 attempt 快照共享策略。最终用户规则、公开 UUID 派生、off 默认值和 active duplex 冻结沿用原契约。通用 credential 时间解析从 SDK 移到已有依赖的 internal/auth 包，原 SDK 调用委托给相同实现。未增加服务端点、后台刷新任务或跨账号全局缓存。[逐文件前后 SHA-256](go-sources.json)

## 哪些热路径确实改善

- 在无须改写 metadata 的路径延迟完整 JSON 语法校验。12,318 B 和 160,798 B 的无 metadata 输入分别从 6,457 降至 3,188 ns/op、从 62,087 降至 44,299 ns/op。四个阶段的错误和完整出站字节在 150 个案例中一致。有目标的路径仍扫描一次原始根、验证一次语法、查询一次当前 Doc。初测的小型改写和大历史注入耗时分别上升 15.8%、17.4%。固定预热、只切换 ApplyDoc 的八对复核为 +1.39%、−4.98%，四组分配次数相同。[完整正负数据与预热对照](core/README.md)
- 握手身份使用分域的定宽摘要，保留同名多值的真实次序。选中不透明 bearer 的身份提取由 724.2 降至 215.8 ns/op、11 降至 0 allocs/op，JWT 由 1,004 降至 568.2 ns/op、12 降至 5 allocs/op。off 的本地身份比较在两版均为零分配。另在真实回环 WS 上测得，device 每次完成一次往返从 209 降到 198 次分配，inject 从 221 降到 210 次。分别计时 300 次的五对样本中，每个样本都只握手一次。device 的往返中位耗时从 54.77 升至 56.10 µs，inject 从 56.49 降至 55.02 µs。[握手和完整 WS 往返基准](transport/README.md)
- 普通 typed 配置保存已知必须保留磁盘 outer，直接按该规则合并一次。真实文件锁、fsync 和 rename 测量中，分配中位数由 18,313 降至 16,044 B/op、149 降至 135 allocs/op。五对样本的文件写入耗时区间重叠。[持久化测量](lifecycle/benchmarks.json)

## 构造与缓存开销

原先每次创建 `CodexAutoExecutor` 时，HTTP 与 WS 各自分配一个 resolver，然后用前者覆盖后者。每个 resolver 又内嵌 8 KiB 淘汰记录，即使配置为 off 或进程始终只有一个账号也会分配。现在 HTTP 复用 WS 内嵌的同一个 `CodexExecutor`，淘汰位表在第 513 个记录实际替换旧条目时才于锁内分配。没有发生淘汰时也跳过用于查询位表的哈希。配置和身份提示由同一对象拥有，独立创建的 executor 仍相互隔离。

在 darwin/arm64、Apple M6、Go 1.27.1、GOMAXPROCS=2 上，以服务注册时会逃逸到堆的实际构造函数跑五对交错基准，每次 5,000 次构造。分配由 **19,016 B 和 6 次降到 136 B 和 4 次**。这是服务启动及配置重绑定的成本。达到容量后仍是 512 个条目和 8 KiB 位表，重启后稀疏凭证仍可能失去提示。容量、8,192 次淘汰、迟到版本、清除以及跨传输行为均在相同契约用例中验证。[构造测量原文](construction.txt)

本轮保留 CPA 自己的设备 ID 派生、版本顺序保护和连接恢复逻辑。已有文件可以从完整身份重建原 ID。将身份改成随机持久化 seed 会要求为已有凭证选择迁移策略，并改变冷加载行为。短生命周期的身份提取、无目标请求和构造器已经能分别在这些边界内优化。[CPA 与 sub2api 的字段和生命周期对照](../reference/README.md)

## 本地服务的测量设计

- 使用当前安装的 Linux arm64 Alpine 镜像，仅作隔离的运行环境。驱动从指定源码交叉编译三个服务与同一探针，固定 `-trimpath -buildvcs=false`。容器无外网，使用临时证书将既有上游 URL 指向容器内回环 TLS 接收端。CPA 通过外部 API 和前端 key 接收真实客户端请求，设置 `--local-model`、独立 HOME、合成 auth 和零次额外重试。
- 六个区组各运行三个版本全部排列中的一个，各版本在首、中、末位置各两次。每个区组内三版的 mode 次序相同，六组也遍历三个 mode 的全部排列。每种 mode 启动独立 CPA 进程，以免热重载或前一模式的堆占用影响该模式起点。过载真实上游、24 小时稳定性和生产流量分布均在本实验边界以外。
- 容器固定 2 vCPU 和 768 MiB，CPA 与请求端分别设 GOMAXPROCS=2。每次先用真实签发的 ID 执行 HTTP 完整工具历史和同 socket 的 WS 增量续接。两种负载分别是带完整 metadata 的小请求、含 128 条历史且无 metadata 的大请求。每种负载均在上游预检历史与设备字段，然后预热。小请求每轮 4,096 笔，大请求 256 笔，四个并发客户端持续发送。四波耗时加总作为吞吐分母，各波间采样、预热、写文件和启动均排除在计时外。每笔响应检查 HTTP 状态和已完成的上游返回，接收端计数核对实际发送次数。
- 每波记录容器 cgroup v2 的 CPU 与节流计数、独立 CPA 进程 CPU ticks 变化，各模式五个采样点包含 VmRSS 和 goroutine 数。全部请求延迟保存为纳秒，可重新计算分位数。区组内配对反映同轮相对变化；表中的各版中位数取自六次独立样本。客户端为固定并发、收到回复后才发下一笔的闭环负载。
- 第一组的三版还分别启动独立实例，使用四个活跃客户端连续请求，原子切换 off、device、inject 六次。推进到下一次切换前，接收端必须实际看到每个客户端都发来符合目标配置的一笔请求。逐笔核对独立安装字段、嵌套 turn、头、账号与 bearer，允许已经开始的旧配置请求在切换期间完成。[探针](../service/commercial_test.go)

## 独立 CPU 采样

在 B 的真实服务上，对 device/false 的两种负载分别连续采集 6 秒 CPA CPU profile，与正式计时分开。小请求 4.53 秒 CPU 样本中，经过设备命名函数的累计样本为 0.04 秒，上游 uTLS 握手为 1.71 秒（37.75%）。大请求握手占 13.03%，设备函数所在调用栈约占 1.02%。毫秒级采样的归因精度有限。CPA 的既有 Codex HTTP 传输在这个上游域名上为每个请求建立独立连接并随响应体关闭连接。本轮保留这项传输契约。压测中的 TCP 计数与 WS 重连分别记录。[小请求 CPU 样本](service/profile/device-small.pprof) · [大请求 CPU 样本](service/profile/device-large.pprof)

## 三版本正式服务结果

六个区组合计 **235,008 笔计时请求**。H、B、C 各 78,336 笔，各版错误均为 0。这 235,008 笔均走 HTTP。上游 TCP 新连接数各为 78,336，与现有 HTTP 独立连接契约一致。另有 216 笔实际 HTTP/WS 多轮协议请求。WS 在连续业务请求中的重连次数由上文单独的复用基准测量。每版独立运行的配置切换实测分别核对 H 780、B 787、C 660 笔出站，均未发现 body/header 使用不同快照。第一轮的 52 个全面场景也用 B 和最终 C 重新回放，52 对均无未解释差异。[完整负载与延迟分布](service/paired-evidence.tar.gz) · [六个区组统计](service/summary.json) · [52 对字段差异](service/wire-delta.jsonl.gz)

小请求为 323 B，大历史为 137,033 B。前三个吞吐列是每版六次的中位数。末列是在同一区组内先计算 C/B 变化率，再取六个变化率的中位数，两种计算次序不同。

| 模式与负载 | H RPS | B RPS | C RPS | B p50 / p95 / p99 毫秒 | C p50 / p95 / p99 毫秒 | C 相对 B 配对吞吐 |
|---|---:|---:|---:|---:|---:|---:|
| off，小请求 | 1,261.6 | 1,208.8 | 1,260.8 | 2.45 / 4.83 / 26.21 | 2.39 / 4.27 / 26.79 | +3.94% |
| off，大历史 | 530.0 | 527.4 | 536.2 | 5.24 / 23.39 / 33.94 | 5.11 / 27.47 / 37.66 | +2.02% |
| device，小请求 | 1,256.3 | 1,213.8 | 1,256.6 | 2.46 / 4.73 / 27.34 | 2.38 / 4.59 / 25.60 | +1.48% |
| device，大历史 | 517.9 | 506.9 | 516.8 | 5.53 / 29.72 / 35.79 | 5.28 / 26.00 / 37.32 | +2.81% |
| inject，小请求 | 1,257.0 | 1,255.6 | 1,244.1 | 2.41 / 4.36 / 25.54 | 2.41 / 4.43 / 26.63 | -0.27% |
| inject，大历史 | 516.3 | 502.8 | 535.3 | 5.30 / 28.36 / 40.96 | 5.30 / 23.50 / 43.39 | +1.66% |

第一轮 64 笔短测中，device/false 曾出现约三成的吞吐下降。此次 H → B 的小请求 device/false 配对吞吐中位变化为 −0.57%，开启注入时为 +1.55%。最初的下降幅度没有在这批长负载中复现。最终 C 相对 B 的 device/false 小请求和大历史分别为 +1.48% 和 +2.81%，注入小请求为 −0.27%。大历史注入的 p95 从 28.36 降至 23.50 ms，p99 同时从 40.96 升至 43.39 ms。各区组耗时都有波动，也实际发生容器 CPU 配额节流。不能据此给出生产吞吐或尾延迟承诺。

首批相同设计的实验另计 235,008 笔，三版同样零错误。该批候选构建后，凭证保存又修正了有效零时间戳对后续别名的优先级。其数据仅保留为探索记录，没有混入上表。该批 B → 候选的 device/false 小请求配对吞吐中位数为 −13.27%，其中一个区组的 off 也下降超过 50%。数值随轮次变化，设备代码自身的收益以分离的微基准为依据。[首批构建与逐轮结果](service/early-trials.json.gz)

三版分别采集进程 CPU、VmRSS 与 goroutine。正式 C 的 VmRSS 采样范围为 65,092–607,680 KiB，goroutine 为 46–47。B 为 65,232–630,116 KiB、46–47。在单账号、四并发的独立复核中，C 停流后强制 GC 的活跃堆从 204.93 MiB 在 5 秒后降至 9.73 MiB，RSS 在 30 秒时降至 52.86 MiB。停流时约 81% 的抽样存活字节来自建立上游 uTLS 连接或在该连接上发送 HTTP 请求的调用栈。B 呈类似趋势。采样窗口内可以看到内存回收，高峰期仍需为传输留出余量。[堆分析](service/heap.md)

另用单个进程持续运行 180 秒，检验同一实例在反复处理历史请求时的资源变化。B、C 各运行一次，均为 device、inject=false，每秒 200 笔，四个客户端。各 36,000 笔全部按计划发出并在上游完成，其中 2,117 笔带 128 条历史。两版错误均为零。B 的 p50/p95/p99 为 1.846/3.390/4.210 ms，C 为 1.823/3.391/4.241 ms。C 在第 30 至 180 秒的六个 RSS 采样点为 156.2–157.3 MiB，goroutine 为 48–49。两版 cgroup 均未记录 OOM。这个固定速率实验覆盖单账号和三分钟持续流量。[逐窗口数据、复算与复现](service/sustained.md)

## 本轮检查与回退条件

| 检查 | 最终工作树实测 |
|---|---|
| 设备功能与最终用户规则 | 10 包的设备专项执行 174 个顶层、1,227 个子用例。另有 5 个最终规则与会话边界测试及 9 个子用例，全部通过。 |
| 并发与静态检查 | 11 包定向 race 通过 213 个顶层、1,309 个子用例，另在 `internal/auth` 下执行全包 race，9 个顶层通过。这些专项均无 skip。相关包 vet、原生服务构建、33 个变动 Go 文件的 gofmt 核对、`git diff --check` 均通过。 |
| Fuzz | 启动 3 个 worker，完成 339 个既有语料，30 秒目标窗口累计执行 344,223 次，发现 2 个新增覆盖输入，未出现失败。 |
| 首次全仓 | 109 包通过，1 包失败，28 包无测试文件。顶层 11,537 通过、16 跳过、1 失败。失败为 AIStudio 的 `TestAIStudioExecutorClaudeMalformedFunctionCallCancelAfterErrorRecordsConductorFailure/stream_end`，等待 conductor 结果超时 3 秒。`internal/translator` 没有可执行测试。 |
| 独立复核 | 相同断言、未插桩的八对 B/C 中，该超时分别出现 3/8 和 2/8 次。候选随后按首次命令完整复核一次，11,538 个顶层、19,953 个子用例通过，16 个跳过项与首次完全相同。现有样本足以在 B 上复现该超时，发生率变化无法可靠估计。[逐对观测与两次全仓结果](aistudio-recheck.json) |

全仓明确跳过的 16 项逐项列出原因。生产上游接受行为需要有效凭证，远端 Home 生产者的字段一致性和持续一天的资源趋势也在本地验收范围之外。[命令、匹配数量和跳过清单](checks.json) · [首次审查与参考对照](../README.md)

若新请求的设备字段被上游拒绝，可关闭受影响凭证的 device。全局关闭使用 `oauth.providers.codex.device-fingerprint-mode: off`，同时清理或关闭仍强制 device 的凭证覆盖。只有缺项注入引起兼容问题时，可单独关闭 `device-fingerprint-inject-missing`。已建立的 duplex 连接保留原握手和冻结策略，立即切换需要结束并重新建立相关会话。若发现成员串用或续接到了错误连接，应先停止使用受影响的凭证及会话，再用独立账号重新验证凭证、握手和续接归属。[配置与字段差分](../README.md#开启和回退)

若问题出现在配置关闭后仍执行的凭证保存或通用构造路径，可按下节重建 B 并替换服务二进制。B 会重现本轮已证实的撤回与保存缺陷。发生凭证误写时需要用可信备份或重新登录恢复字段。性能回退判断可在相同 CPU 配额、并发、输入大小和历史分布下同时复查错误、p95/p99 和 RSS，本地百分比未用作生产 SLO。

## 重建与复查

从 CPA 仓库根目录执行。需要 Go、Python 3、Docker、本地已有的 Alpine 镜像和支持 `-addext` 的 OpenSSL。驱动默认选取本机 `alpine:3.21`。以下环境变量固定为本次本机 linux/arm64 镜像 ID。

```sh
set -e
root_dir=$(pwd)
work_dir=$(mktemp -d)
export CPA_AUDIT_IMAGE=sha256:44a6f7553c8c781e866bff55925265f24b20949ef5bfc318aa3280c90ee499d5
mkdir "$work_dir/H" "$work_dir/B"
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$work_dir/H"
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$work_dir/B"
gzip -dc docs/codex-device-audit/commercial/baseline-production.patch.gz | (cd "$work_dir/B" && git apply -)
suite=docs/codex-device-audit/commercial/service
python3 "$suite/run.py" --historic "$work_dir/H" --baseline "$work_dir/B" --candidate "$root_dir" --output "$work_dir/runs"
python3 "$suite/summarize.py" "$work_dir/runs" > "$work_dir/summary.json"
```

在独立输出目录使用 `--profile --baseline <源码> --output <新目录>` 可采集 CPU 样本。使用 `--reload-only` 可单独复现活跃流量下的配置切换。此前的 52 场景回放另有专用脚本。驱动退出会清理容器、证书和中间可执行文件，原始结果保留在所指定的输出目录。[实际服务驱动](service/run.py) · [52 场景回放与字段比较器](../service/README.md)

在另一临时目录从 H 与补丁重建 B，再从最终工作树重建 C，按驱动的参数交叉编译。两份 Linux 二进制 SHA-256 均与正式负载和停流实验吻合，B 为 `d849107fe319dc8d24b5d2645957ccaf15379039ebd0556b52eeab9c6b4de0e9`，C 为 `d0f806571d3788ab78be37cfc645e7f9e5f9f5689f356d1f0e86e19a9fc67eb8`。以下命令也可独立复查已归档的字段差分、汇总全部 Go 检查，或测量构造开销。[专项与全仓检查脚本](verify.sh) · [构造基准](../../../internal/runtime/executor/codex_device_fingerprint_constructor_bench_test.go)

另从同一归档补丁创建干净的 B，按分项报告提供的夹具重跑。150 组 payload 字节差分与原记录一致。凭证保存的 132 条 B/C 出站记录一致，B 复现 10 个失败，C 的 22 例全过。WS 的 18 个回归子例也均在 B 失败、在 C 通过。[payload 重跑](core/README.md) · [保存与冷加载重跑](lifecycle/README.md) · [WS 撤回重跑](transport/README.md)

```sh
python3 -B docs/codex-device-audit/service/compare.py "$suite/baseline-wire.jsonl.gz" "$suite/candidate-wire.jsonl.gz"
sh docs/codex-device-audit/commercial/verify.sh "$work_dir/checks"
```

构造基准使用两份源码和同一夹具。在 POSIX sh 或 Bash 中先确认两版都匹配基准名，再运行五对相邻测量。

```sh
fixture=internal/runtime/executor/codex_device_fingerprint_constructor_bench_test.go
cp "$fixture" "$work_dir/B/$fixture"
pattern='^BenchmarkCodexDeviceFingerprintExecutorConstruction$'
for version in B C
do
  tree="$root_dir"
  if [ "$version" = B ]; then tree="$work_dir/B"; fi
  (cd "$tree" && go test -mod=readonly -c -o "$work_dir/$version.test" ./internal/runtime/executor)
  "$work_dir/$version.test" -test.list="$pattern"
done
for order in 'B C' 'C B' 'B C' 'C B' 'B C'
do
  for version in $order
  do
    GOMAXPROCS=2 "$work_dir/$version.test" -test.run='^$' -test.bench="$pattern" -test.benchmem -test.benchtime=5000x -test.count=1
  done
done
```
