# 第三方组件与来源

项目通过 npm 依赖复用 Astro、Vue、CodeMirror、Milkdown、unified/remark/rehype、KaTeX、Shiki、Pagefind、COS SDK 与 Wrangler 等组件；Go 核心复用 SQLite 驱动、libvips 绑定、各家对象存储 SDK 与 MCP/Fosite 等模块。依赖树及准确版本由 `package-lock.json`、`apps/core-go/go.mod` 和 `go.sum` 固定，各组件声明的许可证记录在[依赖清单](docs/dependency-licenses.json)与[Go 依赖清单](docs/go-dependency-licenses.json)。各包随附的 LICENSE、NOTICE、版权与字体／语法授权仍然适用；发布源代码、容器或重新分发其文件时应保留这些文件。

## 前端与构建工具

`apps/admin` 使用 Vue 3、CodeMirror 6、`@milkdown/kit 7.23.1`、`@simplewebauthn/browser 14.0.0`、`hash-wasm 4.13.0`、`qrcode 1.5.4` 与 KaTeX `0.19.1`，分别处理界面、源码/可视化编辑、通行密钥、摘要校验、分享二维码与公式渲染。`apps/site` 使用 Astro `7.4.13`、Pagefind `1.6.0` 与同版 KaTeX 生成静态站点、搜索索引和公式样式。共享渲染使用 `unified 11.0.5`、remark/rehype 系列、`rehype-sanitize 6.0.0` 与 `shiki 4.6.0`，在构建期完成 Markdown/HTML 解析、净化与代码高亮。

主题工具由 `packages/theme-tools` 提供：`fflate 0.8.3`（ZIP）、`parse5-sax-parser 8.0.1`（HTML token 检查）与 `semver 7.8.6`（版本范围）。发布器 `packages/publisher` 使用 `cos-nodejs-sdk-v5 3.0.0`（ISC）与 `wrangler 4.169.1`（Apache-2.0）完成 COS 上传和 Cloudflare Pages Direct Upload；两者只在构建/发布环境使用，不进入核心运行时。

Astro、Pagefind、KaTeX、Shiki 等构建依赖继续由宿主/SDK 提供，不复制到内置主题源码包中。各包许可原文随 npm 包分发，准确版本与声明以 `package-lock.json` 及依赖包为准。

## Go 核心与更新边车

Go 依赖包括 `mattn/go-sqlite3`、`go-webauthn/webauthn`、`davidbyttow/govips/v2`、Aliyun OSS Go SDK v2、腾讯云 COS Go SDK、AWS SDK Go v2（S3）、MCP Go SDK、Fosite 与 Go 扩展库。完整模块清单及各许可文件摘要见 [Go 依赖清单](docs/go-dependency-licenses.json)，原始 LICENSE、NOTICE、PATENTS、版权声明与 Go 标准库许可合并在 [Go 第三方许可文本](docs/go-third-party-notices.txt)。嵌套目录中的独立授权及 AWS NOTICE 一并保留；不以模块根目录的一份许可证覆盖所有内嵌代码。

`Dockerfile.core` 与 `Dockerfile.updater` 两个镜像把 Go 模块许可文本和清单放在 `/usr/share/licenses/sedge/`。libvips、ffmpeg 与其他 Debian 系统组件继续保留发行包在 `/usr/share/doc/` 等位置随附的许可及版权说明。核心镜像不再包含 ClamAV、Node 兼容核心、一次性执行器或 `sharp`；附件病毒扫描能力已按单站长博客的威胁模型删除。

## 主题与参考来源

Dream `1.22.7` 是界面和功能设计的参考，本项目没有复制其主题模板、整包脚本或壁纸。原始设计材料保存在 `资料/`，引用和上游版本证据见 [开源复用说明](docs/open-source-reuse.md)。博客文章、图片与用户资料的许可由各自作者决定，不随软件依赖许可证变化。

Paper 与 Column 的模板和样式由本项目编写，各自主题包声明 MIT 并附有[Paper 许可](themes/paper/LICENSE)和[Column 许可](themes/column/LICENSE)。Dream 主题同样由本项目编写并附有 [Dream 许可](themes/dream/LICENSE)。这些声明只适用于对应主题包，不把整套核心、SDK、博客文章或图片改为 MIT。

维护者用 `python3 tools/generate-go-notices.py` 重新生成 Go 清单，`--check` 核对产物与所选版本及本地原文一致。工具只读取本地缓存，不联网、不改 Go 模块文件；需事先用锁定的 Go 工具链准备完整模块缓存（`cd apps/core-go && go mod download all`），缺源码或许可时停止。生成清单只记录模块路径、版本和模块内文件路径，不写入本机缓存目录。

本文件记录组件来源及已存在的主题包许可，不改变仓库整体许可。仓库目前为私有仓库；公开发布及其余自有代码许可仍由项目所有者决定。
