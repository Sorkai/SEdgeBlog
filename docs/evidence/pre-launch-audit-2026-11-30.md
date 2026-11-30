# SEdgeBlog 两镜像新架构上线前审计与部署就绪报告（2026-11-30）

- 审计分支：`audit/post-consolidation-hardening`（基于 `main` `@1689328`）
- 审计对象：收敛后的两镜像架构（`sedge-core` + 可选 `sedge-updater` 边车），面向 Linux + Docker Compose / 1Panel 正式部署。
- 验证环境：macOS arm64 + Docker Desktop Linux（container runtime / Chromium E2E / Go race / libvips native 测试均在隔离临时目录及独立 Docker 卷内运行，未读取 `资料/补充/` 与 `.local/`，未触及任何线上域名或外部存储桶）。

## 1. 修复前后指标对比

| 指标 | 加固前基线 | 加固后实测 | 变化说明 |
| --- | --- | --- | --- |
| `sedge-core` 镜像体积 | `1,953,167,974` B (~1.95 GB) | `1,557,711,168` B (~1.56 GB) | 裁剪 ~395.5 MB（-20.2%），`/app` 缩至 362 MB；移除 `playwright`/`eslint`/`prettier`/`@sedge/publisher`/`@sedge/admin` 源码与 dev 依赖 |
| `sedge-updater` 镜像体积 | `271,786,128` B (~272 MB) | `249,474,405` B (~249 MB) | 裁剪 ~22.3 MB（-8.2%）；安装 Docker CLI 后清理 `curl` 与 `gnupg` |
| 容器运行时摘要（`tools/runtime-digest.txt`） | 仅构建期存在 | `d13f067ca98e0d9b6c383a671c54caff1e23d5b59f48e440493be9dbabe8eaa5` | 随 `package-lock.json` 与 `Dockerfile.core` 更新同步刷新并校验 65 B 长度 |
| `core` 构建+大图峰值内存 / PID（1024m 限额） | 591.3 MiB / 132 PIDs | 486.41 MiB / 79 PIDs（多次实测 467.88–508.49 MiB，0 OOM） | 重任务全局串行锁 + `NODE_OPTIONS=--max-old-space-size=512` 控制生效 |
| `updater` 拉取压测峰值 / 限额 | 53.0 MiB / 33 PIDs（64m 限额过紧） | 45.59 MiB 冷拉 / 16.17 MiB 缓存（192m / 128 PIDs 限额，0 OOM） | 提额至 `192m` / `128` PIDs / `GOMEMLIMIT=64MiB`，并隔离 `/updater-state` |
| `tests/go-production-stack.py` | 13/13（39.88 MiB / 768 MiB 空闲） | 13/13（通过） | 覆盖非 root 1000:1000、只读根、无 docker CLI/socket、`sedge-image`、`ffprobe`、`executor-entry --describe` |
| JS/TS 单测（`npm test`） | 223/223 | 225/225 | 新增 `apps/admin/tests/updates-view.test.ts` |
| `install.py` 安装单测 | 5/5 | 6/6 | 新增 `@sha256:` 镜像仓库解析与重跑保留 `.env`/`targets.json` 测试 |
| `uploadtask` Go 单测 | 0 个文件 | 13 个测试函数（race 全过） | 补齐凭据隔离、SSRF 阻断、私网 S3 策略放行、重定向拒绝、断点续传 |
| 容器内灾备闭环（全量 + 纯库） | 全量 `backup --full` 失败；纯库恢复缺失内置主题且恢复锁无 CLI 解锁入口 | 全量与纯库双路径恢复、503 恢复锁与 `sedge recover-account` 解锁全部跑通 | 新发现并补齐 `cmd/sedge` `recover-account` 命令与内置主题重物化 |
| 安全与依赖漏洞扫描 | `govulncheck` 0 洞；`npm audit` 0 洞；`shellcheck` 0 警告 | `govulncheck` 0 洞；`npm audit` 0 洞；`shellcheck` 0 警告 | `hadolint` 0 error（5 条既有的 apt 版本钉住/环境变量命名 warning） |

## 2. 已修复项清单（按提交记录）

