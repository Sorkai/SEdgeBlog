# 开发与协作指南

先从 [README](README.md) 启动本地环境，阅读 [AGENTS.md](AGENTS.md)、[当前计划](task_plan.md)和[开发交接](docs/codex-handoff.md)，再按任务查阅[文档导航](docs/README.md)。当前架构的唯一权威说明是[核心运行时合并设计](docs/core-runtime-consolidation-design.md)。

## 目录与职责

| 路径                                                | 内容与修改边界                                                       |
| --------------------------------------------------- | -------------------------------------------------------------------- |
| `apps/core-go`                                      | Go 核心、进程内执行器、原生媒体/上传、更新边车与配置 CLI              |
| `apps/admin`                                        | Vue 写作工作台；表单与界面遵守 `DESIGN.md`                            |
| `apps/site`                                         | Astro 静态宿主、公共页面与 Pagefind 构建                              |
| `packages/contracts`                                | 唯一共享模型、校验与接口约定                                          |
| `packages/render`                                   | Markdown/HTML、公式、高亮；后台预览与静态构建共用                     |
| `packages/publisher`                                | 不可变产物、容量检查、云目标适配与核对                                |
| `packages/theme-sdk`、`packages/theme-tools`        | 主题公开接口、脚手架与包校验                                          |
| `themes`                                            | Paper、Column、Dream 源码及各自许可                                   |
| `tests`                                             | 隔离回归、容器冒烟和明确标识的合成 fixture                            |
| `tools`                                             | 管理、部署、构建及仓库检查命令；按需执行的 Node 入口                  |
| `tools/install`、`apps/core-go/internal/installation` | Linux 安装器、私有配置修订、浏览器安装和维护控制台                   |
| `integrations/ai`                                   | 客户端示例、技能 manifest/摘要与分发工具；操作模型仍由 contracts 生成 |
| `apps/core-go/internal/updater`、`internal/updaterhost` | 边车协议、Registry v2、`.env` 改写、compose 滚动与回滚；入口 `cmd/sedge-updater` |
| `deploy/go`、`compose.go.yml`                       | 部署样例；真实配置和凭据放在忽略目录                                  |
| `docs`                                              | 操作手册、契约、设计与验收证据；旧过程放 `docs/archive`               |
| `资料`                                              | 原始设计来源；`资料/补充` 为忽略的私有输入                            |
| `.local`                                            | 本机配置、数据、日志、预览、备份与镜像，全部不入库                    |

## 开发流程

1. 在仓库根核对 `git status --short --branch`、远端和当前任务。保留用户未提交修改，不把另一个 checkout 的状态当作本目录状态。
2. 使用 Node.js 24.16+ 且小于 25、`npm ci` 和已提交锁文件。`tools/preflight` 的输入工具有独立锁文件，按其 README 安装。依赖升级必须同步锁文件及第三方声明。依赖审计固定走 `npm run audit:dependencies`：根清单与 `tools/preflight` 各查一次。Go 模块由 `go-core` 的 `govulncheck` 阶段按符号可达性检查。真要放行就修依赖，不要改阈值、不要加忽略列表；确实修不动的写进 `docs/evidence/dependency-audit-*.md`，写明公告号、卡在哪、重启条件。改了依赖后跑 `npm run check:dependency-licenses` 同步 `docs/dependency-licenses.json`。
   Go 开发使用 `apps/core-go/go.mod` 锁定的工具链与 `go.sum`。SQLite 构建需要 C 编译器；`-tags native` 媒体路径需要 libvips 开发包、pkg-config 和 ffprobe。宿主依赖与运行镜像分别验证。
   Node 没有 `.nvmrc`，版本以 `package.json` 的 `engines` 为准，用 `fnm use 24` 切换后再跑任何 `npm` 命令。
   **TypeScript 装了两份，这是刻意的，不要「清理」成一份。** `typescript` 锁在 6.0.3，供 `vue-tsc`、`typescript-eslint` 和仓库内 `import ts from 'typescript'` 的测试使用——它们依赖经典编译器 API。`@typescript/native` 是 `npm:typescript@7.0.2` 的别名，只提供原生 `tsc`。`npm run check:ts` 用显式路径 `node node_modules/@typescript/native/bin/tsc`，不写裸 `tsc`。
   macOS 装 libvips：`brew install pkg-config vips`。`libarchive` 是 keg-only，要让 `PKG_CONFIG_PATH` 包含 `/opt/homebrew/opt/libarchive/lib/pkgconfig`。缺这些组件时 `internal/imageprocess` 与 `test:go:native` 会失败，其余包不受影响。
