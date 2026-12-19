# SEdgeBlog 上线前独立深度审计报告（2026-12-20）

- **审计基线**：`HEAD` @ `d5cf261`（双镜像架构：`sedge-core` + 可选 `sedge-updater`）
- **审计方式**：只读静态审计、跨模块调用链追踪与本地验证（未修改业务代码，未触碰 `资料/补充/` 与 `.local/`，未访问任何线上域名、对象存储桶或外部账号）
- **审计范围**：公网请求入口、反代信任链、鉴权/CSRF/Step-Up、AI/MCP、子进程执行器、压缩包与主题管线、媒体/图片处理、多云存储与上传、SQLite 并发与备份恢复、后台调度与发布/部署/搜索推送/通知、更新边车状态机、容器镜像与部署/CI 脚本、Vue 3 后台、Astro 静态站与渲染契约

## 执行与实测基线

| 检查项 | 结果 |
| --- | --- |
| `cd apps/core-go && go vet ./...` | 通过 |
| `cd apps/core-go && go test -race -count=1 ./...` | 全部 Go 包通过（未含需原生 libvips/容器环境的 `-tags native`） |
| `cd apps/core-go && golangci-lint run --disable=errcheck` | 21 条非 `errcheck` 静态提示 |
| `shellcheck tools/deploy/*.sh tools/ci/*.sh tools/e2e/*.sh` | 通过 |
| `npm run check:themes` | 通过（29 个 `.astro` 文件） |
| `npm run check:private` | 通过（0 违规） |
| `npm audit --audit-level=low` | 0 high/critical；剩 4 条 `astro -> svgo -> css-select/css-what` moderate（修复需降级 astro） |
| `govulncheck` | 本机未安装（建议在 CI 或目标机补跑） |

## 总体结论

- 未发现可直接利用的 **P0** 漏洞（未证实无认证 RCE、SQL 注入、存储/DOM XSS 或预览沙箱逃逸）。
- 共证实 **11 项 P1**（建议上线公网前必改）、**25 项 P2** 及若干 **P3** 与可优化项。
- **对 `d5cf261` 刚合并的 7 项修复的复核**：其中 `Store.ReadTx` + `_txlock=deferred` 与 `/health` 豁免经核查无误；但其余多项存在**残余缺陷或新边界问题**——见 **#1**（`backupMadeProgress` 首步 `BUSY` 锁死）、**#12**（回滚失败后再次 `Apply` 覆盖 `.env.bak`）、**#13**（`waitHealthy` 90s 与单次版本校验）、**#15**（`resolveRequestOrigin` 取首条 XFP 且 `agent_publishing.go` 漏改）、**#16**（`viewLimiter` 10,000 键全局 DoS）及性能项 **#3**（`cleanupExpiredState` 缺二级索引且吞错）。

---

## 问题总览

