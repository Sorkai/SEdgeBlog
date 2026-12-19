#!/usr/bin/env bash
# Prepare one Go instance for a 1Panel-managed compose project.
#
# Usage:
#   sudo bash tools/deploy/prepare-hosted.sh --tag v0.1.0 --origin https://admin.example.com
#
# The script pulls the two images, writes the private configuration the core
# reads, and puts a compose file next to it. It never overwrites an existing
# file: re-running only fills gaps, so a live instance keeps its configuration.
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
用法：sudo bash tools/deploy/prepare-hosted.sh --tag <镜像标签> --origin <管理站地址> [选项]

  --tag            v1.2.3（推荐）或 sha-<8 位>
  --origin         管理站 HTTPS 地址，如 https://admin.example.com
  --root           安装根目录，默认 /opt/sedgeblog
  --compose-dir    1Panel 编排目录，默认 $SEDGE_ROOT/compose
  --profile        compact / standard / balanced / throughput / auto，默认 auto
  --port           核心监听端口，默认 3000，只绑 127.0.0.1
  --registry       镜像仓库前缀，默认 docker.cnb.cool/sorkai/sedgeblog
EOF
  exit 1
}

tag=''
origin=''
root='/opt/sedgeblog'
compose_dir=''
profile='auto'
port='3000'
registry="${SEDGE_REGISTRY:-docker.cnb.cool/sorkai/sedgeblog}"

while [ $# -gt 0 ]; do
  case "$1" in
    --tag) tag="${2:-}"; shift 2 ;;
    --origin) origin="${2:-}"; shift 2 ;;
    --root) root="${2:-}"; shift 2 ;;
    --compose-dir) compose_dir="${2:-}"; shift 2 ;;
    --profile) profile="${2:-}"; shift 2 ;;
    --port) port="${2:-}"; shift 2 ;;
    --registry) registry="${2:-}"; shift 2 ;;
    -h | --help) usage ;;
    *) echo "未知参数：$1" >&2; usage ;;
  esac
done

fail() {
  echo "错误：$*" >&2
  exit 1
}
step() {
  echo
  echo "==> $*"
}

[ -n "$tag" ] || { echo "缺少 --tag" >&2; usage; }
[ -n "$origin" ] || { echo "缺少 --origin" >&2; usage; }
[ -n "$compose_dir" ] || compose_dir="$root/compose"

[[ "$root" =~ ^/[A-Za-z0-9._/-]+$ ]] || fail "--root 必须是绝对路径且只含字母、数字、. _ / -"
[ "$root" != '/' ] || fail "--root 不能是根目录"
[[ "$compose_dir" =~ ^/[A-Za-z0-9._/-]+$ ]] || fail "--compose-dir 必须是绝对路径且只含字母、数字、. _ / -"
[[ "$origin" =~ ^https://[A-Za-z0-9.-]+$ ]] || fail "--origin 必须是 https:// 开头的裸主机名（不带路径和端口）"
case "$profile" in
  auto | compact | standard | balanced | throughput) ;;
  *) fail "--profile 取 auto、compact、standard、balanced 或 throughput" ;;
esac
[[ "$port" =~ ^[0-9]+$ ]] && [ "$port" -ge 1 ] && [ "$port" -le 65535 ] || fail "--port 必须是 1–65535 的数字"
[[ "$tag" =~ ^[A-Za-z0-9._-]+$ ]] || fail "--tag 格式无效"

host="${origin#https://}"
config="$root/config"

step "检查环境"
[ "$(uname -s)" = 'Linux' ] ||
  fail "本脚本面向 Linux 部署主机（依赖 GNU coreutils 与 1000:1000 的 uid 语义）；当前是 $(uname -s)"
