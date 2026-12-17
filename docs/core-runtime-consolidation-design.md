# 核心运行时合并与彻底瘦身设计

状态：**已实施**（2026-11-30）。实施记录、门禁结果与未覆盖边界见[证据](evidence/core-runtime-consolidation-2026-11-30.md)。日期：2026-11-30。

适用对象：单站长个人博客、Go 核心单一生产路线、2 GiB / 4 GiB / 8 GiB / 16 GiB Linux 主机（1Panel / Docker Compose 部署）、尚未正式上线的新实例。

本方案全面取代 [Go 核心迁移设计](archive/go-core-migration-design.md) 中的多镜像执行器拓扑、Node 兼容回退路线、ClamAV 附件扫描以及 [在线更新实施契约](archive/online-update-implementation-contract.md) 中的 TUF/sigstore/OCI-layout 更新体系。第 6 节的分阶段实施已完成；文中的「现状」列保留实施前的对照，不再代表当前代码。

## 1. 结论与目标拓扑

彻底走个人博客瘦身路线：取消全部一次性执行器容器、移除 Node 兼容核心与 ClamAV 扫描、以极简 CNB 边车替换重型在线更新器。最终整套系统只保留 **2 个镜像**（`sedge-core`、`sedge-updater`）和一套极简的 1Panel Compose 编排。

| 项目               | 现状                                                            | 目标                                                         |
| ------------------ | --------------------------------------------------------------- | ------------------------------------------------------------ |
| 镜像总数           | 6 个（`core`、`runner`、`executor`、`media`、`upload`、`node`） | **2 个**（`sedge-core`、`sedge-updater`）                    |
| 常驻容器           | `core`、`controller`                                            | `core`（必需）、`updater`（可选，可独立启停，限额 192 MiB，空闲约 16–46 MiB） |
| 一次性执行器容器   | `build`、`render`、`media`、`inspect`、`upload`、`scan`         | **0 个**（全部收进 `core` 进程或按需子进程）                 |
| Node 兼容核心      | 保留 `apps/server`、根目录 `Dockerfile`、双向接管/差分演练      | **彻底删除**                                                 |
| 附件病毒扫描       | ClamAV `scan` 容器 + 策略/补扫表/前端页/契约                    | **彻底删除**                                                 |
| 在线更新           | TUF 根 + sigstore + 5 镜像 OCI layout + 复杂宿主更新器          | **极简 CNB `updater`**（Registry v2 查 `v*` tag + 备份 + compose 滚动 + 失败回滚） |
| 内存门槛           | 8 GiB 硬拒绝（旧提案）                                          | **支持 2 / 4 / 8 / 16 GiB**；不足只打印警告，绝不硬阻断      |
| 跨镜像配置包袱     | 需手动维护 `SEDGE_IMAGE_PROCESSOR_VERSION`、7 个 JSON/YAML 配置 | 启动自动读取内置 `sedge-image --version`；配置精简至 3–4 个  |

```mermaid
flowchart LR
  Admin[Vue 管理端] --> Core[sedge-core 容器]
  Reader[博客读者] --> Static[静态站点 / CDN]
  Reader -->|评论 / 互动| Core
  Core --> DB[(SQLite /data)]
  Core -->|按需子进程| Build[Astro build]
  Core -->|按需子进程| Render[Node render 预览]
  Core -->|按需子进程| Media[sedge-image / libvips]
  Core -->|进程内 / ffprobe| Inspect[文件签名与探测]
  Core -->|进程内| Upload[对象存储 OSS / COS / S3]
  Core -->|部署提交与核对| Providers[Cloudflare / EdgeOne]
  Core -.->|Unix socket 可选| Updater[sedge-updater 边车]
  Updater -->|Registry v2 查询 v* tag| CNB[CNB 镜像仓库]
  Updater -->|docker.sock + compose| Docker[宿主 Docker]
```

### 核心取舍与边界

- **明确放弃的威胁模型**：不防“外部不可信主题在构建期出网窃密”，不防“陌生访客上传恶意附件”。本系统服务单站长个人博客，主题与素材均由站长本人控制。
- **保留的安全控制**：`core` 保持非 root (`1000:1000`)、只读根文件系统、`cap_drop: ALL`、`no-new-privileges`、无 Docker socket；对象存储上传保留应用层 host 白名单与私网/元数据地址拒绝；任务日志脱敏不打印密钥或签名 URL。
- **独立启停解耦**：`core` 不依赖 `updater` 启动。停掉或移除 `updater` 时，博客写作、预览、构建、发布、素材处理全部正常，仅后台“在线更新”显示更新服务未连接。

---

## 2. 核心架构变更细则

### 2.1 取消全部一次性执行器容器，统一收进 `core`

`build`、`render`、`media`、`inspect`、`upload` 全部在 `core` 容器内部完成，不再经过 `controller` 和 Docker API 创建一次性容器：

| 能力      | 运行方式                 | 并发 | 默认超时 | 临时目录               | 说明                                                         |
| --------- | ------------------------ | ---: | -------: | ---------------------- | ------------------------------------------------------------ |
| `build`   | 按需子进程（Node/Astro） |    1 |   10 min | `/data/tmp/build`      | 复用现有 `tools/executor-entry.ts` / `apps/site` 构建入口，用完即退出，不常驻 |
| `render`  | 按需子进程（Node）       |    1 |    2 min | `/data/tmp/render`     | 后台预览与权威正文渲染，按需启动并退出（取消 `executor-warm` 常驻热实例） |
| `media`   | 按需子进程（`sedge-image`） | 1 |    2 min | `/data/tmp/media`      | 复用 `cmd/sedge-image` 与 `internal/imageprocess` v2 协议    |
| `inspect` | `core` 进程内 + `ffprobe` |    2 |     30 s | `/data/tmp/inspect`    | 拆出纯 Go `internal/mediaprobe` 做签名校验，音视频按需调 `ffprobe` |
| `upload`  | `core` 进程内            |    1 |   15 min | `/data/tmp/upload`     | 复用 `internal/uploadtask`，直读 `core` 已解密凭据，取消 Unix bridge 与 `upload.ext4` |

