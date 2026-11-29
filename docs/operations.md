# 日常运维

面向已经按[Go 容器运行](go-container-deployment.md)部署好的实例。所有命令都在编排目录执行，项目名固定为 `sedgeblog-go`。

## 启停

```bash
docker compose -p sedgeblog-go up -d core        # 只启动核心
docker compose -p sedgeblog-go up -d updater     # 需要在线更新时再启动边车
docker compose -p sedgeblog-go stop updater      # 停掉边车不影响写作、预览、构建、发布
docker compose -p sedgeblog-go logs -f --tail=200 core
```

`core` 不依赖 `updater` 启动。边车停掉后，后台「系统更新」显示“更新边车未启动”，其余功能正常。

## 数据库与备份

- 在线备份：后台「备份」页创建，或 `POST /internal/backup`（仅边车使用）。备份写到 `data/backups/<id>.sqlite`，另有同名 `.json` 记录摘要与大小。
- 更新前备份：边车在拉镜像之前调用核心的一致性备份接口；备份失败立即中止更新，不改 `.env`。
- 恢复：按[静态发布与恢复](deployment.md)的隔离恢复流程执行；恢复后的数据库会取消未完成任务并把执行器任务标为失败，需要重新触发。

## 日志与排障

| 现象 | 查看位置 | 说明 |
| --- | --- | --- |
| 构建失败 | 后台「发布」页任务说明；`core` 日志 | 单任务 10 分钟上限；失败只影响当前发布 |
| 预览失败 | 后台编辑器；`core` 日志 | `render` 子进程 2 分钟上限 |
| 图片处理失败 | 后台素材任务；`core` 日志 | `sedge-image` 缺失时图片能力整体关闭 |
| 更新失败 | 后台「系统更新」；`updater` 日志 | 失败会回滚 `.env` 与旧镜像；备份路径写在记录里 |

日志不打印密钥、认证头或带签名 URL；任务日志只保留错误码和有界摘要。

## 资源调整

1. 改 `config/resources.yaml` 的 `profile` 或具体字段；
2. 用 `sedge resources compose --source=...` 重新生成资源覆盖，回填 `.env` 的 `SEDGE_CORE_MEMORY`、`SEDGE_CORE_CPU`、`SEDGE_GO_MEMORY_TARGET`；
3. `docker compose -p sedgeblog-go up -d core` 重建容器。

内存不足只打印 `[WARN]`，不会拒绝启动。详见[资源配置](go-resource-configuration.md)。

## 目录清理

- `data/tmp/`：核心启动时清理超过 24 小时的遗留工作目录；不要手工删除正在运行的任务目录。
- `data/executor-tasks/`：任务输入/输出的持久副本；已释放的任务只剩审计行，可定期清理 30 天前的目录。
- `data/backups/`：按保留策略删除；删除前确认没有更新记录引用。
- 不要批量删除 `data/` 或 `credentials/`；先核对属主、活动容器与备份引用。

## 自检

```bash
sudo bash tools/deploy/verify-hosted.sh --root /opt/sedgeblog --compose-dir /opt/sedgeblog/compose
```

只读检查目录属主、`.env` 必填项、容器状态、`/health`、核心/媒体处理器/Node 版本、空闲子进程、边车内存与 socket。
