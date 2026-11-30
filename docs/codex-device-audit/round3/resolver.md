# 设备身份解析、缓存容量与握手兼容性

本轮在同一 Apple M6、macOS 27.2.1、Go 1.27.1 darwin/arm64 上测量。完整身份、access/ID token 各自独立的用例从 1,252 降到 961 ns/op，从 1,456 降到 976 B/op。连续六对用例的耗时变化中位数为 −17.8%。off 两版均约 54.5 ns/op、零分配。以下数字测量每次 `Resolve`，服务吞吐和多轮传输另行采集。[原始输出、profile 与复现工具](resolver-evidence.tar.gz)

## 热点和改动范围

HTTP 的 `cacheHelperDoc`、WS 的 Execute 和流式 preparation 以本次选中的凭证和 Responses URL 调用 `Resolve`。它产生公开安装 ID 和进程内的凭证主体摘要。最终握手在用户覆盖后经 `IdentityForHandshake` 读取头值，`CompatibleHandshake` 再与已发出的握手比较。[HTTP 入口](../../../internal/runtime/executor/codex_executor_request.go) · [WS Execute](../../../internal/runtime/executor/codex_websockets_execute.go) · [WS stream](../../../internal/runtime/executor/codex_websockets_stream.go) · [握手判断](../../../internal/runtime/executor/helps/codex_device_fingerprint_connection.go)

基线对 WarmJWT、ColdChurn、Parallel64 各做 1,100 ms 自适应采样，CPU 总采样为 8.55 秒，`Resolve` 栈累计 3.82 秒。其中 socket token subject 解析 1.35 秒，普通 OAuth 主体序列化和哈希 0.93 秒，`remember` 0.31 秒。对应的累计分配采样分别为 3.22、2.31、0.16 GB。mutex 以 1/32 采样，`remember` 累计等待 273.75 ms。其中并行基准执行 2,497,806 次。这里的累计值包含下层函数。该次 profile 仅用于定位，表中数据来自单独的无 profile 配对运行。

| 改动 | 实现及验证 |
|---|---|
| 私有凭证主体 | 使用字段数、变长长度和原始字节编码普通账户/成员，以及两份 JWT 的 issuer、subject、account、user。未识别主体沿用原来的 bearer 绑定条件。256 B 局部缓冲容纳常见身份，长字段可扩展。仅遇到无效 UTF-8 或 U+FFFD 时沿用 moego 的字符编码等价性。测试比较共享公开 UUID 后的握手决策。 |
| Token 解析 | 空 token 和不带点的 opaque token 跳过 JWT 解码。access 与可选 ID token 各自提供冲突判断。选中嵌套 SIWC bearer 时，外层 ID token 仍可补足公开 ID 的缺失字段，外层 bearer 仍用来否决旧缓存提示。socket 主体只取选中的嵌套凭证。测试覆盖不一致的 ID token、稀疏材料及两种选路。 |
| LRU 写入与淘汰 | 在原 mutex 内更新不可变身份的版本和代数，身份变化时才重新复制字段。第 513 个不同记录起，先记下被淘汰的精确 ID/epoch、删除旧键，再复用尾部条目与链表节点。用于淘汰位表的 SHA-256 输入仍是十进制 epoch、NUL 与原始 ID。测试覆盖清空、迟到快照、重新注册与容量压力。 |

持久凭证、配置和公开 v2 UUID 均沿用原格式。私有摘要随进程和连接结束而释放。每个 resolver 最多保存 512 个提示，首次淘汰时分配 65,536 位（8 KiB）的位表。保留的数据包含独立复制的记录 ID、账号、成员及计划，其字节数取决于这些字段的实际长度。bearer、JWT 原文与请求体仅在调用期间使用。位碰撞时限制跨版本恢复。只剩稀疏材料的凭证在重启或缓存失效后仍可能回退到 auth.ID，重新取得完整材料后按原公式派生。[实现](../../../internal/runtime/executor/helps/codex_device_fingerprint.go) · [顺序及淘汰回归](../../../internal/runtime/executor/helps/codex_device_fingerprint_registration_test.go)

## 六对基准

B 为本轮修改前的完整 Go 源码，由提交 `b1d1f46e04c7afce1951712fe5af9b6cb4f40d71` 与本目录的 Go 补丁恢复。两版从 B 编译，使用同一份测试夹具。C 仅覆盖采样时的 `codex_device_fingerprint.go`，该文件也包含本轮冻结策略提取的 `resolveEnabled`。握手文件在两次编译中均使用 B，以单独考察 resolver。工作树实际组合另跑 race。[本轮基线补丁](baseline-go.patch.gz) · [测试与输入定义](../../../internal/runtime/executor/helps/codex_device_fingerprint_resolver_round3_test.go)

两版各自编译测试程序，核实三个顶层 benchmark 及 14 个子项，`GOMAXPROCS=4`、`-benchtime=180ms -benchmem`。六对按 B/C、C/B 交替，第一次启动于 09:50:20，最后一轮结束于 09:50:59（2026-11-30，UTC+8）。表中每版指标为六次中位数，耗时变化按同组 C/B 比值取中位数。

