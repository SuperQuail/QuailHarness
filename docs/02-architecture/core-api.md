# Core Go API · 用已有消息运行一轮

[完整入门程序](../../core/README.md) · [模型协议](core-models.md) · [历史与恢复测试](../../core/turn_test.go) · [App 托管会话](app-runtime.md)

<a id="basics"></a>

## 自有历史

只需导入 `github.com/superquail/quailharness/core`。已有聊天表的应用自行验证用户、读取有序消息并选择上下文。可以只调用 `core.Generate`，也可以让 `core.RunTurn` 处理一轮。两者都无需会话 ID、数据库或后台服务。

```go
func next(ctx context.Context, model core.LanguageModel, history core.History, text string) (core.History, error) {
    result, err := core.RunTurn(ctx, model, history, core.Message{Text: text})
    if err != nil {
        return core.History{}, err
    }
    return result.History, nil
}
```

`core.RunTurn` 与 `Agent.RunTurn` 都接收完整 `core.History`，并返回可直接用于下一轮的 `result.History`。它保留此前的原始消息和压缩节点，并接上本轮输入、全部中间工具调用及结果、最终助手回复，以及本轮新增的压缩节点。输入角色省略时默认 `user`。消息 ID、去重键、版本比较和事务由宿主处理；新增消息的 ID 在调用下一轮前写入即可。模型执行期间不持有历史写事务。需要访问模型返回的用量等信息时读取 `result.Reply`；`result.Compaction` 和 `result.Compactions` 仅记录已提交历史的新压缩点。`result.TurnCompactions` 统计当前任务安装的阶段摘要数，`result.SummaryUsage` 包含两类摘要调用的用量。仅正式历史压缩按本轮输入前的原文计算 `Count`、`Through` 和 `Digest`，可直接用于 `History.Fork` 与 `ForkAt`。使用工具时通过 `core.NewAgent(core.AgentConfig{Model: model, Tools: registry})` 构造单 Agent，调用其 `RunTurn`，按需配置授权与执行器。

<a id="types"></a>

## 工具定义与能力

独立 Agent 使用 `core/toolset`。`core.SupportsTools(model)` 优先读取 `SupportsTools() bool`，其次检查 `Capabilities() []string` 中的 `tools`。普通 `LanguageModel` 没有声明时保留工具支持。

`core.DefineTool(name, description, schema, rules)` 为对象 Schema 加入审批超时并生成版本，不注册或授权。`core.ToolRules.Check` 负责补充字段校验，`IntegerFields` 声明模型提议允许转换的十进制整数字段。校验规则只随进程内定义传递，恢复时须从可信目录按精确版本取回。App 会话使用 [`app/toolset`](core-toolsets.md) 和 `app.ValidateToolArgs`。

## 上下文与历史分支

`core.History.Context()` 展示归档引用时默认使用通用标签。宿主可按当前权限设置仅供展示的 `Compaction.ArchiveLabel`，该字段不参与持久化。

`core.History{Messages: messages}` 是宿主传入的有序快照。操作返回独立结果。宿主保存完整消息和有序的 `Compactions`，不要把压缩后的请求文本覆盖到聊天表。

| 操作 | 结果 |
| --- | --- |
| `core.Assemble(messages, input)` | 拷贝历史并接上输入，供构造模型请求使用 |
| `h.Clone()` | 复制消息、内容片段和压缩记录，避免共享可变切片 |
| `h.Append(delta...)` | 带原有压缩记录的新历史 |
| `h.Window(n)` | 最近 n 个用户轮次及其工具交换，保留窗口前的系统和开发者指令 |
| `h.Compact(ctx, model, id)` | 用无工具请求生成交接摘要，返回带新压缩点的历史。没有新增内容可复用上次摘要 |
| `h.Context()` | 校验历史前缀，组合系统与开发者消息、助手交接摘要及未覆盖的原始消息。原文仍在 Messages |
| `h.ForkAt(i)` | 保留从开头到下标 i（从零开始，含该条）的消息，适用于无 ID 历史 |
| `h.Fork(point)` | 按完整消息修订点或压缩点返回分叉快照，宿主决定是否保存为新会话 |

