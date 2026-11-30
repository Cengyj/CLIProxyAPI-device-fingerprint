# Active duplex 的凭证复核

WS append 和 steer 在发送前需要确认选中的凭证仍属于已经握手的主体。连接冻结了握手时的 mode 与注入策略。原来的 `CompatibleFrozenAuth` 为复用新请求的配置入口，复制整个 Auth 的值和 Attributes map，覆写其中的 mode，再临时造一份启用 device 的配置。该 map 经常还包含与身份无关的自定义头。

本轮把新请求的模式选择与启用后的身份解析拆开。新请求先按配置和凭证判断 mode，活动连接直接沿用自己的策略。两者调用同一身份解析函数。两条路径均检查 OAuth 凭证资格、实际 route、SIWC 分区、显式安装 ID 和身份声明。活动连接使用原始只读 Auth。缓存的注册 epoch、版本更新及迟到快照逻辑沿用 resolver 的同一实现。[策略入口](../../../internal/runtime/executor/helps/codex_device_fingerprint.go) · [冻结连接入口](../../../internal/runtime/executor/helps/codex_device_fingerprint_connection.go)

采用本轮基线与仅包含上述改动的二进制比较，因此表中不含本轮另一项私有身份摘要、LRU 和 JWT 优化的收益。Go 1.27.1、darwin/arm64、Apple M6、GOMAXPROCS=2。输入是合成 OAuth 凭证，已完成一次握手身份解析，随后凭证级 mode 改成 off。每次迭代确认旧连接仍能复核同一主体。三个场景各添加 0、8、64 个与设备无关的自定义属性，另有同一个显式 mode 字段。各五对，交替先后，每个样本 30,000 次顺序检查。

| 附加属性 | 中位 ns/op，基线 → 单独改动 | B/op | allocs/op |
|---|---:|---:|---:|
| 0 | 1,057 → 921 | 1,360 → 1,024 | 15 → 13 |
| 8 | 1,183 → 882 | 1,688 → 1,024 | 17 → 13 |
| 64 | 2,351 → 890 | 5,976 → 1,024 | 17 → 13 |

结果衡量进程内身份检查开销。真实出站及控制帧的取消、归属、写入顺序另有回环验证。独立契约用例包含 off 凭证覆盖不影响已建立连接、不能跨 API-key/provider/route/分区复用，检查前后调用方属性一致。原有静态配置、刷新、成员变化和 SIWC 续接用例在两版均适用。[基准与契约测试](../../../internal/runtime/executor/helps/codex_device_fingerprint_frozen_test.go) · [全部五对原文](frozen-bench.txt)

在 POSIX sh 或 Bash 中，从仓库根目录按主报告先创建 B，再执行以下命令。所有写入落在临时源码内。

```sh
suite=docs/codex-device-audit/round3
fixture=internal/runtime/executor/helps/codex_device_fingerprint_frozen_test.go
cp -R "$trial/B" "$trial/frozen"
gzip -dc "$suite/frozen-policy.patch.gz" | (cd "$trial/frozen" && git apply -)
for variant in B frozen
do
  cp "$fixture" "$trial/$variant/$fixture"
  (cd "$trial/$variant" && go test -mod=readonly -c -o "$trial/$variant.test" ./internal/runtime/executor/helps)
  "$trial/$variant.test" -test.list='^BenchmarkCodexDeviceFingerprintFrozenAuth$'
  "$trial/$variant.test" -test.run='^TestCodexDeviceFingerprintFrozen' -test.v
done
for order in 'B frozen' 'frozen B' 'B frozen' 'frozen B' 'B frozen'
do
  for variant in $order
  do
    GOMAXPROCS=2 "$trial/$variant.test" -test.run='^$' -test.bench='^BenchmarkCodexDeviceFingerprintFrozenAuth$' -test.benchmem -test.benchtime=30000x -test.count=1
  done
done
```