3. 修改界面先读 `DESIGN.md`；修改共享接口先更新同一份 contracts 与对应实施契约，再协调调用方。原始设计不直接覆写，以当前决策覆盖过时要求。共享契约改动后运行 `node --import tsx tools/migration/export-go-contracts.ts` 重新生成 Go 绑定与向量。
4. 业务修复用隔离数据库和 fixture。需要主库迁移或更新本机服务时，先记录进程和配置，创建一致性备份，核对迁移后数据及账号；不能用正在写入的 SQLite 主文件副本代替备份。
5. 完成适用验证后审查 diff，显式暂存本任务文件，再核对暂存差异。提交说明写明实际变化和验证结果；推送前核对目标分支及远端。代码推送到 GitHub 不触发生产部署。

多任务并行时，先冻结 schema、公开 API、fixture 和幂等/发布语义，再划分不重叠的文件归属。共享契约、锁文件、迁移和最终集成由一个协调者维护；各任务交付修改文件、已执行检查和未验证边界。不要让并行任务各自实现一套相似 schema。

## 适用检查

所有命令从仓库根运行。`npm run verify` 集中执行仓库检查、类型检查、静态分析、配置格式、回归、许可与两个前端构建；`npm run verify:go` 执行 `go vet ./...` 与 `go test -race ./...`；两者都不会发布网站。

