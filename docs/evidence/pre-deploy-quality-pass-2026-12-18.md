# 上线前全栈质量审计与加固报告（2026-12-18）

- 审计分支：`audit/pre-deploy-quality-pass`（基于 `main` @ `2f4d2f5`）
- 审计对象：两镜像架构（`sedge-core` + 可选 `sedge-updater`）的 Go 核心、Vue 后台、部署编排与门禁脚本。
- 验证环境：macOS arm64 + Docker Desktop Linux。全程使用隔离临时目录、隔离 SQLite 库与合成 fixture；未读取 `资料/补充/` 与 `.local/` 中的真实密钥，未触及任何线上域名或真实对象存储桶。
- 边界：仅本地提交，未打 `vX.Y.Z` 标签、未推送制品库、未触发生产部署。

## 1. 与上一轮报告的关键差异

上一轮 `pre-launch-audit-2026-11-30.md` 记录 `golangci-lint` 遗留 78 条、`govulncheck` 0 洞、`npm audit` 0 洞。本轮实测三项均与该记录不符，原因已查明：

| 项目 | 上一轮记录 | 本轮实测 | 差异原因 |
| --- | --- | --- | --- |
| `golangci-lint` 告警数 | 78 | **472** | golangci-lint 默认 `max-issues-per-linter=50`、`max-same-issues=3` 静默截断。78 是被截断后的数字，真实基线为 errcheck 431 + staticcheck 36 + ineffassign 5 |
| `govulncheck` | 0 洞 | **4 个可达漏洞** | `golang.org/x/net@v0.63.0` 与 `github.com/go-jose/go-jose/v3@v3.0.5`（经 `ory/fosite` 引入）在上一轮之后披露 |
| `npm audit` | 0 洞 | **19 个（1 critical / 13 high / 5 moderate）** | 同上；其中 13 条 high 来自 `packages/publisher` 的 `wrangler` 依赖树 |

本轮已把 `max-issues-per-linter` 与 `max-same-issues` 固化归零（`apps/core-go/.golangci.yml`），任何人重跑都能看到完整清单。

## 2. 修复前后指标对比

| 指标 | 审计前 | 审计后 | 说明 |
| --- | --- | --- | --- |
| `golangci-lint` 总数 | 472（被截断显示为 78） | **237** | ineffassign 5→0、gofmt 4→0、ST1013 15→0；errcheck 431→216（惯用清理与响应写入配置排除）、staticcheck 36→21 |
| 其中真实缺陷 | 未识别 | **已修 1 条吞错** | `operations/alerts.go` 新告警 INSERT 失败被静默吞掉 |
| `npm run verify` | 通过 | 通过 | — |
| `npm run verify:go`（含 `-race`） | 通过 | 通过 | — |
| Playwright E2E | 基线失败（环境残留） | **Chromium 8/8 一次通过**；CI 上 chromium/webkit/firefox 三引擎全绿 | 见 §5 |
| `govulncheck` 可达漏洞 | 4 | **0** | x/net 升级 + 移除 fosite，见 §3.1 |
| `npm audit`（high 及以上） | 1 critical + 5 high | **0** | 见 §3.1；仅剩 4 个 moderate |
| `hadolint` | 4 warning / 0 error | 4 warning / 0 error | 均为既有的 apt 版本未钉住（DL3008） |
| `shellcheck` | 2 warning | 2 warning | `verify-hosted.sh` 两处 `grep -q` 管道竞态（SC2337） |
| `eslint` | 1 warning | 1 warning | `VisualEditor.vue` 的 `v-html`，经核查为误报（katex `trust: false`） |

## 3. 已修复项（首批 12 个提交）

### P1 安全与数据完整性

1. **`794d4a9` Registry token realm 未绑定 host → 注册表凭据可外泄**
   `internal/updaterhost/registry.go:226-251` 只要求 realm 为 HTTPS 且无 userinfo，被入侵的 registry、DNS 劫持或投毒反代可返回 `realm="https://attacker.example/token"`，把 `SEDGE_REGISTRY_USERNAME/PASSWORD` 以 BasicAuth 引到攻击者主机。同文件分页 Link 已强制 `resolved.Host == allowedHost`（:189），realm 缺少同等约束。已补 host 校验，不匹配即拒绝且不发 BasicAuth。

