# 第五轮请求体的根 metadata 检查

普通 OAuth 的 HTTP 与 WS 会在客户端原始请求、内置改写接收的原始 body 和用户最终规则后的 body 上分别检查根对象能否有两个 `client_metadata`。冻结版 B 用 moego 迭代所有根字段。为了读取字段名，迭代器还会解码带转义的顶层字符串值。77,854 B 的测试请求有一段含引号和换行的 instructions，单道检查额外分配 81,920 B。基线完整 body 阶段的 CPU profile 共 2.37 秒，其中歧义检查栈 0.47 秒、外层 `ValidateInput` 栈 0.30 秒，二者可以重叠。[基线 profile、原始计时及数据复算](carriers-evidence.tar.gz)

| 变更及入口 | 可观测结果 |
|---|---|
| `codex_device_fingerprint.go` 的 `codexDeviceCheckRoot`。HTTP `cacheHelperDoc`、WS 同步/流式、控制帧均通过现有的 `ValidateInput` 或 `ApplyDoc` 进入 | 每个匹配的根键必须含一个字面 `_`，或用 Unicode 表示该下划线。只有全文字面下划线少于两个，且不含连续字节 `005`，才能直接排除重复。数字、正文及嵌套字段中的 `005` 都会保守地保留原遍历。大于 128 B 的输入先检查末尾 128 B，当那里已有两处下划线时直接结构遍历，可以省掉为寻找尾部 metadata 向前扫描整段历史的成本。实际判重继续由 moego 按根键、转义和顺序完成。[实现](../../../internal/runtime/executor/helps/codex_device_fingerprint.go) · [HTTP 三阶段](../../../internal/runtime/executor/codex_executor_request.go) · [WS 同步](../../../internal/runtime/executor/codex_websockets_execute.go) · [WS 流式](../../../internal/runtime/executor/codex_websockets_stream.go) |
| 新增的 `codex_device_fingerprint_root_test.go` | 覆盖完整名字只出现在值中、嵌套重名、两个转义根键、大小写两种 Unicode 下划线、截断和非法 key。另验证先前 built-in 已改写主 Doc 时，仍按该阶段应检查的原始内容返回错误，并保留已有编辑。新基准分开测可能有歧义和可直接排除的长 instructions。[永久回归与基准](../../../internal/runtime/executor/helps/codex_device_fingerprint_root_test.go) |

B 为上一轮最终 Go 树。专题候选由同一 B 仅覆盖上表一个生产文件构建，普通两边均使用同一夹具。Go 1.27.1、darwin/arm64、macOS 27.2.1、Apple M6，计时设置 GOMAXPROCS=2。记录中按每对相邻运行 B/C，逐对交替谁先运行。表中每版取六次中位数，配对耗时变化先计算同对 C/B 再取中位数。完整的 18 个 helper、8 个网络场景均有六对数据。[基线补丁](baseline-go.patch.gz) · [夹具、构建及每个样本](carriers-evidence.tar.gz)

## 请求体的独立计量

完整 body 阶段包含输入检测、内置 body 处理、最终序列化及最终检测。单道检查只计 `ValidateInput`。长历史输入有 1,024 条消息。中历史为含嵌套转义文本的 128 个工具结果。[原有完整 body 夹具](../../../internal/runtime/executor/helps/codex_device_fingerprint_bench_test.go)

| 输入、计量范围 | B → C ns/op | 配对耗时 | B → C B/op | B → C allocs/op |
|---|---:|---:|---:|---:|
| 64 B，小 body 缺 metadata，不注入 | 182.55 → 101.30 | −45.0% | 240 → 240 | 2 → 2 |
| 64 B，小 body 注入 | 405.40 → 321.30 | −20.8% | 912 → 912 | 7 → 7 |
| 257 B，小 body 的设备值已正确 | 577.35 → 595.65 | +3.4% | 720 → 720 | 4 → 4 |
| 8,393 B，大 metadata 的两个载体需改写 | 3,010 → 3,002.5 | −0.2% | 20,304 → 20,304 | 13 → 13 |
| 12,445 B，中历史改写 | 7,465.5 → 7,480.5 | +0.3% | 15,104 → 15,104 | 13 → 13 |
| 160,798 B，大历史缺 metadata，不注入 | 38,298 → 22,527.5 | −41.2% | 164,016 → 164,016 | 2 → 2 |
| 160,798 B，大历史注入 | 68,338.5 → 50,736.5 | −25.9% | 164,592 → 164,592 | 7 → 7 |
| 160,925 B，大历史已有载体需改写 | 68,731.5 → 69,521.5 | +0.4% | 165,376 → 165,376 | 13 → 13 |
| 77,854 B，顶层 instructions，单道检查 | 75,606 → 1,329 | −98.2% | 81,920 → 0 | 1 → 0 |
| 77,891 B，instructions 中也提到字段名，且根上有该字段，单道检查 | 75,243.5 → 76,266 | +1.5% | 81,920 → 81,920 | 1 → 1 |
| 77,903 B，存在转义根键重复，单道检查 | 75,045 → 75,372 | +0.5% | 81,944 → 81,944 | 2 → 2 |

首版对全文搜索完整键名和 `\u`，四对测试中 12 KiB 工具历史的无 metadata 场景慢 783.9%。换较短的多字符锚点仍慢 663.7%。改用下划线后，最初的从头查找仍使大历史正常改写慢 6.2%、8 KiB metadata 慢 8.8%，因此加上固定长度的尾部排除。归档包含这些试验原文和各版源码。另有一次开发期从 macOS 的符号链接路径进入基线，Go 忽略物理路径上的 overlay，候选没有匹配到新增基准。该次整体排除，正式运行逐组校验匹配项和迭代数。[开发记录及最终样本](carriers-evidence.tar.gz)

