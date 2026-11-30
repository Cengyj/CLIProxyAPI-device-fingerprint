# 设备身份解析、载体与握手实验

本轮主基线为当前仓库提交 `b1d1f46e04c7afce1951712fe5af9b6cb4f40d71`。下列 UUID、账号、成员与 bearer 都来自测试夹具。两个上游接收端仅绑定回环地址。

| 核心源码 SHA-256 | 基线 | 候选 |
| --- | --- | --- |
| `codex_device_fingerprint.go` | `3a34a501273ffedcb2b172db4bc0af5983a749bbab268645bce181f21112b839` | `fa7eef006fc53f382c64f2b80a1009f6c129184f56bc95aaeeb9a27289d6327b` |
| `codex_device_fingerprint_connection.go` | `b44c79e6da4c92ec98632803ce90edc4996b47cb01f21e6b84d282242eb456b4` | `9ade3ba8744450891362c2ced46d0f76241c9f136c946c9a2f313d2046e7d1ef` |
| `codex_device_fingerprint_bench_test.go` | `384f614529128d7b4a763867c814020086bc660247a495091b2dc77e85ffd384` | `384f614529128d7b4a763867c814020086bc660247a495091b2dc77e85ffd384` |

候选表中为配对测量时的源码。交付前仅订正了一处关于参考实现的注释，最终 resolver SHA-256 为 `dface9e9d8a8a671cd00b7da025c467b6026e33ec7b96e53afccc36fb325da6d`。基准夹具为同一文件，复制到基线，未改动其生产代码。

## 缺陷、出处与覆盖

| 变更文件 | 入口、原因和验证 |
| --- | --- |
| `internal/runtime/executor/helps/codex_device_fingerprint.go` | HTTP `cacheHelperDoc`、WS Execute/stream 请求准备 → `Resolve` → `remember`。旧实现从同一注册记录温缓存取出成员 A，即使当前 bearer 明确标识成员 B 或其他工作区。新实现允许该冲突否决旧 hint，选择与冷启动相同的公开 ID。其余公开 ID 仍使用 canonical Metadata、受支持 Attributes、ID token 和既有推导。完整材料避免调用整份 JWT claims 的 fallback 解码。相同文件中的 `ValidateInput` 和 `ApplyDoc` 使用现成的 `util.ParseGJSONBytesNoCopy`，返回前结束只读视图的使用。保留原始、内置处理和最终用户规则三个独立歧义检查点。|
| `internal/runtime/executor/helps/codex_device_fingerprint.go` 的 `Identity`、`Compatible` | 真实 WS 握手和业务帧的最终安装值比较。旧实现排序去重，使相反顺序的冲突值比较相等。按位置编码 JSON 数组，保留成员顺序和重复次数。HTTP 字段行遵循 Go `net/http` 的原始键名字典序和每个值切片的顺序。无冲突的正常续接及握手头缺失语义由原有测试覆盖。|
| `internal/runtime/executor/helps/codex_device_fingerprint_connection.go` | `IdentityForHandshake` 对最终 Authorization/账号头的值作摘要。旧比较将同名字段的不同 bearer 类型当成可独立排序的字段名，可能吞掉 JWT 与 opaque 值互换顺序的变化。现在排序只比较真正的 HTTP 字段名称，同名值使用稳定顺序。|
| `internal/runtime/executor/helps/codex_device_fingerprint_bearer_test.go` | 热/冷 resolver 的 6 种成员、工作区和不透明 bearer。旧版本 4 种显式冲突均恢复了过时 UUID。另 2 种分别确认相同成员、无法识别主体的兼容续期可恢复。每例还执行迟到旧版本及再次缺字段续期。|
| `internal/runtime/executor/codex_device_fingerprint_bearer_test.go` | 真实 Manager Register/Update → HTTP/WS Execute 或 Stream → 回环接收端。每种传输发送同一记录的 A、只有 bearer 明确标识 B 的稀疏版本、迟到 A、再次 B。断言上游实际 bearer、账号头、独立安装头及 body 安装值。|
| `internal/runtime/executor/codex_device_fingerprint_round3_ws_test.go` | 在原有真实 WS 生命周期矩阵增加三个最终规则输入，覆盖 body 安装字段、body turn 字符串和握手 turn 头。普通与流式各自确认同顺序复用，反序时增量和 required socket 都触发 replay、无帧送出，完整请求在下一条物理连接保留管理员原值。|
| `internal/runtime/executor/helps/codex_device_fingerprint_handshake_auth_test.go` | 对独立安装头、turn 头、混合 bearer 类型的多行 Authorization 建立顺序边界。两种字段拼写产生相同物理顺序时可复用，反序须重握手。|
| `internal/runtime/executor/helps/codex_device_fingerprint_bench_test.go` | 同一套 body、resolver 和真实候选握手身份比较微基准部署到当前工作树及上述基线。模拟 payload 和认证快照由测试直接生成。|

