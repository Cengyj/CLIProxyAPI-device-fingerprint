# Codex device 第四轮本地验收

与第三轮交付时冻结的工作树相比，本轮改动 **20 个生产 Go 文件和 10 个 Go 测试文件**。生产变更集中在配置发布、注册归属、设备字段改写和实际 WS 写入。完整身份继续使用既有 v2 安装 ID，默认仍为 off。最终候选 C 的 2,499 个 Go/模块文件整体 SHA-256 为 `195cf6d10b8e6472b652cc1bb874915e9ef88120a6b29135fb2d48303fa7c05b`。逐文件清单可与各专题里的调用位置、抓包及回归交叉查看。[逐文件指纹](sources.json) · [原始目标逐条核验](coverage.md)

## 哪些请求会看到变化

| 场景 | 原有行为及改动后的上游观测 |
| --- | --- |
| 配置和凭证并发更新，同一工作区成员的后续记录缺 plan | B 对同一配置创建第二个 executor，丢失刚确认的成员提示。C 只在确认配置、executor 归属和 Manager 发布版本均匹配时复用它。相邻 HTTP 请求均携带该成员的设备 ID。真正切换配置或嵌入者替换 executor 后仍会重新绑定。[出站 ID、执行顺序和回归](reload.md) |
| 相同凭证 ID 重新注册，旧删除回调迟到 | B 清除新成员的 socket，Service 路径还移除了新成员的可用模型。C 把实际删除的注册轮次传到连接和模型清理。新成员在原来的连接 #2 上继续发送。旧式 SDK executor 继续支持其既有关闭方式。[SDK、Service 与本地 WS](reload.md) |
| 旧请求刚被选中就发生重注册，或者删除时无下游 session ID | C 在握手、回退和发送的相关边界核验已选注册。临时 WS 在拨号、部分写入及流仍活跃时可被撤回。上游已经读到的字节不能撤回，部分帧不会被当成一次可安全重试的发送。[本地注册、Home 与 SDK](coverage.md) · [传输时序、资源和失败叶子](transport.md) |
| 请求携带上一轮的 parent，或明确要求已有连接 | B 有时把请求发往一条刚收到 101、还未写过首帧的连接。C 在本地要求回放，完整请求可在兼容连接上继续。控制帧保留握手时冻结的策略；后续 SDK 省略检查器时，受管 socket 仍使用原注册核验。[同步、SSE/WS 与 duplex 接入](transport.md) |
| 常规 off/device、inject 和最终用户规则 | 两版的四个设备载体、未知字段、大整数、多值头、返回事件和协议引用按既有规则处理。同一配置下，单凭证 52 个服务场景和多账号 1,400 笔请求逐项比较，未解释差异为 0。五个凭证别名的 80 个对话各用本次真实签发的 parent/call ID，700 次工具往返全部成功。[逐字段变化、捕获和公开 URL 重放](service.md) |

首轮记录完整的源码地图、模式/身份优先级和协议出口。第二轮处理撤回拨号、持久化与定速服务负载。第三轮修复保存后的账号/成员冲突和写入未开始时的错误状态提交，核对了 512 项身份缓存与淘汰后的顺序保护。本轮继续复用现有 resolver、Manager 和连接 store，仅在证实存在问题的使用点更改状态归属。[首轮及 8.1.4 溯源](../README.md) · [第二轮](../commercial/README.md) · [第三轮](../round3/README.md)

## 性能与工程检查