| 编号 | 级别 | 确定性 | 摘要 | 关键位置 |
| --- | --- | --- | --- | --- |
| #1 | P1 | 已证实 | **[`d5cf261` 残余]** `backupMadeProgress` 首步遇 `BUSY` 仍会锁死 `lastRemaining=0`，退化为 30s 硬超时 | `apps/core-go/internal/operations/files.go:230-273` |
| #2 | P1 | 已证实 | Astro 构建子进程 `detached: true` 逃逸 Go `Setpgid` 进程组强杀 | `packages/theme-tools/src/build.ts:138-161` |
| #3 | P1 | 已证实 | 多行 `X-Forwarded-For` Header 可绕过 `resolveClientIP` 限流与 `hasProxyHeaders` | `apps/core-go/internal/config/proxy.go:113-129` |
| #4 | P1 | 已证实 | `capacity/service.go` 误测 128 MiB `/tmp` tmpfs，Cloudflare Pages >64 MiB 产物永久误拦 | `apps/core-go/internal/capacity/service.go:269-283` |
| #5 | P1 | 已证实 | `updaterhost` 保存 `StateRestarting` + `Recovery` 失败被吞并继续改写 `.env` | `apps/core-go/internal/updaterhost/engine.go:300-319` |
| #6 | P1 | 已证实 | 裸域名 `legacy-oss`（无 `https://`）探针通过但真实上传 100% 失败 | `apps/core-go/internal/storage/policies.go:452-469` |
| #7 | P1 | 已证实 | `publication-bindings.ts` 将 `401/403` 当作回执不存在误导重复发布；明确 4xx 未清理 `pending` | `apps/admin/src/publication-bindings.ts:34-36` |
| #8 | P1 | 已证实 | `Editor.vue` / `ContentList.vue` 在 `401/403/429` 时清空幂等操作 ID | `apps/admin/src/views/Editor.vue:986-991` |
| #9 | P1 | 已证实 | `Editor.vue` 首次保存 `router.replace` 无 `try/finally`，异常会永久禁用离开保护 | `apps/admin/src/views/Editor.vue:1014-1019,1054-1059` |
| #10 | P1 | 已证实 | `ShareBar.astro` 未接入 `registerPageMount`，开启 SPA 局部导航后按钮失效 | `packages/theme-sdk/src/components/ShareBar.astro:114-192` |
| #11 | P1 | 已证实 | `interactions.ts` 在 `GET /api/public/operations/:id` 返回 `403` 时清空 `pending` | `packages/theme-sdk/src/scripts/interactions.ts:412-422` |
| #12 | P2 | 已证实 | **[`d5cf261` 残余]** 回滚失败保留 `Recovery` 后，再次 `Apply()` 会覆盖 `.env.bak` | `apps/core-go/internal/updaterhost/engine.go:192-216,294-298` |
| #13 | P2 | 已证实 | **[`d5cf261` 残余]** `waitHealthy` 90s < `start-period` 120s，且版本校验与 `Recover()` 无重试 | `apps/core-go/internal/updaterhost/engine.go:66,325-336` |
| #14 | P2 | 已证实 | `envTag()` 未剥离 `@sha256:` 摘要，健康检查不可用时可绕过防降级校验 | `apps/core-go/internal/updaterhost/engine.go:440-450` |
| #15 | P2 | 已证实 | **[`d5cf261` 残余]** `resolveRequestOrigin` 取首条 XFP 且未校验 `r.Host`；`agent_publishing.go` 漏改 | `apps/core-go/internal/config/proxy.go:138-155` |
| #16 | P2 | 已证实 | **[`d5cf261` 残余]** `viewLimiter` 与 `analytics.limit` 在 10,000 键打满后全局 429 DoS | `apps/core-go/internal/httpapi/public.go:48-57` |
| #17 | P2 | 已证实 | `PUT /api/public/subjects/{id}/like` 缺少按 IP 限流 | `apps/core-go/internal/httpapi/public.go:183-194` |
| #18 | P2 | 已证实 | Agent 计划审批等级低于人工路由 `step_up`（可改 AI Endpoint 泄露 `SEDGE_AI_API_KEY`） | `apps/core-go/internal/contracts/agent-catalog.generated.json:1832,2192,2806` |
| #19 | P2 | 已证实 | 资产任务 24h 后永久卡死 `EXECUTOR_RELEASED` | `apps/core-go/internal/assets/versions.go:375` |
| #20 | P2 | 已证实 | `uploads/providers.go` 打包上限（500 MiB）与解压上限（96/160 MiB）失配 | `apps/core-go/internal/uploads/providers.go:63` |
| #21 | P2 | 已证实 | `storage-secrets.json.lock` 崩溃后永久死锁；DB 回滚孤立密文 | `apps/core-go/internal/storage/secrets.go:108-112` |
| #22 | P2 | 已证实 | 媒体 `PublicBaseURL` 与管理源域名比对大小写敏感 | `apps/core-go/internal/storage/policies.go:56-59` |
| #23 | P2 | 已证实 | `storage/probes.go` 超时清理复用已过期的 3 分钟 context | `apps/core-go/internal/storage/probes.go:241-252` |
| #24 | P2 | 已证实 | S3 `VerifyDelivery` 复用 `allowPrivate=true` HTTP 客户端 | `apps/core-go/internal/uploads/service.go:122-127` |
| #25 | P2 | 已证实 | 主题安装忽略崩溃遗留的截断 `.sedge-theme.zip`，且并发安装无锁 | `apps/core-go/internal/themes/packages.go:372-405` |
| #26 | P2 | 已证实 | 资产心跳单次 DB 瞬时错误取消 15m 上传；`CompleteUpload` 缺租约续期 | `apps/core-go/internal/assets/worker.go:124-137` |
| #27 | P2 | 已证实 | `executor.Manager.Cancel` 在 `claim` 与注册 `m.active[id]` 之间存在竞态窗口 | `apps/core-go/internal/executor/manager.go:406-415` |
| #28 | P2 | 已证实 | `cleanup_jobs` 与 `deployments` 的 `unknown` 状态无退避（cleanup 0ms 热循环） | `apps/core-go/internal/releaseworker/cleanup.go:103-108` |
| #29 | P2 | 已证实 | 容量检查失败 `delete(seen, targetID)` 破坏每目标代次顺序 | `apps/core-go/internal/releaseworker/deploy.go:163-174` |
| #30 | P2 | 已证实 | `search_submissions` 在发送窗口崩溃后永久卡死 `sending` | `apps/core-go/internal/searchsubmit/service.go:259-278` |
| #31 | P2 | 已证实 | `operations/worker.go` 心跳失租取消 `runCtx` 但主流程仍用外层 `ctx` | `apps/core-go/internal/operations/worker.go:42-88` |
| #32 | P2 | 已证实 | 异地备份 `Put` 与全量回读 `Inspect` 共用 60s 硬超时 | `apps/core-go/internal/operations/remote.go:55-58` |
| #33 | P2 | 已证实 | `registry.go` 缺 `100.64.0.0/10` / `0.0.0.0/8` 封禁、透传 challenge `scope`、`resolveNextLink` 校验弱 | `apps/core-go/internal/updaterhost/registry.go:70-75` |
| #34 | P2 | 已证实 | `prepare-hosted.sh` root 写秘密文件存在悬空符号链接跟随、`0644` 竞态与 `755` 目录 | `tools/deploy/prepare-hosted.sh:91,119-128,208-238` |
| #35 | P2 | 已证实 | `.cnb.yml` `tag_push` 跳过测试门禁且 `build-image.sh` 任意 tag 无条件覆盖 `:latest` | `.cnb.yml:455-477`、`tools/ci/build-image.sh:35-53` |
| #36 | P2 | 已证实 | 前端状态竞态/异常/XSS 检查盲区（8 项，见明细） | 见下文 #36 |

---

## 一、已证实的漏洞 / BUG

### P1（建议上线前必改）

- [ ] **#1 [`d5cf261` 残余] `backupMadeProgress` 首步遇 `BUSY` 仍会锁死 `lastRemaining=0`，大库备份退化为 30s 硬超时**
  - **位置**：`apps/core-go/internal/operations/files.go:230-273`（已核对 `github.com/mattn/go-sqlite3@v1.14.53/backup.go:46-54`）
  - **触发条件**：`go-sqlite3` 将 `SQLITE_BUSY`/`SQLITE_LOCKED` 映射为 `(false, nil)`，且 SQLite 在真正复制第一页之前 `Remaining()` 与 `PageCount()` 均为 `0`。首步若命中 `BUSY`，`backupMadeProgress(&lastRemaining, 0)` 因初值 `-1` 将 `lastRemaining` 锁死为 `0`。下一轮解锁复制 >128 页数据库时，`remaining` 跃升至 `pagecount - 128`，此后 `remaining < 0` 永远为 `false`。同理，并发写触发 SQLite 从头重启备份时，追平旧低水位前也不会重置计时。
  - **后果**：只要“初始等待 + 复制”或“重启后追平旧水位”超过 30s，正常推进的备份会被误报 `"backup stalled on a locked source database"` 并阻断 `sedge-updater` 更新前备份。
  - **修复方向**：同时读取 `backup.PageCount()`，在 `pageCount == 0 && remaining == 0`（尚未开始复制）时不更新 `lastRemaining`；对并发写重启单独处理有限次重置计时。