所有子进程（`build`、`render`、`media`、`ffprobe`）统一遵循同一套进程托管规范：

1. **按需启停**：平时不常驻，空载内存只占 Go `core` 本体（约 80–140 MiB）。
2. **独立进程组与超时强杀**：父进程使用 `exec.CommandContext` + `Setpgid: true`，超时或取消时 `kill(-pgid, SIGKILL)` 回收整个进程树，不留僵尸/孤儿进程。
3. **禁止 shell 拼接**：所有参数通过 `argv` 数组传递，任务输入通过 stdin/临时工作目录 JSON 文件传递。
4. **有界输出与崩溃隔离**：对 stdout/stderr 做字节上限保护；子进程崩溃（OOM、段错误、异常退出）仅使当前任务失败并可重试，`core` 主进程继续提供 HTTP 服务。
5. **自写 `oom_score_adj`（尽力而为）**：子进程启动后自行尝试向 `/proc/self/oom_score_adj` 写入 `500`（`sedge-image` 在 `main()` 入口写入；Node 子进程在 `tools/executor-entry.ts` 入口写入）。若内核拒绝、无权限或非 Linux 环境，仅记录一条低级别日志，**绝不阻断任务执行**。防止 OOM 拖垮宿主的主防线是单并发队列、输入文件/像素上限与超时回收。
6. **启动自清理**：`core` 启动时清理 `/data/tmp/{build,render,media,inspect,upload}` 下超过 24 小时的遗留目录。

#### 启动版本自检（消除跨镜像环境变量包袱）

- 删除 `.env` 中强制手动维护的 `SEDGE_IMAGE_PROCESSOR_VERSION`。
- `core` 启动时自动执行内置 `/usr/local/bin/sedge-image --version` 读取并缓存媒体处理器版本；若二进制缺失或执行失败，则仅关闭 `images` 能力并输出清晰告警。
- 同步消除 `SEDGE_THEME_RUNTIME_DIGEST` 的跨镜像手动比对负担，改为启动时直接读取容器内置的 `/app/tools/release.json`（或内置主题运行时标识）。

#### 素材与任务账本简化

- 不再需要 `go_executor_tasks` 的容器调度状态机与 `runner` 租约，也不再需要 `templates.json`、`executors.json`、`runner-tokens.json`、`disk-slots.json`、`upload-policies.json`、`upload.ext4`、`bridges`。
- 素材处理继续使用 `asset_jobs` 租约与阶段回执表 `asset_executor_jobs`（去掉容器外键，阶段链为图片 `media → upload`、其他附件 `inspect → upload`）；`core` 重启后租约过期自动把残留 `running` 阶段置为 `failed(INTERRUPTED)` 并重试。
- `go_upload_tasks` 去掉 `executor_task_id` 与三个 `secret_*` 列，保留按意图摘要幂等与未知结果远端核对。
- `theme-inspect` 与站点构建均由 `core` 直接调用本地 Node 子进程执行。

### 2.2 彻底移除 Node 兼容核心与 ClamAV `scan`

本项目尚未正式部署，没有旧 Node 生产实例需要接管或回退：

- **移除 Node 兼容核心**：删除 `apps/server/`、根目录 Node `Dockerfile`、`compose.yaml`、`tools/docker-smoke.mjs`、`tools/migration/takeover-rehearsal.*`、`tools/migration/http-differential.ts`、`tools/migration/run-http-differential.py`、`apps/core-go/internal/migrationtest/`。
- **保留的 Node 资产**：`apps/admin/`（Vue 管理端）、`apps/site/`（Astro 静态站）、`packages/*`（契约、共享渲染、发布工具、主题 SDK/工具）、`themes/`、`tools/executor-entry.ts` / `tools/theme*.ts`（供 `core` 内按需子进程和本地主题开发使用）。
- **彻底移除 ClamAV `scan`**：删除 Go 后端扫描策略/补扫/发布扫描门禁、数据库扫描表与字段（`scan_policy_*`、`asset_scan_bindings`、`asset_rescan_jobs`、`asset_sources.scan_state/scan_version`）、契约中 `scan` 相关模型与 `capabilities.scannerConfigured`、前端扫描策略页/状态列/补扫按钮、相关接口（`/api/admin/scan-policy`、`/api/admin/assets/{id}/rescan` 等）及所有扫描测试与文档章节。
- **同步清理 `package.json` 与 `.cnb.yml`**：
  - `package.json` 移除 `dev`、`worker`、`test:migration:http`、`test:migration:takeover`，更新 `verify:go` 为 `npm run check:go && npm run test:go`，并清理仅 `apps/server` 依赖的 npm 包（如 `hono`、`@hono/node-server`、`better-sqlite3`、`ali-oss`、`@aws-sdk/client-s3`、`nodemailer`、`otplib`、`qrcode`、`@simplewebauthn/server`、`sharp` 等，以实施时 `npm run verify` 核对结果为准）。
  - `.cnb.yml` 移除 `container-node-compat`、`image-node`、`image-runner`、`image-executor`、`image-media`、`image-upload`，只保留检查流水线和 `image-core`、`image-updater` 两条镜像构建流水线。

