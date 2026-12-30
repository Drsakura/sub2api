# 账号管理 → 添加账号 → Accio Team / WorkBuddy

这是 Drsakura 分支的两个原生入口。均复用 OpenAI 分组、账号调度和 Chat Completions 通道，不增加独立管理网页，不部署 Magpie。首次接入可以在 HTTPS 管理后台完成。已有服务器适配器 URL 的实例继续沿用原配置。默认不加入任何组。未获授权时不要启用；以下是参考配置，不代表供应商保证这些接口可用。

## 在添加账号页面首次接入

适用于包含后台接入设置的新版本。v1.0.1 及更早版本仍需要下方完整的适配器配置。使用默认 Fork Compose 时，在线更新并重启即可使用新界面。请通过 HTTPS 打开后台，反向代理应保留原始 Host（含非默认端口）和 Origin，禁用对 OAuth 回调查询参数和请求体的日志记录，并对外拦截 `/api/v1/internal/managed/`。

### Accio 原生直连：只预设客户端 ID

没有配置 `SUB2API_MANAGED_ACCIO_URL`、也没有已保存的接入设置时，可以在原 Compose 项目的环境文件中只设置 `SUB2API_MANAGED_ACCIO_CLIENT_ID`，值为获准用于本站的公共 OAuth 客户端 ID。使用原项目参数、原镜像和原覆盖文件仅重建应用服务。**只在后台更新程序不会改变容器的环境变量。** 不想重建容器时，也可以直接在 HTTPS 后台首次输入该 ID。

1. 使用实际对外管理域名进入「账号管理 → 添加账号 → Accio Team」。页面提示服务器已配置客户端 ID 时，不再要求输入。默认中国站，国际站可在页面选择或预设 `SUB2API_MANAGED_ACCIO_REGION=global`。
2. 后端从经校验的管理站点生成 `https://你的管理域名/api/v1/managed-providers/accio/callback`。在供应商侧登记完全相同的地址（包括非默认端口）。配置了 `server.frontend_url` 或 `server.frontend_url_allowlist` 时，后台来源须匹配其中一个；否则要求 HTTPS Origin 与请求 Host 一致。不使用任意转发头拼接回调。若设置了 `SUB2API_MANAGED_ACCIO_CALLBACK`，它必须与自动生成的地址一致。
3. 不必预填团队编号。单个有效团队自动选用，有多个时由管理员选择。若指定 `SUB2API_MANAGED_ACCIO_TEAM_ID`，只允许该团队。没有团队权限不会回退到个人空间。

优先级：原有非空适配器 URL → 已加密保存的首次设置 → 服务器预设 → 后台手填。不要为尝试简化模式而清除正在使用的旧 URL 或删除数据。已有设置解密失败时会报错而不会自动覆盖。客户端 ID 是应用标识，不是密码、密钥或桌面登录凭据；配置该值不代表上游已批准服务器回调或模型权限。

### 在页面完成授权

1. 进入账号管理 → 添加账号，选择 Accio Team 或 WorkBuddy。只有已登录管理员可以提交首次配置。如果站点启用了敏感操作验证，还需通过二次验证。
2. Accio Team 选择站点，未预设时填写获准用于此站点的 OAuth 客户端 ID。在提供方登记界面显示的精确回调地址。完成网页授权后核对团队和模型。没有有效团队或没有可用模型时无法继续。
3. WorkBuddy 默认选择「直接网页登录（实验性）」。选择中国站或国际站，确认授权后在供应商页面登录，5 分钟内返回。服务器只轮询本次登录，读取个人账号和模型列表，不读取本地客户端文件。首次绑定后站点和接入方式固定。此模式仅供获准的个人账号测试，不支持企业自定义域名或中国站需要 Messages 协议的 Claude 模型。供应商可能拒绝第三方客户端，实际登录和模型权限以实测为准。请勿重复添加同一个直连账号。
4. 已有 WorkBuddy2API 时可改选面板模式。填写私网面板地址和面板密钥，阅读并确认登录影响。域名须从应用容器解析到私网 IP，不能使用宿主机回环地址。登录后展示池内的可用模型。
5. 核对模型和账号名后保存。只有 Anthropic 默认组时，到分组管理创建 OpenAI 分组。可以先不选组保存，分发前再绑定。

内部地址、临时管理密钥和授权主机由程序管理。首次设置未完成时可以修改后重试，重新设置会使同一供应商尚未完成的授权失效。首次提交已通过授权的账号时，服务器将接入设置加密写入数据目录的 managed-accio-settings.enc 或 managed-workbuddy-settings.enc，后续不能通过页面覆盖。恢复备份需要原 JWT_SECRET、数据目录和数据库。不要直接轮换 JWT_SECRET 或删除配置文件，否则原接入可能无法恢复。无法解密时不会覆盖旧文件。

## 关于 Magpie 桌面插件

网页直连和 Magpie 桌面登录是独立会话。本站不能把本机回环地址当作云端回调，也不会导入桌面令牌。没有可用于服务器的 Accio OAuth 客户端时，可以让自己管理的 Magpie 保持在线，通过专用私网向 Sub2API 提供 OpenAI 兼容服务。此时在 Sub2API 选择「OpenAI → API Key」，填写从服务器可达的 Magpie 兼容地址和单独签发的调用密钥，限制模型范围并选择 Chat Completions 模式。不要公开桌面管理端口，也不要上传 Magpie 的登录文件。

## 通过环境变量配置（已有部署或外部适配器）

1. [切换到 Fork 镜像](../deploy/FORK.md)。内置适配器与主程序一起打包更新，以下地址以官方 Compose **容器内** 8080 为准。若使用非默认监听端口或监听地址，先确认容器内对 `127.0.0.1` 的可达性。
2. 只启用需要的平台。各自使用 `openssl rand -hex 32` 生成不同的 `ADMIN_KEY`，只在服务器私密环境文件中保存，不作为 Sub2API 下游 Key；保护文件权限，勿上传到仓库、聊天或分享完整 `docker compose config`。管理调用必须是当前登录的 JWT 管理员，链接只允许指定 HTTPS 主机；回环内部请求另校验密钥和连接来源。公网反向代理应禁止 `/api/v1/internal/managed/`，回调路径单独放行。
3. 使用内置适配器需要**已有策略允许回环 HTTP 和私有上游**。严格 HTTPS/白名单部署请使用策略允许的私有 HTTPS 适配器，不要为了启用而降低全局防护。修改环境后使用原项目与覆盖文件重新创建应用容器，不需要重建数据库。

## WorkBuddy2API 面板模式：一个实例对应一个池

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

## Accio Team：旧版完整环境配置，指定单一团队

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