[ "$(id -u)" -eq 0 ] || fail "请用 root 运行（sudo）；目录要建成 1000:1000 并收紧到 0600"
command -v docker >/dev/null 2>&1 || fail "缺少 docker 命令"
[ -S /var/run/docker.sock ] || fail "/var/run/docker.sock 不存在或不是 socket"
data_root="$(docker info --format '{{.DockerRootDir}}')"
case "$root/" in
  "$data_root"/*) fail "--root 不能位于 Docker data-root（$data_root）内：Docker 会拒绝这里的绑定挂载" ;;
esac
echo "根目录 $root；编排目录 $compose_dir；data-root $data_root"

step "创建目录"
install -d -m 755 "$root"
# 边车以 1000:1000 运行改写 .env 与上一次的 .env.bak，需要编排目录本身可写。
umask 077
install -d -m 700 -o 1000 -g 1000 "$compose_dir"
for name in config data credentials updater-socket updater-state; do
  install -d -m 700 -o 1000 -g 1000 "$root/$name"
done
echo "已就绪：config data credentials updater-socket updater-state"

step "拉取镜像 $tag"
core_image="$registry/sedge-core:$tag"
updater_image="$registry/sedge-updater:$tag"
docker pull "$core_image"
docker pull "$updater_image"

run_frozen() {
  local -a options=()
  while [ $# -gt 0 ] && [ "$1" != '--' ]; do
    options+=("$1")
    shift
  done
  [ "${1:-}" = '--' ] || fail 'run_frozen 用法：[docker 参数...] -- <镜像> <命令...>'
  shift
  local image="${1:-}"
  [ -n "$image" ] || fail 'run_frozen 缺少镜像'
  shift
  docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    --read-only --tmpfs=/tmp:rw,nosuid,nodev,noexec,size=64m \
    ${options[@]+"${options[@]}"} "$image" "$@"
}

write_once() {
  local target="$1"
  local content="$2"
  if [ -L "$target" ]; then
    fail "拒绝写入符号链接：$target"
  fi
  if [ -e "$target" ]; then
    echo "已存在，保留：$target"
    return 0
  fi
  local tmp
  tmp="$(mktemp "$(dirname "$target")/.sedge-tmp.XXXXXX")"
  printf '%s' "$content" >"$tmp"
  chown 1000:1000 "$tmp" 2>/dev/null || true
  chmod 600 "$tmp"
  mv -n "$tmp" "$target"
  rm -f "$tmp"
  echo "已生成：$target"
}

step "生成资源配置"
if [ -f "$config/resources.yaml" ]; then
  echo "已存在，保留原档位：$config/resources.yaml"
else
  # generate 从不拒绝小机器：额度不足只写警告，档位仍会生成。
  run_frozen -v "$config:/run/config" -- "$core_image" resources generate \
    --profile "$profile" --output=/run/config/resources.yaml >/dev/null
  chown 1000:1000 "$config/resources.yaml"
  chmod 600 "$config/resources.yaml"
  echo "已生成：$config/resources.yaml"
fi

read_core_yaml_field() {
  awk -v key="$1:" '
    /^core:/ { in_core=1; next }
    in_core && /^[^[:space:]#]/ { in_core=0 }
    in_core {
      line=$0
      sub(/#.*$/, "", line)
      if (line ~ ("^[[:space:]]+" key "[[:space:]]*")) {
        sub("^[[:space:]]+" key "[[:space:]]*", "", line)
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", line)
        print line
        exit
      }
    }
  ' "$config/resources.yaml"
}

core_memory="$(read_core_yaml_field memory)"
core_cpu="$(read_core_yaml_field cpu)"
go_target="$(read_core_yaml_field goMemoryTarget)"
[ -n "$core_memory" ] || fail "无法从 resources.yaml 读出 core.memory"
[ -n "$core_cpu" ] || fail "无法从 resources.yaml 读出 core.cpu"
[ -n "$go_target" ] || fail "无法从 resources.yaml 读出 core.goMemoryTarget"

normalize_memory_m() {
  local raw="$1"
  if [[ "$raw" =~ ^([0-9]+)[Mm][Ii]?[Bb]?$ ]]; then
    echo "${BASH_REMATCH[1]}m"
  elif [[ "$raw" =~ ^([0-9]+)[Gg][Ii]?[Bb]?$ ]]; then
    echo "$((BASH_REMATCH[1] * 1024))m"
  else
    fail "无法将内存值转换为 Docker Compose m 单位：$raw"
  fi
}

ceil_positive_int() {
  awk -v v="$1" 'BEGIN {
    if (v + 0 <= 0) { print 1; exit }
    n = int(v)
    if (v + 0 > n) n += 1
    if (n < 1) n = 1
    print n
  }'
}

core_memory_m="$(normalize_memory_m "$core_memory")"
go_maxprocs="$(ceil_positive_int "$core_cpu")"
resolved_profile="$(sed -n 's/^profile: *//p' "$config/resources.yaml" | head -n 1)"
case "$resolved_profile" in
  compact) node_max_old_space='384' ;;
  balanced) node_max_old_space='768' ;;
  throughput) node_max_old_space='1024' ;;
  *) node_max_old_space='512' ;;
