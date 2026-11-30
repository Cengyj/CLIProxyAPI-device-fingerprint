# 请求体和身份解析

本轮基线为 03:55 的工作区快照。提交 `b1d1f46e04c7afce1951712fe5af9b6cb4f40d71` 加上上级目录的 `baseline-production.patch.gz` 恢复九个有差异的生产文件，逐份核对与快照字节一致。两版使用同一份基准和回归测试。`sources.txt` 记录编译源码的 SHA-256。

## 定位与改动

HTTP `cacheHelperDoc`、WS Execute/stream 和 duplex 的控制帧依次检查原始输入、执行内置 `ApplyDoc`、执行适用的用户规则，并检查最终数据。长历史基线 CPU profile 包含无 metadata 与需要改写两种情况。基准调用栈累计 970 ms，其中顶层重复键遍历累计 440 ms，完整 JSON 语法校验累计 280 ms。各累计栈可能重叠。

`codex_device_fingerprint.go` 的 `ApplyDoc` 现在先读取当前 Doc 上的 metadata。如果该次请求禁止注入，并且当前字段缺失或不是对象，仍按原始对象检查歧义，仅在发现重复外层键时验证完整语法以决定是否返回 400。需要改写、注入或处理已有对象的分支继续校验原始完整 JSON。前序内置处理可以在 Doc 上加入或移除目标，用户最终规则后的只读检查继续独立执行。本轮保留了 moego 原有的结构遍历和键解码。

曾试过依据字面 `client_metadata` 和 Unicode 转义预筛重复键。小型带目标请求变慢，首轮 Go overlay 还因 macOS 的 `/tmp` 符号链接漏掉三个中等基线样本。第二种预筛改用单字节搜索，160,925 B 尾部目标的改写中位值仍高 8.4%。交付版本移除了两种预筛。`run.py` 对源码目录先取真实路径，再逐一核对两个二进制实际运行的全部子基准。

身份解析的基线 profile 同时测单账号完整 JWT 与并发 64 个预热账号。Resolve 栈累计 2.61 s，JWT subject 解析累计 0.95 s，account subject 构造累计 0.54 s。并发子例运行 3,708,704 次，这组 profile 的 `remember` mutex 采样估算累计等待 247.5 ms。这里的等待时间是所有 goroutine 的采样总和。继续按实际所选凭证分别比较 bearer 与可选 ID token，保留既有 LRU 顺序保护。构造阶段的位表延迟分配另见上级记录。

## 五对 A/B

Go 1.27.1、darwin/arm64、macOS 27.2.1、Apple M6、12 个逻辑 CPU、16 GiB 内存，`GOMAXPROCS=4`。每个子例测 200 ms，每版五次，按对交替先后。每次迭代包含原始检查、内置处理、最终序列化及检查。中等历史含 128 条带中文和嵌套转义 JSON 的工具结果，大历史含 1,024 条消息。五对的分配数和分配字节一致。

| Body 子例 | 输入 B | 基线 ns/op 中位数 | 候选 ns/op 中位数 | 逐对耗时变化中位数 | B/op | allocs/op |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Off | 191 | 46.69 | 43.59 | −0.9% | 368 | 2 |
| NoMetadata | 64 | 220.9 | 186.9 | −14.6% | 240 | 2 |
| AlreadyCorrect | 257 | 652.5 | 634.8 | +1.0% | 720 | 4 |
| Rewrite | 191 | 1,001 | 1,148 | +15.8% | 2,000 | 14 |
| Inject | 64 | 412.1 | 467.3 | +6.5% | 912 | 7 |
| LargeMetadata | 8,393 | 3,201 | 3,349 | +2.2% | 20,480 | 14 |
| MediumHistoryNoMetadata | 12,318 | 6,457 | 3,188 | −49.4% | 13,744 | 2 |
| MediumHistoryRewrite | 12,445 | 8,017 | 7,860 | −2.0% | 15,280 | 14 |
| MediumHistoryEscapedKey | 12,450 | 8,162 | 7,965 | −2.9% | 15,352 | 17 |
| LargeHistoryOff | 160,925 | 6,412 | 6,386 | −0.6% | 164,016 | 2 |
| LargeHistoryNoMetadata | 160,798 | 62,087 | 44,299 | −33.6% | 164,016 | 2 |
| LargeHistoryRewrite | 160,925 | 79,712 | 86,368 | −2.2% | 165,552 | 14 |
| LargeHistoryInject | 160,798 | 71,562 | 84,691 | +17.4% | 164,592 | 7 |

逐对变化先计算每对的 `after/before − 1`，再取中位数。无 metadata 的中、大样本五对全部改善。小型改写和长历史注入出现较高延迟，长历史改写的逐对结果从 −12% 到 +22%。小型 off 的候选单次也出现 122.9 ns，其余四次 42.22–50.17 ns。数据支持省去空操作的完整语法检查，无法据此推断生产吞吐或所有改写路径的延迟收益。运行前的服务 CPU profile 于 04:12:40 结束，本组配对计时在 04:12:46 后开始。`before.txt`、`after.txt` 保留了全部样本。

## 有目标分支的独立复核

上表小型 Rewrite 和大历史 Inject 的逐对中位耗时分别高 15.8% 和 17.4%，因此单独检查这两类写入。对于合法的有目标请求，基线 B 在 `ApplyDoc` 中按完整语法校验、遍历原始根、读取当前 Doc 的顺序处理。候选 C 先读当前 Doc，再做完整语法校验和原始根遍历。两版各执行一次上述三项操作，两个外部 `ValidateInput` 再各遍历一次根。已有字段的 Rewrite 在 C 中多一次可内联的 `IsObject` 类型/首字节检查，随后安装字段、嵌套 turn 和最终序列化的写入次序相同。Inject 的短路条件跳过该类型判断，缺失字段的 `doc.Set` 仍执行一次。若原始对象畸形或有歧义，C 可能在早退前读取 Doc，遇到待处理编辑时该读取可触发 moego 回放。

