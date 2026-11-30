# 配置和凭证生命周期验收

当前 CPA 的起点为 `b1d1f46e04c7afce1951712fe5af9b6cb4f40d71`，Go 为 `go1.27.1 darwin/arm64`。测试的 OAuth 凭证均为合成数据。配置、auth-dir 和 GitStore 测试用的本地 Git 仓库均由测试创建、清理。

## 调用链与优先级

| 接入点 | 实际路径与判断依据 |
| --- | --- |
| 加载、迁移、保存 | `internal/config/config_types.go` 的 mode 和可空注入开关 → `config_v8.go` 的 `buildV8Paths/flattenV8` → `config_yaml.go` 的 `renderConfigSave`。v8 的 OAuth 路径优先于 legacy 路径。显式 false 与 nil 区分，清空设置时保存会删除旧 YAML 键。`oauth_scope.go` 负责 API-key 视图，resolver 另按实际选定的认证类型门控。 |
| 配置到 executor | `internal/watcher/events.go` 监听文件及符号链接目标 → `config_reload.go` 的 `reloadConfigIfChanged` 串行检查读取内容，成功后记录实际解析的来源哈希 → `clients.go` 调 reload callback → `sdk/cliproxy/service_lifecycle.go` 的 watcher 接入 → `service_config.go` 先克隆发布配置，再按提交顺序应用到 Manager → `service_executors.go` 注册新的 CodexAutoExecutor。空文件、丢失或解析失败时保留上一有效配置。 |
| 凭证文件到选定认证 | `internal/watcher/synthesizer/file.go` 的 `SynthesizeAuthFileDetailed` 以文件相对路径标识记录，绑定来源摘要，解析显式 plan 或匹配账号的 ID-token claim。Service 合并文件事件，`sdk/cliproxy/auth/conductor_lifecycle.go` 的 `Register/Update` 分配 epoch、credential version、generation，检查来源及过期更新。所选 credential 的实际出站 route 决定外层 OAuth 或 SIWC。 |
| 登录与重新登录 | `internal/auth/codex/openai_auth.go` 交换凭证，`jwt_parser.go` 允许字符串和数组 audience。`sdk/auth/codex.go` 和 `codex_device.go` 共用 `buildAuthRecord`，创建账号/成员/plan 以及 `plan_type_defaulted`。`sdk/auth/manager.go` 的 `Login` 调 `MergeExistingAuthMetadata` 保留操作员设置，以创建意图调用 FileTokenStore，受锁保护地替换 outer credential。 |
| 刷新与迟到结果 | 实际 `internal/runtime/executor/codex_executor_auth.go` 的 `Refresh/refreshLocked` 在文件锁内复查轮换，必要时分别刷新 outer、SIWC。`internal/auth/codex/refresh_journal.go` 从回执解码身份和 provenance。`refresh_patch.go` 按分区的凭证版本与期满/注册快照应用。`sdk/cliproxy/auth/metadata_merge.go` 以接受的 outer 版本同步 Metadata、Attributes 和 typed Storage，保留其它分区与管理员字段。旧 epoch 由 Manager 拒绝，只有仍匹配的独立分区可提交。 |
| 普通保存与冷加载 | `sdk/auth/filestore.go` 的 `Save` → `sdk/cliproxy/auth/codex_persist.go` 的 `PersistCodexAuthFile` → `internal/auth/codex/token.go` 的 `MergeCodexCredentialsFromDisk`。有 outer refresh 来源的普通保存采用锁内磁盘分区，typed Storage 的普通保存也保留磁盘 outer。本次修复位于 legacy Metadata-only、磁盘无 refresh_token 与 last_refresh 的分支。FileTokenStore.List 与 watcher 合成均由真实代码读取最终记录。 |
| Home 消费端 | `internal/runtime/executor/helps/home_refresh.go` 的 `RefreshCodexAuthViaHome` 校验返回 ID、provider、文件 type，保留本机存储来源。`CodexHomeRefreshIdentity/AdoptCodexHomeIdentity` 合成身份。相同 bearer 的稀疏响应可保留兼容提示，显式清除会阻止旧提示恢复。回环测试覆盖 Home 回执、Manager 选择、磁盘竞争及 HTTP/WS 出口。 |