2. **`26a0c69` 可视化编辑器应用正文失败后回写旧正文（真实数据丢失路径）**
   `milkdown.ts` 的 `applyDocument` 只有 `try/finally` 无 `catch`，异常逃逸到 `VisualEditor.vue` 同样无 `try/catch` 的 `modelValue` watcher，被 Vue 全局错误处理器吞掉。此时 `ledger` 与 `lastEmitted` 仍是旧值，编辑器显示旧正文而父组件 `content.body` 已是新正文，**下一次自动保存把旧正文写回服务器**。恢复副本与模板载入都会走到这条路径。已改为捕获并上报，新增只读 `applyFailed` 标志让宿主回退源码编辑器。

3. **`3f3e303` 备份 busy 重试是死代码 → `sedge backup` 可无限挂起**
   `go-sqlite3 v1.14.53` 的 `SQLiteBackup.Step` 把 `SQLITE_BUSY`/`SQLITE_LOCKED` 映射为 `(false, nil)`（依赖源码 backup.go:50-53），因此 `files.go` 基于 `errors.As` 的重试分支永不进入，`busyRetries` 永不递增，200×25ms 上限失效，退化为 2ms 无限轮询。`/internal/backup` 有 2 分钟超时会干净失败，但 CLI 用进程级 context 无超时。改为用 `Remaining()` 观察真实推进，停滞超 30 秒报错。

4. **`80132d8` 执行器任务目录无界磁盘增长**
   `assets/execution.go` 的 `executeWith` 成功与失败路径都不调用 `Release`/`Discard`（全仓仅 preview/rendering/build/themes 有调用点），而 `PruneStaleTasks` 只清理 `failed`/`cancelled`，`accepted` 行永不回收。每上传一张图永久残留 media + inspect 两个任务目录（单目录上限 200 MB）。已让 prune 纳入超期 `accepted`（启动与定时器，maxAge 24h），清理前先置为 `released` 以保持 `Release()` 语义。选择 prune 而非在 `executeWith` 内释放，是因为后者会复用 `asset_executor_jobs` 的 `execution_job_id`，消费后立即释放会让上传阶段重试撞 `EXECUTOR_RELEASED`。

5. **`b84b2fe` 素材上传执行期限 24 小时 → 15 分钟**
   `Execute` 把 `Request.Expires` 转成 execCtx deadline，而 `assets.go` 硬编码 24 小时；叠加 `assets/worker.go` 用 `WithCancel` 无 timeout、租约 goroutine 每 10 秒续期，挂起上传会占住分片互斥锁 24 小时并阻塞同 shard 其他上传。同文件 `providers.go` 已用 10 分钟，设计文档 §2.1 也是 15 分钟。已按设计契约收敛，断点续传覆盖慢链路。

6. **`aba6574` worker 租约 45 秒过紧 + asset 租约丢失吞错**
   心跳每 10 秒但走写闸门，任何持闸门超 35 秒的事务会饿死心跳并 cancel 正在跑的备份。租约放宽到 300 秒。`assets/worker.go` 在租约丢失时整段跳过错误处理，`err` 保持 nil，任务停在 `uploading` 等下一轮清扫；改为把错误传给调用方（租约已丢时仍不写任务状态，避免覆盖他人）。

7. **`fe32225` 边车拒绝降级 + 消除 socket 权限窗口**
   边车是唯一挂 docker.sock 的容器，socket 侧 `Apply` 只校验标签格式不比较版本，core 被攻破后可驱动边车重装任意旧标签、恢复已修复漏洞。已加降级拒绝（低于当前运行版本即 `DOWNGRADE_REJECTED` 且不创建 run）。socket 创建前临时收窄 umask 到 0077，消除 `net.Listen` 与 `chmod 0600` 之间的窗口。

8. **`7288c1f` 默认部署下限流桶退化为全实例共享**
   端口绑在 `127.0.0.1`，容器内 `RemoteAddr` 恒为网桥地址，而两份 compose 与安装器生成的 env 都没设 `TRUST_PROXY`，所有访客共用一个 `security:network` 桶：60 次匿名请求可锁死登录与全站评论，站长本人也被锁在门外。另有 `state.go` 把空账号折叠为全局 `anonymous` 桶，20 次请求即对所有人关闭 passkey 登录。已补 `TRUST_PROXY=1` + 显式 `TRUSTED_PROXY_CIDRS`（三处同步），匿名调用改为跳过账号桶。