| 修改内容                     | 必须执行的检查                                                                                                                            |
| ---------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------- |
| 文档、忽略、协作规范         | `npm run check:repository`、`npm run check:private`、`git diff --check`                                                                   |
| 核心、共享代码或依赖         | `npm run verify`；业务边界改变时补有意义的失败/恢复回归                                                                                   |
| TypeScript、Vue 或工具脚本   | `npm run lint`（已包含在 `verify`）；新增或删除文件后确认 `eslint.config.js` 的忽略与作用域仍然正确                                       |
| 主题模板（`.astro`）         | `npm run check:themes`（已包含在 `verify`）、`npm run theme -- check themes/<name>`；`.astro` 不经过 ESLint                               |
| Go 核心或共享契约            | `npm run verify:go`；原生图片/探测改变另跑 `npm run test:go:native`；契约改变同跑 `export-go-contracts.ts` 并提交生成物                    |
| 执行器与容器边界             | `docker build -f Dockerfile.core -t sedge-core:local .`、`python3 tests/go-production-stack.py --i-understand-this-is-synthetic`            |
| 更新边车                     | `npm run verify:go`；`docker build -f Dockerfile.updater -t sedge-updater:local .`；涉及升级/回滚时按[更新流程](docs/core-runtime-consolidation-design.md#完整更新与回滚流程)在隔离编排上实测 |
| 后台流程或样式               | 上述验证及受影响流程的浏览器检查；包含窄屏、权限、失败恢复                                                                                |
| 安装与维护控制台             | `python3 tools/install/test_install.py`；构建本轮 `sedge` 后运行 `python3 tests/installation-console-smoke.py --binary <sedge路径>`       |
| AI 操作、MCP/CLI、skills     | `npm run verify`、`npm run verify:go`；分发变更另跑 `python3 integrations/ai/tools/test-check-bundle.py`                                  |
| 主题、SDK、静态宿主          | `npm run verify`，三主题 `npm run theme -- check themes/<name>`，受影响页面构建与阅读检查                                                 |
| Docker、构建上下文           | 两个镜像构建成功；单核冒烟覆盖非 root、只读根、无 Docker CLI/socket、`/health`、`sedge-image` 与 Node 入口                                 |
| 发布、备份、迁移、运行时     | 受影响的隔离发布、完整恢复与重建验证；云端验证须符合当前授权和专用目标配置                                                                |

`npm run verify` 包含 `check:ai` 技能依赖及摘要校验；它不等于实际客户端完成业务任务。

## 静态分析

`npm run lint` 使用根目录 `eslint.config.js`（flat config），规则集为 `typescript-eslint` 与 `eslint-plugin-vue` 的 recommended，不启用 type-aware 规则：类型错误由 `npm run check` 负责。`.astro` 不经过 ESLint，主题模板改由 `npm run check:themes` 和 `npm run theme -- check` 覆盖。

- 门禁是 0 error；warning 不阻断。当前只有一处 warning（后台公式预览的 `v-html`，内容来自 KaTeX 渲染结果），属于需要持续复核的位置。
- 关闭某条规则时，必须在 `eslint.config.js` 里写明它与本仓库哪条约定冲突。
- 报出的真实缺陷按最小改动修复：删除确认无用的 import 与变量、补 `v-for` 的 key、去掉多余转义。

日常 CI 跑在 CNB（`.cnb.yml`），`main` 推送触发检查流水线与两个镜像发布（`sedge-core`、`sedge-updater`）。`lint`、`check:themes` 与 `check:format` 已包含在 `verify` 中。镜像流水线不打进 PR：PR 是不可信事件，临时令牌只有制品库只读权限。服务器按标签拉取镜像，不要就地构建，标签语义见[容器镜像](docs/container-images.md)。CNB 的 docker 是 rootless 边车，任务容器访问不到容器发布端口，所以容器启动冒烟只能在本机跑（`python3 tests/go-production-stack.py --i-understand-this-is-synthetic`）。

## 文件和敏感信息

- 提交源码、锁文件、配置样例、迁移、fixture、主题许可及可复用文档；配置样例使用占位值。
- 数据库及 WAL/SHM、环境文件、私钥、备份、原始导出、日志、镜像、主题 ZIP 和构建缓存放在忽略位置。保留 `.env.example`，不泛忽略 JSON、lock、ZIP 或所有图片。
- `npm run check:repository` 检查 Git 候选路径和当前一方 Markdown 文件链接。历史归档与原始资料正文保留，不作为现行文档检查；外部链接不进行联网验证。
- `npm run check:private` 检查候选私有路径。已有本机材料的精确值检查使用 `npm run check:private -- --with-local-values`；RTF 检查限 macOS。工具不会把秘密值打印出来。
- Git 忽略不会移除已跟踪文件，更不会清除历史中的密钥。发现泄露先停止推送，核对范围及轮换方案；不要私自重写历史。
- 不运行全目录 `git clean -fdx`、`docker compose down -v` 或广泛镜像清理。旧数据、备份和更新备份可能仍被恢复流程引用；先核对归属和引用再安排清理。

## 文档与交付

README 放使用入口，操作手册写可执行步骤，AGENTS 放稳定约定，交接写当前状态和阻塞条件，证据记录实际环境与检查结果。文档路径变动同步更新链接；不要在多个入口复制测试数字和长篇历史。文档中的 CLI 命令、镜像数量、容器路径和测试文件必须与当前代码一致：恢复使用 `sedge restore`，导入使用 `sedge import-halo`，不要引用已删除的 npm 脚本或 Node 测试。

提交与 PR 描述先写具体问题和结果，再写必要验证及剩余条件。区分本地、CI、容器、设备、云端与生产证据。发布标签、公开仓库、软件整体许可、生产导入、域名切换及旧站下线由所有者明确决定；已有三个主题的许可不延伸为整个仓库的许可。

## AI 操作接口

操作 schema 与目录统一维护在 `packages/contracts/src/agent-operations.ts`，生成 Go 绑定使用 `node --import tsx tools/migration/export-go-contracts.ts`。领域服务继续承担业务规则；机器操作增加同授权回执、范围检查和需要时的本人批准，不能直接复用 Cookie 身份绕过它们。操作者入口见 [AI 操作指南](docs/ai-operations-guide.md)。

修改 skills 后运行 `python3 integrations/ai/tools/check-bundle.py --write-digests`，`npm run check:ai` 检查技能与操作引用（已包含在 `npm run verify`）。分发包由 `python3 integrations/ai/tools/package-bundle.py --output <私有输出目录>/sedge-ai-skills.zip` 生成，ZIP 不入库。