- [ ] **#2 Astro 构建子进程 `detached: true` 逃逸 Go 的 `Setpgid` 进程组强杀**
  - **位置**：`packages/theme-tools/src/build.ts:138-161`、`apps/core-go/internal/executor/process.go:72-80`、`apps/core-go/internal/executor/runners.go:29`
  - **触发条件**：Go 侧设置 `Setpgid: true` 并在超时/取消时 `syscall.Kill(-pid, SIGKILL)`；但 `executeSiteBuild` 启动 `apps/site/scripts/build.mjs` 时设置了 `detached: process.platform !== 'win32'`（`setsid()`），使 Astro/Vite/esbuild/Pagefind 进入全新进程组。
  - **后果**：超时、取消或容器 `SIGTERM` 时仅杀死父 Node 进程，`build.mjs` 成为孤儿挂在 PID 1 下继续消耗 CPU/内存（2 GiB 档位极易 OOM），并与 `defer os.RemoveAll(work)` 竞态。
  - **修复方向**：移除 `packages/theme-tools/src/build.ts:145` 的 `detached: true`（或改为父进程退出监听），保证整棵子进程树留在 Go 管理的进程组内。

- [ ] **#3 多行 `X-Forwarded-For` Header 可绕过 `resolveClientIP` 限流与 `hasProxyHeaders`**
  - **位置**：`apps/core-go/internal/config/proxy.go:113-129`、`apps/core-go/internal/httpapi/internal_backup.go:48-53`
  - **触发条件**：Go 的 `r.Header.Get("X-Forwarded-For")` 只返回**第一条** header 值。若反代以追加独立 header 行方式添加真实 IP，攻击者只需发送首条 `X-Forwarded-For: <随机公网IP>` 即可直接被采信；同理，首条为空的 `X-Forwarded-For:` 会使 `hasProxyHeaders` 误判为 `false`（该接口仍有 64 位随机 `X-Sedge-Updater-Token` 兜底）。
  - **后果**：绕过登录/MFA/Passkey、访客建号、评论、订阅、统计与浏览量的全部按 IP 限流。
  - **修复方向**：`resolveClientIP` 用 `strings.Join(r.Header.Values("X-Forwarded-For"), ",")` 后自右向左解析；`hasProxyHeaders` 改用 `len(h.Values(...)) > 0`（并可补充 `X-Forwarded-Proto`）。

- [ ] **#4 `capacity/service.go` 生产环境误测 128 MiB `/tmp` tmpfs，Cloudflare Pages >64 MiB 产物永久误拦**
  - **位置**：`apps/core-go/internal/capacity/service.go:269-283`、`apps/core-go/internal/capacity/reports.go:135-139`、`compose.go.yml:65-66`、`deploy/go/compose.hosted.yml:69-70`
  - **触发条件**：生产代码未注入 `AvailableDisk`，默认 `diskBytes()` 对 `os.TempDir()`（容器内为 `size=128m` 的 `/tmp` tmpfs）执行 `Statfs`，而实际构建与上传临时目录在 `/data/tmp`。`reports.go:135` 判定 `*AvailableDiskBytes < total*2`，因此静态产物超过 **64 MiB**（`/tmp` 有占用时更小）即触发 `UPLOAD_DISK_BUDGET` 错误阻断发布。
  - **后果**：即便 `/data` 空间充足，稍大的 Cloudflare Pages 站点也永久无法通过容量预检。
  - **修复方向**：改为探测实际数据/构建临时目录（`SEDGE_TMP_DIR` 或 `DataDir`/制品目录）。

- [ ] **#5 `updaterhost` 保存 `StateRestarting` + `Recovery` 失败被吞掉，仍继续改写 `.env` 并重启 `core`**
  - **位置**：`apps/core-go/internal/updaterhost/engine.go:300-319`
  - **触发条件**：磁盘满或 `/updater-state` 异常导致第 309 行 `e.Store.Save(state)` 失败时，代码仅打 `slog.Warn` 后继续执行 `atomicWrite(.env, patched)` 与 `ComposeUp`。
  - **后果**：若更新器在重启新核心期间崩溃/重启，`state.json` 仍为 `StatePulling` 且 `Recovery == nil`，`Recover()` 会跳过回滚并丢弃恢复坐标。
  - **修复方向**：`Save` 失败时立即中止更新、删除 `.env.bak` 并置为失败状态，未落盘恢复坐标前绝不改写 `.env`。

- [ ] **#6 裸域名 `legacy-oss`（无 `https://`）通过初始化与探针，但真实上传 100% 失败**
  - **位置**：`apps/core-go/internal/storage/policies.go:452-469`、`apps/core-go/internal/storage/objects.go:51-53`、`apps/core-go/internal/uploads/assets.go:27,72`、`apps/core-go/internal/uploadtask/run.go:170-175`
  - **触发条件**：`policies.Initialize` 保留原始 `OSS_ENDPOINT` 写入库；探针路径（`Adapter`）自动补 `https://` 故探针成功；但 `uploadtask.execute` 校验 `strings.HasPrefix(p.Config.Endpoint, "https://")` 拒绝裸域名，且因 `Identity` 哈希包含原始拼写而无法在调用方直接修改。
  - **后果**：所有绑定裸域名 `legacy-oss` 的真实素材上传恒报 `"upload endpoint must be HTTPS"`。
  - **修复方向**：在 `uploadtask.execute` 完成 `p.Identity` 校验后，对 `p.Driver == "oss"` 的传输地址执行与 `objects.go:51-53` 一致的 `https://` 规范化。