### P2 结构与可维护性

9. **`a0eea67` 告警 INSERT 失败被静默吞掉 + 固化 lint 配置**
   `alerts.go:53` 的 `alertID, e := database.NewID()` 在 if 块内用 `:=` 遮蔽外层 `e`，导致 57 行 INSERT 的错误赋给没人读的内层变量，61 行 `return e` 返回外层 nil。已改用独立 `idErr`。同批清理 4 条死初始化并新增 `.golangci.yml`（关闭截断）。

10. **`fea0462`** 15 处数字 HTTP 状态码替换为 `http.Status*` 常量。剩余 7 条 ST1005 为误报：都是以专有名词 `Google` 开头的**中文**错误串，不应改写为 `google`，保留原样。

11. **`f07d1c9`** 删除无人引用的 `tests/helpers/frozen-artifact.ts`。**更正一处判断**：`packages/publisher` 并非死包——它被 4 个测试文件与 `tools/migration/export-capacity-vectors.ts` 以相对路径引用，且这些测试在 `npm run verify` 门禁内，`Dockerfile.core:55` 已在运行时阶段移除它，因此保留该包。

12. **`3f984d5`** 为惯用清理（defer Close / os.Remove / os.RemoveAll）与响应写入（`fmt.Fprint*` / `w.Write` / `json.Encoder.Encode`）配置 errcheck 排除。已逐条核查剩余 216 条，确认未掩盖真实缺陷：3 处 `unix.Flock` 是 defer 中的释放（获取在 `instanceLock` 内严格检查）、2 处 `st.tx.ExecContext` 在 panic 恢复路径、`legacy.go:117` 在错误路径且调用方仍收到错误，其余全在 `*_test.go` 的 setup。

### 3.1 用户决策后的追加修复（5 个提交）

用户就四项待决事项做出决策后追加执行，本节记录其结果。

**① `9c4d8fb` 升级 `golang.org/x/net` 到 v0.64.0** —— 修 GO-2026-7051，`go.mod` 仅两行（连带 `x/crypto` v0.60.0）。

**② `bdfc00e` 移除 ffmpeg 依赖链带入的 Mesa** —— core 镜像 **1.56 GB → 1.38 GB**。
`ffmpeg` 的 apt 依赖链会拉入 `libgl1-mesa-dri` 与 `libllvm15`（arm64 约 129 MiB）用于 OpenGL 软件渲染，而本镜像不渲染任何东西：ffprobe 只读容器元数据，libvips 做自己的图像处理。ldd 实测 ffprobe、node、libvips 的闭包均不含 `dri/` 与 `libLLVM`，移除后 ffprobe 对 mp4/webm/mp3 输出逐字节一致、缺失库为 0。
**不能用 `apt purge`**：ffmpeg 依赖 `libavdevice59 → libgl1`，purge 会连带删掉 ffmpeg（ffprobe 随之消失），只能文件级删除后 `ldconfig`。`libicu72` 必须保留（ffprobe 与 libvips 都链接）。
实际收益 129 MiB 而非早期估计的 221 MiB —— 后者是在未安装 node/libvips 的裸 debian 上测得的。`tests/go-production-stack.py` 13/13 通过。

**③ `c3ccf18` 前端 4 项 P1 全部修复**
- plugins 请求并入 `load()` 的 `Promise.all`：此前 fire-and-forget，请求失败时 `plugins` 保持空数组、`pluginDisabled` 永久为 true，启用插件的内容保存被永久锁死且只显示无关报错。
- 5xx 保存失败新增提示：5xx 会保留 `pendingSave` 以便重试同一操作，而 `autosaveBlocked` 因 `pendingSave` 短路返回 `[]`，用户只看到「自动保存已暂停」。新增条件提示说明未保存修改只存在于本机恢复副本。
- `AssetLibrary` 的 `change()`/`share()` 补 `detailGeneration` 与 id 守卫：`close()` 与切换素材都会递增序号，此前 await 返回后直接赋值会把已关闭的详情面板带着旧数据重新弹出。
- 恢复副本可丢弃：`documentInstance()` 每次加载生成新 id，刷新后页面自己的副本被判为「其他页面副本」而永远无法删除。`Editor.vue:487-489` 的注释已否决 sessionStorage 方案（复制标签页会共享 id），改用 BroadcastChannel 存活探测。

