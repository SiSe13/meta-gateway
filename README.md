# Meta Gateway

Meta Gateway 是一个自托管的 AI 网关，适合需要管理多个上游站点、或给团队分配模型额度的人。站长把上游 API Key 存在网关里，给应用或成员签发独立的**下游令牌**。客户端只需配置一个 API 地址和对外模型名；以后更换上游、增加备用渠道或调整额度，都可以在控制台完成。

本仓库由 **SiSe13** 独立维护和发布。控制台随 Go 服务一起运行，数据存储在 SQLite 中，无需单独部署前端或数据库。

[版本发布](https://github.com/SiSe13/meta-gateway/releases) · [Docker 镜像](https://hub.docker.com/r/sise13/meta-gateway) · [公开 API](docs/reference/public-api.md) · [问题反馈](https://github.com/SiSe13/meta-gateway/issues)

## 部署

以下命令适用于首次部署的 Linux 主机，需要 Git、Docker Compose v2 和 OpenSSL。在已部署的实例上升级，请保留原来的 `.env`、`MASTER_KEY` 和数据目录。

```bash
git clone --branch dev https://github.com/SiSe13/meta-gateway.git
cd meta-gateway
sudo install -d -m 0700 -o 10001 -g 10001 ./data

# 仅首次生成。已有 .env 时拒绝覆盖。
(umask 077; set -C
  master_key=$(openssl rand -hex 32) && metrics_token=$(openssl rand -hex 32) &&
  printf 'MASTER_KEY=%s\nMETRICS_TOKEN=%s\n' "$master_key" "$metrics_token" > .env)
```

**使用正式镜像**（常规部署）：在仓库目录执行下面两条命令。默认镜像是 `sise13/meta-gateway:latest`；要固定版本，在 `.env` 设置 `IMAGE_TAG` 为已发布的 Docker 标签。

```bash
docker compose pull meta-gateway
docker compose up -d --no-build --wait meta-gateway
```

**使用当前源码**（体验 `dev` 分支或本地修改）：用下面的命令代替上面两条。`latest` 跟随正式发布，不会随每次源码提交更新。

```bash
IMAGE_TAG=local-dev docker compose build meta-gateway
IMAGE_TAG=local-dev docker compose up -d --no-build --pull never --wait meta-gateway
```

访问 `http://localhost:4100/console/`（远程部署时将 `localhost` 换成服务器地址）。首次启动没有默认密码：运行 `docker compose logs meta-gateway`，找到 `setup_code`，在控制台用它创建站长账号。`curl -fsS http://localhost:4100/readyz` 可检查服务是否就绪。

## 从空库到第一次调用

1. **添加站点。** 在「站点管理」页点「添加站点」，填写上游 API 的 Base URL、类型和 API Key。站点账号的访问令牌用于同步或签到；转发模型请求需要可用的上游 API Key。
2. **开放模型。** 同步站点模型。手动模式下，从发现的模型中采纳需要的模型；也可以在「模型」页创建路由，把提供该模型的渠道挂到路由中。客户端使用这条路由的**对外模型名**。
3. **签发令牌。** 在「令牌」页创建下游令牌，允许它列出模型并调用聊天接口。第一次接入可以沿用默认路由分组；自定义分组时，确认该模型在对应分组有启用的渠道。
4. **从客户端验证。** OpenAI 兼容客户端的 Base URL 填 `http://localhost:4100/v1`，API Key 填刚签发的下游令牌。也可以在 Bash 中执行：

```bash
read -rsp '下游令牌: ' GATEWAY_TOKEN; echo
curl -fsS http://localhost:4100/v1/models \
  -H "Authorization: Bearer $GATEWAY_TOKEN"
```

从返回的 `data[].id` 中选一个支持聊天的模型，替换下面的 `YOUR_CHAT_MODEL`：

```bash
curl -sS http://localhost:4100/v1/chat/completions \
  -H "Authorization: Bearer $GATEWAY_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"model":"YOUR_CHAT_MODEL","messages":[{"role":"user","content":"你好"}]}'
```

网关也提供 `POST /v1/responses` 和 Anthropic 风格的 `POST /v1/messages`，后者可通过 `x-api-key` 传入下游令牌。图像、音频、向量等接口能否调用，取决于所选模型和渠道的能力。完整路径见[公开接口表](docs/reference/public-api.md)。

## 控制台能做什么

| 任务 | 在控制台里的做法 |
| --- | --- |
| 管多个站点 | 按类型、分组或状态筛选连接，检查延迟、余额和 API Key；对支持的站点配置签到。渠道可单独指定代理，留空时继承全局代理。 |
| 让同一模型有备用渠道 | 一条模型路由可挂载多个渠道，分别设置优先级、权重和实际转发的模型名。允许重试的请求可切到备用渠道；已经发出的流式内容不会从另一渠道接续。 |
| 给团队分配权限和预算 | 站长和成员共用 `/console/` 入口，按角色查看数据。路由分组决定令牌可走哪些渠道；租户分组用于共享额度和限流。Token 数和金额可分别设上限。 |
| 查一次失败或一笔费用 | 在请求日志里按模型、令牌或渠道定位调用，查看耗时、错误和用量。在「站点观测」查看上游公开状态；在工作台发起真实请求，验证模型是否可用。 |
| 备份或迁移 | 在「备份/拓展」管理备份、资产导入导出及 WebDAV 同步。完整实例恢复与只迁移上游连接是两种操作，按[备份与恢复](docs/operations/backup-restore.md)选择。 |

## 数据与升级

- **数据位置：** 仓库的 [Compose 配置](docker-compose.yml) 把宿主机 `./data` 作为 bind mount 挂到容器 `/data`，容器以 UID/GID `10001` 运行。Linux 首次部署需先按上面的命令创建并授权目录；已有目录也要确保该用户可写。单独妥善备份 `.env` 中的 `MASTER_KEY`，恢复原库时需要它才能解密已保存的凭据。
- **升级正式镜像：** 先备份，再在原部署目录重新执行上面的 `pull` 和 `up`。若旧部署使用 Docker 命名卷，切换到 `./data` 之前须停机迁移原卷数据并确认权限，否则启动后会看到一个空实例。
- **控制台一键更新：** 上面的启动命令只运行网关；需要时才显式执行 `docker compose up -d compose-updater`。该侧车持有宿主机 Docker 套接字，权限近似宿主机 root；只在信任此更新机制并接受该权限时启用。直接运行不带服务名的 `docker compose up -d` 会启动 Compose 文件声明的所有服务，包括更新侧车。

## 开发与文档

后端使用 Go（最低版本见 [go.mod](go.mod)）；控制台使用 React、TypeScript 和 Vite，开发与 CI 使用 Node.js 24。从仓库根目录执行：

```bash
(cd web && npm ci && npm run build)
go build -o meta-gateway ./cmd/server
```

前端产物位于 `internal/webui/dist`，编译 Go 时会嵌入二进制。改了 `web/src` 后要重新执行以上两步，运行中的旧二进制不会自动换成新界面。开发时也可在 `web/` 运行 `npm run dev`，配合本机 4100 端口的后端调试。

| 想了解 | 从这里开始 |
| --- | --- |
| 环境变量、运行时设置、管理接口 | [环境变量](docs/reference/env-vars.md) · [运行时设置](docs/reference/runtime-settings.md) · [管理 API](docs/reference/admin-api.md) |
| 模型匹配、流式转发与定价 | [自动匹配渠道](docs/routing/auto-match.md) · [流式与重试](docs/clients/streaming.md) · [模型定价](docs/billing/pricing-setup.md) |
| 团队接入、运维与故障排查 | [成员与策略](docs/team/routing-and-policies.md) · [安全配置](docs/operations/security.md) · [故障排查](docs/operations/troubleshooting.md) |
| 参与开发 | [贡献指南](CONTRIBUTING.md) · [CI 检查](.github/workflows/ci.yml) |

本项目基于 [ZiChuanLan/meta-gateway](https://github.com/ZiChuanLan/meta-gateway) 继续开发，保留原作者版权声明，采用 [MIT 许可证](LICENSE)。