从同一份 B 源码构建两个二进制，仅把 C 的 `ApplyDoc` 函数原文覆入其中一个。每个样本用新进程只运行当前子例两次，第一组预热，第二组计时。8 对 × 4 个子例均由相邻的 B/C 构成，每个子例各有 4 次 B 先和 4 次 C 先，并逐轮移动场景次序。两种小请求分别固定 200,000/400,000 次，大请求各 2,500 次。计时从 04:24:53 到 04:25:25，共 32.17 秒。`targeted.json.gz` 记录全部 64 个计时、64 个预热、顺序、每组起止时间和源码哈希。

| 子例 | B 中位 ns/op | C 中位 ns/op | 逐对变化中位数 | 逐对范围 | C 较慢的对数 |
| --- | ---: | ---: | ---: | ---: | ---: |
| Rewrite | 1,146.5 | 1,202.0 | +1.39% | −22.09% 到 +19.16% | 5/8 |
| Inject | 523.4 | 505.25 | −1.93% | −23.71% 到 +9.29% | 2/8 |
| LargeHistoryRewrite | 86,018 | 88,057.5 | +2.84% | −14.88% 到 +7.02% | 5/8 |
| LargeHistoryInject | 95,618.5 | 86,203 | −4.98% | −33.91% 到 +52.81% | 2/8 |

两版改写每次 14 个分配，注入每次 7 个。大历史改写有一个 B 样本和一个 C 样本各为 165,554 B/op，其余为 165,552 B/op。原五对中小改写和大注入较高的幅度在独立预热后未稳定复现，小改写在 B 先和 C 先时的逐对中位变化分别为 +11.48% 和 −5.67%。结合无 metadata 的改善，保留仅影响空操作完整语法检查的改动。有目标路径的服务效果见服务级测试。

## 字节与缓存回归

`codex_device_fingerprint_review_test.go` 补了转义/重复根键、畸形输入、嵌套文本误命中、先前内置处理新增目标和移除歧义根键。两版同一选择各通过 8 个顶层用例，包括 8,192 次淘汰、512 上限、迟到 credential version/generation、清空和并发访问。具体子例在 `before-checks.txt` 与 `after-checks.txt`。

`wire_test.go.in` 经 overlay 调用每版真实的 `ValidateInput`、`ApplyDoc` 和 `doc.Bytes()`。10 种输入 × off/device/inject/control/SIWC × 无待处理改动/添加/删除共 150 组，每组对照编辑、原始检查、内置处理、最终检查四项错误和完整序列化字节。合法/畸形、末尾普通/转义目标、大整数、嵌套转义、非对象、重复键均覆盖。另断言有目标的末尾样本确实收敛且保留输入历史原始字节。150 组完全一致。`wire.tsv.gz` 每行保留长度、SHA-256 和四项实际错误，解压后 SHA-256 为 `99de5200abf35bc7b3819ae035e4a685011509899c35a799a05206e9a7e033ae`。

## 重跑

在候选工作区根目录执行。命令仅改动临时目录。将输出路径换成需要保留证据的位置即可归档。

```bash
set -e
repo_dir="$(pwd -P)"
trial_dir="$(mktemp -d)"
mkdir "$trial_dir/baseline"
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -x -C "$trial_dir/baseline"
gzip -dc "$repo_dir/docs/codex-device-audit/commercial/baseline-production.patch.gz" | (cd "$trial_dir/baseline" && patch -s -p1)
python3 "$repo_dir/docs/codex-device-audit/commercial/core/run.py" "$trial_dir/baseline" "$repo_dir" "$trial_dir/results"
python3 -B "$repo_dir/docs/codex-device-audit/commercial/core/targeted.py" "$trial_dir/baseline" "$repo_dir" "$trial_dir/targeted.json.gz"
```

仅重放 150 组字节差分时加入 `--wire-only`。查看本轮基线的 CPU/争用 profile 可直接执行以下命令。

```bash
cd "$repo_dir/docs/codex-device-audit/commercial/core"
go tool pprof -top -cum -focus='BenchmarkCodexDeviceFingerprintBody.func1' before-body.pprof
go tool pprof -top -cum -focus='CodexDeviceResolver\).Resolve' before-resolve.pprof
go tool pprof -top -sample_index=delay before-resolve-mutex.pprof
```

重采 profile 使用相同的夹具。Resolver 同时采集 CPU 与抽样 mutex，采样和 A/B 计时分别运行。

```bash
pkg=internal/runtime/executor/helps
cp "$repo_dir/$pkg/codex_device_fingerprint_bench_test.go" "$trial_dir/baseline/$pkg/"
go -C "$trial_dir/baseline" test -mod=readonly -c -o "$trial_dir/before.test" "./$pkg"
GOMAXPROCS=4 "$trial_dir/before.test" -test.run='^$' -test.bench='^BenchmarkCodexDeviceFingerprintBody$/^(LargeHistoryNoMetadata|LargeHistoryRewrite)$' -test.benchtime=1400ms -test.cpuprofile="$trial_dir/body.pprof"
GOMAXPROCS=4 "$trial_dir/before.test" -test.run='^$' -test.bench='^BenchmarkCodexDeviceFingerprintResolve$/^(WarmJWT|Parallel64)$' -test.benchtime=1400ms -test.cpuprofile="$trial_dir/resolve.pprof" -test.mutexprofile="$trial_dir/resolve-mutex.pprof" -test.mutexprofilefraction=32
```