- [ ] **#7 `publication-bindings.ts` 将 `401/403` 当作回执不存在，诱导重复发布且不清理明确拒绝的 `pending`**
  - **位置**：`apps/admin/src/publication-bindings.ts:34-36`、`apps/admin/src/publication-queue.ts:46-48,79-80`、`apps/admin/src/views/Releases.vue:126-135`
  - **触发条件**：`isNotFound` 将 `[401, 403, 404]` 全部视作 `null`，会话失效或权限变更时 `Releases.vue` 显示“服务器没有这次发布的回执，说明它没有提交成功”；另外 `POST /admin/publish` 返回明确 4xx 拒绝时未调用 `store().forget(operationId)`，累积超过 20 条会挤掉真正未知结果的待核对记录；`readReceipt()` 在 `catch` 中抛网络/500 错时会丢失 `operationId` 上下文。
  - **后果**：误导操作者重复发布，或丢弃真正未知状态的待核对记录。
  - **修复方向**：`isNotFound` 仅匹配 `404`；仅在写操作收到明确拒绝（`400/409/422`）时调用 `forget`；`readReceipt()` 异常时保留 `pending` 并抛出携带 `operationId` 的 `UnresolvedPublicationError`。

- [ ] **#8 `Editor.vue` 与 `ContentList.vue` 在 `401/403/429` 时清空幂等操作 ID**
  - **位置**：`apps/admin/src/views/Editor.vue:986-991,1075-1078`、`apps/admin/src/views/ContentList.vue:167-171,185-190`
  - **触发条件**：`e.status >= 400 && e.status < 500` 一律清空 `pendingSave` / `batchPending`；若服务端实际已提交但随后核对/重试遇会话过期（401）、CSRF/权限错误（403）或限流（429），再次操作会生成新 `operationId`。
  - **后果**：破坏幂等保护，可能导致重复创建文章或重复执行批量操作。
  - **修复方向**：排除 `401/403/408/429` 及 `GET` 核对接口异常，仅在写请求明确拒绝（`400/409/422`）时清理。

- [ ] **#9 `Editor.vue` 首次保存后 `router.replace` 缺少 `try/finally`，异常永久禁用离开保护**
  - **位置**：`apps/admin/src/views/Editor.vue:1014-1019,1054-1059`
  - **触发条件**：`skipNextLoad = true; allowNavigation = true; await router.replace(...); allowNavigation = false;`——若 `router.replace` 抛错或被导航守卫取消，后续重置代码不执行。
  - **后果**：`allowNavigation` 永久为 `true`（有未保存改动直接离开无提示），`skipNextLoad` 永久为 `true`（吞掉下一次真实路由加载）。
  - **修复方向**：使用 `try { await router.replace(...); } finally { allowNavigation = false; skipNextLoad = false; }` 包裹。

- [ ] **#10 `ShareBar.astro` 未接入 `registerPageMount`，开启局部导航（SPA）后按钮完全失效**
  - **位置**：`packages/theme-sdk/src/components/ShareBar.astro:114-192`（对照 `packages/theme-sdk/src/scripts/navigation.ts:130-150`）
  - **触发条件**：脚本仅在模块首次加载时绑定一次 `querySelectorAll` 监听；启用 `enhancements.navigation` 后局部导航到新文章时不会重新执行已加载脚本。
  - **后果**：“复制链接”与“生成海报”按钮点击无任何反应。
  - **修复方向**：迁入 `registerPageMount((signal) => { ... })` 并以 `{ signal }` 注册监听。

- [ ] **#11 `interactions.ts` 在 `GET /api/public/operations/:id` 返回 `403` 时清空 `pending`**
  - **位置**：`packages/theme-sdk/src/scripts/interactions.ts:412-422,448-456`
  - **触发条件**：`GET` 阶段仅吞掉 `404`，返回 `403` 时落入 `[400, 403, 404, 422]` 分支清掉 `localStorage` 中的 `operationId`。
  - **后果**：若前一次 `POST` 已落库，访客再次提交会换新 ID 产生重复留言。
  - **修复方向**：将 `GET` 核对与 `POST` 提交的错误处理拆分，`GET` 返回 `403` 时保留 `pending`。

---

### P2（高影响安全 / 可靠性 / 一致性缺陷）

- [ ] **#12 [`d5cf261` 残余] 回滚失败保留 `Recovery` 后，再次 `Apply()` 会覆盖 `.env.bak`**
  - **位置**：`apps/core-go/internal/updaterhost/engine.go:192-194,216,294-298`
  - **说明**：`rollback()` 失败置 `StateFailed` 并保留 `Recovery`，但后续 `Apply()` 仅拦截非终态任务，会清空 `state.Recovery` 并用损坏环境覆盖 `.env.bak`。
  - **修复方向**：`state.Recovery != nil` 时拒绝执行新 `Apply()`（返回 `RECOVERY_REQUIRED`），并将 `.env.bak` 按 runID 隔离保存。

- [ ] **#13 [`d5cf261` 残余] `waitHealthy` 90s < `start-period` 120s，且版本校验与 `Recover()` 无重试**
  - **位置**：`apps/core-go/internal/updaterhost/engine.go:66,325-336`、`apps/core-go/internal/updaterhost/compose.go:331-356`、`Dockerfile.core:142`
  - **说明**：`Dockerfile.core` 给启动预留 120s，但 `waitHealthy` 仅等 90s；`execute()` 丢弃 200 body 后再发单次 5s `healthVersion`，抖动或命中旧实例即触发误回滚；`Recover()` 重启途中无等待直接回滚。
  - **修复方向**：`waitHealthy` 直接解析该次 200 响应体中的 `version` 并将超时对齐至 `>=120s`；`Recover()` 增加短暂轮询窗口。

- [ ] **#14 `envTag()` 未剥离 `@sha256:` 摘要，健康检查暂不可用时可绕过防降级校验**
  - **位置**：`apps/core-go/internal/updaterhost/engine.go:440-450`
  - **说明**：`strings.LastIndex(current, ":")` 在带 digest 的镜像引用上返回哈希串，`CompareTags("v1.0.0", "<hex>")` 恒大于 0，绕过 `DOWNGRADE_REJECTED`。
  - **修复方向**：先按 `@` 截断摘要，再在最后一个 `/` 之后查找 `:`。

- [ ] **#15 [`d5cf261` 残余] `resolveRequestOrigin` 取首条 XFP 且未校验 `r.Host`；`agent_publishing.go` 漏改**
  - **位置**：`apps/core-go/internal/config/proxy.go:138-155`、`apps/core-go/internal/httpapi/agent_publishing.go:129`
  - **说明**：多层代理追加 `X-Forwarded-Proto` 时取 `[0]` 可被攻击者控制；第 154 行直接拼接未校验的 `r.Host`；`agent_publishing.go:129` 仍传 `r.Header.Get("Origin")`，同源缺 `Origin` 时回退 `localhost:3000`。
  - **修复方向**：合并 `Values("X-Forwarded-Proto")` 并校验 `r.Host`；`agent_publishing.go:129` 改为传 `a.requestOrigin(r)`。

