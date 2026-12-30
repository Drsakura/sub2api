# Sub2API 中文版

Sub2API 是一个自托管的 AI 接口网关。管理员在后台添加上游账号、划分模型分组，为不同应用分发独立的 API 密钥。客户端只需配置网关地址和自己的密钥，不需要保存上游账号凭据。

本仓库基于 [Wei-Shaw/sub2api](https://github.com/Wei-Shaw/sub2api) 独立维护，新增 **Accio Team 和 WorkBuddy 网页授权入口**，并为 Docker Compose 部署提供独立的版本发布、在线更新和回退机制。

[部署与迁移](deploy/FORK.md) · [账号接入](docs/managed-providers.md) · [版本发布与上游同步](docs/fork-release.md) · [查看已发布版本](https://github.com/Drsakura/sub2api/releases)

## 添加账号

通过 HTTPS 打开 **账号管理 → 添加账号**。首次在页面完成[接入设置](docs/managed-providers.md)，已有服务器适配器配置会继续生效。未授权时不会自动创建账号。

| 入口 | 接入前需要准备 | 调度范围 |
| --- | --- | --- |
| Accio Team | 获准使用的 OAuth 客户端、已登记的 HTTPS 回调地址、有效团队和模型权限 | 只使用指定的有效团队，不回退到个人空间 |
| WorkBuddy | 实验性网页登录，或已有私网 WorkBuddy2API 面板及其密钥 | 直连绑定单个账号，面板模式绑定整个池 |

1. 填写账号名称，选择供应商。第一次接入时填写页面要求的设置，点击**开始网页授权**。Accio 也可以只预设 `SUB2API_MANAGED_ACCIO_CLIENT_ID`，后台自动生成本站回调地址，仍需在供应商侧登记。
2. 在供应商页面完成登录，返回后台核对授权结果和模型。Accio 有多个有效团队时，选择要使用的团队。
3. 选择 OpenAI 兼容分组，设置并发数、优先级和倍率，再保存账号。未选分组时，系统不会自动加入默认组。
4. 用测试分组的密钥发起一次小额请求，核对实际使用的账号、模型和积分扣费，再开放给其他用户。

两个直连入口仍处于联调阶段，已有订阅积分不代表具有服务端调用权限。WorkBuddy2API 面板模式登录可能触发上游自动签到、激活或试用，启用前请先确认。

## 使用 Docker Compose 部署

**已有实例**：先备份数据库、应用数据和密钥，按[迁移指南](deploy/FORK.md)切换应用镜像。沿用原项目名、配置和数据卷，不要按新安装流程重新初始化。

**全新安装**：以下示例适用于 Linux 的 amd64 和 arm64 架构，需要 Docker 和 Compose 插件。先在[版本页](https://github.com/Drsakura/sub2api/releases)确认已有可用的正式版本和对应镜像。若尚未发布，请勿将开发分支当作正式镜像部署。

在空目录中执行以下命令，输入已发布的版本标签（含 `v`）：

```sh
read -r -p '版本标签：' tag
git clone --depth 1 --branch "$tag" https://github.com/Drsakura/sub2api.git
cd sub2api/deploy
umask 077
cp .env.example .env
printf '\nSUB2API_FORK_TAG=%s\n' "$tag" >> .env
mkdir -p data postgres_data redis_data
```

编辑 `.env`，将 `BIND_HOST` 设为 `127.0.0.1`，设置管理员邮箱和强密码。分别运行 `openssl rand -hex 32`，为 `POSTGRES_PASSWORD`、`REDIS_PASSWORD`、`JWT_SECRET` 和 `TOTP_ENCRYPTION_KEY` 生成不同的值。妥善备份这些密钥，升级时不要重新生成。

在同一目录检查配置并启动：

```sh
dc() { docker compose -f docker-compose.local.yml -f docker-compose.fork.yml "$@"; }
dc config -q && dc up -d
dc ps
curl -fsS http://127.0.0.1:8080/health
```

默认端口为 `8080`。在服务器本机访问 `http://127.0.0.1:8080`，远程管理请使用 SSH 隧道或 HTTPS 反向代理。健康检查只说明服务已启动，不代表上游账号可以调用模型。

## 在线更新与回退

后台从本仓库的正式版本检查更新。更新包必须通过 SHA-256 校验；配置发布公钥后，还会校验发布签名。

- **日常更新**：在后台查看更新日志并确认升级。前端和后端一起更新，使用同一基础镜像重建容器时保留已安装版本。
- **更换基础镜像**：系统依赖或镜像内资源变化时，按[部署说明](deploy/FORK.md)切换镜像。不同基础程序的更新记录相互独立。
- **恢复旧版**：后台可以回退程序版本。程序回退不会撤销数据库迁移，升级前应确认备份可恢复。

开发在 `dev` 分支进行。推送开发分支只触发构建和测试，正式发版需要审核后为 `main` 打版本标签。上游同步只提出合并请求，不会自动部署到服务器。

## 项目来源与许可

本分支由 Drsakura 独立维护，不代表上游项目或模型供应商。请只接入有权使用的账号，并遵守适用法律及供应商服务条款。

原项目著作权归 Wesley Liddick 所有（2026 年）。本项目采用 [GNU 宽通用公共许可证第 3 版或更高版本](LICENSE)。
