# QuailHarness 文档

QuailHarness 面向需要在多个代码库中并行开发、审查变更和跟踪交付的开发者。可从 Windows 桌面端 `qhdesktop` 或浏览器入口 `qh-workbench` 使用同一套 React 工作台。桌面主窗关闭后宿主进程退出。`qhcode`、常驻调度、外部消息平台和跨设备接手仍在[开发路线](02-architecture/development-roadmap.md)中。

**试用工作台**　按[第三批试用指南](02-architecture/phase-3-usage.md)启动，在设置中添加提供商和对话模型，首个可用的对话模型会自动选中，无需预设环境变量。已有全局 Bot 派发与按编号跟进、删除预览、流式回复和 `WatchRun`。桌面端可在「项目 → ＋ → 连接 SSH 主机」中启用 SSH，浏览器入口需以 `-ssh` 启动。连接[已部署的 Linux Runner](../runner/ssh/README.md)时单独确认目录权限和模型授权。Windows → Linux 实机仍待验收，详见[桌面运行时计划](02-architecture/desktop-runtime-plan.md#e-evidence)。

**工程分层**　[桌面与浏览器共用的宿主](02-architecture/core-design.md#layers)通过 [工作区管理器](../app/workbench/README.md)绑定项目、仓库和执行目标。[App](../app/README.md) 托管会话、分叉、任务、权限、事件、预算、用量和重启恢复，可使用内存、定制存储或通过 Ent 维护 [6 张运行表](02-architecture/core-schema.md#current-storage)。[本地会话与多进程共享](02-architecture/local-sessions.md)说明 JSONL 正文、SQLite WAL 索引、读池和恢复规则。[Core](../core/README.md) 处理调用方传入的历史，支持单轮执行、分叉、检查点续跑及 [85% 自动压缩与摘要](03-runtime/context.md#compaction)。[独立调用 Core](02-architecture/core-api.md) 无需会话存储。

**本机执行**　[本地 Runner](../runner/local/README.md) 提供单工作区命令执行、后台作业与输出引用。设置 `StateDir` 后支持文件检查点、工作树管理与非 Git 副本。选择性撤销和重做、冲突的 AI 合并和只读 Git 查询见[文件检查点、回退与重做](05-workspace/checkpoints.md)。

<a id="从任务出发"></a>

## 阅读指南

| 阅读目标 | 建议顺序 |
| --- | --- |
| 安装或发布 Windows x64 版 | [构建 NSIS 安装包并测试卸载](../cmd/qhdesktop/README.md#构建-nsis-安装包) · [QuailEgg 变更记录和发布 PR](../README.md#验证和发布) |
| 试用第三批实现 | 从[第三批试用指南](02-architecture/phase-3-usage.md)启动桌面端 `qhdesktop`（或先用 `npm run build` 后 `go run ./cmd/qhdesktop -demo` 试跑），按「设置 → 提供商」添加密钥与默认模型；再查[全局 Bot、本机和 Linux SSH 工作台](02-architecture/phase-3-product-integration.md)末尾的已实现与未实现对照。设计目标与静态[离线交互稿](07-ui/phase-3-workbench.html)不代表功能已交付。 |
| 复核桌面运行时 A–F | [阶段验收表](02-architecture/desktop-runtime-plan.md#acceptance) · [基线实测与样本设计](02-architecture/desktop-runtime-plan.md#baseline) · [启动性能与读页对照](02-architecture/workbench-startup-comparison.md) · [联合验收清单](02-architecture/desktop-runtime-plan.md#f-checks) · [Windows 原生记录](02-architecture/desktop-runtime-plan.md#f-native) · [T08–T12 实机待验项](02-architecture/desktop-runtime-plan.md#f-live) |
| 继续第三批产品设计 | 从[全局 Bot、本机和 Linux SSH 工作台](02-architecture/phase-3-product-integration.md)开始，配套[离线交互稿](07-ui/phase-3-workbench.html)。先让桌面、CLI/TUI 和 Bot 共同使用真实工作区，第二批等试用后再设计。 |
| 使用 Core 和 App | [模型接入](02-architecture/core-models.md)、[内置提供商与 Magpie](02-architecture/app-providers.md)、[会话修订与来源授权](02-architecture/core-state.md)、[用量与预算](02-architecture/core-ledger.md)、[工具执行和 MCP](02-architecture/core-effects.md)都有 Go 用例。 |
| 开发工作台与宿主 | 先看[分层和包职责](02-architecture/core-design.md#packages)、[工作区接入](../app/workbench/README.md)、[全局 Bot](../app/bot/README.md)与[桌面 UI 验收记录](07-ui/ui-verification.md)。CLI 和跨端续订的设计见 [App 产品接口](02-architecture/app-api.md#chat)。 |
| 让模型执行本机命令 | 按[本地 Runner 的宿主接入示例](../runner/local/README.md)装配 `app.WithRunner(r)`，核对模式、期限、输出引用和平台限制；[App 概述](../app/README.md)只列接入要点。 |
| 撤销 Agent 的文件改动 | 从[文件检查点、回退与重做](05-workspace/checkpoints.md)了解开关、快照范围、冲突处理与未支持边界，再按[App 接入示例](../app/README.md#文件检查点撤销与重做)调用 `e.ChangeSets`、`e.Rollback`、`e.Redo`。 |
| 调用或实现 Core | 从 [Core 单轮示例](../core/README.md) 和 [App 托管运行 API](02-architecture/app-runtime.md) 开始，再查[工具参数样例](02-architecture/core-tools.md)与[逐表数据字典](02-architecture/core-schema.md)。 |
| 自定义子 Agent | [默认助手与自定义角色](02-architecture/app-runtime.md#subagents)分别展示模型、提示词和工具配置，以及未设置时的继承行为。 |
| 在一次对话中委派子 Agent | 从 [按需委派和指定任务](02-architecture/app-runtime.md#delegation) 开始，再看[主模型的工具调用和回传](02-architecture/core-tools.md#tool-45)。 |
| 配置会话与角色 | 用 [App 会话策略](02-architecture/app-api.md#工作台会话策略)接入模型目录和权限，通过 [ChangeSession](02-architecture/app-api.md#桌面会话操作)修改会话。首条消息成功受理后可调用 [AutoTitle](02-architecture/app-runtime.md#会话自动标题)。 |
| 给 Agent 配置工具 | 独立 Agent 选 `core/toolset`，托管会话选 `app/toolset`。按[工具预设](02-architecture/core-toolsets.md#presets)选择、[加减工具](02-architecture/core-toolsets.md#compose)或绑定[子角色](02-architecture/core-toolsets.md#host)。 |
| 用 Go 组装提示词 | 从 [Core 调用示例](02-architecture/core-prompt.md#prompt-api) 开始，按需查看[公开类型与签名](02-architecture/core-prompt.md#prompt-contract)和[离线验收用例](02-architecture/core-prompt.md#prompt-tests)。 |
| 了解产品如何使用 | [开发者的工作流程](01-product/product.md)介绍会话、工作树和交付的关系。[设计决策](09-decisions/decisions.md)说明方案取舍。 |
| 开发执行引擎 | 从[系统架构](02-architecture/architecture.md)和[模块分工](02-architecture/core-design.md)开始。首个里程碑是保证请求重发、进程重启后仍能查到同一次运行（Run）。随后查阅[模型网关](03-runtime/model-gateway.md)与[执行循环](03-runtime/runtime.md#loop)，用[读取文件的示例](03-runtime/runtime.md#read-example)核对行为。 |
| 复核需求和验收依据 | 对照[四项已确认的决定](09-decisions/decisions.md#confirmed)和[联合验收用例](09-decisions/acceptance.md#four)。若引用来自旧版文档，可按文件名或章节号查阅[章节对照表](09-decisions/migration.md)。 |

<a id="专题地图"></a>

## 按主题查阅

| 方向 | 规范与入口 |
| --- | --- |
| 01 产品 | [产品总纲与对象](01-product/product.md) · [开发者交互、IDE 和 CLI](01-product/user-experience.md) · [语音与截图](01-product/voice.md) |
| 02 架构 | [架构与协议边界](02-architecture/architecture.md) · [分层与事务](02-architecture/core-design.md) · [Core API](02-architecture/core-api.md) · [App API](02-architecture/app-api.md) · [Prompt API](02-architecture/core-prompt.md) · [预设工具集](02-architecture/core-toolsets.md) · [工具样例](02-architecture/core-tools.md) · [数据字典](02-architecture/core-schema.md) · [本地 Runner](../runner/local/README.md) · [开发路线](02-architecture/development-roadmap.md) · [第三批试用指南](02-architecture/phase-3-usage.md) |
| 03 执行 | [运行时与循环](03-runtime/runtime.md) · [模型网关](03-runtime/model-gateway.md) · [上下文、缓存与压缩](03-runtime/context.md) · [压缩实现与改进边界](03-runtime/compaction.md) · [审批评审](03-runtime/approval-review.md) |
| 03 工具 | [117 项能力与加载规则](03-runtime/tools.md) · [执行与重试](03-runtime/tool-runtime.md) · [扩展与信任](03-runtime/extensions.md) · [浏览器双模式](02-architecture/architecture.md#browser-modes) · [Widget](02-architecture/architecture.md#widgets) |
| 04 会话 | [会话与分叉](04-agents/session.md) · [参考范围](04-agents/session.md#sources) · [记忆与共享](04-agents/session.md#history) · [派发与回传](04-agents/session.md#dispatch) |
| 04 Agent | [委派与编排](04-agents/agents.md) · [外部 Agent 与终端](04-agents/external-agents.md) · [消息平台接入协议](04-agents/bot-protocol.md) |
| 05 工作环境 | [权限与审批](05-workspace/permissions.md) · [Worktree 与环境](05-workspace/worktrees.md) · [文件检查点、回退与重做](05-workspace/checkpoints.md) · [远程与接手](05-workspace/remote.md) |
| 05 交付 | [本地 Code Review](05-workspace/code-review.md) · [PR、CI 与发布](05-workspace/pr-delivery.md) |
| 06 诊断 | [调试、追踪与评测](06-observability/diagnostics.md) · [用量、预算与对账](06-observability/usage-budget.md) |
| 07 界面 | [UI 设计规范](07-ui/ui-design.md) · [会话管理与主子 Agent 对话实施计划](07-ui/workbench-session-agent-plan.md) · [组件包与验收清单](../packages/ui/README.md) · [验证记录与复现](07-ui/ui-verification.md) |
| 08 调研 | [Alma 架构](08-research/alma-architecture.md) · [Herdr 终端](08-research/herdr-research.md) · [Skill 与 MCP](08-research/skills-mcp-research.md) · [提示词组装](08-research/prompt-assembly.md) · [本机双语对照页](08-research/prompt-atlas.html) |
| 09 决策 | [争议与裁决](09-decisions/decisions.md) · [端到端验收](09-decisions/acceptance.md) · [迁移清单与原稿](09-decisions/migration.md) |

## 已确认的行为

| 场景 | 处理规则 |
| --- | --- |
| 会话分叉 | [新会话完整继承所选节点的历史和当时的压缩状态。](04-agents/session.md#fork) |
| Agent 并发超限 | [系统拒绝超出可用并发数的新增实例，逐项说明原因，不自动排队。](04-agents/agents.md#limits) |
| 普通会话的保留期限 | [原始消息保留至用户主动删除。压缩只影响模型接收的上下文。](04-agents/session.md#history) |
| 工具调用失败 | [App 确认重试安全、授权有效且预算充足后，由 AI 决定是否重试。](03-runtime/tool-runtime.md#retry) |
| 自动审批 | [受限调度与普通本地读取由程序校验。其余操作交独立 Reviewer，允许、请用户确认或拒绝。](03-runtime/approval-review.md) |

<a id="如何理解文中的要求"></a>

## 需求、设计与验证状态

**明确需求**　产品只面向开发者，所有用户使用统一的功能入口。产品由 Core、App、CLI 和 Desktop 组成，支持多 Agent、多模型、多项目、全局 Bot、四种访问模式及远程连接。Git Worktree 是必备能力。产品范围还包括多服务语音输入、PR 审批和代码评审。立项阶段不按功能数量裁减范围。

**设计约束**　专题中的“已确认”表示当前采用的方案。“必须”和“不变量”表示该方案始终需要满足的条件。历史方案与现行规范不一致时，优先遵循用户明确的需求及上述四项决定，再查阅决策记录和对应专题。其余方案仍可评审，实际能力受平台和授权范围限制。

**验证状态**　命令、接口、截图、模型绑定、默认值、优先级、兼容性和演示数据属于设计输入。验收用例描述预期结果。只有附带验证环境、步骤和覆盖范围的记录，才能作为已经实现或已接入供应商的依据。

## 历次讨论对照

下表沿用立项讨论版 V2（2026-12-22，UTC−8）的编号。后续增补已归入相应专题。

| 原讨论议题 | 对应专题 |
| --- | --- |
| 首轮三产品架构、调度、策略与远程故障 | 核心架构 §1–14，Agent、权限、远程专题 |
| 辅助功能讨论 §1–4、§5–9、§10–16 | 语音、开发者体验、产品总纲、Worktree。原界面分级提案已撤回 |
| Worktree 专场的主导航、脏目录、紧急修复、语音争议 | Worktree、产品总纲、辩论与验收 |
| V2 §1–2、§29–32 | 产品总纲、核心架构补充、辩论与验收 |
| V2 §3–10 | 本地 Code Review、PR 与交付、权限与审批 |
| V2 §11–15、§27 | Worktree、PR 与交付、跨仓联合验收 |
| V2 §16–19、§24、§28 | 开发者体验、语音、产品总纲与远程接管 |
| V2 §20–23、§25–26 | 上下文、诊断、扩展、费用、Agent 与全局 Bot |
| 运行时与编排协议（10 开发 + 3 首席两轮） | Runtime、上下文装配、工具运行时、辩论记录 §5.1 |

各专题末尾的官方资料用于查看原有机制。自研提案、建议数值与故障推演不能当作第三方服务保证。文档按议题合并重复论点，保留少数意见和改判依据。
