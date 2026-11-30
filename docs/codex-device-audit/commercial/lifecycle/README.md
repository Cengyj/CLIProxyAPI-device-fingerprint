# 旧凭证文件的身份归属与保存

每个场景先创建独立的合成 Codex 文件，再执行 `FileTokenStore.Save → PersistCodexAuthFile → FileTokenStore.List → CodexExecutor.Execute → HTTP 回环接收端`。每次发送使用新 executor，验证冷加载也能还原选择。凭证级模式按 `off → device → off` 写回**同一文件**。第一笔允许同时提交凭证变更，后两笔只切模式，并逐字段检查包括独立 SIWC 在内的其余磁盘内容。两次 off 的 body、turn header 均应保留客户端的 `client-device`。

本轮基线是商业化复核开始时的工作树快照。其 `internal/auth/codex/token.go` SHA-256 为 `3980d727deee48af2d09b4bf38939408b7478e286fff065b1c45001c0a086858`，已经包含上轮 access-only 修复。本轮发现和测试数字均以该快照为起点。22 个场景在基线为 12 个通过、10 个失败，在候选为 22 个通过。两版各有 66 条实际出站记录。

| 可以重放的条件 | 基线出站与存储 | 候选出站与存储 |
|---|---|---|
| 磁盘 bearer 已属于 `acc-team-1/user-bbb`。没有 refresh token，带有效 `lastRefresh`、`last_refreshed_at`、`lastRefreshedAt` 或数字时间戳。普通保存仍持有较早的 `acc-test-2` bearer。 | 实际发送旧 bearer 和旧账号头。设备模式随之写成旧账号 ID `3216ba40-955f-42a6-aabf-a9ac6ae94a30`。两次 off 同样发送了旧 bearer。 | 按 Manager 的字段顺序和格式识别磁盘 outer。三个模式的发送都采用当前 bearer 和账号头。device 的 body、turn header 都是成员 ID `fd5de10e-f853-4dd0-92f4-ece041b115a9`。 |
| 当前 bearer、账号和成员保持一致。只将 `plan_type` 设为 null，或只将 `chatgpt_plan_type` 设为空白，磁盘仍有旧 team 别名和 ID token。 | 冷加载从另一字段或 token 再次取得 team，继续发送原成员 ID。 | 按项目已使用的清除表示保存 `plan_type=free`、`plan_type_defaulted=true`、`chatgpt_plan_type=""`。设备模式改用账号 ID `c2a63432-aabe-4908-8fe6-ec89af8327c9`。 |
| 明确清除 `account_id`，并提交内容仍指向旧工作区、签名已变化的 ID token。旧工作区可以由磁盘 canonical account 或仅由磁盘 ID token 证明。 | 已经没有账号头，设备模式仍恢复了旧成员 ID。 | 清除能够确认为旧工作区的 token，冷加载使用记录级 ID `3103e1c1-d503-4382-aa37-42f317262e54`。新 token 证明了不同账号的对照继续采用新 token 的身份。 |

初始无刷新来源、空别名、不可解析的别名 `never` 以及数值零均保留旧格式的更新行为。先命中可解析的零再出现第二个时间别名时，沿用 Manager 首个已解析值。先遇到不可解析别名会继续检查下一项。原实现对任何非空 canonical `last_refresh` 字符串都保护磁盘凭证，这一历史规则继续适用，包括 `"never"`。仅调整设置时保留原身份。明确提供 free 与解析器因缺项而默认 free 的来源仍可区分。

新成员的匹配 ID token 明确提供 team/business 时，即使该次提交将顶层 plan 设为 null，也能从**当前 token**取得计划。同 bearer 切换成员和同时轮换 bearer 的两种场景均发送新的成员 ID。另运行项目现有 `TestCodexHomeSparsePlanOnly` 与 `TestCodexDeviceFingerprintHomeIdentityPersistence`，用独立 Home 回执、Manager 和本地出站验证这两个优先级边界。业务文件若此前已被写成错误账号，仅凭该文件无法恢复被覆盖信息，需从可信快照或重新登录恢复。

## 改动和验证

- `internal/auth/codex/token.go` 在持文件锁的普通保存中判定 outer 来源、处理同一主体的显式计划清除，并识别已清除账号的重签 token。typed 配置保存的 outer 直接取自磁盘，一次选择后写入。创建、重新登录与 refresh patch 继续使用各自已有的分区规则。
- `internal/auth/credential_time.go` 接收从 `sdk/cliproxy/auth/types.go` 移来的时间解析实现。SDK 原入口继续委托该实现，普通保存也使用相同的日期、秒和毫秒格式。
- `internal/runtime/executor/codex_device_fingerprint_legacy_save_test.go` 比较磁盘键的省略、null 与具体值，并在本地接收端验证实际 bearer 别名、账号头、body 和 turn header。测试使用本地合成凭证。

四个完整包通过 1,559 个顶层测试和 2,085 个子测试。六包定向 race 通过 15 个顶层和 87 个子测试，独立 Home 计划核验通过 2 个顶层和 53 个子测试。这三组均无跳过，五包 vet 返回 0。

逐次记录保留输入所在用例、模式、实际发送值与持久化后的身份子集。集合中区分缺键和 JSON null，ID token 记为稳定别名。复现脚本默认执行两版的全部出站检查，加入 `--bench` 会继续编译、按 AB/BA 顺序交替运行五对保存基准。临时文件、文件锁、测试二进制和 overlay 随运行结束清理，参数指定的输出目录保存原始结果。

```sh
python3 docs/codex-device-audit/commercial/lifecycle/replay.py "$CPA_BASELINE" "$LOCAL_RESULTS" --bench
```

| 针对 typed 配置保存的测量 | 基线中位数 | 候选中位数 |
|---|---:|---:|
| ns/op | 25,081,240 | 22,750,639 |
| B/op | 18,313 | 16,044 |
| allocs/op | 149 | 135 |

测试使用 Apple M6、darwin/arm64、Go 1.27.1，`GOMAXPROCS=2`，每个样本串行保存同一文件 50 次。初始 JSON 为 374 字节，包含当前工作区成员、过期时间与独立 SIWC。typed 内存快照的 bearer 和 ID token 均为旧版本，操作员设置为新值。每次调用包含文件锁、解析、临时文件同步和原子替换。省去之前会被丢弃的中间 map、JWT 检查及重复分区覆盖后，五对样本的内存分配都下降。磁盘耗时区间交叠，基线为 18.56–28.10 ms，候选为 17.43–26.62 ms。

[基线出站](wire-before.jsonl.gz) · [候选出站](wire-after.jsonl.gz) · [保存基准逐次数据](benchmarks.json) · [完整包、race、Home 和 vet 计数](checks.json)