esac
echo "档位 ${resolved_profile}：core $core_memory ($core_memory_m) / $core_cpu vCPU (GOMAXPROCS=$go_maxprocs) / Go $go_target / Node ${node_max_old_space}MB"

# doctor 只报告，不阻断：内存不足时打印 [WARN]，退出码仍是 0。
if ! run_frozen -v "$config:/run/config:ro" -- "$core_image" resources doctor --source=/run/config/resources.yaml >/dev/null; then
  echo "警告：资源自检未通过，请检查上面的输出；这不影响继续安装" >&2
fi

step "生成私有配置"
write_once "$config/targets.json" "[]
"
if [ -L "$config/security-keyring.json" ]; then
  fail "拒绝写入符号链接：$config/security-keyring.json"
fi
if [ ! -e "$config/security-keyring.json" ]; then
  key="$(head -c 32 /dev/urandom | base64 | tr -d '\n')"
  write_once "$config/security-keyring.json" "{\"active\":\"k1\",\"keys\":{\"k1\":\"$key\"}}
"
fi

step "写入 .env"
env_file="$compose_dir/.env"
docker_gid="$(stat -c '%g' /var/run/docker.sock)"
if [ -L "$env_file" ]; then
  fail "拒绝写入符号链接：$env_file"
fi
if [ -e "$env_file" ]; then
  echo "已存在，未改动：$env_file（换版本请改 SEDGE_CORE_IMAGE 后重跑，或交给在线更新）"
else
  env_tmp="$(mktemp "$compose_dir/.env.XXXXXX")"
  cat >"$env_tmp" <<EOF
SEDGE_ROOT=$root
SEDGE_COMPOSE_DIR=$compose_dir
SEDGE_CORE_IMAGE=$core_image
SEDGE_UPDATER_IMAGE=$updater_image
SEDGE_IMAGE_REPO=$registry/sedge-core
SEDGE_AUTH_ORIGINS=$origin
SEDGE_AUTH_RP_ID=$host
SEDGE_DOCKER_GID=$docker_gid
SEDGE_PORT=$port
SEDGE_CORE_MEMORY=$core_memory_m
SEDGE_CORE_CPU=$core_cpu
SEDGE_GO_MEMORY_TARGET=$go_target
SEDGE_GO_MAXPROCS=$go_maxprocs
SEDGE_NODE_MAX_OLD_SPACE_MB=$node_max_old_space
SEDGE_ASSET_AVIF=0
EOF
  chown 1000:1000 "$env_tmp"
  chmod 600 "$env_tmp"
  mv -n "$env_tmp" "$env_file"
  rm -f "$env_tmp"
  echo "已生成：$env_file"
fi

step "放置编排文件"
compose_src="$(cd -- "$(dirname -- "$0")/../.." 2>/dev/null && pwd)/deploy/go/compose.hosted.yml"
[ -f "$compose_src" ] || fail "找不到 $compose_src"
if [ -L "$compose_dir/docker-compose.yml" ]; then
  fail "拒绝写入符号链接：$compose_dir/docker-compose.yml"
fi
if [ -e "$compose_dir/docker-compose.yml" ]; then
  echo "已存在，未改动：$compose_dir/docker-compose.yml"
else
  install -o 1000 -g 1000 -m 600 "$compose_src" "$compose_dir/docker-compose.yml"
  echo "已就绪：$compose_dir/docker-compose.yml"
fi

cat <<EOF

==> 完成。下一步：
  1. 先建号（核心必须处于停止状态，它独占数据库写锁）：
       把初始密码写进 $config/initial-password 并 chown 1000:1000，然后：
       cd $compose_dir
       docker compose -p sedgeblog-go run --rm -T --no-deps core setup \\
         --db=/data/blog.sqlite --username admin --password-file=/run/config/initial-password
     建号成功后删掉 initial-password。
  2. 启动核心：docker compose -p sedgeblog-go up -d core
  3. 自检：sudo bash tools/deploy/verify-hosted.sh --root $root --compose-dir $compose_dir
  4. 需要在线更新时再启动更新边车：docker compose -p sedgeblog-go up -d updater
     不启动它不影响写作、预览、构建与发布。
EOF
