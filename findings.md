# SEdgeBlog 当前决策与发现

## 上线前全栈质量审计（2026-12-18）

分支 `audit/pre-deploy-quality-pass`（基于 `main` @ `2f4d2f5`）完成一轮全栈审计，12 个本地提交，证据见[本轮报告](docs/evidence/pre-deploy-quality-pass-2026-12-18.md)。

**上一轮审计的三项数字与实测不符，原因已查明，后续引用需以此为准：**

- `golangci-lint` 遗留不是 78 条而是 **472 条**——golangci-lint 默认 `max-issues-per-linter=50`、`max-same-issues=3` 会静默截断输出。已在 `apps/core-go/.golangci.yml` 把两项归零，并固定 gofmt。
- `govulncheck` 不是 0 洞而是 **4 个可达漏洞**：`golang.org/x/net@v0.63.0`（GO-2026-7051，修复版 v0.64.0 可用）与 `go-jose/v3@v3.0.5` 三项（GO-2026-6813/6812/6810，上游无修复），后者经 `ory/fosite` 引入、令牌端点可达。
- `npm audit` 不是 0 洞而是 **19 个**，其中 13 条 high 来自 `packages/publisher` 的 `wrangler` 依赖树。

**已修复的 P1**：Registry token realm 未绑定 host 导致注册表凭据可外泄；可视化编辑器应用正文失败后回写旧正文（真实数据丢失路径）；备份 busy 重试是死代码导致 `sedge backup` 可无限挂起（go-sqlite3 把 BUSY 吞成 `(false, nil)`）；执行器 `accepted` 任务目录无界增长；素材上传期限 24 小时（应为 15 分钟）；worker 租约 45 秒过紧与 asset 租约丢失吞错；边车可被降级到旧标签；默认部署下限流桶退化为全实例共享。

**用户决策后的追加修复**（`9c4d8fb`、`bdfc00e`、`c3ccf18`、`fb966f8`、`10a306b`、`8f55cdd`、`c9ba947`）：x/net 升到 v0.64.0；移除 ffmpeg 依赖链带入的 Mesa（镜像 1.56 GB → 1.38 GB）；前端 4 项 P1 全部修复；移除 `ory/fosite`（govulncheck 4 → 0，二进制 54 MB → 32 MB）；重算 Go 许可清单（模块 93 → 47）；清理 `resumeOAuth()` 死代码；修复 `npm run audit:dependencies`。详见[报告 §3.1](docs/evidence/pre-deploy-quality-pass-2026-12-18.md)。

**依赖漏洞现状**：`govulncheck` 0 漏洞；`npm audit` high 及以上为 0，仅剩 4 个 moderate（`astro → svgo → css-select/css-what`，修复需把 astro 降级到 5.15.9，不触发 `--audit-level=high`）。

**CNB 实测**：`fb966f8` 上 `validate` 与 `go-core` 两条失败均已修复；`browser-e2e`（chromium/webkit/firefox 三引擎）、`confidentiality-output`、`image-core`、`image-updater` 通过。

**一处判断更正**：`packages/publisher` 不是死包，它被 4 个测试文件与一个迁移工具以相对路径引用且在 `npm run verify` 门禁内，`Dockerfile.core:55` 已在运行时阶段移除它。真正死掉的只有 `tests/helpers/frozen-artifact.ts`（已删）。

**镜像瘦身已落地**：完整 `ffmpeg` 在 Debian bookworm 占 374 MiB（196 个包），而项目只用 `ffprobe`（本体 199 KB 却链接 212 个动态库，合计仅 37 MiB）。已移除依赖链带入的 Mesa（`libgl1-mesa-dri` + `libllvm15`，arm64 约 129 MiB），镜像降到 1.38 GB。**不能用 apt purge**——ffmpeg 依赖 `libavdevice59 → libgl1`，purge 会连带删掉 ffprobe；`libicu72` 必须保留。

**E2E 基线**：初次失败是 `.local/e2e-runtime/blog.sqlite` 旧库残留（旧 schema 的 `asset_sources` 仍有 `scan_state` 列），非代码缺陷；移走后 Chromium 8/8 一次通过。`draft-recovery` 的 flaky 根因是 `reload()` 触发 beforeunload 对话框而 spec 未注册 `page.on('dialog')`，未用加 sleep 或提高 retries 掩盖。

## 文档与代码一致性（2026-11-30）

合并后仍有一批文档按旧拓扑书写，已按当前代码校正：恢复命令是 `sedge restore`（不是 `npm run restore` 或 `tools/manage.ts`）；导入是 `sedge import-halo`（TS 导入器随 `apps/server` 删除）；构建/预览在 `core` 内按需 Node 子进程完成，不存在独立 runner 或主题构建服务；后台任务与核心同进程，没有 `SEDGE_DISABLE_WORKER` 或独立 `npm run worker`；`sedge-updater` 限额为 `192m`/128 PIDs，实测冷拉取峰值 45.59 MiB。安全、存储、扩展与模板文档中的 Node 测试文件已删除，验证入口改为对应 Go 包。历史设计文档统一加状态说明，当前入口以[文档导航](docs/README.md)为准。

## 核心运行时合并（2026-11-30）

生产路线只有两个镜像：`sedge-core` 与可选的 `sedge-updater`。构建、渲染、图片处理、附件探测与上传全部在 `core` 进程内以子进程执行，没有一次性执行器容器、没有控制器、没有上传工作盘。唯一权威设计是[核心运行时合并设计](docs/core-runtime-consolidation-design.md)，实施证据见[本轮记录](docs/evidence/core-runtime-consolidation-2026-11-30.md)。

