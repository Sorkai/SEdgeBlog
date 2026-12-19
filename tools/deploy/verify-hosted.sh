#!/usr/bin/env bash
# Post-start self-check. Read-only: it never edits configuration or restarts a
# container. Every item is judged independently and the exit status is the sum,
# so one run shows every problem instead of one at a time.
#
# Usage: sudo bash tools/deploy/verify-hosted.sh --root /opt/sedgeblog --compose-dir /opt/sedgeblog/compose
set -uo pipefail

root='/opt/sedgeblog'
compose_dir=''
project='sedgeblog-go'

while [ $# -gt 0 ]; do
  case "$1" in
    --root) root="${2:-}"; shift 2 ;;
    --compose-dir) compose_dir="${2:-}"; shift 2 ;;
    --project) project="${2:-}"; shift 2 ;;
    -h | --help)
      echo "用法：bash tools/deploy/verify-hosted.sh [--root /opt/sedgeblog] [--compose-dir DIR] [--project sedgeblog-go]" >&2
      exit 0
      ;;
    *) echo "未知参数：$1" >&2; exit 1 ;;
  esac
done
[ -n "$compose_dir" ] || compose_dir="$root/compose"

if [ "$(uname -s)" != 'Linux' ]; then
  echo "verify-hosted.sh 面向 Linux 部署主机；当前是 $(uname -s)。" >&2
  exit 1
fi

config="$root/config"
failures=0
ok() { printf '  [ok]   %s\n' "$*"; }
bad() {
  printf '  [fail] %s\n' "$*"
  failures=$((failures + 1))
}
warn() { printf '  [warn] %s\n' "$*"; }
section() { printf '\n%s\n' "$*"; }

container_id() {
  docker ps -q --filter "label=com.docker.compose.project=$project" \
    --filter "label=com.docker.compose.service=$1" 2>/dev/null | head -n 1
}

section "目录与权限"
for name in config data credentials updater-socket updater-state; do
  path="$root/$name"
  if [ ! -d "$path" ]; then
    bad "$path 不存在"
    continue
  fi
  owner="$(stat -c '%u:%g' "$path")"
  if [ "$owner" = '1000:1000' ]; then
    ok "$path 属于 1000:1000"
  else
    bad "$path 属于 $owner，应为 1000:1000（容器以非 root 运行）"
  fi
done
if [ -d "$compose_dir" ]; then
  compose_owner="$(stat -c '%u:%g' "$compose_dir")"
  if [ "$compose_owner" = '1000:1000' ]; then
    ok "$compose_dir 属于 1000:1000"
  else
    bad "$compose_dir 属于 $compose_owner，应为 1000:1000（updater 需要原子写入 .env 与 .env.bak）"
  fi
else
  bad "$compose_dir 不存在"
fi

section "环境变量"
env_file="$compose_dir/.env"
if [ -f "$env_file" ]; then
  ok "$env_file 存在"
  for name in SEDGE_ROOT SEDGE_CORE_IMAGE SEDGE_AUTH_ORIGINS SEDGE_AUTH_RP_ID SEDGE_CORE_MEMORY SEDGE_GO_MEMORY_TARGET SEDGE_IMAGE_REPO; do
    grep -q "^$name=" "$env_file" || bad "$env_file 缺少必填项 $name"
  done
  grep -q "^SEDGE_GO_MAXPROCS=" "$env_file" || warn "$env_file 缺少 SEDGE_GO_MAXPROCS（将回退默认 2）"
  if grep -q '^SEDGE_CORE_IMAGE=.*:latest$' "$env_file"; then
    warn "SEDGE_CORE_IMAGE 指向 latest；在线更新只认 vX.Y.Z，建议钉稳定版本"
  fi
  if [ -f "$compose_dir/docker-compose.yml" ]; then
    cf_owner="$(stat -c '%u' "$compose_dir/docker-compose.yml")"
    if [ "$cf_owner" = '1000' ] || [ -n "$(find "$compose_dir/docker-compose.yml" -perm -004 2>/dev/null)" ]; then
      ok "$compose_dir/docker-compose.yml 对 updater（uid 1000）可读"
    else
      bad "$compose_dir/docker-compose.yml 属于 uid $cf_owner 且不可被 uid 1000 读取；在线更新与回滚会失败"
    fi
  else
    bad "$compose_dir/docker-compose.yml 不存在"
  fi
  # 边车改的是 .env 里的 SEDGE_CORE_IMAGE 一行；属主不对时在线更新必定失败。
  env_owner="$(stat -c '%u' "$env_file")"
  if [ "$env_owner" = '1000' ]; then
    ok ".env 属于 1000，边车可改写"
  else
    bad ".env 属于 uid $env_owner；边车无法改 SEDGE_CORE_IMAGE，在线更新会失败"
  fi