**④ `fb966f8` 移除 `ory/fosite`** —— govulncheck 4 → 0，二进制 **54 MB → 32 MB**，编入包 692 → 423，`go.sum` 减少 665 行。
默认部署本就不启用 OAuth（未设置 `SEDGE_AGENT_OAUTH_CLIENTS_FILE` 时只有个人令牌可用），`AuthenticateAgent` 也是先查 `agent_grants.token_hash`、未命中才回落 OAuth。顺带修正一个隐性缺陷：`agent_management_extra.go` 把 `AgentIssuer` 传给 `CreatePreviewAuthorized` 的 **adminOrigin** 参数，而 `AgentIssuer` 只在配置 OAuth 时非空——AI 发起的主题预览此前必须配置 OAuth 才能工作，改用 `a.Themes.AdminOrigin`。
测试语义变化：OAuth 时代「同一 grant + 更窄 scope」返回 403，移除后只能「另一个操作更少的 grant」，回执与计划不可见返回 **404**，两者都是拒绝，断言改为接受 403 或 404。撤销后令牌失效的覆盖由既有的 `TestAgentPATScopeRevocationAndSessionIsolation` 承担。

**⑤ `10a306b` / `8f55cdd` / `c9ba947` CI 阻断修复**（本节后续补充）
- 重算 Go 第三方许可：移除 fosite 后 `docs/go-dependency-licenses.json` 与 `go-third-party-notices.txt` 仍声明 `ory/fosite v0.49.0`，而 `.cnb.yml:325` 强制 `--check`，go-core 流水线必然失败。模块数 93 → 47。脚本要求 `go env GOVERSION` 精确等于 go.mod 的 `go` 指令（本机 1.27.5 ≠ 1.27.4），且固定以 `GOOS=linux GOARCH=amd64` 解析依赖，因此须在 Dockerfile.core 同款 `golang:1.27.4-bookworm` 镜像内、先 `go mod download` 后运行——**同一容器内不先下载模块缓存会让 `go list -deps -e` 返回 0 个模块并误报过期**。
- 移除前端指向已删 `/oauth/authorize` 的 `resumeOAuth()` 死代码及其测试。
- 修复 `validate` 流水线的 `npm run audit:dependencies`：`tar` ^7.5.24 → ^8.1.9（仅 `tools/theme-bootstrap.ts` 用 `create()` 打包，已实际打包解压验证）、`wrangler` 4.169.1 → 4.176.0、`cross-spawn` 7.0.6 → 修复版、`minimatch` 用 `overrides` 强制 ^11.0.18（漏洞范围到 11.0.7，而 eslint 与 typescript-eslint 的依赖范围不允许更高补丁版，`npm audit fix` 连跑两次仍停在 11.0.3）。依赖树变化后同步重算 `docs/dependency-licenses.json`（862 个包）。

## 4. 审计结论：确认安全的部分

以下经逐行核查未发现可利用缺陷，均附依据：

