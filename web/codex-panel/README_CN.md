# Codex 指纹收敛面板

这是当前 CLIProxyAPI 8.1.25 自定义版的管理面板。它沿用管理中心的配置草稿、保存确认、凭证编辑器和七种界面语言。服务端根据凭证分类与实际请求通道决定是否应用设备映射。面板不会改变 TLS、产品头、网络设置或模型策略。

## 使用

- 在「配置面板」搜索「指纹收敛模式」，或进入「高级与实验 → OAuth 提供商行为 → Codex」。在 Codex 分组首项（双列布局的左上方）选择「关闭 (off)」或「设备模式 (device)」，点「保存更改」，复核差异并确认。也可以打开 `/management.html#/config?field=codexDeviceIdentity`。
- 在「认证文件 → 查看与编辑」中，找到「排除模型」正上方的「指纹收敛模式」，选择「跟随全局」「关闭 (off)」或「设备模式 (device)」并保存。「跟随全局」同时显示当前默认值，例如「跟随全局 · 关闭 (off)」。打开编辑器、切回窗口或同站点面板保存全局模式或 YAML 时，编辑器会重新读取默认值并保留当前草稿。读取失败时，跟随选项显示「状态未知」。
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

全局沿用 v8 可视化表单的局部更新流程。单独切换凭证模式时，`PATCH /v8/management/credentials/fields` 只传文件名和 `codex_convergence_mode`。开启写入 `device`，关闭写入 `off`，跟随全局写入 JSON `null`。文件中可以保留该空值，运行时按继承处理。字符串忽略首尾空白和大小写，空字符串也表示继承。

v8 在保存普通 Codex OAuth 凭证时校验模式。布尔值、数字、对象、数组、未知字符串（包括 `"inherit"`）和重复的模式字段都会返回 400。字段编辑不支持把模式写成嵌套路径。校验失败时，同次编辑的其他字段也不会保存。通过 `POST /v8/management/credentials` 上传整个文件时同样校验，批量上传按文件处理，部分失败返回 207。直接在磁盘写入非法值会让该凭证关闭收敛，编辑其他字段不会自动改写它。重新选择「跟随全局」可清除覆盖。

全局可视化保存会带上确认预览时的配置版本，并核对回读结果。若配置已变化，检查差异后再提交。保存「跟随全局」前会再次核对当前默认值，读取失败或状态变化时不会提交这次修改。

本项目 v8 服务在 `GET /v8/management/credentials/download?name=…` 返回可编辑凭证的强 `ETag`。修改模式时，面板通过 `If-Match` 提交该版本。服务在单凭证写入锁内核对文件版本、凭证归属和待保存的内存记录。文件被替换、令牌刷新或文件监听器还未同步时可能返回 412。此时请重新打开凭证，核对最新内容。若持续出现 412，请检查文件是否有未被运行时完整保留的扩展数据。

面板保存后核对凭证归属、模式和同一草稿提交的字段。若回执丢失、服务返回 5xx 或回读中断，可点「重新核对」。此时草稿暂时锁定，只发读取请求。若凭证已变化，需重新打开。遇到明确的格式错误可直接调整草稿。

请配套部署前后端。反向代理应保留 `ETag` 和 `If-Match`，禁用管理接口缓存。未取得可用强版本时，面板禁止提交相应的可视化模式更改。缺少凭证版本不会阻止单独修改备注等其他字段。直接调用 v8 接口仍可省略条件头，省略后没有版本冲突保护。外部写文件的进程和多实例不受同一把写入锁约束。

模式已从服务端回读确认，但随后刷新面板配置或凭证列表失败时，页面会提示已保存并建议刷新，无需再次提交。只改一个凭证的模式不会改变凭证数量，因此只刷新列表。混合编辑继续通知侧栏刷新数量。切回窗口时，同一编辑器的聚焦与可见性事件共用正在进行的默认值读取。保存继承和收到其他标签页的全局变更通知时会发起新的核对。

两级设置均可热更新，切换模式不需要重启容器。全局保存成功与执行器收到新配置之间有短暂延迟。已开始的请求不追溯修改。实际模式变化后请新开 WebSocket 会话并传完整上下文，继续携带旧的 `previous_response_id` 可能得到 `previous_response_not_found`。

## 构建

使用 Bun、Git、curl、tar 和 shasum。从仓库根目录执行下列命令。本地面板版本为 `v1.29.6-codex.4`，验证环境使用 Bun 1.4.3。

```bash
bash web/codex-panel/build.sh
```

脚本在临时目录校验并解包官方 [Cli-Proxy-API-Management-Center](https://github.com/router-for-me/Cli-Proxy-API-Management-Center) v1.29.6 源码，应用 `management.patch` 和 `codexMode.ts`，按锁文件安装依赖，执行单元测试、lint、类型检查与构建。可以指定已下载的同版源码归档作为第一个参数，依赖仍需本地缓存或网络。

- 上游提交为 `34951f816c2f55b736616b24c2e8e5e14c7af3d4`。
- 归档 SHA-256 为 `af98c33637659e3524953479e47baaec8a5a34d8203e9d0afebbae6428856c7c`。
- 本地输出为 `web/codex-panel/dist/management.html`，含上游 MIT 许可。产物由 Git 忽略。Dockerfile 在独立阶段构建面板，仅将最终单页复制至镜像的 `/CLIProxyAPI/panel/management.html`。普通 Go 构建沿用原有静态文件策略。

## 镜像部署与回退

1. 确认目标镜像已包含所需面板版本后，使用本仓库的 `ghcr.io/cengyj/cli-proxy-api:latest-amd64` 时，在 Compose 目录执行 `docker compose pull` 和 `docker compose up -d --force-recreate`，随后强制刷新 `/management.html`。更换镜像只需重建一次。模式切换支持热更新。
2. 默认面板随镜像更新。保留 `/CLIProxyAPI/static` 挂载即可，镜像不会改写其中的页面。内置页面跳过上游面板更新器。`management.disable-control-panel: true` 和集群模式仍会关闭管理页面。
3. 若显式设置 `MANAGEMENT_STATIC_PATH` 或其他 GitHub 面板仓库，仍使用原有静态文件及更新策略。需要手动管理时，可将前者指向 `/CLIProxyAPI/static` 并设置 `management.disable-auto-update-panel: true`。使用独立二进制时也可以手动部署构建出的单页。
4. 要完全关闭收敛，先将全局改为「关闭 (off)」，再把所有显式指定「设备模式 (device)」的凭证改为「跟随全局」或「关闭 (off)」。重新建立相关 WebSocket 会话。仅更换页面不会清除已保存的模式。
5. 要撤回本次面板发布，可切换到先前的镜像标签并重建容器。服务端的凭证版本检查只在 v8 请求携带凭证模式和版本条件时执行。