### 2.3 极简 CNB 在线更新器（`sedge-updater`）

删除现有 TUF 签名根、sigstore 校验、5 镜像 OCI layout、GitHub Actions 发行流（`.github/workflows/online-update-*.yml`）、`tools/update-release/` 与重型宿主更新器。

改为一个极简常驻 Go 边车容器 **`sedge-updater`**（由原 `controller` 极度瘦身而来）：

- **资源开销**：静态编译纯 Go 二进制 + 极简基础镜像（`debian:bookworm-slim` + `docker-ce-cli` + `docker-compose-plugin`），`mem_limit: 192m`、`GOMEMLIMIT=64MiB`、`pids_limit: 128`。上线前压力实测：冷拉取峰值 45.59 MiB，缓存命中 16.17 MiB，0 OOM。初版 64 MiB 限额在 53 MiB 峰值下过紧，已按实测提额。
- **挂载边界**：
  - `/var/run/docker.sock`（唯一挂 Docker socket 的容器）；
  - `${SEDGE_ROOT}/updater-socket:/updater-socket`（与 `core` 通信的 Unix socket 与临时备份 token，不监听 TCP 端口）；
  - `${SEDGE_ROOT}/updater-state:/updater-state`（更新任务状态与崩溃恢复历史，仅边车可见）；
  - `${SEDGE_COMPOSE_DIR}:/compose`（1Panel 编排目录，读写 `.env` 与读取 `docker-compose.yml`）；
  - 不挂载 `/data`：SQLite 一致性备份通过 `core` 的 `/internal/backup` 端点完成。
- **独立启停**：在 Compose 中 `core` 不设置 `depends_on: updater`；站长可随时 `docker compose stop updater` 或注释该服务，完全不影响博客运行。

#### 完整更新与回滚流程

```mermaid
sequenceDiagram
  participant UI as 管理后台
  participant Core as sedge-core
  participant Upd as sedge-updater
  participant CNB as CNB Registry v2
  participant Docker as Docker / Compose

  UI->>Core: 点击「检查更新」
  Core->>Upd: Unix Socket GET /v1/check
  Upd->>CNB: GET /v2/sorkai/sedgeblog/sedge-core/tags/list
  CNB-->>Upd: tags 列表（仅筛选 vX.Y.Z 稳定标签）
  Upd-->>Core: 当前版本 vs 最新稳定版本
  Core-->>UI: 展示可更新版本

  UI->>Core: 确认更新到 vX.Y.Z
  Core->>Upd: Unix Socket POST /v1/apply {tag: "vX.Y.Z"}
  Upd->>Core: 触发 SQLite 一致性备份（VACUUM INTO / 在线 backup）
  Core-->>Upd: 返回备份文件路径与校验和
  Upd->>Docker: 记录当前 core 旧镜像 ID 与旧 .env
  Upd->>Docker: docker pull docker.cnb.cool/sorkai/sedgeblog/sedge-core:vX.Y.Z
  Upd->>Docker: 原子写入 .env (SEDGE_CORE_IMAGE) 并执行 docker compose up -d core
  loop 轮询 /health（每 2s，最长 90s）
    Upd->>Core: GET /health
  end
  alt 健康检查通过
    Upd-->>UI: 状态 = succeeded（记录新旧版本与备份路径）
  else 超时或失败
    Upd->>Docker: 还原旧 .env 与旧镜像 ID，执行 docker compose up -d core
    Upd-->>UI: 状态 = rolled_back（返回失败原因）
  end
```

关键约束：

1. **只认稳定版本标签**：查询 `docker.cnb.cool/sorkai/sedgeblog/sedge-core` 的 Registry v2 `tags/list`（必要时支持匿名/凭证 Bearer token 交换），严格匹配正则 `^v[0-9]+\.[0-9]+\.[0-9]+$` 并按 SemVer 排序；**绝不追踪 `latest` 或 `sha-*`**。
2. **镜像仓库白名单写死/配置锁定**：`updater` 仅允许拉取配置的官方仓库前缀（默认 `docker.cnb.cool/sorkai/sedgeblog/sedge-core`），拒绝任意外部镜像注入。
3. **更新前强制 SQLite 一致性备份**：优先调用 `core` 提供的内部一致性备份接口（或 SQLite `VACUUM INTO` / Online Backup API）生成独立快照并校验可读；备份失败则直接中止更新，不执行 `pull` 和重建。
4. **与 1Panel 编排保持一致**：更新通过原子修改编排目录下的 `.env`（仅更新 `SEDGE_CORE_IMAGE=` 一行，保留其他变量与注释）并执行 `docker compose -p sedgeblog-go up -d core` 完成，确保 1Panel 面板看到的编排状态与实际运行容器完全一致。
5. **可观测与防并发**：`updater` 内部维护单任务锁（同时只允许一个更新任务）与状态文件，支持 `core` 在重启期间断线重连后继续查询更新/回滚结果。
6. **不自更新**：极简 `updater` 首版只负责更新 `core`；`updater` 自身极少变动，需要时由站长在 1Panel 手动更新镜像标签，避免自我替换的复杂度。

### 2.4 内存档位下调与“只警告不拒绝”原则

取消上一版提案“8 GiB 起步、不够即拒绝”的硬门槛，支持 2 GiB / 4 GiB / 8 GiB / 16 GiB 个人主机：

