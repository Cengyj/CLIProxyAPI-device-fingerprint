# 第五轮凭证注册、文件删除与执行会话清理

冻结基线 B 在凭证已经落盘、内存尚待发布的窗口中，会被更早的删除通知移除新成员。两个仅相差前导空格的 Codex 文件也会共用更新版本和调度删除记录。候选 C 按实际文件名和注册 epoch 处理这两条路径。实测 C 保留了新成员，普通成员仍可调度，回环 HTTP 的授权别名、账号和两个安装字段都与预期一致。[原始日志、六笔出站观测与复算程序](lifecycle-evidence.tar.gz)

## B/C 实际观测

| 入口与观测点 | B | C |
| --- | --- | --- |
| 新成员 B 已由真实 FileTokenStore 保存，SDK Register 尚持有同名凭证的修改锁。此时 Service 收到旧文件删除。分别从旧记录缺失、旧文件已删除、携带旧快照进入 | 三例磁盘都是 B，三例 Manager 都丢失 B | 三例均保留 B。用该 Manager 的快照经原生 Codex HTTP 流入口发送，接收端均见成员 B 的 `fd5de10e…` |
| 真实 fsnotify 启动扫描得到 `device-pair.json` 和 ` device-pair.json` 两个精确 ID，各有自己的 revision 1。Service 同批消费 | 本轮只注册了带空格的 B | 两条均注册，普通名 A 可通过真实 Manager 请求到达上游 |
| 分别注册两条记录，再从磁盘删除带空格文件。fsnotify 发出仅含原始带空格 ID 的 whole-file 删除 | 删除了普通名 A，已删除文件的成员 B 还在 | 仅删除 B。A 继续发出 `2d1c341a…`，HTTP body 与 turn header 一致 |
| 本 Manager 已无旧 Codex 注册，迟到通知携带显式旧快照。另一 SDK Manager 已发布同名模型 | 另一方失去该模型 | 模型仍可路由，另一方以成员 B 完成一次真实 Manager 请求 |
| 带空格的确切记录已缺失，迟到的文件删除没有 Auth 快照。无空格邻居分别属于本 Manager 的其他 provider、另一个 Manager 的 Codex | 第一例邻居和模型均被删，第二例邻居仍在但模型被注销 | 两例的邻居和模型都保留 |
| SDK Manager 移除注册，executor 直接暴露新能力、经透明 wrapper 暴露、旧 epoch wrapper 包住新 executor | 三例只带 ID 和 epoch，接收方均未得到签发的 Manager | 三例均得到实际 Manager、原始 ID 和 epoch。无版本记录仍走原先按 ID 关闭的路径 |

新注册用例通过 `testing/synctest` 和文件 Store 的通道让具体顺序可重复。完成 Manager 发布与模型登记后，夹具使用同一 Manager 的当前快照调用原生 HTTP executor。文件名和独立 Manager 的 HTTP 用例直接经过 Manager 路由。回环接收端核对合成授权别名、工作区、body 安装字段、turn header 安装字段和 `prompt_cache_key`。真实凭证、远端存储和外网上游均未参与这些实验。[文件事件与回环测试](../../../sdk/cliproxy/codex_device_fingerprint_delete_order_test.go) · [旧/新关闭接口测试](../../../sdk/cliproxy/auth/codex_device_fingerprint_remove_epoch_test.go)

## 修改位置与适用边界

- Service 在读文件前观察本次记录，在 Manager 的修改锁内复核精确 ID、注册 epoch 和携带快照的版本。文件读取仍在锁外。已确认的 Codex 事件用原始文件名登记版本，同一文件的 add、modify、delete 能相互匹配。带前导空格的匿名文件删除遇到已缺失记录时仍以该精确文件名清理。确实需要清理孤立模型时，沿用观察到的 registry epoch，防止稍后发布的模型被旧收尾注销。[Service 消费与删除](../../../sdk/cliproxy/service_auth.go)
- `Manager.RemoveExactIf` 为已经知道准确注册键的调用者提供同一把修改锁与谓词。既有 `Remove`、`RemoveIf`、`Modify` 及前端 pinned metadata 仍有原来的输入规范化语义。Service 只对实际相关事件选用精确键。Codex 状态在调度器的 upsert、重建、请求结果、模型集合查询及 Remove/Load 的删除记录中使用同一注册键，其他 provider 沿用已有规范化键。复现中的旧代码会将带空格记录的较高删除 epoch 写到普通名上，导致普通名仍在 Manager 中却无法被选中。[Manager 注册与移除](../../../sdk/cliproxy/auth/conductor_lifecycle.go) · [调度器索引](../../../sdk/cliproxy/auth/scheduler.go)
- 可选接口 `AuthExecutionSessionManagerCloser` 向支持该能力的 executor 传递签发 epoch 的 Manager。旧 wrapper 能提供 Unwrap 时也检查其内部 executor。其他旧接口仍按 epoch、凭证或执行会话的既有能力收尾。Service 的 Codex 补充清理也携带本 Manager。物理 socket 的跨 Manager 回放见本轮传输记录。[SDK 关闭接口](../../../sdk/cliproxy/auth/conductor.go) · [原生 WS 执行器与会话](../../../internal/runtime/executor/codex_websockets_session.go)
- `GlobalModelRegistry` 仍按 client ID 登记。同一进程中两个 Service 同时发布完全相同的 client/model ID，会使用共享目录键。本轮覆盖本 Manager 已无旧注册时的迟到显式删除，以及不同精确文件名的邻居。匿名、完全同名且在观察前就已存在的孤立目录项，单凭文件删除事件无法识别发布它的 Manager。[模型注册与 epoch](../../../internal/registry/model_registry.go)

