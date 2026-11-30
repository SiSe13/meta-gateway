<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/marketing/hero-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/marketing/hero-light.png">
  <img src="docs/marketing/hero-light.png" alt="Meta Gateway — 多通道 AI 中继网关" width="100%">
</picture>

<p>
  <a href="https://github.com/SiSe13/meta-gateway/actions/workflows/ci.yml?query=branch%3Adev"><img alt="CI (dev)" src="https://img.shields.io/github/actions/workflow/status/SiSe13/meta-gateway/ci.yml?branch=dev&style=flat-square&labelColor=2F3646"></a>
  <a href="https://zichuanlan.github.io/meta-gateway/"><img alt="上游文档" src="https://img.shields.io/github/deployments/ZiChuanLan/meta-gateway/github-pages?style=flat-square&label=upstream%20docs&labelColor=2F3646"></a>
  <a href="https://hub.docker.com/r/sise13/meta-gateway"><img alt="Docker Pulls" src="https://img.shields.io/docker/pulls/sise13/meta-gateway?style=flat-square&labelColor=2F3646&color=2496ED"></a>
  <a href="https://github.com/SiSe13/meta-gateway/releases/latest"><img alt="Stable release" src="https://img.shields.io/github/v/release/SiSe13/meta-gateway?style=flat-square&label=stable&labelColor=2F3646&color=4F6BF0"></a>
  <a href="https://github.com/ZiChuanLan/meta-gateway/stargazers"><img alt="上游 Stars" src="https://img.shields.io/github/stars/ZiChuanLan/meta-gateway?style=flat-square&label=upstream%20stars&labelColor=2F3646&color=E8B93E"></a>
  <a href="./LICENSE"><img alt="License" src="https://img.shields.io/github/license/SiSe13/meta-gateway?style=flat-square&labelColor=2F3646&color=3DA639"></a>
  <a href="https://linux.do"><img alt="linux.do" src="https://img.shields.io/badge/linux.do-Community-F97316?style=flat-square&labelColor=2F3646"></a>
</p>

<p>
  <img alt="Go" src="https://img.shields.io/badge/Go-1.26%2B-4F6BF0?style=flat-square&logo=go&logoColor=white&labelColor=2F3646">
  <img alt="SQLite" src="https://img.shields.io/badge/SQLite-embedded-4F6BF0?style=flat-square&logo=sqlite&logoColor=white&labelColor=2F3646">
  <img alt="Platform" src="https://img.shields.io/badge/Platform-amd64%20%7C%20arm64-4F6BF0?style=flat-square&logo=linux&logoColor=white&labelColor=2F3646">
  <img alt="Protocol" src="https://img.shields.io/badge/Protocol-OpenAI%20%2F%20Anthropic%20%2F%20Gemini-4F6BF0?style=flat-square&labelColor=2F3646">
  <a href="https://github.com/SiSe13/meta-gateway/issues"><img alt="Issues" src="https://img.shields.io/github/issues/SiSe13/meta-gateway?style=flat-square&logo=github&logoColor=white&label=Issues&labelColor=2F3646&color=4F6BF0"></a>
</p>

<p>
  <a href="https://zichuanlan.github.io/meta-gateway/"><strong>📖 上游文档</strong></a> ·
  <a href="https://zichuanlan.github.io/meta-gateway/guide/quickstart-docker">快速开始</a> ·
  <a href="https://zichuanlan.github.io/meta-gateway/reference/env-vars">配置全表</a> ·
  <a href="https://zichuanlan.github.io/meta-gateway/reference/admin-api">API 全表</a>
</p>

</div>

> [!TIP]
> **在线体验** · <https://mg.015201314.xyz> — 用户名 `admin`，登录密码 `123456`
>
> 公开演示环境，请勿存放生产敏感密钥。控制台内置 **经典 / 现代** 双外观与明暗主题，登录后即可切换体验。

---

## 它是什么