| 档位         | 适用主机内存 | `core` 内存上限 (`mem_limit`) | `GOMEMLIMIT` | `updater` 内存上限 | 说明                                                         |
| ------------ | -----------: | ----------------------------: | -----------: | -----------------: | ------------------------------------------------------------ |
| `compact`    |        2 GiB |                       768 MiB |      160 MiB |            192 MiB | 建议宿主开启 ≥ 1 GiB swap；构建/大图处理速度略慢但可正常使用 |
| `standard`   |        4 GiB |                      1024 MiB |      256 MiB |            192 MiB | **个人博客默认推荐档**，空载 ~120 MiB，构建/图片峰值留有余量 |
| `balanced`   |        8 GiB |                      1536 MiB |      384 MiB |            192 MiB | 充裕档，大图与 Astro 构建更宽裕                              |
| `throughput` |       16 GiB |                      2048 MiB |      512 MiB |            192 MiB | 高配单机档                                                   |

校验与 `doctor` 策略：

- **只警告、不拒绝**：`sedge resources doctor`、安装脚本（`tools/install/install.py`）和部署检查脚本（`tools/deploy/verify-hosted.sh`）检测到主机可用内存低于档位建议值、未开启 swap 或 CPU 核心数较少时，**只输出醒目 `[WARN]` 提示（附调低档位或开启 swap 的建议）并继续执行，退出码保持 0，绝不阻断安装或启动**。
- **仅对真实配置错误报错**：只有 YAML 语法非法、必需目录不可写、必填环境变量缺失等硬故障才会返回非零退出码。
- `resources.yaml` 同步精简：删除 `executors`（不再有独立执行器容器预算）、`controllerMemory`、`taskMemoryPool`、`taskCpuPool`、`taskDiskPool`，只保留 `core` 内存/CPU/并发、`database` 读连接池与可选 `updater` 配额。

---

## 3. 镜像与极简 1Panel Compose 编排

### 3.1 最终 2 个镜像

1. **`docker.cnb.cool/sorkai/sedgeblog/sedge-core`**（`Dockerfile.core`）：
   - 构建阶段 1（`node`）：构建 `@sedge/admin` 静态产物，准备 `apps/site`、`packages/{contracts,render,theme-sdk,theme-tools}`、`tools/{executor-entry.ts,executor-io.ts,theme-runner-entry.ts}` 及生产/构建所需的 `node_modules`（供按需 `build`/`render` 子进程使用）。
   - 构建阶段 2（`go`）：编译 `sedge`（主程序）与 `sedge-image`（CGO + `libvips-dev`）。
   - 运行时阶段（`node:24-bookworm-slim` 或 `debian:bookworm-slim` + Node 24 二进制）：
     - 包含 `libvips42`、`ffmpeg`（提供 `ffprobe`）、`ca-certificates`、Node 24 运行时；
     - 包含 `/usr/local/bin/sedge`、`/usr/local/bin/sedge-image`、`/app/apps/admin/dist`、`/app/apps/site`、`/app/packages`、`/app/themes`、`/app/tools`、`/app/node_modules`；
     - 不含 Docker CLI、不含 ClamAV、不含 `apps/server`。
2. **`docker.cnb.cool/sorkai/sedgeblog/sedge-updater`**（`Dockerfile.updater`）：
   - 构建阶段（`go`）：编译极简 `sedge-updater` 二进制（无 CGO、无 SQLite 静态链接负担，因为备份通过 `core` 内部接口触发，或仅在需要时调用 `core` HTTP API）。
   - 运行时阶段（`debian:bookworm-slim`）：仅包含 `ca-certificates`、`docker-ce-cli`、`docker-compose-plugin` 和 `/usr/local/bin/sedge-updater`。`mem_limit: 192m`、`pids_limit: 128`，实测冷拉取峰值 45.59 MiB、缓存命中 16.17 MiB。

### 3.2 极简 1Panel Compose 编排（示意）

`compose.go.yml` 与 `deploy/go/compose.hosted.yml` 结构统一（仅保留 `build:` 与默认 tag 差异）：

