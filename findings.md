# SEdgeBlog 当前决策与发现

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
