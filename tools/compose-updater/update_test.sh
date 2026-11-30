#!/bin/sh
# Contract test for tools/compose-updater/update.sh: run the real script with a
# fake docker/git on PATH and check the files it exchanges with the gateway.
# Not part of the Go suite (it needs a POSIX shell and a real filesystem loop);
# run it with: sh tools/compose-updater/update_test.sh
set -u

HERE=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d)
PROJ="$WORK/project"
STATE="$WORK/state"
BIN="$WORK/bin"
mkdir -p "$PROJ/.git" "$STATE" "$BIN"
CALLS="$WORK/calls.log"
: >"$CALLS"

fail() {
  echo "FAIL: $1" >&2
  exit 1
}

# Fake docker: records its arguments and honours the exit code in the flag file.
# The flag is a file, not an environment variable: the updater is started once and
# its environment is fixed, so a later change to the fake's behaviour has to come
# through the filesystem.
echo 0 >"$WORK/up_exit"
echo 'sise13/meta-gateway:latest' >"$WORK/running_image"
echo 'sise13/meta-gateway:latest' >"$WORK/config_image"
HOST_PROJECT='/srv/meta gateway'
printf '%s\n' "$HOST_PROJECT" >"$WORK/host_project"
cat >"$BIN/docker" <<EOF
#!/bin/sh
echo "docker \$*" >>"$CALLS"
case "\$*" in
  *".Mounts"*) cat "$WORK/host_project"; exit 0 ;;
  *"ps -q meta-gateway"*) echo "gateway-container"; exit 0 ;;
  *".Config.Image"*) cat "$WORK/running_image"; exit 0 ;;
  *"config --images"*) cat "$WORK/config_image"; exit 0 ;;
  *"up -d"*)
    printf '%s\n' "\${META_GATEWAY_UPDATER_HOST_PROJECT_DIR:-}" >"$WORK/applied_project"
    echo "recreating meta-gateway"
    exit \$(cat "$WORK/up_exit") ;;
  *"pull"*) echo "pulled image"; exit 0 ;;
esac
exit 0
EOF
chmod +x "$BIN/docker"
PATH="$BIN:$PATH"
export PATH

PROJECT_DIR="$PROJ" STATE_DIR="$STATE" SERVICE="meta-gateway" POLL_SECONDS=1 HEARTBEAT_SECONDS=1 \
  sh "$HERE/update.sh" >"$WORK/stdout.log" 2>&1 &
UPDATER=$!
trap 'kill $UPDATER 2>/dev/null' EXIT

wait_for() { # wait_for <path> <seconds>
  _i=0
  while [ ! -f "$1" ]; do
    _i=$((_i + 1))
    [ "$_i" -gt "$2" ] && return 1
    sleep 1
  done
  return 0
}

wait_for "$STATE/.ready" 10 || fail "the sidecar never wrote a heartbeat"
grep -q '"project_dir":"'"$PROJ"'"' "$STATE/.ready" || fail "heartbeat does not name the project dir: $(cat "$STATE/.ready")"

# --- success path -----------------------------------------------------------
cat >"$STATE/request.json.tmp" <<EOF
{"target":"v4.0.0","from":"v4.0.0-beta.8","requested_at":$(date +%s)}
EOF
mv "$STATE/request.json.tmp" "$STATE/request.json"
wait_for "$STATE/result.json" 30 || fail "no result.json after a request"
grep -q '"exit_code":0' "$STATE/result.json" || fail "success path reported a failure: $(cat "$STATE/result.json")"
grep -q '"up":"ok"' "$STATE/result.json" || fail "up step not marked ok"
grep -q '"target":"v4.0.0"' "$STATE/result.json" || fail "result lost the target"
[ -f "$STATE/request.json" ] && fail "the request was not claimed"
# The project name must be pinned with -p: without it compose derives the project
# from the directory this sidecar mounts the deployment at (/work), which is a
# PARALLEL stack with its own empty data volume. The sidecar falls back to the
# directory name when its container carries no compose label — which is this test's
# situation, so the fallback name is what the calls must carry.
grep -q 'compose -p project pull meta-gateway' "$CALLS" || fail "compose pull was not run with the project pinned: $(cat "$CALLS")"
grep -q 'compose -p project up -d --no-build --no-deps meta-gateway' "$CALLS" || fail "compose up was not run with the service scope: $(cat "$CALLS")"
[ "$(cat "$WORK/applied_project")" = "$HOST_PROJECT" ] || fail "compose up did not resolve /data from the host project"

# --- failure path -----------------------------------------------------------
rm -f "$STATE/result.json"
echo 1 >"$WORK/up_exit"
cat >"$STATE/request.json.tmp" <<EOF
{"target":"v4.0.1","requested_at":$(date +%s)}
EOF
mv "$STATE/request.json.tmp" "$STATE/request.json"
wait_for "$STATE/result.json" 30 || fail "no result.json after the failing request"
grep -q '"exit_code":1' "$STATE/result.json" || fail "failure path reported success: $(cat "$STATE/result.json")"
grep -q '"up":"failed"' "$STATE/result.json" || fail "the failing step is not named"
grep -q 'recreating meta-gateway' "$STATE/result.json" || fail "the log tail was not carried into the result"
echo 0 >"$WORK/up_exit"

# 镜像来源不匹配时必须拒绝更新，且不得开始拉取或重建容器。
for mismatch in running_image config_image; do
  rm -f "$STATE/result.json"
  : >"$CALLS"
  echo 'unrelated/meta-gateway:latest' >"$WORK/$mismatch"
  printf '{"target":"v4.0.2","requested_at":%s}\n' "$(date +%s)" >"$STATE/request.json.tmp"
  mv "$STATE/request.json.tmp" "$STATE/request.json"
  wait_for "$STATE/result.json" 30 || fail "no result.json after image mismatch"
  grep -q '"exit_code":1' "$STATE/result.json" || fail "image mismatch reported success"
  grep -q 'update refused' "$STATE/result.json" || fail "image rejection was not explained"
  if grep -Eq 'compose .* (pull|up) ' "$CALLS"; then
    fail "image mismatch invoked pull or up: $(cat "$CALLS")"
  fi
  echo 'sise13/meta-gateway:latest' >"$WORK/$mismatch"
done

# 侧车找不到宿主机绑定目录时，不得让 Compose 用侧车路径启动新空库。
rm -f "$STATE/result.json"
: >"$CALLS"
: >"$WORK/host_project"
printf '{"target":"v4.0.3","requested_at":%s}\n' "$(date +%s)" >"$STATE/request.json.tmp"
mv "$STATE/request.json.tmp" "$STATE/request.json"
wait_for "$STATE/result.json" 30 || fail "no result.json after missing host bind source"
grep -q '"exit_code":1' "$STATE/result.json" || fail "missing host bind source reported success"
grep -q 'cannot resolve the host bind source' "$STATE/result.json" || fail "missing host bind source was not explained"
if grep -Eq 'compose .* (pull|up) ' "$CALLS"; then
  fail "missing host bind source invoked pull or up: $(cat "$CALLS")"
fi

echo "PASS: compose-updater contract (heartbeat, request/result, failure reporting, image source, host bind source)"
