# 安装与首次启动

一条命令准备 Linux 宿主的目录与配置，`core setup` 建号，之后全部在 `/admin/` 里写作。整套系统只有两个镜像：`sedge-core` 与可选的 `sedge-updater`；构建、预览、图片处理、附件探测和上传都在 `core` 进程内完成，没有独立执行器容器、控制器或上传工作盘。

不想用安装脚本时，逐步手工部署见 [Go 容器运行](go-container-deployment.md)。

## 1. 宿主准备

- Linux（x86_64 或 arm64），Docker Engine 24 以上并带 Compose v2 插件；
- `git`、`python3` 3.9 以上；
- 内存 2 GiB 起（`compact` 档），4 GiB 为推荐档（`standard`）；
- 磁盘给镜像、构建缓存和备份合计预留 5 GiB 以上。

内存、swap 或 CPU 不足时安装脚本只打印 `[WARN]` 并以 0 退出，不会拒绝安装；档位与宿主的对应关系见 [资源配置](go-resource-configuration.md)。2–4 GiB 主机建议先开至少 1 GiB swap，构建和批量图片处理的峰值会被它吸收。

## 2. 准备安装目录

```sh
git clone git@github.com:Sorkai/SEdgeBlog.git
cd SEdgeBlog

sudo python3 tools/install/install.py install /opt/sedgeblog \
  --origin https://admin.example.com --profile standard
```

`--origin` 必须与管理站实际地址逐字一致（不带末尾斜杠和路径），它决定会话 Cookie、WebAuthn 的 RP ID 与 CORS 白名单。公网地址只接受 HTTPS；只有 `http://localhost`、`http://127.0.0.1` 走隧道调试时才允许明文。

这条命令只写文件，不构建镜像、不启动容器、不格式化任何磁盘：

| 产物 | 说明 |
| --- | --- |
| `config/resources.yaml` | 资源档位；`core` 启动时读取 |
| `config/targets.json` | 发布目标，初始为空数组 |
| `config/security-keyring.json` | 两步验证与凭据加密密钥环，随机 32 字节 |
| `compose/docker-compose.yml` | 两个服务的编排文件 |
| `compose/.env` | 镜像引用、端口、内存与 CPU 回填值 |
| `installation.json` | 安装标记，供 `status` 核对 |

目录 `config/`、`data/`、`credentials/`、`updater-socket/`、`updater-state/`、`compose/` 会建成 `1000:1000`，因为容器以非 root 运行。

常用参数：

- `--image core=docker.cnb.cool/sorkai/sedgeblog/sedge-core:v1.2.3`：换镜像引用，默认取 `docker.cnb.cool/sorkai/sedgeblog/sedge-{core,updater}:v0.1.0`；`--image` 可重复，`kind` 只取 `core` 或 `updater`；
- `--port 3100`：换宿主端口，始终只绑 `127.0.0.1`；
- `--profile auto`：按可见内存选档，不足时退回 `compact`；
- `--plan`：只打印将要写的路径、镜像和警告，不落盘、不碰 Docker。

重跑同一目录只会补缺：已有文件内容相同就跳过，内容不同则停下并保留原文件。查看已装实例用 `install.py status /opt/sedgeblog`，单独复查资源建议用 `install.py doctor /opt/sedgeblog`。

**不需要 systemd 服务**：两个容器都是 `restart: unless-stopped`，宿主重启由 Docker 自己拉起，顺序由健康检查保证。

## 3. 首次建号

核心独占数据库写锁，所以建号必须在 `core` 启动前完成：

```sh
cd /opt/sedgeblog/compose

sudo install -m 600 -o 1000 -g 1000 /dev/stdin /opt/sedgeblog/config/initial-password <<< '至少十四个字符的初始密码'
sudo docker compose run --rm -T --no-deps core setup \
  --db=/data/blog.sqlite --username admin --password-file=/run/config/initial-password
sudo rm /opt/sedgeblog/config/initial-password
```

密码长度 14–2048 字符。命令创建数据库、写入管理员并把他提升为站点所有者；重复执行会因为“已有管理员”而失败，这是预期行为。

## 4. 启动

```sh
cd /opt/sedgeblog/compose

# 只启动核心：写作、预览、构建、发布全部可用
sudo docker compose up -d core

# 需要后台在线更新时再启动边车；随时可以单独停掉
sudo docker compose up -d updater
```

启动后先跑一次只读自检：

```sh
# 在仓库目录里执行
sudo bash tools/deploy/verify-hosted.sh --root /opt/sedgeblog --compose-dir /opt/sedgeblog/compose
```

它逐项核对目录属主、`.env` 必填项与属主、容器状态、`/health`、核心与 `sedge-image` 版本、Node 运行时、空闲时是否残留子进程、配置完整性；全部通过才返回 0。

## 5. 打开后台

后台只监听回环地址，先建隧道：

```sh
ssh -L 3000:127.0.0.1:3000 用户名@服务器地址
```

浏览器打开 `http://localhost:3000/admin/`，用建号时的账号登录。已有管理域名时，把反向代理指向 `127.0.0.1:3000` 并终止 HTTPS，`--origin` 用该域名，不要再用隧道地址。

