# 发布准备

本文用于站长把当前代码部署成博客。现在只有一条生产路线：两个镜像（`sedge-core`、`sedge-updater`）加一份 1Panel Compose 编排。Node 兼容核心、一次性执行器与 TUF 在线更新已删除，历史说明见[归档](archive/)。

当前代码状态与门禁结果见[开发交接](codex-handoff.md)、[本轮证据](evidence/core-runtime-consolidation-2026-11-30.md)与[上线前审计](evidence/pre-launch-audit-2026-11-30.md)。

## 1. 固定候选版本

在干净 checkout 中记录 Git 提交，使用 Node.js 24.16+（小于 25）和锁文件安装：

```sh
git rev-parse HEAD
npm ci
npm run verify
npm run verify:go
npm run test:go:native
```

`npm run verify` 是 CNB `validate` 流水线的本地复现；`verify:go` 是 `go vet` + `go test -race`。原生媒体测试在没有 libvips 的机器上会跳过，不算通过——需要真实验收时在 Linux 主机或容器内跑。

## 2. 构建与检查镜像

```sh
docker build -f Dockerfile.core -t sedge-core:local .
docker build -f Dockerfile.updater -t sedge-updater:local .
docker run --rm sedge-core:local version
docker run --rm sedge-core:local resources generate --profile compact
docker run --rm sedge-updater:local version
```

单核容器冒烟（真实镜像、只读根、非 root、无 Docker CLI/socket、`/health`、`sedge-image`、Node 入口）：

```sh
python3 tests/go-production-stack.py --i-understand-this-is-synthetic
```

它只覆盖容器边界；浏览器旅程、预览、发布与恢复由 Go 测试与本机验收覆盖，不能互相替代。

## 3. 部署

按[Go 容器运行](go-container-deployment.md)建目录、生成配置、建号、启动；或用一条命令：

```sh
sudo bash tools/deploy/prepare-hosted.sh --tag v0.1.0 --origin https://admin.example.com
```

首次验收把 `config/targets.json` 设为 `[]`，确认没有发布目标也能正常写作、预览和本地构建。

## 4. 上线门槛

| 门禁 | 要求 | 当前状态 |
| --- | --- | --- |
| 仓库与隐私 | `npm run check:repository && npm run check:private && npm run check:history` | 本地通过 |
| 前端与共享包 | `npm run verify`（类型、lint、主题 XSS、单测、两个前端构建、分包预算、许可） | 本地通过 |
| Go | `npm run verify:go` | 本地通过 |
| 原生媒体 | `npm run test:go:native`（需要 libvips） | Docker Linux 已通过（2026-11-30）；目标机待复核 |
| 容器边界 | `tests/go-production-stack.py` | Docker Desktop Linux 13/13 通过（2026-11-30） |
| 真实浏览器 | `npx playwright test`（三个引擎） | Chromium 已通过；Firefox/WebKit 待补 |
| 目标主机 | 2/4/8/16 GiB 实机、24 小时持续负载、反向代理与备份恢复 | 尚未在本轮完成，需在目标机执行 |
| 在线更新 | 从 `v0.1.0` 升到 `v0.1.1`、坏镜像回滚、边车空闲 RSS < 64 MiB 且冷拉取峰值低于 192 MiB 限额 | 单元、编排与 192m 限额压测通过；实机升级/回滚待私有标签 |

## 5. 域名切换与旧站

生产域名切换、生产内容导入与旧站下线仍需站长明确授权。本仓库本轮只完成代码与本地/CI 验收，没有执行任何生产操作。
