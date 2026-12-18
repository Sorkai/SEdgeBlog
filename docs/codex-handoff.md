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
- Firefox/WebKit 已由 CNB `browser-e2e`（`SEDGE_E2E_ENGINES: chromium,webkit,firefox`）覆盖并通过，不再列为待验收；移动视口与触摸/屏幕阅读器仍待验收。

### 已知取舍

- 预览与构建共用同一套 Node 运行时；`build` 与 `render` 各 1 并发，构建期间预览会排队。
- 上传失败不再保留加密凭据；进程重启后重试靠远端 `Inspect` 与 checkpoint 幂等，而不是恢复密文。
- 主题运行时摘要由镜像构建时写入 `tools/runtime-digest.txt`；本地开发首次启动会调用 Node 计算一次。

## 本轮：上线前全栈质量审计（2026-12-18，分支 `audit/pre-deploy-quality-pass`）

基于 `main` @ `2f4d2f5`，12 个本地提交，未打标签、未推送制品库、未触发部署。完整报告见[审计证据](evidence/pre-deploy-quality-pass-2026-12-18.md)。

### 与上一轮报告的三处数字差异（务必以本轮为准）

上一轮 `pre-launch-audit-2026-11-30.md` 记录的 `golangci-lint` 78 条、`govulncheck` 0 洞、`npm audit` 0 洞均与实测不符：

- 静态检查真实基线是 **472 条**——golangci-lint 默认 `max-issues-per-linter=50` 静默截断。已在 `apps/core-go/.golangci.yml` 归零两项并固定 gofmt，本轮降到 237。
- `govulncheck` **4 个可达漏洞**：`golang.org/x/net@v0.63.0`（GO-2026-7051）与 `go-jose/v3@v3.0.5` 三项（上游无修复，经 `ory/fosite` 引入）。**两者现已全部消除**：x/net 升到 v0.64.0，fosite 整体移除。
- `npm audit` **19 个**，13 条 high 来自 `packages/publisher` 的 `wrangler` 依赖树。**high 及以上现已清零**（见下）。

### 已修复

8 项 P1：Registry token realm 未绑定 host 致凭据外泄；可视化编辑器应用正文失败后回写旧正文（真实数据丢失）；备份 busy 重试是死代码致 `sedge backup` 无限挂起（go-sqlite3 把 BUSY 吞成 `(false, nil)`）；执行器 `accepted` 任务目录无界增长；素材上传期限 24 小时（设计为 15 分钟）；worker 租约 45 秒过紧与 asset 租约丢失吞错；边车可被降级到旧标签；默认部署下限流桶退化为全实例共享。另有 1 条真实吞错（`alerts.go` 告警 INSERT 失败返回 nil）。

### 用户决策后的追加修复（5 个提交）

- `9c4d8fb` 升级 `golang.org/x/net` 到 v0.64.0，修 GO-2026-7051。
- `bdfc00e` 移除 ffmpeg 依赖链带入的 Mesa（`libgl1-mesa-dri` + `libllvm15`），core 镜像 **1.56 GB → 1.38 GB**。**不能用 apt purge**：ffmpeg 依赖 `libavdevice59 → libgl1`，purge 会连带删掉 ffmpeg 与 ffprobe，只能文件级删除后 `ldconfig`。`libicu72` 必须保留。
- `c3ccf18` 前端 4 项 P1 全部修复（plugins 请求阻断保存、5xx 错误吞没、AssetLibrary 过期响应、恢复副本无法丢弃）。恢复副本改用 BroadcastChannel 存活探测——`Editor.vue:487-489` 的注释已否决 sessionStorage 方案。
- `fb966f8` 移除 `ory/fosite`：govulncheck **4 → 0**，二进制 **54 MB → 32 MB**，编入包 692 → 423。顺带修正 `agent_management_extra.go` 把 `AgentIssuer` 当 `adminOrigin` 传给 `CreatePreviewAuthorized` 的隐性缺陷（AI 主题预览此前必须配 OAuth 才能用）。
- `10a306b` / `8f55cdd` / `c9ba947` CI 阻断修复：重算 Go 第三方许可（模块 93 → 47）、移除指向已删 `/oauth/authorize` 的 `resumeOAuth()` 死代码、修复 `npm run audit:dependencies`（`tar` → ^8.1.9、`wrangler` → 4.176.0、`cross-spawn` 修复版、`minimatch` 用 `overrides` 强制 ^11.0.18）。