- [ ] **#16 [`d5cf261` 残余] `viewLimiter` 与 `analytics.limit` 在 10,000 键打满后全局返回 429**
  - **位置**：`apps/core-go/internal/httpapi/public.go:48-57`、`apps/core-go/internal/analytics/routes.go:118-127`
  - **说明**：单 IPv6 `/64` 子网（未按 `/64` 聚合）或叠加多行 XFF 可低成本打满 10,000 条记录，导致 60s/10s 内全部合法新访客被拒绝。
  - **修复方向**：满容改为淘汰最旧条目（或有界 LRU）；IPv6 限流键按 `/64` 前缀归桶。

- [ ] **#17 `PUT /api/public/subjects/{id}/like` 缺少按 IP 限流**
  - **位置**：`apps/core-go/internal/httpapi/public.go:183-194`、`apps/core-go/internal/interactions/service.go:243`
  - **说明**：单 IP 10 分钟可创建 60 个访客令牌并发起最多 7,200 次点赞写事务，写入 90 天保留期的 `operations` 表并不断标记 `snapshot_dirty`。
  - **修复方向**：增加 `like-ip:<sha256(ip)>` 限流。

- [ ] **#18 Agent 计划审批等级低于人工路由 `step_up` 要求**
  - **位置**：`apps/core-go/internal/security/authorization.go:355-378`、`apps/core-go/internal/contracts/agent-catalog.generated.json:1832,2192,2806`、`apps/core-go/internal/httpapi/agent_management.go:334-359,435-475`、`apps/core-go/internal/httpapi/agent_management_extra.go:148-179,299`、`apps/core-go/internal/extensions/worker.go:219`
  - **说明**：`extensions.configure.plan`、`themes.configure.plan`、`themes.publish.plan` 的 `approval` 为 `"required"` 而非 `"step_up"`；一个已过期 `step_up` 的会话批准计划后，即可将携带 `Authorization: Bearer <SEDGE_AI_API_KEY>` 与文章正文的 AI Endpoint 改为外部 HTTPS 域名，或修改/发布主题。
  - **修复方向**：在 `packages/contracts` 将三项提升为 `"step_up"` 并重新生成 Go 绑定，在对应 `Run` 内补充 `RequireStepUp`。

- [ ] **#19 资产任务 24 小时后永久卡死 `EXECUTOR_RELEASED`**
  - **位置**：`apps/core-go/internal/assets/versions.go:374-378`（对照 `executor/manager.go:209,219-224`）
  - **说明**：`PruneStaleTasks` 将超过 24h 的 `accepted` 任务置为 `released` 并删除输出目录，但 `RetryJob` 只删 `state IN ('failed','cancelled')`，漏了 `'released'`，导致重试永远复用已删任务 ID。
  - **修复方向**：改为 `IN ('failed','cancelled','released')`。

- [ ] **#20 `uploads/providers.go` 打包上限（500 MiB）与 `uploadtask.execute` 解压上限（96/160 MiB）失配**
  - **位置**：`apps/core-go/internal/uploads/providers.go:63`、`apps/core-go/internal/uploadtask/run.go:134`、`apps/core-go/internal/archiveio/zip.go:28`
  - **说明**：96–500 MiB 的静态产物可通过打包与磁盘检查，却在解压阶段必然失败。
  - **修复方向**：统一两侧限制常量。

- [ ] **#21 `storage-secrets.json.lock` 崩溃后永久死锁；DB 回滚孤立密文**
  - **位置**：`apps/core-go/internal/storage/secrets.go:108-112`、`apps/core-go/internal/storage/policies.go:339-344,389-394`
  - **说明**：`O_CREATE|O_EXCL` 锁文件遇 `SIGKILL`/OOM 永久残留，导致后续保存凭据恒报 `409 STORAGE_SECRET_BUSY`；DB 事务内写密文后若回滚会遗留孤立密文。
  - **修复方向**：改用进程退出由内核自动释放的 `syscall.Flock`，并补充未引用密文清理。

- [ ] **#22 媒体 `PublicBaseURL` 与管理源比对大小写敏感**
  - **位置**：`apps/core-go/internal/storage/policies.go:56-59`
  - **说明**：`https://Admin.Example.com` 可绕过与 `https://admin.example.com` 的分离校验。
  - **修复方向**：改用 `strings.EqualFold(u.Hostname(), admin.Hostname())`。

- [ ] **#23 `storage/probes.go` 超时清理复用已过期的 3 分钟 context**
  - **位置**：`apps/core-go/internal/storage/probes.go:52,241-252`
  - **说明**：探针超时后 `RemoveOwned`/`AbortOwnedUpload` 必然失败，远端测试对象/分片残留。
  - **修复方向**：派生 `context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)` 执行清理。

- [ ] **#24 S3 `VerifyDelivery` 复用 `allowPrivate=true` HTTP 客户端**
  - **位置**：`apps/core-go/internal/uploads/service.go:122-127`、`apps/core-go/internal/uploadtask/run.go:183`
  - **说明**：配置 `SEDGE_STORAGE_PRIVATE_CIDRS` 时，解析到私网段的 `PublicBaseURL` 域名会绕过公网投递隔离。
  - **修复方向**：单独注入 `storage.HTTPClient(false, s.PrivateCIDRs)` 作为 `DeliveryClient`。

- [ ] **#25 主题安装忽略崩溃遗留的截断 `.sedge-theme.zip`，且并发安装无锁**
  - **位置**：`apps/core-go/internal/themes/packages.go:372-405`
  - **说明**：`copyExclusive` 忽略 `os.IsExist`，崩溃留下的截断压缩包会让同 digest 重装永久报 `THEME_PACKAGE_MISSING`。
  - **修复方向**：文件已存在时校验 digest 并原子替换损坏文件，并发 `os.Rename` 幂等收敛。

