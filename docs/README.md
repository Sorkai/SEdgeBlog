# 文档导航

第一次使用从[项目说明](../README.md)开始；准备上线按[发布准备](release-readiness.md)执行。当前生产架构只有一条路线：`sedge-core` + 可选 `sedge-updater` 两个镜像加一份 Compose 编排，权威说明见[核心运行时合并设计](core-runtime-consolidation-design.md)。

## 站长与写作者

| 要做的事                             | 文档                                                                                                |
| ------------------------------------ | --------------------------------------------------------------------------------------------------- |
| 写文章、恢复草稿、定时发布           | [写作与维护](writing-operations.md)、[编辑格式支持](editor-support-matrix.md)                       |
| 管理图片与附件                       | [媒体管理](media-management.md)、[素材处理](asset-operations.md)、[存储位置](storage-operations.md) |
| 设置登录方式、恢复账号、协同投稿     | [进阶操作](advanced-operations.md)、[账号安全](security-operations.md)                              |
| 更换主题、沿用 Dream 配置            | [Dream 迁移](dream-migration.md)                                                                    |
| 检查并安装核心更新                   | [系统更新](core-runtime-consolidation-design.md#23-极简-cnb-在线更新器sedge-updater)               |
| 授权外部 AI 写作、发布与维护         | [AI 操作指南](ai-operations-guide.md)、[客户端连接](../integrations/ai/README.md)                   |
| 使用友链、相册、订阅和 AI            | [扩展功能](extensions-operations.md)                                                                |

## 部署与运维

| 要做的事                           | 文档                                                                           |
| ---------------------------------- | ------------------------------------------------------------------------------ |
| 准备服务器、检查上线条件           | [发布准备](release-readiness.md)、[上线验收账本](release-acceptance-ledger.md) |
| 用一条命令装好目录、首次建号       | [安装与首次启动](browser-installation.md)                                      |
| 在 1Panel 上部署两个镜像           | [Go 容器运行](go-container-deployment.md)                                       |
| 在服务器拉取镜像、按版本部署       | [容器镜像](container-images.md)                                                 |
| 选择内存档位、查看警告而非被拒绝   | [资源配置](go-resource-configuration.md)                                        |
| 配置发布目标、处理未知部署与撤回   | [静态发布与恢复](deployment.md)、[容量与媒体交付](multi-storage-publishing.md) |
| 发布后推送搜索引擎、配置推送凭据   | [静态发布与恢复 · 搜索推送](deployment.md#搜索推送)                            |
| 配置定时任务与独立私有备份         | [日常运维配置](operations-configuration.md)、[日常运维](operations.md)          |
| 查看 CI 流水线状态、排查失败阶段   | [查询 CNB 的 CI 状态](ci-cnb-status.md)                                        |
| 导入旧文章、核对媒体、安排切换     | [迁移步骤](migration.md)、[输入记录](input-validation.md)                      |

## 开发与协作

- [核心运行时合并设计](core-runtime-consolidation-design.md)：当前架构的唯一权威说明——两个镜像、执行器全部进 `core`、极简 CNB 更新边车、2/4/8/16 GiB 档位。
- [本轮实施证据](evidence/core-runtime-consolidation-2026-11-30.md)：改造范围、门禁结果与未覆盖边界。
- [上线前审计与部署就绪报告（2026-11-30）](evidence/pre-launch-audit-2026-11-30.md)：两镜像架构全栈审计、镜像瘦身与容器级压力/灾备实测结论及 1Panel 上线 Runbook。
- [全方面排查报告（2026-09-27）原文副本与逐条整改状态](evidence/audit-2026-09-27-report.md)、[整改记录](../changelog/2026-09-27-full-audit-remediation.md)：修复依据、已修复/部分修复/不成立/不处理的判定。
- [AI 操作接口与 skills 设计](ai-operations-design.md)（历史设计）、[调研依据](ai-operations-research.md)：当前操作方式见 [AI 操作指南](ai-operations-guide.md)，接口约定见[实施契约](ai-operations-implementation-contract.md)。
- [联系表单设计草案](contact-form-design.md)：`form` 内容类型与 `form_submissions` 的数据模型、接口、反滥用和保留期；未实现，只预留契约字段。
- [上线验收账本](release-acceptance-ledger.md)：每条上线门槛绑定候选版本、环境与可打开的证据；历史记录只当线索。
- [真实浏览器关键旅程](browser-e2e.md)：多页面草稿隔离、二次验证返回、发布状态、PWA 离线、中文输入法与懒加载失败的引擎验收与边界。
- [贡献与协作指南](../CONTRIBUTING.md)：目录归属、开发命令、验证矩阵与交付方式。
- [依赖审计清零（2026-10-29）](evidence/dependency-audit-2026-10-29.md)、[依赖告警对齐 Dependabot（2026-10-30）](evidence/dependency-audit-2026-10-30.md)：公告清单、取舍与门禁补强。
- 持续集成：日常 CI 在 CNB（[`.cnb.yml`](../.cnb.yml)），`main` 推送触发 4 条检查流水线与 2 条镜像发布（`sedge-core`、`sedge-updater`）。本地 `npm run verify` 是 `validate` 流水线的复现。镜像地址与标签语义见[容器镜像](container-images.md)。
- 静态分析与格式：`npm run lint` 使用根目录 flat config；`npm run check` 负责类型；`npm run check:themes` 检查主题模板的 XSS 面；`npm run check:format` 覆盖部署编排与 CI 配置。规则细节见[贡献与协作指南](../CONTRIBUTING.md)。
- [Go 容器运行](go-container-deployment.md)、[Go 资源配置](go-resource-configuration.md)：两个镜像的构建、首次建号、配置生成、运行与自检。
- [源码本机安装控制台](installation-console-design.md)：仅用于没有 Docker 的源码调试；容器安装不使用 `/setup/` 与 `/maintenance/`。
- [项目代理约定](../AGENTS.md)：授权、协作边界及不可破坏的规则。
- [变更记录](../CHANGELOG.md)：当前未发布修复、验证结果与后续整改。
- [界面设计规则](../DESIGN.md)、[主题开发](theme-development.md)、[主题 SDK](../packages/theme-sdk/README.md)：界面约定与模板导出契约。
- [AI 操作实施契约](ai-operations-implementation-contract.md)：当前接口、授权与运行时约束。
- [共享契约](api-contract.md)、[主题](theme-implementation-contract.md)、[写作与维护](writing-operations-contract.md)、[进阶能力](advanced-implementation-contract.md)、[多存储](multi-storage-implementation-contract.md)、[Dream 升级](dream-upgrade-contract.md)。
- [开源复用](open-source-reuse.md)、[第三方声明](../THIRD_PARTY_NOTICES.md)与[锁定依赖许可清单](dependency-licenses.json)。

## 设计依据与历史记录

以下文档保留当时的设计依据、数值或过程，不全部代表当前代码；冲突时以[核心运行时合并设计](core-runtime-consolidation-design.md)和当前代码为准。

- [五项进阶能力设计](advanced-capabilities-design.md)、[实施规格](advanced-capabilities-spec.md)、[调研](advanced-capabilities-research.md)：文中 `apps/server`、Sharp 与扫描接口属于已删除的 Node 兼容路径。
- [内容扩展设计](extensions-design.md)、[主题系统设计](theme-system-design.md)、[多存储设计](multi-storage-design.md)：功能已实施，历史拓扑与 `apps/server` 路径不再适用。
- [工具链与依赖升级方案](toolchain-upgrade-plan.md)：2026-11-23 的升级记录；文中六 Dockerfile、hono、sigstore/TUF 等基线已随架构合并变化。
- [旧站体验补齐方案](parity-upgrade-plan.md)：2026-11-23 已实施，保留逐批结果与验收口径。

## 交接与历史

[当前交接](codex-handoff.md)、[当前计划](../task_plan.md)、[当前发现](../findings.md)及[执行进度](../progress.md)用于继续工作。[验收证据](evidence/)保留各轮实际执行结果；[历史归档](archive/)保留当时的计划、假设和过程，其中 Node 兼容核心、多镜像执行器与 TUF 在线更新的设计**已不再适用**；[原始设计资料](../资料/README.md)按来源原样留存。设计提案和历史测试数字不代表当前运行或生产状态。