| 输入 | 当前契约 |
| --- | --- |
| mode、显式 ID | 按顺序检查 Attributes、Metadata。非空凭证 mode 覆盖全局，未知值关闭。SIWC 设备字段只对实际 SIWC 请求优先。显式 UUID 本身无法启用 device。 |
| 普通账号和成员 | `Metadata.account_id/chatgpt_user_id/id_token` 的存在性影响可否使用辅助 Attributes。安装 ID 由选定账号、所列工作区方案下的账号和成员，或记录 ID 回退决定。使用当前匹配账号的 ID-token claims。明确冲突的旧令牌、失效成员与过期 epoch 不能成为新主体的隐式来源。 |
| plan | 普通 resolver 的运行时 Attributes 可提供 plan，随后检查 Metadata、claim 别名和匹配 token。defaulted 标记附属于提供该计划的数据源。显式 free 与解析器默认 free 有不同的成员恢复语义。 |
| active duplex | 现有物理连接持有握手时的策略。全局 off 后，新请求仍会遵从凭证级 device。彻底停止应同时移除该覆盖或改为 off。要立即结束已有连接的冻结策略，需要关闭对应会话并建立新连接。 |

## 已修复的持久化缺陷

旧的 Metadata-only 兼容路径允许替换只有 access token 的凭证。它会逐字段从磁盘补齐缺失、null 或空字符串，同一次保存可取得新 bearer 和旧成员。只更新同 bearer 的 ID token、切换 workspace、显式清空账号或成员、为显式 free 误继承旧默认标记时，也能得到旧安装 ID。历史 8.1.4 的 `internal/auth/codex/token.go` 已有这段合并，其 SHA-256 为 `791456f49e7dd6ae2a97e894835ccab3c0c3ebd7eafb0d53fc21239829e494aa`。该版本没有 Codex off/device 模块。

| 变更文件 | 行为和回归依据 |
| --- | --- |
| `internal/auth/codex/token.go` | `mergeAccessOnlyOuter` 保留稀疏配置更新和既有 bearer 替换语义，按选中身份保留兼容提示。在磁盘曾经携带身份依据或清除标记时，明确表示已失去的账号、成员，阻止热 resolver 再次补回。完全没有身份字段的 access-only 记录继续保持原 JSON 形状。新 bearer 的账号或成员与重复提交的旧 ID token 确知冲突时丢弃该旧 token，显式 canonical 值继续优先。新显式 plan 按自己的默认标记保存。 |
| `sdk/auth/codex_device_fingerprint_test.go` | `TestCodexDeviceFingerprintAccessOnlyReplacementOwnsIdentity` 给同一文件写入当前凭证，实际 Save、List，分别用冷热 resolver 检查所选 UUID、bearer、SIWC 与 device 配置。17 个输入见结果文件。 |
| `internal/runtime/executor/codex_device_fingerprint_persist_test.go` | 在原有保存矩阵仅扩充 `metadata/access-only-token-member`。磁盘 member B，输入换为 member A 的 bearer 与 ID token，省略顶层 account/member/plan。向回环 HTTP 接收端发两次，分别使用保存返回的认证、重新从文件合成的认证。核对最终 Authorization、账号头、body 和 turn header。 |

提供完整主体的既有凭证继续生成相同的 UUID，配置默认值、命名空间和派生算法均沿用原值。已经被旧程序混写的单个文件需要依据可信的当前凭证重新保存或重新登录，缺少原始来源时无法推算历史成员。该修复发生在凭证保存阶段，device 关闭时同样保护 outer 凭证归属。

## 样本和 Home 范围

本机导出只做内存中的结构与等值关系核对。共四条记录、一个账号、四个不同成员，计划为 `self_serve_business_prolite`。每条记录的 `credentials.chatgpt_account_id`、`chatgpt_user_id`、`plan_type` 均与其 ID-token 中对应 claim 一致。CPA 的合成映射为 `chatgpt_account_id → account_id`、`chatgpt_user_id → chatgpt_user_id`、`plan_type → plan_type`，显式计划使用 false 的 defaulted 标记。账号导出中未设指纹 mode、seed 与额外安装 ID。实际测试仅用独立构造的字段、签名占位符和测试 key。