1. `1fd31d1` `fix(backup,restore)`: 修复容器内全量备份（更新 `copyCode` 清单至容器内真实运行时路径，调整 WAL 快照清理顺序）、纯库恢复后 `themes.Service.Ensure()` 自动从内置包重物化缺失主题目录，以及 `security.WriteError` 支持结构化 `publicError` 下载错误码映射。
2. `81b92b0` `fix(updater,core)`: 将更新器状态独立到 `/updater-state`（与 `/updater-socket` 临时备份 token 隔离）、加 `O_NOFOLLOW` + 大小上限读取、串行化 `Check()`、持久化 `.env.bak` 实现 `StateRestarting` 崩溃自动回滚、Registry 客户端禁重定向与完整多头解析、修复 `core` 未接边车时返回 `Unavailable`（`/admin/updates` 不再误报 503）及 `/internal/backup` 互斥锁与超时。
3. `65049c3` `fix(executor,uploads)`: 将全局 `http.Client.Timeout` 替换为 `ResponseHeaderTimeout` 以防大文件传输超时、修复 `NoSuchUpload` 过期断点重置、仅对显式配置的 S3 策略放行内网地址、`uploadtask` 改为单遍落盘与校验并补齐 13 个单元测试；执行器增设 `build`/`theme-inspect`/`media` 全局并发上限、断开连接即取消预览子进程、`NODE_OPTIONS=--max-old-space-size=512`、`ffprobe` 进程组强杀及 NaN 时长拒绝。
4. `fd27d34` `fix(admin,searchsubmit)`: 修复 `Updates.vue` 未 `await confirmAction` 导致取消确认前即发更新请求的缺陷、`idle` 误轮询、组件卸载定时器泄漏与重连横幅残留；修复 `SearchPush.vue` 误报未保存状态并在 `ReleaseSearchPush.vue` 增加手动刷新；`searchsubmit` 实现按引擎独立加载凭据（单一通道 JSON 损坏不再拖垮其余通道）、`O_NOFOLLOW` 读凭据及严格 `token_uri` 校验；`httpapi` 搜索重试严格鉴权与拒绝畸形 JSON。
5. `4827600` + `978dca9` `build(docker,deploy)`: 将 `tsx` 与 `packages/theme-tools` 的 `typescript` 移入生产依赖；拆分 `Dockerfile.core` 的 `admin-build` 与 `runtime-deps` 阶段裁剪约 395.5 MB 无关构建与测试包；`Dockerfile.updater` 安装完 Docker CLI 后清理 `curl`/`gnupg`；同步更新 `compose.go.yml`、`deploy/go/compose.hosted.yml`、`deploy/go/compose.env.example`、`resources.go`、`prepare-hosted.sh`、`install.py`（修复 `@sha256:` 解析与重跑保护）与 `verify-hosted.sh`（安全基线、`ffprobe`、`/proc` 子进程与 GID 一致性校验）。
6. `75a1271` + `b69f2a4` `chore`: 删除引用已移除旧架构的死迁移脚本（`tools/migration/export-writing-vectors.ts`、`Dockerfile.resource-cross`、`resource-matrix.py`）、清理 `diagnostics/service.go` 中的 `scan_state`/`supervisor_process` 等残留、按双镜像架构重写 `.env.example` 与部署文档，同时保留历史提交扫描所需测试向量放行规则。
7. `20cd312` `fix(cli,dr)`: 在 `apps/core-go/cmd/sedge/` 新增 `sedge recover-account` 子命令并接入 `security.RecoverAccount` 与 `RotateEncryptionForOwner`（持离线实例锁执行），闭环备份恢复后的 `SECURITY_RESTORE_CHECK`（503）解锁与 MFA/密钥轮换流程，并更新 [账号安全运维](../security-operations.md) 与 [安装与首次启动](../browser-installation.md)。

## 3. Linux + 1Panel 正式上线执行步骤（Runbook）

> 详细参数说明见 [Go 容器运行](../go-container-deployment.md) 与 [安装与首次启动](../browser-installation.md)。

1. **准备宿主目录、配置文件与环境变量**（以 `root` 执行，确保 1000:1000 属主与 0600 权限）：
   ```bash
   sudo bash tools/deploy/prepare-hosted.sh \
     --tag vX.Y.Z \
     --origin https://admin.example.com \
     --root /opt/sedgeblog \
     --compose-dir /opt/1panel/docker/compose/sedgeblog-go \
     --profile auto
   ```
   核对生成的 `/opt/1panel/docker/compose/sedgeblog-go/.env` 与 `docker-compose.yml`（含 `updater-state` 独立挂载、`192m` 边车限额与 `SEDGE_GO_MAXPROCS`）。