## 检查与复现

| 验证 | 实际结果 |
| --- | --- |
| 相同 6 个顶层、16 个子例 | B 通过 1 个顶层、6 个子例，失败 5 个顶层、10 个子例。C 全部通过 |
| 4 个文件/注册顶层用例连续 6 次 | C 通过 24 个顶层、42 个子例 |
| `sdk/cliproxy` 和 `sdk/cliproxy/auth` 完整包 | C 通过 1,783 个顶层、2,212 个子例 |
| 两包定向 race，含既有文件删除、注册、调度、模型发布与 device 测试 | C 通过 35 个顶层、72 个子例，未报告数据竞争 |
| 静态检查 | 两包 vet、六个变更 Go 文件 gofmt、Git 差异空白检查通过 |

上述四组最终候选运行均无跳过。早期 C 的独立定向运行曾通过，而累计 device、race 和全仓三次均在普通名幸存后的下一笔请求出现 `auth_not_found`。调度器键修复后，定向重复和完整包复验均通过。另有三次夹具开发失败，两次从同步测试区域外触碰属于该区域的 Manager 通道，一次将真实 HTTP 和后台 worker 放进同步区域而超时。最终夹具只在同步区域内验证注册顺序。归档保留这些失败的分类、原始 SHA-256、相关日志和最终候选各测试的状态清单。[检查记录与所有命令](lifecycle-evidence.tar.gz)

在仓库根目录可先离线复核。

```sh
set -eu
suite="$PWD/docs/codex-device-audit/round5"
trial=$(mktemp -d)
mkdir "$trial/out" "$trial/B"
tar -xzf "$suite/lifecycle-evidence.tar.gz" -C "$trial/out"
(cd "$trial/out" && shasum -a 256 -c SHA256SUMS && python3 -B verify.py baseline.jsonl candidate.jsonl > replay.json && cmp observed.json replay.json)
```

重新执行时，从本轮冻结补丁还原 B，再用 overlay 加入与 C 相同的回归夹具。B 的预期退出码为 1，C 为 0。各次 fsnotify 事件到达次序可以不同，比较器核对身份归属、缺失/存在关系与实际出站值。[第五轮基线补丁](baseline-go.patch.gz)

```sh
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial/B"
gzip -dc "$suite/baseline-go.patch.gz" | (cd "$trial/B" && git apply -)
python3 -B - "$trial" <<'PY'
import json, sys
from pathlib import Path
t = Path(sys.argv[1]).resolve()
fixtures = t / "out" / "fixtures"
files = {str(t / "B" / p.relative_to(fixtures)): str(p) for p in fixtures.rglob("*.go")}
(t / "overlay.json").write_text(json.dumps({"Replace": files}))
PY
pick='^TestCodexDeviceFingerprint(WatcherDeleteDuringRegistration|WatcherExactFileIDs|MissingSnapshotKeepsNewManagerModels|MissingFileKeepsTrimmedNeighbor|RemovalManagerDispatch|RemovalCloserCompatibility)$'
b_rc=0
(cd "$trial/B" && go test -mod=readonly -json -count=1 -timeout=90s -overlay="$trial/overlay.json" ./sdk/cliproxy ./sdk/cliproxy/auth -run "$pick") > "$trial/B.jsonl" || b_rc=$?
test "$b_rc" -eq 1
go test -mod=readonly -json -count=1 -timeout=90s ./sdk/cliproxy ./sdk/cliproxy/auth -run "$pick" > "$trial/C.jsonl"
python3 -B "$trial/out/verify.py" "$trial/B.jsonl" "$trial/C.jsonl"
```
