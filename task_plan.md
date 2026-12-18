# SEdgeBlog 当前工作计划

## 当前状态

生产路线只有两个镜像：`sedge-core` 与可选的 `sedge-updater`。`build`、`render`、`media`、`inspect`、`upload` 全部在 `core` 进程内执行，Node 兼容核心、执行控制器、一次性执行器、ClamAV 扫描与 TUF 在线更新已删除。权威设计见[核心运行时合并设计](docs/core-runtime-consolidation-design.md)，实施与审计证据见：

- [核心运行时合并实施记录](docs/evidence/core-runtime-consolidation-2026-11-30.md)
- [上线前审计与部署就绪报告](docs/evidence/pre-launch-audit-2026-11-30.md)
- [开发交接](docs/codex-handoff.md)、[发布准备](docs/release-readiness.md)、[上线验收账本](docs/release-acceptance-ledger.md)

## 已完成

- [x] **架构合并**：6 镜像 → 2 镜像；`internal/executor` 改为进程内子进程（进程组超时、`argv` 直传、有界输出、按类型并发）；`internal/mediaprobe` 纯 Go 签名校验 + `ffprobe`；上传改为 `uploadtask.Execute` 进程内执行。
- [x] **数据库**：`LatestGoSchema = 1` 单步建表；`go_executor_tasks` 去掉 digest/epoch/fence/lease，`asset_sources` 去掉 scan 字段，扫描与旧更新表删除。
- [x] **在线更新**：`cmd/sedge-updater` + `internal/updater`/`internal/updaterhost`；Registry v2 稳定标签、`/internal/backup` 一致性备份、`.env` 原子改写、compose 滚动、90 秒健康检查与失败回滚；边车限额 `192m`/128 PIDs。
- [x] **安装与编排**：`tools/install/install.py` 只写文件；`Dockerfile.core`/`Dockerfile.updater`、`compose.go.yml`、`deploy/go/*`、`tools/deploy/*` 按两镜像重写；`core setup` 建号。
- [x] **资源档位**：`compact`/`standard`/`balanced`/`throughput` 对应 2/4/8/16 GiB，内存/swap/CPU 不足只打印 `[WARN]`，不阻断安装。
- [x] **上线前加固**：核心镜像 1.95 GB → 1.56 GB；边车提额并隔离 `/updater-state`；补齐 `sedge recover-account`；修复容器全量备份、纯库恢复内置主题重物化、执行器工作目录与备份代码清单。
- [x] **文档对齐**（2026-11-30）：全部活跃文档按当前代码校正命令、测试路径、边车限额与凭据路径；验收账本与文档导航重写。
- [x] **上线前全栈质量审计**（2026-12-18，分支 `audit/pre-deploy-quality-pass`，12 个本地提交）：修复 8 项 P1（Registry realm 凭据外泄、可视化编辑器回写旧正文、备份 busy 死代码致 CLI 无限挂起、执行器任务目录无界增长、上传期限 24 小时、worker 租约饥饿与 asset 租约吞错、边车降级无防护、默认限流桶退化）与 1 条真实吞错（告警 INSERT）；固化 `.golangci.yml` 关闭截断；静态检查 472 → 237。证据见[审计报告](docs/evidence/pre-deploy-quality-pass-2026-12-18.md)。

## 待完成（需要目标环境或明确授权）

- [x] **依赖漏洞处置**：`golang.org/x/net` 升到 v0.64.0；`ory/fosite` 整体移除，go-jose/v3 三项随之消失。`govulncheck` 4 → 0。`npm audit` high 及以上清零（`tar` ^8.1.9、`wrangler` 4.176.0、`cross-spawn` 修复版、`minimatch` 用 `overrides` 强制 ^11.0.18），仅剩 4 个 moderate（astro 降级才能修，不触发 high 阈值）。
- [x] **镜像瘦身**：移除 ffmpeg 依赖链带入的 Mesa，core 镜像 1.56 GB → 1.38 GB，`tests/go-production-stack.py` 13/13 通过，`tools/runtime-digest.txt` 仍 65 字节。
- [ ] **前端巨型文件治理**（用户决定先记录、暂不改）：按「先补媒体上传 E2E → 抽 `useUploadQueue` → 补主题预览 E2E → 抽 `useThemePreview`」顺序推进；不可动 `loadVersion` 序号体系、幂等回执顺序、`begin()` 双序号与 milkdown 无损往返不变量。
- [x] **前端 4 项 P1**：plugins 请求阻断保存、5xx 错误吞没、AssetLibrary 过期响应、恢复副本无法丢弃（BroadcastChannel 存活探测）全部修复。
- [x] **CI 阻断**：`validate`（`audit:dependencies`）与 `go-core`（第三方许可清单）两条失败均已修复。
- [ ] **E2E 覆盖补齐**：媒体上传全链路、主题预览与发布、备份恢复、系统更新、ContentList 批量操作当前完全无浏览器级覆盖；`draft-recovery.spec.ts` 需提前注册路由拦截并显式 `accept()` beforeunload 对话框。

- [ ] **目标机安装到发布**：在 2 GiB 与 8 GiB Linux 主机各跑一次 `install.py` → `core setup` → 启动 → 发布，记录 `/health`、构建峰值与磁盘余量。
- [ ] **24 小时持续负载**：按 `compact`/`standard`/`balanced`/`throughput` 实测 RSS、写延迟与磁盘增长，回填[上线验收账本](docs/release-acceptance-ledger.md) B 组。
- [ ] **在线更新实机演练**：私有仓库产出 `v0.1.0` 与 `v0.1.1` 后，在目标机验证备份、滚动、`/health` 与坏镜像回滚；边车冷拉取峰值 < 192 MiB 且 0 OOM。
- [ ] **备份与灾备**：在源主机不可用的前提下用新主机/新目录完成全量与纯库恢复，验证恢复锁、旧任务失效与主题重物化。
- [ ] **真实浏览器三引擎**：Playwright Chromium 已通过；Firefox/WebKit、移动视口、触摸与屏幕阅读器仍待验收。
- [ ] **Claude Code 客户端**：AI 操作的实际客户端验收仍需可用客户端与登录环境。
- [ ] **生产导入与切换**：旧站内容导入、域名切换、旧站下线分别取得明确授权后再执行。

## 边界

- 代码推送与私有 GitHub 提交不授权发布 `vX.Y.Z` 标签、生产部署或仓库公开。
- 主题与附件信任模型按单站长个人博客设计：不防恶意主题在构建期出网，也不防陌生访客上传恶意附件；保留非 root、只读根、`cap_drop: ALL`、无 Docker socket 等容器边界。
- 历史阶段、逐批实施细节与旧架构记录见 [progress.md](progress.md)、[CHANGELOG.md](CHANGELOG.md) 和 `docs/archive/`；那些命令与路径按当时架构书写，不能直接用于当前实例。
