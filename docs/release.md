# 版本发布流程

将代码提交后，推送 `v主版本.次版本.补丁版本` 格式的标签，例如：

```sh
git tag -a v0.3.5 -m "发布 v0.3.5"
git push --atomic origin master refs/tags/v0.3.5
```

`.github/workflows/release.yml` 会自动执行测试，按标签对应的 `go.mod` 配置 Go，编译以下 7 种组合：

| 系统 | 架构 | 附件格式 |
| --- | --- | --- |
| Linux | 386、amd64、arm64 | `.tar.gz` |
| Windows | 386、amd64 | `.zip` |
| macOS | amd64、arm64 | `.tar.gz` |

所有平台构建成功后，工作流自动创建并发布 GitHub Release，上传压缩包、各压缩包的 `.md5` 文件和汇总的 `SHA256SUMS`，无需手动创建草稿。压缩包名称保持 `gotun-版本-系统-架构`，二进制的 `-version` 输出与标签一致。

正式版本标记为 Latest；包含预发布后缀的标签（如 `v0.4.0-rc.1`）发布为预发布版本，不覆盖 Latest。任一测试或构建失败，都不会进入 Release 发布步骤。

已推送的旧标签不会因工作流更新而自动补发。在 Actions → Publish Go Releases → Run workflow 中选择 `master`，填写现有标签即可补发；补发同样检出该标签的源码。失败后可以重跑，已有 Release 会补充或更新同名附件。若仓库启用了不可变 Release，已公开的附件应通过新版本修复。

工作流使用内置 `GITHUB_TOKEN`，仅发布任务拥有 `contents: write` 权限，不需要新增个人访问令牌。Docker 镜像仍由独立的标签工作流发布。

## 通过 Tailscale SSH 部署

在 **Actions → Deploy → Run workflow** 中用 `master` 上的工作流，填写要构建的
`ref`（分支或标签）。`online_targets` 留空会部署所有已配置的服务器。
也可以填其中的 MagicDNS 名称，多个名称用逗号分隔。填 `[]` 只构建 Linux amd64 二进制。

在仓库的 **Settings → Secrets and variables → Actions** 添加以下 Secrets。

| Secret | 值 |
| --- | --- |
| `GOTUN_DEPLOY_TARGETS` | 逗号分隔的 MagicDNS 名称，例如 `server-a,server-b` |
| `TS_OAUTH_CLIENT_ID` | Tailscale 联合 OIDC 身份的 Client ID |
| `TS_AUDIENCE` | 同一身份的 Audience |

工作流以 `root` 登录，更新 `/data/gotun/gotun`，默认重启 `gotun.service`。
如果该二进制由其他 systemd 服务运行，可在启动工作流时填写 `service`。

在 Tailscale 中创建带 `tag:ssh-admin`、拥有 **Auth Keys → Write** 权限的
GitHub Actions 联合 OIDC 身份。对本仓库，Subject 填
`repo:0990/gotun:ref:refs/heads/master`，将 `workflow_ref` 设为
`0990/gotun/.github/workflows/deploy.yml@refs/heads/master`，将 `event_name`
设为 `workflow_dispatch`。目标主机须启用
Tailscale SSH。tailnet 策略需要允许该标签访问目标的 TCP 22，并用 SSH
`accept` 规则授权对应的登录用户。

GitHub 托管 runner 通过 OIDC 临时加入 tailnet，再用 `tailscale ssh` 上传
二进制。部署会校验 SHA256、备份旧二进制到 `gotun.old`，然后重启并检查所配置的
服务。启动检查失败时会尝试恢复旧二进制并重启。

Actions 日志中的 `部署目标 #N` 对应 `GOTUN_DEPLOY_TARGETS` 里从 1 开始的配置位置。
例如配置 `server-a,server-b` 时，单独部署 `server-b` 也会显示为 `部署目标 #2`。
配置中的 MagicDNS 名称在公开日志中会被遮盖。失败时查看该目标的最后一条阶段日志。
如果最后只显示「正在建立 SSH 连接并启动远端部署脚本」，表示日志尚未收到远端输出。
如果重启或健康检查失败，日志会在回滚前尝试记录 systemd 的服务状态和进程退出信息。

[Tailscale GitHub Action](https://tailscale.com/docs/integrations/github/github-action) ·
[Tailscale SSH](https://tailscale.com/docs/features/tailscale-ssh)
