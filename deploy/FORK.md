# Debian 13 · 在现有 Docker Compose 中切换到 Drsakura 版

适用于单实例 Linux amd64、arm64。**第一次需要切换镜像；以后日常更新仍在原后台完成。** 后台更新替换的是包含前端的程序，不是 Docker 镜像。基础系统、证书、备份工具或镜像内其他资源变化时，单独安排镜像切换。不要挂载 Docker socket、开启 privileged 或为了在线更新让应用以 root 运行。

## 已经用本分支部署，日常怎么更新

如果当前运行的是本分支镜像且已启用持久更新，纯前后端改动发布为新正式版本后，在管理员后台检查更新，核对版本后更新并重启。无需修改镜像标签或重新初始化。此时 Compose 显示的镜像标签仍是基线版本，实际程序版本以重启后的后台为准。只改了本地源码或推送开发分支不会触发后台更新。修改供应商环境变量时需用原 Compose 参数重新创建应用容器，普通重启不会读取新的环境变量。

实机验收建议用独立测试分组，记录更新前的程序版本、账号数和余额。更新后核对健康检查、后台版本和原账号，再按需验证以下项目。

1. WorkBuddy 登录后等到最初的登录窗口结束，在登录成功后 10 分钟内保存。再次绑定相同池应提示已绑定，账号数不增加。
2. 用 Accio 测试账号分别发一次普通请求和流式请求，对照响应中的 usage、网关用量日志和供应商账单。只有上游总量恰好等于输入、候选输出和推理之和时，才把单列的推理量补进输出。没有可靠用量时不能据此确认计费准确。
3. 仅用可丢弃的测试账号验证删除。核对对应授权文件已清理、其他账号仍能调用。不要把真实密钥或授权文件内容贴入日志。

## 切换前