- [ ] **#26 资产心跳单次 DB 瞬时错误取消 15m 上传；`CompleteUpload` 无租约续期**
  - **位置**：`apps/core-go/internal/assets/worker.go:124-137`、`apps/core-go/internal/assets/uploads.go:326`
  - **说明**：备份期间短暂写锁竞争即把进行中上传打成 `unknown`；慢盘校验 200 MiB 超 120s 会与 `CleanupUploads` 竞态。
  - **修复方向**：心跳仅在临近 `expires_at` 时中止；`CompleteUpload` 期间周期续租。

- [ ] **#27 `executor.Manager.Cancel` 存在 `claim` 与注册 `m.active[id]` 间的竞态窗口**
  - **位置**：`apps/core-go/internal/executor/manager.go:406-415,472,522-525`
  - **说明**：窗口内的 `Cancel` 返回 `nil` 但不生效，过期任务仍占并发槽位跑完。
  - **修复方向**：在 `claim` 返回前标记待取消状态，由 `execute` 注册时复核。

- [ ] **#28 `cleanup_jobs` 与 `deployments` 的 `unknown` 状态无退避（cleanup 0ms 热循环）**
  - **位置**：`apps/core-go/internal/releaseworker/cleanup.go:103-108`、`apps/core-go/internal/httpapi/worker.go:93-95`、`apps/core-go/internal/releaseworker/deploy.go:94-103`
  - **说明**：`cleanup.go` 返回 `(true, nil)` 后调度器零 sleep 立即再轮转，触发 API 请求风暴；`deploy.go` 对账返回 `unknown` 也每秒反复拉平台 API（EdgeOne 最多 10 页）。
  - **修复方向**：增加 `next_attempt` 指数退避，未推进到终态时返回 `worked=false`。

- [ ] **#29 容量检查失败 `delete(seen, targetID)` 破坏每目标代次顺序**
  - **位置**：`apps/core-go/internal/releaseworker/deploy.go:163-174`
  - **说明**：`gen=N` 检查报错置 `blocked` 后移除 `seen`，本轮会跳过它直接发布 `gen=N+1`。
  - **修复方向**：`e != nil` 时保留 `seen[targetID] = true`。

- [ ] **#30 `search_submissions` 在发送窗口崩溃后永久卡死 `sending`**
  - **位置**：`apps/core-go/internal/searchsubmit/service.go:259-278,430-448`
  - **说明**：受 `UNIQUE(release_id, engine)` 约束且无超时回收，后台 `Retry()` 只接受 `failed/skipped`。
  - **修复方向**：`RunOne` 按 `updated_at` 阈值回收遗留 `sending` 行。

- [ ] **#31 `operations/worker.go` 心跳失租取消 `runCtx` 但主流程仍用外层 `ctx`**
  - **位置**：`apps/core-go/internal/operations/worker.go:42-88,99-297`
  - **说明**：仅 `runSchedules` 传入了 `runCtx`，失去 `ops_lock` 后无法立即取消备份与远端上传。
  - **修复方向**：主流程统一改用 `runCtx`。

- [ ] **#32 异地备份 `Put` 与全量回读 `Inspect` 共用 60s 硬超时**
  - **位置**：`apps/core-go/internal/operations/remote.go:55-58,131-161`
  - **说明**：大包或慢带宽超 60s 必超时，核对任务持续失败无法收敛。
  - **修复方向**：去掉总请求硬超时，改用 `ResponseHeaderTimeout` + 任务上下文。

- [ ] **#33 `registry.go` SSRF 封禁段不全、透传 challenge `scope`、`resolveNextLink` 校验弱**
  - **位置**：`apps/core-go/internal/updaterhost/registry.go:70-75,188-192,247-251`
  - **说明**：漏拦 `100.64.0.0/10`（含 `100.100.100.200`）与 `0.0.0.0/8`；直接透传服务端 `Www-Authenticate` 的 `scope`（异常 challenge 可换取超出 `:pull` 的 token）；`resolveNextLink` host 区分大小写且未禁 userinfo 与路径越界。
  - **修复方向**：补齐封禁段、固定 `repository:<path>:pull`、统一 URL 校验。

- [ ] **#34 `prepare-hosted.sh` root 写秘密文件存在悬空符号链接跟随、`0644` 竞态与 `755` 目录**
  - **位置**：`tools/deploy/prepare-hosted.sh:91,119-128,199-203,208-238`
  - **说明**：默认 `umask 022` 下 `>` 写 `security-keyring.json`/`.env` 短暂全局可读；`[ -e ]` 对悬空符号链接返回假，会以 root 跟随链接写任意文件。
  - **修复方向**：脚本开头 `umask 077`、编排目录改 `700`、补充 `[ -L ]` 检查，改为同目录 `mktemp` → `chown 1000:1000` → `chmod 600` → `mv -n`。

- [ ] **#35 `.cnb.yml` `tag_push` 跳过全部测试门禁且 `build-image.sh` 任意 tag 无条件覆盖 `:latest`**
  - **位置**：`.cnb.yml:455-477,493-496`、`tools/ci/build-image.sh:35-53`
  - **说明**：可在未通过 CI 的提交上发布被 `sedge-updater` 认定的稳定标签，或用 rc/历史旧标签覆盖 `:latest`。
  - **修复方向**：`tag_push` 前置门禁；仅对稳定新版本推进 `:latest`。