`baseline-bearer.txt` 包含冷/热身份不一致的 4 个负例。实际传输见 `baseline-wire.txt` 与 `candidate-wire.txt`。旧实现中，B 的 Authorization 已更换，body 和安装头仍为 A 的 `2d1c341a-5607-4894-ae5e-6cf59c2e7dde`。候选的两处均为该记录既有 fallback `1f7c8a7d-7eeb-467e-ab70-17efd065999f`。迟到 A 的请求仍使用其快照，随后的 B 请求保持 fallback。opaque bearer 或未提供可判定身份维度时，沿用既有的兼容缺字段恢复语义。

`baseline-order.txt` 中三种反序各有 Execute/Stream 两次失败。候选对应六个子例通过，见 `candidate-order.txt`。测试使用普通 key 和同一 key 的 Unicode 转义，观测真实重连后管理员指定的原始字符串。多行头的三种失败见 `baseline-header.txt`。单一私有 identity 序列化只在进程内物理连接上使用，不持久化。

## 测量方法

Go 1.27.1，darwin/arm64，macOS 27.2.1，Apple M6，12 个逻辑 CPU，16 GiB 内存。`GOMAXPROCS=4`。每个子基准每次至少测量 250ms。Body 包含读取及最终序列化，off 的基线也包含序列化成本。1024 条对话消息组成 160,798–160,925 字节的历史，独立大 metadata 样本为 8,393 字节。WarmJWT 使用一个持有完整 JWT 和显式成员的稳定快照。ColdChurn 连续轮转 1024 个记录，超过容量，每次访问都需重新加入缓存。Parallel64 使用 4 个并行 worker、64 个已预热的账号。Handshake 为同一组最终 body/headers 提取身份并与现有物理身份比较，真实建连与网络压力结果见同级 service、transport 目录。

`baseline.txt` 与 `candidate.txt` 是按版本分批的 `-count=5` 原始结果。候选采样期间另有 Docker 和测试负载，未修改的 off 小请求也发生大幅延迟波动。下表改用相邻 A/B 的五对样本，每对交换先后顺序，暂停同期服务压力测试并预编译两个测试二进制。原始数据为 `baseline-paired.txt` 与 `candidate-paired.txt`，延迟为每版五次的中位数，不代表生产 SLO。

| 样本 | ns/op 前 → 后 | B/op 前 → 后 | allocs/op 前 → 后 |
| --- | ---: | ---: | ---: |
| Body/Off | 44.63 → 44.74 | 368 → 368 | 2 → 2 |
| Body/NoMetadata | 254.3 → 215.9 | 432 → 240 | 5 → 2 |
| Body/AlreadyCorrect | 746.4 → 695.1 | 1,584 → 720 | 7 → 4 |
| Body/Rewrite | 1,076 → 1,043 | 2,672 → 2,000 | 17 → 14 |
| Body/Inject | 472.3 → 413.1 | 1,200 → 912 | 10 → 7 |
| Body/LargeMetadata | 5,080 → 3,176 | 48,896 → 20,480 | 17 → 14 |
| Body/LargeHistoryOff | 6,481 → 6,499 | 164,016 → 164,016 | 2 → 2 |
| Body/LargeHistoryNoMetadata | 83,195 → 66,570 | 655,536 → 164,016 | 5 → 2 |
| Body/LargeHistoryRewrite | 94,492 → 81,586 | 657,072 → 165,552 | 17 → 14 |
| Body/LargeHistoryInject | 87,718 → 78,381 | 656,112 → 164,592 | 10 → 7 |
| Resolve/Off | 51.19 → 53.97 | 0 → 0 | 0 → 0 |
| Resolve/WarmJWT | 1,620 → 1,160 | 2,211 → 1,450 | 20 → 12 |
| Resolve/ColdChurn | 1,887 → 1,479 | 2,554 → 1,756 | 30 → 22 |
| Resolve/Parallel64 | 672.9 → 483.5 | 2,228 → 1,452 | 20 → 12 |
| Handshake | 1,709 → 1,317 | 2,968 → 1,512 | 30 → 24 |