进程内执行器的取舍：

- 每个任务 `exec.CommandContext` + `Setpgid`，超时按进程组 `SIGKILL`，避免只杀父进程留下孤儿；
- `argv` 数组直传，不经 shell；stdout/stderr 有硬上限，输出头校验内容摘要，防止任务互相污染；
- 单任务队列按类型分配并发（`build` 固定 1），超时为 `build` 10 分钟、`render`/`media`/`theme-inspect` 2 分钟、`inspect` 30 秒；OOM 降权是尽力而为，不是隔离；
- 子进程与核心共享内存上限，所以档位只决定 `core.memory` 与 `GOMEMLIMIT`，不再有执行器池预算。

由此带来的边界：一个失控的构建会拖慢同一容器里的 HTTP 请求，靠并发 1 与超时兜底；需要严格隔离时只能整机换档或改回多容器，这属于重新设计而不是配置项。

数据库相应简化：`go_executor_tasks` 去掉 `executor_digest`、`epoch`、`fence`、`lease`，`asset_sources` 去掉 `scan_state`、`scan_version`，`LatestGoSchema = 1` 单步建表。回执、任务终态与备份语义保留，旧版本库按备份恢复处理，不做原地降级。

## 在线更新（2026-11-30）

边车只做四件事：查 Registry v2 的 `vX.Y.Z` 稳定标签、调核心 `/internal/backup` 取一致性备份、原子改 `compose/.env` 的 `SEDGE_CORE_IMAGE` 一行、`docker compose up -d core` 后轮询 `/health`。失败恢复 `.env.bak` 与旧镜像。TUF、sigstore、OCI layout、GitHub 发行工作流与来源管理界面已删除；信任边界收敛为“谁能推 CNB 仓库的稳定标签”，不再是客户端验签。

运维后果有两条必须记住：

- `compose/.env` 的属主必须是 `1000:1000`，边车以非 root 运行，否则改不了镜像行，在线更新必定失败（`verify-hosted.sh` 会直接标红）；
- `core` 不 `depends_on` 边车，边车缺失时后台只显示“更新边车未启动”，写作、预览、构建与发布不受影响。

## 资源档位（2026-11-30）

四档 `compact`/`standard`/`balanced`/`throughput` 对应 2/4/8/16 GiB 宿主。内存、swap 或 CPU 不足一律只打印 `[WARN]` 并以 0 退出：拒绝安装会让 2 GiB 机器永远无法起步，而实际瓶颈往往是 swap 而不是硬上限。真实配置错误（YAML 非法、字段缺失、`goMemoryTarget >= core.memory`、目录不可写）仍然返回非零。容器上限只由 compose 的 `mem_limit` 决定，`.env` 里的三个变量是同一份 YAML 的回填值，改档位必须两处同步。

## 安装入口（2026-11-30）

`tools/install/install.py` 只写文件：目录、`resources.yaml`、`targets.json`、`security-keyring.json`、`compose/docker-compose.yml`、`compose/.env`、`installation.json`。它不构建镜像、不启动容器、不格式化磁盘，也不再创建 1 GiB 的 `upload.ext4`。建号走 `core setup`（核心必须停止，它独占数据库写锁）。

该脚本以 root 运行时必须把目录与 `.env` 一并 `chown 1000:1000`，否则容器（非 root）无法写 `data/`，边车也无法改写 `.env`。测试以非 root 运行看不到这个缺陷，只能在真机验收里暴露。

容器部署不再提供 `/setup/` 与 `/maintenance/`：那两页由 `sedge console` 父进程提供，现在只服务源码本机调试。`console-token` 同理，容器里签发没有消费方。

## 逐级安全修复（2026-09-25）

- M-06 要求 Cloudflare 目标显式保存合法 `branch`，并核对项目、部署环境、部署分支和项目 ID；EdgeOne 目标必须保存项目 ID，部署响应必须严格匹配 `Env` 与布尔/数值 `UsedInProd`。
- Cloudflare/EdgeOne 的 Node 与 Go 适配器都存在发布身份核对缺口；已在两端统一拒绝缺失或错误身份。
- M-08 将停用来源门禁扩展到 scheduler、下载和 retry-download；活动来源配置以 revision+digest 持久校验，损坏或不一致时 fail-closed。
- M-09 将制品/OCI 完整性 quarantine 按 profile digest 与端点类别持久化；该路径随在线更新重写一并删除。
- M-10 为 source apply 增加 `committing_source` 持久阶段；恢复比较活动 profile 的 revision/digest，只有明确等于 from 或 to 才自动收束，否则保持 `RECOVERY_REQUIRED`。

## 固定约束

Astro 静态前台、Vue 后台、Go 核心、SQLite；唯一共享模型在 `packages/contracts`，机器凭据不替代后台会话或本人批准。素材存储支持 OSS、COS、S3 和本地随站发布；旧 URL 不自动迁移。原始资料和 `.local/` 不进入 Git 或生产产物，合成样例不作历史数据。

各轮本地与 CI 结果见[开发交接](docs/codex-handoff.md)及[进度](progress.md)，未闭合的目标环境验收见[发布准备](docs/release-readiness.md)。2026-09-08 与 09-06 两轮发现已归档到 `docs/archive/findings-2026-09-08.md`、`docs/archive/findings-2026-09-06.md`，其中 TUF、镜像源与扫描策略部分只作历史记录。
