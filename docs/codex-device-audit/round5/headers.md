# 将本次 WS 请求的策略直接交给头构造函数

同步 Execute 和流式准备都已经选好 OAuth/SIWC 路由，解析了这次凭证的设备策略。B 把这个值放入 context，头构造函数再查 context 并重新计算 SIWC 选路。实际 CPA 在 inject 模式下执行 8,448 次双轮工具往返（含预热）时，进程的累计分配 profile 将约 2 MiB、约 4.1 万个分配归到了这次 context 包装。这些是采样估值。精确的单次差异由下方基准测量。[同步请求](../../../internal/runtime/executor/codex_websockets_execute.go) · [流式与 duplex 准备](../../../internal/runtime/executor/codex_websockets_stream.go)

C 的 WS 头构造函数直接接收同一 attempt 的路由和设备策略。单元回归从故意带另一组设备 ID、SIWC 和注入设置的 context 发起请求，分别在 off/device 各走一次同步和流式。四次实际出站的 body、安装头及 turn 内字段都对应本次选择。HTTP 仍通过请求 context 将同一快照传到分离的发送和回退阶段。普通 WS 头、管理员覆盖及 SIWC 等既有测试通过测试侧适配函数继续运行。[最终头构造](../../../internal/runtime/executor/codex_websockets_request.go) · [测试适配](../../../internal/runtime/executor/codex_websockets_executor_test.go) · [基准与回环](../../../internal/runtime/executor/codex_device_fingerprint_attempt_headers_test.go)

| 同一次请求准备的中位数 | B → 仅改变头传参的候选，ns/op | B → 候选，B/op | B → 候选，allocs/op |
| --- | ---: | ---: | ---: |
| off | 11,239.5 → 11,192 | 12,475 → 12,363 | 106 → 104 |
| device | 13,123.5 → 13,023.5 | 13,305.5 → 13,193.5 | 120 → 118 |
| device + inject | 13,610 → 13,398 | 14,178 → 14,066 | 127 → 125 |

Go 1.27.1、Apple M6、darwin/arm64、GOMAXPROCS=2。每版 6 次，每个模式固定 4,000 次真实 `prepareCodexWebsocketStream`，B/C 交替先跑。每次沿用同一完整合成凭证与小型请求，计时覆盖翻译、内置改写、最终规则和实际握手候选构造。该表用基线上单独应用此处四个文件的差异来归因。每次少 112 B、两次分配，耗时变化较小。[原始结果、局部补丁、两版功能输出及基准驱动](headers-evidence.tar.gz)

### 独立重放

从仓库根目录按主报告还原 B 后运行。最初试验的 overlay 把 macOS 的 `/tmp` 别名当作包目录，Go 没有加载新增夹具。下列过程直接复制相同夹具，驱动也要求实际匹配一个基准、三个子项、四条 WS 出站回归所属的顶层测试。无匹配的运行未纳入表格。

```sh
suite=docs/codex-device-audit/round5
mkdir "$trial/headers"
tar -xzf "$suite/headers-evidence.tar.gz" -C "$trial/headers"
mkdir "$trial/header-B" "$trial/header-C"
cp -R "$trial/B/." "$trial/header-B/"
cp -R "$trial/B/." "$trial/header-C/"
(cd "$trial/header-C" && git apply "$trial/headers/header-only.patch")
f=internal/runtime/executor/codex_device_fingerprint_attempt_headers_test.go
for v in B C
do
  cp "$f" "$trial/header-$v/$f"
  (cd "$trial/header-$v" && go test -c -mod=readonly -o "$trial/headers/header-$v.test" ./internal/runtime/executor)
done
python3 -B "$trial/headers/header-check.py" "$trial/headers"
```
