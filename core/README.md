# Core · 使用自己的对话历史

Core 负责理解和处理历史。调用方负责用户身份、会话、消息读写和并发控制。只导入 `github.com/superquail/quailharness/core` 就能运行一轮，依赖树不包含 App、Ent 或数据库驱动。

## 从已有消息继续

```go
package main

import (
    "context"
    "fmt"

    "github.com/superquail/quailharness/core"
)

func main() {
    history := core.History{Messages: []core.Message{
        {Role: "user", Text: "我叫小青"},
        {Role: "assistant", Text: "你好，小青"},
    }}
    model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
        return core.Reply{Text: "你刚才说过，" + req.Messages[0].Text}, nil
    })
    result, err := core.RunTurn(context.Background(), model, history, core.Message{Text: "我叫什么？"})
    if err != nil { panic(err) }
    history = result.History
    fmt.Println(len(history.Messages), result.Reply.Text)
}
```

已有 MySQL 聊天表时，应用先校验用户权限并读取有序消息，把上例的 `history` 换成查询结果。`core.RunTurn` 与 `agent.RunTurn` 都接收并返回完整的 `core.History`：`result.History` 包含此前的原始消息和压缩节点，以及本轮的输入、全部工具调用与结果、最终回复和本轮新增的压缩节点，可直接作为下一轮的输入。成功后在宿主事务中保存这份原历史；不要用 `Context()` 的压缩视图覆盖 `Messages`。新增消息的 ID 由宿主分配，在调用下一轮前写入即可。宿主在短事务内校验历史版本、按请求键去重，模型调用放在事务外。Core 不连接这份数据库。

## 自动压缩与交接摘要

`core.RunTurn` 与单 Agent 在输入估算达到上下文窗口的 85% 时尝试压缩已完成的历史。可用 `core.AgentConfig.ContextWindow` 指定容量。`result.Compaction` 是这次自动压缩产生的最后一个节点，`result.Compactions` 列出本轮新增的全部节点，`result.SummaryUsage` 逐次列出摘要用量。自动压缩只覆盖本轮输入之前的完整原文，生成的节点可直接追加到 `result.History.Compactions` 并通过 `History` 的摘要校验；下一轮传入 `result.History` 就会沿用已有摘要与原文继续工作。显式调用 `h.Compact(ctx, model, id)` 会用模型生成交接摘要。细节见[压缩与分叉](../docs/03-runtime/context.md#compaction)。

## 按需组合

| 需求 | 入口 |
| --- | --- |
| 自己控制模型请求 | [模型协议](../docs/02-architecture/core-models.md)中的 `core.NewModel` 或 `core.Generate` |
| 单 Agent 和工具调用 | `core.NewAgent(core.AgentConfig{Model: model, Tools: registry})`，再用 `agent.RunTurn`。工具注册、授权和执行策略由宿主提供 |
| 处理历史 | `core.History{Messages: history}` 提供 `Window`、`Compact`、`Context`、`Fork`、`ForkAt` 和 `Append` |
| 保存执行进度 | `core.BeginTurn(history, input)`、`agent.Resume` 和宿主提供的 `core.SaveCheckpoint`。检查点含敏感执行数据与完整 `History`，应独立于聊天记录保存 |
| 由项目管理会话和任务 | [App 托管运行库](../app/README.md)提供会话、子任务、审批、持久化和恢复 |
| 执行本机命令 | 注入 [本地 Runner](../runner/local/README.md)：`local.New(local.Config{Root: root})`，再交给 `core.AgentConfig.Runner` 或 `app.WithRunner`。`core.NewAgent` 只支持前台执行，后台作业与 TTY 需要 App；工作区读写的命令还要求 Runner 实现 `core.WorkspaceCommandRunner`，预检 `ask` 的命令需宿主提供一次性人工批准的证明 `ToolContext.WorkspaceEscalated` |
| 自动审批 | `core.AuthorizeTool` 在 `auto_approve` 下保留 `review` 基线，独立 Agent 返回 `core.ErrReviewRequired`。App 可按规则直接处理受限内部查询和普通工作区读取，其他调用交审批模型允许、转人工或拒绝。自动审批与完全权限的本地命令默认都不强制沙箱。详见[审批评审](../docs/03-runtime/approval-review.md) |
| 受限工作区读取 | `core.AutomaticRead(call)` 只判断内置工具版本、参数和路径是否符合免审条件。宿主还需核对任务权限，并用 `core.RunAutomaticRead` 或支持 `core.ToolContext.AutomaticRead` 的可信执行器复核实际读取的每个目标 |

[Core 接口与恢复语义](../docs/02-architecture/core-api.md) · [外部调用示例及回归测试](turn_test.go) · [提示词](../docs/02-architecture/core-prompt.md)

在仓库根目录运行 `go test ./core/...`，通过 `go list -deps ./core` 检查实际依赖。