```yaml
name: sedgeblog-go
services:
  core:
    image: ${SEDGE_CORE_IMAGE:?set the core image reference}
    init: true
    restart: unless-stopped
    stop_grace_period: 45s
    user: '1000:1000'
    read_only: true
    cap_drop: [ALL]
    security_opt: [no-new-privileges:true]
    pids_limit: 256
    mem_limit: ${SEDGE_CORE_MEMORY:-1024m}
    cpus: '${SEDGE_CORE_CPU:-2}'
    environment:
      NODE_ENV: production
      ASTRO_TELEMETRY_DISABLED: '1'
      HOST: 0.0.0.0
      PORT: '3000'
      SEDGE_DB: /data/blog.sqlite
      SEDGE_DATA_DIR: /data
      SEDGE_ADMIN_DIR: /app/apps/admin/dist
      SEDGE_CODE_ROOT: /app
      SEDGE_RESOURCES_FILE: /run/config/resources.yaml
      SEDGE_TARGETS_FILE: /run/config/targets.json
      SEDGE_SECURITY_KEYRING_FILE: /run/config/security-keyring.json
      SEDGE_STORAGE_SECRETS_FILE: /storage-secrets/credentials.json
      SEDGE_SEARCH_CREDENTIALS_DIR: /storage-secrets/search
      SEDGE_UPDATER_SOCKET: /updater-socket/updater.sock
      SEDGE_AUTH_ORIGINS: ${SEDGE_AUTH_ORIGINS:?set the HTTPS admin origin}
      ALLOWED_ORIGINS: ${SEDGE_AUTH_ORIGINS:?set the HTTPS admin origin}
      SEDGE_AUTH_RP_ID: ${SEDGE_AUTH_RP_ID:?set the admin hostname}
      SEDGE_ASSET_AVIF: ${SEDGE_ASSET_AVIF:-0}
      GOMEMLIMIT: ${SEDGE_GO_MEMORY_TARGET:-256MiB}
      GOMAXPROCS: '2'
    ports:
      - '127.0.0.1:${SEDGE_PORT:-3000}:3000'
    volumes:
      - ${SEDGE_ROOT:?set installation root}/data:/data
      - ${SEDGE_ROOT:?set installation root}/credentials:/storage-secrets
      - ${SEDGE_ROOT:?set installation root}/config:/run/config:ro
      - ${SEDGE_ROOT:?set installation root}/updater-socket:/updater-socket
    tmpfs:
      - /tmp:rw,nosuid,nodev,size=128m,mode=1777
    logging:
      driver: local
      options: { max-size: 10m, max-file: '3' }

  updater:
    image: ${SEDGE_UPDATER_IMAGE:?set the updater image reference}
    init: true
    restart: unless-stopped
    stop_grace_period: 15s
    user: '1000:1000'
    group_add:
      - '${SEDGE_DOCKER_GID:?set Docker socket GID}'
    read_only: true
    cap_drop: [ALL]
    security_opt: [no-new-privileges:true]
    pids_limit: 128
    mem_limit: 192m
    cpus: '0.25'
    environment:
      GOMEMLIMIT: 64MiB
      GOMAXPROCS: '1'
      SEDGE_UPDATER_SOCKET: /updater-socket/updater.sock
      SEDGE_COMPOSE_DIR: /compose
      SEDGE_COMPOSE_PROJECT: sedgeblog-go
      SEDGE_CORE_HEALTH_URL: http://core:3000/health
      SEDGE_IMAGE_REPO: docker.cnb.cool/sorkai/sedgeblog/sedge-core
      SEDGE_UPDATER_STATE: /updater-state
      SEDGE_REGISTRY_USERNAME: ${SEDGE_REGISTRY_USERNAME:-}
      SEDGE_REGISTRY_PASSWORD: ${SEDGE_REGISTRY_PASSWORD:-}
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - ${SEDGE_ROOT:?set installation root}/updater-socket:/updater-socket
      - ${SEDGE_ROOT:?set installation root}/updater-state:/updater-state
      - ${SEDGE_COMPOSE_DIR:?set compose dir}:/compose
    tmpfs:
      - /tmp:rw,nosuid,nodev,size=16m,mode=1777
    logging:
      driver: local
      options: { max-size: 5m, max-file: '2' }
```

> 注：`/tmp` 去掉 `noexec` 或由 Node/Astro 在 `/data/tmp/build` 工作，实施时在容器内实测 Astro/Vite/esbuild 临时文件写入路径后锁定最小权限；`updater` 触发备份时优先通过 `core` 内网/Unix socket 内部备份端点完成，无需把 `/data` 读写权限交给 `updater`。

### 3.3 宿主目录精简

`$SEDGE_ROOT` 下保留：

- `config/`：仅 `resources.yaml`、`targets.json`、`security-keyring.json`（3 个文件）；
- `data/`：SQLite 数据库、素材、备份、`/data/tmp/{build,render,media,inspect,upload}`；
- `credentials/`：对象存储与搜索推送凭据；
- `updater-socket/`：`core` 与 `updater` 通信的 Unix socket 和临时备份 token；
- `updater-state/`：更新任务状态与崩溃恢复历史（仅挂载给边车）。

彻底删除：

- `config/templates.json`、`config/executors.json`、`config/runner-tokens.json`、`config/disk-slots.json`、`config/upload-policies.json`；
- `runner-state/`、`runner-socket/`、`bridges/`、`upload.ext4` 及全部 loop 挂载脚本。

---

## 4. 目录与文件删除清单

### 4.1 Dockerfile 与编排文件

| 路径 | 原因 |
| --- | --- |
| `Dockerfile` | Node 兼容核心已彻底移除 |
| `Dockerfile.executor` | `build`/`render` 收进 `core` 子进程 |
| `Dockerfile.media` | `sedge-image` 与 `libvips`/`ffprobe` 收进 `core`；ClamAV `scan` 删除 |
| `Dockerfile.media-legacy` | 无旧媒体镜像兼容需求 |
| `Dockerfile.upload` | `upload` 收进 `core` 进程内 |
| `Dockerfile.runner` | 执行控制器取消，改为极简 `Dockerfile.updater` |
| `Dockerfile.theme-builder` | 主题构建随 `build` 子进程进 `core` |
| `compose.yaml` | Node 兼容核心编排已移除 |
| `compose.theme-runner.yaml` | 独立主题运行器容器已取消 |
| `deploy/go/templates.example.json` | 取消执行器模板配置 |
| `deploy/go/executors.example.json` | 取消执行器绑定配置 |

### 4.2 Node 兼容核心、旧迁移演练与旧脚本

| 路径 | 原因 |
| --- | --- |
| `apps/server/`（整个目录） | 彻底移除 Node 兼容核心 |
| `tools/docker-smoke.mjs` | 仅用于根目录 Node 兼容镜像冒烟 |
| `tools/media-legacy/`、`tools/media-legacy-executor.ts` | 旧媒体兼容工具 |
| `tools/executor-warm.ts`、`tools/executor-warm-bridge.ts` | 取消常驻热预览容器桥接 |
| `tools/migration/http-differential.ts`、`tools/migration/run-http-differential.py` | 取消 Go vs Node HTTP 差分测试 |
| `tools/migration/takeover-rehearsal.ts`、`tools/migration/takeover-rehearsal.md` | 取消双向接管演练 |
| `tools/migration/export-baseline.ts`、`tools/migration/verify-baseline.ts` | 依赖 `apps/server` 的旧基线导出/比对（实施时确认与 `export-go-contracts.ts` 的边界，保留纯契约生成工具） |
| `tests/*.test.ts` 中直接导入 `apps/server` 的服务端单测 | 由 Go 核心单测替代；保留 `packages/*`、`apps/site`、`apps/admin`、`deploy-compose`、`repository-hygiene` 等独立测试 |

