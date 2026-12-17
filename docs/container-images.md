# 容器镜像：从 CNB 制品库拉取部署

服务器只 `docker pull`，不在服务器上构建。镜像由 CNB 在每次推送到 `main` 或推送 tag 时构建并推送到本仓库的 Docker 制品库，配置在 [`.cnb.yml`](../.cnb.yml) 的 `image-*` 流水线，实际命令在 [`tools/ci/build-image.sh`](../tools/ci/build-image.sh)。

在服务器上现构建的问题不是慢，而是**产物不可复现**：构建机器的 Node/Go/libvips 版本不同，出来的镜像摘要就不同，而主题运行时按摘要冻结。所以镜像统一在这里产出。

## 有哪些镜像

| 制品名   | 来源                | 用途                                                                                        |
| -------- | ------------------- | ------------------------------------------------------------------------------------------- |
| `core`   | `Dockerfile.core`   | Go 核心、后台静态产物、Astro 渲染、`sedge-image`、Node 24；所有一次性任务在进程内执行       |
| `updater`| `Dockerfile.updater`| 更新边车：查 CNB 稳定标签、请求核心备份、改 `.env`、`docker compose up -d core`、失败回滚   |

`compose.go.yml` 只引用这两个镜像。`updater` 可以独立停掉，不影响写作、预览、构建与发布。

## 标签

| 标签         | 何时出现         | 用途                                             |
| ------------ | ---------------- | ------------------------------------------------ |
| `sha-<8 位>` | 每次构建         | 精确对应提交，适合手工部署                       |
| `latest`     | 每次构建         | 最新一次构建的指针                               |
| `vX.Y.Z`     | 推送 tag 时      | 按 tag 名打标签；在线更新只认 `vX.Y.Z` 格式      |

`latest` 只代表“最新构建”，不代表“最新通过检查”：镜像流水线与 `validate` 并行。在线更新严格匹配正则 `^v[0-9]+\.[0-9]+\.[0-9]+$` 并按 SemVer 排序，绝不追踪 `latest` 或 `sha-*`。

非 tag 构建烧进二进制的 `releaseVersion` 是 `development`、`commit` 是完整 SHA，不伪造成 semver。tag 构建会先剥掉前导 `v`（`v1.2.3` 记成 `1.2.3`）：`tools/executor-entry.ts --describe` 只接受 `development` 或 `X.Y.Z` / `X.Y.Z-rc.N`。

## 拉取

```bash
docker login docker.cnb.cool -u <令牌所属账号> -p <只读包权限的访问令牌>
bash tools/deploy/pull-images.sh v0.1.0
```

脚本会拉取两个镜像并打印要写进 `.env` 的变量与镜像自检结果。一步生成目录、配置与 `.env` 用：

```bash
sudo bash tools/deploy/prepare-hosted.sh --tag v0.1.0 --origin https://admin.example.com
```

## 镜像里有什么

`core`：

- `/usr/local/bin/sedge`（Go 核心，CGO + SQLite）；
- `/usr/local/bin/sedge-image`（libvips 图片处理器，按需子进程）；
- `/app/apps/admin/dist`、`/app/apps/site`、`/app/packages`、`/app/themes`、`/app/tools`、`/app/node_modules`；
- `/app/tools/release.json` 与 `/app/tools/runtime-digest.txt`（启动时读取，不再靠环境变量手填）；
- `libvips42`、`ffmpeg`（提供 `ffprobe`）、Node 24；没有 Docker CLI、没有 ClamAV、没有 `apps/server`。

`updater`：

- `/usr/local/bin/sedge-updater`（纯 Go、无 CGO）；`debian:bookworm-slim` 上加 `ca-certificates`、`docker-ce-cli` 与 `docker-compose-plugin`；
- `mem_limit: 192m`、`pids_limit: 128`、`GOMEMLIMIT=64MiB`；实测冷拉取峰值 45.59 MiB、缓存命中 16.17 MiB，空闲远低于限额。