1. 确认 [Fork 发布页](https://github.com/Drsakura/sub2api/releases) 已有目标正式版本，且 VPS 能拉取对应的 `ghcr.io/drsakura/sub2api:vX.Y.Z`。不要用官方镜像或浮动的 `latest` 来测试持久性。首次使用前核对部署版本与现有数据库兼容。
2. 计划维护窗口；备份现有 Compose、环境文件、配置、应用数据、JWT/TOTP 密钥以及 PostgreSQL，并验证恢复步骤。**程序回退不回滚数据库迁移**。记录原镜像的精确版本或摘要。已有账号、分组、数据卷和密钥不重新初始化。
3. 仅把本目录的 `docker-compose.fork.yml` 加到原项目中，保留项目名、项目目录、`--env-file`、原有 `-f` 顺序和所有原始配置。下面假设原部署使用 `docker-compose.local.yml` 且服务名为 `sub2api`；使用 `docker-compose.yml` 的部署只替换命令中第一个文件名。不要叠加在已经自行构建同名服务的 `build:` 配置上。
4. 在原项目 `.env` 追加 `SUB2API_FORK_TAG=vX.Y.Z`，用真实发布标签替换 `vX.Y.Z`。如使用签名校验，`UPDATE_ED25519_PUBLIC_KEY` 填通过可信途径确认的 32 字节 Ed25519 公钥的标准 Base64；不要填私钥。`SUB2API_MANAGED_ACCIO_`、`SUB2API_MANAGED_WORKBUDDY_` 前缀下的 `URL`、`ADMIN_KEY`、`AUTH_HOSTS` 只为受信的授权服务预留，未配置可留空。保护环境文件，不在工单中粘贴展开的配置。

发布维护见 [GitHub Actions 与更新签名](../docs/fork-release.md)。账号接入见 [Accio Team / WorkBuddy 配置](../docs/managed-providers.md)。两个供应商都默认关闭，不影响其他账号。

## 首次部署

在现有项目目录执行。若 `ps` 不是现有实例，立即停止并核对参数。

```sh
dc() { docker compose -f docker-compose.local.yml -f docker-compose.fork.yml "$@"; }
dc config -q
dc ps
dc config --images
dc pull sub2api
dc up -d --no-deps --pull never sub2api
dc ps sub2api
dc exec -T --user 1000:1000 sub2api sh -c 'test -w /app/runtime && readlink /proc/1/exe'
```

待服务健康后，启动路径应为 `/app/runtime/<摘要>/sub2api`，不是 `/app/sub2api`。登录确认版本、账号及分组。该覆盖文件只修改应用服务，**不替换 PostgreSQL、Redis 或已有 `/app/data` 挂载**。以后每次操作都要带同一个覆盖文件，重新登录终端后需重新定义 `dc`。不要运行 `down -v`。

## 不能从镜像仓库拉取时

在 Linux 服务器上下载对应架构的**完整镜像**。先在 GitHub 发布页核对版本及摘要。以下示例只会载入本地镜像，不会重建或启动服务。`tag` 必须和 `.env` 的 `SUB2API_FORK_TAG` 相同。

```bash
(
  set -euo pipefail
  tag=v1.0.0
  case "$(uname -m)" in x86_64) arch=amd64;; aarch64|arm64) arch=arm64;; *) exit 1;; esac
  name="sub2api-docker_${tag#v}_linux_${arch}.tar.gz"
  url="https://github.com/Drsakura/sub2api/releases/download/$tag"
  cd "$(mktemp -d)"
  curl -fL --retry 3 -o "$name" "$url/$name"
  curl -fL --retry 3 -o checksums.txt "$url/checksums.txt"
  awk -v f="$name" '$2==f {print}' checksums.txt | sha256sum --check --strict -
  docker load -i "$name"
  docker run --rm --pull never "ghcr.io/drsakura/sub2api:$tag" -version
)
```

确认输出版本正确，再按上面的首次部署步骤操作，跳过 `dc pull sub2api`。`sub2api_` 开头的普通归档只含可执行文件，**不能**用于 `docker load`。校验和用于检测文件损坏，不能代替可信的发布签名。

## 更新和恢复规则

| 操作 | 行为 |
| --- | --- |
| 后台检查、更新或选择历史版本 | 使用 fork 的发布包，遵循原有的重启/重载机制。保留当前基线下的本地 `sub2api.backup`，不自动操作数据。 |
| 重启、同镜像 `--force-recreate` | 沿用具名卷 `fork-runtime` 中已安装的版本，包括手动回退后的版本。不要将此可执行卷与任何不受信任的服务共享。 |
| 显式更改 `SUB2API_FORK_TAG`，再执行上面的 pull 和 up | 按镜像**内置程序的 SHA-256** 分目录。新摘要第一次运行使用镜像程序；切回旧摘要会恢复该目录上次使用的程序。相同二进制的镜像共用目录。旧目录不会自动清除。 |
| 替换中意外断电，当前程序缺失 | 如果同目录有上一次备份，先执行 `-version` 预检再恢复。无备份、发现异常链接或已有程序预检失败时停止启动，不擅自降级到不兼容的镜像版本。 |

运行程序由 UID/GID 1000:1000 持有，入口先处理目录权限再降权。卷须可写、可执行、支持同目录原子重命名，预留运行程序、上个版本、归档和解压临时文件的空间。不要让多个实例并发更新同一卷。保留运行卷与数据库的匹配备份。进程预检不代表数据库或业务完全可用。

**后台无法访问时**，先确认数据兼容性、备份并停止应用，再选择一种恢复方式。恢复操作只对当前基线生效，不会请求上游。若存在不兼容的数据库迁移，请先按备份恢复计划处理，不要仅切换程序。

```sh
dc stop sub2api
# 二选一，优先用上次在线更新前的本地备份：
dc run --rm --no-deps sub2api /app/sub2api --restore-backup
# 或强制用当前镜像内置的原始版本：
# dc run --rm --no-deps sub2api /app/sub2api --restore-image
# 只在恢复成功后启动：
dc up -d --no-deps --pull never sub2api
dc ps sub2api
```

恢复原官方部署时使用原始 Compose 参数与确切镜像版本，移除新增覆盖文件，不删除卷。上线前请在隔离环境验证：从较早的 Fork 镜像启动 → 后台升级 → 核对实际版本 → 同镜像重建 → 再核对版本 → 后台或离线回退；验证匿名访问无法触发更新。仓库根目录可用非 root 用户执行 `sh deploy/tests/docker-fork-runtime-test.sh` 做离线脚本回归，不涉及真实数据库或镜像。
