# 热重载时的成员快照与同 ID 重注册

本轮冻结版 B 在两个确定的并发顺序中出现了出站变化。其一，同一已发布配置被注册了两次，第二次丢失刚建立的成员提示，使下一笔 HTTP 请求改用工作区账号的设备 ID。其二，旧注册的删除收尾误关了同 ID 新注册的 WebSocket；走 Service 的路径时还注销了新成员的模型，下一笔请求在 Manager 中返回 `auth_not_found`。两项均已通过真实回环的 HTTP/SSE 或 WS 复现。[原始 go test 观测与离线复算](reload-evidence.tar.gz)

### 同一配置在凭证事件与配置事件交错时的重复绑定

`Watcher.ReloadConfigIfChanged → Service.commitConfigUpdate` 先发布新的不可变配置，随后更新服务客户端、注册 executor。用现有的客户端更新回调暂缓注册，同时从磁盘合成同一记录的新成员，经过异步 Service 消费、Manager 凭证选择和原生 HTTP executor 发送请求。B 与候选 C 都实际采用了新配置。随后只删除该成员的 plan，最后放行这一次配置重载。请求均使用普通 OAuth 分区和同一会话、模型、输入、请求头。[回环夹具](../../../sdk/cliproxy/codex_device_fingerprint_reload_concurrent_test.go)

| 上游观测点 | 凭证 | B 的安装值 | C 的安装值 |
|---|---|---|---|
| 切换前，全局 off | 成员 A | `client-device` | `client-device` |
| 新配置 device，成员 B 已发布 | 成员 B | `fd5de10e…` | `fd5de10e…` |
| 稀疏更新移除 B 的 plan，其余身份保留 | 成员 B | `fd5de10e…` | `fd5de10e…` |
| 同一次配置重载完成，凭证和请求均未再变 | 成员 B | `c2a63432…`（工作区账号） | `fd5de10e…`（成员 B） |

安装值同时取自上游 body 和 `X-Codex-Turn-Metadata`。账号头、实际授权别名及 `prompt_cache_key` 在这一对前后观测中完全相同。基线的 executor revision 从 2 再升到 3，这次重新构造清空了成员计划提示。候选检查当前配置指针、Service 所有的 Codex executor 及 Manager 发布 revision，同一配置的第二次发布被省去。新的配置指针仍然创建新的 resolver。如果嵌入者在间隙替换了 executor，Service 仍按原有重载契约重新绑定；额外对照使用一个不公开内部 executor 的 wrapper。修改不延长提示的缓存期限。[配置提交](../../../sdk/cliproxy/service_config.go) · [注册与归属核对](../../../sdk/cliproxy/service_executors.go) · [配置注册参数](../../../sdk/cliproxy/service_plugins.go)

### 旧删除收尾与新 WebSocket

先在 epoch 1 的成员 A 上发送一次请求，再在 Manager 删除记录、释放 mutation gate 后暂停 selector 的失效回调。同一记录 ID 重新注册为成员 B（epoch 3），用另一个命名会话经真实 WS 建立物理连接 #2。释放旧删除回调后检查连接归属，并以同样的完整请求再次发送。两个版本的第二个新会话都与原会话 #1 分离。

| 出口 | B 释放旧回调后的结果 | C 的结果 |
|---|---|---|
| `Manager.Remove` | 新成员的 #2 被清除，下一次请求重新建立 #3 | #1 被清除，下一次请求仍由 #2 承载 |
| `Service.applyCoreAuthRemoval` | #2 被清除，新成员的模型被注销，下一次请求未到上游 | #1 被清除，新成员的模型仍可路由，下一次请求由 #2 承载 |

SDK 为支持注册轮次的 executor 传递实际被删除的 `RegistrationEpoch`。透明包装器允许查找内部 executor 的轮次能力。仅支持旧式按 ID 或全会话关闭的 executor，及 epoch 为 0 的兼容调用，另有直接分派测试。Service 在同一删除锁内取得注册轮次与模型注册表原有 epoch；随后其全局 Codex 会话收尾和模型注销分别校验对应的轮次。该模型注销限制在已删除的 Codex 记录，覆盖的是新成员恢复出站的必要路由。[SDK 能力](../../../sdk/cliproxy/auth/conductor.go) · [Manager 删除](../../../sdk/cliproxy/auth/conductor_lifecycle.go) · [Service 删除](../../../sdk/cliproxy/service_auth.go) · [兼容分派测试](../../../sdk/cliproxy/auth/codex_device_fingerprint_remove_epoch_test.go)

### 坏配置、恢复与已选请求