- 写帧前的实际凭证启用检查在 Manager 读锁下只读两项状态。合成记录分别含 64 个属性、元数据项和模型状态时，单次回调从 12,555 降至 9.11 ns，60,552 B、333 次堆分配降至零。公开服务另有注册轮次、连接和网络检查，回调的数字只包含状态查询。[六对基准及夹具](auth-check.md)
- 真实握手准备读取 body 与 header 四个设备载体时，单值无需反复构造临时数组。四个有效 UUID、opaque bearer 的典型输入从 1,312 B、28 次分配降至 800 B、14 次。160 组输入的序列化与错误摘要、10,000 对最终握手决策在 B/C 一致。小请求完全缺 metadata 的第一版改写引入额外分配，候选保留了原有的嵌套写入。[基准、撤回的尝试和复算](carriers.md)
- 实际 CPA duplex 服务使用四条并发长连接，逐轮校验上游请求、下游事件和关停后的内核连接。压测报告列出吞吐、p50/p95/p99、握手、RSS、goroutine、GC 后的堆及反向顺序复核。[负载报告](ws-load.md)
- 最终 C 全仓一次通过。110 个包通过，另有 28 个无测试文件的包、16 个顶层跳过，11,565 个顶层和 20,035 个子项通过。跳过名称及原因逐项保留。device 专项 200 个顶层和 1,309 个子项通过。11 包定向 race 为 239 个顶层、1,391 个子项，另有 auth 和公开 handler 的 race。最终规则和会话边界五项均通过。30 秒 payload fuzz 共 348,985 次，两个新覆盖输入。相关包 vet、原生服务构建、改动 Go 文件的 gofmt 与差异空白检查通过。[检查记录和跳过清单](checks.json) · [执行脚本](../commercial/verify.sh)
- sub2api 对照用同一账号、同一 seed、同一测试 API key 身份，经其实际 Forward 和回环 HTTP 完成 48 笔捕获。CPA 保留可配置的缺项注入、既有确定性 ID 和 compact 覆盖。两边分别校验 off/device 的差分及重开的稳定性。参考项目 WS 池、数据库迁移与 UI 的结论来自源码。[参考对照与取舍](../reference/README.md) · [本轮参考构建与实测](reference-evidence.tar.gz)

## 重建、开启与回退

在仓库根目录执行。B 是上一轮的实际交付，包含当时尚未提交的源码。先还原仓库提交，再叠加冻结补丁。B 的 Go 树为 2,492 个文件、SHA-256 `8e8c2462a0f5211c3add929ebe3774d2f7422253c48903a64b3f199eab633018`。两版使用 Go 1.27.1、Apple M6、darwin/arm64；真实服务用相同的本地 Linux/arm64 容器镜像、两核和 768 MiB 配额。[基线补丁](baseline-go.patch.gz) · [树指纹算法](../round3/README.md#重建与复算)

```sh
trial=$(mktemp -d)
mkdir "$trial/B"
suite=docs/codex-device-audit/round4
git archive b1d1f46e04c7afce1951712fe5af9b6cb4f40d71 | tar -xf - -C "$trial/B"
gzip -dc "$suite/baseline-go.patch.gz" | (cd "$trial/B" && git apply -)
python3 -B docs/codex-device-audit/round3/compare_accounts.py "$suite/baseline-accounts.jsonl.gz" "$suite/candidate-accounts.jsonl.gz"
sh docs/codex-device-audit/commercial/verify.sh "$trial/checks"
```

真实服务、两个版本的原报文与命令见服务报告。基准分别附匹配的 selector、CPU、输入大小、固定迭代数、重复次数和六对原文。只复算已有数据时无需启动服务。[服务与清理步骤](service.md) · [WS 压测复算](ws-load.md) · [注册与热重载复现](reload.md)

全局启用时将 `oauth.providers.codex.device-fingerprint-mode` 设置为 `device`；`device-fingerprint-inject-missing` 独立控制普通 OAuth 请求是否补缺项。回退设为 `off`，同时关闭或移除凭证级强制 `device` 覆盖。新请求按新快照执行，已有 active duplex 保留握手时冻结的策略。需要立即切换时须结束相关会话并重新连接。已有稀疏凭证在进程重启后可能使用记录级或账号级后备 ID，完整可信身份按原公式恢复。二进制级回退可用上方的 B 源码重建，同时会恢复本轮修复的旧行为。[生产配置示例](../../../config.example.yaml) · [优先级与回退说明](../README.md#开启和回退)

本地验证覆盖合成凭证和隔离上游。真实上游接入仍需有效凭证，远端 Home 生产者发布的字段和版本一致性仍需其运行环境确认。超长活跃会话的通用终态响应 ID 表会随响应数增长，关闭后实测可回收。这个留存与 device 的有界凭证提示缓存分开计量。后续有改动时可继续用本轮的冻结、失败复现、修复、真实出站差分和配对计量作为下一轮的验收目标。[Home 字段契约](../lifecycle/README.md) · [长连接留存实测](transport.md)
