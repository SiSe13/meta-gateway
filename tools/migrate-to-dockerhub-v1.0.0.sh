#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

# 本脚本面向 /home/MetaGateway 中仍使用旧命名卷的部署。
PROJECT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
COMPOSE_FILE="$PROJECT_DIR/docker-compose.yml"
ENV_FILE="$PROJECT_DIR/.env"
UPDATER_FILE="$PROJECT_DIR/tools/compose-updater/update.sh"
DATA_DIR="$PROJECT_DIR/data"
PROJECT_NAME="metagateway"
OLD_VOLUME="metagateway_meta-gateway-data"
RELEASE_TAG="v1.0.0"
RELEASE_BASE="https://raw.githubusercontent.com/SiSe13/meta-gateway/$RELEASE_TAG"
BACKUP_DIR="/root/meta-gateway-migration-$(date +%Y%m%d-%H%M%S)"
ROLLBACK_NEEDED=0

compose() {
  docker compose --project-name "$PROJECT_NAME" --file "$COMPOSE_FILE" "$@"
}

rollback_on_error() {
  local exit_code=$?
  trap - ERR

  if (( ROLLBACK_NEEDED )); then
    echo "迁移未完成，正在恢复 Compose 配置并尝试启动旧部署……" >&2
    docker compose --project-name "$PROJECT_NAME" --file "$COMPOSE_FILE" \
      stop meta-gateway compose-updater >/dev/null 2>&1 || true
    cp -a "$BACKUP_DIR/docker-compose.yml" "$COMPOSE_FILE" || true
    cp -a "$BACKUP_DIR/.env" "$ENV_FILE" || true
    cp -a "$BACKUP_DIR/update.sh" "$UPDATER_FILE" || true
    docker compose --project-name "$PROJECT_NAME" --file "$COMPOSE_FILE" \
      up -d --no-build --force-recreate meta-gateway compose-updater || true
    echo "旧命名卷 $OLD_VOLUME 未删除，数据仍在原处。" >&2
    echo "配置备份保存在：$BACKUP_DIR" >&2
  fi

  exit "$exit_code"
}

trap rollback_on_error ERR

for command_name in docker curl awk cp chown install grep find mktemp date id; do
  command -v "$command_name" >/dev/null 2>&1 || {
    echo "缺少命令：$command_name" >&2
    exit 1
  }
done

[[ "$(id -u)" == "0" ]] || {
  echo "请用 root 执行本脚本，以便复制 Docker 数据卷并修正数据目录权限。" >&2
  exit 1
}

[[ -f "$COMPOSE_FILE" ]] || { echo "找不到 $COMPOSE_FILE" >&2; exit 1; }
[[ -f "$ENV_FILE" ]] || { echo "找不到 $ENV_FILE；请保留原有 .env 和密钥。" >&2; exit 1; }
[[ -f "$UPDATER_FILE" ]] || { echo "找不到 $UPDATER_FILE" >&2; exit 1; }
docker compose version >/dev/null
docker volume inspect "$OLD_VOLUME" >/dev/null

old_container="$(compose ps --quiet meta-gateway)"
[[ -n "$old_container" ]] || {
  echo "没有找到 Compose 项目 $PROJECT_NAME 中运行的 meta-gateway，已停止以免操作错项目。" >&2
  exit 1
}
old_data_mount="$(docker inspect "$old_container" \
  --format '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Type}} {{.Name}}{{end}}{{end}}')"
[[ "$old_data_mount" == "volume $OLD_VOLUME" ]] || {
  echo "当前 /data 挂载不是预期的旧卷：$old_data_mount" >&2
  echo "脚本没有停止服务或修改配置。请先确认实际数据卷名称。" >&2
  exit 1
}

if [[ -d "$DATA_DIR" ]] && find "$DATA_DIR" -mindepth 1 -maxdepth 1 -print -quit | grep -q .; then
  echo "$DATA_DIR 已有文件。为避免覆盖数据，脚本停止执行；请先确认并备份该目录。" >&2
  exit 1
fi

download_dir="$(mktemp -d)"
trap 'rm -rf -- "$download_dir"' EXIT
curl --fail --location --silent --show-error \
  "$RELEASE_BASE/docker-compose.yml" -o "$download_dir/docker-compose.yml"
curl --fail --location --silent --show-error \
  "$RELEASE_BASE/tools/compose-updater/update.sh" -o "$download_dir/update.sh"
grep -q 'sise13/meta-gateway' "$download_dir/docker-compose.yml"
grep -q 'META_GATEWAY_UPDATER_HOST_PROJECT_DIR' "$download_dir/docker-compose.yml"
grep -q 'EXPECTED_IMAGE_REPOSITORY' "$download_dir/update.sh"

mkdir -m 700 -p "$BACKUP_DIR"
cp -a "$COMPOSE_FILE" "$BACKUP_DIR/docker-compose.yml"
cp -a "$ENV_FILE" "$BACKUP_DIR/.env"
cp -a "$UPDATER_FILE" "$BACKUP_DIR/update.sh"

# 先停写入，再复制；原命名卷始终保留，失败时可切回旧服务。
ROLLBACK_NEEDED=1
compose stop meta-gateway compose-updater
mkdir -p "$DATA_DIR"
docker run --rm --user 0 \
  --volume "$OLD_VOLUME:/src:ro" \
  --volume "$DATA_DIR:/dst" \
  alpine:3.22 sh -c 'cp -a /src/. /dst/'
chown -hR 10001:10001 "$DATA_DIR"

install -m 0644 "$download_dir/docker-compose.yml" "$COMPOSE_FILE"
install -m 0755 "$download_dir/update.sh" "$UPDATER_FILE"

env_tmp="$(mktemp "$PROJECT_DIR/.env.migrate.XXXXXX")"
awk -v project_dir="$PROJECT_DIR" '
  !/^(IMAGE_REPOSITORY|IMAGE_TAG|META_GATEWAY_UPDATER_HOST_PROJECT_DIR)=/ { print }
  END {
    print "IMAGE_REPOSITORY=sise13/meta-gateway"
    print "IMAGE_TAG=latest"
    print "META_GATEWAY_UPDATER_HOST_PROJECT_DIR=" project_dir
  }
' "$ENV_FILE" >"$env_tmp"
chmod --reference="$ENV_FILE" "$env_tmp"
mv -f "$env_tmp" "$ENV_FILE"

compose config --quiet
compose pull meta-gateway
compose up -d --no-build --force-recreate meta-gateway compose-updater
compose up -d --no-build --wait --wait-timeout 120 meta-gateway compose-updater

new_container="$(compose ps --quiet meta-gateway)"
new_data_mount="$(docker inspect "$new_container" \
  --format '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Type}} {{.Source}}{{end}}{{end}}')"
[[ "$new_data_mount" == "bind $DATA_DIR" ]] || {
  echo "容器没有使用预期的数据目录：$new_data_mount" >&2
  false
}
new_image="$(docker inspect "$new_container" --format '{{.Config.Image}}')"
[[ "$new_image" == "sise13/meta-gateway:latest" ]] || {
  echo "运行中的镜像不符合预期：$new_image" >&2
  false
}
compose exec --no-TTY meta-gateway \
  curl --fail --silent http://127.0.0.1:4100/readyz >/dev/null

ROLLBACK_NEEDED=0
trap - ERR
echo "迁移完成。"
echo "运行镜像：$new_image"
echo "数据目录：$DATA_DIR"
echo "旧命名卷已保留：$OLD_VOLUME"
echo "配置备份：$BACKUP_DIR"
echo "请登录控制台确认原渠道、模型和设置均在，再手动删除本脚本。"