else
  bad "$env_file 不存在"
fi

section "容器"
core="$(container_id core)"
updater="$(container_id updater)"
if [ -n "$core" ]; then
  ok "core 容器运行中：${core:0:12}"
  state="$(docker inspect --format '{{.State.Status}}' "$core")"
  [ "$state" = 'running' ] || bad "core 状态为 $state"
  core_uid="$(docker exec "$core" id -u 2>/dev/null || true)"
  if [ "$core_uid" = '1000' ]; then
    ok "core 以非 root uid 1000 运行"
  else
    bad "core 运行 uid 为 ${core_uid:-unknown}，应为 1000"
  fi
  ro_root="$(docker inspect --format '{{.HostConfig.ReadonlyRootfs}}' "$core" 2>/dev/null || true)"
  if [ "$ro_root" = 'true' ]; then
    ok "core 根文件系统只读"
  else
    bad "core 未开启只读根文件系统（ReadonlyRootfs=$ro_root）"
  fi
  cap_drop="$(docker inspect --format '{{json .HostConfig.CapDrop}}' "$core" 2>/dev/null || true)"
  if grep -q '"ALL"' <<< "$cap_drop"; then
    ok "core 已丢弃全部 Linux capabilities"
  else
    bad "core 未配置 cap_drop: ALL（$cap_drop）"
  fi
  if docker exec "$core" sh -c '[ ! -e /var/run/docker.sock ] && ! command -v docker >/dev/null 2>&1' 2>/dev/null; then
    ok "core 内无 Docker CLI 与 docker.sock"
  else
    bad "core 暴露了 Docker CLI 或 /var/run/docker.sock"
  fi
else
  bad "没有找到 core 容器"
fi
if [ -n "$updater" ]; then
  ok "updater 容器运行中：${updater:0:12}"
  rss="$(docker stats --no-stream --format '{{.MemUsage}}' "$updater" | awk '{print $1}')"
  echo "         updater 常驻内存 $rss（限制 192 MiB）"
  upd_uid="$(docker exec "$updater" id -u 2>/dev/null || true)"
  if [ "$upd_uid" = '1000' ]; then
    ok "updater 以非 root uid 1000 运行"
  else
    bad "updater 运行 uid 为 ${upd_uid:-unknown}，应为 1000"
  fi
  upd_ro="$(docker inspect --format '{{.HostConfig.ReadonlyRootfs}}' "$updater" 2>/dev/null || true)"
  if [ "$upd_ro" = 'true' ]; then
    ok "updater 根文件系统只读"
  else
    bad "updater 未开启只读根文件系统（ReadonlyRootfs=$upd_ro）"
  fi
  upd_cap="$(docker inspect --format '{{json .HostConfig.CapDrop}}' "$updater" 2>/dev/null || true)"
  if grep -q '"ALL"' <<< "$upd_cap"; then
    ok "updater 已丢弃全部 Linux capabilities"
  else
    bad "updater 未配置 cap_drop: ALL（$upd_cap）"
  fi
  if [ -S /var/run/docker.sock ] && [ -f "$env_file" ]; then
    live_gid="$(stat -c '%g' /var/run/docker.sock)"
    env_gid="$(sed -n 's/^SEDGE_DOCKER_GID=//p' "$env_file" | head -n 1)"
    if [ "$env_gid" = "$live_gid" ]; then
      ok "SEDGE_DOCKER_GID=$env_gid 与宿主 docker.sock GID 一致"
    else
      bad "SEDGE_DOCKER_GID=$env_gid 与宿主 docker.sock GID ($live_gid) 不一致"
    fi
  fi
