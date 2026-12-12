# 版本发布流程

将代码提交后，推送以 `v` 开头的三段或四段数字标签（如 `v26.12.12.2`），例如：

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

推送正式版本标签时，**Publish Go Releases** 在成功发布附件后使用内置
`GITHUB_TOKEN`（触发任务需要 `actions: write`）启动 `master` 上独立的 **Deploy**
工作流，自动填写 `expected_tag` 并部署全部已配置的目标。预发布和手动补发不会自动部署。
发布任务成功仅表示已提交部署请求，请在 **Deploy** 查看各服务器的更新结果。

手动重试时，在 **Actions → Deploy → Run workflow** 中选择 `master`。
建议将 `expected_tag` 填为本次正式版本。留空时使用当前 Latest。
工作流和每台服务器均会在更新前核对 Latest，若与预期不一致则停止更新。
工作流还会在更新后核对实际版本。

`online_targets` 留空会部署所有已配置的服务器，也可以填其中的 MagicDNS 名称，
多个名称用逗号分隔。填 `[]` 跳过部署。Deploy 不再构建分支或任意标签。

在仓库的 **Settings → Secrets and variables → Actions** 添加以下 Secrets。

| Secret | 值 |
| --- | --- |
| `GOTUN_DEPLOY_TARGETS` | 逗号分隔的 MagicDNS 名称，例如 `server-a,server-b` |
| `TS_OAUTH_CLIENT_ID` | Tailscale 联合 OIDC 身份的 Client ID |
| `TS_AUDIENCE` | 同一身份的 Audience |

工作流同步 `master` 中的 [`scripts/update.sh`](../scripts/update.sh) 到
`/data/gotun/update.sh`，校验 SHA256 后替换，内容不同时将原脚本备份为
`update.sh.old`。请确保该目录仅允许可信管理员修改。
目标机须能访问 GitHub Releases，并满足[一键更新](../README.md#一键更新linux--systemd)的依赖要求。
脚本固定重启 `gotun.service`。

在 Tailscale 中创建带 `tag:ssh-admin`、拥有 **Auth Keys → Write** 权限的
GitHub Actions 联合 OIDC 身份。对本仓库，Subject 填
`repo:0990/gotun:ref:refs/heads/master`，将 `workflow_ref` 设为
`0990/gotun/.github/workflows/deploy.yml@refs/heads/master`，将 `event_name`
设为 `workflow_dispatch`。目标主机须启用
Tailscale SSH。tailnet 策略需要允许该标签访问目标的 TCP 22，并用 SSH
`accept` 规则授权对应的登录用户。

GitHub 托管 runner 通过 OIDC 临时加入 tailnet，以 root 身份通过 Tailscale SSH
执行 `cd /data/gotun && bash ./update.sh`。服务器自行下载对应架构的压缩包，
校验 SHA256 和二进制版本，备份到 `gotun.old`，重启并检查服务。启动检查失败时尝试回滚。

远端脚本运行 3 分钟后会收到终止信号，另留 90 秒用于清理和回滚。每台服务器的
SSH 调用限时 5 分钟。单台失败后继续部署其余目标，任一失败都会使工作流失败。
若 SSH 断开或超时，请先在该机核对 `/data/gotun/gotun -version` 和
`systemctl status gotun`，再按需单独重试。

Actions 日志中的 `部署目标 #N` 对应 `GOTUN_DEPLOY_TARGETS` 里从 1 开始的配置位置。
例如配置 `server-a,server-b` 时，单独部署 `server-b` 也会显示为 `部署目标 #2`。
配置中的 MagicDNS 名称在公开日志中会被遮盖。失败时查看该目标的最后一条阶段日志。

[Tailscale GitHub Action](https://tailscale.com/docs/integrations/github/github-action) ·
[Tailscale SSH](https://tailscale.com/docs/features/tailscale-ssh)
