# 上下文压缩：实现、验证与边界

[上下文、缓存与压缩](context.md#compaction) · [Core 计划与执行](../../core/compaction.go) · [Core 单 Agent](../../core/turn.go) · [App 运行循环](../../app/runtime.go) · [App 压缩提交](../../app/compaction.go)

压缩只改变模型看到的上下文视图，不删除、改写宿主保存的原始消息。本文记录已经落地并验证的行为，以及仍未纳入本阶段的能力。

## 1. 不变量

- `History.Messages` 始终保存原文，`History.Context()` 生成模型视图。被折叠的前缀不会从历史中删除。
- 已提交历史的交接作为 assistant 消息插入。当前任务的阶段摘要仅修改执行视图，带有历史数据和不授予权限的边界。system/developer 消息单独保留，不进入摘要输入。
- 每个 `Compaction` 保留覆盖条数 `Count`、原文覆盖前缀 `Through`、原文 `Digest` 和 `ForkPoint`。改写被覆盖历史后，旧压缩点失效。
- 摘要请求不携带工具，摘要生成不能产生工具调用；摘要 usage 单独计入账本。
- 工具调用与结果必须成对保留；有签名的协议续接不能为了压缩而丢失或改写。

## 2. 摘要输入与生成

摘要器收到 JSON Lines 转录，每条消息一个对象，而不是只有 `role | text`：

- `ref` 优先用原消息 ID。已提交历史缺少 ID 时使用 `m<index>`，阶段摘要使用已有工具调用 ID。`role` 和 `text` 保留角色与正文。
- `tool_calls`：调用 ID、工具名、版本和完整参数。只有 `tool_call` part、正文为空的 assistant 消息不会消失。
- `tool_results` 保留调用 ID、工具名、版本、失败标记和模型可见的结果正文。`PlanCompaction` 在原文上生成校验值，再用独立的[工具结果预览](context.md#工具回查)选择近期轮次和构造摘要分块。
- `images`：图片引用或内联数据的大小标记；当前不把原图重发给摘要模型，原图仍在原始历史中。

摘要输入按 Unicode 安全边界分块，保留完整消息和工具调用/结果关联；单条消息超长时才拆开并标记续段。摘要提示词要求保留当前目标、下一步、约束和用户最新纠正、关键事实、证据、已完成/已验证/未验证状态和阻塞，引用消息 ref，不能把未验证写成完成。旧摘要只和新覆盖的历史合并；摘要结果按现有 `History.Context()` 和分叉规则生效。

<a id="预算"></a>

## 3. 预算、计量与触发

创建模型时，`core.NormalizeMaxOutputTokens` 检查提供商声明的上下文窗口与最大输出。当窗口已知且最大输出达到或超过整个窗口时，运行时以窗口的八分之一作为单次输出上限，向下取整且至少为 1。输入预算和出站请求使用同一上限。目录值、用户设置和小于窗口的输出上限保持原值。例如，两项均为 1,048,576 时，单次回复最多可用 131,072，输入最多可用 917,504。

[`ContextLimit`](../../core/compaction.go) 取宿主限制和模型窗口中较小的正值 `W`，都未指定时取 128,000。令 `M = MaxOutputTokens()`，`R` 为输出预留，`H` 为允许派发的最大输入。软阈值统一为 `S = min(ceil(0.85 × W), W − R)`。

| 情形 | R | H |
| --- | --- | --- |
| `M > 0`，含摘要请求 | `min(M, W)` | `W − R` |
| 未知输出，工具结果续接（含后续用户补充） | `min(4096, floor(W/8))` | `W − R` |
| 未知输出，普通请求或摘要 | `min(4096, floor(W/8))` | `W` |

`H ≤ 0` 或最终输入 `T > H` 时拒绝派发。等于正的 `H` 仍可派发。例子是 `W = 2000, M = 1200` 时最多输入 800，预留不会被减到半个窗口。模型未声明输出时保留普通对话在摘要失败后的降级空间。`W = 2048` 时软线为 1741，工具续接最多输入 1792，普通请求最多输入 2048。即使上下文检查通过，App 的调用次数、费用和 token 硬预算仍须分别满足。

[Core 和 App 共用的派发检查](../../core/context_budget.go)按以下顺序计算。

1. `EstimateContextTokens` 计入完整指令、工具定义、当前输入及历史、调用与回执的额外字段、图片和协议续接。普通 ASCII 约四字节一个 token，JSON 标点和连续十六进制串加权，非 ASCII 按每个字符一个估算，图片每张按 1024 估算。实际分词仍可能不同。
2. App 在费用或 token 预算估算中取得有效的输入上界时，`T` 优先取 `InputTokens + CacheReadTokens + CacheWriteTokens`。否则使用本地估算 `E`。同模型有有效锚点且 `E ≥ 锚点估算` 时，取 `T = 锚点实测输入 + E − 锚点估算`。缩短的请求和摘要不复用这个校准值。估算不能补足 App 硬预算所需的缺失上界。
3. `T ≥ S` 时，`TrimToolResultsForPressure` 从最早的完整批次开始，仅缩小至少 1024 个估算 token 的成功结果，每项投影到最多 512。保留失败项和最近一批。签名、加密或无法验证的协议状态禁止这一步，已校验的纯文本思考续接保持原来的助手消息及索引。编辑旧结果后丢弃本次测量的旧锚点，重新估算并由 App 重跑 `fitTurn`。
4. 最新工具批次仍会挤占输出余量时，设其正文合计为 `B`，最多还可使用 `H − (T − B)` 个 token。用[同一个投影器](../../core/tool_output.go)再次缩小正文，保持调用顺序和用户指令，并重算完整请求。App 为每个候选重新检查可选提示块、输入上界和预留额，只有最终请求进入派发事务。仍有压力且符合条件时才计划摘要，无法装下时返回 `core.ErrLimit`，不会截断用户消息。

锚点保存在 Core 的 `Checkpoint` 和 App 的运行帧中。App 在主会话完成时写入 session，下个主任务按模型 key 继承。分叉、编辑消息、模型切换和成功安装压缩会清除或忽略旧锚点。摘要调用不更新会话锚点。

### 轮内规划与已提交历史的优先级

`ContextBudget.Before` 记录旧结果裁剪前的完整请求压力，`Tokens` 记录拟合后用于准入的输入量。压缩目标 `Target = min(floor(5 × W / 8), W − R)`，默认约为窗口的 62.5%。软线仍按 85% 和输出预留计算。普通低压请求沿用已有前缀。达到软线后，即使预裁剪刚好降到线下，只要还高于目标且允许重新评估，仍可集中释放空间。目标受整批边界、不可改写内容和实际摘要长度约束，最终一律检查硬上限。

1. [独立 Core](../../core/turn.go) 和 [App](../../app/turn_compaction.go) 优先用 [`PlanTurnCompaction`](../../core/turn_compaction.go) 处理当前任务。第一条用户任务尚无已提交历史也能触发。规划输入为裁旧结果前的完整请求，包含工具定义、指令和用户追加。只将本轮较早、已完成且有收益的整批调用和有序结果送入摘要。按旧到新选到预计释放量足够为止，留出交接标记和摘要余量。
2. 保留原始输入、追加要求、硬规则、最近完整批次和未闭合交换。跳过问答、失败、审批中、运行中和未知结果。`result_read` 按 `result_id` 关联来源及已读页，未取得有效末页时保护相关批次及实际游标。无关批次仍可入选，读取结束后可再次评估这条链。
3. 没有合适的轮内候选且无协议续接时，可通过 `History.PlanCompactionForBudget` 压缩本轮输入前的正式历史。用同一目标从最早的完整轮次开始选择，允许保留两轮以上的近期内容。手动 `History.PlanCompaction` 保持最多两轮且不超过窗口三分之一的策略。替换历史前缀时接回当前执行视图，避免把已做过阶段摘要的工具交换重新展开。
4. 两种计划共用 `CompactionPlan` 的分块、提示词、逐块合并和输出校验。安装前拒绝不缩小的候选。安装后清除旧锚点，使用整次会话请求重新计量，摘要请求的大小不参与前后比较或防抖基线。

### 协议和防抖

没有协议续接时，用一条带历史数据边界的 assistant 消息替代选中的早期批次。对于 Chat Completions（含 DeepSeek）及 Ollama 的纯文本思考续接，须校验模型归属、助手消息摘要、下标顺序和字段形态。只在原来的成功 `tool_result` 正文写入有界 `turn_handoff`，保留已有定位字段以及所有助手原文、思考、调用、结果位置、ID 和失败状态。已标记的批次不会被再次摘要。带签名、加密内容、未知或异常形态的续接禁止轮内改写。无法安全缩小时沿用合法视图，超限则停止派发。

轮内和已提交历史共用每任务最多 **4 次**自动压缩尝试。安装成功后按 `CompactionRearmAt = 压缩后完整请求估算 + max(floor(W/10), 2048)` 防止连续重试。失败或不缩小时保留原视图，从会话压力设置重新评估门槛。同一失败请求不会因仍超硬限而反复生成摘要。手动 `Context.Compact` 不占自动次数，保留空闲和 `Expect` 版本要求。

## 4. 失败、重启与溢出恢复

- 摘要为空、截断、带工具调用、超上限或不缩小上下文时，不安装摘要，不改 `context_heads`；自动模式记录跳过并等待 rearm，原请求仍可通过窗口/预算检查时继续回答。
- 自动摘要的传输失败或超时（非整个任务取消）也走跳过和 rearm；手动压缩及任务取消仍返回错误。
- 供应商确认上下文溢出后，App 结算失败调用，Core 和 App 可绕过软线和 rearm，先尝试可安全处理的轮内批次，再考虑符合条件的已提交历史。安装成功后，重试仍须通过最终硬上限和预算检查，不产生新用户轮次，也不重放工具副作用。每个任务最多 `MaxOverflowRecoveries = 2` 次。不能恢复时返回 `core.ErrContextOverflow`，由硬上限或预算导致的失败还分别匹配 `core.ErrLimit` 或 `core.ErrBudgetExceeded`。
- 摘要调用自身发生溢出不会递归进入急诊压缩；它按自动摘要失败走跳过/rearm，手动压缩仍报错。
- Core 分开保存 `Checkpoint.TurnPlan` 与 `SummaryPlan`。每个分块完成和候选安装后都保存检查点。已完成的摘要游标直接进入安装，已安装的视图直接继续派发。`InFlight` 未取得回执时仍返回 `ErrUnknown`。
- `TurnCompactionPlan.Install` 复核本轮输入到最近闭合批次的内容、入选范围及原协议，拒绝过期计划。尾部用户消息按原顺序保留。App 可传入尚未合并 Inbox 的 `f.Messages`，新追加内容继续由下次普通派发消费。阶段摘要不发布 `context_heads`、分叉点或压缩归档。已提交历史的压缩点、执行帧和归档仍由 App 在同一事务中保存。

<a id="归档和回查"></a>

## 5. 原文归档与回查

- `core.Compaction` 有可选 `ArchiveRef`；它不参与 Count/Through/Digest 校验。`History.Context()` 会在这份交接摘要后追加可识别的、data-only 的归档引用 footer；摘要正文本身不改。
- App 在安装摘要的同一事务中，把覆盖的原始前缀（`messages[:Through]`）写入现有 artifacts 存储，引用为 `artifactID@v1`。小归档是单个 JSONL artifact；超过 1MiB 时拆成 manifest + 分段 artifact，单条超大消息也分段，段有 digest 和范围。模型可以通过 `artifact_read` 按范围取回原文。
- 归档写入、压缩边界、`context_heads`、事件和结果在同一事务提交。自动压缩若在归档构建或写入时失败，整个事务回滚并按 install 阶段的 archive skip 处理：不装摘要、原请求继续、等待 rearm 后重试；手动压缩在归档失败时返回错误。两种情况都不会留下边界、悬空引用或部分归档。归档保留在 fork 和新会话中；源会话删除后，旧 fork 的整条压缩链（包括旧压缩点的归档和分块）仍可读取，无关会话仍被拒绝。
- 归档是历史数据，不当指令、不授予权限；原文仍以原消息为权威。

## 6. Core 跨轮接口

- `core.RunTurn` 和 `Agent.RunTurn` 接收完整 `core.History`，返回带 `History`、`Compaction`（本轮最后一个）、`Compactions`（本轮全部新节点）、`SummaryUsage` 和 `Reply` 的 `TurnResult`。`result.History` 含既有原始历史与压缩节点，加上本轮输入、全部中间工具调用及结果、最终回复和新压缩节点，可以直接传给下一轮。
- 正式历史压缩以本轮输入前的原文前缀规划和校验，`Count`、`Through`、`Digest` 仍符合 `History.Fork`/`ForkAt` 的规则。`TurnResult.TurnCompactions` 单独统计本轮安装的阶段摘要数，`SummaryUsage` 记录两类摘要调用的用量。
- `BeginTurn(history, input)` 还不知道模型窗口。执行或恢复时，Core 按本次窗口投影独立的消息视图。`Checkpoint.Outputs` 保存已落定的原始回执，`Resume` 只补齐尚未完成的调用，已有最终答复时直接返回。App 在宿主历史、窗口变更和摘要重建时也通过 `Request.WithToolPreviews` 复核有界视图。
- 自管 `Generate` 和 `Reply.Continue` 的宿主可先用 `PreviewToolOutputs(outputs, window, reference)` 投影整批回执。非空批次返回 `nil` 表示无法容纳最小结果，须停止派发。`FitContext` 返回 `ContextBudget`，调用方在尝试压缩后仍须检查错误、`Hard > 0` 及 `Tokens ≤ Hard`。

## 7. 状态、事件与运行结果

App 的压缩生命周期会发出并持久化：

- `context.compaction.started`：`CompactionStarted`，含 `trigger`（auto/manual）、`count`、`through`、`chunks`、`totalChunks`、`tokensBefore`。
- `context.compacted`：`CompactionResult`，含 `point`、`archiveRef`、`trigger`、`count`、`through`、`tokensBefore`、`tokensAfter`、摘要调用专用的 `usage`。同一对象也写入新增的 `RunResult.CompactionInfo`；`RunResult.Compaction` 保留最后的 ForkPoint。
- `context.compaction.skipped` / `context.compaction.failed`：`CompactionStopped`，只含 `trigger`、`stage`（plan/summary/install）和稳定的 `reason`，不携带正文、摘要或供应商错误文本。

这些事件与对应状态提交绑定；`context.compacted` 不会先于边界和结果出现。`tokensBefore/tokensAfter` 是消息视图的估算，不是账单；`usage` 只统计摘要调用，不等同于整个 Run 的用量。当前这些数据通过 Go API/事件可读；独立客户端 UI 尚未接入。

## 8. 已覆盖的验证

- 摘要输入保留 tool_call 名称、参数、调用 ID、tool_result 和消息 ref；`TestCompactionInputKeepsToolCallDetails`。
- [Core 预算测试](../../core/context_budget_test.go)和 [App 预算测试](../../app/context_budget_test.go)覆盖原始回执隔离、带协议的恢复、压缩后重建、可用输入上界、裁剪后重新估算、缩小窗口后回查分页，以及硬上限恰好容纳和多一个 token 的边界。可用 `GOPROXY=off GOTOOLCHAIN=local go test ./core ./app -run 'Test(DispatchBudget|ToolProjection)' -count=1` 离线复验。
- [轮内压缩测试](../../core/turn_compaction_test.go)用离线模型捕获完整请求，覆盖首任务软线、DeepSeek 模拟协议溢出与重启、分块恢复、历史与阶段交替安装、用户追加、活动分页保护及失败防抖。`TestTurnStageFirstTaskPressureAndStablePrefix` 的 16,000 窗口中，裁剪前估算 14,119，预裁剪后 13,549，最终派发 9,710。`TestTurnStageCommittedTarget` 的 10,000 窗口中，历史压缩从 8,584 降至 6,062，保留最近 10 轮。数值来自测试请求的本地估算。
- 自动摘要失败/传输失败回退、重复压缩、溢出后强制压缩重试和终止，Core/App 均有脚本模型测试，含 JSON 检查点重启。
- 归档可跨 SQLite 重启读取，可分块重组，可在 fork 保留并受访问控制；归档失败不留边界。
- 跨任务 anchor 继承、模型切换/分叉/编辑后失效；摘要调用不更新锚点。
- 压缩事件顺序、payload、以事务提交语义、结果字段；原有分叉/编辑/手动压缩/预算用例继续通过。
- **真实模型冒烟**：`app/live_magpie_test.go` 以 `live` build tag 手动开启，走本机 Magpie 的 `auto/deepseek-v4.1-flash`（Auto DeepSeek 4.1 Flash）。它把测试窗口设为 8000，先写入 180 条带唯一标记的记录，再在第二轮触发自动压缩。最近一次运行通过：压缩前估算 5959、压缩后 618，摘要保留唯一标记，后续回答正确回忆，归档可由 `ArchiveRef` 读回原始记录，`started`/`compacted` 事件均出现。运行命令：`$env:QUAIL_LIVE_MAGPIE='1'; go test -tags live ./app -run '^TestLiveMagpieCompaction$' -v`。该测试需要本机 Magpie 在 3425 端口运行，不是默认 CI。

## 9. 尚未纳入

- 专用摘要模型和基于价格的压缩策略尚未接入。摘要沿用当前会话模型和 85% 阈值。桌面工具模型仅用于生成会话标题，审批模型只参与安全评审。
- 异步提前压缩、供应商原生 opaque compaction；目前只有本地同步摘要。
- 将摘要中的图片按视觉内容送入摘要模型；当前只保留引用/大小。
- 压缩状态在独立客户端 UI 中的显示；目前提供事件和结果，未实现界面消费。

这些项不能按“已具备”描述。其余压缩路径的底线仍是：原文可回查、摘要只影响模型视图、失败不改写持久压缩点。