else
  warn "updater 未启动；不影响博客读写、构建与发布，仅在线更新不可用"
fi

section "核心健康"
port="$(sed -n 's/^SEDGE_PORT=//p' "$env_file" 2>/dev/null | head -n 1)"
port="${port:-3000}"
health="$(curl -fsS --max-time 5 "http://127.0.0.1:$port/health" 2>/dev/null || true)"
if grep -q '"status":"ok"' <<< "$health"; then
  ok "GET /health 200：$health"
else
  bad "http://127.0.0.1:$port/health 未返回 200"
fi
if [ -n "$core" ]; then
  version="$(docker exec "$core" /usr/local/bin/sedge version 2>/dev/null || true)"
  if [ -n "$version" ]; then
    ok "核心版本：$version"
  else
    warn "无法读取核心版本"
  fi
  if docker exec "$core" sh -c 'command -v sedge-image >/dev/null' 2>/dev/null; then
    image_version="$(docker exec "$core" /usr/local/bin/sedge-image --version 2>/dev/null || true)"
    if [ -n "$image_version" ]; then
      ok "媒体处理器：$image_version"
    else
      bad "sedge-image --version 失败（图片能力会关闭）"
    fi
  else
    bad "容器内缺少 sedge-image"
  fi
  if docker exec "$core" ffprobe -version >/dev/null 2>&1; then
    ok "媒体探测：ffprobe 可用"
  else
    bad "容器内缺少 ffprobe 或不可执行"
  fi
  node_version="$(docker exec "$core" node --version 2>/dev/null || true)"
  if [ -n "$node_version" ]; then
    ok "Node 运行时：$node_version"
  else
    bad "容器内缺少 node（构建与预览不可用）"
  fi
  # 空闲时不应有子进程残留：直接扫描 /proc/[0-9]*，避免依赖 ps 且跳过 PID 1 与探测 sh 自身。
  children="$(docker exec "$core" sh -c 'c=0; for p in /proc/[0-9]*; do pid=${p#/proc/}; [ "$pid" = 1 ] && continue; [ "$pid" = "$$" ] && continue; c=$((c+1)); done; echo "$c"' 2>/dev/null || echo 0)"
  if [ "${children:-0}" -le 1 ]; then
    ok "空闲时无遗留子进程（当前 $children 个）"
  else
    warn "核心下仍有 $children 个子进程；刚执行过构建时属正常，持续存在请排查"
  fi
fi

section "配置"
if [ -f "$config/resources.yaml" ]; then
  ok "resources.yaml 存在"
  profile="$(sed -n 's/^profile: *//p' "$config/resources.yaml" | head -n 1)"
  echo "         档位：$profile"
else
  bad "$config/resources.yaml 不存在"
fi
if [ -f "$config/targets.json" ]; then
  ok "targets.json 存在"
else
  warn "targets.json 缺失；发布目标为空"
fi
if [ -f "$config/security-keyring.json" ]; then
  ok "security-keyring.json 存在"
  kr_owner="$(stat -c '%u' "$config/security-keyring.json")"
  if [ "$kr_owner" = '1000' ]; then
    ok "security-keyring.json 属于 uid 1000"
  else
    bad "security-keyring.json 属于 uid $kr_owner，应为 1000"
  fi
else
  bad "security-keyring.json 缺失；两步验证不可用"
fi
if [ -S "$root/updater-socket/updater.sock" ]; then
  ok "updater.sock 存在"
else
  warn "updater.sock 不存在；更新边车未运行时属正常"
fi

section "结论"
if [ "$failures" -eq 0 ]; then
  echo "全部检查通过。"
  exit 0
fi
echo "有 $failures 项失败，请按上面的 [fail] 逐项处理。"
exit 1