### 4.3 Go 后端删除清单

| 路径 | 原因 |
| --- | --- |
| `apps/core-go/cmd/sedge-runner/` | 执行控制器取消 |
| `apps/core-go/cmd/sedge-upload/` | 独立上传执行器取消 |
| `apps/core-go/internal/runner/` | 容器调度、磁盘槽位、upload bridge 全部取消 |
| `apps/core-go/internal/executor/`（容器客户端、模板/绑定管理部分） | 替换为本地进程管理器（仅保留共享输入/输出数据结构或移入新包） |
| `apps/core-go/internal/migrationtest/` | Node/Go 迁移兼容测试 |
| `apps/core-go/internal/assets/{delivery_scan,scan_policy,rescan,rescan_worker}.go` 及对应测试 | ClamAV `scan` 彻底删除 |
| `apps/core-go/internal/updatefeed/` | TUF/sigstore/OCI-layout 更新源彻底删除 |
| `apps/core-go/internal/updater/`（旧宿主 TUF/OCI/5 镜像更新逻辑） | 清空重写为极简 CNB Registry v2 + Compose 更新器 |

### 4.4 旧在线更新发行链路与 CI

| 路径 | 原因 |
| --- | --- |
| `.github/workflows/online-update-release.yml` | 旧 GHCR/TUF/sigstore 发行流取消 |
| `.github/workflows/online-update-promote.yml` | 旧通道晋级流取消 |
| `tools/update-release/`（整个目录） | 旧 5 镜像 OCI layout 打包/签名/发布脚本取消 |
| `tools/install/updates.py`（旧宿主 systemd/TUF 接入逻辑） | 改为极简边车配置生成或合并进 `install.py` |
| `.cnb.yml` 中的 `container-node-compat`、`image-node`、`image-runner`、`image-executor`、`image-media`、`image-upload` | 仅保留检查流水线与 `image-core`、`image-updater` |

### 4.5 契约、数据库与前端删除项

- **契约（`packages/contracts/src/`）**：
  - `assets.ts`：删除扫描策略、补扫、扫描状态、`scannerConfigured`；
  - `execution.ts`：删除 `scan` 及容器执行器专属配置模型（保留本地构建/预览/媒体阶段所需最小类型）；
  - `updates.ts`：删除 TUF 根、通道签名、多源/多镜像 OCI 清单模型，精简为 CNB 版本检查、更新任务状态、回滚状态模型；
  - `agent-operations.ts`：同步删除扫描相关与旧多源 TUF 更新操作，重新生成 Go 绑定并同步 `integrations/ai/` 技能清单。
- **数据库（`apps/core-go/internal/database/`）**：
  - 新站未部署，直接精简初始建表，不写历史迁移脚本：删除 `scan_policy_*`、`asset_scan_bindings`、`asset_rescan_jobs`、`asset_sources.scan_state/scan_version`；精简 `asset_executor_jobs` 与 `go_upload_tasks`；删除旧多源 TUF 更新表（或精简为单表 `update_runs`）。
- **前端（`apps/admin/src/`）**：
  - 删除扫描策略页、素材列表扫描状态列（改为“已校验”）、补扫按钮及相关路由/i18n；
  - 精简系统更新页：展示当前版本、CNB 最新稳定 `v*` 版本、更新/回滚状态与最近备份路径；`updater` 未运行时友好提示“更新边车未启动”。

---

## 5. 契约、配置与文档同步范围

实施完成后，同步更新以下文档与入口，避免遗留 5/6 镜像、Node 兼容、扫描或 TUF 描述：

- `docs/go-container-deployment.md`、`docs/container-images.md`：更新为 2 镜像（`sedge-core`、`sedge-updater`）与极简 1Panel Compose 编排；
- `docs/go-resource-configuration.md`：更新为 2/4/8/16 GiB 档位与“只警告不拒绝”原则；
- `docs/online-update-guide.md`、`docs/online-update-implementation-contract.md`：更新为极简 CNB `updater` 协议与回滚流程；
- `docs/media-management.md`、`docs/asset-operations.md`、`docs/operations.md`：移除扫描与独立执行器章节；
- `docs/browser-installation.md`、`docs/release-readiness.md`、`docs/README.md`、`CONTRIBUTING.md`、`AGENTS.md`、`CHANGELOG.md`：同步新目录归属、命令与验收标准。

---

## 6. 阶段拆分与验证门禁

按**先删冗余 → 再合运行时 → 最后做极简 CNB `updater`**分三个阶段推进。每阶段独立提交、独立验收，确保仓库在每个阶段结束时都处于可构建、可测试的绿色状态。

### 阶段 1：删冗余（清理 Node 兼容核心、ClamAV 扫描与旧更新发行链）

**目标**：先把仓库里确定不再需要的代码、镜像、契约、表结构、脚本和 CI 作业一次性删干净，大幅降低阶段 2 和阶段 3 的改动面。

