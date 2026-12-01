# 本轮检查、失败及未运行边界

原始记录在 `/Users/ceng/Downloads/CPA-session-full-review-20261130/checks`，完整机器摘要为 `summary.json`。可用 `python3 docs/codex-device-audit/revalidation/summarize_checks.py /Users/ceng/Downloads/CPA-session-full-review-20261130` 重建摘要。该脚本保留失败和 skip，不只统计最后一次成功。

| 检查 | 起点/中间结果 | 最终结果 |
|---|---|---|
| 全仓 `go test -mod=readonly -count=1 ./...` | 冻结起点 109 包通过、1 包失败、28 包无测试；失败为现有 `TestCodexSessionPersonalBearerPlanOnWire` 的 session/full 子项 | 110 包通过、28 包无测试，31,892 个含子项测试通过；16 个 skip |
| 原 `commercial/verify.sh` | 中间候选的 full、device、barriers、race、race-auth、fuzz、vet、build 均通过；在无 `.git` 的源码快照执行 `git diff --check` 返回129 | 在真实 CPA 仓库、与最终冻结源码一致的 Go/模块文件上执行，九项退出码均为0 |
| 新 Chat 同步/流式接收端 | 六组三轮样本在冻结起点均无法维持 T；早期单次删除缓存项的修复仍遗漏重复键和 user 字段 | 最终18轮通过，缓存及独立 request ID 保留；单独 race 通过 |
| 新并发 WS 探针 | 先后出现测试误读 response envelope、同一可变 Auth 指针被夹具并发共享 | 按真实 Manager 的每次选择 snapshot 边界修正夹具，两版 race 各重复3次通过；原始失败均保留 |
| 新 Chat 来源 fuzz | 新增测试 | 15秒配置，135,266次，2 workers，通过 |
| 既有 session 载体 fuzz | 178,041次，30秒配置，通过 | helper 载体路径未在本轮改写，结合最终相关 race 保持保护 |
| 既有 device payload fuzz | — | 最终商业脚本30秒配置，234,145次，通过 |
| 全仓 `go vet ./...` | 2项告警 | 与起点相同的2项告警；受影响包的商业脚本 vet 通过 |
| 隔离服务、主矩阵、管理与边界 | 本轮重新运行 | 最终均通过，没有最终运行超时 |

全仓 vet 的两项原有告警，相关源码未修改：

- `internal/pluginhost/host_test.go:1684`：把含 `sync.Once` 的锁值赋给 `_`。
- `internal/translator/interactions/claude/interactions_claude_response.go:237`：不可达代码。

最终全仓执行的16个 skip 与起点一致，详见 `summary.json`：包括需要真实环境的 Devin 状态、Claude TLS ClientHello 捕获、原生签名样本、Postgres 配置/并发测试，以及仅供子进程调用的四个 plugin helper。28个 package skip 表示没有测试文件。不能把这些记作已验证的真实外部系统。矩阵的独立 Postgres 仅用于运行参考项目，不等价于执行 CPA 的这些 Postgres 集成测试。

矩阵离线分析器另遇 Python 3.9 不支持 `zip(strict=True)`。修复为显式等长断言后完整分析通过，原失败在 `matrix/final-analyze-python39-before.log`；未改原始接收记录。

最终商业检查使用 `GOFLAGS=-p=2 GOPROXY=off GOMAXPROCS=2`，Go 1.27.1 darwin/arm64。起点全仓使用 `-p 2 -count=1 -timeout=4m`。本轮修改没有扩展共享会话、认证或其他 provider 的生产代码；既有共享层的非 Codex 拦截回归及全仓测试保持通过。

最终本机可执行文件保留在 `/Users/ceng/Downloads/CPA-session-full-review-20261130/bin/cli-proxy-api`，SHA-256 为 `337d685bfe980d4c292947bf60789732947cb3f45e2af6f7590c0fdd3465f886`。构建源为 `candidate-final/`，命令为：

```sh
GOPROXY=off GOMAXPROCS=2 go build -p 2 -mod=readonly -trimpath -buildvcs=false \
  -o /Users/ceng/Downloads/CPA-session-full-review-20261130/bin/cli-proxy-api ./cmd/server
```

Linux 服务及接收探针使用各自文档列出的参数，剥离符号与否导致不同 SHA，不能仅凭 HEAD 或版本名认定是同一个运行程序。本轮没有执行提交、推送或发布。
