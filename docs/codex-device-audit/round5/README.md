# Codex device 第五轮本地验收

基线 B 是第四轮已交付的代码，包含当时工作树中尚未提交的修复。其 2,499 个 Go 源码与模块文件的 SHA-256 为 `195cf6d10b8e6472b652cc1bb874915e9ef88120a6b29135fb2d48303fa7c05b`。最终候选 C 的 2,503 个文件为 `356a5d528d54ef68ac118d48b1aebc683b505d288b08d27ab5ccf2756f83d8cc`。相对第四轮改动 **12 个生产 Go 文件、6 个 Go 测试文件**，另外扩展了隔离服务的压测探针。8.1.4 提供历史来源，sub2api 0.2.26 提供同账号切换 off/device 时的协议对照。[逐文件 B/C 指纹](sources.json) · [基线补丁](baseline-go.patch.gz) · [B 到 C 的生产及测试补丁](candidate-go.patch.gz) · [前四轮逐条证据与源码地图](../round4/coverage.md)

## 实际请求中修复了什么

| 触发条件 | 候选的行为与验证 |
|---|---|
| 两个嵌入式 Manager 使用相同凭证 ID、首轮注册 epoch、安装 UUID 和显式会话 ID | 连接保留签发注册的 Manager。第二个 Manager 携带第一个签发的 parent 续接时，服务要求回放。有完整上下文时第二个 Manager 建立自己的连接。删除第一个 Manager 的凭证也不会中断第二个正在等待 101 的具名或匿名拨号。一个 Manager 更换 executor 后仍能沿用自己的物理连接。[连接归属与真实握手](transport.md) |
| 物理 WS 与当前调用方提供不同的注册检查器 | 写入前核对两个实时注册，识别为同一个 Manager 和同一份注册时只查一次。受影响的出口包括 create、append、steer、interrupt 和本地 HTTP 摘要。相同的 18 个叶用例，B 有 12 个失败，C 全部通过。[逐帧观测与 SDK 入口](transport.md) |
| 文件删除和同名成员重新注册交错，或文件名仅差前导空格 | watcher、Service 和 Manager 在实际文件与注册的边界处理删除。文件保存期间迟到的删除不能撤销新成员，删除一个成员后，保留成员要能继续发出真实请求。生产改动及基线失败的原始观测见专题。[文件、注册与调度](lifecycle.md) |
| WS 同步或流式准备一次请求 | 直接传递选中的路由与设备策略给头构造函数，去掉一次写 context 再读回的过程。每种模式每版 6 次、每次 4,000 个请求，均减少 112 B 和 2 次分配。四个实际出站用例从故意带过时设备信息的 context 执行，最终头和 body 均由本次选择决定。[基准与回环测试](headers.md) |
| 大请求的根 JSON 上不可能存在两个 `client_metadata` | 可证明无重复时跳过结构遍历，其他输入保留原校验。160,798 B 的缺 metadata 历史在完整 body 处理阶段从 38.30 降至 22.53 µs，开启注入从 68.34 降至 50.74 µs。已有载体的大历史改写为 +0.4%。带常见缓存键及 metadata 的 OAuth 请求三道都要遍历。六对时间、分配、33,800 组改写与错误摘要及 8 个真实 HTTP/WS 出站结果可复算。[输入、适用范围与基准](carriers.md) |

## 验收范围

- 配置 → 选中凭证与实际 OAuth/SIWC 路由 → 单次策略快照 → 内置处理 → 用户最终规则 → 实际握手、写帧或 HTTP 发送。完整身份沿用 v2 确定性派生。模式和显式 ID 与账号、成员、计划各有自己的优先级。配置优先级、缓存淘汰和持久化字段的既有回归纳入本轮工程检查。[源码地图和字段优先级](../README.md) · [配置热重载与最终规则](../round4/coverage.md)
- 同一隔离 CPA 公开 URL、测试 key、凭证、模型和输入分别运行 off、device 和 inject。单凭证数据含 HTTP、SSE、compact、WS、用户覆盖与重启。多账号会话检查由本实例签发的 parent/call、连接和事件。四个安装载体的逐字段开关差异、修改前后比较及参考项目取舍见服务报告。[服务捕获与重放](service.md) · [sub2api 对照](../reference/README.md)
- WS 吞吐和 p50/p95/p99 按实际双轮工具交换测量。每个进程四条长连接，完成预热后计量 8,192 个双轮交换。三种模式各六对。记录各连接每笔请求的起点及耗时、容器 CPU 配额与压力、CPA 的 RSS、goroutine 和关连接后的堆。[本轮服务负载](tail.md) · [用同一长负载复核第四轮尾延迟](historical.md)
- 本地使用合成凭证、独立配置和镜像内回环 TLS 接收端。真实上游接受情况待有效凭证验证。远端 Home 发布者的同版本字段与显式清空语义待其运行环境核对。SDK 显式按 session ID 控制连接、全局模型目录按 client ID 发布的范围仍需由嵌入方考虑。同一条超长活跃连接的通用终态 response ID 集合随响应数增长，关会话可以释放。设备身份缓存为每个 resolver 512 项和固定 8 KiB 淘汰顺序位表。[凭证与 Home 契约](../lifecycle/README.md) · [连接边界](transport.md) · [缓存边界](../round3/resolver.md)

