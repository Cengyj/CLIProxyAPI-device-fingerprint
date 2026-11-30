# WS 写锁内的实时凭证检查

上轮 executor 的计时夹具没有安装公开服务的凭证检查回调。实际服务在开启 response steering 时为流安装该回调，interrupt 处理器也安装同一类回调。启用 device 后，真正写帧前需要再次核实凭证状态。[duplex 入口](../../../sdk/api/handlers/openai/openai_responses_websocket.go) · [interrupt 入口](../../../sdk/api/handlers/openai/openai_responses_websocket_input.go) · [写入入口](../../../internal/runtime/executor/codex_websockets_connection.go)

B 每次通过 Manager 的 GetByID 复制整份 Auth，仅使用 Disabled 和 Status 两项。未注册的凭证改查当前执行会话的 Home 快照，也会复制整份记录。深复制的内容包括 Attributes、嵌套 Metadata、ModelStates 以及配额状态，开销同时落在 Manager 读锁与设备帧的串行写锁内。

C 在 Manager 现有读锁下直接读两个状态字段，先查精确注册 ID，再按原规则查当前会话的 Home 记录，一次查找决策完成后只返回布尔值。两个回调使用同一方法。传输选择等需要完整凭证的调用仍可取独立快照。[Manager 实现](../../../sdk/cliproxy/auth/conductor_selection.go) · [Home 命名空间和注册优先级回归](../../../sdk/cliproxy/auth/home_websocket_reuse_test.go)

| 额外属性、元数据和模型状态，各自的数量 | B → C，ns/op | B → C，B/op | B → C，allocs/op |
|---|---:|---:|---:|
| 0 | 374.85 → 9.11 | 2,256 → 0 | 6 → 0 |
| 8 | 1,879 → 9.05 | 8,816 → 0 | 51 → 0 |
| 64 | 12,555 → 9.11 | 60,552 → 0 | 333 → 0 |

夹具从实际的 interrupt handler 取得传给 executor 的 context，以同一公共入口调用已安装的实时检查。每次都使用同一注册凭证，框架、mock sender、Manager 注册和样本构造位于计量区外。Go 1.27.1、darwin/arm64、Apple M6，GOMAXPROCS=2，每份样本 20,000 次，B/C 先后交替六对。C 由冻结 B 仅覆盖这三个生产文件构建。数字为各版中位数，衡量单次回调。带真实网络及工具往返的服务量测见主报告。[计时原文](auth-check-bench.txt) · [夹具](../../../sdk/api/handlers/openai/openai_responses_websocket_auth_check_test.go)

专项 race 实跑了五个顶层测试，覆盖精确 ID、启用和禁用两种标记、更新后恢复、同 ID 的普通记录和 Home 会话、已结束 interrupt 后再 create、in-flight interrupt 及 Home 专属凭证。完整记录列在主报告。以下按主报告先还原 B，使用同一套夹具重建单项候选。

```sh
repo=$(pwd)
fixture=sdk/api/handlers/openai/openai_responses_websocket_auth_check_test.go
cp -R "$trial/B" "$trial/check-status"
cp "$fixture" "$trial/B/$fixture"
cp "$fixture" "$trial/check-status/$fixture"
for f in sdk/cliproxy/auth/conductor_selection.go sdk/api/handlers/openai/openai_responses_websocket.go sdk/api/handlers/openai/openai_responses_websocket_input.go
do
  cp "$repo/$f" "$trial/check-status/$f"
done
for tree in B check-status
do
  (cd "$trial/$tree" && go test -c -mod=readonly -o "$trial/$tree.test" ./sdk/api/handlers/openai)
  "$trial/$tree.test" -test.list 'CodexDeviceFingerprintWebsocketLiveAuthCheck'
done
for order in 'B check-status' 'check-status B' 'B check-status' 'check-status B' 'B check-status' 'check-status B'
do
  for tree in $order
  do
    GOMAXPROCS=2 "$trial/$tree.test" -test.run '^$' -test.bench '^BenchmarkCodexDeviceFingerprintWebsocketLiveAuthCheck$' -test.benchtime=20000x -test.benchmem
  done
done
```
