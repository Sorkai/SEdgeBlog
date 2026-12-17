# Go 资源配置与内存档位

核心只需要一份很小的资源文件：容器内存/CPU 上限、Go 软目标、请求并发与 SQLite 读连接池。没有执行器池、控制器预算或上传工作盘——这些能力都已并入 `core` 进程。命令不打开博客数据库，不改既有配置，也不启停服务。

## 档位

| 档位         | 适用宿主 | `core` 内存上限 | `GOMEMLIMIT` | 建议并发 | 说明                                          |
| ------------ | -------: | --------------: | -----------: | -------: | --------------------------------------------- |
| `compact`    |    2 GiB |          768 MiB |      160 MiB |       64 | 建议宿主开启 ≥ 1 GiB swap；构建与大图处理略慢 |
| `standard`   |    4 GiB |         1024 MiB |      256 MiB |      128 | **个人博客默认推荐**，空载约 120 MiB          |
| `balanced`   |    8 GiB |         1536 MiB |      384 MiB |      256 | 大图与 Astro 构建更宽裕                       |
| `throughput` |   16 GiB |         2048 MiB |      512 MiB |      512 | 高配单机                                      |

`auto` 取能放下的最高档；都放不下时退回 `compact`，不拒绝安装。四个档位的 `updater` 配额统一为 192 MiB / 0.25 CPU；实测冷拉取峰值 45.59 MiB、缓存命中 16.17 MiB，192 MiB 是上限而不是常驻占用。

## 生成与检查

```sh
# 打印建议档位（含机器探测结果与 [WARN]）
sedge resources generate --profile auto

# 写成新文件；拒绝覆盖已有文件
sedge resources generate --profile standard --output=/run/config/resources.yaml

# 校验已有文件；只报语法/字段错误
sedge resources check --source=/run/config/resources.yaml

# 体检：内存、swap、CPU 不足只打印 [WARN]，退出码始终为 0
sedge resources doctor --source=/run/config/resources.yaml

# 生成 compose 资源覆盖（与 compose.go.yml 合并）
sedge resources compose --source=/run/config/resources.yaml
```

`generate` 的输出第一行是注释，包含机器探测结果和建议列表，便于事后核对当时的选择。

## 只警告、不拒绝

- `sedge resources doctor`、`tools/install/install.py` 与 `tools/deploy/prepare-hosted.sh` 检测到内存低于档位建议、未开启 swap 或 CPU 核数较少时，只输出醒目 `[WARN]` 并继续执行，退出码保持 0；
- 只有 YAML 语法非法、必填字段缺失、目录不可写、`goMemoryTarget >= core.memory` 这类真实配置错误才返回非零；
- 容器内存上限始终由 `compose.go.yml` 的 `mem_limit` 决定；环境变量 `SEDGE_CORE_MEMORY` / `SEDGE_CORE_CPU` / `SEDGE_GO_MEMORY_TARGET` / `SEDGE_CORE_MAX_REQUESTS` / `SEDGE_CORE_REQUEST_TIMEOUT` / `SEDGE_CORE_READ_HEADER_TIMEOUT` 只作为同一份 YAML 的回填值，改档位时两者一起改。

## 字段

```yaml
schemaVersion: 1
profile: standard

core:
  memory: 1024MiB        # 容器硬上限
  cpu: 2                 # 容器 CPU 配额
  goMemoryTarget: 256MiB # Go 软目标，必须小于 memory
  maxRequests: 128       # 同时在处理的 HTTP 请求数
  requestTimeout: 120s
  readHeaderTimeout: 10s

database:
  readConnections: 4     # SQLite 读连接池
  cachePerConnection: 4MiB
  busyTimeout: 5s

updater:
  memory: 192MiB         # 边车限额；不启用在线更新时保留默认值
  cpu: 0.25
```

把 `goMemoryTarget` 设得过高会挤掉 Node 子进程和页缓存；设为 0 或大于等于 `memory` 会被拒绝。
