# 本轮隔离服务回归

使用本轮冻结的 `baseline` 与最终 `candidate-final` 源码，分别串行执行现有 `service/run.sh` 的 scope、isolation、callers。六次最终配对运行全部通过，无失败或超时。审查前 `candidate` 的三次运行也通过，原始证据另行保留。每次都在 `--network none` 的临时容器中启动 CPA 和本地 TLS 接收端，使用合成文件 OAuth、实验 key 与容器内域名映射；没有改宿主 DNS、根证书或其他部署。

基线目录为 `/Users/ceng/Downloads/CPA-session-full-review-20261130/baseline`，最终候选为同级 `candidate-final`。均使用 Go 1.27.1、`CGO_ENABLED=0 GOOS=linux GOARCH=arm64`、`-trimpath -buildvcs=false -mod=readonly` 构建。三个 selector 的基线服务 SHA-256 均为 `78673392fb0afd1379bb553f8c0a6376af840cf79c4ab895e4c50b2a2c244e13`，最终候选均为 `5d57a0dc4a7c0fe9af502af8c5ed0e5e1e2ab69299d22204224cbdcacba29318`。审查前 `candidate` 的服务摘要为 `30c2831240228d9ab86fe08959982ba68787cd86eb41924fe2a66d682a0f85cb`；该证据不代表最终二进制。每次实际服务、探针和 Alpine 镜像摘要保存在对应 `build.sha256`。

| 实收与检查 | 每版数量 | 结果 |
|---|---:|---|
| 五份上游凭据交错，off/device/回滚 | 1,360 条 | 正确凭据、回执、所属父响应、call 和物理连接均通过。 |
| 两个调用方热重载 | 24 条 | 两把 key、各两个执行实例的工具交换通过。 |
| 四模式相同 session/thread/call_id，真实工具回复与 interrupt | 48 条 | 每模式四个所属 response 的合法 interrupt；跨连接引用被拒绝。session 下同 key 的两实例有相同 T，跨 key 不同；full 对外 S/T 相同，内部执行仍隔离。 |
| 三条非适格提供方路径及 OpenAI-compatible | 20 对 | 两版原始请求和响应逐值配对一致，只归一已验证的 Claude 请求 UUID、生成时间与临时源端口。 |
| 上传、同名替换成员、禁用、恢复、删除 | 5 个阶段 | 两版业务状态均为 200/200/400/200/400；禁用与删除阶段上游发送均为零，旧工具 WS 返回既有 1012 replay-required。Claude 文件哈希与 mtime 在各次运行内保持不变。 |

本轮基线已含 session/full，因此对两版都执行同一套收敛断言，且比较实际 S/T 字符串而非只比较计数。四模式调用方的实际 S/T 在两版完全相同。这组服务探针不是本轮新增公开身份缺陷的复现：旧声明/空值问题的 52 轮接收证据在 [identity.md](identity.md)，Chat 兼容入口修复另行记录。本组没有把“同名替换成员”当作“删除后同名重建”；后者需看专门注册生命周期用例。

完整本机证据在 `/Users/ceng/Downloads/CPA-session-full-review-20261130/service`。`baseline/` 与 `candidate-final/` 保留未改动的最终配对原始日志，`verified-final/` 保留脱敏压缩接收端记录和汇总，`verify-final.log` 是最终比较器结果。审查前 `candidate/`、`verified/` 和 `verify.log` 均保留。`probe-sources.json` 固定所用探针源码。用于分享的最终接收端证据为 `verified-final/`，不包含真实凭据。

从 CPA 根目录重跑，使用新的输出目录，避免覆盖旧证据：

```sh
for phase in scope isolation callers; do
  GOFLAGS=-p=2 GOPROXY=off sh docs/codex-device-audit/service/run.sh \
    "$SOURCE_SNAPSHOT" "$NEW_OUTPUT/$phase" "$phase"
done
python3 docs/codex-device-audit/revalidation/service_verify.py \
  "$BASELINE_OUTPUT" "$CANDIDATE_OUTPUT" "$NEW_VERIFIED_OUTPUT"
```

包括审查前版本在内的九次服务均已随探针结束退出，容器由 `--rm` 移除，流量已停止，无需再停止。手动重跑期间可在运行终端用 Ctrl-C 中止这一条 `docker run`；不要停止其他现有容器。