- [ ] **#36 前端状态竞态、异常处理与安全检查盲区（8 项）**
  - `apps/admin/src/writing-draft.ts:264-271`：`prunableCopies()` 缺 `decodeURIComponent` `try/catch`，单个损坏键名导致每次保存恢复副本失败。
  - `apps/admin/src/writing-draft.ts:223-241`：`liveRegistry.close()` 未清理定时器，卸载后 200ms 可能误删其他标签页的恢复副本。
  - `apps/admin/src/api.ts:174-183`：`download()` 非 2xx 时重新调用 `sink.createWritable()`（未 `.catch`），可能盖掉真实 401/step-up 报错。
  - `apps/admin/src/asset-upload.ts:119,265-275`：切号/401 时无守卫写回原账号 `localStorage`；延迟 401 未比对 `requestSession` 可能清掉新会话。
  - `apps/admin/src/views/Updates.vue:88-96`：`await load()` 之后才 `watchRun()`，核心重启瞬时断开即停止轮询。
  - `packages/theme-sdk/src/scripts/navigation.ts:63-67,189,201-203`：`popstate` 仅 hash 变化也全量 refetch 并重复计 PV；`new URL(anchor.href)` 未捕获异常；`script.type` 大小写敏感。
  - `packages/theme-sdk/src/search-results.ts:41-45,73-84`：非法数字实体（如 `&#99999999;`）使 `String.fromCodePoint` 抛 `RangeError` 崩掉整页搜索结果。
  - `tools/check-theme-xss.mjs:18,209-228`：默认扫描漏 `apps/site/` 与 `.ts/.js` DOM sink，`else if` 跳过 JSON 转义检查。
  - `packages/contracts/src/index.ts:54-60,307` + `apps/admin/src/views/Comments.vue:159-165`：`CommentInputSchema.website` 复用 `SafeUrl` 允许 `/_media/` 相对路径并在后台直接渲染为管理源链接。

---

### P3（已证实但低风险 / 纵深防御）