2. **首次建号**（必须在 `core` 启动前执行，核心独占数据库写锁）：
   ```bash
   sudo install -m 600 -o 1000 -g 1000 /dev/stdin /opt/sedgeblog/config/initial-password <<< '<至少14位强密码>'
   cd /opt/1panel/docker/compose/sedgeblog-go
   sudo docker compose -p sedgeblog-go run --rm -T --no-deps core setup \
     --db=/data/blog.sqlite --username admin --password-file=/run/config/initial-password
   sudo rm -f /opt/sedgeblog/config/initial-password
   ```
3. **启动核心与只读自检**：
   ```bash
   sudo docker compose -p sedgeblog-go up -d core
   sudo bash tools/deploy/verify-hosted.sh \
     --root /opt/sedgeblog --compose-dir /opt/1panel/docker/compose/sedgeblog-go
   ```
   确认 `[fail]` 为 `0`、`/health` 返回 `200`。若需要后台一键在线更新，再按需启动边车：
   ```bash
   sudo docker compose -p sedgeblog-go up -d updater
   ```
4. **配置反向代理与首次登录**：将站长域名反代至 `127.0.0.1:${SEDGE_PORT:-3000}` 并终止 HTTPS，访问 `https://admin.example.com/admin/` 完成管理员登录，随后绑定 Passkey / TOTP 并保存恢复码。
5. **灾备演练或真实恢复解锁流程**：执行 `core restore` 恢复到新目录并核对替换 `data/` 后，重启 `core` 前必须执行离线解锁：
   ```bash
   sudo docker compose -p sedgeblog-go run --rm -T --no-deps core recover-account \
     --db=/data/blog.sqlite --owner admin --local-owner-access --confirm-restore
   sudo docker compose -p sedgeblog-go up -d core
   ```

## 4. 需人工完成与外部联调的上线前清单

以下事项涉及真实生产域、外部账号与私有凭据，未在本轮隔离环境自动配置：

- **公网域名与 HTTPS**：解析正式管理域名与预览子域（如使用独立预览域需在 `.env` 配置 `SEDGE_THEME_PREVIEW_ORIGIN`），并在 OpenResty / 1Panel / Nginx 启用 TLS 与正确转发 `Host`、`X-Forwarded-Proto`。
- **对象存储与多云凭据**：在 `/opt/sedgeblog/credentials/credentials.json` 挂载或写入正式 OSS / COS / S3 密钥（权限 0600，属主 1000:1000），在后台「存储管理」核对策略；如需启用搜索引擎推送，在 `/opt/sedgeblog/credentials/search/` 放置对应令牌与服务账号 JSON。
- **静态托管发布目标**：按真实 Cloudflare Pages / EdgeOne 项目配置 `/opt/sedgeblog/config/targets.json` 与对应发布令牌（`.env` 或环境秘密），完成一次测试发布并校验线上静态站。
- **独立异地私有备份桶**：按 [自动备份与日常维护配置](../operations-configuration.md) 配置独立的私有备份存储凭据（严禁与公开媒体桶混用）。
- **私有镜像仓库认证（若 CNB 制品库为私有）**：在 `.env` 配置只读拉取凭据 `SEDGE_REGISTRY_USERNAME` / `SEDGE_REGISTRY_PASSWORD` 供 `sedge-updater` 认证使用。
- **真实双标签在线升级/回滚实机联调**：待私有 CNB 仓库产出至少两个稳定版本（如 `vX.Y.Z` → `vX.Y.(Z+1)`）后，在目标 Linux 主机做一次端到端升级与健康检查失败回滚验证。
- **既有待关注非阻断项**：`golangci-lint` 尚存 78 条既有提示（多为测试与关闭句柄 `errcheck` 及 `internal/updaterhost/registry.go:197` 未使用的私有 `authenticate` 方法）；`draft-recovery.spec.ts` 在并发高负载下偶现一次重试通过（`1 flaky`，配置已有 `retries: 1`）；主题实时预览内嵌 iframe 因有意采用 `'null'` 源隔离，部分 KaTeX 字体在控制台会产生浏览器级跨源拦截提示（回退字体正常渲染）。
