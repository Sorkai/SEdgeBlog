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
for name in config data credentials updater-socket; do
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

section "环境变量"
env_file="$compose_dir/.env"
if [ -f "$env_file" ]; then
  ok "$env_file 存在"
  for name in SEDGE_ROOT SEDGE_CORE_IMAGE SEDGE_AUTH_ORIGINS SEDGE_AUTH_RP_ID SEDGE_CORE_MEMORY SEDGE_GO_MEMORY_TARGET; do
    grep -q "^$name=" "$env_file" || warn "$env_file 缺少 $name"
  done
  if grep -q '^SEDGE_CORE_IMAGE=.*:latest$' "$env_file"; then
    warn "SEDGE_CORE_IMAGE 指向 latest；在线更新只认 vX.Y.Z，建议钉稳定版本"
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
else
  bad "没有找到 core 容器"
fi
if [ -n "$updater" ]; then
  ok "updater 容器运行中：${updater:0:12}"
  rss="$(docker stats --no-stream --format '{{.MemUsage}}' "$updater" | awk '{print $1}')"
  echo "         updater 常驻内存 $rss（目标 < 20 MiB）"
else
  warn "updater 未启动；不影响博客读写、构建与发布，仅在线更新不可用"
fi

section "核心健康"
port="$(sed -n 's/^SEDGE_PORT=//p' "$env_file" 2>/dev/null | head -n 1)"
port="${port:-3000}"
health="$(curl -fsS --max-time 5 "http://127.0.0.1:$port/health" 2>/dev/null || true)"
if printf '%s' "$health" | grep -q '"status":"ok"'; then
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
  node_version="$(docker exec "$core" node --version 2>/dev/null || true)"
  if [ -n "$node_version" ]; then
    ok "Node 运行时：$node_version"
  else
    bad "容器内缺少 node（构建与预览不可用）"
  fi
  # 空闲时不应有子进程残留：一次性任务必须退出。
  children="$(docker exec "$core" sh -c 'ps -o pid,comm --ppid 1 --no-headers 2>/dev/null | wc -l' 2>/dev/null || echo 0)"
  if [ "${children:-0}" -le 3 ]; then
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