下游工具越接越多（Cursor、Claude Code、Cherry Studio、Open WebUI），而上游分散在各类站点（New API、One API、官方接口与各路代理）。各站模型命名各异、额度分散、容易单点故障。

**Meta Gateway** 是自托管的多通道聚合中枢：所有上游统一挂载，下游只需配置**一个接口地址、一个访问令牌**。

架构上坚持**透明 pass-through** —— 不改写请求语义、不注入提示词、不伪造响应。

| 痛点 | 做法 |
| :--- | :--- |
| **密钥繁多易混乱** | 统一中继代理，单一下游令牌即可穿透访问全站上游模型 |
| **渠道故障易中断** | 故障渠道进入冷却；允许重试的请求可切换到备用渠道 |
| **模型命名不统一** | 跨渠道识别与一键别名归一，对外屏蔽上游命名碎片化 |
| **协议不兼容** | OpenAI / Anthropic / Gemini 原生格式自动双向互译 |
| **上游不是标准 OpenAI 形态** | 渠道级端点覆盖与请求/响应字段映射，支持任意路径透传 |
| **额度浪费需打卡** | 内置定时签到引擎，原生支持 Session Cookie 与保活 |
| **上游只能靠猜** | 站点探针读站点自己的公开状态页（零 token），公告与价格变动同步到总览 |
| **业务隔离需求** | 模型路由分组，为不同客户端精准分配专属通道集 |

