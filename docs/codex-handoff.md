# SEdgeBlog 开发交接

文档维护：2026-11-30。当前架构只有一个权威说明：[核心运行时合并设计](core-runtime-consolidation-design.md)。旧过程保留在 `docs/archive/`，其中 Node 兼容核心、多镜像执行器、ClamAV 扫描与 TUF 在线更新**已删除，不再是可选路线**。

## 本轮：核心运行时合并（2026-11-30）

### 已完成

- **阶段 1 删冗余**：删除 `apps/server/`、根 `Dockerfile`、`compose.yaml`、`tools/docker-smoke.mjs`、`tools/media-legacy*`、`tools/migration/{http-differential,takeover-rehearsal,export-baseline,verify-baseline}*`、`internal/migrationtest/`；删除 ClamAV 全栈（Go 路由/策略/补扫/表、契约、前端页面、AI 技能、测试）；删除 `.github/workflows/online-update-*`、`tools/update-release/`、`internal/updatefeed/` 与旧 `internal/updater/`。
- **阶段 2 合运行时**：`internal/executor` 重写为进程内本地执行器（`build`/`render`/`theme-inspect` 走 Node 子进程，`image` 走 `sedge-image`，`inspect` 走纯 Go `internal/mediaprobe` + `ffprobe`），上传改为 `uploadtask.Execute` 进程内执行并直读内存凭据；删除 `cmd/sedge-runner`、`cmd/sedge-upload`、`internal/runner`、五个 Dockerfile 与控制器编排；`resources` 精简为四档 + 只警告不拒绝；`Dockerfile.core` 集成 Node 24、libvips、ffmpeg、`sedge-image` 与内置运行时摘要。
- **阶段 3 极简更新边车**：新增 `cmd/sedge-updater`、`internal/updater`（Unix socket 协议 + client）、`internal/updaterhost`（Registry v2 标签、`.env` 原子改写、compose 滚动、健康轮询、失败回滚）；核心新增 `POST /internal/backup`（共享凭据文件），`/health` 返回版本；`Dockerfile.updater` 用 docker-cli + compose plugin；`.cnb.yml` 只保留 `image-core` 与 `image-updater`。
- **数据库**：`LatestGoSchema` 收敛为 1，初始建表不再包含扫描、执行器调度、上传密文或多源更新表；`asset_sources` 去掉 `scan_state`/`scan_version`。
- **契约与前端**：`packages/contracts` 删除扫描与旧更新模型，`updates.ts` 只剩稳定标签、运行状态与状态查询；后台「系统更新」改为最小页面，素材库去掉扫描列与补扫按钮，AI 授权页去掉更新范围。

### 验证

见[本轮证据](evidence/core-runtime-consolidation-2026-11-30.md)。摘要：

- `npm run check:repository && npm run check:private && npm run check:ai` 通过；
- `npm run check && npm run lint && npm run check:themes && npm test` 通过（根 136 项、后台 89 项，合计 225）；
- `npm run build -w @sedge/admin && npm run check:bundles && npm run build -w @sedge/site` 通过；
- `npm run verify:go` 通过（`go vet` + `go test -race`）；
- `npm run check:format && npm run check:dependency-licenses` 通过；
- `python3 tools/install/test_install.py` 通过。

### 未在本轮完成

- `npm run test:go:native` 与 `tests/go-production-stack.py` 已在补充轮的 Docker Linux 环境执行通过；macOS 本机仍缺 libvips。
- 在线更新的真实升级/回滚需要私有仓库中的两个稳定标签（`v0.1.0` → `v0.1.1`），目前只做单元、编排与限额压测。
- 目标 Linux 主机的 2/4/8/16 GiB 实机矩阵与 24 小时负载未执行。

### 已知取舍

- 预览与构建共用同一套 Node 运行时；`build` 与 `render` 各 1 并发，构建期间预览会排队。
- 上传失败不再保留加密凭据；进程重启后重试靠远端 `Inspect` 与 checkpoint 幂等，而不是恢复密文。
- 主题运行时摘要由镜像构建时写入 `tools/runtime-digest.txt`；本地开发首次启动会调用 Node 计算一次。

## 补充轮：上线前全栈审计与质量加固（2026-11-30，已合入 `main`）

- 完成面向正式上线的六大领域深审与分批加固，详见[上线前审计与部署就绪报告](evidence/pre-launch-audit-2026-11-30.md)。
- 核心加固成果：`sedge-core` 裁剪至 1.56 GB（-395.5 MB）、`sedge-updater` 提额至 `192m`/`128` PIDs 并隔离 `/updater-state`、补齐 `sedge recover-account` 离线恢复解锁命令、补齐 `uploadtask` 与 `Updates.vue` 回归测试、修复容器全量备份与纯库恢复内置主题重物化、清理架构瘦身死脚本与过时 `.env.example`；全量单测（225 项）、原生 Go 测试、Playwright E2E 与双路径容器灾备实测通过。

## 文档对齐（2026-11-30）

- 以当前代码为准复核全部活跃文档，修正恢复/导入命令、失效测试引用、旧构建拓扑、边车限额与凭据路径；`docs/release-acceptance-ledger.md` 按 CNB 与两镜像重写，`docs/README.md` 区分当前文档与历史设计。
- 详见 [CHANGELOG](../CHANGELOG.md) 的「文档全面对齐两镜像现状」。

## 历史

2026-11-23 之前的 Go 依赖升级、审查修复与迁移证据见 `docs/archive/` 和[变更记录](../CHANGELOG.md)。那些记录里的命令与路径按当时架构书写，不能直接用于当前实例。
