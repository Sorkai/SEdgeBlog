# Go 容器运行

面向维护本机实例或 1Panel 部署的操作者。整套系统只有两个镜像：`sedge-core`（Go 核心、后台静态产物、Astro 渲染、`sedge-image`、Node 24）和可选的 `sedge-updater`（更新边车）。构建、预览、图片处理、附件探测和上传都在 `core` 进程内完成，没有一次性执行器容器，也没有控制器。

## 1. 先建目录

容器以 `1000:1000` 运行，且根文件系统只读。绑定挂载的源目录必须先建好：

```bash
sudo install -d -m 700 -o 1000 -g 1000 /opt/sedgeblog/{config,data,credentials,updater-socket,updater-state}
```

- `config/`：`resources.yaml`、`targets.json`、`security-keyring.json`（只读挂进核心）；
- `data/`：SQLite、素材、备份、`tmp/` 临时工作目录；
- `credentials/`：对象存储与搜索推送凭据；
- `updater-socket/`：核心与边车之间的 Unix socket 和临时备份 token；
- `updater-state/`：更新边车状态与崩溃恢复历史（仅挂载给边车）。

## 2. 生成配置

```bash
# 两个镜像先拉到本机
docker pull docker.cnb.cool/sorkai/sedgeblog/sedge-core:v0.1.0
docker pull docker.cnb.cool/sorkai/sedgeblog/sedge-updater:v0.1.0

# 资源档位（auto 会按可见内存选档；内存不足只打印 [WARN]）
docker run --rm --network=none -v /opt/sedgeblog/config:/run/config \
  docker.cnb.cool/sorkai/sedgeblog/sedge-core:v0.1.0 \
  resources generate --profile auto --output=/run/config/resources.yaml
```

`resources.yaml` 只需四段：

```yaml
schemaVersion: 1
profile: standard
core: { memory: 1024MiB, cpu: 2, goMemoryTarget: 256MiB, maxRequests: 128, requestTimeout: 120s, readHeaderTimeout: 10s }
database: { readConnections: 4, cachePerConnection: 4MiB, busyTimeout: 5s }
updater: { memory: 192MiB, cpu: 0.25 }
```

档位与宿主的对应关系、以及“只警告不拒绝”的边界见[资源配置](go-resource-configuration.md)。

还需要两份私有文件：

```bash
# 发布目标列表先留空（容器内以只读挂载，在宿主维护更新）
echo '[]' | sudo tee /opt/sedgeblog/config/targets.json
sudo chown 1000:1000 /opt/sedgeblog/config/targets.json
sudo chmod 600 /opt/sedgeblog/config/targets.json

# 两步验证/凭据加密用的密钥环；核心只接受 32 字节 base64
key=$(head -c 32 /dev/urandom | base64 | tr -d '\n')
printf '{"active":"k1","keys":{"k1":"%s"}}\n' "$key" | sudo tee /opt/sedgeblog/config/security-keyring.json
sudo chown 1000:1000 /opt/sedgeblog/config/security-keyring.json
sudo chmod 600 /opt/sedgeblog/config/security-keyring.json
```

## 3. 首次建号

核心独占数据库写锁，所以建号必须在 `core` 启动前完成：

```bash
sudo install -m 600 -o 1000 -g 1000 /dev/stdin /opt/sedgeblog/config/initial-password <<< '至少十四个字符的初始密码'
docker compose -p sedgeblog-go run --rm -T --no-deps core setup \
  --db=/data/blog.sqlite --username admin --password-file=/run/config/initial-password
sudo rm /opt/sedgeblog/config/initial-password
```

建号会创建数据库与安装标记，并把该账号提升为站点所有者。

## 4. 启动

```bash
# 只启动核心：写作、预览、构建、发布全部可用
docker compose -p sedgeblog-go up -d core

# 需要后台在线更新时再启动边车；随时可以单独停掉
docker compose -p sedgeblog-go up -d updater
```

`compose.go.yml` 的关键约束：

- `core` 不 `depends_on` 边车；边车不存在时后台「系统更新」只显示“更新边车未启动”；
- `core` 只挂 `data`、`credentials`、`config`、`updater-socket`，没有 Docker socket；
- `core` 与边车都是非 root、只读根、`cap_drop: ALL`、`no-new-privileges`；
- 端口只绑 `127.0.0.1`，对外由反向代理终止 HTTPS；请在反向代理（1Panel / OpenResty / Nginx）配置中显式拦截内部管理路径：
  ```nginx
  location ^~ /internal/ { return 404; }
  ```
  （`core` 自身也会在校验 loopback/私网来源的同时拒绝携带 `X-Forwarded-For` / `Forwarded` 等反代头的 `/internal/backup` 请求。）

## 5. 自检

```bash
sudo bash tools/deploy/verify-hosted.sh --root /opt/sedgeblog --compose-dir /opt/sedgeblog/compose
```

自检只读：目录属主、`.env` 必填项、容器状态、`/health`、核心与媒体处理器版本、空闲时无遗留子进程、边车内存与 socket。全部通过才返回 0。

## 6. 升级与回退

- 在线更新：后台「系统更新」→「检查更新」→「更新到 vX.Y.Z」。边车先生成 SQLite 一致性备份，再拉镜像、改 `.env`、重启核心并轮询 `/health`；失败自动恢复旧 `.env` 与旧镜像。
- 手工升级：改 `.env` 里的 `SEDGE_CORE_IMAGE`，然后 `docker compose -p sedgeblog-go up -d core`。
- 回退：把 `SEDGE_CORE_IMAGE` 改回上一版本并重新 `up -d core`；数据备份在 `data/backups/`，恢复步骤见[静态发布与恢复](deployment.md)与[日常运维](operations.md)。

## 7. 常见问题

| 现象 | 原因与处理 |
| --- | --- |
| 容器启动即退出，日志提示 `resource configuration unavailable` | `config/resources.yaml` 缺失或属主不是 1000:1000 |
| 后台提示“图片处理不可用” | 容器内 `sedge-image --version` 失败；查看启动日志，必要时重建镜像 |
| 构建任务失败并提示超时 | 单任务 10 分钟上限；缩小主题或检查宿主负载。并发固定为 1，不会互相拖垮 |
| 更新后 `core` 起不来，边车报告已回滚 | 看 `updater` 日志与 `data/backups/`；修复后重新检查更新 |
| 宿主内存不足 | 只打印 `[WARN]`；开 swap 或把 `profile` 降到 `compact`，不要手工改 `mem_limit` 绕过 |