本机材料可验证 CPA 的 Home 消费端。独立生产者仍待核验，在其同一次 outer 续期响应中，`id/provider/metadata.type` 应指向当前 Codex 记录，`access_token/id_token/account_id/chatgpt_user_id/chatgpt_plan_type/plan_type/plan_type_defaulted` 应描述同一版账号与成员。省略与显式清除须分别表示，SIWC 的 `access_token/client_id/device_id/id_token` 需独立归属其版本。真实上游 OAuth 和远端 Home 的运行结果待具备独立环境后补充。

## 复现与验证

在当前仓库根目录执行。Go 模块依赖使用项目声明的版本。第一条用于列出实际选择器。基线复现只将新测试夹具叠加到原始提交的只读副本。

```sh
go test -mod=readonly ./sdk/auth -list 'TestCodexDeviceFingerprintAccessOnlyReplacementOwnsIdentity'
trial_dir=$(mktemp -d)
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial_dir"
for f in sdk/auth/codex_device_fingerprint_test.go internal/runtime/executor/codex_device_fingerprint_persist_test.go; do
  cp "$f" "$trial_dir/$f"
done
(cd "$trial_dir" && go test -mod=readonly ./sdk/auth -run '^TestCodexDeviceFingerprintAccessOnlyReplacementOwnsIdentity$' -count=1 -v)
(cd "$trial_dir" && go test -mod=readonly ./internal/runtime/executor -run '^TestCodexDeviceFingerprintOrdinarySaveKeepsCredentialIdentity$/^metadata$/^access-only-token-member$' -count=1 -v)
rm -rf "$trial_dir"
go test -mod=readonly ./sdk/auth -run '^TestCodexDeviceFingerprintAccessOnlyReplacementOwnsIdentity$' -count=1 -v
go test -mod=readonly ./internal/runtime/executor -run '^TestCodexDeviceFingerprintOrdinarySaveKeepsCredentialIdentity$/^metadata$/^access-only-token-member$' -count=1 -v
go test -mod=readonly ./internal/auth/codex ./sdk/auth -count=1
go test -mod=readonly -race ./internal/config ./internal/watcher ./internal/watcher/diff ./internal/watcher/synthesizer ./internal/auth/codex ./sdk/auth ./sdk/cliproxy/auth ./sdk/cliproxy ./internal/store -run 'CodexDeviceFingerprint|ParseJWTTokenAudienceForms|FileTokenStoreCodex|CredentialRefreshPatch|RefreshReceiptFollows|MergeExistingAuthMetadata|TestConfigReloadDoesNotApplyAfterStop|TestConfigReloadSkipsStoppedRescanCallback|GitTokenStoreCorruptionRecovery(UsesLatestRemoteAuthTree|PreservesOnlyNonConflictingLocalChanges)' -count=1
go vet -mod=readonly ./internal/auth/codex ./sdk/auth ./internal/runtime/executor
```

起始版本的生命周期 device 选择器覆盖 8 包 32 个顶层测试，全通过。新增 17 例在原始生产代码有 13 例失败。候选 17 例通过。完整 `internal/auth/codex` 与 `sdk/auth` 合计 127 个顶层测试通过，9 包 race 选择器的 53 个顶层测试通过。最终额外复查的 OAuth/receipt/磁盘轮换/Home/WS 恢复共 2 包 9 个顶层测试通过。上述成功组没有 skip，vet 返回 0。

中间候选曾在 GitStore 两个恢复测试中为无身份历史的纯 bearer 记录写入空标记，最终在原来的两个恢复用例验证了字节兼容。并行开发的两个 WS 新回归在中间设备选择器上失败，随后单独复查均通过。一次临时 Go overlay 的路径未对准 macOS 实路径，返回无测试。基线数字来自重新归档提交并复制夹具后实际执行的子测试。原始文件、远端生产者和真实上游均没有参与测试请求。

[字段与测试记录](evidence.json)
