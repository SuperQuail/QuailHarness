# App · 配置计价、查账与任务收尾

[返回 Core API](core-api.md) · [模型与用量表](core-schema.md#current-buckets) · [预算设计](../06-observability/usage-budget.md)

只需要整次运行的用量时，读取 `result.Usage` 或 `e.Usage().Summary(ctx, runID)`。要核对某个子任务、失败的模型调用或调价前后的差异，用 `e.UsageRecords`。各次物理派发有独立的记录，父运行总量已经包含子任务。

自动摘要和正式回答共用该次运行的预算，各分段分别计费。手动压缩会创建独立运行，指定 `app.Key` 后可通过 `e.Runs().ByKey(ctx, key)` 定位。没有新增历史时可直接复用已有摘要，无需模型派发。

## 从零验证一笔费用

下面的离线示例可直接放入 `main.go`。它让模型先承诺输入与输出的上界，再返回实际用量。每百万输入 Token 的价格为 500,000 微美元，输出为 2,000,000 微美元。输入 3 个、输出 2 个合计 5.5 微美元，按每次派发向上取整为 6。预留 10，释放 4。

```go
package main

import (
    "context"
    "fmt"

    "github.com/superquail/quailharness/app"
    "github.com/superquail/quailharness/core"
)

type sampleModel struct{}

func usage(input, output int64) core.Usage {
    return core.Usage{InputTokens: &input, OutputTokens: &output}
}

func (sampleModel) EstimateUsage(context.Context, core.Request) (core.Usage, error) {
    return usage(4, 4), nil
}

func (sampleModel) Generate(context.Context, core.Request) (core.Reply, error) {
    return core.Reply{
        Text: "checked",
        RemoteRequestID: "demo-request",
        Usage: usage(3, 2),
    }, nil
}

func run(ctx context.Context) error {
    e, err := app.Open(ctx, app.Config{ModelID: "review", Model: sampleModel{}})
    if err != nil { return err }
    defer e.Close()

    _, err = e.SetPrice(ctx, app.PriceVersion{
        ModelID: "review", Revision: "v1",
        InputMicroUSDPerMillion: 500_000,
        OutputMicroUSDPerMillion: 2_000_000,
    })
    if err != nil { return err }
    s, err := e.Sessions().Create(ctx, app.SessionConfig{
        Budget: app.Budget{MicroUSD: 10, Tokens: 8, Calls: 1, Seconds: 30},
    })
    if err != nil { return err }
    result, err := s.Chat(ctx, "check")
    if err != nil { return err }
    if result.State != "Succeeded" {
        return fmt.Errorf("run %s %s %s", result.RunID, result.State, result.Reason)
    }
    page := app.Page{Limit: 20}
    for {
        rows, err := e.UsageRecords(ctx, result.RunID, page)
        if err != nil { return err }
        for _, item := range rows.Items {
            if item.CostMicroUSD == nil {
                fmt.Println(item.DispatchID, "费用未知")
                continue
            }
            fmt.Println(item.CostSource, item.UnitPriceVersion, *item.CostMicroUSD)
        }
        if rows.Next == "" { break }
        page.After = rows.Next
    }
    fmt.Println("释放的微美元", result.Usage.ReleasedMicroUSD)
    return nil
}

func main() {
    if err := run(context.Background()); err != nil { panic(err) }
}
```

预期输出为 `price_version v1 6` 和 `释放的微美元 4`。换成现有客户端时，只需要实现 `core.LanguageModel`。要在费用或 Token 硬上限下运行，还需实现 `core.UsageEstimator`。调用方将 `DataDir` 加到 `app.Config` 即可在关闭和重开后查账。

## 子任务怎样占用额度

在活跃的父任务上调用 `child, err := e.Agents().Spawn(ctx, parentID, app.SpawnOptions{Task: "核对证据", Budget: app.Budget{Calls: 2}})` 时，App 同时校验当前运行、祖先的剩余额度和同级已占用额度。接纳后，App 在[运行与任务状态](core-schema.md#current-buckets)中维护预算和预留。

例如运行上限 9 次，主模型已发出 1 次，8 个子任务并发申请各 2 次，最多 4 个获准。四个子任务各用 1 次后结束，共释放 4 次。按请求键重试已接纳的派发会返回原实例。预算不足时返回 `core.ErrBudgetExceeded`，拒绝的申请不留下任务和预留。可直接运行[并发预留测试](../../app/allocation_test.go)。

金额、Token 与调用次数分别核算。子任务未设置非零上限的维度共享父池。Seconds 使用各任务及祖先最早的截止时间。任务结束不抹去未确认费用，模型派发的预留仍可处于 `pending_settlement`。工作区与并发写入的限制见[租约用法](core-state.md)。

## 如何配置真实模型

| 接口 | 参数和返回值 | 约定 |
|---|---|---|
| `e.SetPrice(ctx, price)` | `(app.PriceVersion, error)` | `ModelID` 指向引擎可解析的本地模型标识。`Revision` 在同一模型下唯一。重复保存同一版本得到原记录，改动价格或生效时间返回 `ErrConflict`。空标识、空版本或负单价返回 `ErrInvalid` |
| `model.EstimateUsage(ctx, req)` | `(core.Usage, error)` | 获取本次请求的用量上界。不得发送模型请求或执行工具。允许重复估算，实参为独立快照。内置 mock 只承诺费用为零。内置 HTTP 客户端缺少可信上界时返回 `ErrUnsupported` |
| `e.UsageRecords(ctx, runID, page)` | `(app.PageOf[app.UsageRecord], error)` | 按记录创建时间与 ID 升序返回，默认每页 50 条，最多 200 条。找不到运行返回 `ErrNotFound`。无效游标或页大小返回 `ErrInvalid` |

**调价**　`EffectiveAt` 是 `time.Time`，零值表示首次保存时生效。新价格使用新版本。派发时选最后生效的版本，相同生效时间按版本字符串降序打破平局。已经派发的请求保留当时的版本，即使结果稍后才返回。价格仅支持美元，一美元等于一百万微美元。

**已知和未知**　有明确的 `Usage.CostMicroUSD` 且 `UnknownCount == 0` 时，`CostSource` 为 `provider`。价格表适用于供应商缺少费用但输入、输出两个计数都已知的情况，来源为 `price_version`。其他情况保留 `unknown`。已知零值要传非空指针。缺少账单时保留原预留，`Billable == nil` 表示尚未确认。图像、分时缓存等额外计价项由客户端给出完整金额。

**缓存计费**　`InputTokens` 只含普通输入。`CacheReadTokens` 和 `CacheWriteTokens` 分别记缓存读取与写入，三项与输出相加得到总量。[模型接入](core-models.md) 中的 HTTP 协议都遵守这个约定。定价表中出现缓存用量却缺少相应单价时，保留未知费用。以下函数接在上面的示例后使用。四种单价均以每百万 Token 的微美元数表示，四项合计后统一向上取整。

```go
func setCachePrice(ctx context.Context, e *app.Engine, modelID string) error {
    read, write := int64(100000), int64(2000000)
    _, err := e.SetPrice(ctx, app.PriceVersion{
        ModelID: modelID, Revision: "with-cache",
        InputMicroUSDPerMillion: 1000000, OutputMicroUSDPerMillion: 3000000,
        CacheReadMicroUSDPerMillion: &read, CacheWriteMicroUSDPerMillion: &write,
    })
    return err
}
```

**限制与裁剪**　费用硬上限需要明确的费用上界，或可以用已配置价格计算的输入与输出上界。Token 硬上限要求两个 Token 上界。无法估算时派发前返回预算错误。估算可行但余额不足时，按照 `prompt.Block.Priority` 从低到高丢弃可选段，平级先去掉靠后的段，每次重新估算。必需段、用户消息和工具结果对不参与裁剪。通过 `e.Context().Snapshot(ctx, turnID)` 查看 `Status == "skipped"` 且 `Reason == "budget"` 的段。超过调用次数时不会通过裁剪继续执行。

**预览**　`e.Context().Preview(ctx, taskID)` 在实际派发前按相同规则估算和裁剪，预览自身不占用预算。模型请求在途时返回当前轮次已经保存的快照，避免重复计算它占用的额度。终态任务仅预览现有上下文。

**时间上限**　运行与任务分别使用持久化的开始时间，取两者更早的截止点。修改运行上限后，在途请求也会收到更新。取消依赖模型和工具遵守传入的 `context.Context`。等待审批和模型子任务重试不会重置时间。

## 一次派发写入哪些记录

`UsageRecord.Outcome` 记录本次模型派发的结果。模型正常返回后，即使本地工具计划校验拒绝了提议，派发仍记为 `ok`。需要纠正的参数通过 `model.invalid_arguments` 事件追踪，整轮结果查 `RunResult.State` 和 `Reason`。纠正后再次调用模型会另计一次用量，之前的调用次数、实际费用和预算占用按原规则结算。

| 时机 | 一次事务中提交的事实 |
|---|---|
| 模型调用前 | [turns](core-schema.md#current-buckets) 和 [steps](core-schema.md#current-buckets) 连接当前任务、尝试与租约。[model_requests](core-schema.md#current-buckets) 绑定实际上下文和模型配置。[model_dispatches](core-schema.md#current-buckets) 与 [budget_reservations](core-schema.md#current-buckets) 记录派发、预留与时间上限。执行帧保存本轮选定的 [price_versions](core-schema.md#current-buckets) 及预留量 |
| 有响应或明确错误 | 关闭派发记录，写入唯一的 [usage_records](core-schema.md#quail_usage_records)，同步更新运行与任务总量。失败请求也可能产生费用。可从 `UsageRecord.TaskID`、`RequestID`、`DispatchID`、`ReservationID` 追溯 |
| 进程在派发后、结算前退出 | 重开后记录 `unknown`，保留 `pending_settlement` 占用。不会自动重发。重复重开也不会重复入账。若外部系统未返回账单，仍需宿主与供应商对账 |

## 手工任务与模型子任务

宿主可以用 `e.FinishTask(ctx, app.TaskCompletion{...}, app.Expect(version))` 明确关闭手工任务。要求运行和任务都在运行中，`State` 为 `Succeeded` 或 `Failed`，`Note` 和至少一条 `Evidence` 非空。证据内容由宿主核实。缺版本返回 `ErrVersionRequired`，过期版本、依赖仍未满足或终态返回 `ErrConflict`。主任务和实际模型子任务由运行时收尾，宿主对它们调用该接口会得到 `ErrDenied`。

下面的函数沿用上例的导入。应在父运行结束前调用。宿主观察到检查失败后，可在修复原因时保留同一任务 ID，并取得另一个尝试 ID。

```go
func recordChecks(ctx context.Context, e *app.Engine, parent string) (app.Task, error) {
    a, err := e.Tasks().Create(ctx, app.TaskSpec{ParentID: parent, Goal: "运行测试"})
    if err != nil { return app.Task{}, err }
    b, err := e.Tasks().Create(ctx, app.TaskSpec{
        ParentID: parent, Goal: "核对报告", Dependencies: []string{a.ID},
    })
    if err != nil { return app.Task{}, err }
    failed, err := e.FinishTask(ctx, app.TaskCompletion{
        TaskID: a.ID, State: "Failed", Note: "缺少测试数据",
        Evidence: []string{"test.log:12"},
    }, app.Expect(a.Version))
    if err != nil { return app.Task{}, err }
    _, err = e.Tasks().Retry(ctx, a.ID, app.Expect(failed.Version), app.Key("retry/"+a.ID))
    if err != nil { return app.Task{}, err }
    current, err := e.Tasks().Get(ctx, a.ID)
    if err != nil { return app.Task{}, err }
    // 宿主补齐数据并实际重跑检查后，再提交下列结果。
    _, err = e.FinishTask(ctx, app.TaskCompletion{
        TaskID: a.ID, State: "Succeeded", Note: "测试通过",
        Evidence: []string{"retry.log:30"},
    }, app.Expect(current.Version), app.Key("finish/"+a.ID))
    if err != nil { return app.Task{}, err }
    return e.Tasks().Get(ctx, b.ID)
}
```

所有依赖都成功后，`b` 从 `Queued` 变为 `Running`，并产生 `task.ready`。手工任务不会启动模型。用 `e.Tasks().Update` 写进度仅更新说明。

实际模型子任务也可使用 `e.Tasks().Retry(ctx, child.TaskID, app.Expect(task.Version), app.Key("retry/"+child.TaskID))`。仅允许仍处于活跃运行、已失败且报告未被父模型接收的子任务。结果不明、还在执行或可能重复写入的工具调用会阻止重试。读取 `e.Agents().Result` 供宿主检查不会被视为父模型已接收。成功接纳后，运行时沿用子实例与任务 ID，创建新的尝试和租约，重新派发模型，原有费用仍计入预算。
