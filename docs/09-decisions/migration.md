# 整合前后的章节对照

[文档目录](../README.md) · [已确认的规则](decisions.md#confirmed) · [联合验收](acceptance.md)

下表按原文件和章节顺序列出了 `docs/` 下原有的 33 篇 Markdown 文档及其 278 个二级章节。可使用旧文件名、标题或 V2 章节号查找对应位置。原「关联文档」中的链接已移至篇首导航和正文。历史稿用于追溯讨论，已调整的设计以[决策记录](decisions.md#confirmed)为准。

- [整合前的原稿压缩包](original-markdown.zip)按原路径保存 33 篇 Markdown 和组件包 README，共 34 个原始文件。解压到空目录即可逐字比对。包内 `SHA256SUMS.txt` 另列离线对照页的原始校验值。
- 原 `docs/prompt-atlas.html` 整体移到[研究目录](../08-research/prompt-atlas.html)，未重复打包。需要恢复原目录时，把该文件复制到解压目录的 `docs/` 下。第三方材料仅供本机研究。
- [组件包说明](../../packages/ui/README.md)的两个章节仍在原文件中。整合时仅更新了设计规范链接，本次修订补充了安装和启动步骤的说明。原有能力与验收编号保持不变，新增的 A-17 用于检查并发超限。

## 按原文件查找

| 原文件 | 原二级标题 | 新位置 |
| --- | --- | --- |
| `README.md` | 专题地图 | [README · 按主题查阅](../README.md#按主题查阅) |
| `README.md` | 如何理解文中的要求 | [README · 需求、设计与验证状态](../README.md#需求设计与验证状态) |
| `README.md` | 历次讨论对照 | [README · 历次讨论对照](../README.md#历次讨论对照) |
| `agent-loop.md` | 1. 一次输入创建哪些对象 | [runtime · 2. 执行对象与生命周期](../03-runtime/runtime.md#2-执行对象与生命周期) |
| `agent-loop.md` | 2. 正常路径 | [runtime · 2.1 一轮执行的提交顺序](../03-runtime/runtime.md#loop) |
| `agent-loop.md` | 3. 等待、并发与用户插话 | [runtime · 2.2 等待、并发与用户插话](../03-runtime/runtime.md#waiting) |
| `agent-loop.md` | 4. 一次可重现的运行 | [runtime · 2.3 读取依赖清单的可重现示例](../03-runtime/runtime.md#read-example) |
| `agent-loop.md` | 5. 恢复和停止 | [runtime · 5. 恢复与重放](../03-runtime/runtime.md#recovery) |
| `agent-loop.md` | 6. 完成判定与验证 | [runtime · 7. 完成判定](../03-runtime/runtime.md#7-完成判定) · [runtime · 11. 验收](../03-runtime/runtime.md#rt-tests) |
| `agents.md` | 0. 阅读约定 | [agents · 0. 阅读约定](../04-agents/agents.md#0-阅读约定) |
| `agents.md` | 1. 不变量 | [agents · 1. 不变量](../04-agents/agents.md#1-不变量) |
| `agents.md` | 2. 委派协议（Delegation Envelope v1）〔提案〕 | [agents · 2. 委派协议（Delegation Envelope v1）〔提案〕](../04-agents/agents.md) |
| `agents.md` | 3. Agent 间通信 | [agents · 3. Agent 间通信](../04-agents/agents.md#3-agent-间通信) |
| `agents.md` | 4. 编排 | [agents · 4. 编排](../04-agents/agents.md#4-编排) · [tool-runtime · 4. 幂等、重试、超时、取消](../03-runtime/tool-runtime.md#retry) |
| `agents.md` | 5. 预算 | [agents · 5. 预算](../04-agents/agents.md#5-预算) · [usage-budget · 1. 父子任务的预算与预留](../06-observability/usage-budget.md#budget) |
| `agents.md` | 6. 辩论 | [agents · 6. 辩论](../04-agents/agents.md#6-辩论) |
| `agents.md` | 7. 按产物依赖编排 | [agents · 7. 按产物依赖编排](../04-agents/agents.md#7-按产物依赖编排) |
| `agents.md` | 8. 任务纠偏与交接 | [agents · 8. 任务纠偏与交接](../04-agents/agents.md#8-任务纠偏与交接) |
| `agents.md` | 9. 专家咨询（consult） | [agents · 9. 专家咨询（consult）](../04-agents/agents.md) |
| `agents.md` | 10. 全局 Bot 与跨项目检索权限 | [agents · 10. 全局 Bot 与跨项目检索权限](../04-agents/agents.md#10-全局-bot-与跨项目检索权限) |
| `agents.md` | 11. 多模型路由 | [agents · 11. 多模型路由](../04-agents/agents.md#11-多模型路由) |
| `agents.md` | 12. 开发者操作手册（端到端） | [agents · 12. 开发者操作手册（端到端）](../04-agents/agents.md) |
| `agents.md` | 13. 验收用例 | [agents · 13. 验收用例](../04-agents/agents.md#13-验收用例) |
| `agents.md` | 14. 权衡 | [agents · 14. 权衡](../04-agents/agents.md#14-权衡) |
| `agents.md` | 15. 待实测清单 | [agents · 15. 待实测清单](../04-agents/agents.md#15-待实测清单) |
| `agents.md` | 16. 参考链接 | [agents · 16. 参考链接](../04-agents/agents.md#16-参考链接) |
| `alma-architecture.md` | 1. 先确认桌面端到底用了什么 | [alma-architecture · 1. 桌面端的技术选型与证据](../08-research/alma-architecture.md#1-桌面端的技术选型与证据) |
| `alma-architecture.md` | 2. 一条请求穿过哪些进程 | [alma-architecture · 2. 一条请求穿过哪些进程](../08-research/alma-architecture.md#2-一条请求穿过哪些进程) |
| `alma-architecture.md` | 3. 哪些技术适合我们 | [alma-architecture · 3. 哪些技术适合我们](../08-research/alma-architecture.md#3-哪些技术适合我们) |
| `alma-architecture.md` | 4. QuailHarness 优先优化的六处 | [alma-architecture · 4. QuailHarness 优先优化的六处](../08-research/alma-architecture.md#4-quailharness-优先优化的六处) |
| `alma-architecture.md` | 5. Magpie 兼容的具体做法 | [alma-architecture · 5. Magpie 兼容的具体做法](../08-research/alma-architecture.md#5-magpie-兼容的具体做法) |
| `alma-architecture.md` | 6. 落地顺序和决策条件 | [alma-architecture · 6. 落地顺序和决策条件](../08-research/alma-architecture.md#6-落地顺序和决策条件) |
| `architecture.md` | 1. 用户能做什么 | [architecture · 1. 跨设备执行任务](../02-architecture/architecture.md#1-跨设备执行任务) |
| `architecture.md` | 2. 产品边界与部署 | [architecture · 2. 产品边界与部署](../02-architecture/architecture.md#2-产品边界与部署) |
| `architecture.md` | 3. 领域模型与归属 | [architecture · 3. 领域模型与归属](../02-architecture/architecture.md#3-领域模型与归属) |
| `architecture.md` | 4. 多项目与中央 Bot | [architecture · 4. 多项目与中央 Bot](../02-architecture/architecture.md#4-多项目与中央-bot) |
| `architecture.md` | 5. Agent、模型与调度 | [architecture · 5. Agent、模型与调度](../02-architecture/architecture.md) |
| `architecture.md` | 6. 权限和审批 | [architecture · 6. 权限和审批](../02-architecture/architecture.md#6-权限和审批) · [访问模式、自动审批与撤权](../05-workspace/permissions.md) |
| `architecture.md` | 7. 工作区并发与恢复 | [architecture · 7. 工作区并发与恢复](../02-architecture/architecture.md#7-工作区并发与恢复) · [Worktree 与并行开发现场](../05-workspace/worktrees.md) |
| `architecture.md` | 8. 上下文、记忆与扩展 | [architecture · 8. 上下文、记忆与扩展](../02-architecture/architecture.md) · [扩展系统与信任边界](../03-runtime/extensions.md) · [QuailHarness 工具清单与加载规则](../03-runtime/tools.md) |
| `architecture.md` | 9. 远程连接与故障语义 | [architecture · 9. 远程连接与故障语义](../02-architecture/architecture.md#9-远程连接与故障语义) |
| `architecture.md` | 10. 运行时、协议与存储 | [architecture · 10. 运行时、协议与存储](../02-architecture/architecture.md) · [core-design · Harness Protocol](../02-architecture/core-design.md#protocol) · [core-design · 5. 事务、事件与保留](../02-architecture/core-design.md#storage) · [Agent 执行循环与可恢复状态机](../03-runtime/runtime.md) |
| `architecture.md` | 11. CLI 和 Desktop | [architecture · 11. CLI 和 Desktop](../02-architecture/architecture.md#11-cli-和-desktop) |
| `architecture.md` | 12. 工程组织建议 | [architecture · 12. 工程组织建议](../02-architecture/architecture.md#12-工程组织建议) · [core-design · 2. 包与决策归属](../02-architecture/core-design.md#packages) · [core-design · 7. Go 库、取消和契约验证](../02-architecture/core-design.md#go-runtime) |
| `architecture.md` | 13. 一条完整用户旅程 | [architecture · 13. 一条完整用户旅程](../02-architecture/architecture.md#13-一条完整用户旅程) |
| `architecture.md` | 14. 验证重点与开放问题 | [architecture · 14. 验证重点与开放问题](../02-architecture/architecture.md#14-验证重点与开放问题) |
| `bot-protocol.md` | 1. 用户在 QQ 上能做什么 | [bot-protocol · 1. 用户在 QQ 上能做什么](../04-agents/bot-protocol.md#1-用户在-qq-上能做什么) |
| `bot-protocol.md` | 2. 协议边界与部署 | [bot-protocol · 2. 协议边界与部署](../04-agents/bot-protocol.md#2-协议边界与部署) |
| `bot-protocol.md` | 3. 身份、会话和出站范围 | [bot-protocol · 3. 身份、会话和出站范围](../04-agents/bot-protocol.md) |
| `bot-protocol.md` | 4. 线上的消息格式 | [bot-protocol · 4. 消息传输格式](../04-agents/bot-protocol.md#4-消息传输格式) |
| `bot-protocol.md` | 5. 投递、重启和控制 | [bot-protocol · 5. 投递、重启和控制](../04-agents/bot-protocol.md) |
| `bot-protocol.md` | 6. QQ 首接与平台扩展 | [bot-protocol · 6. QQ 首接与平台扩展](../04-agents/bot-protocol.md#6-qq-首接与平台扩展) |
| `bot-protocol.md` | 7. 〔待实测〕验收场景 | [bot-protocol · 7. 〔待实测〕验收场景](../04-agents/bot-protocol.md) |
| `bot-protocol.md` | 关联文档 | [bot-protocol · 关联文档](../04-agents/bot-protocol.md#关联文档) |
| `code-review.md` | 1. 三位首席的争议与决定边界 | [code-review · 1. 本地验收与远端评审的职责划分](../05-workspace/code-review.md#1-本地验收与远端评审的职责划分) |
| `code-review.md` | 2. 从任意开发现场发起评审 | [code-review · 2. 从任意开发现场发起评审](../05-workspace/code-review.md#2-从任意开发现场发起评审) |
| `code-review.md` | 3. Change Set 与不可变 Revision | [code-review · 3. Change Set 与不可变 Revision](../05-workspace/code-review.md#3-change-set-与不可变-revision) |
| `code-review.md` | 4. 评审面板、行锚点与建议补丁 | [code-review · 4. 评审面板、行锚点与建议补丁](../05-workspace/code-review.md) |
| `code-review.md` | 5. Reviewer 分工、独立审查与裁决 | [code-review · 5. Reviewer 分工、独立审查与裁决](../05-workspace/code-review.md) |
| `code-review.md` | 6. Finding、讨论与风险处置 | [code-review · 6. Finding、讨论与风险处置](../05-workspace/code-review.md) |
| `code-review.md` | 7. 自动整改、增量复审与证据复用 | [code-review · 7. 自动整改、增量复审与证据复用](../05-workspace/code-review.md) |
| `code-review.md` | 8. 规则、降噪与反馈学习 | [code-review · 8. 规则、降噪与反馈学习](../05-workspace/code-review.md) |
| `code-review.md` | 9. 双仓案例与失败验收 | [code-review · 9. 双仓案例与失败验收](../05-workspace/code-review.md#9-双仓案例与失败验收) · [acceptance · 3. Goal #208 的双仓交付](acceptance.md#goal-208) |
| `code-review.md` | 10. 讨论来源与官方资料 | [code-review · 10. 讨论来源与官方资料](../05-workspace/code-review.md#10-讨论来源与官方资料) |
| `context.md` | 1. 分层布局 | [context · 1. 分层布局](../03-runtime/context.md#1-分层布局) |
| `context.md` | 2. 缓存桶与分层哈希 | [context · 2. 缓存桶与分层哈希](../03-runtime/context.md#2-缓存桶与分层哈希) |
| `context.md` | 3. 前缀冻结与换代 | [context · 3. 前缀冻结与换代](../03-runtime/context.md#3-前缀冻结与换代) |
| `context.md` | 4. 压缩判据 | [context · 4. 压缩判据](../03-runtime/context.md#4-压缩判据) |
| `context.md` | 5. 工具输出与按需检索 | [context · 5. 工具输出与按需检索](../03-runtime/context.md#5-工具输出与按需检索) |
| `context.md` | 6. 供应商能力与降级 | [context · 6. 供应商能力与降级](../03-runtime/context.md#6-供应商能力与降级) |
| `context.md` | 7. 用量归一与成本 | [usage-budget · 2. 用量归一与成本](../06-observability/usage-budget.md#usage) |
| `context.md` | 8. 反例 | [context · 8. 反例](../03-runtime/context.md#8-反例) |
| `context.md` | 9. 验收 | [context · 9. 验收](../03-runtime/context.md#9-验收) |
| `context.md` | 10. 待实测 | [context · 10. 待实测](../03-runtime/context.md#10-待实测) |
| `context.md` | 参考 | [context · 参考](../03-runtime/context.md#参考) |
| `context-isolation.md` | 1. 新会话的参考范围 | [session · 3. 参考范围与来源隔离](../04-agents/session.md#sources) |
| `context-isolation.md` | 2. 争议与裁决 | [decisions · 从零探索与项目连续的争议](decisions.md#isolation) |
| `context-isolation.md` | 3. 先筛来源，再组装上下文 | [session · 3. 参考范围与来源隔离](../04-agents/session.md#sources) |
| `context-isolation.md` | 4. 中途改变主意 | [session · 3. 参考范围与来源隔离](../04-agents/session.md#sources) |
| `context-isolation.md` | 5. 〔待实测〕对照验证 | [session · 6. 连续场景与失败验收（待实测）](../04-agents/session.md#checks) |
| `context-isolation.md` | 关联文档 | [会话、上下文隔离与记忆](../04-agents/session.md) |
| `core-design.md` | 1. 进程与依赖 | [core-design · 1. 分层与依赖](../02-architecture/core-design.md#layers) |
| `core-design.md` | 2. 包与决策归属 | [core-design · 2. 包与决策归属](../02-architecture/core-design.md#2-包与决策归属) |
| `core-design.md` | 3. 调用契约 | [core-design · 3. 调用契约](../02-architecture/core-design.md#3-调用契约) |
| `core-design.md` | 4. 工具执行路由 | [core-design · 4. 工具执行路由](../02-architecture/core-design.md#4-工具执行路由) |
| `core-design.md` | 5. 事务、事件与保留 | [core-design · 5. 事务、事件与保留](../02-architecture/core-design.md) |
| `core-design.md` | 6. 首批工程验收 | [core-design · 6. 首批工程验收](../02-architecture/core-design.md#6-首批工程验收) |
| `decisions.md` | 1. 三轮讨论分别解决了什么 | [decisions · 1. 三轮讨论分别解决了什么](decisions.md#1-三轮讨论分别解决了什么) |
| `decisions.md` | 2. 首轮的分歧与选择 | [decisions · 2. 首轮的分歧与选择](decisions.md#2-首轮的分歧与选择) |
| `decisions.md` | 3. 工作流专场的十项提案与反驳 | [decisions · 3. 工作流专场的十项提案与反驳](decisions.md#3-工作流专场的十项提案与反驳) |
| `decisions.md` | 4. PR 专场，三个立场为什么发生变化 | [decisions · 4. PR 专场，三个立场为什么发生变化](decisions.md) |
| `decisions.md` | 5. 两条贯通验收题 | [acceptance · 2. 两条贯通验收题](acceptance.md#journeys) |
| `decisions.md` | 5.1 第四轮：运行时与编排协议的分歧 | [decisions · 5.1 第四轮：运行时与编排协议的分歧](decisions.md) |
| `decisions.md` | 6. 下一轮只需继续讨论的开放题 | [decisions · 6. 下一轮只需继续讨论的开放题](decisions.md#6-下一轮只需继续讨论的开放题) |
| `delegation-context.md` | 1. 不读历史也能派发 | [session · 5. 全局 Bot 派发与结果回传](../04-agents/session.md#dispatch) |
| `delegation-context.md` | 2. 创建与执行 | [session · 5. 全局 Bot 派发与结果回传](../04-agents/session.md#dispatch) |
| `delegation-context.md` | 3. 返回什么 | [session · 5. 全局 Bot 派发与结果回传](../04-agents/session.md#dispatch) |
| `delegation-context.md` | 4. 〔待实测〕失败与恢复 | [session · 6. 连续场景与失败验收（待实测）](../04-agents/session.md#checks) |
| `delegation-context.md` | 关联文档 | [会话、上下文隔离与记忆](../04-agents/session.md) |
| `development-roadmap.md` | 1. 七个阶段 | [development-roadmap · 1. 七个阶段](../02-architecture/development-roadmap.md#1-七个阶段) |
| `development-roadmap.md` | 2. 开工顺序 | [development-roadmap · 2. 开工顺序](../02-architecture/development-roadmap.md#2-开工顺序) |
| `development-roadmap.md` | 3. 第一批工具与能力开关 | [development-roadmap · 3. 第一批工具与能力开关](../02-architecture/development-roadmap.md#3-第一批工具与能力开关) |
| `development-roadmap.md` | 4. 首个 Coding Agent 里程碑 | [development-roadmap · 4. 首个 Coding Agent 里程碑](../02-architecture/development-roadmap.md#4-首个-coding-agent-里程碑) |
| `development-roadmap.md` | 5. 持续回归 | [development-roadmap · 5. 持续回归](../02-architecture/development-roadmap.md#5-持续回归) |
| `diagnostics.md` | 0. 阅读约定 | [diagnostics · 0. 阅读约定](../06-observability/diagnostics.md#0-阅读约定) |
| `diagnostics.md` | 20. 上下文与记忆冲突 | [context · 7. 来源冲突、裁剪与证据](../03-runtime/context.md#conflicts) · [session · 4. 聊天保留、共享和长期记忆](../04-agents/session.md#history) |
| `diagnostics.md` | 21. Agent Debugger | [diagnostics · 1. Agent Debugger](../06-observability/diagnostics.md#debug) |
| `diagnostics.md` | 22. 评测与配置版本 | [diagnostics · 2. 评测与配置版本](../06-observability/diagnostics.md#eval) |
| `diagnostics.md` | 25. 插件 / MCP / Skills / Hooks | [扩展系统与信任边界](../03-runtime/extensions.md) |
| `diagnostics.md` | 26. 费用数据流与失败验收 | [用量、预算与费用对账](../06-observability/usage-budget.md) |
| `diagnostics.md` | 27. 交叉验收矩阵 | [acceptance · 4. 诊断与评测的交叉验收矩阵](acceptance.md#cross) |
| `diagnostics.md` | 28. 权衡 | [diagnostics · 3. 权衡与待验证项](../06-observability/diagnostics.md#3-权衡与待验证项) · [session · 4. 聊天保留、共享和长期记忆](../04-agents/session.md#history) · [context · 10. 待实测](../03-runtime/context.md#10-待实测) · [extensions · 7. 验收用例](../03-runtime/extensions.md#7-验收用例) · [usage-budget · 8. 验收用例](../06-observability/usage-budget.md#8-验收用例) |
| `diagnostics.md` | 29. 待实测清单 | [diagnostics · 3. 权衡与待验证项](../06-observability/diagnostics.md#3-权衡与待验证项) · [context · 10. 待实测](../03-runtime/context.md#10-待实测) · [extensions · 7. 验收用例](../03-runtime/extensions.md#7-验收用例) · [usage-budget · 8. 验收用例](../06-observability/usage-budget.md#8-验收用例) |
| `diagnostics.md` | 30. 参考链接 | [diagnostics · 4. 参考链接](../06-observability/diagnostics.md#4-参考链接) · [extensions · 参考资料](../03-runtime/extensions.md#参考资料) · [usage-budget · 参考资料](../06-observability/usage-budget.md#参考资料) |
| `external-agents.md` | 1. 用户如何使用 | [external-agents · 1. 用户如何使用](../04-agents/external-agents.md#1-用户如何使用) |
| `external-agents.md` | 2. 根据可验证能力开放操作 | [external-agents · 2. 根据可验证能力开放操作](../04-agents/external-agents.md#2-根据可验证能力开放操作) |
| `external-agents.md` | 3. Core、Runner 和客户端的职责 | [external-agents · 3. 各层的终端职责](../04-agents/external-agents.md#terminal-layers) |
| `external-agents.md` | 4. 状态、消息与验收 | [external-agents · 4. 状态、消息与验收](../04-agents/external-agents.md) |
| `external-agents.md` | 5. 接手与恢复 | [external-agents · 5. 接手与恢复](../04-agents/external-agents.md#5-接手与恢复) |
| `external-agents.md` | 6. 〔待实测〕验收用例 | [external-agents · 6. 〔待实测〕验收用例](../04-agents/external-agents.md) |
| `external-agents.md` | 关联文档 | [external-agents · 关联文档](../04-agents/external-agents.md#关联文档) |
| `herdr-research.md` | 1. 跟着一次排查走 | [herdr-research · 1. 关闭客户端后，终端如何继续运行](../08-research/herdr-research.md#1-关闭客户端后终端如何继续运行) |
| `herdr-research.md` | 2. 十项源码观察 | [herdr-research · 2. 十项源码观察](../08-research/herdr-research.md#2-十项源码观察) |
| `herdr-research.md` | 3. 三位首席复核后的改判 | [herdr-research · 3. 三位首席复核后的改判](../08-research/herdr-research.md#3-三位首席复核后的改判) |
| `herdr-research.md` | 4. 研究边界 | [herdr-research · 4. 研究边界](../08-research/herdr-research.md#4-研究边界) |
| `memory.md` | 1. 让头脑风暴留在原处 | [session · 4. 聊天保留、共享和长期记忆](../04-agents/session.md#history) |
| `memory.md` | 2. 写入和纠错 | [session · 4. 聊天保留、共享和长期记忆](../04-agents/session.md#history) |
| `memory.md` | 3. 〔待实测〕双向检查 | [session · 6. 连续场景与失败验收（待实测）](../04-agents/session.md#checks) |
| `memory.md` | 关联文档 | [会话、上下文隔离与记忆](../04-agents/session.md) |
| `model-gateway.md` | 1. 分开连接、协议与模型 | [model-gateway · 1. 分开连接、协议与模型](../03-runtime/model-gateway.md) |
| `model-gateway.md` | 2. 一次请求的责任划分 | [model-gateway · 2. 一次请求的责任划分](../03-runtime/model-gateway.md#2-一次请求的责任划分) |
| `model-gateway.md` | 3. 统一请求与结果 | [model-gateway · 3. 统一请求与结果](../03-runtime/model-gateway.md#3-统一请求与结果) |
| `model-gateway.md` | 4. 流式解析与工具调用 | [model-gateway · 4. 流式解析与工具调用](../03-runtime/model-gateway.md#4-流式解析与工具调用) |
| `model-gateway.md` | 5. 错误、取消和备用路由 | [model-gateway · 5. 错误、取消和备用路由](../03-runtime/model-gateway.md) |
| `model-gateway.md` | 6. 费用与回归 | [model-gateway · 6. 费用与回归](../03-runtime/model-gateway.md#6-费用与回归) |
| `permissions.md` | 1. 先区分六种决定 | [permissions · 1. 先区分六种决定](../05-workspace/permissions.md#1-先区分六种决定) |
| `permissions.md` | 2. 作用域、能力、决策方式 | [permissions · 2. 作用域、能力、决策方式](../05-workspace/permissions.md) |
| `permissions.md` | 3. 从请求到执行 | [permissions · 3. 从请求到执行](../05-workspace/permissions.md#3-从请求到执行) |
| `permissions.md` | 4. 自动审批能决定什么 | [permissions · 4. 自动审批能决定什么](../05-workspace/permissions.md#4-自动审批能决定什么) |
| `permissions.md` | 5. 授权生命周期和离席策略 | [permissions · 5. 授权生命周期和离席策略](../05-workspace/permissions.md#5-授权生命周期和离席策略) |
| `permissions.md` | 6. 后续需验证 | [permissions · 6. 后续需验证](../05-workspace/permissions.md#6-后续需验证) |
| `pr-delivery.md` | 1. 从开发目标到远端结果 | [pr-delivery · 1. 从开发目标到远端结果](../05-workspace/pr-delivery.md#1-从开发目标到远端结果) |
| `pr-delivery.md` | 2. 跨平台能力矩阵与降级 | [pr-delivery · 2. 跨平台能力矩阵与降级](../05-workspace/pr-delivery.md#2-跨平台能力矩阵与降级) |
| `pr-delivery.md` | 3. 全局 PR 收件箱与详情页 | [pr-delivery · 3. 全局 PR 收件箱与详情页](../05-workspace/pr-delivery.md#3-全局-pr-收件箱与详情页) |
| `pr-delivery.md` | 4. 从本地版本到创建 PR | [pr-delivery · 4. 从本地版本到创建 PR](../05-workspace/pr-delivery.md#4-从本地版本到创建-pr) |
| `pr-delivery.md` | 5. 评审与合并动作清单 | [pr-delivery · 5. 评审与合并动作清单](../05-workspace/pr-delivery.md#5-评审与合并动作清单) |
| `pr-delivery.md` | 6. 审批面板、规则和执行身份 | [pr-delivery · 6. 审批面板、规则和执行身份](../05-workspace/pr-delivery.md) |
| `pr-delivery.md` | 7. 远端未知、取消与恢复 | [pr-delivery · 7. 远端未知、取消与恢复](../05-workspace/pr-delivery.md) |
| `pr-delivery.md` | 8. Stacked PR 与合并队列 | [pr-delivery · 8. Stacked PR 与合并队列](../05-workspace/pr-delivery.md#8-stacked-pr-与合并队列) |
| `pr-delivery.md` | 9. 三首席双仓案例与回滚预检 | [pr-delivery · 9. 三首席双仓案例与回滚预检](../05-workspace/pr-delivery.md#9-三首席双仓案例与回滚预检) · [acceptance · 3. Goal #208 的双仓交付](acceptance.md#goal-208) |
| `pr-delivery.md` | 10. CI 控制中心、失败复现与临时预览 | [pr-delivery · 10. CI 控制中心、失败复现与临时预览](../05-workspace/pr-delivery.md) |
| `pr-delivery.md` | 11. Release Center、部署与线上反馈 | [pr-delivery · 11. Release Center、部署与线上反馈](../05-workspace/pr-delivery.md) |
| `pr-delivery.md` | 12. 端到端用例与失败验收 | [pr-delivery · 12. 端到端用例与失败验收](../05-workspace/pr-delivery.md#12-端到端用例与失败验收) |
| `pr-delivery.md` | 13. 讨论来源与官方资料 | [pr-delivery · 13. 讨论来源与官方资料](../05-workspace/pr-delivery.md#13-讨论来源与官方资料) |
| `product.md` | 1. 目标用户与承诺 | [product · 1. 产品定位](../01-product/product.md#1-产品定位) |
| `product.md` | 2. 一个被打断的工作日 | [product · 2. 示例：在开发过程中处理紧急任务](../01-product/product.md#2-示例在开发过程中处理紧急任务) |
| `product.md` | 3. 产品对象与导航 | [product · 3. 产品对象与导航](../01-product/product.md#3-产品对象与导航) |
| `product.md` | 4. Desktop、CLI、IDE 的共同路径 | [product · 4. Desktop、CLI、IDE 的共同路径](../01-product/product.md) · [user-experience · 2. 开发者统一布局](../01-product/user-experience.md#entry) |
| `product.md` | 5. 容易被遗漏的高频入口 | [product · 5. 容易被遗漏的高频入口](../01-product/product.md#5-容易被遗漏的高频入口) · [user-experience · 高频入口与首次启动](../01-product/user-experience.md#daily) |
| `product.md` | 6. 开发小工具与扩展候选 | [product · 6. 开发小工具与扩展候选](../01-product/product.md#6-开发小工具与扩展候选) · [user-experience · 16. 开发小工具清单](../01-product/user-experience.md#utilities) |
| `product.md` | 7. 责任边界与验证方向 | [product · 7. 责任边界与验证方向](../01-product/product.md#7-责任边界与验证方向) |
| `prompt-assembly.md` | 怎样看对照页 | [prompt-assembly · 怎样看对照页](../08-research/prompt-assembly.md#怎样看对照页) |
| `prompt-assembly.md` | 1. 证据和计数 | [prompt-assembly · 1. 证据和计数](../08-research/prompt-assembly.md#1-证据和计数) |
| `prompt-assembly.md` | 2. Claude Code 的分支和顺序 | [prompt-assembly · 2. Claude Code 的分支和顺序](../08-research/prompt-assembly.md#2-claude-code-的分支和顺序) |
| `prompt-assembly.md` | 3. DeepSeek Harness 的注册、提交和请求 | [prompt-assembly · 3. DeepSeek Harness 的注册、提交和请求](../08-research/prompt-assembly.md) |
| `prompt-assembly.md` | 4. Alma 在同一组事实下如何选择不同模式 | [prompt-assembly · 4. Alma 在同一组事实下如何选择不同模式](../08-research/prompt-assembly.md#4-alma-在同一组事实下如何选择不同模式) |
| `prompt-assembly.md` | 5. 用于 QuailHarness 的设计建议 | [prompt-assembly · 5. 用于 QuailHarness 的设计建议](../08-research/prompt-assembly.md#5-用于-quailharness-的设计建议) |
| `remote.md` | 1. 用户要接手的是什么 | [remote · 1. 从另一台设备接手任务](../05-workspace/remote.md#1-从另一台设备接手任务) |
| `remote.md` | 2. 身份和目标选择 | [remote · 2. 身份和目标选择](../05-workspace/remote.md#2-身份和目标选择) |
| `remote.md` | 3. 首次 SSH 连接与长期信任 | [remote · 3. 首次 SSH 连接与长期信任](../05-workspace/remote.md#3-首次-ssh-连接与长期信任) |
| `remote.md` | 4. 设备能力和数据路由 | [remote · 4. 设备能力和数据路由](../05-workspace/remote.md#4-设备能力和数据路由) |
| `remote.md` | 5. 远程文件、终端与预览 | [remote · 5. 远程文件、终端与预览](../05-workspace/remote.md) |
| `remote.md` | 6. 派发、租约与停止语义 | [remote · 6. 派发、租约与停止语义](../05-workspace/remote.md) |
| `remote.md` | 7. 断线重连与执行对账 | [remote · 7. 断线重连与执行对账](../05-workspace/remote.md#7-断线重连与执行对账) |
| `remote.md` | 8. 人工接管与交还 | [remote · 8. 人工接管与交还](../05-workspace/remote.md#8-人工接管与交还) |
| `remote.md` | 9. 失败验收 | [remote · 9. 失败验收](../05-workspace/remote.md#9-失败验收) |
| `remote.md` | 10. 验证顺序与开放边界 | [remote · 10. 验证顺序与开放边界](../05-workspace/remote.md#10-验证顺序与开放边界) |
| `remote.md` | 11. 官方参考 | [remote · 11. 官方参考](../05-workspace/remote.md#11-官方参考) |
| `runtime.md` | 1. 三条硬规则 | [runtime · 1. 运行时的三项基本约束](../03-runtime/runtime.md#1-运行时的三项基本约束) |
| `runtime.md` | 2. 内部粒度 | [runtime · 2. 执行对象与生命周期](../03-runtime/runtime.md#2-执行对象与生命周期) |
| `runtime.md` | 3. 事件与事务 | [runtime · 3. 事件与事务](../03-runtime/runtime.md#3-事件与事务) |
| `runtime.md` | 4. 决策记录 | [runtime · 4. 决策记录](../03-runtime/runtime.md#4-决策记录) |
| `runtime.md` | 5. 恢复与重放 | [runtime · 5. 恢复与重放](../03-runtime/runtime.md#5-恢复与重放) |
| `runtime.md` | 6. 上下文换代：和上下文专题的接口 | [runtime · 6. 上下文换代与检查点](../03-runtime/runtime.md) |
| `runtime.md` | 7. 完成判定 | [runtime · 7. 完成判定](../03-runtime/runtime.md#7-完成判定) |
| `runtime.md` | 8. 取消、超时与停止确认 | [runtime · 8. 取消、超时与停止确认](../03-runtime/runtime.md) |
| `runtime.md` | 9. 运行时的安全边界 | [runtime · 9. 运行时的安全边界](../03-runtime/runtime.md#9-运行时的安全边界) |
| `runtime.md` | 10. 反例 | [runtime · 10. 反例](../03-runtime/runtime.md#10-反例) |
| `runtime.md` | 11. 验收 | [runtime · 11. 验收](../03-runtime/runtime.md#11-验收) |
| `runtime.md` | 12. 待实测 | [runtime · 12. 待实测](../03-runtime/runtime.md#12-待实测) |
| `session.md` | 1. 从全局 Bot 发起，在工作区继续 | [session · 1. 从全局 Bot 发起，在工作区继续](../04-agents/session.md#workspace) |
| `session.md` | 2. 新建、续接与分叉 | [session · 1. 从全局 Bot 发起，在工作区继续](../04-agents/session.md#workspace) · [session · 2. 从指定节点完整分叉](../04-agents/session.md#fork) |
| `session.md` | 3. 谁可以继续操作 | [session · 谁可以继续操作](../04-agents/session.md#control) |
| `session.md` | 4. 〔待实测〕连续场景 | [session · 6. 连续场景与失败验收（待实测）](../04-agents/session.md#checks) |
| `session.md` | 关联文档 | [会话、上下文隔离与记忆](../04-agents/session.md) |
| `skills-mcp-research.md` | 1. 证据范围 | [skills-mcp-research · 1. 证据范围](../08-research/skills-mcp-research.md#1-证据范围) |
| `skills-mcp-research.md` | 2. Skill 从文件到模型 | [skills-mcp-research · 2. Skill 从文件到模型](../08-research/skills-mcp-research.md#2-skill-从文件到模型) |
| `skills-mcp-research.md` | 3. MCP 从连接到调用 | [skills-mcp-research · 3. MCP 从连接到调用](../08-research/skills-mcp-research.md#3-mcp-从连接到调用) |
| `skills-mcp-research.md` | 3.1 Alma 的技能和 MCP | [skills-mcp-research · 3.1 Alma 的技能和 MCP](../08-research/skills-mcp-research.md#31-alma-的技能和-mcp) |
| `skills-mcp-research.md` | 4. QuailHarness 的建议 | [skills-mcp-research · 4. QuailHarness 的建议](../08-research/skills-mcp-research.md#4-quailharness-的建议) |
| `skills-mcp-research.md` | 5. 验收题 | [skills-mcp-research · 5. 验收题](../08-research/skills-mcp-research.md#5-验收题) |
| `tool-runtime.md` | 1. 工具描述 | [tool-runtime · 1. 工具描述](../03-runtime/tool-runtime.md#1-工具描述) |
| `tool-runtime.md` | 2. 拦截点 | [tool-runtime · 2. 拦截点](../03-runtime/tool-runtime.md#2-拦截点) |
| `tool-runtime.md` | 3. 并行调用 | [tool-runtime · 3. 并行调用](../03-runtime/tool-runtime.md#3-并行调用) |
| `tool-runtime.md` | 4. 幂等、重试、超时、取消 | [tool-runtime · 4. 幂等、重试、超时、取消](../03-runtime/tool-runtime.md) |
| `tool-runtime.md` | 5. 大输出与错误回传 | [tool-runtime · 5. 大输出与错误回传](../03-runtime/tool-runtime.md#5-大输出与错误回传) |
| `tool-runtime.md` | 6. 扩展隔离 | [tool-runtime · 6. 扩展隔离](../03-runtime/tool-runtime.md#6-扩展隔离) · [扩展系统与信任边界](../03-runtime/extensions.md) |
| `tool-runtime.md` | 7. 反例 | [tool-runtime · 7. 反例](../03-runtime/tool-runtime.md#7-反例) |
| `tool-runtime.md` | 8. 验收 | [tool-runtime · 8. 验收](../03-runtime/tool-runtime.md#8-验收) |
| `tool-runtime.md` | 参考 | [tool-runtime · 参考](../03-runtime/tool-runtime.md#参考) |
| `tools.md` | 加载规则 | [tools · 加载规则](../03-runtime/tools.md#加载规则) |
| `tools.md` | 默认加载的核心工具 | [tools · 默认加载的核心工具](../03-runtime/tools.md#默认加载的核心工具) |
| `tools.md` | 按需加载的内置工具 | [tools · 按需加载的内置工具](../03-runtime/tools.md#按需加载的内置工具) |
| `tools.md` | 全局 Bot 专用工具 | [tools · 全局 Bot 专用工具](../03-runtime/tools.md#全局-bot-专用工具) |
| `tools.md` | 交给 Skill 和 MCP 的能力 | [tools · 交给 Skill 和 MCP 的能力](../03-runtime/tools.md#交给-skill-和-mcp-的能力) |
| `tools.md` | 消息平台适配器 | [tools · 消息平台适配器](../03-runtime/tools.md#消息平台适配器) |
| `tools.md` | Core 与合并接口 | [tools · Core 与合并接口](../03-runtime/tools.md#core-与合并接口) |
| `tools.md` | 场景验收 | [tools · 场景验收](../03-runtime/tools.md#场景验收) |
| `tools.md` | 能力明细与参考项目对照 | [tools · 能力明细与参考项目对照](../03-runtime/tools.md#能力明细与参考项目对照) |
| `tools.md` | 参考项目中不单独暴露给模型的能力 | [tools · 参考项目中不单独暴露给模型的能力](../03-runtime/tools.md#参考项目中不单独暴露给模型的能力) |
| `tools.md` | 去重后的子 Agent 角色 | [tools · 去重后的子 Agent 角色](../03-runtime/tools.md#去重后的子-agent-角色) |
| `tools.md` | 实现时容易混淆的路径 | [tools · 实现时容易混淆的路径](../03-runtime/tools.md#实现时容易混淆的路径) |
| `tools.md` | 验收标准 | [tools · 验收标准](../03-runtime/tools.md#验收标准) |
| `ui-design.md` | 1　阅读顺序与布局 | [ui-design · 1　阅读顺序与布局](../07-ui/ui-design.md) |
| `ui-design.md` | 2　主题与尺寸 | [ui-design · 2　主题与尺寸](../07-ui/ui-design.md) |
| `ui-design.md` | 3　控件行为 | [ui-design · 3　控件行为](../07-ui/ui-design.md) |
| `ui-design.md` | 4　API 和扩展 | [ui-design · 4　API 和扩展](../07-ui/ui-design.md) |
| `ui-design.md` | 5　迁移清单 | [ui-design · 5　迁移清单](../07-ui/ui-design.md) |
| `ui-design.md` | 6　验收与启动 | [ui-design · 6　验收与启动](../07-ui/ui-design.md) |
| `ui-verification.md` | 验证结果 | [ui-verification · 验证结果](../07-ui/ui-verification.md#验证结果) |
| `ui-verification.md` | 复现 | [ui-verification · 复现](../07-ui/ui-verification.md#复现) |
| `ui-verification.md` | 边界 | [ui-verification · 边界](../07-ui/ui-verification.md#边界) |
| `user-experience.md` | 0. 来源与覆盖 | [user-experience · 0. 来源与覆盖](../01-product/user-experience.md#0-来源与覆盖) |
| `user-experience.md` | 1. 只面向开发者：分级删除与四条硬规则 | [user-experience · 1. 开发者界面的四项基本要求](../01-product/user-experience.md) |
| `user-experience.md` | 2. 开发者统一布局 | [user-experience · 2. 开发者统一布局](../01-product/user-experience.md#2-开发者统一布局) |
| `user-experience.md` | 3. 输入 | [user-experience · 3. 输入](../01-product/user-experience.md#3-输入) |
| `user-experience.md` | 4. 草稿 | [user-experience · 4. 草稿](../01-product/user-experience.md#4-草稿) |
| `user-experience.md` | 5. 选区 | [user-experience · 5. 选区](../01-product/user-experience.md#5-选区) |
| `user-experience.md` | 6. 附件 | [user-experience · 6. 附件](../01-product/user-experience.md#6-附件) |
| `user-experience.md` | 7. 会话分叉 | [user-experience · 7. 会话分叉](../01-product/user-experience.md#7-会话分叉) |
| `user-experience.md` | 8. 工作模板 | [user-experience · 8. 工作模板](../01-product/user-experience.md#8-工作模板) |
| `user-experience.md` | 9. 全局搜索 | [user-experience · 9. 全局搜索](../01-product/user-experience.md#9-全局搜索) |
| `user-experience.md` | 10. 通知 | [user-experience · 10. 通知](../01-product/user-experience.md#10-通知) |
| `user-experience.md` | 11. 收件箱 | [user-experience · 11. 收件箱](../01-product/user-experience.md#11-收件箱) |
| `user-experience.md` | 12. 自动化 | [user-experience · 12. 自动化](../01-product/user-experience.md#12-自动化) |
| `user-experience.md` | 13. 个性化 | [user-experience · 13. 个性化](../01-product/user-experience.md#13-个性化) |
| `user-experience.md` | 14. 无障碍 | [user-experience · 14. 无障碍](../01-product/user-experience.md#14-无障碍) |
| `user-experience.md` | 15. IDE 集成 | [user-experience · 15. IDE 集成](../01-product/user-experience.md#15-ide-集成) |
| `user-experience.md` | 16. 开发小工具清单 | [user-experience · 16. 开发小工具清单](../01-product/user-experience.md#16-开发小工具清单) |
| `user-experience.md` | 17. CLI、TUI 与命令 | [user-experience · 17. CLI、TUI 与命令](../01-product/user-experience.md) |
| `user-experience.md` | 18. 纠偏、接管与离席恢复 | [user-experience · 18. 纠偏、接管与离席恢复](../01-product/user-experience.md) |
| `user-experience.md` | 19. 跨章节失败语义、场景与验收矩阵 | [user-experience · 19. 跨章节失败语义、场景与验收矩阵](../01-product/user-experience.md) |
| `user-experience.md` | 20. 开放问题与依赖顺序 | [user-experience · 20. 开放问题与依赖顺序](../01-product/user-experience.md#20-开放问题与依赖顺序) |
| `user-experience.md` | 21. 参考资料 | [user-experience · 21. 参考资料](../01-product/user-experience.md#21-参考资料) |
| `voice.md` | 0. 范围与来源 | [voice · 0. 范围与来源](../01-product/voice.md#0-范围与来源) |
| `voice.md` | 0.1 服务选择器与多 API 路由 | [voice · 0.1 服务选择器与多 API 路由](../01-product/voice.md#01-服务选择器与多-api-路由) |
| `voice.md` | 1. 语音的键盘等价操作 | [voice · 1. 语音的键盘等价操作](../01-product/voice.md#1-语音的键盘等价操作) |
| `voice.md` | 2. 录音交互与状态机 | [voice · 2. 录音交互与状态机](../01-product/voice.md#2-录音交互与状态机) |
| `voice.md` | 3. 全量语音候选清单 | [voice · 3. 全量语音候选清单](../01-product/voice.md#3-全量语音候选清单) |
| `voice.md` | 4. 口述评审 | [voice · 4. 口述评审](../01-product/voice.md#4-口述评审) |
| `voice.md` | 5. 识别质量与选型〔待实测〕 | [voice · 5. 识别质量与选型〔待实测〕](../01-product/voice.md) |
| `voice.md` | 6. 截图与图像输入九项 | [voice · 6. 截图与图像输入九项](../01-product/voice.md#6-截图与图像输入九项) |
| `voice.md` | 7. 隐私、凭据与数据出站 | [voice · 7. 隐私、凭据与数据出站](../01-product/voice.md) |
| `voice.md` | 8. 失败语义总表 | [voice · 8. 失败语义总表](../01-product/voice.md#8-失败语义总表) |
| `voice.md` | 9. 验收清单 | [voice · 9. 验收清单](../01-product/voice.md#9-验收清单) |
| `voice.md` | 10. 场景 | [voice · 10. 场景](../01-product/voice.md#10-场景) |
| `voice.md` | 11. 开放问题 | [voice · 11. 开放问题](../01-product/voice.md#11-开放问题) |
| `voice.md` | 12. 参考资料 | [voice · 12. 参考资料](../01-product/voice.md#12-参考资料) |
| `worktrees.md` | 1. 用一次中途救火检验导航 | [worktrees · 1. 在并行开发与紧急修复之间切换](../05-workspace/worktrees.md#1-在并行开发与紧急修复之间切换) |
| `worktrees.md` | 2. 工作区身份与并发约束 | [worktrees · 2. 工作区身份与并发约束](../05-workspace/worktrees.md#2-工作区身份与并发约束) |
| `worktrees.md` | 3. 从脏目录创建候选 | [worktrees · 3. 从含有未提交改动的目录创建候选方案](../05-workspace/worktrees.md#3-从含有未提交改动的目录创建候选方案) |
| `worktrees.md` | 4. 生命周期和中断恢复 | [worktrees · 4. 生命周期和中断恢复](../05-workspace/worktrees.md#4-生命周期和中断恢复) |
| `worktrees.md` | 5. 依赖、缓存、服务和端口 | [worktrees · 5. 依赖、缓存、服务和端口](../05-workspace/worktrees.md) |
| `worktrees.md` | 6. Best of N、混合和冲突 | [worktrees · 6. Best of N、混合和冲突](../05-workspace/worktrees.md) |
| `worktrees.md` | 7. 部分接受、撤销和对外操作 | [worktrees · 7. 部分接受、撤销和对外操作](../05-workspace/worktrees.md) |
| `worktrees.md` | 8. 回收与救火操作手册 | [worktrees · 8. 工作树回收与紧急修复](../05-workspace/worktrees.md#8-工作树回收与紧急修复) |
| `worktrees.md` | 9. 失败验收与待验证边界 | [worktrees · 9. 失败验收与待验证边界](../05-workspace/worktrees.md#9-失败验收与待验证边界) |
| `worktrees.md` | 10. 官方参考 | [worktrees · 10. 官方参考](../05-workspace/worktrees.md#10-官方参考) |