> 本仓库是 [Meta Gateway 上游项目](https://github.com/ZiChuanLan/meta-gateway) 的 fork，独立发布镜像和版本。通用功能可参考[上游文档站](https://zichuanlan.github.io/meta-gateway/)；本 fork 的镜像地址、版本号与部署步骤以本页为准。

---

## 界面预览

<img src="docs/marketing/feature-appearance.png" alt="经典与现代两种外观同框" width="100%">

**经典 Classic** 紧凑信息密度，适合长时间盯盘运维 ｜ **现代 Modern** 卡片式工作台，层次更舒展

| 数据总览 | 上游连接 |
| :---: | :---: |
| [![数据总览：区间请求、成本、Token 用量与成功率](docs/screenshots/dashboard.png)](docs/screenshots/dashboard.png) | [![上游连接：渠道、模型数、延迟与健康度](docs/screenshots/channels.png)](docs/screenshots/channels.png) |
| <sub>区间请求 / 成本 / Token / 成功率一行读完；下面是渠道健康矩阵、上游站点消息与最近请求流</sub> | <sub>每个站点的渠道、模型数、延迟与健康度；右侧是这条连接的实时画像与探测结果</sub> |
| **模型路由** | **模型工作台** |
| [![模型路由：成员优先级、权重与别名归一](docs/screenshots/models.png)](docs/screenshots/models.png) | [![模型工作台：图像生成与编辑、文字流式对话](docs/screenshots/workbench.png)](docs/screenshots/workbench.png) |
| <sub>成员优先级与权重负载、别名归一；一键挂载能提供该模型的渠道，重命名后仍搜得到</sub> | <sub>图像生成与编辑、文字流式对话，都走真实转发链路（这张图就是网关自己生成的）</sub> |
| **令牌管理** | **日志观测** |
| [![令牌管理：额度、分组绑定与调用统计](docs/screenshots/keys.png)](docs/screenshots/keys.png) | [![日志观测：延迟分布、失败率与代理审计](docs/screenshots/logs.png)](docs/screenshots/logs.png) |
| <sub>独立额度（token / 金额）、路由分组绑定与调用统计</sub> | <sub>延迟分布、失败率与代理审计，可核到真实上游地址与上游凭据</sub> |
| **运行参数** | **资产交换** |
| [![运行参数：路由与转发、健康与自动化、数据与运维](docs/screenshots/settings.png)](docs/screenshots/settings.png) | [![资产交换：拓扑快照、加密导入导出与 WebDAV 备份](docs/screenshots/exchange.png)](docs/screenshots/exchange.png) |
| <sub>路由与转发、健康与自动化、数据与运维三段，改完即时生效</sub> | <sub>拓扑快照、加密导入导出与 WebDAV 备份，可作为站点间迁移的中间格式</sub> |

> 截图均为 1440×960 视口（2× 像素密度），来自一份演示数据（虚构站点、模型与流量），不是真实部署；点击任意图片可打开原始文件。

---

## 快速开始

本 fork 的 [v1.0.0](https://github.com/SiSe13/meta-gateway/releases/tag/v1.0.0) 已发布到 [Docker Hub](https://hub.docker.com/r/sise13/meta-gateway/tags)，支持 `linux/amd64` 和 `linux/arm64`。新部署默认拉取 `latest`（正式版）；想固定在 v1.0.0，在 `.env` 中设置 `IMAGE_TAG=1.0.0`，Docker 标签不带 `v`。`beta` 跟随预发布和后续正式版。

首次部署需要 Docker Compose v2 和 OpenSSL。在一个空目录创建以下 `docker-compose.yml`；这个最小示例不包含一键更新侧车。

```yaml
# docker-compose.yml
services:
  meta-gateway:
    image: ${IMAGE_REPOSITORY:-sise13/meta-gateway}:${IMAGE_TAG:-latest}
    container_name: meta-gateway
    restart: unless-stopped
    ports:
      - "4100:4100"
    volumes:
      - ./data:/data
    environment:
      MASTER_KEY: ${MASTER_KEY:?MASTER_KEY 32-char required}
      METRICS_TOKEN: ${METRICS_TOKEN:?METRICS_TOKEN is required}
    healthcheck:
      test: ["CMD", "curl", "--fail", "--silent", "http://127.0.0.1:4100/readyz"]
      interval: 5s
      timeout: 3s
      retries: 10
```

在 Linux 上先创建数据目录，让容器的 UID/GID `10001` 可写入。首次生成的密钥保存在 `.env`，请限制访问权限，不要提交到 Git 或发到聊天中。

```bash
sudo install -d -m 0700 -o 10001 -g 10001 ./data
# 仅首次运行；若 .env 已存在，下面的命令会拒绝覆盖。
(umask 077; set -C
  master_key=$(openssl rand -hex 32) && metrics_token=$(openssl rand -hex 32) &&
  printf 'MASTER_KEY=%s\nMETRICS_TOKEN=%s\n' "$master_key" "$metrics_token" > .env)
docker compose up -d --wait --wait-timeout 90
curl --fail http://127.0.0.1:4100/readyz
```

访问 `http://localhost:4100/console/`，用 `docker compose logs meta-gateway` 查看一次性初始化码，再设置站长账号和密码。

<img src="docs/screenshots/login.png" alt="控制台登录页" width="100%">

管理员与团队成员共用同一个登录入口，按账号角色隔离权限；支持暗色 / 明亮双主题，另有独立的移动端布局。

> [!IMPORTANT]
> **从旧 Compose 升级前，先检查 `/data` 的挂载。** 如果仍使用 `meta-gateway-data` 命名卷，先停止旧网关并备份，再把旧卷中 `/data` 的全部内容迁到新 Compose 同目录下的 `./data`，确保容器 UID/GID `10001` 可读写。`MASTER_KEY` 必须随数据库备份和迁移；换了密钥，已有凭据将无法解密。迁完再启动新版并确认原账号和配置可用；验证前不要删除旧卷，也不要执行 `docker compose down -v`。

### Fork 发布自己的 Docker 镜像并启用一键更新

仓库自带的 Release 工作流会在推送版本 tag 且 CI 通过后，构建 `linux/amd64` 与 `linux/arm64` 镜像、推送 Docker Hub，并创建 GitHub Release。默认镜像名为 `<GitHub 仓库所有者小写>/meta-gateway`；本 fork 对应 `sise13/meta-gateway`。

1. 在 Docker Hub 创建公开的镜像仓库。
2. 在 GitHub 仓库的 **Settings → Secrets and variables → Actions** 配置发布凭据。本仓库可沿用 `SISE13` secret（Docker Hub Access Token），未设置 `DOCKERHUB_USERNAME` 时登录用户名为 `sise13`。其他 fork 应设置自己的 `DOCKERHUB_USERNAME` 和有推送权限的 `DOCKERHUB_TOKEN`，后者优先于 `SISE13`。如果目标镜像名与默认值不同，再设置仓库变量 `DOCKERHUB_IMAGE`（`用户名/仓库名`）。
3. 用完整的仓库检出部署；[标准 Compose 文件](docker-compose.yml) 会使用仓库内的 `tools/compose-updater/update.sh`。在 `.env` 中设置 `IMAGE_REPOSITORY` 为发布的镜像名，`IMAGE_TAG` 选择 `latest` 或 `beta`。已有部署改用新版 Compose 前，先按上面的说明检查数据挂载。
4. 在通过 CI 的提交上打 tag 并推送，例如 `git tag vX.Y.Z`、`git push origin vX.Y.Z`。`vX.Y.Z` 发布 `X.Y.Z`、`X.Y`、`latest` 和 `beta` 镜像标签；`vX.Y.Z-beta.N` 发布 `X.Y.Z-beta.N` 与 `beta`。控制台通过 GitHub Release 检查更新；其他 fork 要让控制台查询自己的仓库，还需修改 [`internal/updatecheck/updatecheck.go`](internal/updatecheck/updatecheck.go) 中的 `Repo` 后再构建。

本地只构建、不发布可运行 `docker compose build`；只有推送到你自己的 Docker Hub 仓库，并在 fork 的 GitHub 仓库创建对应 Release，已部署实例才有可检查和拉取的新版本。

### AI 一键部署

在用 Cursor / Claude Code / Windsurf / ChatGPT 这类助手？把下面整段发给它，它自己检测宿主机环境、生成高强度密钥、写 compose 并拉起容器。

<details>
<summary>展开提示词，复制</summary>

```markdown
请帮我在当前服务器/本机部署 Meta Gateway（高性能 AI 统一中继网关）。
项目仓库：https://github.com/SiSe13/meta-gateway/tree/dev

部署要求：
1. 采用 Docker Compose 方式部署，使用镜像 `sise13/meta-gateway:latest`；
2. 宿主机服务端口映射为 4100（即 `4100:4100`）；
3. 数据持久化挂载至当前目录下的 `./data`（容器内 `/data`），Linux 上确保 UID/GID `10001` 可读写。若已有部署，先核对挂载并备份，迁移时保留旧数据和原 `MASTER_KEY`；
4. 环境变量要求：
   - 首次启动后使用启动日志中的一次性初始化码创建管理员账号和密码；
   - 首次部署时生成不少于 32 字符的随机 `MASTER_KEY`，另生成独立的随机 `METRICS_TOKEN`；保存到权限受限的 `.env`，不要覆盖已有密钥；
   - 开启自动重启策略 `restart: unless-stopped`；
5. 生成完整的 `docker-compose.yml` 文件后，自动执行 `docker compose up -d` 命令拉起容器；
6. 检查容器运行状态，并在控制台清晰输出：
   - 控制台 WebUI 访问地址（`http://<IP或localhost>:4100/console`）；
   - API 中继调用地址（`http://<IP或localhost>:4100/v1`）；
   - 密钥文件路径和备份提示；不要在回复或日志中输出密钥或管理员密码。
```

</details>

部署完成后自己核对三件事：`curl --fail http://127.0.0.1:4100/readyz` 成功、**`MASTER_KEY` 已单独记录**、`./data` 属主可写（容器以 UID/GID `10001` 运行）。详见[AI 一键部署](https://zichuanlan.github.io/meta-gateway/guide/ai-deploy-prompt)。

单行 `docker run` 与源码构建可参考[上游入门文档](https://zichuanlan.github.io/meta-gateway/guide/)，部署时使用本页的镜像地址与数据挂载说明。

---

## 接入

把 API Base URL 指向网关，API Key 填管理后台颁发的**下游令牌**：

```bash
curl http://localhost:4100/v1/chat/completions \
  -H "Authorization: Bearer <你的下游令牌>" \
  -H "Content-Type: application/json" \
  -d '{"model":"deepseek-v4-flash","messages":[{"role":"user","content":"Hello!"}]}'
```

| 客户端类别 | Base URL | 传输协议 |
| :--- | :--- | :--- |
| Cursor / VS Code / Cherry Studio | `http://<网关>:4100/v1` | OpenAI 兼容 |
| Claude Code 等原生客户端 | `http://<网关>:4100/v1` | Anthropic Messages |
| Open WebUI / LibreChat | `http://<网关>:4100/v1` | OpenAI 兼容 |

---

## 上游文档

| 章节 | 内容 |
| :--- | :--- |
| [入门](https://zichuanlan.github.io/meta-gateway/guide/) | 定位、**核心概念**（站点/渠道/路由/令牌四层）、部署与升级 |
| [接入](https://zichuanlan.github.io/meta-gateway/clients/) | 下游协议、作用域与配额、流式与 SSE 语义、图像接口 |
| [上游](https://zichuanlan.github.io/meta-gateway/upstream/) | 站点与渠道、基础 URL 与端点规则、协议映射、站点探针 |
| [路由](https://zichuanlan.github.io/meta-gateway/routing/) | 选型算法、会话粘性、故障转移、冷却熔断、模型归一 |
| [计费](https://zichuanlan.github.io/meta-gateway/billing/) | 两层单价链、阶梯价与时段价、配额与用量账单 |
| [团队](https://zichuanlan.github.io/meta-gateway/team/) | 个人／团队模式、成员、团队码、第三方登录 |
| [控制台](https://zichuanlan.github.io/meta-gateway/console/) | 信息架构、主题包、交互约定 |
| [运维](https://zichuanlan.github.io/meta-gateway/operations/) | 架构、部署与反代、备份恢复、保留策略、**故障排查** |
| [插件](https://zichuanlan.github.io/meta-gateway/plugins/) | sidecar 协议、安装、配置与拦截钩子 |
| [参考](https://zichuanlan.github.io/meta-gateway/reference/) | **由代码生成**的配置、接口、错误码与数据结构全表 |

参考层由 `tools/docsgen` 从代码生成，CI 会校验生成结果与代码一致 —— 代码改了而文档没跟上，构建就红。

---

## 常见问题

<details>
<summary><strong>Q: 它和普通的反向代理或 Nginx 有什么本质区别？</strong></summary>

Meta Gateway 理解 OpenAI / Anthropic / Gemini 的应用协议，可以按模型选择渠道、转换协议并根据上游返回的用量计费。对允许重试的请求，可以在响应发给客户端之前切换渠道；已经发出的流式内容无法用另一个上游的响应接续。
</details>

<details>
<summary><strong>Q: 节点出现网络抖动时，会不会直接把正常渠道误禁用？</strong></summary>

不会。网关设有渐进式弹性防护机制：偶尔超时会先进入**平滑冷却期**并在后台执行静默健康探活，只有当连续失败触发阈值且探活全军覆没时才会触发通道保护。
</details>

<details>
<summary><strong>Q: 数据与凭证安全如何保证？</strong></summary>

1. 所有上游 API Key 在入库前均由 `MASTER_KEY` 执行 AES-GCM 高强度加密，仅在出站转发前在内存中瞬时解密；
2. 控制台会话令牌默认只驻留内存，也可选择保留在当前标签页的 `sessionStorage`；不写入 Cookie、`localStorage` 或 URL；
3. 出站防护默认拦截环回、私网等受限目标，并检查重定向；确需连接内部上游时，可用 `OUTBOUND_ALLOW_HOSTS` 或 `OUTBOUND_ALLOW_CIDRS` 显式放行。
</details>

<details>
<summary><strong>Q: 模型的价格、上下文窗口和模态是从哪来的？会覆盖我手工填的值吗？</strong></summary>

优先级是**人工校正 > 外部目录同步 > 内置推断**。同步写入遵循「只填空位」：已有的值不会被覆盖，把字段清空即代表「要求下次同步重填」。人工改过的模型能力会被标记为 `manual` 并**永久冻结**。
</details>

<details>
<summary><strong>Q: 经典控制台和现代工作空间有什么区别？我只想换个明暗呢？</strong></summary>

两套是完整界面包，切换后布局、过场与控件风格整体变化。**明暗与配色是彼此独立的两个维度**——可以只切明暗、只换配色，也可以整套换包，互不干扰。偏好存在浏览器本地。
</details>

---

## 上游 Star History

<div align="center">

<a href="https://star-history.com/#ZiChuanLan/meta-gateway&Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=ZiChuanLan/meta-gateway&type=Date&theme=dark" />
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=ZiChuanLan/meta-gateway&type=Date" />
    <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=ZiChuanLan/meta-gateway&type=Date" width="100%">
  </picture>
</a>

</div>

---

## 贡献

欢迎提 Issue 与 Pull Request。报问题时请附上**网关版本、脱敏后的配置片段和日志**。

```bash
# 从仓库根目录运行；前端产物会嵌入后端二进制。
(cd web && npm ci && npm run lint && npm run format:check && npm run audit:entrypoints \
  && npm run typecheck && npm test -- --run && npm run build)

# 后端（gofmt -l 应无输出）
gofmt -l .
go vet ./... && go test ./... && go build -trimpath ./cmd/server

# 在仓库根目录生成参考文档，再进入 docs/ 构建站点。
go run ./tools/docsgen && (cd docs && npm ci && npm run build)
```

提交前请确认这几条（CI 会逐条卡住）：

- **`gofmt` 干净** —— 流水线里有 `test -z "$(gofmt -l .)"`，格式化不通过会直接失败；
- [CI 工作流](.github/workflows/ci.yml) 并行跑前端验证、后端验证、`go test -race -timeout 20m ./...` 与 Compose 端到端测试。后端还包含 `staticcheck` 和 `deadcode`；本地跑 `-race` 需要启用 cgo 并配置 C 编译器；
- 新增数据库迁移时，同步更新 `store_test.go` 里的迁移数量断言；
- 改了代码里任何被 `docs/reference` 覆盖的事实（环境变量、端点、错误码、迁移、连接类型、供应商 profile），跑一遍 `go run ./tools/docsgen` 并提交结果。

涉及界面改动的 PR，请顺手贴一张改前 / 改后截图（本项目同时维护**经典 / 现代**两套界面包，两边都要看一眼）。

更细的约定见 [CONTRIBUTING.md](CONTRIBUTING.md)。

---

## 许可

以 **MIT License** 发布 —— 可自由商用、修改与再分发，只需保留原始版权声明。详见 [LICENSE](LICENSE)。

仓库本身不附带任何上游密钥或用户数据；实例内的凭证均由 `MASTER_KEY` 加密后存放在本地 SQLite 中。

致谢：
[LinuxDo](https://linux.do)、Metapi、Axonhub、allapihub、cc-switch、CPA、newapi、sub2api

---

<div align="center">

<p>
  <a href="https://github.com/ZiChuanLan/meta-gateway/stargazers"><img alt="上游 Stars" src="https://img.shields.io/github/stars/ZiChuanLan/meta-gateway?style=social"></a>
</p>

<sub><b>Meta Gateway</b> — 让分散的 AI 算力与模型，汇聚于极致优雅的统一入口 · <a href="#top">返回顶部</a></sub>

</div>
