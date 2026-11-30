# 旧式 Codex 凭证在普通保存后的账号与成员

冻结基线 B 在 6 个回环 HTTP 场景中将旧账号头与另一份 bearer 同时发送。其中 5 个场景的 body 和 turn header 还使用了旧成员的设备 ID。另有 1 个纯合并场景将明确冲突的 ID token 留在原本只有 bearer 的文件里。C 的相同 37 个子例均通过。两版保存、冷读、发送的 204 笔记录均使用合成凭证。[实际出站与磁盘字段](lifecycle-wire.jsonl.gz) · [测试结果、源码与日志 SHA-256](lifecycle-checks.json)

### 复现条件

旧文件缺少刷新凭证及有效刷新来源，普通 `Auth.Metadata` 更新允许替换 access-only 外层授权。每个 HTTP 场景以同一文件名 `legacy.json` 执行 `FileTokenStore.Save → PersistCodexAuthFile → MergeCodexCredentialsFromDisk → FileTokenStore.List → CodexExecutor.Execute`。每次冷读都新建 executor，向本地接收端发送同样的 Responses 请求。三次保存分别沿用原生 off、凭证级 device、再回 off 的模式，注入缺省。工作区、成员和凭证值均为独立合成样本。场景另断言每次仅切 mode 时，磁盘的其余字段与第一次保存一致，独立 SIWC 分区一直保留原值。

| 输入范围 | B 的实际观测 | C 的实际观测 |
|---|---|---|
| 替换 bearer，同工作区不同成员或另一工作区，同时提供重新签发的旧成员 ID token | 两个场景都送出旧账号头 `acc-team-1`，device 写入旧成员 ID `fd5de10e…`。签名字节不同使原有重复判断失效 | 实际 bearer 仍为本次选中的值。缺少可信顶层身份时，账号头为空，body/turn header 采用记录级 `3103e1c1…` |
| 旧文件没有可用 bearer，首次补入明确属于其他成员的 bearer。新提供的 token 有冲突，或磁盘的旧成员、旧 token 可证明冲突 | 三个场景都发送旧账号头。两例还发送旧成员设备 ID。剩余一例原文件的成员字段已经是 null，device 原先已回退到记录级 ID | 不借用发生冲突的旧身份。三例都发送新 bearer、无账号头和相同的记录级设备 ID |
| bearer 没变，只提交新签发但成员冲突的 ID token | 保存又从该 token 建立旧账号头和旧成员设备 ID | 从磁盘读出本次仍选用的 bearer，拒绝以冲突 token 补出旧账号和成员 |
| 同一更新明确指定 `account_id/chatgpt_user_id/plan_type` | 管理员指定的成员决定外发身份，同时磁盘保留了冲突 ID token | 顶层显式选择仍决定外发账号与设备。磁盘清除了冲突 ID token。这一对照的出站相同，保存字段有变化 |
| 原文件只有旧 access token，首次提供 ID token | 即使被替换 bearer 与新给的 ID token 明确属于不同成员，也将 ID token 保留下来 | 冲突样本清除所提交的 ID token。匹配成员、opaque bearer 两个对照均保留所提交的 ID。三个对照都维持原文件省略账号与成员键的写法 |

每版 34 个 HTTP 场景、每场景 3 笔。21 对记录的观测字段发生变化，来自上表前四行的 7 个场景。其余 81 对的 bearer 别名、账号头、body/turn-header 安装值、落盘身份字段均相同。两次 off 都保留请求的 `client-device`。普通保存纠正了外层账号归属，因此相关场景在 off 下也会看到账号头变化。[逐笔捕获](lifecycle-wire.jsonl.gz)

### 修改与兼容

- `mergeAccessOnlyOuter` 在已有旧式文件的外层凭证材料变动时读取实际选中的 bearer，比较能够解析的账号、成员维度。首次补入 bearer 可以继承匹配的原身份。已知维度冲突时，省略的旧身份不会被填回。显式 account/member 的优先级沿用现有保存契约。opaque bearer 及缺失的 claim 沿用已有回退机制。[保存入口](../../../internal/auth/codex/token.go) · [凭证级合并对照](../../../internal/auth/codex/token_test.go)
- 仅切模式或其他设置时，原有 token 对、显式身份和设备派生保持原行为。该修改位于已有文件的普通 metadata-only 更新，初次创建文件、显式登录、typed storage 保存、带磁盘刷新来源的外层以及独立刷新 patch 均使用各自原有入口。历史文件里已经并存的矛盾字段不会仅因切换 off/device 被修复。原值受到覆盖时仍需可信数据才能恢复。[真实保存及出站回归](../../../internal/runtime/executor/codex_device_fingerprint_legacy_save_test.go)

配置删除、刷新期间另一个分区变更、旧回执及文件删除另外运行既有回归。`ServiceRemoveAuthOverrides` 覆盖删除凭证模式与显式 UUID 后经 HTTP 和 WS 发送。`RotatedDiskConcurrentCredential` 覆盖晚到外层轮换及独立 SIWC，`FileTokenStoreCodex` 和 `ManagerRefreshOuterPreservesConcurrentSIWCBind` 覆盖受锁保存、删除和并行绑定。这些用例与本次 access-only 修复分别计数。

### 验证和重跑

| 命令范围 | 结果 |
|---|---|
| 定向 B / C | 2 个顶层，各 37 个子例。B 有 7 个子例失败，C 的 37 个均通过。无 skip |
| `internal/auth/codex`、`sdk/auth`、`sdk/cliproxy/auth`、`internal/store` 完整包 | 四包通过，1,646 个顶层与 2,148 个子例通过。4 个 PostgreSQL 集成用例按其环境条件跳过，清单与原因在检查记录中 |
| 定向 race | 第一组实跑 24 个顶层、108 个子例，均通过。该选择器在 `sdk/cliproxy/auth` 没有匹配项。追加按实际名称选择的 3 个 Manager/merge 用例，3 个均通过。两组无测试 skip 或 race 报告 |
| `go vet` | `internal/auth/codex` 和 `internal/runtime/executor` 均通过 |

在仓库根目录重建 B 后，用 C 的两份测试经 overlay 执行相同断言。下例中 `b_src` 是已重建的冻结基线目录。第一次调用的预期退出码为 1。检查记录列出完整包、race 与 vet 的实际命令和跳过原因。[本轮冻结基线](baseline-go.patch.gz) · [命令及匹配清单](lifecycle-checks.json)

```sh
c_src=$(pwd)
trial=$(mktemp -d)
python3 - "$b_src" "$c_src" "$trial/overlay.json" <<'PY'
import json, sys
from pathlib import Path
b, c, out = map(lambda p: Path(p).resolve(), sys.argv[1:])
tests = ["internal/auth/codex/token_test.go", "internal/runtime/executor/codex_device_fingerprint_legacy_save_test.go"]
out.write_text(json.dumps({"Replace": {str(b / p): str(c / p) for p in tests}}))
PY
pick='^(TestCodexDeviceFingerprintLegacySaveAndModeSwitch|TestCodexDeviceFingerprintAccessOnlyFirstIDToken)$'
(cd "$b_src" && go test -mod=readonly -overlay="$trial/overlay.json" -count=1 -json ./internal/auth/codex ./internal/runtime/executor -run "$pick") > "$trial/before.jsonl"
go test -mod=readonly -count=1 -json ./internal/auth/codex ./internal/runtime/executor -run "$pick" > "$trial/after.jsonl"
```
