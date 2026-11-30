# 四个设备载体的改写与最终握手读取

完整 body/header 同时带四个有效 UUID 载体时，实际的 `IdentityForHandshake → CompatibleHandshake` 从 1,155.5 降至 972.05 ns/op，每次分配从 1,312 B、28 次降至 800 B、14 次。向已有 turn 字符串补入缺失的安装键从 229.15 降至 166.9 ns/op。整个 metadata 缺失时保留原有嵌套写入，前后均约 414 ns/op、912 B、7 次分配。[原始输出、两轮配对表、四个 profile 与重放工具](carriers-evidence.tar.gz)

| 涉及源码 | 已测成本和处理 |
|---|---|
| `codex_device_fingerprint.go` 的 `ApplyDoc`、turn 改写和 `Identity` | 外层元数据遍历同时取得目标当前值，单独的 turn 字符串只需一次写入时直接使用 moego 的 `ojson.Set`。重复安装键仍逐项归一。WS 最终身份直接保存带类型标记的单值，重复键/多值仍保存有序 JSON 数组。遇到非法 UTF-8 或字面 U+FFFD 仍使用同一 JSON 编码契约。最终冲突合并同时支持这两种进程内表示。[实现](../../../internal/runtime/executor/helps/codex_device_fingerprint.go) |
| `codex_device_fingerprint_connection.go` 的 `ApplyHeadersFromSource` | 只有一个拼写的来源 turn 头且本次将实际处理时，直接读取来源的值切片，输出仍由 `ApplyHeaders` 独立分配。多个拼写按原先的排序、逐值顺序合并；空 ID 情况仍复制来源切片。[实现](../../../internal/runtime/executor/helps/codex_device_fingerprint_connection.go) |
| `codex_device_fingerprint_carriers_test.go` | 基线生成精确的改写和最终决策摘要。另以直接的断言验证非法 UTF-8 等价性、返回后的来源切片所有权。新增九个基准子项，将最终握手的读取与 turn 内容改写分别计时。[测试和夹具](../../../internal/runtime/executor/helps/codex_device_fingerprint_carriers_test.go) |

HTTP 与 WS 的内置 body 改写仍在用户最终规则之前；独立安装头和 turn header 仍在管理员覆盖前改写。真实 WS Execute/stream 在最终用户规则、出站头覆盖后调用 `IdentityForHandshake`。模拟兼容比较只读最终的 body、header 并保留类型、位置及同一载体中各值的顺序。控制帧仍按其协议决定是否允许补字段。[HTTP 调用](../../../internal/runtime/executor/codex_executor_request.go) · [WS Execute](../../../internal/runtime/executor/codex_websockets_execute.go) · [WS stream](../../../internal/runtime/executor/codex_websockets_stream.go)

## 基线和功能核对

第四轮 B 由提交 `b1d1f46e04c7afce1951712fe5af9b6cb4f40d71` 以及本目录的基线补丁恢复，整棵 Go 树指纹为 `8e8c2462a0f5211c3add929ebe3774d2f7422253c48903a64b3f199eab633018`。两个 helpers 测试程序均由相同的 B 和测试夹具编译，C 仅覆盖表中两个生产文件。实际 Go 1.27.1、Apple M6、darwin/arm64、macOS 27.2.1。[冻结基线](baseline-go.patch.gz)

先在 B 的完整 getter 和握手比较入口采集样本。单次握手基准 CPU 累计 1.36 秒，`IdentityForHandshake` 栈占 0.77 秒，`Identity` 占 0.26 秒。累计分配采样总计约 1,532 MB，`Identity` 占 711 MB。另对小、中、大请求中的 Rewrite/Inject 分支采样，`ApplyDoc` 栈累计分配 2.59 GB，`ojson.(*Doc).Set` 栈累计 1.92 GB。采样栈可能重叠。表中使用独立的无 profile 计时。[原有 body 和真实 JWT 握手基准](../../../internal/runtime/executor/helps/codex_device_fingerprint_bench_test.go)

相同输入在 B 与最终 C 上各通过 15 个顶层测试和 33 个子例，失败与跳过均为零。160 组精确序列化覆盖 off、device、inject、SIWC、控制帧、自动策略已得出的 UUID 与含转义字符的直接 SDK 策略值。检查原始输入/最终歧义报错、完整 body 字节和按线上顺序输出的 header 字节。包括重复/转义目标键、重复未知键、超出 53 位的整数、非法 turn JSON、非对象或缺失 metadata。两版摘要均为 `75f66c96d4fcbb67e3a2f7a163d0eb3e77e8a3f2550c620fe0234c5092b9c5d3`。

