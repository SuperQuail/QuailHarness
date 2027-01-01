# App 会话修订、来源授权和执行租约

[Core API](core-api.md) · [用量与任务](core-ledger.md) · [执行与扩展](core-effects.md) · [数据字典](core-schema.md#current-storage)

已有会话可直接调用下列方法。需要持久化时，用 `app.Open(ctx, app.Config{DataDir: dir, Model: model})` 创建 Engine。所有代码块按顺序合并到同一个 Go 文件即可编译。

## 修改一条用户消息

先通过 `session.Messages` 取得原消息。修改时传入该消息自己的修订号。会话必须空闲，消息必须是 App 管理的纯文本用户输入。版本冲突返回 `core.ErrConflict`，正在运行返回 `core.ErrBusy`。外部历史应通过宿主的历史服务编辑。

```go
package examples

import (
    "context"
    "fmt"

    "github.com/superquail/quailharness/app"
    "github.com/superquail/quailharness/core"
    "github.com/superquail/quailharness/app/toolset"
)

func revise(ctx context.Context, e *app.Engine, s *app.Session, replacement string) (app.Receipt, error) {
    page, err := s.Messages(ctx, app.Page{Limit: 1})
    if err != nil { return app.Receipt{}, err }
    if len(page.Items) == 0 { return app.Receipt{}, core.ErrNotFound }
    first := page.Items[0]
    return e.EditMessage(ctx, s.ID, first.ID, replacement,
        app.Expect(first.ForkPoint.MessageVersion))
}
```

编辑成功后，回执的 Version 是新修订号。重新读取会话再执行需要会话版本的操作。新一轮使用修订后的历史，已提交运行的输入、费用和已有分叉仍反映当时的内容。旧压缩结果不再适用。SQLite 保留不同修订的 [message_parts](core-schema.md#quail_messages)。

## 将指定版本的资料授权给另一个会话

例如把同一项目中会话 A 的一条消息交给会话 B 复核。授权只开放读取入口。宿主按需把读取结果作为资料传入模型，切勿拼进系统指令。宿主要先验证当前用户有权访问两个会话。

```go
func share(ctx context.Context, e *app.Engine, from, to *app.Session, messageID string) (app.SourceGrant, error) {
    return e.GrantSource(ctx, app.SourceGrant{
        SessionID: to.ID, Kind: "message", Ref: messageID,
        SourceSessionID: from.ID, Purpose: "review",
    })
}

func material(ctx context.Context, e *app.Engine, target, id string) ([]byte, error) {
    grants, err := e.Sources(ctx, target)
    if err != nil { return nil, err }
    for _, grant := range grants {
        if grant.ID == id {
            return e.ReadSource(ctx, target, id, "review")
        }
    }
    return nil, core.ErrNotFound
}

func withdraw(ctx context.Context, e *app.Engine, g app.SourceGrant) error {
    _, err := e.RevokeSource(ctx, g.ID, app.Expect(g.Version))
    return err
}
```

| Kind | Ref 的来源 | 读取结果 |
| --- | --- | --- |
| `message` | `msg.ID`，另传 `SourceSessionID`。跨会话要求同一非空 Scope | 当前修订的文本 |
| `artifact` | `e.Publish` 返回的 `artifact.Ref` | 校验摘要后的原始字节 |
| `memory` | 可见记忆的 ID | 该版本的正文 |

省略 Revision 时绑定当前版本。传入 Revision 时必须与源一致。授权的用途、接收会话及资源可见性在每次读取时复核。源已修改返回 `ErrConflict`，撤销后读取返回 `ErrDenied`。同一接收会话、来源和版本的授权被撤销后不可复用。来源被删除可能返回 `ErrNotFound`。来源许可和撤销记录见 [session_sources](core-schema.md#current-buckets)。

## 查看一次运行的审计记录

`Audit` 查询运行事件的动作与结果。`Decisions` 只返回工具、审批、拒绝委派、预算或模型变更等决策的原因。分别使用各自的 Next 游标翻页，原始工具参数和模型输入不在这两个返回值里。

```go
func history(ctx context.Context, e *app.Engine, runID string) error {
    for _, read := range []func(context.Context, string, app.Page) (app.PageOf[app.AuditEntry], error){
        e.Audit, e.Decisions,
    } {
        page := app.Page{Limit: 50}
        for {
            batch, err := read(ctx, runID, page)
            if err != nil { return err }
            for _, item := range batch.Items {
                fmt.Println(item.Seq, item.Action, item.Outcome, item.Reason)
            }
            if batch.Next == "" { break }
            page.After = batch.Next
        }
    }
    return nil
}
```

## 委派深度和隔离工作区

只读协作可用 `app.New(model, app.WithToolset(toolset.Of(toolset.Delegation)), app.WithMaxDepth(2))`。默认深度为 1，显式传 2 后允许主任务委派子任务，子任务再委派孙任务。每层仍需有委派权限。达到上限后，App 从工具列表移除继续派发的入口。

并行写入有两个入口。本地 Git 仓库可以[开启自动分配工作树](../05-workspace/worktrees.md#local-worktrees)。宿主也可以事先准备独立工作区，并提供实现 `app.WorkspaceRunner` 的执行器。采用后一种方式时，调用方持有实际目录或远端工作树，给 App 传不可混淆的资源 ID、版本及可选 NodeID。主任务要在运行中才能调用 Spawn。下面示例里的 `parent` 取自 `session.Send` 返回的 `run.TaskID`。

```go
func worker(ctx context.Context, model core.LanguageModel, runner app.WorkspaceRunner, policy core.Authorizer, dir string) (*app.Engine, error) {
    return app.Open(ctx, app.Config{
        DataDir: dir, Model: model, Mode: core.WorkspaceWrite,
        Toolset: toolset.Editor().With(toolset.Delegation),
        Runner: runner, Policy: policy, MaxDepth: 2,
    })
}

func dispatch(ctx context.Context, e *app.Engine, parent, workID, revision string) (app.Child, error) {
    return e.Agents().Spawn(ctx, parent, app.SpawnOptions{
        Task: "检查配置并修正拼写错误", Isolation: "isolated",
        Workspace: core.WorkspaceRef{ID: workID, Version: revision},
        Budget: app.Budget{Calls: 4, Seconds: 120},
    })
}

func validate(ctx context.Context, e *app.Engine, tc core.ToolContext) error {
    lease, err := e.Lease(ctx, tc.TaskID)
    if err != nil { return err }
    if lease.ID != tc.LeaseID || lease.Epoch != tc.LeaseEpoch || lease.RevokedAt != nil ||
        lease.ResourceRef != tc.Workspace.ID || lease.ResourceVersion != tc.Workspace.Version {
        return core.ErrDenied
    }
    return nil
}
```

`WorkspaceRunner` 同时实现 `Run(context.Context, core.ToolContext) (json.RawMessage, error)` 和 `ValidateWorkspace(context.Context, core.WorkspaceRef) error`。后者应检查资源的所有权、版本、存活状态及实际隔离。上面的 validate 仅演示如何核对隔离任务的租约身份。执行器在实际操作点还需核对到期时间、节点和权限，并在自身的资源锁内拒绝过期的 Epoch。不能直接把资源 ID 当成文件路径。

- 没有 Runner 或 Policy 时，隔离派发返回 `ErrUnsupported`。已有写租约时重复占用同一节点上的同一资源会返回 `ErrBusy`。结束和重试分别撤销旧租约、签发新租约。启用 `Worktrees` 时由 App 在事务外调用 `WorktreeRunner` 建树。任务结束时保留工作树。相关测试见[本地多 Agent 并发委派](../../app/worktrees_test.go)。
- 省略 Budget 的维度共享父预算。显式设置 Calls、Tokens、MicroUSD 会在接纳时原子预留，子树内的使用从预留中扣除。结束时只释放未使用的部分。Seconds 约束经过时间，后代受祖先截止时间限制。参见[每次调用的费用与预留](core-ledger.md)。
- 委派、租约和预算对应[任务与委派分区](core-schema.md#current-buckets)。可执行测试见[并发预留](../../app/allocation_test.go)、[工作区租约](../../app/leases_test.go)和[消息修订与委派深度](../../app/sources_test.go)。