### 验证

`npm run verify`、`npm run verify:go`（含 `-race`）、`npm test` 226/226、`npm run audit:dependencies`、`python3 tools/install/test_install.py` 6/6、`npm run check:format`、Playwright Chromium 8/8 一次通过、`tests/go-production-stack.py` 13/13、`govulncheck` 0 漏洞。

**CNB 在 `fb966f8` 上的实际结果**：`validate` 失败于「锁定依赖树安全审计」、`go-core` 失败于「第三方许可清单与解析」，两者均已修复；`browser-e2e`（chromium/webkit/firefox 三引擎）、`confidentiality-output`、`image-core`、`image-updater` 通过。

### 交接注意事项

- **E2E 首次失败是环境残留**：`GOPATH`/`.local/e2e-runtime/blog.sqlite` 若为旧 schema（`asset_sources` 仍含 `scan_state`），会报 `unsupported database schema`。移走该运行库即可，不是代码缺陷。
- **`packages/publisher` 不是死包**：被 4 个测试与一个迁移工具以相对路径引用且在门禁内，`Dockerfile.core:55` 已移除它。已删除的只有 `tests/helpers/frozen-artifact.ts`。
- **剩余 237 条静态检查已逐条核查**：errcheck 216 为惯用清理、defer 释放与测试 setup；ST1005 的 7 条是误报（以专有名词 `Google` 开头的**中文**错误串，不应改写）。
- **镜像瘦身待决策**：完整 `ffmpeg` 占 374 MiB（196 个包）而只用 `ffprobe`（本体 199 KB，链接 213 个动态库）；删二进制只省 4 MiB，需评估精简库方案。
- **前端重构顺序**：先补媒体上传 E2E → 抽 `useUploadQueue` → 补主题预览 E2E → 抽 `useThemePreview`。不可动 `loadVersion` 序号体系、幂等回执顺序、`begin()` 双序号与 milkdown 无损往返不变量。

## 补充轮：上线前全栈审计与质量加固（2026-11-30，已合入 `main`）

- 完成面向正式上线的六大领域深审与分批加固，详见[上线前审计与部署就绪报告](evidence/pre-launch-audit-2026-11-30.md)。
- 核心加固成果：`sedge-core` 裁剪至 1.56 GB（-395.5 MB）、`sedge-updater` 提额至 `192m`/`128` PIDs 并隔离 `/updater-state`、补齐 `sedge recover-account` 离线恢复解锁命令、补齐 `uploadtask` 与 `Updates.vue` 回归测试、修复容器全量备份与纯库恢复内置主题重物化、清理架构瘦身死脚本与过时 `.env.example`；全量单测（225 项）、原生 Go 测试、Playwright E2E 与双路径容器灾备实测通过。

## 文档对齐（2026-11-30）

- 以当前代码为准复核全部活跃文档，修正恢复/导入命令、失效测试引用、旧构建拓扑、边车限额与凭据路径；`docs/release-acceptance-ledger.md` 按 CNB 与两镜像重写，`docs/README.md` 区分当前文档与历史设计。
- 详见 [CHANGELOG](../CHANGELOG.md) 的「文档全面对齐两镜像现状」。

## 历史

2026-11-23 之前的 Go 依赖升级、审查修复与迁移证据见 `docs/archive/` 和[变更记录](../CHANGELOG.md)。那些记录里的命令与路径按当时架构书写，不能直接用于当前实例。