## 端到端性能

WS 六对长测全部完成，每版 147,456 次双轮工具往返，零失败、零额外握手，关闭每组会话后四条物理连接全部释放。配对 p99 差值的中位数，off 为 −0.036 ms，device 为 +0.185 ms，device + inject 为 +0.578 ms。开启注入的六对中五对上升。另做 2,304 笔 HTTP 短负载，注入组六对 p95 和 p99 均下降。每模式每次 64 笔，单次 p99 等于该组最大值。进程 profile 确认去掉了 WS 策略装箱的分配，现有数据仍无法把整链路的尾延迟升高归因到某个函数。后续性能复核的具体目标是在注入模式复现的慢窗同步采集调用方、CPA 和接收端的等待时间，保留父响应、工具调用和连接归属断言。[WS 延迟、吞吐与资源](tail.md) · [独立 HTTP 六对短负载](http.md)

## 工程检查

最终累计候选的全仓测试为 11,576 个顶层和 20,079 个子项通过。16 个顶层跳过，28 包无测试文件，另有 `internal/translator` 没有匹配用例。device 选择器在 10 包内实际通过 211 个顶层和 1,353 个子项。五个最终规则与会话边界用例通过。11 包定向 race 通过 250 个顶层、1,435 个子项。另跑 `internal/auth` 的 9 项 race。30 秒 payload fuzz 执行 445,584 次。相关包 vet、原生服务构建、18 个变更 Go 源文件与服务探针的 gofmt、差异空白检查均通过。首次候选在全仓、专项和 race 都复现文件删除后 `auth_not_found`，原始失败与修复后的结果独立保留。[最终检查及跳过清单](checks.json) · [中间候选失败的原始日志和树指纹](initial-checks-evidence.tar.gz)

按冻结补丁独立还原 C 后重算了整树摘要。用 Go 1.27.1、linux/arm64、`-trimpath -buildvcs=false` 构建的服务 SHA-256 为 `d38c5eabb072d34b3ee2c0f6a92e493f52045fa7eb8637c1d835315f22944b7d`，与最终工作树运行多账号回放的服务逐字节一致。[B/C 文件与摘要](sources.json) · [服务的构建与输入](service.md) · [探针、比较器及运行器指纹](probes.sha256) · [本轮交付文件的 SHA-256](SHA256SUMS)

## 重建与回退

从仓库根目录执行，保留当前候选和独立的 B 副本。两版容器内的 CPA 服务均使用两核、768 MiB 和 `--network none`。每次试验生成合成文件、临时证书及测试 API key，并沿公开 API 查询。试验退出后容器自动移除。[容器运行器](../service/run.sh) · [服务配置与凭证生成](../service/README.md)

```sh
set -eu
trial=$(mktemp -d)
suite=docs/codex-device-audit/round5
mkdir "$trial/B"
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial/B"
gzip -dc "$suite/baseline-go.patch.gz" | (cd "$trial/B" && git apply -)
cp -R "$trial/B" "$trial/C"
gzip -dc "$suite/candidate-go.patch.gz" | (cd "$trial/C" && git apply -)
export CPA_AUDIT_IMAGE=sha256:44a6f7553c8c781e866bff55925265f24b20949ef5bfc318aa3280c90ee499d5
sh docs/codex-device-audit/commercial/verify.sh "$trial/checks"
python3 -B docs/codex-device-audit/round3/checks.py "$trial/checks"
python3 -B "$suite/tail.py" "$trial/tail" --baseline "$trial/B" --candidate "$trial/C"
```

启用时将 `oauth.providers.codex.device-fingerprint-mode` 设为 `device`，按是否需要补缺项设置 `device-fingerprint-inject-missing`。关闭时设为 `off`，并检查各凭证是否仍显式启用 `codex_device_fingerprint`。新的连接使用新配置，活跃 duplex 保留其握手时冻结的策略。要立即切换现有会话，需关闭后重新连接。程序级回退可从上方的 B 重建服务，同时也恢复已记录的旧行为。[配置示例](../../../config.example.yaml) · [覆盖和热重载语义](../README.md#开启和回退)