静态前台在首次发布前显示占位页；发布一次后由前台接管站点根路径。

## 6. 日常操作

`docker compose` 就是全部运维入口，没有 `manage.py`，也没有控制器进程。

| 目的 | 命令（在 `/opt/sedgeblog/compose` 下） |
| --- | --- |
| 停止 | `sudo docker compose stop` |
| 启动 | `sudo docker compose up -d` |
| 状态 | `sudo docker compose ps` |
| 日志 | `sudo docker compose logs -f --tail=200 core` |
| 只重启核心 | `sudo docker compose up -d --force-recreate core` |

调整资源档位：

1. 改 `config/resources.yaml` 里的 `profile`、`core.memory`、`core.cpu`、`core.goMemoryTarget`；
2. 同步 `compose/.env` 的 `SEDGE_CORE_MEMORY`、`SEDGE_CORE_CPU`、`SEDGE_GO_MEMORY_TARGET`，两者必须一致；
3. `sudo docker compose up -d core` 重建容器。这一步会短暂停机，边车不受影响。

改之前可以先让镜像给出建议，只读且不写文件：

```sh
sudo docker run --rm --network=none \
  -v /opt/sedgeblog/config:/run/config:ro \
  docker.cnb.cool/sorkai/sedgeblog/sedge-core:v0.1.0 \
  resources doctor --source=/run/config/resources.yaml
```

## 7. 在线更新

边车启动后，后台「系统更新」可以检查并更新到新的稳定版本（`vX.Y.Z`）：

1. 用 SQLite 在线备份接口先取一致性备份，落在 `data/backups/`；
2. 从仓库读取比当前更新的稳定 tag，`docker pull` 新镜像；
3. 原子改写 `compose/.env` 里的 `SEDGE_CORE_IMAGE` 一行并留 `.env.bak`；
4. `docker compose up -d core`，在 90 秒内轮询 `/health`；
5. 超时或健康检查失败时恢复旧 `.env`、重启旧镜像，并把失败原因写进运行记录。

边车没启动时，该页只显示“更新边车未启动”，写作、预览、构建与发布完全不受影响。手工升级就是改 `.env` 的 `SEDGE_CORE_IMAGE` 再 `up -d core`；回退把这一行改回上一版本重跑同一条命令，数据库不会自动回退，需要时按备份恢复。

## 8. 备份与恢复

后台「备份」生成含数据库、素材与配置的一致快照，默认保存在 `data/backups/`，应当定期复制到宿主机之外。恢复走隔离流程，不要直接把旧文件覆盖到活动目录：

```sh
cd /opt/sedgeblog/compose
sudo docker compose stop core
sudo docker compose run --rm -T --no-deps core restore \
  --source=/data/backups/<备份文件> --destination=/data/restore-check
```

核对恢复结果并替换活动 `data/` 后，恢复默认开启安全锁（`SECURITY_RESTORE_CHECK`）。重新启动 `core` 前，须由站点所有者完成离线恢复确认以解锁登录：

```sh
sudo docker compose run --rm -T --no-deps core recover-account \
  --db=/data/blog.sqlite --owner admin --local-owner-access --confirm-restore
sudo docker compose up -d core
```

完整判定标准见 [静态发布与恢复](deployment.md)、[日常运维](operations.md) 与 [账号安全运维](security-operations.md)。

## 9. 本机非容器运行

源码本机运行时仍有 `sedge console`：它是轻量父进程，先监听 HTTP 再拉起 `sedge serve` 子进程，并提供 `/setup/` 与 `/maintenance/` 两个页面，用于没有 Docker 的调试场景。容器部署不使用这条路径，也不再提供这两个路径；容器里建号走第 3 节的 `core setup`。设计与边界见 [安装控制台设计](installation-console-design.md)。

## 10. 排错

| 现象 | 原因与处理 |
| --- | --- |
| 容器起来就退出，日志是 `resource configuration unavailable` | `config/resources.yaml` 缺失，或属主不是 `1000:1000`；重跑安装脚本补文件 |
| 后台提示“图片处理不可用” | 容器内 `sedge-image --version` 失败；`docker compose logs core` 看启动自检输出，必要时重建镜像 |
| 后台提示“视频探测不可用” | 容器内缺 `ffprobe`；属于镜像损坏，重新 `docker pull` |
| 构建任务失败并提示超时 | 单任务上限 10 分钟；缩小主题或降低并发负载，不要手工放宽 `mem_limit` |
| 更新后核心起不来，边车报告已回滚 | 看 `docker compose logs updater` 与 `data/backups/`；修复后重新检查更新 |
| 在线更新一直失败 | `compose/.env` 属主不是 1000，边车改不了；`verify-hosted.sh` 会直接标出这一项 |
| 宿主内存不足 | 只打印 `[WARN]`；开 swap 或把档位降到 `compact`，不要绕过 `mem_limit` |
| 端口被占用 | 改 `--port` 或 `compose/.env` 的 `SEDGE_PORT` 后重建容器 |

本入口只准备新的独立实例。已有 Node/Go 实例、生产文章和旧站地址按备份恢复与迁移流程处理，不要把旧数据库直接塞进新安装目录。
