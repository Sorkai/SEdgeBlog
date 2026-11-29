#!/usr/bin/env bash
# Pull the two production images for one tag and print the compose values.
#
# Usage:
#   bash tools/deploy/pull-images.sh v0.1.0
#
# The registry is private. Log in first (read-only package token is enough):
#   docker login docker.cnb.cool -u <account> -p <access-token>
set -euo pipefail

tag="${1:-}"
if [ -z "$tag" ]; then
  echo "usage: bash tools/deploy/pull-images.sh <tag>" >&2
  echo "  e.g. bash tools/deploy/pull-images.sh v0.1.0" >&2
  exit 1
fi

registry="${SEDGE_REGISTRY:-docker.cnb.cool/sorkai/sedgeblog}"
roles=(core updater)

for role in "${roles[@]}"; do
  echo "pulling ${registry}/sedge-${role}:${tag}"
  docker pull "${registry}/sedge-${role}:${tag}"
done

echo
echo '--- compose 环境变量 ---'
echo "SEDGE_CORE_IMAGE=${registry}/sedge-core:${tag}"
echo "SEDGE_UPDATER_IMAGE=${registry}/sedge-updater:${tag}"
echo "SEDGE_IMAGE_REPO=${registry}/sedge-core"

echo
echo '--- 镜像自检 ---'
docker run --rm --network=none "${registry}/sedge-core:${tag}" version
docker run --rm --network=none "${registry}/sedge-core:${tag}" resources check --source=/dev/null >/dev/null 2>&1 ||
  echo '（resources check 需要真实配置文件，跳过）'
docker run --rm --network=none "${registry}/sedge-updater:${tag}" version

echo
echo '要一步生成目录、配置与 .env，改用：'
echo "  sudo bash tools/deploy/prepare-hosted.sh --tag ${tag} --origin https://admin.example.com"
