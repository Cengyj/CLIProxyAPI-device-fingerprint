# Codex 指纹收敛面板

本分支基于 CLIProxyAPI v8.1.25。全局配置与单凭证编辑使用同一套 v8 管理接口。

- 在配置面板搜索“指纹收敛模式”，或打开 `/management.html#/config?field=codexDeviceIdentity`。确认差异后保存，配置路径为 `oauth.providers.codex.fingerprint.mode`。
- 支持 `off`、`device`、`session` 和 `full`。全局缺省时关闭。适用的 Codex OAuth 凭证还可选择“跟随全局”。显式选择与全局同值仍保留覆盖，显式关闭始终优先。
- 只修改单凭证模式时，面板通过 `PATCH /v8/management/credentials/fields` 提交文件定位信息和 `codex_fingerprint.mode`，恢复继承时提交 JSON `null`。请保留管理接口的 `ETag` 和 `If-Match`。发生版本冲突时请重新打开核对。
- 配置重载后对新操作生效。旧版面板使用的 `identity-convergence` 和 `codex_convergence_mode` 与本版路径不同，升级前请备份配置并核对新面板的实际选择。

## 构建

使用 Bun、Git、curl、tar 和 shasum。从仓库根目录执行下列命令。验证环境使用 Bun 1.4.3。

```bash
bash web/codex-panel/build.sh
```

脚本在临时目录校验并解包官方 [Cli-Proxy-API-Management-Center](https://github.com/router-for-me/Cli-Proxy-API-Management-Center) v1.29.6 源码，应用 `management.patch` 和 `codexMode.ts`，按锁文件安装依赖，执行单元测试、lint、类型检查与构建。可以指定已下载的同版源码归档作为第一个参数，依赖仍需本地缓存或网络。

- 上游提交为 `34951f816c2f55b736616b24c2e8e5e14c7af3d4`。
- 归档 SHA-256 为 `af98c33637659e3524953479e47baaec8a5a34d8203e9d0afebbae6428856c7c`。
- 本地输出为 `web/codex-panel/dist/management.html`，含上游 MIT 许可。Git 忽略生成的 HTML。Docker 在独立阶段构建面板并嵌入 Go 二进制，发布前比对实际返回的页面与构建摘要。单独执行 Go 构建且没有本地 HTML 时继续使用原静态资源策略。
- 本分支的 Linux amd64 镜像滚动标签为 `panel-v8.1.25-amd64`，每次构建同时发布对应提交的独立标签。