每个 executor 的最近身份最多 512 个，外加 65,536 位、8 KiB 的固定淘汰记录。其指向的动态字符串长度依赖输入。测试覆盖超过 8,192 次淘汰、迟到版本、显式清空和重复注册。达容量后更换已丢失的顺序记录会降级到冷启动或同版本已确认提示。完善身份后恢复。散列碰撞可能保守地关闭跨版本恢复。原始 JSON 报文和 bearer 均不进入缓存，不创建后台 goroutine 或持久文件。

## 本轮运行结果

本次最终定向 `CodexDeviceFingerprint` 选择在 helpers、executor 均通过。两包对应的普通 Go test JSON 记录有 368、867 条测试及子测试 PASS 事件，均无 skip。race 运行中分别有 368、881 条 PASS 事件（其选择范围包括额外 WS 回归），均无 skip。计数包含嵌套子例。30 秒 payload fuzz 完成 263,406 次执行，未发现失败。全库结果和服务验证见总报告。

第一次集成验证遇到同一提交工作中的 WS 测试缺少 import，随后 helpers 中 Home/SIWC 同成员续接返回 426。后者是新增注册检查对 epoch 0 的兼容回归。transport 修复并复验，最终统计取自其完成后的运行。修改前预期失败的 resolver、握手和 wire 用例保留在本目录。

## 重跑

在当前工作树运行以下命令。基线上的行为复现只复制本轮测试文件，生产实现使用固定提交。临时目录退出时清理。

```bash
set -e
root_dir="$(git rev-parse --show-toplevel)"
trial_dir="$(mktemp -d)"
trap 'rm -rf "$trial_dir"' EXIT
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial_dir"
for path in \
  internal/runtime/executor/helps/codex_device_fingerprint_bench_test.go \
  internal/runtime/executor/helps/codex_device_fingerprint_bearer_test.go \
  internal/runtime/executor/helps/codex_device_fingerprint_handshake_auth_test.go \
  internal/runtime/executor/codex_device_fingerprint_bearer_test.go \
  internal/runtime/executor/codex_device_fingerprint_round3_ws_test.go
do
  cp "$root_dir/$path" "$trial_dir/$path"
done
selector='^BenchmarkCodexDeviceFingerprint(Body|Resolve|Handshake)$'
for dir in "$trial_dir" "$root_dir"
do
  (cd "$dir" && go test -mod=readonly ./internal/runtime/executor/helps -list BenchmarkCodexDeviceFingerprint)
  (cd "$dir" && GOMAXPROCS=4 go test -mod=readonly ./internal/runtime/executor/helps -run '^$' -bench "$selector" -benchmem -benchtime=250ms -count=5)
done
go -C "$trial_dir" test -mod=readonly -c -o "$trial_dir/baseline.test" ./internal/runtime/executor/helps
go -C "$root_dir" test -mod=readonly -c -o "$trial_dir/candidate.test" ./internal/runtime/executor/helps
for variant in baseline candidate candidate baseline baseline candidate candidate baseline baseline candidate
do
  GOMAXPROCS=4 "$trial_dir/$variant.test" -test.run='^$' -test.bench="$selector" -test.benchmem -test.benchtime=250ms -test.count=1
done
go test -mod=readonly ./internal/runtime/executor/helps ./internal/runtime/executor -run 'CodexDeviceFingerprint' -count=1
```

基线的预期失败可以在复制测试文件后从 `"$trial_dir"` 运行下列命令，分别查看具体断言。

```bash
go test -mod=readonly ./internal/runtime/executor/helps -run 'TestCodexDeviceFingerprint(BearerConflictsWithSparseHints|HandshakeValueOrder)$' -count=1
go test -mod=readonly ./internal/runtime/executor -run '^TestCodexDeviceFingerprintSparseBearerWire$' -count=1
go test -mod=readonly ./internal/runtime/executor -run '^TestCodexDeviceFingerprintWebsocketFinalIdentityShapes$/.*-order$' -count=1
```
