# 源码本机安装控制台

`sedge console` 只服务**没有 Docker 的源码本机调试**：它先监听浏览器入口，再拉起同版本的 `sedge serve` 子进程，并提供 `/setup/` 与 `/maintenance/` 两个内嵌页面。容器部署不使用这条路径，也不提供这两个地址；生产安装走 `tools/install/install.py` + `core setup`，见[安装与首次启动](browser-installation.md)。

## 适用与边界

- 适用：macOS/Linux 上直接跑 `sedge` 二进制、需要浏览器建号或维护页兜底的开发与验收场景。
- 不适用：1Panel/Docker Compose 实例。容器内建号必须用 `core setup`，维护操作走 `docker compose run --rm --no-deps core ...`。
- 控制台不挂载 Docker socket，不执行浏览器提交的路径、镜像名或 Shell 命令；它只管理本机 `sedge serve` 子进程和一份私有安装状态。
- 安装凭证与恢复凭证只落本机私有目录，不进 URL、日志或浏览器的 localStorage/sessionStorage。

## 启动

```sh
# 1) 编译（仓库根执行）
cd apps/core-go
go build -o ../../.local/bin/sedge ./cmd/sedge
go build -o ../../.local/bin/sedge-image ./cmd/sedge-image
cd ../..

# 2) 启动控制台；首次会写 .local/installation/setup-token.json
SEDGE_CODE_ROOT=. SEDGE_IMAGE_BIN=.local/bin/sedge-image \
  .local/bin/sedge console \
  --state-dir .local/installation \
  --listen 127.0.0.1:3000 \
  --origin http://localhost:3000 \
  --upstream 127.0.0.1:3001
```

控制台把业务进程固定在上游 `127.0.0.1:3001`，浏览器只访问 `--origin` 指定的精确来源。公网使用时必须换成 HTTPS 来源并经反向代理转发；不要用通配符或带路径的地址。

首次打开 `http://localhost:3000/setup/`，把 `.local/installation/setup-token.json` 中的一次性凭证填入页面。安装成功后该凭证失效。

## 页面与行为

| 路径 | 用途 |
| --- | --- |
| `/setup/` | 首次安装：检查目录、创建管理员、写站点与资源档位；已安装实例拒绝重复建号 |
| `/maintenance/` | 维护：登录、查看业务进程状态、启停/重启、配置修订与备份入口 |
| `/admin/` | 业务后台；由 `sedge serve` 提供，控制台只做反向代理 |

- 维护页复用核心管理员会话、MFA 与权限；正常登录不可用时，用 `sedge console-token --state-dir .local/installation --purpose recovery` 在本机签发短期恢复凭证。
- 控制台父进程不打开活动数据库；数据库由 `sedge serve` 子进程独占。停止控制台会先向子进程发 SIGTERM，等它释放数据库锁后再退出。
- 配置修改保留上一份修订；应用配置需要重启子进程并探测 `/health`，失败时显示恢复入口，不能把“文件已写入”当成“配置已生效”。
- 数据库损坏不会被识别为空实例；恢复走[数据库与备份](operations.md#数据库与备份)的隔离恢复流程。

## 与生产安装的区别

| 项目 | 源码控制台 | 容器部署 |
| --- | --- | --- |
| 入口 | `sedge console` | `docker compose up -d core` |
| 建号 | `/setup/` 页面 | `core setup --password-file=...` |
| 维护页 | `/maintenance/` | 无；用 `docker compose` 与 `core recover-account` |
| 配置来源 | `.local/installation` 状态目录 | `$SEDGE_ROOT/config` 只读挂载 |
| 业务进程 | 同版本 `sedge serve` 子进程 | 容器内 `sedge serve` |

生产部署、1Panel 编排和升级路径不在本文范围：见[Go 容器运行](go-container-deployment.md)与[安装与首次启动](browser-installation.md)。