**主要改动**：
1. 删除 `apps/server/`、根目录 `Dockerfile`、`compose.yaml`、`tools/docker-smoke.mjs`、`tools/media-legacy*`、`tools/migration/{http-differential,run-http-differential,takeover-rehearsal}*`、`apps/core-go/internal/migrationtest/`，以及直接依赖 `apps/server` 的旧服务端测试。
2. 全栈删除 ClamAV `scan`：Go 素材/发布/路由/诊断/权限、数据库建表、`packages/contracts`、Go 绑定生成、AI 技能包、`apps/admin` 扫描页面与按钮、`Dockerfile.media` 中的 `scan` target、扫描测试。
3. 删除旧在线更新发行链：`.github/workflows/online-update-*.yml`、`tools/update-release/`、`apps/core-go/internal/updatefeed/`，以及 `apps/core-go/internal/updater/` 中的旧 TUF/sigstore/OCI 逻辑（阶段 1 可先保留最小占位接口或同步清理路由，待阶段 3 接入极简实现）。
4. 清理 `package.json`（移除已删脚本与无用 Node 依赖、调整 `verify:go`）和 `.cnb.yml`（移除 `container-node-compat` 与 `image-node`）。

**阶段 1 验证门禁**：
- [ ] `npm run check:repository && npm run check:private && npm run check:ai` 全绿；
- [ ] `npm run check && npm run lint && npm run check:themes && npm test` 全绿（无残留 `apps/server` 或 `scan` 引用）；
- [ ] `npm run build -w @sedge/admin && npm run check:bundles && npm run build -w @sedge/site` 全绿；
- [ ] `npm run verify:go`（`go vet ./...` + `go test -race ./...`）全绿；
- [ ] `npm run test:go:native` 全绿；
- [ ] `npm run check:format && npm run check:dependency-licenses && git diff --check` 全绿；
- [ ] 全局检索确认无残留 `scan_policy`、`scannerConfigured`、`takeover-rehearsal`、`apps/server` 活跃引用。

---

### 阶段 2：合运行时（全部执行器进 `core` + 极简资源与 1Panel 编排）

**目标**：彻底取消一次性执行器容器与 `controller`，把 `build`、`render`、`media`、`inspect`、`upload` 全部收进 `core` 容器，落地 2/4/8/16 GiB“只警告不拒绝”的资源配置与自动版本自检。

**主要改动**：
1. **媒体与探测入 `core`**：
   - 拆出纯 Go `internal/mediaprobe/`（签名校验 + `ffprobe` 调用）；
   - 新建 `internal/mediaexec/` 托管 `sedge-image` 按需子进程（单并发、独立进程组超时 kill、有界输出、崩溃隔离）；
   - 在 `cmd/sedge-image` 启动时自写 `/proc/self/oom_score_adj`（失败只记日志不阻断）；
   - `core` 启动自动执行 `sedge-image --version` 获取处理器版本，删除 `SEDGE_IMAGE_PROCESSOR_VERSION` 强制配置。
2. **上传入 `core`**：
   - 改造 `internal/uploadtask/` 与 `internal/uploads/` 为进程内调用（直读已解密凭据、保留 host 白名单/私网拒绝/checkpoint/幂等与未知结果核对）；
   - 精简 `asset_executor_jobs` 与 `go_upload_tasks` 表结构及重启恢复逻辑。
3. **`build` 与 `render` 入 `core`**：
   - 新建本地 Node 子进程执行器（如 `internal/nodeexec/`），按需拉起 `node --import tsx tools/executor-entry.ts` 执行 `build`、`render`、`theme-inspect`，用完即退出；
   - 在 `tools/executor-entry.ts` 启动时自写 `/proc/self/oom_score_adj`（失败只记日志不阻断）；
   - 删除 `tools/executor-warm.ts`、`tools/executor-warm-bridge.ts`。
4. **移除执行控制器与多余镜像/配置**：
   - 删除 `cmd/sedge-runner`、`cmd/sedge-upload`、`internal/runner`、`Dockerfile.executor`、`Dockerfile.media`、`Dockerfile.upload`、`Dockerfile.runner`、`Dockerfile.theme-builder`、`compose.theme-runner.yaml`、`deploy/go/{templates,executors}.example.json`；
   - 更新 `Dockerfile.core`（集成 Node 24、`apps/site`、`packages/*`、`libvips42`、`ffmpeg`、`sedge-image`）。
5. **资源配置与安装/部署脚本瘦身**：
   - 更新 `internal/resources/` 支持 `compact`(2G)/`standard`(4G)/`balanced`(8G)/`throughput`(16G)，`doctor` 与安装器对内存不足**只打印警告、绝不阻断**；
   - 更新 `compose.go.yml`、`deploy/go/compose.hosted.yml`、`deploy/go/compose.env.example`、`tools/deploy/{prepare-hosted,verify-hosted,pull-images}.sh`、`tools/install/install.py`；
   - 更新 `.cnb.yml` 移除 `image-runner`、`image-executor`、`image-media`、`image-upload`。

**阶段 2 验证门禁**：
- [ ] `npm run verify`、`npm run verify:go`、`npm run test:go:native` 全绿；
- [ ] `Dockerfile.core` 本地构建成功；容器镜像边界检查通过（含 `sedge-image`/`libvips`/`ffprobe`/`node`，无 Docker CLI、无 Docker socket、非 root、只读根、`cap_drop: ALL`）；
- [ ] 容器内端到端冒烟（更新后的 `tests/go-production-stack.py` 或新单核冒烟）：
  - 启动 `core` 后无任何一次性容器创建；
  - 图片上传（JPEG/PNG/WebP/动图/损坏图）通过，子进程被 kill 后 `core` 保持 `/health` 200；
  - 音视频/PDF 附件探测与上传通过；
  - 后台 Markdown 实时预览（`render` 子进程）与发布整站构建（`build` 子进程）通过，任务结束后无常驻 Node 进程；
  - `core` 重启后中断的素材/发布任务正确恢复；