另一组用 10 个最终 body 与 10 组最终头构造 100 个快照，对 10,000 个有方向的组合核对 `EffectiveID`、`Compatible`、`CompatibleHandshake`、新握手的 `AcceptsFirstFrame` 及兼容后的 `Merge`。合法值、数值/字符串区分、删除、不同载体冲突、大小写别名、多值顺序及重复键的结果摘要为 `195f425710b15248385dd78c786b756e7bed9b4ef4a2ad512d685a5ea9e72694`，两版相同。异常 UTF-8 用例另按当前模块 JSON 编码模式比较。

## 六对最终计时

每对相邻运行 B/C，两版交替先跑，`GOMAXPROCS=2`。以四类输入轮换顺序，各类每个子项分别采用固定 45,000、4,000、1,000、55,000 次。每版独立报告六次中位数，配对耗时变化先算同一对的 C/B 再取中位数。共 23 个子项，计时 10:35:29 至 10:35:39（UTC+8）。所有输入尺寸和原始六次结果见归档。带长历史的样本达 160,798–160,925 B；这一组较小的耗时差不能单独说明服务尾延迟。

| 输入 | B → C，ns/op | 配对变化 | B → C，B/op | B → C，allocs/op |
|---|---:|---:|---:|---:|
| 原有握手，实际选择的 JWT，body/头均有独立安装键 | 862.85 → 792.05 | −8.1% | 960 → 720 | 17 → 11 |
| 四个有效载体，opaque bearer | 1,155.5 → 972.05 | −17.0% | 1,312 → 800 | 28 → 14 |
| 同样四载体，最终仍是客户端的非 UUID 文本 | 1,002.6 → 787.75 | −20.5% | 576 → 325 | 24 → 10 |
| 最终管理员覆盖，额外的大小写头及重复安装键 | 1,318 → 1,174.5 | −10.7% | 1,520 → 1,128 | 34 → 22 |
| 同时缺少四个载体 | 250.5 → 249.0 | −1.2% | 0 → 0 | 0 → 0 |
| Turn 改写已有键 | 241.4 → 216.4 | −10.7% | 304 → 128 | 3 → 2 |
| Turn 缺键时补入 | 229.15 → 166.9 | −26.9% | 800 → 112 | 4 → 2 |
| 允许注入的 body 重建非法 turn | 161.0 → 96.89 | −40.1% | 770 → 80 | 5 → 2 |
| 三个来源 header 值，保留两个合法值 | 515.1 → 470.7 | −7.8% | 416 → 192 | 6 → 4 |
| 小 body 改写两个已存在载体，191 B | 1,012.5 → 974.3 | −3.2% | 2,000 → 1,824 | 14 → 13 |
| 小 body 缺 metadata 时注入，64 B | 413.75 → 413.70 | +0.4% | 912 → 912 | 7 → 7 |
| 大历史缺 metadata 时注入，160,798 B | 70,089 → 70,216.5 | +0.2% | 164,592 → 164,592 | 7 → 7 |

首版曾将“完全缺少 metadata”与“已有非对象 metadata”合并，预先创建最小对象再调用 `SetRaw`。小请求的首轮 6 对 C 全慢，配对差 +17.4%，分配从 912 B 增为 944 B。最终版在完全缺失时恢复 B 的单次嵌套 `Doc.Set`。归档保留首轮 276 行基准、被撤回的一处改动及六对最终数据。

## 重放

在仓库根目录执行。脚本从归档冻结 B、验证源码指纹，并通过只读 overlay 让两版共享同一夹具。加 `--checks-only` 只重建两个测试程序并运行完整功能对照。[原始证据](carriers-evidence.tar.gz)

```sh
repo_dir=$(git rev-parse --show-toplevel)
trial_dir=$(mktemp -d)
mkdir "$trial_dir/evidence"
tar -xzf "$repo_dir/docs/codex-device-audit/round4/carriers-evidence.tar.gz" -C "$trial_dir/evidence"
(cd "$trial_dir/evidence" && shasum -a 256 -c SHA256SUMS)
python3 "$trial_dir/evidence/replay.py" "$repo_dir" "$trial_dir/runs"
go tool pprof -top -cum "$trial_dir/evidence/carriers-ws-cpu.pprof"
go tool pprof -top -cum -sample_index=alloc_space "$trial_dir/evidence/carriers-ws-alloc.pprof"
```
