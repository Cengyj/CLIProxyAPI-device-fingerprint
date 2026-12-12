# Codex 指纹收敛面板

这是当前 CLIProxyAPI 8.1.22 自定义版的管理面板。它沿用管理中心的配置草稿、保存确认、凭证编辑器和七种界面语言。服务端根据凭证分类与实际请求通道决定是否应用设备映射。面板不会改变 TLS、产品头、网络设置或模型策略。

## 使用

- 在「配置面板」搜索「指纹收敛模式」，或进入「高级与实验 → OAuth 提供商行为 → Codex」。切换后点「保存更改」，复核差异并确认。也可以打开 `/management.html#/config?field=codexDeviceIdentity`。
- 在「认证文件 → 查看与编辑」中选择「跟随全局」「单独开启」「单独关闭」并保存。跟随项显示当前全局值。打开编辑器、切回窗口和展开选项时会刷新，同站点的可视化面板也会通知其他窗口重新读取。读取失败时显示「状态未知」，其他字段仍可编辑。
- 开关只针对普通 Codex OAuth Responses。仅为外层带 OAuth 令牌且无 API Key 证据的 Codex 文件显示凭证选项。混合凭证选择 SIWC 通道时不会生效。凭证设置优先于全局默认值。
- 全局默认关闭。全局选项只编辑 `oauth.providers.codex.identity-convergence.mode`，保留已有的 `installation-id`。该设置和「禁用请求伪装」相互独立。

```yaml
oauth:
  providers:
    codex:
      identity-convergence:
        mode: device
```

## 保存与生效

全局沿用 v8 可视化表单的局部更新流程。单独切换凭证模式时，`PATCH /v8/management/credentials/fields` 只传文件名和 `codex_convergence_mode`。开启写入 `device`，关闭写入 `off`，跟随全局写入 JSON `null`。8.1.22 文件中可以保留该空值，运行时按继承处理。已有非法值需要主动重新选择，不会在修改其他字段时被改写。

全局可视化保存会带上确认预览时的配置版本，并核对回读结果。若配置已变化，检查差异后再提交。选择「跟随全局」前会再次核对当前默认值，读取失败或状态变化时不会提交这次修改。

本项目 v8 服务为可编辑的 Codex 凭证返回文件版本。修改凭证模式时，面板通过 `If-Match` 提交该版本，服务在单凭证写入锁内核对。文件变化或令牌刷新可能触发 412，此时请重新打开凭证。保存成功后如读取中断，可点「重新核对」，只读取结果，不重发写入。若继续编辑，下一次保存会按新草稿处理。

并发保护针对通过同一实例提交且带版本条件的请求，无法锁定直接改文件的外部进程。仅部署 HTML 或代理移除版本标记时，凭证编辑回退到保存前读取比对，仍存在两次请求之间的竞态。反向代理应保留 `ETag` 和 `If-Match`，并禁用管理接口缓存。

两级设置均可热更新。全局保存成功与执行器收到新配置之间有短暂延迟。已开始的请求不追溯修改。实际模式变化后请新开 WebSocket 会话并传完整上下文，继续携带旧的 `previous_response_id` 可能得到 `previous_response_not_found`。

## 构建

使用 Bun、Git、curl、tar 和 shasum。从仓库根目录执行下列命令。验证环境使用 Bun 1.4.3。

```bash
bash web/codex-panel/build.sh
```

脚本在临时目录校验并解包官方 [Cli-Proxy-API-Management-Center](https://github.com/router-for-me/Cli-Proxy-API-Management-Center) v1.29.6 源码，应用 `management.patch` 和 `codexMode.ts`，按锁文件安装依赖，执行单元测试、lint、类型检查与构建。可以指定已下载的同版源码归档作为第一个参数，依赖仍需本地缓存或网络。

- 上游提交为 `34951f816c2f55b736616b24c2e8e5e14c7af3d4`。
- 归档 SHA-256 为 `af98c33637659e3524953479e47baaec8a5a34d8203e9d0afebbae6428856c7c`。
- 本地输出为 `web/codex-panel/dist/management.html`，含上游 MIT 许可。产物由 Git 忽略。Dockerfile 在独立阶段构建面板，仅将最终单页复制至镜像的 `/CLIProxyAPI/panel/management.html`。普通 Go 构建沿用原有静态文件策略。

## 镜像部署与回退

1. 使用本仓库的 `ghcr.io/cengyj/cli-proxy-api:latest-amd64` 时，在 Compose 目录执行 `docker compose pull` 和 `docker compose up -d --force-recreate`，随后强制刷新 `/management.html`。更换镜像只需重建一次。模式切换支持热更新。
2. 默认面板随镜像更新。保留 `/CLIProxyAPI/static` 挂载即可，镜像不会改写其中的页面。内置页面跳过上游面板更新器。`management.disable-control-panel: true` 和集群模式仍会关闭管理页面。
3. 若显式设置 `MANAGEMENT_STATIC_PATH` 或其他 GitHub 面板仓库，仍使用原有静态文件及更新策略。需要手动管理时，可将前者指向 `/CLIProxyAPI/static` 并设置 `management.disable-auto-update-panel: true`。使用独立二进制时也可以手动部署构建出的单页。
4. 要完全关闭收敛，先关闭全局，再把所有单独开启的凭证改为「跟随全局」或「关闭」。重新建立相关 WebSocket 会话。仅更换页面不会清除已保存的模式。
5. 要撤回本次面板发布，可切换到先前的镜像标签并重建容器。服务端的凭证版本检查只在 v8 请求携带凭证模式和版本条件时执行。
