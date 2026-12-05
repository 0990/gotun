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
`ref`（分支或标签）。`online_targets` 默认是 `["HK","SG"]`，填 `["HK"]` 只更新
HK，填 `[]` 只构建 Linux amd64 二进制。

在仓库的 **Settings → Secrets and variables → Actions** 添加以下 Secrets。

| Secret | 值 |
| --- | --- |
| `GOTUN_DEPLOY_TARGETS` | 部署目标配置，见下方 JSON |
| `TS_OAUTH_CLIENT_ID` | Tailscale 联合 OIDC 身份的 Client ID |
| `TS_AUDIENCE` | 同一身份的 Audience |

```json
{
  "HK": { "host": "hk.example.ts.net" },
  "SG": { "host": "sg.example.ts.net" },
  "SG_TEST": {
    "host": "sg.example.ts.net",
    "user": "root",
    "service": "gotun-test.service",
    "install_dir": "/data/gotun-test"
  }
}
```

将示例主机名替换为目标机器的 MagicDNS 名称或 Tailscale IP。每个目标的
`user`、`service`、`install_dir` 分别默认是 `root`、`gotun.service`、
`/data/gotun`。自定义实例的 systemd 单元应运行该安装目录下已有的 `gotun`
二进制。登录用户需要能写入安装目录并执行 systemd 重启。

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

[Tailscale GitHub Action](https://tailscale.com/docs/integrations/github/github-action) ·
[Tailscale SSH](https://tailscale.com/docs/features/tailscale-ssh)