- **会话与认证**：`sedge_session` 为 `HttpOnly` + `SameSite=Strict`，令牌只存 SHA256 哈希；CSRF 对所有非 GET/HEAD/OPTIONS 强制常量时间比对；密码用 scrypt 且以固定 dummy hash 抹平「用户不存在」与「密码错误」的时序差；TOTP 有 `last_accepted_step` 防重放，恢复码原子单次使用。**未发现 MFA 降级绕过**：恢复码会话的 `step_up_time` 为 nil，无法通过 step-up，因而无法删除 TOTP/passkey 或轮换恢复码。
- **路径穿越与解压**：`archiveio/zip.go` 拒绝符号链接、加密项与非 Store/Deflate 方法，有单文件与总量膨胀上限、压缩比炸弹上限，用 `O_CREATE|O_EXCL` 写入且只写新建目录（失败整体 `RemoveAll`）。
- **SSRF**：`storage/network.go` 解析后逐个校验所有 A/AAAA 再按 IP 直连（防 DNS rebinding），拒绝一切重定向，阻断 loopback/RFC1918/链路本地/云元数据地址（含 `100.100.100.200`、`fd00:ec2::254`）。providers 端点全部硬编码，无用户可控 URL。
- **边车注入**：`.env` 与 compose 命令注入需三层同时失守——`compose.go:60` 与 `config.go:90` 拒绝空白/引号/换行，`updater.StableTag` 逐字符只放行 `v`+数字+`.`；docker 命令走 argv 数组且环境变量为固定白名单。**不存在通过边车获得宿主机 root 的路径。**
- **子进程生命周期**：`exec.CommandContext` + `Setpgid` + `kill(-pgid, SIGKILL)` + `WaitDelay`；stderr 有界缓冲达上限时截断而非阻塞；输入摘要在写入前、复制后、提取时三次复核。
- **SQLite**：写连接 `MaxOpenConns(1)` + 进程内 `writeGate`，读池独立且 `_query_only=true`；嵌套事务用原子计数器命名 SAVEPOINT，跨库嵌套显式拒绝；备份用在线 backup API 在独立只读连接上进行，WAL 模式下不阻塞写；恢复只写新目录并以 `os.Rename` 原子提交。
- **AI/MCP 令牌**：审计时为 `Public: true` + `EnforcePKCE` + 强制 S256，仅 `authorization_code`/`refresh_token`，无隐式流与 `client_credentials`；审批要求 step-up 并复核原始 query 未被篡改，**未发现审批绕过**。该 OAuth 通道已于 §3.1 ④ 整体移除，现只保留 `agent_grants` 个人令牌（SHA256 存储，`AuthenticateAgent` 单路径校验）。

## 5. E2E 基线与 flaky 根因

初次运行 Chromium E2E 失败，报 `cannot open database: unsupported database schema: asset_sources table_info count`。**这是本地环境残留而非代码缺陷**：`.local/e2e-runtime/blog.sqlite` 是 11 月的旧库，其 `asset_sources` 仍有 21 行 `table_info`（含已删除的 `scan_state`/`scan_version`）。移走该运行库后 **8/8 一次通过**，`draft-recovery.spec.ts` 未出现 flaky。

## 6. 剩余需人工处理的事项

### 依赖漏洞（已全部处置）

- **`govulncheck` 4 → 0**：
  - `GO-2026-7051`（`golang.org/x/net@v0.63.0` IDNA CPU 消耗）→ 升级到 v0.64.0（连带 `x/crypto` v0.60.0）。
  - `GO-2026-6813` / `6812` / `6810`（`go-jose/v3@v3.0.5`，上游 Fixed in: N/A）→ 移除 `ory/fosite` 后整体消失。**更正一处此前的判断**：`go-webauthn v0.18.2` 并不依赖 go-jose，v3 的唯一引入路径是 `internal/security → fosite → go-jose/v3`，因此移除 fosite 确实能消除这三项。
- **`npm audit` high 及以上 → 0**：详见 §3.1。剩余 4 个 moderate 属 `astro → svgo → css-select/css-what`，修复需把 astro 降级到 5.15.9，不触发 `--audit-level=high` 阈值。

### 架构与重构（需授权或较大改动）

- **镜像瘦身**：实测完整 `ffmpeg` 在 Debian bookworm 占 **374 MiB**（拉入 196 个包，含 X11/OpenCL/全部编解码器），而项目只用 `ffprobe` 做只读探测（`ffprobe` 本体 199 KB，却链接 213 个动态库）。删二进制只省 4 MiB，重量在库。需评估替换为精简 ffprobe 方案。
- **前端巨型文件**：`Editor.vue`（2022 行）、`Themes.vue`（1427 行）、`AgentAccess.vue`（1208 行）、`AssetLibrary.vue`（912 行）、`milkdown.ts`（909 行）。已给出可抽离的 composable 与**明确标注不可动**的部分（`loadVersion` 序号体系、幂等回执顺序、`begin()` 双序号、milkdown 无损往返不变量、三序号体系）。建议顺序：先补媒体上传 E2E → 再抽 `useUploadQueue` → 再补主题预览 E2E → 再抽 `useThemePreview`。
- **前端 P1 已全部修复**：见 §3.1 的 ④。
- **前端 P2**：`ContentList` 搜索过期错误覆盖、`milkdown` `applyDocument`（已修）、`Themes` 并发刷新提前清 loading、`AssetLibrary` 轮询作废用户查找、归档素材无二次确认、离开编辑器未中止上传。

