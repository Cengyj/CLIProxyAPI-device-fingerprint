# 验证输入、命令与失败分类

证据根目录为 `/Users/ceng/Downloads/CPA-fingerprint-audit-20261130-current`。最终源码固定在 `candidate-accepted/`；对应 `candidate-accepted-tree.json`、`candidate-accepted-changes.json`、`candidate-accepted-input.json`。构建用 Go 1.27.1、darwin/arm64、CGO=1，Linux服务用 linux/arm64、CGO=0。`GOPROXY=off`、`-mod=readonly`，没有修改 go.mod/go.sum。根任务的统一检查使用 `GOMAXPROCS=2`、`GOFLAGS=-p=2`。

## 基线

- HEAD：`aa960ef46629fafb40a136412dbd849007f059ef`，加开工未提交文件；参见 `starting-*` 和 `baseline/`，不是裸提交。
- 干净固定基线全仓：`checks/baseline-clean-full.jsonl`。SDK测试因既有 `codex_device_fingerprint_selection_test.go` 缺少 `fmt` 导入不能构建；不把它统计成通过。
- 仅给该夹具补 `fmt` 的外部 overlay：`checks/baseline-sdk-fixture-fixed.jsonl`。原测试 `TestCodexFileCredentialLate401AfterWatcherReplacement` 两分支实际失败；没有改旧断言。
- 基线 `go vet ./...` 有两个既存问题：`internal/pluginhost/host_test.go:1684` 复制 `sync.Once`，`internal/translator/interactions/claude/interactions_claude_response.go:237` 不可达代码。它们不属于本轮收敛范围。
- 起初磁盘耗尽使构建失败，那批日志不作为产品失败。清理的是48小时前可再生成的 Go build cache，记录在 `checks/cache-cleanup.json`，未删除项目/模块缓存/历史证据。
- 基线临时混入的两份新测试已移出；后续红测全部使用 `go -overlay`。最终 `checks/baseline-final-integrity.json` 的 changed/extra 均为空。

## 最终运行入口

`checks/run-final.sh` 包含实际顺序：全仓 → 特征回归 → payload barriers → race → auth race → device fuzz 30s → 受影响包 vet → 原生构建 → diff检查；再执行 cache fuzz 30s、session turn fuzz 30s、全仓 vet、Linux arm64 构建。最终日志使用 `checks/accepted/`，以各 `status.tsv`、`.exit` 为准，不以外层driver退出码推断所有子命令成功。

`commercial/selectors.txt` 保存真实 selector。`test-summary.json` 保存实际运行/通过/跳过/失败名单；`new-test-selection.json` 用源代码新增测试函数与 JSONL run 事件逐一核对。外部service tag的测试由服务日志验证，不误算成普通 `go test` 运行。

## 真实服务与比较器

原始 Linux 服务通过 `docs/codex-device-audit/service/run.sh` 以 `--network none`、实验 HOME/auth/配置和可控接收端执行。六组为 `convergence`、`scope`、`native-scope`、`callers`、`isolation`、`matrix`。每组保存源/服务/探针 SHA、镜像、build tags、selector、run.txt、server/test log、上游及下游捕获和container id。

最终两版使用相同 `probe-reload-barrier-v2`；基线为 `service/linux-baseline-barrier-v2`。该探针增加的是完整重载完成屏障，未重试被测请求。旧探针在最终候选的一次full阶段请求撞上上代payload规则；认证marker发生在executor更新前，日志可复现其顺序。另一次新屏障超时来自初始配置与首阶段字节相同、没有真正触发reload；已给初始阶段独立marker。两种夹具失败均保留。新旧探针对固定基线的全部业务报文严格对照无变化。

比较器不是只跑自比。旧矩阵15种变异被拒；新增 native/convergence 17种破坏被拒，2种合法动态变化通过。修改业务ID、工具关联、事件顺序、大整数低位、多值头、发送/连接次数、xAI session及同调用turn/time均不能被归一化隐藏。

只允许明确动态量：格式正确的Date、trace、WS nonce/accept；验证过一致性的xAI自动session；生成的UUIDv7/时间及转换时间。普通HTTP同调用的turn和时间必须一致。公开session/thread、业务ID、载体存在性、字段类型与未知字段不作无条件过滤。

## 中间失败不冒充最终结果

`checks/final`、`checks/verified`、`checks/release` 是开发中的整链路反馈。它们暴露了旧事件遗漏、partial refresh兼容问题和UTF-8 oracle/生产差异，并且部分构建与代理编辑并行；不是最终认证。包括一次临时v6 import错误在冻结前已修正。正式结果只使用后续固定输入匹配的 `checks/accepted`。

原始 cache fuzz 种子 `45fbed11864a994f` 含裸 `0xff`，已保留在测试树。先确认基线也使用无效字节作证据，再修复生产检查，并使独立oracle验证原始RawMessage的UTF-8，不以标准decoder的替换字符冒充原始证据。最终新增emoji/surrogate例子与该失败种子一起运行。

中间“所有partial错误都拒绝”的新期待曾与既有双向分区合同冲突，已纠正，不能称为起点问题；最终保留原Issue5783、HomeGrantPartitionCAS和RotatedDiskConcurrentCredential断言，并增加真实文件保存与foreign来源组合回归。

## 覆盖层级与未覆盖项

详细A–E表在证据目录 `identity/final-review.md`；会话红绿在 `session/report.md`，服务范围在 `service/report.md`。实际服务、真实loopback和局部函数分别标注。未证明的项目见主报告边界；尤其不把远程OAuth/SIWC、真实厂商性能、远程存储、多节点、全部图片入口或任意插件组合写成已验证。

## 最终完成结果

`checks/accepted/commercial/status.tsv` 中 full、device、barriers、race、race-auth、fuzz、vet、build、whitespace 全为0；额外 cache/session fuzz 与 Linux build 的 `.exit` 也为0。全仓vet仍只报告基线同两条无关告警，不作全仓静态检查零告警的陈述。

| 检查 | 结果 |
|---|---|
| 全仓测试 | 110包通过；11693个顶层测试通过；16个显式测试跳过，28包无测试文件 |
| 功能专项 | 14包、1216个顶层测试通过，无跳过 |
| race | 15包、1240个顶层测试通过；2个分配预算测试因race插桩跳过，它们在普通全仓/专项通过 |
| 独立auth race | 9个顶层测试通过 |
| 新增测试实际命中 | 35个产品测试均在正确包的full/专项/race中run→pass；2个带tag的服务测试在独立服务运行并通过 |
| 构建 | 原生macOS及Linux arm64通过，哈希见native.sha256/linux.sha256 |

三个fuzz的实际执行量、时长和末尾PASS以各log为准；fuzz预算均为30秒。新增缓存fuzz最终执行1,287,204次，session turn fuzz执行205,332次；这不意味着输入空间已穷尽。

全仓16个测试跳过包括：未启用Devin live测试；4个仅供子进程调用的plugin helper；缺少TLS抓包代理；6个缺少实际签名样本/catalog的测试；4个需显式PostgreSQL环境的测试。没有新增产品测试被跳过。完整名称、原因和两个race跳过项见 `checks/accepted/selection-review.md` 与 `selection-audit-details.json`。

`checks/accepted-source-integrity.json` 验证实际执行时的Go源码/测试和模块文件与冻结输入相同。最终交付另记录文档更新后的manifest，文档不被冒称为之前构建的输入。
