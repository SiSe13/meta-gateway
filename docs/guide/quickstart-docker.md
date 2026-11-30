# Docker Compose 部署

## 准备 compose 文件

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
      METRICS_TOKEN: ${METRICS_TOKEN:-mg-metrics-secret}
```

`IMAGE_TAG` 默认 `latest`，也就是**当前正式版（v4.0.0）**；预发布用 `beta`。

## 生成密钥并启动

```bash
export MASTER_KEY=$(openssl rand -hex 16)   # 32 字符加密主密钥
# 在 Linux 上首次部署时，先让容器用户可以写入绑定目录。
sudo install -d -m 0700 -o 10001 -g 10001 ./data
docker compose up -d
```

启动后访问 `http://localhost:4100/console/`，按服务端启动日志中的一次性初始化码设置站长账号和密码。

## 单行 docker run

```bash
docker run -d --name meta-gateway \
  -p 4100:4100 \
  -e MASTER_KEY=your-32-char-encryption-key-here!! \
  -e SELFUPDATE_TRACK_TAG=latest \
  -v ./data:/data \
  --restart unless-stopped \
  sise13/meta-gateway:latest
```

> [!NOTE]
> **`SELFUPDATE_TRACK_TAG` 是你要跟踪的镜像标签（这里 = `latest` 正式版，预发布用 `beta`）。** 它有两个作用：
> 控制台的更新弹窗会按它显示“当前跟随哪个渠道”，而且网关靠它判断“这个容器的环境变量是不是它本来该有的”。
> 用 `docker run` 部署时它不会自动存在，**建议带上**；否则控制台会误以为你还没应用部署文件而弹一次提示
> （提示可以“稍后”关掉，不影响使用）。

## 启动配置

| 变量 | 作用 | 注意 |
| --- | --- | --- |
| `ADMIN_TOKEN` | 旧版部署兼容口令 | 可省略；新部署首次访问控制台时用启动日志中的初始化码创建站长账号 |
| `MASTER_KEY` | 凭证库 AES-GCM 主密钥 | **必须 ≥ 32 字符**；丢了就再也解不开已存的凭据与 cookie |
| `METRICS_TOKEN` | Prometheus `/metrics` 抓取凭据 | 可留空，但留空后 `/metrics` 需要 `TRUSTED_SCRAPER_CIDRS` 才可访问 |

> [!IMPORTANT]
> **`MASTER_KEY` 必须随数据库一起备份、一起迁移。** 换一个 `MASTER_KEY` 启动同一个库，所有 `secret_enc` / `cookie_enc` / `token_enc` 字段都无法解密。恢复备份时这条是第一位。

## 容器运行身份与数据卷

镜像以 UID/GID `10001` 运行，数据库与备份都在 `/data`。

- 新建的**命名卷**会自动继承正确属主，无需干预。
- 升级已有的 **bind mount 或旧卷**之前，先停服务，再确保数据目录对 UID/GID `10001` 可写，否则容器起不来。
- 从原来的命名卷切换到仓库 Compose 文件的 `./data` 时，先备份并迁移数据，再启动。直接换挂载会让网关从空目录初始化，原卷里的配置不会自动迁移。

## 健康检查

```bash
curl --fail http://127.0.0.1:4100/readyz
```

`/readyz` 在排空（draining）或 SQLite 不可达时返回 `503`。`/healthz` 只是进程存活检查。

## 下一步

- [源码构建运行](./quickstart-source)
- [升级与更新渠道](./upgrade) —— 正式版与预发布的区别，以及从 v3 升级与换渠道怎么操作
- [基础 URL 与端点规则](/upstream/base-url-rules) —— 开始接上游
- [配置全表](/reference/env-vars) —— 所有环境变量
