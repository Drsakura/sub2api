# 账号管理 → 添加账号 → Accio Team / WorkBuddy

这是 Drsakura 分支的两个原生入口。均复用 OpenAI 分组、账号调度和 Chat Completions 通道，不增加独立管理网页，不部署 Magpie。配置在服务器完成一次，之后在原面板点击网页授权，管理员确认账号名和分组后保存。默认不加入任何组。未获授权时不要启用；以下是参考配置，不代表供应商保证这些接口可用。

## 共用设置

1. [切换到 Fork 镜像](../deploy/FORK.md)。内置适配器与主程序一起打包更新，以下地址以官方 Compose **容器内** 8080 为准。若使用非默认监听端口或监听地址，先确认容器内对 `127.0.0.1` 的可达性。
2. 只启用需要的平台。各自使用 `openssl rand -hex 32` 生成不同的 `ADMIN_KEY`，只在服务器私密环境文件中保存，不作为 Sub2API 下游 Key；保护文件权限，勿上传到仓库、聊天或分享完整 `docker compose config`。管理调用必须是当前登录的 JWT 管理员，链接只允许指定 HTTPS 主机；回环内部请求另校验密钥和连接来源。公网反向代理应禁止 `/api/v1/internal/managed/`，回调路径单独放行。
3. 使用内置适配器需要**已有策略允许回环 HTTP 和私有上游**。严格 HTTPS/白名单部署请使用策略允许的私有 HTTPS 适配器，不要为了启用而降低全局防护。修改环境后使用原项目与覆盖文件重新创建应用容器，不需要重建数据库。

## WorkBuddy：一个实例对应一个池

已有的 WorkBuddy2API Panel 要能从 Sub2API 容器经私网访问。不要把管理面板暴露到公网；如使用不同 Compose 项目，可只让两个应用加入同一专用 Docker 网络。请先确认面板支持下列接口，且已设置强 `api_key`（至少 16 字符，不得为空或使用示例值）。面板登录成功可能会恢复原账号、签到、激活国际版或启动试用，**确认接受后**再启用 `ALLOW_PANEL_LOGIN`。这些操作发生在上游登录时，不是点击 Sub2API 最终保存时；关窗或取消不会撤销已发生的动作。

```dotenv
SUB2API_MANAGED_WORKBUDDY_URL=http://127.0.0.1:8080/api/v1/internal/managed/workbuddy
SUB2API_MANAGED_WORKBUDDY_ADMIN_KEY=
SUB2API_MANAGED_WORKBUDDY_PANEL_URL=http://wb2api:7863
SUB2API_MANAGED_WORKBUDDY_PANEL_KEY=
SUB2API_MANAGED_WORKBUDDY_REALM=cn
SUB2API_MANAGED_WORKBUDDY_AUTH_HOSTS=www.codebuddy.cn
SUB2API_MANAGED_WORKBUDDY_ALLOW_PANEL_LOGIN=false
```

`PANEL_KEY` 是已有面板的服务密钥；`PANEL_URL` 是根地址，不带 `/v1`。`REALM` 为 `cn` 或 `global`。授权主机示例并非服务承诺，按已核实的厂商授权页填写精确域名，可逗号分隔，不用通配符。服务仅调用面板的 `POST /panel/api/login/start`、`GET /panel/api/login/poll`、`GET /v1/models`、`POST /v1/chat/completions`，不读取登录文件。

**一个 WorkBuddy 池只绑定一次。** 单实例部署会拒绝同一绑定密钥的重复创建，停用账号也算已绑定。已有重复账号不会被自动合并。内置桥接登录成功后有约 10 分钟保存时间，刷新页面或服务重启后需重新授权。 面板按整个池调度，绑定密钥与面板地址、密钥和区域相关；修改这些配置后需重新授权。需要精确限制单个身份时，使用只含一个授权账号的专用实例。Sub2API 的禁用仅停止这条路由，不会注销上游账号。

## Accio Team：指定团队，禁止个人回退

此适配器为实验性实现，依照已有 Team 插件的数据格式独立编写。**需要获准的公共 OAuth 客户端 ID、支持 PKCE S256 的精确 HTTPS 回调、有效团队 ID 及模型使用权限**。积分和桌面登录并不能证明已具备这些权限。没有合适授权时保持关闭，不要使用其他客户端身份、导入 Cookie 或复制本机登录文件。服务不会尝试绕过供应商拒绝。

```dotenv
SUB2API_MANAGED_ACCIO_URL=http://127.0.0.1:8080/api/v1/internal/managed/accio
SUB2API_MANAGED_ACCIO_ADMIN_KEY=
SUB2API_MANAGED_ACCIO_AUTH_HOSTS=www.accio-ai.com
SUB2API_MANAGED_ACCIO_REGION=cn
SUB2API_MANAGED_ACCIO_CLIENT_ID=
SUB2API_MANAGED_ACCIO_TEAM_ID=
SUB2API_MANAGED_ACCIO_CALLBACK=https://your-domain.example/api/v1/managed-providers/accio/callback
```

国际站选 `global` 和 `zh.accio.com`。回调域名改为本实例域名，代理不要记录回调的查询参数。仅在绑定的团队是 ACTIVE 且有模型可用时允许保存。模型目录为授权时快照，排除隐藏模型和自动路由。一个部署只指定一个团队。模型名或配置变化需重新授权，不支持在编辑页换绑。授权流程有效期 10 分钟，重启或热更新中断尚未完成的流程，重新发起即可。

账号数据库保存随机绑定密钥，授权文件以 AES-GCM 加密保存在持久化应用目录的 `managed-accio/`（默认 `/app/data/managed-accio`）。备份需同时保护数据库与文件，避免未经授权访问；仅复制数据库不能恢复。删除 Sub2API 账号不会撤销厂商授权，请在厂商侧单独撤销。启用内置桥接时，删除账号提交后会检查并清理已无引用的本地授权文件。账号创建失败后会等待 16 分钟再检查，允许原流程重试。该清理依赖进程内定时器，重启、续期锁、数据库故障或未进入创建步骤都可能留下文件。历史残留不会自动扫描，切勿直接清空授权目录。续期异常或残留锁时保持失败状态，重新授权，不盲目重试旧凭据。

## 验收与故障边界

先建隔离的 OpenAI 测试分组，禁用跨组回退。选择入口 → 网页授权 → 确认已授权标签和账号名 → 指定测试组 → 保存。检查可用模型与定价。批准消耗积分后再用测试分组的下游密钥做一次最小 Chat Completions 调用，核对所选账号、模型与上游团队实际扣费，再测试重建容器。列表或授权成功不代表模型一定能调用。此版本不显示实时积分；不支持在面板直接修改托管账号的上游地址、密钥、代理或复制账号。

需要外部适配器时，设置 `URL` 为私网服务根地址，`ADMIN_KEY` 为管理密钥，`AUTH_HOSTS` 为确切的授权域名。管理接口用独立 Bearer：`POST /managed/start {}` 返回 `flow_id,authorization_url,expires_in`；`GET /managed/status/{flow_id}` 返回 `status`（pending/ready/failed）和可选脱敏 `account_label`；`POST /managed/complete {flow_id}` 幂等返回独立的 `api_key` 及可选 `models` 字符串数组。推理调用只使用这个绑定 Key，不使用管理密钥。接口返回普通 JSON 对象；不要让管理接口接受来自浏览器指定的上游地址。