- **权限与状态一致性**：`PUT /api/admin/settings`（`apps/core-go/internal/httpapi/content.go:106`）事务内未复验 `Authorize`；`PUT /api/admin/search-push`（`apps/core-go/internal/httpapi/search_push.go:43-50`）`recheckBody` 未复验 `RequireStepUp`；`ReschedulePublish`（`apps/core-go/internal/operations/schedules.go:147`）预检未传 `ContentID`；`allowedOrigins`（`apps/core-go/internal/httpapi/app.go:303-305`）未校验 `scheme`/`host` 非空；`POST /internal/backup` 未纳入 `isLongTransferRoute`（`apps/core-go/internal/httpapi/request_limits.go:46-62`）；`POST /api/admin/backups` 未与定时备份共享 `ops_lock`（`apps/core-go/internal/operations/routes.go:125-131`）；`notifications/service.go:117` 与 `maintenance.go` 重复清理 `auth_challenges`；`CreateBackup` 未显式 `wal_checkpoint(TRUNCATE)`（`apps/core-go/internal/operations/backup.go:41-52`）；`Target.TokenEnv` 缺前缀白名单（`apps/core-go/internal/providers/client.go:120-138`）。
- **子进程 / 媒体 / 更新器 / 部署脚本**：`mediaprobe/inspect.go:158` 未限定 `-f` demuxer；`updaterhost/config.go:68-101` 未拒绝仓库名/项目名前导 `-`；`backupCore`/`waitHealthy`/`readHealthVersion` 未禁重定向且未严格校验备份路径前缀；`readEnv` 未复用 `readRegularBounded`；`internal_backup.go:48-53` 未检查 `X-Forwarded-Proto`；`Dockerfile.updater:35-38` GPG key 未锁指纹且 CLI 包未锁版本；`tools/ci/build-image.sh` 退出时未 `docker logout`；`.cnb.yml` CI 基础镜像未锁 `@sha256:`；`deploy/go/resources.example.yaml:24` 仍写 `64MiB`（实际 `192MiB`）；`prepare-hosted.sh` 未校验 `--port` 范围且 `docker-compose.yml` 属主/权限与 `install.py` 不一致；`tools/deploy/verify-hosted.sh` 未核查 `updater` 容器安全配置；`update_routes.go:79`（15s）短于大仓库最多 20 页扫描；`Dockerfile.core:124` 构建元信息未做 JSON 转义。
- **前端细节**：`interactions.ts:511,538`（跨页父评论名称、`[data-comment-count]` 缺失抛错、`pageViews` 无界 Map）；`Editor.vue:259,844-854,1119`（含空格链接未编码、非法日期 `RangeError`、队列提交前乐观改状态）；`AgentAccess.vue:233-240,383-431` 遗留已删除 OAuth `agent-consents` 死 UI；`VisualEditor.vue:122-130` 弹窗打开期间位置漂移会覆盖当前选区；`Collection.astro:22-23` 正则误改 `<code>` 文本；`ContentExtras.astro:59` `new URL` 无异常兜底；`packages/render/src/index.ts:269-272` 协议相对链接 `//` 漏加 `rel`；`ContentList.vue:287-292` 切号未清 `searchTimer`；`Settings.vue:84-85` 保存后未补齐默认字段；`Security.vue:18-25` `returnTo` 未排除 `\`；`packages/publisher/src/bundled-assets.ts:163-172` HTML 页面未下发 CSP。

---

## 二、高概率隐患 / 边界缺陷

1. **[P1 | 信任边界] 同 UID 主题构建子进程可读 `/proc/$PPID/environ`**（`apps/core-go/internal/executor/runners.go:20-49`、`apps/core-go/internal/httpapi/themes.go:67-87`）：符合单站长双镜像设计边界，但需明确**环境变量剥离不是安全隔离**——安装第三方恶意 `.sedge-theme.zip` 等同获取 `sedge-core` 完整容器权限（OSS/COS/S3 密钥、主密钥、SQLite 与内网访问）。
2. **[P2] `TRUST_PROXY=1` 未收窄 `TRUSTED_PROXY_CIDRS` 时默认信任全部 RFC1918 私网段**（`apps/core-go/internal/config/proxy.go:10-16`）：局域网/VPN/容器内网直连客户端可伪造 XFF。建议安装文档与启动日志强制告警。
3. **[P3] `Store.ReadTx` 缺 `readOnly` 标记且 `s.Read == nil` 时未持 `writeGate`**（`apps/core-go/internal/database/store.go:403-420`）：当前唯一调用方 `ExportData` 安全，但未来嵌套写操作会延迟至 SQLite 才报 `SQLITE_READONLY`。
4. **[P3] `assets/execution.go:201` 硬拒绝 `PeakRSSKiB > 512 MiB`**：500 帧动图或 AVIF 编码在高档位主机也可能被误拒。
5. **[P3] `uploads/service.go:73-76` 固定 64 路分片锁持有 15 分钟上传**：哈希首字节碰撞时会串行阻塞无关上传。
6. **[P3] `updaterhost` 不清理旧镜像**（小盘 VPS 长期更新易满盘），且 `stop_grace_period: 15s` 短于 `engine.Wait()`（靠重启 `Recover()` 兜底）。

---

## 三、架构与性能可优化点

1. **[P2] `ExportData` 整库驻留内存 + 二次 JSON 序列化 + 长时 `ReadTx` 钉住 WAL 快照**（`apps/core-go/internal/operations/backup.go:159-209`、`apps/core-go/internal/operations/routes.go:153-162`）：大库峰值内存可达 DB 体积 3–5 倍并阻止 `wal_checkpoint(PASSIVE)`。建议改为逐行流式 `json.Encoder`。
2. **[P2] 预览源每次静态资源请求都反序列化最高 16 MiB `bundle` 并逐条执行 N+1 撤回查询**（`apps/core-go/internal/themes/preview_http.go:78`、`apps/core-go/internal/themes/preview.go:108-133`）：建议拆分轻量 ID 索引列表或短 TTL 缓存。
3. **[P3] `cleanupExpiredState` 缺二级索引、有 5,000 行/小时上限且吞错**（`apps/core-go/internal/httpapi/maintenance.go:29-40`、`apps/core-go/internal/httpapi/worker.go:87-90`）：6 张表（`rate_limits`/`visitors`/`sessions`/`theme_preview_tickets`/`theme_preview_sessions`/`operations`）均无过期列索引，且出错后固定等 1 小时重试。
4. **[P3] `assets/streams.go:75` 每次 `Range` 请求都全量计算文件 SHA-256**：视频拖动进度条会重复全盘读取高达 200 MiB；建议按 `(path, inode, size, mtime)` 缓存。
5. **[P3] `executor/process.go:97-104` 解码输出头失败后未立即 `cancel()` 子进程**：异常休眠子进程会白占重槽位直至超时（最长 10 分钟）。
6. **[P3] `providers/reconcile.go:89-99` `remote()` 默认响应体上限为 201 MiB 整包 `io.ReadAll`**：建议收紧默认上限。

---

## 四、已核验扎实的高风险面

- **静态渲染与预览隔离**：`packages/render/src/index.ts` 中 `rehypeSanitize` 严格位于 `rehypeKatex`（`trust: false`、`maxExpand: 1000`、`maxSize: 20`）与 Shiki 之前；标题加 `content-` 前缀防 DOM Clobbering；全部主题与 `Layout.astro` 的 JSON-LD 均转义 `<` 为 `\u003c`；`Preview.vue` 无 `allow-scripts`/`allow-same-origin` 且叠 `default-src 'none'`。
- **鉴权与会话核心**：`X-CSRF-Token` 与 `X-Sedge-Updater-Token` 恒定时间比较；未知用户 dummy scrypt；TOTP 原子 `last_accepted_step<?` 防重放；Passkey 校验 `CloneWarning`/`RPID`；`challengeAttempt` 独立事务计次（上限 5）；`Require` 对未登记路径 fail-closed；`/health` 完全豁免公网槽位与维护闸门。
- **压缩包、备份恢复与 SSRF**：`archiveio/zip.go`、`operations/archive.go`、`theme-tools/src/zip.ts` 完整拦截穿越、符号链接、重复/大小写碰撞、ZIP64 与解压炸弹；`storage/network.go`、`extensions/network.go`、`searchsubmit` 实现 DNS 解析后 IP 固定、`DialContext` 封禁私网/元数据段与禁重定向；`notifications/smtp.go` 防 CRLF 注入并强制 TLS 1.2+；`compose.go.yml` 挂载目录而非单文件，同目录 `os.Rename` 不触发 `EBUSY`/`EXDEV`。
- **更新边车基础防护**：全程数组传参无 shell；`StableTag` 严格正则与整数比较；`Umask(0077)` + `0600` socket；干净子进程 env；`Pull` 后清理 `/tmp/.docker/config.json`。
- **SQLite `ReadTx`（`d5cf261`）**：核实 `go-sqlite3@v1.14.53` 的 `BeginTx` 忽略 `TxOptions.ReadOnly` 而依赖 `_txlock`，显式设置 `_txlock=deferred` 与 `_query_only=true` 正确。

---

## 五、目标 Linux 服务器定点验收清单（当前环境盲区）

- [ ] **`docker.cnb.cool` 真实 `Www-Authenticate` `realm` 域名**：`registry.go:240` 强绑定 `allowedHost == docker.cnb.cool`，需实测确认 CNB 鉴权 `realm` 未指向独立子域。
- [ ] **真实反代拓扑与 Header 行为**：在 1Panel/Nginx/CDN 下核验 `X-Forwarded-For`/`X-Forwarded-Proto` 是覆写还是多行/逗号追加，`r.RemoteAddr` 是否精确落入 `TRUSTED_PROXY_CIDRS`，`NODE_ENV=production`（`Secure` Cookie）与 `client_max_body_size`（>=24 MiB）是否正确。
- [ ] **`Dockerfile.core` 文件级裁剪 Mesa 后的冷门媒体兼容**：在真实镜像对更多容器/编码/字幕流抽检 `ffprobe`。
- [ ] **2 GiB（`compact`）宿主机并发峰值与冷启动耗时**：在 `read_only: true`、`/tmp` 128 MiB tmpfs 下实测并发 Astro 构建 + 500 帧动图处理 + 多步 SQLite 备份时的 RSS 峰值、`/proc/self/oom_score_adj` 可写性以及 `core` 冷启动耗时。
- [ ] **1Panel 托管目录 + `sedge-updater` 真机升级/回滚演练**：核验默认编排文件名、bind mount 属主、`.env` 原子替换、`v0.1.0 -> v0.1.1` 及故意失败回滚全流程。
- [ ] **补跑 `govulncheck` 与真实浏览器三引擎 E2E**（本轮本机无 `govulncheck` 且未重跑 Playwright E2E）。