`h.PlanCompaction(id, window)` 提供可保存的分段计划。每次发送 `plan.Request()`，成功后调用 `plan.Accept(reply)`，直到 `plan.Done()`。宿主只在所有分段成功后通过 `h.WithSummary(id, plan.Mark.Through, plan.Mark.Summary)` 绑定可信摘要。`Count` 是分叉时原历史长度，`Through` 是摘要覆盖的前缀长度，`Digest` 校验原始历史。自动调用见[压缩判据](../03-runtime/context.md#compaction)。

例如在第二条消息后压缩一次，再追加第三条消息。在第二条消息处分叉时不含随后创建的压缩。按 `h.Compactions[0].Point` 分叉时包含该次压缩。在第三条消息处分叉也会继承它。前缀被改写后，失效的压缩记录会导致 `core.ErrConflict`。宿主应从最后一个有效节点重算。

### 自管派发与轮内压缩

`Agent.RunTurn` 和 `Agent.Resume` 已接入[共享规划器](../03-runtime/compaction.md#预算)。直接管理模型调用的宿主可按下列顺序处理。

1. 在 `core.FitContext(&req, model, window, anchor, fit)` 前保留有界的完整请求 `full`。`ContextBudget.Before` 给出裁旧结果前的输入压力，`Target` 是受输出预留限制的 5/8 窗口目标，`Tokens` 与 `Hard` 用于最终准入。`Calibrated` 只在最终测量确实采用有效 `ContextAnchor` 时为真。可靠上界优先，改写旧工具结果或请求短于锚点时不会沿用校准标志。不能用 `Tokens` 与 `Estimate` 是否相等推断来源。传入原模型和协议，保持检测到的模型归属。
2. 仅在工具回执已落定时调用 `core.PlanTurnCompaction(full, inputIndex, window, budget, forced)`。`inputIndex` 指向视图中当前任务的原始 user 消息，`forced` 仅用于供应商确认溢出。`core.ErrNotFound` 表示当前没有适合的轮内候选。协议无法安全改写时返回 `core.ErrDenied`。无协议续接且有可压缩旧历史时，可改用 `h.PlanCompactionForBudget(id, window, budget)`。
3. 单独保存 `core.TurnCompactionPlan`，用 `p.Summary.Request()`、`p.Summary.Accept(reply)` 和 `p.Summary.Done()` 推进。每个摘要请求也要检查硬上限。完成后调用 `view, err := p.Install(messages, protocol)`，保留原始历史和续接状态。允许尾部新增用户要求，未消费的 Inbox 可在下一次组装时加入。校验失败或不缩小时保留原视图。成功后用新视图、原指令和工具重新拟合，不复用旧锚点。不得把 `p.Summary.Mark` 写入正式历史。

## 断点恢复

```go
func start(ctx context.Context, agent *core.Agent, history core.History, input core.Message,
    save core.SaveCheckpoint) (core.TurnResult, error) {
    cp, err := core.BeginTurn(history, input)
    if err != nil {
        return core.TurnResult{}, err
    }
    return agent.Resume(ctx, cp, save)
}
```

- `core.BeginTurn(history, input)` 校验并接收完整 `History`。`core.Checkpoint` 保存本轮执行位置、原历史与当前模型视图、模型续接数据、工具提案和回执。`TurnPlan` 与 `SummaryPlan` 分别记录阶段摘要和正式历史摘要的进度，两者互斥。`TurnCompactions` 记录已安装的阶段摘要数。它可能包含正文及敏感参数。仅从受信任的宿主存储恢复，按用户和请求隔离，避免并发恢复同一任务。
- `save` 的签名为 `func(core.Checkpoint) error`。宿主可用 JSON 编码并原子替换最新快照。模型或工具派发前保存执行中状态，拿到回执后再次保存。保存失败会停止后续执行。传入 nil 时不持久化。
- 重启后加载最近一次成功保存的快照，重新装配当前模型、工具与策略，调用 `agent.Resume(ctx, cp, save)`。已完成的工具和最终答复可复用。审批未通过时尚未派发，更新授权后可从待处理提案继续。仅有派发记录时返回 `core.ErrUnknown`，先核实外部结果，不能盲目重放。
- `agent.Resume` 成功时也返回完整的 `result.History`（含原历史、本轮全部原文与本轮新增压缩节点），后续可直接用于下一轮；压缩摘要的既有语义不变。运行检查点与历史压缩点用途不同。恢复出最终答复后，宿主仍需按请求键幂等地保存这份历史快照。需要内置运行账本、子任务、审批和持久化时可选用 [App](../../app/README.md)。

类型定义见 [消息与工具](../../core/types.go)、[历史](../../core/history.go)、[单轮与检查点](../../core/turn.go) 和 [模型](../../core/model.go)。

## 工具授权与 review 判决

`core.AuthorizeTool` 检查访问模式、内置路径、命令参数和 Runner 能力。`auto_approve` 通过硬校验后，默认返回 `core.VerdictReview`（`"review"`）。宿主 `Authorizer` 可额外要求人工确认或拒绝，不能放宽基线。App 对受限的内置调度和本地读取使用程序规则处理 `review`，其余交独立 Reviewer。宿主显式 `ask` 始终先由用户决定，批准一次后仍需完成适用的自动审批。

工作区只读允许读取，禁止写入和命令。工作区读写允许区内读写，`exec_command` 与 `job_input` 另需 Runner 实现 `core.WorkspaceCommandRunner`。`CheckWorkspaceCommand` 只预检，不启动进程。`allow` 表示沙箱内执行，`deny` 表示禁止。只有 `exec_command` 可返回 `ask`，等待单条前台命令的沙箱外确认。`job_input` 仅可发给同一沙箱会话内的 `tty` 作业。完全权限仍受硬限制约束。

单独运行 `core.Agent` 时，遇到 `review` 返回 `core.ErrReviewRequired`，不会自行放行，由宿主接入自己的 Reviewer。遇到人工 `ask` 仍返回 `core.ErrApprovalRequired`。

`exec_command` 与 `job_input` 在 `auto_approve` 与 `full_access` 的 Agent 工具集中提供，工作区读写另需 Runner 具备 `core.WorkspaceCommandRunner` 能力。命令始终要求 Runner，自动审批不需要宿主先安装 `Authorizer`。`core.CommandToolForMode` 只在工作区读写且支持预检时提供 `sandbox_permissions` 和 `justification`。自动审批与完全权限的本地命令默认不强制沙箱。参数和脚本可按宿主权限访问工作区外的路径。内置文件路径和 `cwd` 仍须相对工作区，显式 `local.Config.Sandbox` 和硬策略仍生效。App 托管运行的人工决定与评审流程见[审批评审](../03-runtime/approval-review.md)。

<a id="automatic-read"></a>

### 受限的本地读取

- `core.AutomaticRead(call)` 校验内置工具版本、参数和相对路径，只判断是否为免 AI 评审的候选，不访问文件系统。仅限 `read_file`、`read_image`、`list_dir`、`grep`、`glob`。
- `core.RunAutomaticRead(ctx, root, workspace, call, excluded...)` 执行候选调用。签名和宿主保留路径与 `core.RunLocalToolExcept` 相同。传入 `workspace` 时会核对根目录身份。App 默认内置执行器直接调用它，使用 `local.Runner` 时由宿主设置 `core.ToolContext.AutomaticRead`，由 Runner 在实际工作区调用它。模型参数不能设置该字段。
- 直接读取和递归搜索共享路径规则。显式指定 `.env`、`.ssh`、`.git`、`.agents`、密钥等敏感目标不符合免审条件。递归搜索跳过这些条目。执行时逐级核对目录和打开的文件身份，拒绝符号链接、Windows 重解析点和有多个硬链接的文件。规则按路径与文件身份判断，不扫描普通源码中可能嵌入的密钥。