### E2E 覆盖盲区

现有 7 个 spec 覆盖登录会话、step-up、发布终态、编辑器 chunk 失败、IME、PWA 离线、草稿恢复。**完全无 E2E 覆盖**：媒体上传全链路（复杂度最高）、主题预览与发布、备份恢复（仅覆盖下载的 step-up）、系统更新、ContentList 批量操作。

### 部署前需留意（已在本地验证的部分）

- **Mesa 裁剪的 amd64 验证已完成**（`--platform linux/amd64` 实测）：`libgl1-mesa-dri` 与 `libLLVM-15.so` 同样不在 ffprobe 与 libvips 的 ldd 闭包内；`libicudata.so.72` 两者都需要（保留）。裁剪 `/usr` 685 → 548 MiB（省 136 MiB，arm64 为 129 MiB），mp4/webm/mp3 的 ffprobe 输出逐字节一致，ffprobe 与 libvips 缺失库均为 0。**目标服务器首次构建无需再做这项确认。**

### 仍需在目标环境或后续处理

- `draft-recovery.spec.ts` 的 flaky 根因已定位但**未落代码修复**：`spec:161` 对 `dirty === true` 且 `pendingSave` 非空的页面调 `reload()`，Chromium 弹 beforeunload 对话框而 spec 未注册 `page.on('dialog')`（默认 dismiss 等于取消导航）；另 `spec:103-104` 的路由拦截在第二个页面 `load()` 完成之后才注册。根治方案是提前用 `context.route` 注册拦截、显式 `accept()` 对话框，并把等待条件从歧义的正则 `/自动保存已暂停/` 改为 `data-state` 属性。**未采用加 sleep 或提高 retries 的做法。**
- 后台 goroutine 无 `recover` 兜底（`httpapi/worker.go`、`executor/manager.go`、`assets/cleanup.go` 及三个心跳 goroutine），任一 panic 会终止进程。
- `runSchedules` / `QueueServiceRefresh` 在写事务内含重活，内容量大时可能长时间持写闸门。

### 目标 Linux 生产机人工验收

- `TRUSTED_PROXY_CIDRS` 需按实际 Docker 网桥网段确认；前置反代必须正确转发 `Host` 与 `X-Forwarded-Proto`。
- `${SEDGE_ROOT}/updater-socket` 实际权限须为 0700 / `1000:1000`；若运维手工建成 0755，socket 侧攻击面会扩大到宿主机本地用户。
- `/compose/.env` 只能有一行 `SEDGE_CORE_IMAGE=`（重复键会被拒绝更新，站点保持原版本）。
- `SEDGE_REGISTRY_USERNAME/PASSWORD` 若配置，realm host 绑定修复才生效。
- 2 GiB 与 8 GiB 主机各跑一次 `install.py` → `core setup` → 启动 → 发布，记录 `/health`、构建峰值与磁盘余量。
- 在线更新实机演练（含坏镜像回滚）、源主机不可用前提下的全量与纯库恢复、移动视口与触摸/屏幕阅读器验收。
  （Firefox/WebKit 已由 CNB `browser-e2e` 流水线以 `SEDGE_E2E_ENGINES: chromium,webkit,firefox` 覆盖并通过，不再列为待验收。）

### 其他

- `golangci-lint` 剩余 237 条：errcheck 216（已核查为惯用清理、defer 释放与测试 setup）、staticcheck 21（ST1005 误报 7、QF1001 德摩根 8、SA1019 弃用 API 3、ST1012 错误变量命名 1、ST1023 1）。
- `verify-hosted.sh` 两处 SC2337、`hadolint` 4 处 DL3008 未修（均为既有告警，无安全影响）。
- `runSchedules` / `QueueServiceRefresh` 在写事务内含重活，内容量大时可能长时间持写闸门。