## 普通 OAuth 的实际 HTTP 与 WS 出站

同一合成本地 OAuth、`gpt-5.4`、回环接收端和 77 KiB 的转义 instructions，通过 `CodexAutoExecutor.Execute` 分别走普通 HTTP Responses 或保留的 WS。每次网络计时含真实 executor 构造出站报文、协议收发及同进程接收端处理，每个样本有 32 笔计量请求。最小输入带 model、instructions、input。常见字段组另有 `prompt_cache_key`、`client_metadata` 的独立安装字段、嵌套安装 ID 与 turn ID。两版逐例捕获完整入站/出站 body 的 SHA。8 个测试的完整 body、模型、instructions、缓存键及安装值均一致。off 保留客户端安装值，device 改成已钉住的测试 UUID。

额外的非计时观察在两条真实协议路径得到了完全相同的三阶段下划线数。最小输入为 **0 → 3 → 5**，只有第一道节省对 instructions 的解码。常见字段组为 **5 → 8 → 10**，三道均继续遍历。上述输入三阶段均无 `005`。off 没有调用根结构检查。相同 8 例不带插桩的候选用于下表。[原始出站 SHA、阶段观察、回环夹具与命令](carriers-evidence.tar.gz)

| 真实往返 | 每版中位毫秒 B → C | 配对耗时 | 每次分配字节 B → C，四舍五入 | allocs/op B → C |
|---|---:|---:|---:|---:|
| HTTP / off / 最小 | 4.419 → 4.591 | +5.4% | 759,060 → 759,186 | 306.5 → 306.5 |
| HTTP / device / 最小 | 4.146 → 4.350 | +4.5% | 1,004,978 → 922,911 | 311 → 310 |
| HTTP / off / 常见字段 | 4.407 → 4.279 | +3.8% | 923,201 → 924,608 | 313.5 → 314 |
| HTTP / device / 常见字段 | 4.413 → 5.023 | +6.8% | 1,174,379 → 1,172,288 | 331 → 331 |
| WS / off / 最小 | 4.121 → 4.243 | +1.0% | 935,540 → 935,569 | 201.5 → 202 |
| WS / device / 最小 | 4.258 → 4.389 | −0.1% | 1,181,501 → 1,099,567 | 207 → 205 |
| WS / off / 常见字段 | 4.459 → 4.182 | −0.1% | 1,101,379 → 1,101,367 | 210 → 210 |
| WS / device / 常见字段 | 5.285 → 5.123 | +0.5% | 1,349,084 → 1,349,087 | 233 → 233 |

最小 device 真实往返分别少约 80 KiB，符合原始输入省去一次解码。常见字段组仍承担原成本。端到端耗时随运行顺序和回环时序变化，其中 HTTP/device 常见字段组配对上升 6.8%，off 对照配对上升 3.8%。本项优化的确定收益限于能排除歧义的检查及相应分配。测试的固定响应 ID 只用于测单次往返，完整 parent/call 引用由服务的多轮验收覆盖。[真实协议多轮方法](../round4/service.md)

## 兼容与重放

两版在 helpers 和真实 executor 上各通过 13 个顶层、184 个子项。HTTP 同步、流式及 Manager 的重复键拒绝保留请求级 400，并确认没有上游请求或其他账号重试。WS/HTTP 继续检查最终字段、已删除字段、规则优先级、非对象和转义。独立生成的 3,380 个原始根对象按 off、device、inject、SIWC、control 及已准备/未准备两种主 Doc 共做 33,800 次观测，两版的入站/内置/最终错误和序列化字节摘要同为 `1d614512030c382ff750ad2af39a875e9bdfe74b0031d0c4bd2395ee9b160da0`。此前的 160 组载体序列化、100 个握手快照的 10,000 个有向比较也进入本次定向运行。专题另在候选运行这两个包的 race，5 个顶层和 27 个子项通过，无跳过或竞争报告。[定向 Go JSON 与完整差分夹具](carriers-evidence.tar.gz)

归档中的 43 份校验和、离线汇总均已复算。另从该归档在新目录完整还原 B，重新编译并运行两版的定向测试，八个真实出站结果和 33,800 组差分摘要均与原记录一致。

在最终工作树根目录执行。只比较已归档数据无需 Go 编译。源码重放默认重建冻结 B 并运行 B/C 的定向差分、实际 HTTP/WS 和非计时阶段观察。使用 `--bench` 另运行全部六对计时。临时 B 与输入凭证都在新建试验目录中，测试只连本机回环。

```sh
repo=$(pwd -P)
trial=$(mktemp -d)
mkdir "$trial/evidence"
tar -xzf "$repo/docs/codex-device-audit/round5/carriers-evidence.tar.gz" -C "$trial/evidence"
(cd "$trial/evidence" && shasum -a 256 -c SHA256SUMS)
python3 -B "$trial/evidence/carrier-summarize.py" "$trial/evidence" | cmp - "$trial/evidence/carrier-metrics.json"
python3 -B "$trial/evidence/carrier-replay.py" "$repo" "$trial/replay" --bench
go tool pprof -top -cum "$trial/evidence/carrier-B-cpu.pprof"
```