在 Manager 已为请求选好成员 A 和 executor 后暂停该请求。原配置设为 device；依次删除配置文件并写入零字节、只有空白、只有注释、非法截断 YAML。每一步都重新调用生产 watcher 的同步重载入口，并从上游验证请求。两版均保持最后有效配置指针、executor revision 和成员 A 的设备 ID。配置仍有错误时，同一凭证文件更新至成员 B 后，新请求已发送 B 的 bearer 与成员设备 ID。随后原子替换为有效配置，删除 mode 使下一笔使用 `client-device`。此时先前已经选定的请求才获准出站，仍携带成员 A 的 bearer 和设备 ID；再发一笔仍为成员 B、off。整个交错没有使用定时 sleep，超时只作失败保护。[最后有效快照与在途请求回归](../../../sdk/cliproxy/codex_device_fingerprint_reload_concurrent_test.go)

### 回归与复算

| 检查 | 实际结果 |
|---|---|
| 相同 5 个顶层和 9 个子例 | B 为 1 顶层、4 子例通过，4 顶层、5 子例失败。C 的 5 顶层、9 子例全部通过 |
| 同 ID、同配置及坏配置三个交错用例连续 10 次 | C 通过 30 顶层和 20 子例 |
| `sdk/cliproxy`、`sdk/cliproxy/auth`、`internal/watcher` 完整包 | C 通过 1,878 顶层和 2,275 子例，无 skip |
| 同三包定向 race | C 通过 44 顶层和 67 子例。涵盖原有注册、WS 重载、文件删除顺序和新用例。无 skip 或 race 报告 |
| 静态检查 | 三包 vet、变更 Go 文件 gofmt 和工作树 `git diff --check` 均通过 |

五个定向顶层含嵌套用例。比较器按传输夹具中的 case、阶段对齐，B 记录了 20 笔上游请求，C 有 21 笔。额外的一笔是 Service 删除结束后 B 曾因新成员失去模型而发不出去的请求。两版都有的 20 笔中，一对的安装值变化，同时影响两个载体。Socket 的关闭和是否重连另外从真实连接编号及断开通道判定。两处既有注册测试适配了私有函数的参数，继续覆盖显式 force 和其他 provider。[Codex 绑定测试](../../../sdk/cliproxy/service_codex_executor_binding_test.go) · [注册测试](../../../sdk/cliproxy/service_executor_registration_test.go) · [原始结果与全部命令](reload-evidence.tar.gz)

开发期间，executor 的新 epoch 回调使用点和 SDK 声明分别落盘，候选定向编译、race 附带的 vet 与单独的 wrapper race 各有一次构建失败，错误均为暂未定义的 `WebsocketAuthRegistrationCurrent`。两端接入后，上表的定向、完整、race、vet 全部重新执行通过，归档 `checks.json` 列出三次原始失败的摘要与原因。

在仓库根目录的 POSIX sh 或 Bash 运行。第一段只复算已记录的差异。第二段还原本轮 B，并用 Go overlay 给 B 加入和 C 完全相同的回归测试。B 的命令预期退出 1。C 的对应命令预期退出 0。[冻结基线补丁](baseline-go.patch.gz)

```sh
suite="$PWD/docs/codex-device-audit/round4"
trial=$(mktemp -d)
mkdir "$trial/archive" "$trial/B"
tar -xzf "$suite/reload-evidence.tar.gz" -C "$trial/archive"
(cd "$trial/archive" && shasum -a 256 -c SHA256SUMS)
(cd "$trial/archive" && python3 -B verify.py baseline.jsonl candidate.jsonl > recomputed.json && cmp wire-diff.json recomputed.json)

git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial/B"
gzip -dc "$suite/baseline-go.patch.gz" | (cd "$trial/B" && git apply -)
python3 - "$PWD" "$trial/B" "$trial/overlay.json" <<'PY'
import json, sys
from pathlib import Path
c, b, out = map(lambda value: Path(value).resolve(), sys.argv[1:])
fixtures = [
    "sdk/cliproxy/codex_device_fingerprint_reload_concurrent_test.go",
    "sdk/cliproxy/auth/codex_device_fingerprint_remove_epoch_test.go",
]
out.write_text(json.dumps({"Replace": {str(b / f): str(c / f) for f in fixtures}}))
PY
pick='^TestCodexDeviceFingerprint(RemovalAfterReregistration|ReloadKeepsPublishedCredentialHints|InvalidConfigAndInflightSelection|RemovalCloserCompatibility|ReloadRebindsExternalExecutor)$'
(cd "$trial/B" && go test -mod=readonly -count=1 -timeout=90s -overlay="$trial/overlay.json" -json ./sdk/cliproxy ./sdk/cliproxy/auth -run "$pick") > "$trial/before.jsonl"
go test -mod=readonly -count=1 -timeout=90s -json ./sdk/cliproxy ./sdk/cliproxy/auth -run "$pick" > "$trial/after.jsonl"
python3 -B "$trial/archive/verify.py" "$trial/before.jsonl" "$trial/after.jsonl"
```
