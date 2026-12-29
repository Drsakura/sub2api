# Drsakura/sub2api 发布与上游同步

该分支使用自己的 GitHub Releases 和 `ghcr.io/drsakura/sub2api`。旧上游发布工作流只在 `Wei-Shaw/sub2api` 中运行。不会发布到 Docker Hub、给上游建 PR、把 GitHub 密钥交给 VPS 或自动更新生产环境。

## 首次准备

1. 在 Fork 的 **Actions** 页面启用工作流。先看 `dev` 的 **Fork Linux release** 构建结果；没有触发时可在工作流合并至默认分支后选择分支手动预演。手动运行无论选择什么 ref 均不发布。
2. `dev` 测试通过后，审阅并合并至 `main`。建议为 `main` 与 `v*` 标签设置保护，仅允许可信发布者打标签，禁止移动和删除发布标签。**未合入这套工作流的旧提交仍包含上游发布逻辑，不能给旧提交或第三方分支打发布标签。**
3. GHCR 与 GitHub Releases 使用工作流的短时 `GITHUB_TOKEN`。仅发布 job 申请包和内容写权限。首次发布后检查包是否允许 VPS 拉取：公开仓库的 GHCR 包不一定公开，可以手动设为 Public 或在 VPS 使用只读包权限。此处无需 Docker Hub 账号。部署步骤见 [Compose 部署说明](../deploy/FORK.md)。

## 强烈建议首次发版前配置签名

管理员在可信环境离线生成未加密的 Ed25519 PKCS#8 PEM 私钥（OpenSSL 3），保存在仓库之外，文件权限仅限本人。以下命令只输出**公钥**，不要把私钥发给其他人或提交到 Git。

```sh
umask 077
mkdir -m 700 "$HOME/sub2api-signing" && cd "$HOME/sub2api-signing" || exit 1
openssl genpkey -algorithm Ed25519 -out update.pem
openssl pkey -in update.pem -pubout -outform DER | tail -c 32 | openssl base64 -A
printf '\n'
```

- 在本 Fork 的 **Settings → Secrets and variables → Actions → Secrets** 中把完整 PEM（包含首尾行）存为 `UPDATE_SIGNING_KEY_PEM`。只在受信任的发布步骤读取；勿配置成明文 variable。可在签名文件所在目录执行 `gh secret set UPDATE_SIGNING_KEY_PEM -R Drsakura/sub2api < update.pem`，无需显示私钥。
- 把输出的 32 字节原始公钥的标准 Base64 放在 **VPS 运行时**的 `UPDATE_ED25519_PUBLIC_KEY`。不要使用 PEM、DER 全文或私钥。保留离线备份，并确保服务端与签名端的密钥一致。
- 未提供私钥时工作流会警告并仅发布 SHA-256 校验文件；这不能验证发布者身份。配置了公钥的服务会拒绝未签名或签名不符的发布（含在线回退），所以尽量从第一版起保持签名连续。

## 一次发布

`dev` 推送仅构建预演，不发布。GitHub 上确认 `main` 对应提交通过审查后，使用递增的独立 `vX.Y.Z` 标签；示例版本仅示意，**每次发版需要人工确认**：

```sh
git fetch origin main --no-tags
git log -1 --oneline origin/main
# 确认输出就是要发布的提交，再执行下面两行
git tag -a v1.0.0 origin/main -m 'First fork release'
git push origin refs/tags/v1.0.0
```

不要 `git push --tags` 或复制上游标签。发布版本由标签注入，保留上游 `backend/cmd/server/VERSION` 便于合并。工作流只接受本仓库指向 `main` 当前提交的新数字标签；不允许覆盖、倒退或使用 `-rc` 标签发布。流程如下：

1. 构建一次前端，按 amd64 和 arm64 分别在原生 Linux runner 测试、编译、打包并启动容器做版本检查。
2. 发布 job 复用两个已测试归档里的程序构建多架构镜像，不重新编译。版本镜像为 `ghcr.io/drsakura/sub2api:v1.0.0`。
3. 生成 GitHub Release 和更新日志，附 `sub2api_1.0.0_linux_amd64.tar.gz`、`sub2api_1.0.0_linux_arm64.tar.gz`、`checksums.txt`，以及配置签名时的 `checksums.txt.sig`（原始 64 字节）。随后更新镜像 `latest`；部署建议固定具体版本。
4. 检查 Release 附件、GHCR 版本、签名和日志，再从测试实例后台执行更新，验证重建容器后版本和业务正常，最后安排生产更新。数据库迁移需另行备份并检查回退兼容性；替换二进制不等于还原数据库。失败后先检查已生成的 Release、草稿与镜像，不要覆盖历史版本；如已有部分发布，排查后用新版本号发布。

## 上游同步（可选）

在 Fork 的 **Settings → Actions → General** 允许 Actions 创建 PR，保留 `dev` 分支。默认关闭定时同步；在 Actions 仓库 **Variables** 中设置 `ENABLE_UPSTREAM_SYNC=true`，合并至默认分支后每周二 UTC 05:37 检查一次。也可从 `main` 手动运行 **Propose upstream stable release**。

只读取上游最新稳定数字标签。尚未合入时，创建本仓库的 `sync/upstream-vX.Y.Z` 分支并向 `dev` 发起草稿 PR，保留本 Fork 工作流；不执行上游构建脚本、不自动合并或打标签。相同版本已建过 PR（含关闭）不重复创建。请单独审查上游工作流变化、数据库迁移、授权模块和更新器；处理冲突时保留 Fork 的版本来源及签名检查。使用 **merge commit** 保留上游历史，勿 squash。机器人创建的 PR 可能不会自动触发其他工作流；请检查 CI 实际状态，必要时人工触发预演，再将验证过的改动从 `dev` 合入 `main`。
