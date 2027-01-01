# App 托管运行库

导入 `github.com/superquail/quailharness/app`。App 管理会话身份、历史、请求键、权限、任务和恢复。只需要用自己的消息执行一轮时，直接使用 [Core](../core/README.md)。

## 打开并恢复会话

```go
package main

import (
    "context"
    "fmt"
    "log"

    "github.com/superquail/quailharness/app"
)

func main() {
    ctx := context.Background()
    if err := chat(ctx); err != nil {
        log.Fatal(err)
    }
}

func chat(ctx context.Context) error {
    e, err := app.Open(ctx, app.Config{DataDir: "./quail", ModelID: "mock/demo"})
    if err != nil { return err }
    defer e.Close()
    s, err := e.Session(ctx, "support-42")
    if err != nil { return err }
    result, err := s.Chat(ctx, "你好", app.Key("support-42/message-1"))
    if err != nil { return err }
    fmt.Println(result.RunID, result.State, result.Text)
    return nil
}
```

同一条请求重试时保留原键和输入。新消息使用新键。重新打开同一目录后可用 `e.Runs().ByKey` 和 `e.Runs().Result` 找回运行。需要审批或等待输入时先检查状态。已派发但没有回执的操作按未知结果处理，核对后再决定是否继续。

**停止和续聊。** 运行中用 `e.Runs().Append` 追加。`e.Runs().Cancel` 提交停止请求，用 `e.Runs().Wait` 确认终态。确认 `Cancelled` 后，在原会话用 `s.Send` 开启新运行。单独停止子 Agent 用 `e.Agents().Interrupt`，仅当 `AgentActivity.CanContinue` 为真时，才可用 `s.ContinueAgent` 创建新任务和实例。详见[子 Agent 的停止和续聊](../docs/02-architecture/app-runtime.md#子-agent-的停止和续聊)。

## 接入本地 Runner 执行命令

宿主通过 `app.WithRunner(r)` 或 `app.Config.Runner` 注入 [本地 Runner](../runner/local/README.md#宿主接入)。退出时先关 Engine，再关 Runner。

- **权限**　只读禁止 `exec_command` 与 `job_input`。工作区读写只在 Runner 实现 `core.WorkspaceCommandRunner` 时提供命令：预检允许的命令在文件沙箱内执行，可识别的沙箱外目标或显式 `sandbox_permissions: "require_escalated"` 加 `justification` 会在执行前转人工审批，复用 Pending → `AllowOnce` / `Deny`。`AllowOnce` 只批准这一条前台命令以宿主当前用户运行一次，不写入会话、不能后台或转 TTY，换引擎后未消费的批准失效。
- **自动审批**与完全权限的执行范围相同。本地命令默认不强制沙箱，参数和脚本可访问工作区外的路径。内置文件工具和 `cwd` 仍限工作区相对路径。显式 `local.Config.Sandbox` 和硬策略仍生效。受限的内置调度和普通工作区读取由 App 直接校验，其他操作逐次交独立 Reviewer 评审。详见[审批评审](../docs/03-runtime/approval-review.md)。
- **目录**　默认使用单一根目录。启用下方的工作树模式后，App 从 Runner 取得主目录，并为隔离任务绑定独立目录和租约。
- **工具**　以下托管示例导入 `github.com/superquail/quailharness/app/toolset`。`toolset.Coding()` 提供文件与命令工具。加入 `toolset.Jobs` 后，命令可以转入后台、读取增量输出、接收终端输入和停止。工作台可用[会话策略](../docs/02-architecture/app-api.md#工作台会话策略)统一设置模型、角色、工具和权限上限。
- **恢复**　App 持久化作业归属和结果。宿主退出后，无法确认的作业进入 `Unknown`。App 不会自动重跑它们。参见[后台作业与续接](../docs/02-architecture/core-effects.md#jobs)。

## 多 Agent 并行写入

宿主提供已有提交的 Git 主工作树根目录 `root`、模型 `model` 和授权策略 `policy`。下面的示例让两个角色分别修改同一份提交。两个角色使用宿主模型，宿主也可以通过 `Config.Models` 和每个 `Delegate.ModelID` 分别选择模型。

```go
r, err := local.New(local.Config{Root: root, Worktrees: true})
if err != nil { return err }
defer r.Close()
e, err := app.Open(ctx, app.Config{
    Model: model, Runner: r, Policy: policy, Mode: core.WorkspaceWrite,
    Toolset: toolset.Editor().With(toolset.Delegation), MaxParallel: 2,
})
if err != nil { return err }
defer e.Close()
s, err := e.Sessions().Create(ctx, app.SessionConfig{Delegates: []app.Delegate{
    {Name: "developer", When: "实现独立功能并写测试"},
    {Name: "lead", When: "处理并发和跨模块约束"},
}})
if err != nil { return err }
run, err := s.Send(ctx, "并行开发并汇总两个结果",
    app.DelegateTo("developer", "实现重试配置与单元测试"),
    app.DelegateTo("lead", "实现并发请求的取消传播"))
if err != nil { return err }
```

调用 `e.Agents().List(ctx, run.TaskID)` 查看每个 `Child.Workspace` 和 `BaseCommit`。任务结束后，`ChildResult` 也会保留这两个字段。通过 `r.WorkspaceRoot(ctx, child.Workspace)` 复核目录后再打开。审批由宿主使用现有接口处理。

`Worktrees` 默认关闭。开启后，可写子任务从第一项起分配工作树，主目录里的未提交文件不随派发复制（显式设置 `InheritBaseline` 后改由 B0 基线重放，见下节）。调查可用只读角色或 `SpawnOptions{Isolation: "read_only"}`。建树失败会拒绝该项委派。内置文件工具会排除工作树池和 Git 元数据。主目录的 Shell 在这个模式下关闭，子目录命令强制使用系统沙箱。工作树与分支保留给用户检查，结束任务不会自动提交、合并或删除。详见[工作树规则](../docs/05-workspace/worktrees.md#local-worktrees)。

## 文件检查点、撤销与重做

文件检查点默认关闭。给本地 Runner 设置位于工作区之外的 `StateDir` 才会启用，其余行为不变；`Copies` 是另一种隔离方式，必须同时设置 `StateDir` 且不能与 `Worktrees` 并用。

```go
r, err := local.New(local.Config{Root: root, StateDir: filepath.Join(dataDir, "state")})
if err != nil { return err }
defer r.Close()

req := app.RollbackRequest{SessionID: s.ID, TaskID: run.TaskID}
sets, err := e.ChangeSets(ctx, req)                     // 列出该任务可撤销的变更集
if err != nil { return err }
if len(sets) == 0 { return nil }                        // 没有可撤销的改动
result, err := e.Rollback(ctx, req, decide, model)      // decide 返回 false 即取消，不改文件
result, err = e.Redo(ctx, app.RollbackRequest{SessionID: s.ID, RollbackID: result.ID}, decide, model)
```

- **两种检查点**　`e.Context().Checkpoint(ctx, taskID)` 是运行库执行检查点（运行位置与摘要，不含文件），供故障恢复时核对执行位置。文件检查点由 `local.Runner` 保存工作区文件，两者互不替代。
- **请求范围**　`SessionID`、`RunID`、`TaskID`、`ChangeSetID`、`Workspace` 按交集过滤；权限沿用会话范围与只读判定，回退前对每个待改文件再走一次工具授权，只接受 `allow`。`decide` 为 nil 或返回 false 时结果是 `Cancelled`，不改动任何文件。
- **AI 冲突处理**　只有三方比较出现冲突时才需要 `model`，且不做降级：影响权限或文件类型的冲突、非文本内容、超限文件与模型输出不合格都会让整次回退失败，工作区不变。桌面宿主用 `desktop.RollbackWithConflicts` 提供「自动处理 / 取消回退」两个按钮；`{"ok":true}` 只表示主机收到了选择，回退是否完成以返回值为准。
- **B0 继承基线**　`app.Config{InheritBaseline: &local.BaselineOptions{...}}` 让首个隔离委派固定源工作区的未提交改动，兄弟任务重放同一份；秘密文件始终不继承，采集与重放都需要仓库外的 `StateDir`。
- **整目录快照**　`e.SaveFileCheckpoint`、`e.FileCheckpoints`、`e.PreviewFileRestore`、`e.RestoreFileCheckpoint` 保存并整体恢复一个工作区。恢复会覆盖与任务无关的改动，所以必须先预演、回传预演得到的 `Current`，恢复前自动留一条 `before_restore` 备份；它不进入回退/重做记录链。
- **只读 Git**　`app.WithGitTools()` 为模型加入只读的 `git_status` 与 `git_diff`；宿主另可调用 `e.GitStatus`、`e.GitDiff`、`e.ChildGitDiff`、`e.GitLog`、`e.GitBranches`。不提交、不改索引。

规则、存储布局、模型协议与未支持边界见[文件检查点、回退与重做](../docs/05-workspace/checkpoints.md)。

## 内置桌面宿主的单次审批

仓库内的桌面宿主通过 `internal/desktop` 复用人工审批页。先用 `s.Send` 派发任务，再调用 `desktop.WaitWithApprovals` 等待同一次运行。

```go
run, err := s.Send(ctx, "把报告写到工作区外", app.Key("support-42/message-2"))
if err != nil { return err }
result, err := desktop.WaitWithApprovals(ctx, e, run.ID, assets, open)
```

- `assets` 是构建时嵌入的可信 `dist` 资源（`index.html`、`app.js`、`app.css`），不要用 Agent 可写的目录；`open` 负责立刻打开传入的本机回环 URL，该 URL 带一次性令牌，不要外传，也不要用非本机地址。
- 工作区读写的沙箱外命令和 Reviewer 返回 `ask` 后生成的待审请求共用此页。后者通过 `ReviewID` 关联原评审，`Arguments` 展示原参数，`Risk` 展示风险和理由。等待输入时交由宿主处理。
- 宿主显式 `ask` 获批后，需 AI 评审的操作仍要评审。若 AI 返回 `ask`，须重新决定。此时 `AllowOnce` 只放行原请求一次，不再评审。`Deny` 终止调用。审批前不执行，AI 明确拒绝、评审故障和硬策略拒绝均不转人工。
- 同一决定不能重复提交。返回非零回执也可能伴随执行错误。会话列表和审批收件箱由宿主实现。

## 第三批已实现的能力

- **删除预览**　`e.PreviewDelete(ctx, ids)` 返回固定清单与一次性令牌。用户手动删除时，只有 `Running` 为真的任务需要弹窗。空闲会话用 `e.ConfirmDelete`，仍需要收尾的 `CanStop` 项用 `e.ConfirmDeleteStopping`，可核实无活动工作的 `CanDiscard` 项可用 `e.ConfirmDeleteIncludingUnconfirmed`。只处理用户选中的会话，复核创建标记、版本、任务归属和停止结果。重复提交返回原结果。
- **流式订阅**　打开会话从 `s.DisplayTimelinePage(ctx, "", 100)` 的最新页读取 `Snapshot`。单独查询状态用 `s.RunSnapshot(ctx)`。`e.WatchRun(ctx, runID, after, emit)` 先补读 `after` 之后的持久事件再跟随运行。预览按 `TurnID` 替换，断开不影响运行。根任务、子任务详情授权和重连语义见[运行快照与续订](../docs/02-architecture/app-api.md#运行快照与续订)。
- **全局 Bot**　`app/bot` 用 `bot.Open(ctx, bot.Config{...})` 打开，提供 `Send`、`Control`、`List`、`History`、`PreviewDelete`；`Send` 接受 `@工作区 任务` 多行派发，也接受按派发编号的文字控制（`给 02 追加 …`、`停止 02`、`接手 02`、`02 的进度`）。派发给工作区时由 `e.StartBotSession(ctx, app.BotSession{...})` 新建会话和首个运行，按 `item_id` 去重。
- **项目与工作区登记**　`app/workbench` 的 `Manager` 负责真实路径与目录身份、仓库身份和每工作区独立的引擎与 Runner，状态在 `<DataDir>/workspaces/<id>`。
- **远端**　`runner/ssh` 是调度机侧适配器，`cmd/qh-runner`（仅 Linux）是节点侧服务。

启动入口、开关、部署步骤与未交付边界见[第三批试用指南](../docs/02-architecture/phase-3-usage.md)。

## 接入模型

`app.BuiltinProviders()` 从提供商适配器注册表返回 16 个连接模板。ChatGPT Subscription 使用独立的 SIWC 登录，普通 OpenAI 连接使用 API Key。使用 `e.Models().SaveProvider(ctx, app.Provider{Preset: "magpie"})` 可登记本机网关。模型发现、选择、凭据与绑定见[内置提供商与 Magpie](../docs/02-architecture/app-providers.md)。

## 上下文压缩

App 复用 Core 的 [85% 自动压缩与滚动摘要](../docs/03-runtime/context.md#compaction)，在模型派发前检查窗口和预算。`e.Context().Summary(ctx, s.ID)` 读取当前摘要和覆盖范围，`s.Messages` 始终读取原文。显式压缩通过 `e.Context().Compact(ctx, s.ID, app.Expect(s.Version))` 发起，成功后重新获取会话版本。

## 选择数据所有者

- `app.New(model)` 使用进程内存。设置 `DataDir` 后，同机多个 Engine 可以共享[本地会话](../docs/02-architecture/local-sessions.md)。正文按项目追加到 JSONL，SQLite WAL 保存索引、提供商配置与运行状态。每个引擎默认 1 个写连接，最多 4 个读连接，可用 `Config.SQLiteReaders` 调整读池。
- `app.OpenSQL` 包装宿主已有的连接池，再通过 `app.WithStore` 注入。自定义 `app.Store` 和连接池由宿主负责关闭。Ent 实体及事务只在 App 内部使用。
- `app.WithSessionSource` 解析已有会话配置，`app.WithHistory` 接入外部历史。宿主校验访问权，按消息 ID 幂等追加本轮增量。执行帧、审批、用量和回执由运行库管理，可能含输入和工具结果，应按敏感数据保护。

[托管接口](../docs/02-architecture/app-runtime.md) · [公开包重启测试](persistent_host_test.go) · [存储字典](../docs/02-architecture/core-schema.md) · [产品层规划](../docs/02-architecture/app-api.md)

在仓库根目录执行 `go test ./app -run '^Example' -v` 可运行托管示例。