| 用例 | B → C，ns/op | 配对耗时变化 | B → C，B/op | B → C，allocs/op |
|---|---:|---:|---:|---:|
| Off | 54.43 → 54.50 | +1.0% | 0 → 0 | 0 → 0 |
| WarmJWT | 1,187 → 1,035.5 | −16.2% | 1,440 → 961 | 12 → 10 |
| ColdChurn，顺序轮转 1,024 个 JWT 凭证 | 1,581 → 1,155 | −21.7% | 1,756 → 1,100 | 22 → 16 |
| Parallel64，4 个 worker、64 个 JWT 凭证 | 559.4 → 402.95 | −24.7% | 1,451 → 972.5 | 12 → 10 |
| Opaque | 812 → 493.7 | −39.3% | 1,104 → 320 | 14 → 4 |
| JWTNoID | 1,022.5 → 742.45 | −26.8% | 1,296 → 640 | 13 → 7 |
| DistinctJWT，两个不同载荷 | 1,251.5 → 960.85 | −17.8% | 1,456 → 976 | 12 → 10 |
| SparseJWT，缺成员和计划 | 1,669 → 1,424.5 | −11.7% | 2,168 → 1,688 | 18 → 16 |
| NewVersion，每次递增凭证版本 | 873.35 → 484.45 | −44.3% | 1,240 → 320 | 19 → 4 |
| SIWC，实际选中嵌套 bearer | 1,561.5 → 1,190.5 | −21.1% | 1,920 → 1,296 | 18 → 13 |
| Records1 | 320.2 → 182.05 | −43.2% | 1,104 → 320 | 14 → 4 |
| Records512 | 365.85 → 197.75 | −42.7% | 1,104 → 320 | 14 → 4 |
| Records513 | 420.4 → 213.2 | −47.8% | 1,120 → 323 | 14 → 4 |
| Records1024 | 593.25 → 369.25 | −38.0% | 1,223 → 346 | 18 → 6 |

首个 WarmJWT 样本的 access token 为 258 B、ID token 为 254 B，DistinctJWT 的 ID token 为 282 B，Opaque 为 16 B。Records 系列用完整 team 账号、6 B opaque bearer、16 个 worker 与同一个 resolver。每个 worker 独立轮转同一批只读凭证，超容量时仍有并发重叠命中。ColdChurn 的单 worker 顺序跨越整张表，每次都会淘汰。容量系列反映身份解析和临界区的合计成本。[既有基准和合成凭证](../../../internal/runtime/executor/helps/codex_device_fingerprint_bench_test.go)

## 兼容与顺序

新增矩阵交叉 11 种凭证、off/device、普通/SIWC、自动/显式 ID、三种实际 Authorization 头，共 264 条候选身份。每行将公开 ID 与针对所有候选的有方向握手决策写入摘要，共 69,696 次比较。B 与 C 都得到 `60f35012bbc78e6e718d2b770041c6780d47bbb0ed11bacb20e81b11285f638a`。另用 7 对共享显式 UUID 的凭证覆盖嵌入 NUL、超出局部缓冲、引号/反斜杠、非法 UTF-8、字面替代字符和空字段。两版全部通过。

实际工作树的 `-race -count=1` 通过 26 个顶层测试、107 个子项。helpers 第一组 15+59，executor 6+48，补充公开 ID 等用例 5+0，失败和跳过均为零。已核实参与运行的名称包括 `UUIDAndGoldenVectors`、`AccountStability`、`TeamAndStickyState`、`LateSnapshotAfterCacheEviction`、`SparseBearerWire`、`WebsocketFinalIdentityShapes` 和 `DuplexRegistrationChange`。8192 次新记录插入后，顺序回归仍检查 map 与链表均为 512，并验证迟到成员无法覆盖当前成员。原始选择式里未匹配的 `StableIDs` 已在证据中注明，公开 UUID 由实际运行的补充用例覆盖。

## 重放

在仓库根目录执行下列命令。脚本在新目录还原 H→B 与采样时的 C，以只读 Go overlay 编译两个测试程序，运行兼容用例及六对基准。加 `--checks-only` 可单独运行两版的兼容验证。复现工具已从归档重新还原并编译，通过两版兼容验证。

```sh
repo_dir=$(git rev-parse --show-toplevel)
trial_dir=$(mktemp -d)
mkdir "$trial_dir/evidence"
tar -xzf "$repo_dir/docs/codex-device-audit/round3/resolver-evidence.tar.gz" -C "$trial_dir/evidence"
(cd "$trial_dir/evidence" && shasum -a 256 -c SHA256SUMS)
python3 "$trial_dir/evidence/replay.py" "$repo_dir" "$trial_dir/runs"
go tool pprof -top -cum "$trial_dir/evidence/resolver-before.pprof"
go tool pprof -top -cum -sample_index=alloc_space "$trial_dir/evidence/resolver-alloc-before.pprof"
go tool pprof -top -cum "$trial_dir/evidence/resolver-mutex-before.pprof"
```

归档中 `checks.json` 记录环境、精确源码 SHA-256、race 命令和所有顶层名称，`*-outcomes.jsonl` 保留 Go 输出的测试结果事件。两份 `*-paired.txt` 包含每次起止时间和原始三项指标，`paired-summary.csv` 提供六对汇总。采样夹具 SHA-256 以 `5de10fb4` 开头，提交审查的夹具以 `32f057af` 开头，两者只差容量基准的两行注释。临时源码与二进制都在 `trial_dir` 内，复核后可删除该目录。