- [ ] `sedge resources doctor` 与 `tools/install/test_install.py` 验证：在模拟 2 GiB / 低内存环境下输出清晰 `[WARN]` 且退出码为 0（不阻断）；
- [ ] `.env` 中不再要求 `SEDGE_IMAGE_PROCESSOR_VERSION`，`core` 自动探测内置版本成功；
- [ ] `npm run check:repository && npm run check:private && git diff --check` 全绿。

---

### 阶段 3：极简 CNB `updater` 边车

**目标**：交付限额 192 MiB 的极简 `sedge-updater` 边车容器，打通 CNB 镜像仓库稳定版检查、更新前 SQLite 一致性备份、`.env` + `docker compose up -d core` 滚动更新与健康检查失败自动回滚。

**主要改动**：
1. **极简 `sedge-updater` 服务（`apps/core-go/cmd/sedge-updater` + `internal/updater`）**：
   - Unix socket HTTP/JSON API：`GET /v1/status`、`GET /v1/check`、`POST /v1/apply`、`GET /v1/runs/{id}`；
   - CNB Docker Registry v2 客户端：查询 `docker.cnb.cool/sorkai/sedgeblog/sedge-core` 的 `tags/list`，仅筛选 `vX.Y.Z` 稳定版本并按 SemVer 比较；
   - 更新编排引擎：单并发锁 → 调用 `core` 内部备份端点生成并校验 SQLite 一致性备份 → 记录旧镜像 ID 与旧 `.env` → `docker pull` 新镜像 → 原子更新 `.env` 并执行 `docker compose up -d core` → 轮询 `http://core:3000/health` → 超时/失败自动还原 `.env` 并切回旧镜像 ID 回滚。
2. **`core` 与管理端接入**：
   - `core` 暴露仅供内部/本机调用的 SQLite 一致性备份能力（或复用现有备份服务）；
   - `core` 更新管理接口转发至 `SEDGE_UPDATER_SOCKET`；socket 不存在或连接失败时返回“更新服务未运行”而非报错崩溃；
   - 精简 `packages/contracts/src/updates.ts`、Go 绑定与 `apps/admin` 系统更新页面。
3. **镜像、Compose 与 CI**：
   - 重写 `Dockerfile.updater` 为极简运行时镜像；
   - 在 `compose.go.yml` 与 `deploy/go/compose.hosted.yml` 中加入可独立启停的 `updater` 服务（`core` 无 `depends_on` 强依赖）；
   - `.cnb.yml` 新增 `image-updater` 流水线，最终只构建发布 `sedge-core` 和 `sedge-updater` 两个镜像；
   - 同步更新全部受影响文档与 `CHANGELOG.md`。

**阶段 3 验证门禁**：
- [ ] `npm run verify`、`npm run verify:go`、`npm run test:go:native` 全绿；
- [ ] `updater` 单元测试全绿：
  - Registry v2 标签过滤（正确识别 `v1.2.3`，忽略 `latest`/`sha-*`/非法标签）；
  - 镜像仓库白名单校验（拒绝非目标仓库地址）；
  - `.env` 原子更新与回滚保留无关变量与注释；
  - 备份失败中止更新、pull 失败不改动 `.env`、`/health` 超时自动切回旧镜像 ID 回滚；
- [ ] 本地 Docker Compose 集成实测：
  - 停掉 `updater` 后 `core` 独立启动与全部博客功能正常；
  - 启动 `updater` 后空闲 RSS 低于 64 MiB，冷拉取峰值低于 192 MiB 限额且 0 OOM；
  - 模拟正常版本升级（`v0.1.0` → `v0.1.1`）：备份落盘、`.env` 更新、容器切换、`/health` 通过；
  - 模拟坏镜像升级（健康检查失败）：自动回滚至旧镜像 ID 与旧 `.env`，`core` 恢复服务；
- [ ] `.cnb.yml` 仅保留 `image-core` 与 `image-updater` 两条镜像发布作业，`npm run check:format` 通过；
- [ ] `npm run check:repository && npm run check:private && npm run check:history && git diff --check` 全绿；
- [ ] 在目标 Linux 主机完成实机验收，证据写入 `docs/evidence/core-runtime-consolidation-YYYY-MM-DD.md`。

---

## 7. 确认与实施结果

1. 方案已于 2026-11-30 确认，并按 **阶段 1 → 阶段 2 → 阶段 3** 顺序完成，每阶段跑完验证门禁再进入下一阶段。
2. 与提案的两处结构偏差（均已落地，正文按最终实现描述）：更新边车从「3 个镜像」收敛为 2 个，`build`/`render`/`media`/`inspect`/`upload` 全部进 `core`；内存门槛从 8 GiB 硬拒绝改为 2/4/8/16 GiB 只警告。
3. 上线前审计把 `sedge-updater` 从 64 MiB/64 PIDs 提到 `192m`/128 PIDs（冷拉取峰值 45.59 MiB，64m 会在拉取时 OOM），并新增独立的 `updater-state` 挂载；正文已按最终实现更新。
4. 收尾与首轮 CI 期间补修的缺陷（执行器错误码优先级、安装目录/`.env` 属主、`go.mod` 残留依赖、执行器工作目录、`theme-inspect` 入队类型、Node 版本校验范围、备份代码清单，以及四处 CI 配置问题）逐条记在[证据](evidence/core-runtime-consolidation-2026-11-30.md)第 5、5b 节。
