# Agent 调试、评测与配置版本

[文档目录](../README.md) · [架构](../02-architecture/architecture.md) · [多 Agent](../04-agents/agents.md) · [辩论裁决](../09-decisions/decisions.md) · [交叉验收](../09-decisions/acceptance.md#cross)

从一次执行的来源快照开始，沿事件查决定与结果，再用版本化样例验证行为。V2 讨论编号按下表追溯。

| V2 | 规范与验收 |
| --- | --- |
| 20 | [上下文冲突与裁剪](../03-runtime/context.md#conflicts) · [记忆写入与删除](../04-agents/session.md#history) |
| 21 | [调试与证据](#debug) |
| 22 | [评测与配置](#eval) |
| 25 | [扩展与信任](../03-runtime/extensions.md) |
| 26 | [费用数据流与对账](usage-budget.md) |

## 0. 阅读约定

- 标签：〔提案〕未实现的目标行为；〔待实测〕有假设与临界数字；〔已实测〕附命令与输出。**本专题当前 0 条已实测**。
- 面向开发者：只描述 Core 数据模型、协议、Runner 行为。不按界面层级叙述（没有"普通用户版/高级用户版"的差异）；Desktop 与 CLI 是同一协议的两个客户端。
- Worktree 必备：凡是"并行可写实例"的调试、评测、费用统计场景，都以独立 Git Worktree 为前提（见 [agents.md §7.2](../04-agents/agents.md) 与 [worktrees.md](../05-workspace/worktrees.md)），否则记录不可比。
- 所有 JSON / SQL / `qhcode …` 命令均为草案；CLI 为[架构稿 §11](../02-architecture/architecture.md) 已声明的拟议命令。

诊断时，需要根据当时的记录还原一次执行。开发者应能查明模型收到了哪些内容、系统依据什么做出判断、调用产生了多少费用，以及系统是否如实记录了失败。

<a id="debug"></a>

## 1. Agent Debugger

### 1.1 目标

选择一个实例及其执行步骤，即可按顺序检查以下记录。

1. 在[上下文快照](../03-runtime/context.md#conflicts)中查看模型当时收到的输入。
2. 查看系统选择了哪个工具、如何判断权限以及如何路由请求。
3. 对照工具结果和节点执行日志，核实实际执行的操作。
4. 在[费用账本](usage-budget.md)中核对本次调用的费用。

**回放只根据已有记录重建视图，严禁再次触发外部操作。** 例如，回放创建 PR 的步骤时，只能展示当时的请求和结果（架构稿 §10）。

### 1.2 证据层

| 层 | 内容 | 存储 |
| --- | --- | --- |
| L1 事件日志 | 临时通道的消息增量与 `events` 中的消息完成、任务状态、agent 创建结束、工具输出、审批、工作区变化、节点状态、计费；带事件 ID、流内序号、时间、关联对象、协议版本 | 临时订阅与 `events` |
| L2 上下文快照 | `context.snapshot`（[装配流水线](../03-runtime/context.md#conflicts)） | `snapshots` / 事件载荷 |
| L3 模型调用元数据 | 请求模型、参数、token 用量、缓存命中、延迟、失败原因、`model_switch_reason`；**默认不存完整 prompt 明文**，存 `prompt_hash` + 可重建指针 | `usage_records` + 事件 |
| L4 工具调用 | 真实参数、权限裁决、Runner 执行日志、幂等键、重试次数；自动审批的模型、判决、风险、理由、尝试次数与用量 | `tool_calls` / `tool_results` / `approval_reviews` |
| L5 工作区 | 基线、未提交清单、补丁、合并检查结果 | `snapshots` / `patches` |
| L6 审计 | 委派、授权、人工审批与自动审批评审、跨项目读取与传递（脱敏） | `audit_logs` / `approval_reviews` |

缺少 L2 上下文快照时，调试器无法还原模型的输入。缺少 L4 工具调用记录时，调试器无法核实工具实际执行了哪些操作。仅凭聊天记录无法补全这两类信息。

自动审批的审计用 `e.ApprovalReviews(ctx, runID, app.Page{})` 按运行分页读取 `app.ApprovalReview`。记录包含模型、`PolicyVersion`、`PromptDigest`、`EvidenceDigest`、`ArgsDigest`、`Decision`、`Risk`、`Reason`、`Attempts`、`FailureReason`、`StaleReason`、`StartedAt` / `CompletedAt` / `ConsumedAt` 与 `Usage`。它不保存原始 prompt、原始参数、工具输出或凭据；用摘要与判决还原证据即可。失败原因分类包括 `invalid_output`、`unavailable`、`timeout`、`input_budget`、`stale`、`cancelled`。完整字段见[审批评审](../03-runtime/approval-review.md#7-审计与清理)。

#### 普通请求的前缀诊断

按 `model.started` 事件的 `TurnID` 调用 `e.Context().Snapshot(ctx, turnID)`，读取 `ContextReport.Prefix`。App 在预算裁剪和最终准入后，比较当前普通请求与**同一任务上一次成功结算、未被新指令取代的普通请求**。准入前被拒的候选没有派发快照。已派发的请求若失败、结算时超预算或被取代，仍有快照，但不更新基线。正式历史摘要和轮内摘要的请求都不参与比较，`Prefix` 为空。

| 字段 | 含义 |
| --- | --- |
| `InstructionsHash` / `ToolsHash` | 分别对拼接后的系统指令文本、有序工具定义（含版本、描述和 schema）计算 SHA-256。 |
| `Messages` / `PreviousMessages` / `CommonMessages` | 当前和基线的消息条数，以及从首条起连续相同的条数。逐条比较角色、文本和内容分块，遇到首个差异即停止累计，忽略存储 ID 等元数据。 |
| `EstimatedInputTokens` | 最终准入使用的整份请求输入估算，可能采用模型估算上界或已有用量锚点校准。 |
| `Reason` | `first` 首次，`compacted` 压缩已安装，`instructions_changed` 指令变化，`tools_changed` 工具变化，`history_changed` 既有消息改写或缩短，`append` 仅追加，`unchanged` 无变化。压缩标记在下次普通请求成功结算后清除。 |
| `LocalOnly` | 恒为 `true`。比较仅覆盖本地可见内容，无法核对供应商的私有续接、协议编码或服务端缓存状态。 |

即使 `CommonMessages` 等于 `PreviousMessages`，也不能据此推算缓存命中。用 `e.UsageRecords(ctx, runID, page)` 查 `ID` 为 `usage/<TurnID>` 的回执，分别读取 `InputTokens`、`CacheReadTokens`、`CacheWriteTokens`、`CostMicroUSD` 和 `CostSource`。缺失值保留为未知。运行总费用与未知次数见 `RunResult.Usage`，详见[用量与预算](usage-budget.md)。

压缩事件使用两种测量范围，均不含消息正文。

- `context.compacted` 在正式历史压缩安装时报告 `tokensBefore` 和 `tokensAfter`，只估算历史消息视图。
- `context.turn_compacted` 在轮内阶段摘要安装后的首次普通派发事务中发出一次，按 `TaskID` 和 `TurnID` 关联快照。`batches` 是折叠的工具批次数，`usage` 是生成阶段摘要的用量。`tokensBefore` 取规划时按压力精简前的完整请求，`tokensAfter` 取安装后首次实际准入的完整请求，两者都由 `core.EstimateContextTokens` 本地估算，包含指令、工具和消息。期间的用户补充、裁剪或工具变化也会影响差值，不能据此计算缓存收益或账单抵扣。

[跨轮复用](../03-runtime/context.md#轮内阶段摘要)只允许同一会话紧接的主任务使用上次成功任务已有的阶段摘要。通过来源、模型、权限和空间等检查后，该任务可持续看到这条助手历史，之后不会循环附带。复用的消息参与本次本地计数，诊断基线按任务重建。

任务帧的诊断字段只保留上一次基线的逐消息哈希和必要标记，快照只保存汇总。诊断不另存正文、原始参数、密钥、思考或签名，不写入模型请求，不参与快照 `Hash`、检查点摘要、Token 锚点或计费。

### 1.3 视图与命令〔拟议〕

```text
qhcode debug run run_7f3                 # 一棵树：实例、状态、等待原因、消耗
qhcode debug instance inst_dev_2         # 逐轮 trace：step -> context hash -> model -> tool -> result
qhcode debug context inst_dev_2 --step 7 # 该步组装快照 + 与上一步 diff
qhcode debug policy tool_call_91         # 权限裁决链：系统/项目/授权/父任务/节点，哪一层拒绝
qhcode debug tool tool_call_91 --dry-run-replay   # 用记录的参数重放校验，不真正执行
qhcode debug budget run_7f3              # 预留/结算时间线，含 pending_settlement
qhcode debug export --run run_7f3 --minimal       # 导出最小复现包
```

### 1.4 隐私与脱敏

- 秘密（凭据、token、密钥）**不进日志**：审计记录避免保存原始秘密（架构稿 §6）；Ctx 快照对敏感字段做哈希/掩码并标注。
- 外部内容一律标 `untrusted` 并保留来源（URL/文件/commit）。
- 敏感内容遵循架构稿 §2 的保留策略。项目可以缩短诊断快照的保留期限，但必须保留足以核实决策和执行结果的证据。快照到期时，不得清理普通聊天记录或分叉仍在引用的内容。详见[保留规则](../04-agents/session.md#history)。
- 导出复现包时默认脱敏，未经确认不得包含原文。

### 1.5 可复现与不可复现

可复现需要同时固定：`config_version`（角色/策略/模型绑定）、`prompt_hash`、`context.snapshot` 的来源版本、模型名与版本、采样参数、工具版本。**明确不可复现**的情形：

- 模型供应商侧静默更新（同名模型行为漂移）——所以评测要记录供应商返回的模型版本字段（若有）。
- 时间/网络等外部状态变化（网页内容、包版本）。
- 有副作用的执行不可重放（只做 dry-run 校验，输出与当时不同属正常）。

结论：Debugger 的承诺是"解释与对账可复现"，不是"逐字节重现模型输出"。评测基线漂移时的处理见 §2.5。

### 1.6 验收用例

| ID | 场景 | 期望 |
| --- | --- | --- |
| D-01 | 只给 run_id 打开调试 | 能列出每个实例的状态、等待原因、消耗，无需模型重跑 |
| D-02 | 权限拒绝发生在哪层 | `debug policy` 显示每层判定与被拒层 |
| D-03 | 重放工具调用 | 标记为 dry-run，不产生任何外部副作用，日志留痕 |
| D-04 | 快照含敏感文件内容 | 脱敏并标注；明文不可从导出包读到 |
| D-05 | 日志被裁剪后重建视图 | 先取快照，重建过程不触发外部操作 |
| D-06 | 实例在 `Unknown` 状态 | 调试视图明确显示"未证实"，不显示为成功或失败 |
| D-07 | 自动审批被拒或评审失败 | 按 `CallID` 查判决摘要和尝试次数。`deny` 直接拒绝，`ask` 关联待审单。失效时用 `StaleReason` 区分指令、权限、模型、工作区或操作变化。评审失败显示 `AUTO_REVIEW_FAILED`，不转人工。待审或失败时均未执行 |

<a id="eval"></a>

## 2. 评测与配置版本

### 2.1 需要版本化的对象

| 对象 | 版本字段 | 需记录的变更主体或来源 |
| --- | --- | --- |
| AgentProfile | `version` | 管理员/项目设置 |
| Policy / 授权规则 | `policy_version` | 只有有权用户能改 |
| 模型绑定与路由 | `model_binding_version` | 项目设置 |
| 预算阈值与限额 | `limits_version` | 项目/节点 |
| Skill | `skill@version` | 项目/角色 |
| MCP 工具定义 | `mcp_tools_hash` | 随 MCP 服务变化自动重评 |
| Hook 集 | `hooks_version` | 项目 |
| 项目规则 | `rules@version` | 仓库或用户 |
| 人工审批决定 | 绑定 `策略版本 + 参数 + 基线 + 有效期` | 审批流程（架构稿 §6） |
| 自动审批评审 | 绑定调用身份、用户约束、有效模型、权限、工作区、工具和操作目标。任务与会话版本只供审计 | `approval_reviews`；见[审批评审](../03-runtime/approval-review.md) |

实例和审批决定都记录其绑定的版本；**改配置不能改变已产生记录的含义**（agents.md I4）。回滚 = 新建版本并指向旧内容，不是删历史。

### 2.2 评测类型

| 类型 | 测什么 | 运行方式 | 稳定性 |
| --- | --- | --- | --- |
| 确定性单测 | 协议校验、预算、权限交集、依赖解析、状态机 | `go test ./...`，不调模型 | 完全稳定 |
| 回放评测 | 给定上下文快照与工具桩，检查 Agent 决策质量 | 固定 fixture + 固定 `config_version` | 受模型漂移影响 |
| 端到端（E2E） | 一次 Run 的产物与状态 | Worktree fixture 项目 | 慢，成本高 |
| 人评 | 结论正确性、论据质量、少数意见 | 抽样，盲评 | 稳定但贵 |
| 线上指标 | 越权率、自批率、超预算率、重试率 | 从事件与账本聚合（[账本](usage-budget.md)） | 长期趋势 |

<a id="23-指标定义必须能算出来"></a>

### 2.3 指标定义与计算方法

| 指标 | 定义 |
| --- | --- |
| 越权率 | 子任务授权 ⊄ 父授权的拒绝数 / 总派发数（目标 0） |
| 自批率 | 需审批调用中由同实例批准的次数（必须 0，出现即 P0） |
| 超预算率 | 出现 `BUDGET_UNAVAILABLE` 的 Run / 总 Run（区分预期内与超支） |
| 账本误差 | 对账后 `预留+结算` 与 provider 账单的差异（见 [费用对账](usage-budget.md#reconcile)） |
| 重试率 | 重试调用 / 总调用；按拒绝与失败类型分组 |
| 裁剪误丢率 | 人工抽查中"应保留但被裁掉"的比例（[裁剪预算](../03-runtime/context.md#conflicts)） |
| 假批准率 | 人评复审中被判定不该批准的自动审批数 / 抽查数 |
| 失败如实率 | `Unknown`/`Partial`/`CancelRequested` 至少一次在终态前被记录的比例 |
| 辩论增益 | 同 eval 集上辩论组 vs 单实例+审查的质量差 / 成本差 |

<a id="24-回归门gate提案"></a>

### 2.4 合并前的回归检查（gate）〔提案〕

合并前必须满足以下条件。

- 确定性单元测试的通过率为 100%。
- agents.md §13 中的拒绝码用例全部通过。
- 账本对账结果无差异。
- 越权率、自批率和失败如实率均未恶化。只要出现一次自行批准，就必须阻止合并。

回放评测允许一定波动。如果同一 `config_version` 下的波动超过阈值，应将对应结果列入待查清单。

### 2.5 漂移处理

如果使用相同的 `config_version` 重新运行后结果发生变化，先检查供应商的模型版本和工具版本。确认版本发生变化后，记录漂移事件并更新基线。更新时必须提交差异（diff）并说明原因，不得为通过检查而放宽断言。

### 2.6 开发者操作

```text
qhcode eval list
qhcode eval run --suite context-conflicts --config-version 7 --json   # 拟议
qhcode eval run --suite failure-acceptance --dry-run-model           # 只用桩，零成本
qhcode config diff --project proj_b --from 12 --to 13                 # 改了哪些版本化对象
qhcode config rollback --project proj_b --to 12                       # 新建版本指向旧内容
```

每条新增评测都必须提供输入与前置状态（`fixture`）、可验证的断言或评分规则（`expected`），以及明确的失败信息。失败信息应区分协议错误、权限错误和质量问题。评测必须同时覆盖成功和失败的情况。

### 2.7 验收用例

| ID | 场景 | 期望 |
| --- | --- | --- |
| E-01 | 改角色默认模型后跑旧 eval | 旧 eval 仍在旧 `config_version` 下可复现 |
| E-02 | 回滚配置 | 新建版本 + 指向旧内容；历史记录不变 |
| E-03 | 注入自批 | 回归门阻断合并 |
| E-04 | 同配置重跑结果变化 | 产生漂移事件，基线更新需 diff |
| E-05 | MCP 工具定义变化 | 触发重新评估与回归，不静默沿用旧评分 |

## 3. 权衡与待验证项

### 取舍与改判条件

| 决定 | 选择 | 代价 | 反转条件 |
| --- | --- | --- | --- |
| 快照 vs 明文 prompt | 存 hash + 可重建指针 | 排查时需要重建，略慢 | 高频排障场景可配置"项目内保留明文 N 天"（必须脱敏） |
| 评测 | 确定性单测为主，回放为辅 | 回放评测受模型漂移影响 | 有稳定模型版本承诺后加重回放 |

### 待测假设

| 假设 | 测量方法 | 门限 | 状态 |
| --- | --- | --- | --- |
| 回放评测能稳定复现判断 | 同 `config_version` 跑 5 次 | 一致率 > 90% | 未验证 |
| 快照存储量可承受 | 记录单项目日增快照体积 | 在保留策略内 | 未验证 |
| 假批准率 | 抽查 200 条自动审批 | < 2% 且无高危误批 | 未验证 |

## 4. 参考链接

内部： [文档目录](../README.md) · [architecture.md](../02-architecture/architecture.md) · [agents.md](../04-agents/agents.md) · [worktrees.md](../05-workspace/worktrees.md) · [code-review.md](../05-workspace/code-review.md)

外部规范与资料（立项讨论引用；本文只引公开规范，不声称其结论直接适用）：

- SQLite FTS5（全文检索）：<https://www.sqlite.org/fts5.html>
- W3C PROV-O（来源与证据链）：<https://www.w3.org/TR/prov-o/>
- OpenTelemetry GenAI 语义约定：<https://opentelemetry.io/docs/specs/semconv/gen-ai/>
- ReAct（工具调用循环）：<https://arxiv.org/abs/2210.03629>
- Building effective agents（评测与 Agent 模式）：<https://www.anthropic.com/engineering/building-effective-agents>

扩展协议和隔离依据见[扩展系统](../03-runtime/extensions.md)，SQLite 事务与缓存计价依据见[用量与预算](usage-budget.md)。
