# 核心运行时合并：实施证据（2026-11-30）

对应设计：[核心运行时合并设计](../core-runtime-consolidation-design.md)。本文件只记录实际执行了什么、结果如何、哪些没做，不含设计论证。

## 1. 范围

| 项 | 改前 | 改后 |
| --- | --- | --- |
| 生产镜像 | 6 个（core、updater、node、runner、executor、media、upload 中的六个） | **2 个**（`sedge-core`、`sedge-updater`） |
| 运行时进程 | core + controller + 一次性执行器容器 | **单进程**，按需 fork 子进程 |
| 在线更新 | TUF + sigstore + OCI layout + GitHub 发行工作流 | Registry v2 稳定标签 + 备份 + compose 滚动 |
| 资源档位 | 8 GiB 最低 | **2/4/8/16 GiB**，不足只警告 |
| 数据库 schema | 多步迁移 | `LatestGoSchema = 1` 单步 |

## 2. 删除清单

代码：`apps/server/`（Node 兼容核心）、`cmd/sedge-runner/`、`cmd/sedge-upload/`、`internal/runner/`、`internal/migrationtest/`、`internal/updatefeed/`、`internal/updateprotocol/`、旧 `internal/updater/`、`assets` 的五个扫描文件、`releaseworker/scan_gate_test.go`、`tools/update-release/`、`tools/media-legacy*`、`tools/executor-warm*.ts`、`tools/manage.ts`、`tools/migration/{http-differential,takeover-rehearsal,export-baseline,verify-baseline}*`。

镜像与编排：根 `Dockerfile`、`compose.yaml`、`Dockerfile.{executor,media,media-legacy,upload,runner,theme-builder}`、`compose.theme-runner.yaml`。

CI：`.github/workflows/online-update-{release,promote}.yml`；`.cnb.yml` 删 `container-node-compat` 与五条 `image-*`，加 `image-updater`。

数据库：`asset_rescan_jobs`、`scan_policy_operations`、`go_executor_disposals`、`go_execution_state` 四张表，以及 `asset_sources.scan_state`/`scan_version`、`go_executor_tasks.{executor_digest,epoch,fence,lease}` 七列。

前端：`UpdateSources.vue`、`UpdateVerification.vue`、`ThemeUpdates.vue`、`AssetScanControls.vue`、`ScanPolicySettings.vue`、`update-state.ts` 及对应测试。

依赖：`sigstore`、`go-tuf/v2`（`go mod tidy` 后 `go.sum` 减少 18 行）。

## 3. 新增与重写

| 位置 | 作用 |
| --- | --- |
| `internal/executor/process.go` | 进程组超时、`argv` 直传、有界输出、输出头与摘要校验 |
| `internal/executor/manager.go` | kinds 表：`build` 1 并发 / 10 分钟 / 96 MiB，`render`、`theme-inspect` 2 分钟，`media` 2 分钟 / 80 MiB，`inspect` 30 秒 / 并发 2 |
| `internal/executor/runners.go` | `runNode`、`runMedia`、`runInspect`、`ExtractInput` |
| `internal/mediaprobe/inspect.go` | 纯 Go 签名嗅探 + `ffprobe`；`imageprocess.Inspect` 委托此处 |
| `internal/updater/{protocol,client}.go` | socket 协议类型、`StableTag`、`CompareTags`、客户端 |
| `internal/updaterhost/{config,registry,compose,state,engine,server}.go` | Registry v2 Bearer、`.env` 原子改写、compose 滚动、健康检查、回滚、持久状态 |
| `cmd/sedge-updater/main.go` | 边车入口 |
| `internal/httpapi/update_routes.go` | `status`/`check`/`apply`/`runs/{id}`；边车缺失返回 `managed:false` |
| `internal/httpapi/internal_backup.go` | `POST /internal/backup`，共享凭据常数时间比较 |
| `internal/resources/resources.go` | 档位、`generate|compose|check|doctor`、`FrozenEnvironment` |
| `tools/executor-entry.ts` | 去掉 warm 模式，改读 `SEDGE_EXECUTOR_WORK` |
| `tools/print-runtime-digest.ts` | 构建期生成 `tools/runtime-digest.txt`，取代手填摘要 |
| `tools/e2e/core.sh` | 按需建二进制 + `setup` 种子 + `serve`，供 Playwright 使用 |

## 4. 门禁结果

本机 macOS（darwin/arm64），Node 24.22.3、Go 1.27.4、libvips 8.18.7：

