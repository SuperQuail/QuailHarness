# App 托管运行 API · 会话、任务与恢复

[分层和模块归属](core-design.md) · [Prompt](core-prompt.md) · [工具样例](core-tools.md) · [App 工作流](app-api.md) · [表结构](core-schema.md#current-storage)

只处理宿主传入的历史时，直接调用 [Core 单轮接口](core-api.md)。下文使用 `app` 管理会话及执行状态，使用 `core` 表示模型、消息、工具和错误。

**专题示例**　[模型协议与续接](core-models.md) · [历史修订、来源、租约和审计](core-state.md) · [价格、用量和任务收尾](core-ledger.md) · [审批、外部执行、作业和 MCP](core-effects.md)

**要由 App 管理会话时，从 `app.New` 开始。** 客户端实现 `Generate(context.Context, core.Request) (core.Reply, error)` 即可。默认使用进程内存，不读取配置文件，不启用工具。要快速试跑，可看 [App 入门](../../app/README.md) 和[可运行示例](../../app/example_test.go)，在仓库根目录执行 `go test ./app -run '^Example' -v`。

<a id="injection"></a>

## 直接接入已有模型和会话

```go
func answer(ctx context.Context, model core.LanguageModel, id, question string) (string, error) {
    e, err := app.New(model)
    if err != nil {
        return "", err
    }
    defer e.Close()
    s, err := e.Session(ctx, id)
    if err != nil {
        return "", err
    }
    result, err := s.Chat(ctx, question)
    if err != nil {
        return "", err
    }
    if result.State != "Succeeded" {
        return "", fmt.Errorf("运行 %s 为 %s，等待 %s，原因 %s",
            result.RunID, result.State, result.WaitReason, result.Reason)
    }
    return result.Text, nil
}
```

上例需要 `context`、`fmt`、`github.com/superquail/quailharness/app` 和 `github.com/superquail/quailharness/core`。传入已有客户端即可调用 `answer(ctx, client, "ticket-7", "订单进度如何？")`。已有生成函数时可以传 `core.ModelFunc(generate)`，其中 `generate` 与上面的 Generate 签名相同。此函数演示单次使用，连续对话应复用同一个 Engine，让宿主在退出时调用 `e.Close()`。

### 沿用应用的会话资料、聊天记录和工具

假设应用已经有两个模型、会话标题表、聊天记录服务和几个业务工具。把这些依赖传给 `app.New`，不用构造 `app.Config`。下面的 `titles` 只包含当前宿主已授权的会话。实际应用每次接入都应核对调用者权限。

```go
func connect(main, audit core.LanguageModel, titles map[string]string,
    load func(context.Context, string) ([]core.Message, error),
    save func(context.Context, string, []core.Message) error,
    tools *core.ToolRegistry) (*app.Engine, error) {

    source := app.SessionSourceFunc(func(ctx context.Context, id string) (app.SessionConfig, error) {
        if err := ctx.Err(); err != nil {
            return app.SessionConfig{}, err
        }
        title, ok := titles[id]
        if !ok {
            return app.SessionConfig{}, core.ErrDenied
        }
        return app.SessionConfig{
            Title: title,
            Delegates: []app.Delegate{{
                Name: "audit", When: "Verify the factual claims in the answer.",
                ModelID: "audit-model", Prompt: "Use only the supplied material.",
                Toolset: toolset.None(),
            }},
        }, nil
    })
    return app.New(main,
        app.WithHistory(app.HistoryFuncs{Load: load, Save: save}),
        app.WithSessionSource(source),
        app.WithModels(app.ModelMap{"audit-model": audit}),
        app.WithToolset(toolset.Of(toolset.Delegation)),
        app.WithTools(tools),
    )
}

func review(ctx context.Context, e *app.Engine, id, question string) (app.RunResult, error) {
    s, err := e.Session(ctx, id)
    if err != nil {
        return app.RunResult{}, err
    }
    return s.Chat(ctx, question, app.DelegateTo("audit", "复核这条描述是否自洽。" + question))
}
```

额外导入 `github.com/superquail/quailharness/app/toolset`。用 `reg := core.NewToolRegistry()` 创建目录，按[注册示例](#basics)调用 `reg.Register(spec, echo)` 后传入 `connect`。不需要扩展时可省略 `WithTools`。让主模型自己决定是否委派时直接用 `s.Chat(ctx, question)`，指定委派则用上面的 `review`。`default` 继承主模型，附加的 `audit` 使用 `audit-model`，不会收到父会话的完整历史。

| 接入点 | 宿主的具体用法 | 何时调用、由谁维护 |
|---|---|---|
| 会话资料 | `app.WithSessionSource(source)` | `e.Session(ctx, id)` 先查已保存的会话，仅在缺失时调用 `source.ResolveSession(ctx, id)`。返回的 ID 可省略，若不同则报 ErrConflict。重开时沿用已绑定的配置，宿主仍需逐次鉴权 |
| 聊天记录 | `app.WithHistory(history)` | 可直接实现 `HistoryStore`，也可像上例包装 Load 和 Save。按会话顺序读取历史，Save 一次原子追加本轮用户消息和回复，按消息 ID 去重。序号延续外部历史中的最大序号。历史的保留与删除由宿主负责 |
| 额外模型 | `app.WithModels(app.ModelMap{"audit-model": audit})` | 也可用 `app.ModelResolverFunc(resolve)` 按 ID 查找。使用期间保持映射只读。找不到时返回 ErrNotFound，App 可继续查询已登记的模型 |
| 运行库 | `app.WithStore(app.NewMemoryStore())` | 替换完整运行库时才需要注入 Store。外部历史只接管聊天记录，单靠它无法在重启后恢复任务、请求键或审批。持久化可用[带 DataDir 的 Open](#persistent) |
| 提示词 | `app.WithInstructions(app.InstructionFunc(instructions))` | 回调签名见[注入接口](#adapters)。按当前角色和工具生成额外指令块，ID 不能以 `core.` 开头。纯模板渲染见 [prompt.Render](core-prompt.md#prompt-api) |
| 目录与权限 | `app.WithWorkspace(root, core.ReadOnly)` 和 `app.WithToolset(toolset.ReadOnly())` | 显式绑定本地目录，按工具集合、模式和模型能力过滤。注册业务工具用 `app.WithTools(reg)` |
| 虚拟文件系统 | `app.WithRunner(core.RunnerFunc(run))` 和 `app.WithPolicy(core.AuthorizeFunc(check))` | 远端或虚拟执行器可不传本地目录。宿主复核真实路径并负责隔离与取消，参考 [ExampleWithRunner](../../app/example_test.go) |

若应用只依赖会话的三个方法，可以让业务函数接收 `app.Conversation`，例如 `func askChat(ctx context.Context, chat app.Conversation, text string) (app.RunResult, error) { return chat.Chat(ctx, text) }`。`*app.Session` 已实现这个接口。App 的 6 张跨数据库表已由 Ent 管理。App 的 33 张产品表和部分跨进程编排协议仍处于设计阶段，当前可用行为以本页标注和 [Go 实现](../../app/) 为准。

### 加入宿主提示词和自管运行库

这两项可以单独使用。下例读取当前角色，按本轮输入拼装提示词。引擎只获取宿主明确提供的指令块，文件或网页正文请保留为工具结果。导入 `github.com/superquail/quailharness/core/prompt`。

```go
func withRules(model core.LanguageModel, st app.Store) (*app.Engine, error) {
    instructions := app.InstructionFunc(func(ctx context.Context, in app.InstructionInput) ([]prompt.Block, error) {
        if err := ctx.Err(); err != nil {
            return nil, err
        }
        return []prompt.Block{{
            ID: "app.evidence", Source: "app", Required: true,
            Content: "Your role is " + in.Role + ". Cite a source for each conclusion.",
        }}, nil
    })
    return app.New(model, app.WithStore(st), app.WithInstructions(instructions))
}
```

调用 `withRules(model, app.NewMemoryStore())` 可创建隔离的内存引擎。自行打开本地 SQLite 时用 `st, err := app.OpenSQLite(ctx, dir)`，接入已有数据库（SQLite / PostgreSQL / MySQL）时用 `st, err := app.OpenSQL(ctx, dialect, db)`，成功后把 `st` 传给 `withRules`。对于 `OpenSQLite`，宿主负责先关闭 Engine，再调用 `st.(io.Closer).Close()` 关闭存储；对于 `OpenSQL`，底层 `*sql.DB` 的生命周期仍由宿主管理。自定义 Store 的 View 和 Update 只在回调期间提供 Reader 或 Transaction，Update 回调报错必须整体回滚。不要在回调里再次调用同一个 Store。

如果只想落盘，直接使用下方的 DataDir 示例，App 会管理它自己打开的数据库。`Config.Store` 和 DataDir 不能同时设置。只有运行库元数据和可序列化的记录会被保存，宿主提供的模型、凭据、工具、回调需在重新打开时注入。

## 只发一次请求

```go
func ask(ctx context.Context, question string) (string, error) {
    m, err := core.NewModel(core.ModelConfig{Protocol: "mock", RemoteID: "demo"})
    if err != nil {
        return "", err
    }
    reply, err := m.Chat(ctx, question)
    return reply.Text, err
}
```

这个函数只导入 `context` 和 `github.com/superquail/quailharness/core`。多次调用不会自动携带上一次的答案。需要连续对话时，可以自行向 `core.RunTurn` 传入历史，或使用下面的托管会话。

<a id="persistent"></a>

## 连续对话并拿到本次答复

```go
package main

import (
    "context"
    "fmt"
    "log"

    "github.com/superquail/quailharness/app"
)

func main() {
    if err := chat(context.Background()); err != nil {
        log.Fatal(err)
    }
}

func chat(ctx context.Context) error {
    e, err := app.Open(ctx, app.Config{DataDir: "./quail", ModelID: "mock/demo"})
    if err != nil {
        return err
    }
    defer e.Close()

    s, err := e.Sessions().Create(ctx, app.SessionConfig{Title: "登录排查"})
    if err != nil {
        return err
    }
    for _, question := range []string{"分析登录超时", "给出复现步骤"} {
        answer, err := s.Chat(ctx, question)
        if err != nil {
            return err
        }
        if answer.State != "Succeeded" {
            return fmt.Errorf("运行 %s 当前为 %s，等待 %s，原因 %s",
                answer.RunID, answer.State, answer.WaitReason, answer.Reason)
        }
        fmt.Println(answer.Text)
    }
    return nil
}
```

预期同一会话生成两个不同 Run，每轮直接取得对应答复。每次重新运行示例创建新会话和新键，允许安全重复演示。Mock 是离线测试配置，默认回显文本，能演示 `echo`，不会自行分析代码或规划委派。需要人在中途决定的任务按[审批示例](#approvals)处理，异步任务按[恢复示例](#runs)处理。

| 需要什么 | 推荐入口 | 状态由谁保存 |
|---|---|---|
| 一个字符串答复 | `m.Chat(ctx, "解释日志")` | 宿主自己保存对话 |
| 逐个接收模型建议的工具调用 | `m.Generate(ctx, req)` 或 `m.Stream(ctx, req, emit)` | 宿主回填结果，模型适配器保留续接材料 |
| 直接选一套内置工具 | [`core.AgentConfig{Model: m, Root: root, Toolset: coretools.ReadOnly()}`](core-toolsets.md) | 独立 Agent 使用 `coretools "github.com/superquail/quailharness/core/toolset"`，按现场和权限筛选 |
| 自动跑工具循环 | `agent.Run(ctx, "查明原因")` | 独立 Agent 使用内存，不提供进程恢复 |
| 使用默认助手，或给每个子 Agent 单独配模型、提示词和工具 | [内置 default 与自定义角色](#subagents) | 创建会话时保存声明，派发时解析继承 |
| 让主模型按需委派，或为本轮指定子任务 | [SessionConfig.Delegates 和 app.DelegateTo](#delegation) | App 维护父子任务和报告，Chat 返回主模型的汇总 |
| 会话、权限、审批、子任务或重启恢复 | `e.Sessions().Create(ctx, cfg)` | Engine 管理 App 运行库 |
| App 层规划的项目开发任务 | `a.Coding().Investigate(ctx, input)` | [App](app-api.md#coding) 管理产品记录，App 运行库管理执行记录 |

### 速查约定

以下各表每行都是独立的 Go 调用表达式。成功值为 T 时写 `v, err := 表中调用`，标为 error 时只接收错误。NewToolRegistry、NewMemoryStore、With 系列选项、Key、Expect、Researcher、Reviewer、DelegateTo 和服务访问器直接返回单值。代码片段在上例基础上按需导入 `encoding/json`、`errors`、`github.com/superquail/quailharness/core/prompt` 和 `github.com/superquail/quailharness/app/toolset`。

- `ctx` 是可取消的上下文，`e`、`s` 是上例的 Engine 与 Session。对象 ID、游标和版本是合成样例，实际使用上一调用的返回值。常用变量在各节示例中给出。
- 表格中带 Key 的字面量只代表一笔操作。跨重启的请求由宿主在发送前保存键和输入。无 Key 的首次操作自动生成新键。需要预期版本时用当前快照的 Version，缺失返回 ErrVersionRequired，冲突返回 ErrConflict。重发先验权和查重，再对新请求检查版本。
- `Page{}` 默认取 50 项，最大 200。After 取上一页 Next，空 Next 表示读完。只讲接口契约，持久化字段另见[数据字典](core-schema.md)。[全部签名和类型](#types)在文末。

[从一句话开始](#basics) · [会话与消息](#sessions) · [运行与请求恢复](#runs) · [订阅、补读与诊断](#events) · [供应商与模型路由](#models) · [模板、上下文与检查点](#context) · [预算与计费](#usage) · [工具目录与执行](#tools) · [权限与授权](#policy) · [审批决定](#approvals) · [副作用与对账](#actions) · [Runner 与节点](#nodes) · [任务树与尝试](#tasks) · [角色、派发、通信与回传](#agents) · [记忆与来源](#memory) · [技能、MCP 与扩展](#extensions) · [成果与证据](#artifacts)

<a id="basics"></a>

## 从一句话开始

本节使用固定 Mock，单轮调用无需 Engine。传入工具的 Generate 只返回提议，执行由宿主或 Agent Loop 负责。独立注册只接受可信代码。

内置 `core.Model` 支持 `mock`、OpenAI Chat Completions 兼容协议、Anthropic Messages、Gemini 和 Ollama。文本、流式生成、视觉、工具回填及协议差异见[模型接入](core-models.md)。需要连接已有服务时可用 `core.NewModel(core.ModelConfig{Protocol: "openai-compatible", Endpoint: endpoint, RemoteID: modelID, APIKey: token, HTTPClient: client})`。`token` 由宿主安全提供，独立客户端不会解析 CredentialRef。`m.SupportsVision()` 读取 `ModelConfig.Vision`。外部客户端可选择实现 `SupportsVision() bool` 以声明图片能力。

使用托管供应商时，凭据由 `app.Open(ctx, app.Config{Credentials: app.CredentialFunc(lookup), HTTPClient: client})` 中的 lookup 按引用读取。其签名为 `func(context.Context, string) (string, error)`。调用 `e.Models().SaveProvider` 时只写 CredentialRef。

**用独立 Agent 自动处理一次工具请求。** 注册的处理器在宿主进程执行，示例只用可信的回显函数。要在持久任务中注册相同定义，创建 Engine 时传 `app.Config{Tools: reg}`，重启重新注册实现，持久化层只保存名称、版本和策略。

```go
func echo(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
    if err := ctx.Err(); err != nil {
        return nil, err
    }
    return args, nil
}

func standalone(ctx context.Context) (core.Reply, error) {
    m, err := core.NewModel(core.ModelConfig{Protocol: "mock", RemoteID: "demo"})
    if err != nil {
        return core.Reply{}, err
    }
    reg := core.NewToolRegistry()
    spec := core.ToolDef{
        Ref: core.ToolRef{Name: "echo", Version: "1"},
        Description: "Return the supplied text unchanged.",
        Schema: []byte(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
    }
    if err := reg.Register(spec, echo); err != nil {
        return core.Reply{}, err
    }
    agent, err := core.NewAgent(core.AgentConfig{
        Model: m, Tools: reg, Prompt: prompt.New().Role("Repeat the input."), MaxSteps: 4,
    })
    if err != nil {
        return core.Reply{}, err
    }
    return agent.Run(ctx, "复述 hello")
}
```

**自己控制一次往返。** 已有模型 `m` 和上面的定义 `spec` 时，以下函数最多追加一次请求。收到第二次工具提议时，调用方继续检查 Calls 或停止。此例只允许已知版本的无副作用回显。对其他工具使用受控执行器。

```go
func oneTurn(ctx context.Context, m *core.Model, spec core.ToolDef) (core.Reply, error) {
    p, err := prompt.New().Role("Help the user.").Build(ctx)
    if err != nil {
        return core.Reply{}, err
    }
    reply, err := m.Generate(ctx, core.Request{
        Instructions: p.Instructions,
        Messages: []core.Message{{Role: "user", Text: "回传 hello"}},
        Tools: []core.ToolDef{spec},
    })
    if err != nil || len(reply.Calls) == 0 {
        return reply, err
    }
    var outputs []core.ToolOutput
    for _, c := range reply.Calls {
        if c.Tool != (core.ToolRef{Name: "echo", Version: "1"}) || !json.Valid(c.Args) {
            return core.Reply{}, core.ErrDenied
        }
        data, err := echo(ctx, c.Args)
        if err != nil {
            return core.Reply{}, err
        }
        outputs = append(outputs, core.ToolOutput{CallID: c.CallID, Data: data})
    }
    next, err := reply.Continue(outputs...)
    if err != nil {
        return core.Reply{}, err
    }
    return m.Generate(ctx, next)
}
```

内置 Model 和 ModelFunc 生成的含工具调用的 Reply 可以直接使用 Continue。独立 Agent 和 Engine 也会包装外部客户端的回复。直接调用第三方 Generate 时，请通过 `core.ModelFunc(client.Generate).Generate(ctx, req)` 建立续接状态。Continue 保留原始请求和模型响应，只接受完整回执。模型请求 ID 与实际执行的 CallID 分开，Runtime 维护两者的映射。Agent 和 Engine 在执行前检查完整参数与 Schema。手写循环时，需要宿主在调用处理器前校验 Schema、权限和目标。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `core.NewModel(core.ModelConfig{Protocol: "mock", RemoteID: "demo"})` | `*Model` | 创建独立连接，不打开业务库 |
| `m.Chat(ctx, "概括错误")` | `Reply` | 纯文本单轮，完整结束才返回正式答复 |
| `m.Generate(ctx, core.Request{Messages: []core.Message{{Role: "user", Text: "分析日志"}}})` | `Reply` | 结构化生成，保留有序内容、工具调用和调用 ID |
| `m.Stream(ctx, core.Request{Messages: []core.Message{{Role: "user", Text: "解释日志"}}}, func(d core.Delta) error { return nil })` | `Reply` | 仅最终 Reply 可入历史，回调返回错误请求中断 |
| `reply.Continue(core.ToolOutput{CallID: "call1", Data: []byte("42")})` | `Request` | 按原声明顺序回填并生成下一请求，缺失、重复或陌生 ID 报错 |
| `core.NewToolRegistry()` | `*ToolRegistry` | 创建空目录，直接返回对象 |
| `reg.Register(spec, echo)` | `error` | 同名同版注册冲突。一个运行实例同名只能装配一个版本 |
| `core.NewAgent(core.AgentConfig{Model: m, Prompt: prompt.New().Role("Translate the supplied text."), MaxSteps: 8})` | `*Agent` | 组装独立 Agent，可选 Tools |
| `agent.Run(ctx, "翻译 hello")` | `Reply` | 内存执行循环，超过步数返回 ErrLimit |
| `app.Open(ctx, app.Config{DataDir: "./quail", ModelID: "mock/demo"})` | `*Engine` | 打开[本地 WAL 与 JSONL](local-sessions.md)，允许同机共享。`SQLiteReaders` 默认为 4，同一会话忙时新请求返回 `core.ErrBusy` |
| `e.Close()` | `error` | 取消本实例的工作并等待退出，重复调用返回同一次关闭的结果 |
| `app.Key("request-7")` | `Option` | 同一次操作跨进程重发时复用，示例键只表示一次逻辑操作 |
| `app.Expect(3)` | `Option` | 绑定控制版本，不匹配时返回 ErrConflict |

<a id="sessions"></a>

## 会话与消息

不指定 Scope 表示无项目会话。用已有句柄发消息，不用每轮传会话 ID。句柄从创建或读取时的快照取得控制版本，成功提交后刷新，发生冲突先 Get 重新确认现场，不能自动覆盖。Chat 在遇到需外部决定的等待点时返回状态与操作标识，避免无限等待。后台运行选 Send。

**临时会话只支持默认的纯内存 Engine。** 在 `e, err := app.New(model)` 成功后调用 `s, err := e.Sessions().Create(ctx, app.SessionConfig{Temporary: true})`。指定 DataDir、外部 Store 或 History 都会返回 ErrUnsupported，包括通过 `WithStore` 显式传入的内存库。临时会话仍会使用宿主模型和已授权工具，外部服务的留存由宿主控制。

`msg` 取自 Messages 返回的已提交消息。Fork 只接受其 ForkPoint 或 Compact 返回的快照位置。即使消息 ID 相同，压缩前后的事件序号也不同。分支只继承该节点当时生效的压缩。后续编辑会保留未受影响的较早压缩点。分支复制截至该点的历史到 App 管理的运行库，包括外部历史来源。若原历史有独立保留规则，分支前需确认可复制范围。

`app.SessionInfo.ApprovalModelID` 保存本会话的审批模型覆盖，通过 `s.SetApprovalModel(ctx, modelID, opts...)` 设置；写入前校验模型存在，空串清除覆盖，Fork 继承。生效模型 ID 改变时，未消费的旧判决失效。解析顺序见[审批评审](../03-runtime/approval-review.md#2-审批模型)。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Sessions().Create(ctx, app.SessionConfig{Title: "登录排查"})` | `*Session` | 新会话，未提供模型时使用默认绑定 |
| `e.Sessions().Get(ctx, "s1")` | `*Session` | 重开已有会话，不产生新任务。检查 `HistoryOnly` 判断能否续聊 |
| `e.Sessions().List(ctx, "scope1", app.Page{Limit: 20})` | `PageOf[SessionInfo]` | 空范围列出该 Engine 所有会话，按租户隔离由宿主负责 |
| `s.Chat(ctx, "为什么会超时？")` | `RunResult` | 便捷发送并等待答复或可处理的阻塞 |
| `s.Send(ctx, "复现超时", app.Key("op7"))` | `Run` | 只等接纳，返回运行和根任务 ID |
| `s.SendParts(ctx, []core.Part{{Kind: "text", Text: "解释截图"}, {Kind: "image", Ref: "art1"}})` | `Run` | 校验来源与模型能力 |
| `s.Messages(ctx, app.Page{After: "8"})` | `PageOf[Message]` | 按消息顺序翻页，外部历史需保留原消息的 ID、RunID 与 ForkPoint |
| `s.DisplayHistory(ctx)` | `([]core.Message, bool, error)` | 供界面回看。布尔值为真表示只读，读取失败时不得把空结果当成新会话。详见[分层读取](local-sessions.md#分层读取) |
| `s.Fork(ctx, msg.ForkPoint)` | `*Session` | 从指定版本和检查点完整继承，越界或已失效时报错 |
| `e.Sessions().Delete(ctx, "s1", app.Expect(4))` | `Receipt` | 删除内部会话与关联记录，外部历史仍由宿主处理 |

### 会话自动标题

普通工作区会话在发送成功且版本推进后调用 [`func (s *Session) AutoTitle(ctx context.Context, in TitleRequest) error`](../../app/session_title.go)。`before` 取自同一句柄发送前的 `s.Version`。`text` 只传用户输入的原文，含附件时也不要拼入文件名、正文或图片。`life` 使用宿主的生命周期上下文。

```go
before := s.Version
run, err := s.Send(ctx, text, app.Key(key))
if err == nil && s.Version > before {
    _ = s.AutoTitle(life, app.TitleRequest{
        WorkspaceID: workspaceID, RunID: run.ID, BeforeVersion: before,
        Text: text, Config: titleConfig,
    })
}
```

App 核对工作区、会话和首次接纳的运行。已有标题、发送重放、后续轮次、分叉、Bot 派发、临时及外部历史会话跳过。首行为空时不取下一行。App 先合并首行空白、清理控制字符，保存最多 48 个字符的本地标题。并发调用中只有成功写入的一方读取配置。标题写入不推进会话控制版本，失败也不重发消息。

`titleConfig` 是可选的 `func() app.TitleConfig`。宿主提供显式选择并获准使用的工具模型路由 `ToolModelID`、配置版本 `Version`、模型解析器 `Models` 和核对配置源与版本的 `Current`。凭据由解析器按授权访问。App 在事务外解析模型并异步生成标题，只发送处理后的首行前 160 个字符，不附历史和工具。解析前、派发前和使用回复前均复核配置。缺少配置或授权、解析失败、10 秒超时、取消或回复不符合单行纯文本要求时保留本地标题，不调用其他模型。

写回时重新核对会话创建标记、控制版本和本地标题。用户改名、同 ID 重建会话或下一轮已接纳时丢弃迟到结果。通过 `e.Sessions().Get` 或列表读取最终标题。

手动改名使用 `s.Rename(ctx, title, app.Expect(s.Version))`。保存与临时标题相同的名称也会推进会话版本。SQLite 只更新标题和版本字段，保留原始执行配置。手动改名后，使用此前版本发起的删除预览失效。

工作台单删与批删共用 `PreviewDelete` 和对应的确认方法。预览从索引读取会话身份，单独检查占用、运行头、子任务、审批、调用及后台作业。旧角色或工具配置无法加载时仍可清理已核实的历史。无法核实归属、创建标记或执行状态时保留该项。清理本机消息时依据会话索引取得消息 ID，保留其他分叉仍在引用的附件。

<a id="runs"></a>

## 运行与请求恢复

区分提交、查询、等待和取消。Wait 只等终态。需要自己处理审批时使用 Chat 或订阅。Result 立即返回一次运行的当前结果，包含等待原因和已确认的成果。

首次后台提交时，宿主先保存本次新生成的唯一键、会话 ID、原文和控制版本，再执行 `s.Send(ctx, text, app.Key(key), app.Expect(s.Version))`。重启后使用下面的恢复函数，按保存的原键查找。不确定能否查询时保留原键并停止。只有明确没有记录时才按原参重发。

```go
func recoverSend(ctx context.Context, e *app.Engine, sessionID, key, text string, version int64) (app.Run, error) {
    r, err := e.Runs().ByKey(ctx, key)
    if !errors.Is(err, core.ErrNotFound) {
        return r, err
    }
    s, err := e.Sessions().Get(ctx, sessionID)
    if err != nil {
        return app.Run{}, err
    }
    return s.Send(ctx, text, app.Key(key), app.Expect(version))
}
```

当不同子任务同时等待用户输入和工具审批时，`WaitReason` 优先显示 `input`，`RunResult.Reason` 含问题参数。`Runs.Append` 只完成提问，仍需通过 `Approvals.Resolve` 单独决定审批。每个 Run 同时只接收一个待回答的问题。处理完一次交互后重新读取状态和版本。

ByKey 只读已保存操作的结果，不能验证调用者手里的新文本。需要校验新旧参数时直接用原键再次 Send。不同会话或改过正文必须换新键。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Runs().Status(ctx, "r1")` | `Run` | 获取状态、控制版本和事件游标 |
| `e.Runs().ByKey(ctx, "op7")` | `Run` | 在本运行库中按发送请求键取回已接纳的 Run，宿主负责键命名空间和访问控制，未找到返回 ErrNotFound |
| `e.Runs().Result(ctx, "r1")` | `RunResult` | 按 RunID 获取正式答复，不依赖会话最后一条消息 |
| `e.Runs().Wait(ctx, "r1")` | `RunResult` | 取消等待不取消任务，终态失败见 State 与 Reason |
| `e.Runs().Append(ctx, "r1", "只分析，先不要改文件", app.Expect(2), app.Key("edit-1"))` | `Receipt` | 等待输入时回答当前问题。其他情况下追加新指令。重试复用原版本和请求键。补充内容随当前 Run 保存 |
| `e.Runs().Cancel(ctx, "r1", "停止调查", app.Expect(3))` | `Receipt` | 请求取消并通知执行中的后代，用 Wait 核对终态。远端停止取决于宿主 Runner |

**追加优先于尚未开始的操作。** 例如模型提出先读文件再写入，读取时提交「只分析」。App 保留读取结果，给尚未执行的写入返回跳过原因，随后把新指令交给模型重新判断。旧回复和未执行的审批不能触发旧写入。收到 `model.superseded` 时，界面按 `TurnID` 清除已失效的临时预览。

**并行执行。** 追加会唤醒等待子任务的主任务，停止未完成的旧委派。已完成的成果保留，主任务按当前权限决定是否重新委派。因为用户改口而取消的子任务仍记为 `Cancelled`，不单独导致整轮 `Partial`。已启动的操作和后台作业可能继续完成，App 不自动撤销结果。

**停止和续聊。** 停止请求提交后，`CancelRequested` 表示正在收尾。以实际终态为准，确认 `Cancelled` 后，用户可在原会话发送新消息，开始新的 Run。原输入、已接受的追加和已保存的公开思考仍可查看。续聊只引用核验过且长度受限的用户文字和进展摘要。旧提案、审批、命令和附件不会自动重放。结果未知的操作仍须核对回执。

<a id="events"></a>

## 订阅、补读与诊断

**工作台展示**　打开会话时调用 `s.DisplayTimelinePage(ctx, "", 100)`。本地最新页的 `Snapshot` 与正文共用读事务。只需要状态时用 `s.RunSnapshot(ctx)`，它按会话选择当前或最近一次运行，返回根任务及可选的上下文读数和清单。空会话返回零值运行。翻旧页只合并正文。若运行头损坏，已核验的正文保留原来的 `HistoryOnly`，`Snapshot` 为空。宿主在最新页缺少快照时只展示正文，不能用缓存的运行 ID 恢复订阅或控制。

用 `e.WatchRun(ctx, snap.ID, snap.Cursor, emit)` 追踪活跃运行。主任务以 `snap.TaskID` 为准。每条持久事件占用一个序号，子任务内容被过滤后也要消费该序号。预览按 `TurnID` 替换。断流先从最后处理的序号续读，收到 `core.ErrCursorExpired` 时重取最新页。工作台的 `watchState` 独立维护目录版本。具体字段、权限和断线处理见[运行快照与续订](app-api.md#运行快照与续订)。

**持久消费者**　按运行 ID 取 `Status`，从已处理的游标之后订阅。消费成功后再确认，崩溃重收时按事件 ID 去重。游标过期时重新读取状态。

```go
func follow(ctx context.Context, e *app.Engine, runID string) error {
    r, err := e.Runs().Status(ctx, runID)
    if err != nil {
        return err
    }
    fmt.Println(r.State, r.WaitReason)
    sub, err := e.Events().Subscribe(ctx, r.ID, r.Cursor)
    if err != nil {
        return err
    }
    defer sub.Close()
    ev, err := sub.Next(ctx)
    if err != nil || !ev.Persistent {
        return err
    }
    fmt.Println(ev.Kind)
    return e.Events().Ack(ctx, r.ID, ev.Seq)
}
```

示例只读一条后退订。首次打开用 Status 的游标，接手已有消费者时从已确认序号恢复。终态快照可直接查询 Result。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Events().Subscribe(ctx, "r1", 12)` | `*Subscription` | 从指定序号之后读取运行事件。逐字流请使用独立客户端的 Stream |
| `sub.Next(ctx)` | `Event` | 按流读取，正常结束返回 io.EOF |
| `e.Events().Ack(ctx, "r1", 13)` | `error` | 只确认成功处理的持久事件 |
| `sub.Close()` | `error` | 停止该订阅，不停止运行 |
| `e.Events().Trace(ctx, "r1", app.Page{Limit: 50})` | `PageOf[Event]` | 读取运行事件，不重新执行模型或工具。对外展示前由宿主过滤敏感字段 |

<a id="models"></a>

[内置提供商](app-providers.md)列出 16 个模板，介绍提供商适配器、订阅登录和选择模型的完整示例。

## 供应商与模型路由

先建连接再选模型。发现候选不会改写正在运行的任务。传入的是凭据引用，禁止在示例、日志和配置里写真实令牌。

```go
func bindDemo(ctx context.Context, e *app.Engine, scope string) (app.Receipt, error) {
    models := e.Models()
    provider, err := models.SaveProvider(ctx, app.Provider{
        Name: "本地", Protocol: "mock", Endpoint: "local",
    })
    if err != nil {
        return app.Receipt{}, err
    }
    model, err := models.Save(ctx, core.ModelInfo{ProviderID: provider.ID, RemoteID: "demo"})
    if err != nil {
        return app.Receipt{}, err
    }
    return models.Bind(ctx, app.Binding{Scope: scope, Purpose: "chat", ModelID: model.ID})
}
```

`app.PurposeApproval`（值 `"approval"`）是独立的审批用途绑定。全局默认取 `Scope == ""` 的 approval 绑定，用 `e.Models().Bind` 保存；会话可用 `s.SetApprovalModel` 覆盖并继承到 fork。解析顺序为会话 `ApprovalModelID` → 全局 approval → 无，不回退 `chat` 绑定或主对话模型。评审调用不随主运行的 `ModelSwitch`，用量只写入审批审计，不占主运行预算。桌面端在「设置 → 通用 → 工具模型」选择标题生成模型。未选择时按首条消息在本地截取标题。此选择与工具调用能力、摘要模型和审批模型相互独立。详见[审批评审](../03-runtime/approval-review.md#2-审批模型)。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `app.BuiltinProviders()` | `[]app.Provider` | 读取预设模板，不写入连接 |
| `e.Models().Providers(ctx)` | `[]app.Provider` | 读取本地已保存的连接 |
| `e.Models().Catalog(ctx, "magpie")` | `app.ModelCatalog` | 读取最近一次成功发现的 Magpie 目录 |
| `e.Models().SaveProvider(ctx, app.Provider{Name: "本地", Protocol: "mock", Endpoint: "local"})` | `Provider` | 登记或更新连接 |
| `e.Models().Discover(ctx, "pv1")` | `[]ModelInfo` | 可由 Models 实现 ModelDiscoverer。返回 ErrUnsupported 时尝试内置发现 |
| `e.Models().Save(ctx, core.ModelInfo{ProviderID: "pv1", RemoteID: "demo"})` | `ModelInfo` | 登记选中的模型 |
| `e.Models().Get(ctx, "m1")` | `ModelInfo` | 查询能力与来源 |
| `e.Models().Bind(ctx, app.Binding{Scope: "scope1", Purpose: "chat", ModelID: "m1"})` | `Receipt` | 新会话未指定 ModelID 时按相同 Scope 的 chat 绑定解析，不影响已有会话 |
| `e.Models().Bind(ctx, app.Binding{Scope: "", Purpose: app.PurposeApproval, ModelID: "m1"})` | `Receipt` | 保存全局默认审批模型。实际生效的模型 ID 改变时，未消费的旧判决失效 |
| `s.SetApprovalModel(ctx, "m2", app.Expect(4))` | `Receipt` | 覆盖本会话 ApprovalModelID；空串清除并回到全局绑定；fork 继承 |
| `e.Models().Switch(ctx, app.ModelSwitch{RunID: "r1", ModelID: "m2", Reason: "需要长上下文"}, app.Expect(2))` | `Receipt` | 更新此运行的主任务绑定并记录原因，已启动子任务保持原模型 |

<a id="context"></a>

## 模板、上下文与检查点

离线拼装见 [Prompt 手册](core-prompt.md)。这里处理提示块、工具定义、历史边界和轮次快照。记忆依赖显式工具或宿主提供资料，不会自动检索全部记忆。Preview 返回本轮预览，Snapshot 只读当时的真实记录，不触发 Provider。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Context().SaveTemplate(ctx, app.Template{Name: "review", Source: "Report only reproducible issues."})` | `TemplateRef` | 保存声明式模板，返回不可变版本，禁止序列化回调 |
| `e.Context().Preview(ctx, "t1")` | `ContextReport` | 生成当前上下文报告，可能调用宿主的指令和技能提供者 |
| `e.Context().Snapshot(ctx, "turn1")` | `ContextReport` | 读取该轮来源、工具版本、模型与摘要，Tokens 可能为空 |
| `e.Context().Compact(ctx, "s1", app.Expect(3))` | `ForkPoint` | 空闲时发起独立摘要运行，按当前模型计费，成功后重新获取会话版本。传 `app.Key` 可幂等重试并通过 `Runs().ByKey` 查账 |
| `e.Context().Summary(ctx, "s1")` | `core.Compaction` | 获取生效中的摘要、压缩点、覆盖长度和前缀校验值。无摘要时返回 `core.ErrNotFound` |
| `e.Context().Checkpoint(ctx, "t1")` | `Checkpoint` | 为最近已落定的执行状态记录检查点，执行中的模型调用不视为可重放 |

`app.Config.ContextWindow` 可以补充未知容量或收紧模型已知窗口。派发优先使用可用的输入上界，缺少时用真实输入 usage 校准本地估算。自动摘要和溢出恢复见[压缩实现](../03-runtime/compaction.md)：`RunResult.Compaction` 仍给出最后分叉位置，新增的 `RunResult.CompactionInfo` 含覆盖条数、预估 token、摘要调用 usage 和 `ArchiveRef`。压缩不会把摘要当作用户或助手的正式发言写入会话。

正式历史压缩会写 `context.compaction.started`、`context.compacted`、`context.compaction.skipped` 或 `context.compaction.failed` 事件，数据形状是 `app.CompactionStarted`、`app.CompactionResult`、`app.CompactionStopped`。`context.compacted` 与压缩边界、结果、归档在同一事务提交。折叠前原文可通过 `Compaction.ArchiveRef` 交给 `artifact_read` 按范围读回。归档在 fork 后仍可用，并继续受原有作用域检查。

### 当前任务内的阶段摘要

即使是会话的首个任务，完整请求达到软线（通常为窗口的 85%）或提供商确认溢出时，也会优先尝试 `core.PlanTurnCompaction`。规划使用压力裁剪前的完整输入，按早期已结清的工具批次选择范围，目标为窗口的 5/8，并受输出预留、批次边界和保护内容约束。保留本轮原始需求、用户追加指令、最近完整批次及需要继续回查的结果。协议由 Core 校验。可安全保留下标的纯文本思考续接只缩小工具正文。涉及受保护的签名或加密续接时保留原视图。没有轮内候选且没有协议续接时，才可对已提交历史调用 `History.PlanCompactionForBudget`。

阶段计划、已结算分片和安装结果随 `executionFrame` 持久化。摘要沿用当前模型的无工具请求、预算预留和用量结算，自动摘要须给正式回答留出调用次数。恢复时继续未完成的分片，已结算的摘要和工具回执不会重跑。未落定的派发沿用未知结果处理。安装只替换当前任务的派生消息，清除旧计量锚点，再把指令、工具、消息、待收取的用户补充和协议续接一起核算。摘要失败或没有缩小时保留原视图，按普通请求重新设置触发线。超过硬限就停止发送。确认溢出后没有安全候选时结束本次恢复。

成功安装后的首次普通派发会在接纳事务中写一次 `context.turn_compacted`。通过 `e.Events().Trace` 读取事件，按 `TurnID` 查询 `e.Context().Snapshot`。`tokensBefore`、`tokensAfter` 分别用 `core.EstimateContextTokens` 估算规划前和安装后实际接纳的完整普通请求。期间追加的用户指令会计入后者。`batches` 是折叠批次数，`usage` 是本次摘要分片的用量。事件不含正文，阶段摘要不写入 `context_heads`、正式聊天、归档或 `RunResult.CompactionInfo`。`e.Context().Summary` 和分叉点仍只对应正式历史压缩。

### 下一主任务复用

App 管理历史的非临时会话在主任务成功提交时，最多旁路保存最近一份符合条件的阶段摘要。下一主任务首次派发前核对同一会话、来源消息对及版本、模型与工具版本、作用域、工作区和权限策略。只有完整请求仍低于软线且无需额外舍弃指令时，才在历史末尾、本次用户消息之前插入一条独立的助手消息，明确标识为不授予权限的历史资料。任务中的续接保留这个视图，不反复插入，也不为复用调用摘要模型。

编辑、分叉、正式交接覆盖、切换模型、权限变化、外部文件授权、协议不确定或空间不足时跳过复用。旁路记录不携带工具原文、思考或签名，不授予原文访问权。后续主任务结束时替换或清除它，删除会话时一并清理。

<a id="usage"></a>

## 预算与计费

额度在运行和后代之间共享。零值继承，未知金额用空指针和 UnknownCount 表示。下调到已消耗和已预留金额以下会失败。需要从第一次请求开始限额时，创建会话就传入 `app.SessionConfig{Budget: app.Budget{Calls: 8}}`，在接纳每个新 Run 时复制该上限。SetBudget 只调整指定运行。

`SetBudget` 要传入 `app.Expect(run.Version)`。微美元和 Token 硬上限需要模型实现 `core.UsageEstimator`，通过 `model.EstimateUsage(ctx, req)` 返回一次生成的上界。费用可直接提供 CostMicroUSD，也可提供用量上界和可计算的[价格版本](core-ledger.md)。Token 需要 InputTokens 和 OutputTokens 两个非空指针，缓存读写单列。无法确定上界时，在请求发出前以 ErrBudgetExceeded 阻止这一轮。内置 Mock 只保证费用为零，内置联网客户端不估价。一般可先用 Calls 和 Seconds 限制调用。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Usage().SetBudget(ctx, "r1", app.Budget{MicroUSD: 5000000, Calls: 12}, app.Expect(3))` | `Receipt` | 原子更新限额，单位为微美元 |
| `e.Usage().Summary(ctx, "r1")` | `Usage` | 分开返回已知金额和待结算数 |

<a id="tools"></a>

## 工具目录与执行

**常用工具优先选[预设工具集](core-toolsets.md#presets)。** 导入 `github.com/superquail/quailharness/app/toolset` 即可选择只读、编辑、编程、协调或审查角色。下面的独立 Agent 示例使用 `coretools "github.com/superquail/quailharness/core/toolset"`，只开放查找和读取。

```go
func reader(m core.LanguageModel, root string) (*core.Agent, error) {
    return core.NewAgent(core.AgentConfig{
        Model: m, Root: root,
        Toolset: coretools.Only("list_dir", "read_file", "glob", "grep"),
    })
}
```

Toolset 选择内置名称。Tools 注册表提供宿主扩展实现。Config 规定托管上限，SessionConfig.Toolset 限制整棵任务树，MainToolset 可进一步收窄主模型直接使用的工具，子角色可[直接继承或单独配置工具](#subagents)。具体版本按首次绑定的快照恢复。见[组合规则与角色示例](core-toolsets.md#host)。

独立 Agent 可用本地文件工具、自定义处理器及 `tool_search`。`core.AgentConfig.MaxSteps` 默认为 0，模型调用轮数不限。正数限制单次任务的调用轮数，恢复检查点时继续计数。负数无效。需要任务树、角色、记忆、技能、成果、用户交互或后台作业时使用 Engine。命令在自动审批与完全权限的会话中提供，工作区读写要求宿主 Runner 实现 `core.WorkspaceCommandRunner`，命令强制在文件沙箱内执行并由预检决定是否转一次性人工确认；都必须由宿主提供 Runner，Core 不会自行启动 Shell，自动审批的每条命令由 Reviewer 逐次决定。自定义处理器是受信任的宿主代码，应在执行点检查权限和参数。独立 Agent 选用 `toolset.Editor()` 且未设置 Mode 时仍只读。

已加载、搜到候选、获得本次执行许可是三件事。按需工具先 Search，选定版本后 Load，下一轮再由 List 确认。详见[逐项参数和错误处理](core-tools.md)。

表中 `call` 为 ``core.ToolCall{Tool: def.Ref, Args: []byte(`{"path":"README.md","start":1,"end":20}`)}``，其中 def 取自 List 已生效的 read_file。收到 `State == "Pending"` 时，按原 CallID 等待或回查，不要重复 Call。待回答的 `ask_user` 走 [Runs.Append](#runs)，待审批的操作走 [Approvals.Resolve](#approvals)。

每次模型回复最多包含 128 项调用。参数校验失败时，App 保存[逐项反馈](core-tools.md)和本次模型用量。独立读取批次可继续有效项，其他批次跳过剩余项，模型可在下一步纠正参数。实际执行失败时，模型收到错误类别，详细原因留给宿主查询。整轮失败的原因可通过 `e.Runs().Result(ctx, runID)` 返回的 `Reason` 查看。

每个参数有误的提议产生一条 `model.invalid_arguments` 事件，只保存工具名、原因代码和可选的字段名，不保存参数值，也不生成执行回执。会话的 `SessionActivity` 将该事件投射为独立的工具步骤，`Error` 为 `invalid_arguments`，`ErrorReason` 和 `ErrorField` 可用于展示详情。模型为 `exec_command` 提供非法工作目录时，事件记录 `invalid_cwd` 和 `cwd`。本批命令均不执行，也不进入审批。模型可省略工作目录或改用工作区相对路径重新提议，新提议仍须通过权限检查。自动审批失败时，`ErrorReason` 也可提供超时等原因代码。

App 在主任务和子任务的普通模型请求遇到临时服务故障时，每隔 1 秒最多重试 5 次，含首次最多 6 次。`model.retrying` 的 `TurnID` 指向刚失败的请求，`Data` 中的 `attempt` 是下一次重试序号，`limit` 是上限。客户端按该编号清除中断的预览。每次派发沿用当前任务和已完成的工具回执，单独检查预算并记录用量，使用新的 `TurnID`。审批、压缩和工具执行各自沿用原有处理规则。

失败收尾会释放会话占用。再次发送会创建新运行，按当前权限检查每个新提议。连续失败期间，模型可在预算内看到原始请求、最近的输入和主任务已确认的工具状态。成功的文件操作可附安全的工作区相对路径。不会自动重放命令、沿用授权或把草稿写进正式历史。

`model.completed` 表示本次模型调用已结算。按 `TurnID` 查 `usage/<TurnID>` 可核对调用结果和费用。模型响应处理与工具计划校验各自返回裸 `core.ErrDenied` 时，运行原因分别为 `core: denied: model response` 和 `core: denied: tool validation`。已有详细原因和实际授权判决保留原意。历史记录仅有 `core: denied` 时，无法据此推断具体阶段或参数。

模型按当前任务已读记录自动绑定文件版本。`List` 和 `Search` 返回模型可见的参数定义，文件摘要留在执行层。宿主直接调用 `Tools().Call` 时仍按 `core.BuiltinTool` 的执行定义传参。单文件编辑传 `baseline` 或 `ToolCall.Baseline`，两处值必须一致。`write_file` 新建时使用 `expected_version: "absent"`，覆盖时传实际版本。`apply_patch` 只更新已有文件，`baselines` 逐目标绑定版本，跨文件提交失败后仅尝试按版本回滚。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Tools().List(ctx, "t1")` | `[]ToolDef` | 只列出当前任务本轮实际可用定义 |
| `e.Tools().Search(ctx, "t1", "git_history")` | `[]ToolDef` | 返回候选，不能凭名称直接执行 |
| `e.Tools().Load(ctx, "t1", core.ToolRef{Name: "git_history", Version: "1"})` | `Receipt` | 下一轮重新验权并加入定义 |
| `e.Tools().Call(ctx, "t1", call, app.Key("read7"))` | `ToolResult` | 绑定规范化参数、目标与基线，等待时保留原调用；Reviewer 返回 `ask` 时等待人工决定 |
| `e.Tools().Result(ctx, "call1")` | `ToolResult` | 审批后按原 ID 取回执，不重发写入 |

<a id="policy"></a>

## 权限与授权

保存策略、预检和最终执行检查分开。预检不消费许可，也不保证后续操作一定成功；`Check` 在 `auto_approve` 下对受限的内置调度和普通本地读取返回 `allow`，其他通过硬校验的调用通常返回 `core.VerdictReview`。预检保留宿主限制，不调用审批模型，也不写评审审计。

初次设置用 `grant, err := e.Policy().Set(ctx, "scope1", core.WorkspaceWrite)`，前提是引擎允许写入。后续设置使用 `app.Expect(grant.Version)`，范围策略只能收紧。`Check` 接受一项完整且已加载的 ToolCall。内置模式通常不产生默认 `ask`：工作区只读允许读类、拒绝写类和命令；工作区读写直接允许读写，`exec_command` 与 `job_input` 都要求 Runner 实现 `core.WorkspaceCommandRunner`，其中 `exec_command` 预检允许的在沙箱内执行、可识别的沙箱外命令返回 `ask` 走一次人工审批，`job_input` 只发给同一沙箱会话内启动的作业，从不申请沙箱外；完全权限在硬限制内允许。完整矩阵见[权限与审批](../05-workspace/permissions.md)。

宿主 `Authorize` 只能收紧基线。`deny` 直接拒绝，`allow` 不能覆盖 `review`、`ask` 或 `deny`。自动审批下，宿主显式 `ask` 先交人工，`AllowOnce` 后对仍需评审的操作调用独立 Reviewer。Reviewer 返回 `ask` 时需要新的人工决定，`deny` 直接结束本次调用并返回 `AUTO_REVIEW_DENIED`。评审失败返回 `State=Denied` 和 `AUTO_REVIEW_FAILED`，不转人工、不执行。独立 Agent 遇到 `review` 返回 `core.ErrReviewRequired`，遇到 `ask` 返回 `core.ErrApprovalRequired`。见[审批评审](../03-runtime/approval-review.md)。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Policy().Check(ctx, "t1", call)` | `Decision` | 返回 `allow`、`deny`、`ask` 或 `review` 及原因；`review` 只是预检 |
| `e.Policy().Set(ctx, "scope1", core.ReadOnly, app.Expect(3))` | `Receipt` | 改变范围策略，失效的旧许可不能再消费 |
| `e.Policy().Revoke(ctx, "grant1", "撤销写权限")` | `Receipt` | 传入当前 grant.ID，将作用域降为只读，已完成的写入不会撤销 |

<a id="approvals"></a>

## 审批决定

Reviewer 返回 `ask` 时，App 创建 `Approval`，原调用返回 `Pending` 和 `ApprovalID`。`ReviewID` 关联原评审，`Arguments` 保存本次工具参数，`Risk` 包含风险等级和确认原因。审批前不得执行。用 `e.Approvals().Resolve` 提交 `core.AllowOnce` 只允许原请求执行一次，不再调用 Reviewer。提交 `core.Deny` 则终止本次调用。两种决定都保留原 `ask` 审计。

宿主显式 `ask` 和工作区读写的沙箱外命令也走这套接口。沙箱外批准只对该条前台命令有效。宿主负责验证审批人身份并限制谁可调用 Resolve。缺证据、过期、目标变化或版本冲突时刷新详情，不自动批准。批准只放行原请求，拒绝后不可改走 Shell。

人工批准后，前台工具仍受所属任务的停止请求约束。停止主任务或子任务时，App 会通知正在执行的前台工具，并等待执行回执再确认任务终态。无法核实执行结果时，工具回执标为 `Unknown`，按原 `ActionID` 对账，不自动重发。已经转为后台作业的命令按作业 ID 单独停止，退出以作业回执为准。

```go
func decide(ctx context.Context, e *app.Engine, approvalID string,
    ask func(app.Approval) core.Choice) (core.ToolResult, error) {
    item, err := e.Approvals().Get(ctx, approvalID)
    if err != nil {
        return core.ToolResult{}, err
    }
    decision := app.Resolution{ApprovalID: item.ID, Choice: ask(item)}
    receipt, err := e.Approvals().Resolve(ctx, decision, app.Expect(item.Version))
    if err != nil {
        return core.ToolResult{}, err
    }
    return e.Tools().Result(ctx, receipt.CallID)
}
```

ask 应展示审批记录中已有的目的、路径、差异、命令、风险和截止时间。部分字段可为空，信息不足时请拒绝。Resolve 校验原调用与审批版本，通过后继续执行该调用。若 Result 的状态为 Unknown，传其 ActionID 给 Actions.Reconcile。

自动审批的审计与人工审批分开。用 `e.ApprovalReviews(ctx, runID, app.Page{Limit: 20})` 按运行分页读取 `app.PageOf[app.ApprovalReview]`：包含模型、policy 版本与提示摘要、证据/参数摘要、`Decision`、`Risk`、`Reason`、`FailureReason`、`StaleReason`、尝试次数、时间、消费时间和 `Usage`，不含原始 prompt、参数或工具输出。字段与失败码见[审批评审](../03-runtime/approval-review.md#7-审计与清理)。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Approvals().Pending(ctx, "scope1")` | `[]Approval` | 列出待处理申请 |
| `e.Approvals().Get(ctx, "ap1")` | `Approval` | 读取当前可用的目的、路径、差异、命令、期限与目标摘要 |
| `e.Approvals().Resolve(ctx, app.Resolution{ApprovalID: "ap1", Choice: core.Deny, Reason: "只生成补丁"}, app.Expect(1))` | `Receipt` | 原子消费决定，回执带 CallID 与 ActionID |
| `e.ApprovalReviews(ctx, "r1", app.Page{Limit: 20})` | `PageOf[ApprovalReview]` | 按运行读取 AI 审批评审的记录，不触发模型 |

<a id="actions"></a>

## 副作用与对账

外部写入超时后，缺少已停止或未执行的证明时保持 Unknown，恢复使用原操作 ID。 自定义 Runner 还需实现 `app.Reconciler` 才能查询未知动作。缺少该能力时返回 ErrUnsupported。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Actions().Reconcile(ctx, "action1")` | `Receipt` | 向原执行端查证，不重复派发 |

<a id="nodes"></a>

## Runner 与节点

通过 `app.Open(ctx, app.Config{Model: model, Nodes: connector})` 注入 `app.NodeConnector`，远端握手、身份核验和断开连接由宿主实现。App 记录节点资料。执行命令另需 Runner（自动审批不再要求宿主先提供 `Authorizer`），连接节点不会自动绑定命令执行器。选择项目目录和 Git 现场见 [App 工作区](app-api.md#workspaces)。

本机执行由 [`runner/local`](../../runner/local/README.md) 提供：`r, err := local.New(local.Config{Root: root})`，再用 `app.WithRunner(r)` 或 `Config.Runner` 注入，结束时 `defer r.Close()`。工作区根目录必须与 Runner 的根目录一致。自动审批与完全权限的本地命令默认不强制沙箱。参数和脚本可按宿主权限访问工作区外的路径。内置文件路径和 `cwd` 仍须相对工作区，显式 `local.Config.Sandbox` 和硬策略仍生效。工作区读写仍需沙箱预检。后台与 TTY 还需 `toolset.Jobs`。远端执行与跨进程恢复仍在规划中。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Nodes().Connect(ctx, app.NodeConfig{Name: "linux", Endpoint: "ssh://build"})` | `Node` | 握手并验证身份和能力 |
| `e.Nodes().List(ctx, app.Page{})` | `PageOf[Node]` | 列出本主体可使用的节点 |
| `e.Nodes().Disconnect(ctx, "n1")` | `Receipt` | 断开连接，保留未确认动作 |

<a id="tasks"></a>

## 任务树与尝试

用 `Tasks().Create` 在运行中添加手工进度项，不会启动模型或继承父任务工具。需要真正执行的子任务时用 [DelegateTo 或 Spawn](#delegation)。手工任务等待依赖时为 Queued，记录进度不能直接判定成功。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Tasks().List(ctx, "r1")` | `[]Task` | 读取整个任务树及父子依赖 |
| `e.Tasks().Get(ctx, "t1")` | `Task` | 读取进度、等待原因与证据 |
| `e.Tasks().Create(ctx, app.TaskSpec{ParentID: "t1", Goal: "复现超时", Criteria: []string{"记录退出码"}})` | `Task` | 挂接同一运行并核验依赖 |
| `e.Tasks().Update(ctx, app.Progress{TaskID: "t2", Note: "已复现"}, app.Expect(2))` | `Task` | 记录进度，不能自判成功 |
| `e.Tasks().Retry(ctx, "t2", app.Key("retry1"))` | `Attempt` | 手工任务可重开。已失败、未交付报告且无重复写入风险的模型子任务可创建新尝试并重新调度，详见[重试条件](core-ledger.md) |

<a id="agents"></a>

## 角色、派发、通信与回传

<a id="delegation"></a>

### 在会话中启用子 Agent

**启用委派工具就能用[默认子 Agent](#subagents)。** 需要专业角色时，用 `Delegates` 追加，之后照常调用 `s.Chat`。要求本轮必须安排某项检查时，加上 `app.DelegateTo`。宿主需要控制正在执行的任务时，再使用 [Spawn 和 WaitAll](#manual-spawn)。三种入口共用同一套角色、权限、预算和调度逻辑。

```go
func analyzeLogin(ctx context.Context, dir, root string) (app.RunResult, error) {
    e, err := app.Open(ctx, app.Config{
        DataDir: dir, ModelID: "mock/demo", Root: root, Mode: core.ReadOnly,
        Toolset: toolset.Coordinator().With(
            toolset.Files, toolset.ArtifactRead, toolset.ChildReport,
        ),
    })
    if err != nil {
        return app.RunResult{}, err
    }
    defer e.Close()
    s, err := analysisSession(ctx, e)
    if err != nil {
        return app.RunResult{}, err
    }
    return s.Chat(ctx, "分析登录超时的原因，指出还缺哪些测试。")
}

func analysisSession(ctx context.Context, e *app.Engine) (*app.Session, error) {
    return e.Sessions().Create(ctx, app.SessionConfig{
        Title: "登录超时排查",
        MainToolset: toolset.Coordinator(),
        Delegates: []app.Delegate{app.Researcher(), app.Reviewer()},
    })
}

func requireBoth(ctx context.Context, s *app.Session) (app.RunResult, error) {
    return s.Chat(ctx, "汇总两份证据，列出仍未验证的推断。",
        app.DelegateTo("researcher", "定位登录请求的超时设置，给出文件和行号"),
        app.DelegateTo("reviewer", "核对现有测试能否覆盖超时分支，列出遗漏"),
    )
}
```

`analyzeLogin` 使用[只读宿主配置](core-toolsets.md#host)。主模型可以直接回答、委派一次或并行拆分。将最后一行换成 `return requireBoth(ctx, s)`，App 就在主模型第一次生成前安排两项指定任务，按声明顺序交回结果，主模型负责汇总。调用方用 `answer.State` 与 `answer.Reason` 区分完整回答和未完成项。长驻宿主还可在关闭 Engine 前调用 `e.Tasks().List(ctx, answer.RunID)` 查看实际产生的任务。

上面和下文的 `mock/demo` 只用于离线演示调用方式。验证自动委派可运行 `go test ./app -run '^ExampleSession_Chat$' -v`。要在真实工作区分析文件，请改用 `app.Config{DataDir: dir, Model: client, Root: root, Mode: core.ReadOnly, Toolset: toolset.Coordinator().With(toolset.Files, toolset.ArtifactRead, toolset.ChildReport)}`，其中 client 能按当前工具 Schema 返回 Calls 并处理子任务报告。

<a id="subagents"></a>

### 默认子 Agent 和自定义子 Agent

只需要一个通用助手时，在宿主启用 `toolset.Delegation`，创建会话就能用。以下主模型可以读文件并委派，默认子 Agent 沿用它当前的模型与文件工具，单独执行任务。用 `s.Chat(ctx, "排查超时")` 让主模型自行决定，或像下例一样指定本次检查。

```go
func askDefault(ctx context.Context, dir, root string) (app.RunResult, error) {
    e, err := app.Open(ctx, app.Config{
        DataDir: dir, ModelID: "mock/demo", Root: root, Mode: core.ReadOnly,
        Toolset: toolset.ReadOnly().With(toolset.Delegation),
    })
    if err != nil {
        return app.RunResult{}, err
    }
    defer e.Close()
    s, err := e.Sessions().Create(ctx, app.SessionConfig{})
    if err != nil {
        return app.RunResult{}, err
    }
    return s.Chat(ctx, "汇总证据", app.DelegateTo("default", "定位登录超时设置"))
}
```

**`Delegates` 只列出额外角色。** 启用委派后，App 自动提供 `default`。下面只配置三个自定义角色，主模型可以在四个角色中选择。

沿用上例的 Engine，固定模型用[已登记模型的 ID](#models)。`When` 告诉主模型何时选它，`Prompt` 是给子模型的独立指令，`DelegateTo` 的第二个参数才是本次工作。无需先保存模板和角色。

```go
func customSession(ctx context.Context, e *app.Engine, auditModelID string) (*app.Session, error) {
    return e.Sessions().Create(ctx, app.SessionConfig{
        Delegates: []app.Delegate{
            {
                Name: "locator", When: "Trace calls and locate configuration sources.",
                Prompt: "Follow the call chain to the source of the setting. Cite files and line numbers.",
            },
            {
                Name: "test_auditor", When: "Find gaps in test coverage.",
                ModelID: auditModelID,
                Prompt: "Compare each branch with the assertions. Separate inferences from verified facts.",
                Toolset: toolset.Only("grep", "read_file"),
                Mode: core.ReadOnly,
            },
            {
                Name: "editorial", When: "Polish the conclusion using the supplied material.",
                Prompt: "Keep evidence IDs intact. Use only the facts provided.",
                Toolset: toolset.None(),
            },
        },
    })
}

func auditLogin(ctx context.Context, s *app.Session) (app.RunResult, error) {
    return s.Chat(ctx, "汇总成一份排查报告。",
        app.DelegateTo("locator", "找到登录请求超时配置"),
        app.DelegateTo("test_auditor", "检查 login_test.go 中的超时断言"),
    )
}
```

假设父实例当前使用模型 M1，具备文本文件工具和委派能力，传入的 auditModelID 为 M2。对同一个会话分别派发，预期如下。

| 角色 | 实际模型 | 子角色指令 | 可用的工作工具 |
|---|---|---|---|
| `default` | M1 | 内置通用执行和回传说明 | 父级的文本文件工具 |
| `locator` | M1 | 追踪来源 | 父级的文本文件工具 |
| `test_auditor` | M2 | 核对断言 | 仅 grep、read_file |
| `editorial` | M1 | 润色已给材料 | 空集。通过结构化最终答复回传 |

#### 启用委派后有哪些角色

| SessionConfig.Delegates | 授权筛选前的候选 |
|---|---|
| 省略、nil 或 `[]app.Delegate{}` | `default` |
| `[]app.Delegate{app.Reviewer()}` | `default`、`reviewer` |
| `[]app.Delegate{app.Researcher(), app.Reviewer()}` | `default`、`researcher`、`reviewer` |
| 上面的 customSession | `default`、`locator`、`test_auditor`、`editorial` |

- **选择。** [agent_spawn](core-tools.md#tool-45) 省略 role 或 `SpawnOptions{Task: ...}` 省略 ProfileID 时，选择 `default`，与列表顺序无关。默认助手未获授权时拒绝这次派发。显式指定未知或不可用的角色时返回错误，不改派其他角色。
- **保留名称。** App 只注册一次 `default`。内联定义或已发布角色占用这个名字时，创建会话返回 ErrInvalid。
- **专业角色。** `app.Researcher()` 负责定位实现，`app.Reviewer()` 负责复核风险，两者显式配置只读模式和 `toolset.Reviewer()`，模型仍继承。
- **授权。** App 先合并候选，再统一核验项目、会话和父任务的授权。主模型主动派发还需要在 MainToolset 的有效范围内使用 `agent_spawn`。
- **关闭委派。** 通过会话级 Toolset 排除 `agent_spawn`，例如仅保留文件读取的 `app.SessionConfig{Toolset: toolset.ReadOnly()}`。此时模型、DelegateTo 和直接 Spawn 都不能派发。

#### 每次派发怎样解析配置

| 配置 | 未指定 | 显式设置 |
|---|---|---|
| ModelID | 接纳时直接父实例当前绑定的模型和连接，即使该实例尚未发送首个请求 | 使用该角色绑定的模型，检查访问范围、模型能力和预算。不可用时报告失败，不静默换回父模型 |
| ReasoningEffort | `nil` 继承直接父任务实际使用的等级 | `new("")` 使用模型默认值，`new("high")` 等指定角色等级。内联角色使用 `app.Delegate`，已发布的角色使用 `app.Profile` |
| Prompt | 内置通用子任务指令 | 追加自定义角色文本或模板，保留强制规则、当前任务和报告契约。独立上下文不复制父角色私有指令、完整历史或其他子任务 |
| Toolset、Tools | 两者均未设置时继承父实例可直接使用的工具候选及版本 | 以明确声明的集合替换继承值，再核验整棵树的上限。None 关闭所有模型工具。详见[候选与加载规则](core-toolsets.md#host) |
| Mode | 继承父任务实际访问范围 | 只能收窄。只读限制不能通过换模型或换工具解除 |

**思考等级。** 创建子任务时先读取角色指定的等级，未指定时继承直接父任务的实际请求等级。目标模型支持该等级时原样使用，否则按 `minimal`、`low`、`medium`、`high`、`xhigh`、`max` 的顺序向下选最近的可用等级。例如角色指定 `xhigh`，子模型最高支持 `high`，则子任务使用 `high`，它再委派时下级默认从 `high` 开始匹配。`none` 和扩展等级只接受精确匹配。等级为空或没有合适等级时，子任务使用提供商默认值。父级后续调整等级只影响新派发的任务。

创建会话时冻结角色定义和继承规则。派发时把模型 ID、提示词、工具版本和模式等信息写入任务和实例记录。父级后来切换到 M3，下一次 default 与 locator 用 M3，test_auditor 仍用 M2，已启动的实例保留原模型 ID。恢复时需由宿主重新提供同名的模型、外部服务和工具版本。撤权始终生效。用 `e.Context().Snapshot(ctx, turnID)` 核对该轮实际使用的 ModelID、Sections 和 Tools。

**指定任务。** `app.DelegateTo("test_auditor", "核对测试覆盖")` 可用于 Chat、Send、SendParts。多个选项按声明顺序记录，接纳的任务可并行。本轮关闭主模型自主追加派发，下一轮恢复会话设置。

**单次选模型。** 宿主可以给未固定模型的自定义角色传 `SpawnOptions.ModelID`，例如 `e.Agents().Spawn(ctx, parent, app.SpawnOptions{ProfileID: profile.ID, ModelID: auditModelID, Task: "检查遗漏"})`。与固定模型或 default 的继承绑定冲突时返回 ErrConflict。模型侧工具只接收角色、任务、隔离选择和必要资料。

**委派资料。** `SpawnOptions.ArtifactRefs` 对应 `agent_spawn.artifact_refs`，逐项核验父任务能否访问，`agent_send` 只可重用原派发引用。`SpawnOptions.Files` 对应 `files`，仅传递工作区相对路径提示，不授予文件或成果权限。`Isolation: "read_only"` 可显式收窄为只读。请求 `isolated` 时必须取得独立工作区，失败不会改为共享写入。

<a id="saved-profiles"></a>

### 跨会话复用已发布的角色

需要版本化模板或在多处引用同一个角色时，用 SaveTemplate 与 SaveProfile，再通过 ProfileID 绑定。示例沿用 [openHost](core-toolsets.md#host)。只发布角色不会把它开放给所有会话。

```go
func testingSession(ctx context.Context, e *app.Engine) (*app.Session, error) {
    template, err := e.Context().SaveTemplate(ctx, app.Template{
        Name: "test-audit", Source: "Compare code with tests. Cite file locations and identify checks you did not run.",
    })
    if err != nil {
        return nil, err
    }
    profile, err := e.Agents().SaveProfile(ctx, app.Profile{
        Name: "test_auditor", Mode: core.ReadOnly, Prompt: template,
        Toolset: toolset.Reviewer(),
    })
    if err != nil {
        return nil, err
    }
    return e.Sessions().Create(ctx, app.SessionConfig{
        MainToolset: toolset.Coordinator(),
        Delegates: []app.Delegate{
            {ProfileID: profile.ID, When: "Check test gaps and edge cases."},
        },
    })
}
```

创建成功后可直接调用 `s.Chat(ctx, "审查登录测试", app.DelegateTo("test_auditor", "检查超时断言"))`。同一个 profile.ID 可供多个会话复用。

- **内联定义**填 Name、When 及可选差异。App 将其保存为会话私有的不可变角色修订，Prompt 按原文存储，不执行模板插值。
- **引用定义**只填 ProfileID 和 When，名称、模型、提示词和工具来自指定修订。需要改变配置时保存新修订。两种写法共用相同的派发与继承规则。
- 两种写法混用、名称冲突、用途为空、未知角色或空任务返回 ErrInvalid，缺少必要能力返回 ErrUnsupported，违反授权返回 ErrDenied。创建时校验角色，发送时校验指定任务，再按当前授权逐项接纳。重开会话不追随新版角色。

### 一次委派如何回到主对话

三种派发路径都会检查 `agent_spawn`，省略角色名时传给策略的是 `default`。自动审批下，主模型的工具调用、宿主直接调用 `Spawn` 和指定 `DelegateTo` 都要经过独立 Reviewer。宿主策略不能放宽基线。模型调用遇到宿主 `ask` 时先走人工确认，宿主直接派发和计划派发遇到宿主 `ask` 或 `deny` 时拒绝派发。

Reviewer 返回 `deny` 时禁止派发。返回 `ask` 时，三种路径都等待人工决定。`Chat` 会返回 `WaitReason=approval` 和 `ApprovalID`。直接调用 `Spawn` 会等待决定，宿主应在另一个协程或客户端通过 `Approvals.Pending` 和 `Approvals.Resolve` 处理审批。人工允许后按原始委派参数创建一个子任务。等待期间约束变化、取消或审批过期均不能启动子任务。

1. **接纳。** 自主模式由主模型调用 [agent_spawn](core-tools.md#tool-45)。指定模式把有序的角色和任务计入请求摘要，先将派发计划随 Run 持久化，再启动子任务。用原请求键与序号去重，模型调用按稳定工具调用键去重。重放不重复启动或计费。
2. **执行。** 接纳时创建同一 Run 下的子 Task 和实例，尝试次数从 1 开始。每轮生成前检查并预留预算。主任务和子任务默认不限模型调用轮数。`Config.MaxSteps` 与 `SpawnOptions.MaxSteps` 为 0 时不额外限制，负数无效。子任务采用两者中较小的正数上限。默认允许派发一层子 Agent，每个 Run 最多 16 个子实例，同时活跃的子实例最多 8 个，可在 Config 中设置 MaxDepth、MaxChildren 和 MaxParallel。深入委派仍受父级权限和预算约束。超额时逐项拒绝。
3. **回传。** 子角色可通过 `agent_result` 提交结构化报告，或直接输出同结构 JSON。普通文本作为结论。结论缺失、有阻塞项、成果引用不可用，或指定 Criteria、`ReturnForm: "report"` 后没有证据时，结果为 Partial。App 校验成果可见性，证据内容还需主模型或宿主复核。
4. **续接。** 自主模式在下一次模型请求前收集已结束的直属子任务，其他子任务可继续执行。`agent_wait`、主动收集和收尾汇总共用执行检查点中的交付标记。父任务准备结束时等待剩余结果，收到新的进度消息可继续对话。指定委派仍在主模型首次生成前等待。进度和报告均作为不受信任的资料进入父任务上下文。重启遇到无法确认的外部操作应先查询结果。
5. **收尾。** Chat 遇到审批或提问时可先返回，用 RunID、WaitReason 和 ApprovalID 继续处理。指定委派全部被拒绝时运行失败，主模型汇总成功但有部分拒绝或子任务未成功时返回 Partial。调用方取消等待只中止本地等待，需要终止执行时显式[取消运行](#runs)。

配置为「跟随会话」的角色保留空模型绑定，派发时才读取父任务当前的模型。固定角色在创建会话或空闲更新配置时记录模型路由。运行中换模不重建角色快照，也不更换已有子实例的模型。无法使用的角色不进入可选列表，按名称请求时可得到配置缺失、未启用或未授权的原因。派发先检查角色与执行资格，再在事务外解析模型，提交前复核绑定。失败不会替换成另一家提供商。

获准使用 `toolset.ChildReport` 的子任务可以调用 `agent_progress` 给直属父任务发消息并继续工作。消息正文和父任务收件箱在同一事务中保存。消息携带独立 ID，不计为用户授权或新的委派。`ChildResult.Reason` 与 `Next` 分别说明失败类别和建议处理方式，未知错误保留通用提示。单个子任务结束时释放活跃名额，已创建的实例仍计入本次运行的累计上限。

### 子 Agent 的停止和续聊

工作台以当前 Run、任务和子实例的状态共同确定可用操作。停止主运行会通知所有活动后代。单独停止子 Agent 只影响该分支。子任务的 `CancelRequested` 表示已提交停止请求，实际结果以 `agent.finished` 或 `Agents.Result` 为准。用户主动停止记为 `user_stopped`，父模型中断和删除会话引起的停止记为 `parent_stopped`。后者不授予续聊资格。

| 状态 | 用户可以做什么 | 处理方式 |
| --- | --- | --- |
| 运行中 | 发消息或停止 | 新消息进入该任务的收件箱 |
| 正在停止 | 等待停止确认 | 收到终态前不能发起下一次尝试 |
| 用户已停止 | `AgentActivity.CanContinue` 为真时发消息 | 保留原停止记录，用新的任务和实例接收本次指令 |
| 成功、部分完成、失败或结果未知 | 查阅报告或核对回执 | 不自动重放，也不接受停止后的续聊请求 |

宿主通过 `Agents.Send` 向活动子任务追加消息。模型的 `agent_send` 只可向活动实例投递消息，不能为已停止的任务创建新实例。

用户向已停止子任务发送时，宿主把 `AgentActivity.SessionVersion` 和 `AgentActivity.Version` 分别作为会话和任务版本提交。请求键与两项版本绑定，重复提交同一请求可取回相同的目标。

```go
target, err := session.ContinueAgent(ctx, app.AgentFollowup{
    RunID: runID, TaskID: taskID, SessionVersion: agent.SessionVersion, Text: text,
}, app.Expect(agent.Version), app.Key(key))
```

工作台 `agentControl` 的 `send` 请求附带 `sessionVersion`，成功后用返回的 `runID` 和 `taskID` 打开目标。原主运行仍可接纳委派时，续聊计入该运行的累计委派数和预算。原主运行结束且会话空闲时，创建 `Run.ChildConversation` 为真的独立运行。此时根任务只等待子任务，主模型不接收续聊内容，主会话正文不增加消息。主输入只可用纯文本回答该运行当前的阻塞问题。

每次续聊重新核对工作区、会话、父子归属、角色、模型、权限和预算。只向新任务传递原目标、授权资料、有限的近期可见对话和已核实的工具状态。命令派发、进程退出码和超时分别标记，待核实的作业会提示先确认结果。缺失或结果未知的调用回执阻止续聊。旧工具参数、返回正文、未执行提案、审批、进程句柄和模型推理状态都不迁移。用户可在子任务详情中查看此前的对话。

续聊须通过宿主对消息和委派的两项策略检查。需要自动审批时，用本次用户指令和实际委派参数重新评审一次。只读子任务也保留继承的评审要求。只有明确允许的决定才能随新任务创建一并消费。旧任务已经停止，无法再受理人工审批。评审要求询问、拒绝、失败或核验时绑定已变化，均不启动任务。用户对该子任务的新指令只进入目标的审批上下文。主任务执行时，已消费的用户追加保存在执行帧中。用户停止的轮次不把首条消息和追加写入后续审批的授权依据。续聊引用这些内容时只作对话背景。

<a id="manual-spawn"></a>

### 宿主直接控制活跃父任务

仅当宿主已持有正在执行且可委派的父任务时使用。下例的 profile 是创建会话时已列入 Delegates 的自定义版本。需要从第一轮确保派发时使用上面的 DelegateTo，避免先 Send 再 Spawn 时父任务已经结束。

```go
func reviewers(ctx context.Context, e *app.Engine, parent, batch string, profile app.Profile) ([]app.ChildResult, error) {
    var ids []string
    for i, goal := range []string{"核对超时逻辑", "核对测试覆盖"} {
        child, err := e.Agents().Spawn(ctx, parent, app.SpawnOptions{
            ProfileID: profile.ID, Task: goal, MaxSteps: 8,
            Criteria: []string{"返回可追溯的证据"}, ReturnForm: "report",
        }, app.Key(fmt.Sprintf("%s/child/%d", batch, i)))
        if err != nil {
            return nil, fmt.Errorf("已接纳 %v，派发失败 %w", ids, err)
        }
        ids = append(ids, child.ID)
    }
    return e.Agents().WaitAll(ctx, ids)
}
```

batch 是本次逻辑派发前保存的唯一标识。重发复用相同输入。第二项被拒绝时，第一项仍可 List 和 Result。模型与工具按[继承规则](#subagents)解析。`ReturnForm: "report"` 要求报告具备证据。`Constraints` 和 `Deliverables` 可随派发保存，尚无通用的自动验收器。Isolation 可以省略，也可选 `shared`、`read_only` 或 `isolated`。并行写入需要[独立工作区和租约](core-state.md)。启用 [本地工作树模式](../05-workspace/worktrees.md#local-worktrees) 后，`app.WorktreeRunner` 可为具备写工具的子任务自动分配工作区，拒绝可写的 `shared`。`isolated` 可省略 `Workspace` 由 Runner 新建，也可由宿主提供经过复核的 `WorkspaceRef`。`Child` 和 `ChildResult` 保留工作区引用，自动建树时也保留 `BaseCommit`。运行后用事件 TurnID 读取 Context.Snapshot 核对实际模板。限额、交接与失败处理见[委派协议](../04-agents/agents.md)。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Agents().SaveProfile(ctx, app.Profile{Name: "test_auditor", Prompt: template, Mode: core.ReadOnly})` | `Profile` | 发布版本化角色，未配置模型与工具时保留继承规则 |
| `e.Agents().Spawn(ctx, "t1", app.SpawnOptions{Task: "核对配置来源"})` | `Child` | 委派给已启用的 default，返回实例 ID 和实际 ModelID |
| `e.Agents().Spawn(ctx, "t1", app.SpawnOptions{ProfileID: profile.ID, Task: "审查补丁"})` | `Child` | 仅限当前父任务可委派的角色版本，接纳后立刻返回，超额逐项拒绝 |
| `e.Agents().List(ctx, "t1")` | `[]Child` | 查询直接子任务和实例标识 |
| `e.Agents().Send(ctx, "a1", "附上复现步骤")` | `Receipt` | 按委派关系发送追加消息。可用 `app.Expect(task.Version)` 核对子任务版本 |
| `e.Agents().WaitNext(ctx, app.ChildWatch{IDs: []string{"a1","a2"}, After: 8})` | `Event` | 等下一条进度、消息或完成事件 |
| `e.Agents().WaitAll(ctx, []string{"a1", "a2"})` | `[]ChildResult` | 等全部终态，按输入顺序返回，部分失败也有结果 |
| `e.Agents().Interrupt(ctx, "a1", "结束本分支")` | `Receipt` | 可用 `app.Expect(task.Version)` 核对子任务版本。传播取消并等待执行回执，已提交请求后等待超时仍返回 `CancelRequested` 回执和超时错误 |
| `e.Agents().SubmitResult(ctx, app.ChildReport{Conclusion: "已复现", Evidence: []string{"ev1"}, Ran: []string{"unit"}})` | `Receipt` | 仅限运行时绑定身份的子实例。普通宿主上下文返回 ErrDenied，子模型用 agent_result 或最后一轮报告 |
| `e.Agents().Result(ctx, "a1")` | `ChildResult` | 按实例读取最终报告及可见成果，需另行核对证据 |
| `e.Agents().Handoff(ctx, app.Transfer{TaskID: "t1", TargetID: "a2", PacketRef: "art1"}, app.Expect(2))` | `Receipt` | 发出交接提议，控制权保持原状 |
| `e.Agents().Accept(ctx, "handoff1", app.Expect(2))` | `Receipt` | 确认交接后更新控制者和版本，向同作用域目标投递指定的成果引用，不转移运行中的模型请求或扩大工具权限 |

<a id="memory"></a>

## 记忆与来源

记忆按作用域保存文本和来源，当前按文本子串检索。宿主服务方法接受作用域或记录 ID，调用前由应用校验用户权限。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Memory().Save(ctx, app.Memory{Scope: "scope1", Text: "测试用 UTC", Source: "msg8"})` | `Memory` | 登记来源和范围 |
| `e.Memory().Search(ctx, "scope1", "UTC")` | `[]Memory` | 按授权检索 |
| `e.Memory().Forget(ctx, "mem1")` | `Receipt` | 删除当前记忆并使其退出检索，外部副本由宿主另行清理 |

<a id="extensions"></a>

## 技能、MCP 与扩展

通过 `app.Open(ctx, app.Config{Model: model, Extensions: source})` 注入 `app.ExtensionSource`。技能目录、服务器列表与刷新由宿主提供。当前 App 没有通用 MCP 传输客户端，产品需要的具体调用可通过可信工具注册。MCP 资源和模板参数见[适配器入口](core-tools.md#tool-87)。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Extensions().Skills(ctx, "t1")` | `[]Skill` | 先列出名称和简述 |
| `e.Extensions().LoadSkill(ctx, "t1", "project/review")` | `Skill` | 载入正文，下轮生效 |
| `e.Extensions().Servers(ctx, "scope1")` | `[]Server` | 列出已授权的 MCP 服务 |
| `e.Extensions().Refresh(ctx, "srv1")` | `Receipt` | 重新发现目录 |

<a id="artifacts"></a>

## 成果与证据

宿主可按 ID 获取元数据，按返回的 Ref 读取小型成果。调用宿主 API 前由应用验证访问权限，模型工具另按任务范围检查可见性。工作区快照、代码评审和交付由 App 管理。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Publish(ctx, taskID, "report.md", []byte("复核通过"))` | `Artifact` | 用已有任务绑定成果范围。每次发布创建新的 ID，通过返回的 Ref 精确读取 |
| `e.Artifacts().Get(ctx, "art1")` | `Artifact` | 读取元数据和完整性摘要 |
| `e.Artifacts().Read(ctx, "art1@v1")` | `[]byte` | 返回小型成果完整内容并核对摘要。当前单个成果最大 4 MiB |

## 实现边界和失败路径

| 条件 | 返回或处理 | 调用方下一步 |
|---|---|---|
| 未支持的能力、未找到版本 | ErrUnsupported、ErrNotFound | 检查部署能力与资源版本，不自动换用别的模型或工具 |
| 参数错误、同键异参、缺控制版本 | ErrInvalid、ErrConflict、ErrVersionRequired | 用 errors.Is 识别，刷新对象并确认新意图 |
| 工具拒绝或等待审批 | ErrDenied 或受控的 ToolResult，含 Failure、ApprovalID | 按拒绝原因停止或等审批，不自行绕过 |
| 并发、深度、预算超限 | ErrLimit、ErrBudgetExceeded | 显式报告未接纳项，保留已接纳子任务 |
| 无法确认副作用 | State 为 Unknown，保留 ActionID | 对账后再决定是否允许重试，禁止盲目重放 |

**本地验证**　在仓库根目录执行 `go test ./...`。可运行示例在 [example_test.go](../../app/example_test.go)，已有客户端对接见 [host_test.go](../../app/host_test.go)，外部包使用公开接口关闭并重开持久化会话见 [persistent_host_test.go](../../app/persistent_host_test.go)，重启与未决调用见 [restart_test.go](../../app/restart_test.go)，模型与会话集成见 [runtime_test.go](../../app/runtime_test.go)。对照 [6 张跨数据库表的字段和约束](core-schema.md#core-storage)、[Ent Schema](../../app/internal/store/ent/schema/) 与[真实库验证](../../app/relational_test.go)检查持久化结果。

<a id="types"></a>

## 公开接口与数据类型

<a id="adapters"></a>

按包查阅签名，避免把两个包的类型混在同一个声明中。

| 需求 | 定义 |
| --- | --- |
| 引擎选项与已有应用接入 | [App 适配器](../../app/adapters.go)、[引擎](../../app/engine.go) |
| 会话、任务、事件、审批、分区读写契约 | [App 公开类型](../../app/types.go)、[会话](../../app/sessions.go) |
| 模型、消息和工具类型 | [Core 类型](../../core/types.go)、[模型](../../core/model.go) |
| 独立历史与执行快照 | [历史运算](../../core/history.go)、[单轮执行](../../core/turn.go) |

在模块根目录运行 `go doc -all ./app` 和 `go doc -all ./core` 可以查看所有公开签名。