| 检查 | 结果 |
| --- | --- |
| `go vet ./...` | 通过 |
| `go test -race ./...` | 通过，40 个包，无跳过 |
| `go test -tags native ./...` | 通过（libvips 真实图片流程） |
| `tests/installation-console-smoke.py` | 11 个用例全部通过 |
| CNB CI | 6 条流水线全绿，4m52s |
| `tsc --noEmit` | 0 错误 |
| ESLint | 1 个既有 warning（`apps/site` 既有代码） |
| 根测试（`node --test`） | 136 项通过 |
| 后台测试 | 87 项通过 |
| `build -w @sedge/admin`、`build -w @sedge/site` | 通过 |
| 分包预算 | 通过（`*updates*` → `src-*`，130000/36000） |
| `check:repository` | 827 个路径、105 份当前 Markdown |
| `check:private` | 0 违规 |
| `check:ai` | 9 个技能、61 项操作 |
| `check:format`、`check:dependency-licenses` | 通过 |
| `tools/install/test_install.py` | 5 项通过 |

本轮新增的单元测试（此前这四个包零测试）：

| 包 | 覆盖 |
| --- | --- |
| `internal/executor` | 输出头/摘要/尾字节/截断校验、子进程错误码、进程组超时、`errorCode` 过滤、有界缓冲 |
| `internal/mediaprobe` | 签名识别、类型错配、`ffprobe` 路径校验、流解析、编码白名单、尺寸/时长上限、坏 JSON |
| `internal/updater` | `StableTag` 15 例、`CompareTags` 语义序、终态判定 |
| `internal/updaterhost` | 只改 `SEDGE_CORE_IMAGE` 一行、重复键拒绝、原子写 0600、状态持久化、中断任务转失败、Bearer 换 token 与缓存、非 HTTPS realm 拒绝、备份回执校验、健康检查只认 200 |

## 5. 收尾时发现并修复的缺陷

| 缺陷 | 影响 | 修复 |
| --- | --- | --- |
| `RunProcess` 先返回解码错误、后返回子进程错误 | 子进程提前失败时报“输出头无效”，管理页看不到真实原因 | 判定顺序改为：子进程非零退出优先取其错误码 |
| 安装脚本以 root 运行不 `chown` 目录 | 容器（`1000:1000`）无法写 `data/` | `apply()` 对每个目录执行 `own()` |
| `.env` 建成 `root:root 0600` | 边车改不了 `SEDGE_CORE_IMAGE`，在线更新必失败 | 安装器与 `prepare-hosted.sh` 改为 `1000:1000`；`verify-hosted.sh` 把属主当失败项 |
| `compose/` 目录 root 所有 | 边车无法原子替换 `.env`（rename 需要目录写权限） | `prepare-hosted.sh` 把编排目录交给 `1000:1000` |
| `sigstore`/`go-tuf` 已无引用仍在 `go.mod` | 多余的供应链面与构建体积 | `go mod tidy`，并删除 `//go:build docker` 的过期媒体测试 |
| `internal/executor` 等四包零测试 | 重构核心无回归保护 | 补 6 个测试文件（见上表） |

## 5b. 首轮 CI 暴露的 CI 侧问题

上一节的四处是代码缺陷；CI 本身还有四处配置/环境问题，同一天修完才全绿：

| 现象 | 根因 | 修法 |
| --- | --- | --- |
| `validate`/`go-core`/`image-core` 同时倒在 `vue-tsc` | 删依赖时把仍在用的 `@types/qrcode` 一起删了；本机 `node_modules` 残留掩盖 | 补回 `apps/admin` 的 devDependency，重建 `package-lock`（顺带少 1767 行锁定记录） |
| `image-updater` 构建失败 | `docker-cli` 不是 Docker 仓库里的包名 | 改成 `docker-ce-cli` |
| `browser-e2e` 报 `go: command not found` | 套件改为启动真正的 `sedge` 二进制，Node 镜像没有编译器 | 新增 `tools/ci/install-go.sh`（同源 JSON 校验 sha256）并加模块缓存卷 |
| 许可门禁过期 | `go.mod` 去掉了 sigstore/go-tuf | 重算产物：模块 103 → 93 |

读失败日志要拼对两个 id：`/{repo}/-/build/logs/stage/{sn}/{pipelineId}/{stageId}`，`sn` 是 `cnb-97a-1k8l6qhgo`，`pipelineId` 是 `cnb-97a-1k8l6qhgo-001`。

## 6. 未覆盖的边界

- **真实宿主**：2 GiB 与 8 GiB Linux 主机各跑一次「安装 → 建号 → 发布」，包含 `verify-hosted.sh` 全绿。
- **持续负载**：24 小时 soak，观察子进程是否全部退出、内存是否回落。
- **备份恢复**：从后台备份做一次隔离恢复并切换。
- **更新回滚**：让边车拉到一个坏镜像，确认 `.env` 与旧镜像都恢复。
- **CNB 正式发行**：打 `vX.Y.Z` 标签触发双架构构建，再从服务器走一次在线更新。
- **单容器故障域**：一个失控构建会拖慢同容器 HTTP 请求，这是设计接受的代价，未做压测量化。

以上都需要目标机、域名或仓库权限，按[发布准备](../release-readiness.md)排期。
