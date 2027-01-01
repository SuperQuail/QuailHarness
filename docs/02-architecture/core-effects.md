# App 工具执行、审批与扩展接入

[预设工具集](core-toolsets.md) · [模型参数手册](core-tools.md) · [App API](app-runtime.md#tools) · [数据表](core-schema.md) · [离线集成测试](../../app/effects_test.go)

调用方通常只需要 `s.Chat(ctx, text)`。宿主在创建 Engine 时决定哪些工具可选、是否用显式 `ask` 要求人工审批、由谁执行。自动审批时，App 对可信内置调度和[受限本地读取](core-api.md#automatic-read)使用程序规则，其余操作由独立 Reviewer 判断意图与风险。模型使用本轮收到的定义。任务、运行、审批、作业归属和动作 ID 由 App 管理。独立 `core.NewAgent` 没有这些持久状态，以下示例都使用托管 Engine。

| 需要完成的事 | 调用入口 | 需要保存什么 |
|---|---|---|
| 确认用户看到的改动 | [检查并决定审批](#approval) | ApprovalID 和展示时的版本 |
| 查看自动审批的判决 | [审批评审](../03-runtime/approval-review.md) | ApprovalReview.ID、CallID 与本次证据摘要 |
| 核实超时写入的实际结果 | [查询回执和对账](#reconcile) | CallID、ActionID、首次提交的请求键 |
| 后台构建、查看输出、发送输入和停止 | [作业](#jobs) | Runner 持有可恢复的进程身份，客户端只使用 job_id、游标与作业归属 |
| 加载审核技能 | [技能](#skills) | 宿主目录中的名称与版本 |
| 用已有 MCP 客户端提供工具 | [MCP](#mcp) | 稳定的服务器 ID、宿主选择和可信目录 |
| 清除过期记忆 | [保留时间](#memory) | 宿主的清理计划 |
| 接入远端节点 | [节点连接](#nodes) | 已确认的节点 ID 和凭据引用 |

下面的 Go 函数共用以下包声明和导入。需要跨进程恢复时，使用 `app.Open(ctx, app.Config{DataDir: dir, ...})` 或给 `app.New` 注入持久 `Store`，重开时重新注入相同的模型与执行器。默认 `app.New` 使用内存库。

```go
package example

import (
    "context"
    "encoding/json"
    "fmt"

    "github.com/superquail/quailharness/app"
    "github.com/superquail/quailharness/core"
    "github.com/superquail/quailharness/app/toolset"
)
```

<a id="approval"></a>

## 批准用户实际看到的操作

`ExpiresAt` 为零值表示人工审批没有等待时限。`ExternalRead` 仅在主会话申请单个区外文件时开放 `core.AllowSessionRead`。超时后禁止执行原操作，详见[权限与审批](../05-workspace/permissions.md)。

收到 `RunResult.ApprovalID` 后，先读取审批详情并展示 `Purpose`、`Paths`、`Diff`、`Command`、`ReviewID`、`Arguments`、`Baseline`、`Risk`、`ExpiresAt` 中适用的字段。宿主负责验证决策者身份。以下函数将展示和提交分开，提交时沿用用户确认的版本。每次独立决策生成一个请求键，丢失响应时复用原键和输入。

```go
func inspectApproval(ctx context.Context, e *app.Engine, run app.RunResult) (app.Approval, error) {
    if run.ApprovalID == "" {
        return app.Approval{}, fmt.Errorf("当前运行没有待审操作")
    }
    return e.Approvals().Get(ctx, run.ApprovalID)
}

func decide(ctx context.Context, e *app.Engine, shown app.Approval,
    approved bool, reason, key string) (core.ToolResult, error) {
    choice := core.Deny
    if approved {
        choice = core.AllowOnce
    }
    receipt, err := e.Approvals().Resolve(ctx, app.Resolution{
        ApprovalID: shown.ID, Choice: choice, Reason: reason,
    }, app.Expect(shown.Version), app.Key(key))
    if err != nil {
        return core.ToolResult{}, err
    }
    return e.Tools().Result(ctx, receipt.CallID)
}
```

审批本身只表明用户的决定。实际操作要检查 `ToolResult.State`。版本冲突时重新展示审批。策略已经撤销或目标已变化时，旧决定不能继续用于新操作。拒绝仍可结束待审状态。用户对 `ask_user` 的回答不会产生授权。

工作区读写的沙箱外命令也走这条人工通道。Runner 实现 `core.WorkspaceCommandRunner` 时，`CheckWorkspaceCommand` 预检返回 `ask`，App 就为这次调用创建 `Approval`：`Command` 是本次调用的完整参数 JSON，`WorkspaceEscalation` 为 true，`Risk` 带一次性沙箱外执行的警告。`AllowOnce` 只放行该 `CallID` 的那一条前台命令一次；派发前复核 grant 未使用、未撤销、未过期且 `TargetHash` 一致，执行端只在 `ToolContext.WorkspaceEscalated` 为真时关闭沙箱，并且这条命令不会转入后台作业，也不能接收 `job_input`。参数、作用域、策略版本或引擎实例变化后，旧的沙箱外批准不再可用，详见[单条命令的沙箱外确认](../05-workspace/permissions.md#escalation)。

Reviewer 返回 `allow` 后，App 在派发前复核授权。只有 `ask` 进入人工确认，原调用返回 `Pending` 和 `ApprovalID`。`ReviewID` 关联评审审计，`Arguments` 保存工具参数，`Risk` 包含风险等级和询问理由。`core.AllowOnce` 仅允许原请求执行一次，不重复评审。`core.Deny` 终止本次调用。Reviewer 直接返回 `deny` 时终止调用，不转人工。评审故障与明确拒绝分开处理。详见[审批评审](../03-runtime/approval-review.md)。

`Policy.Set` 为作用域设置权限上限，后续修改需带已有版本。撤销当前策略后，该范围收紧为只读。撤销不回滚已提交的外部操作。

```go
func restrict(ctx context.Context, e *app.Engine, scope string) (app.Receipt, error) {
    return e.Policy().Set(ctx, scope, core.WorkspaceWrite)
}

func revoke(ctx context.Context, e *app.Engine, active app.Receipt) (app.Receipt, error) {
    return e.Policy().Revoke(ctx, active.ID, "项目关闭写入",
        app.Expect(active.Version))
}
```

首次设置 `WorkspaceWrite` 需要引擎本身允许写入。设置范围不能提高现有上限。工作区只读禁止写入和命令。工作区读写允许区内读写，命令需 `core.WorkspaceCommandRunner` 预检，沙箱外执行需单次人工批准。自动审批与完全权限的本地命令默认不强制沙箱。参数和脚本可按宿主权限访问工作区外的路径。内置文件路径和 `cwd` 仍须相对工作区，显式 `local.Config.Sandbox` 和硬策略仍生效。宿主 `Authorizer` 只能收紧权限。显式 `ask` 先交人工，批准后仍按原操作的风险规则判断。需要独立 Reviewer 时，若它也返回 `ask`，须就其提出的问题重新确认。注册自定义处理器时，宿主还要限制它能触达的资源。

<a id="reconcile"></a>

## 超时后核实原动作

```go
func verify(ctx context.Context, e *app.Engine, callID string) (core.ToolResult, error) {
    result, err := e.Tools().Result(ctx, callID)
    if err != nil || result.State != "Unknown" {
        return result, err
    }
    if _, err = e.Actions().Reconcile(ctx, result.ActionID); err != nil {
        return result, err
    }
    return e.Tools().Result(ctx, callID)
}
```

`Reconciler` 只查询外部系统保存的结果，不重新运行命令。Runner 可以实现 `Reconcile(context.Context, string) (core.ToolResult, error)`。MCP 动作由扩展适配器实现同一接口。返回值中的 `ActionID`、`CallID` 必须与原操作一致，结果需要有明确终态。宿主可用 `ToolContext.ActionID` 关联远端执行记录。没有对账能力时返回 `core.ErrUnsupported`，保留 Unknown。普通注册表回调没有通用对账后端。对账更新工具回执，不重跑已结束的模型轮次。

| 持久化时机 | 数据变化 |
|---|---|
| 等待审批 | [tool_calls](core-schema.md#current-buckets) 和 [approvals](core-schema.md#current-buckets) 进入 Pending，执行器尚未被调用 |
| 自动审批评审 | [approval_reviews](core-schema.md#current-buckets) 保存模型、判决、风险、理由、尝试次数和用量。`TaskVersion`、`SessionVersion` 和完整提示、证据的摘要仅供审计。免 AI 评审的调用仍有 `tool_calls` 回执 |
| 评审允许 | `ApprovalReview` 仅对原 `CallID` 有效。`ApprovalBinding` 绑定指令、任务授权、实际审批模型、策略、模式、工作区、工具定义、参数和目标。普通后台完成通知不改变授权 |
| 评审询问 | 进入 `Pending`，`Approval.ReviewID` 关联原 `ask`，等待时不得派发 |
| 评审拒绝 | `Denied` 和 `AUTO_REVIEW_DENIED`，不创建人工审批 |
| 评审失败 | `Denied` 和 `AUTO_REVIEW_FAILED`，不执行、不转人工、不回退主模型。绑定失效时记录 `FailureReason=stale` 和具体 `StaleReason` |
| 批准一次 | [grants](core-schema.md#current-buckets) 绑定策略、任务、工具、目标摘要、基线和有效期。需要记录副作用的操作写入 [effect_intents](core-schema.md#current-buckets)，状态为 Prepared |
| 直接获准 | 需要记录副作用的操作也写入 Prepared 意图，省略人工授权记录 |
| 派发 | 复核任务状态、租约、授权和目标。需要消费许可时，在同一事务内复核评审绑定、消费适用的许可并记录副作用派发状态。事务成功后进入执行器 |
| 返回结果 | 记录原调用的结果和 [effect_receipts](core-schema.md#current-buckets)。超时或丢失回执可能留下 Unknown，重启不会重发此调用。如果在批准后、派发前中断，恢复时撤销未消费的一次性授权 |
| 对账成功 | 追加来源为 reconcile 的证据，更新同一调用的状态。此前未知结果的记录保留 |

<a id="remote-receipts"></a>

### 远端工作区的回执与停止

工作台把登记 ID、版本交给 `app.Config.RemoteWorkspaceID` 和 `RemoteWorkspaceVersion`。每个引擎绑定当前 Runner 的身份、规范根、仓库和启动代次。`remote_actions` 在通用记录存储中按操作 ID 保存意图、参数摘要、目标及回执，`remote_active` 只索引未结项，`remote_recent` 保留各类最近结果，`remote_jobs` 关联手动终端的启动操作。无新增 Ent 表。所有 Runner 调用都在事务外。

- 模型写工具沿用 `tool_calls` 的派发与回执事务。手动终端通过 `Engine.RemoteTerminal` 使用 `sh`，在预检通过后保存意图，再派发。启动、输入和停止按工作区作用域和请求键去重，同键异参拒绝。终端记录不保存命令、按键正文或输出。`process_ref` 只用于后端核对和控制。
- `Engine.RemotePending(ctx)` 只读本地未结索引。`Engine.RemoteOperations(ctx)` 返回进行中和各类最近结果，仅含 `id`、`kind`、`state` 和可选 `jobID`、`exitCode`。未知结果阻止冲突写入，保留查询和核对入口。
- 手动连接并核验目标后调用 `Engine.ReconcileRemote(ctx)`。按原 ID 查询派发结果，检查 `ActionID` 和 `CallID`。SSH 的 [检查点应用](../05-workspace/checkpoints.md#ssh-变更回执) 没有工具调用，`CallID` 为空。Runner 换代可以查询历史证据，禁止向新代次发送旧作业输入或停止信号。
- 断开、禁用或退出前，在有期限的上下文中调用 `Engine.StopRemote(ctx)`，然后关闭引擎。停止请求只代表 `StopRequested`。`WaitJob` 必须核实原作业退出，保留真实状态和退出码。超时、错误、身份不符或无终态证据时保持未确认。重启后重新显式连接，只查询旧操作，不补发写入或按键。

<a id="jobs"></a>

## 后台作业与续接

下面示例在完全权限模式下提供命令与作业工具，但宿主用 `Authorizer` 把 `exec_command`、`job_stop` 和 `job_input` 显式收紧为人工审批；`job_list` 与 `job_output` 直接允许。真实的[本地 Runner](../../runner/local/README.md)仍负责可执行文件解析、目录、硬期限、进程树和输出上限；它要求工作区根目录非空，并与 `local.Config.Root` 指向同一目录，示例里的空字符串只适用于虚拟执行器。

```go
func buildEngine(model core.LanguageModel, runner core.Runner) (*app.Engine, error) {
    policy := core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
        switch tc.Call.Tool.Name {
        case "job_list", "job_output":
            return core.Decision{Verdict: "allow"}, nil
        case "exec_command", "job_stop", "job_input":
            return core.Decision{Verdict: "ask", Reason: "核对构建动作"}, nil
        }
        return core.Decision{Verdict: "deny"}, nil
    })
    return app.New(model,
        app.WithWorkspace("", core.FullAccess),
        app.WithToolset(toolset.Of(toolset.Commands, toolset.Jobs)),
        app.WithRunner(runner), app.WithPolicy(policy))
}
```

| 工具 | 模型输入 | 宿主协议 |
|---|---|---|
| exec_command | `{"argv":["go","test","./..."],"background":true}` | Runner 启动作业后返回 `{"job_id":"j1","process_ref":"worker7/g3","state":"Running"}`。job_id 不可重用，若省略 process_ref，job_id 本身必须唯一标识进程代次 |
| job_list | `{"state":"Running"}` | App 从 [jobs](core-schema.md#current-buckets) 返回可见作业，形如 `{"jobs":[{"job_id":"j1","state":"Running","exit_code":null}]}`。Runner 不实现列表 |
| job_output | `{"job_id":"j1","cursor":0,"wait_ms":500}` | App 补入 process_ref，Runner 核验代次后返回 `{"job_id":"j1","output":"ok","cursor":2,"state":"Exited","exit_code":0}`。`Exited`、`Stopped` 等终态以执行端回执为准，`wait_ms` 上限 300000 |
| job_input | `{"job_id":"j1","chars":"y\n"}` | 只写给仍在运行且以 `tty` 启动的作业，App 补入 process_ref。接受写入返回当前状态，不表示命令已成功 |
| job_stop | `{"job_id":"j1","reason":"用户要求停止"}` | Runner 发出请求可返回 `{"state":"StopRequested"}`。确认进程树退出后才返回 `{"state":"Stopped"}`，或继续用 job_output 查询 |

后台执行有两条路径：显式 `"background":true`，或 `wait_ms`（缺省 10 秒）内仍未结束而由 Runner 自动转入后台。`background` 与 `wait_ms` 需要 `job_list`、`job_output`、`job_stop`，`tty` 另需 `job_input`（`toolset.Jobs` 一次给全），缺哪一项都从 Schema 去掉；`timeout_ms`（缺省 30 秒，最大 300 秒）是硬期限，到点由 Runner 停止并回执 `timed_out`。输出超过一页时，执行端可把完整内容发布成成果，回执带 `output_ref`（分块时为 `output_refs`）。

输入给模型的结果去掉进程引用。App 不会把猜到的作业 ID 转发给执行器。发起任务可以访问自己的作业，后续同会话的根任务可以在相同授权边界下查询先前根任务的作业；子实例之间不共享作业。只读任务不能停止作业，也不发送 `job_input`；工作区读写只对同一作用域、同一沙箱会话里由沙箱内启动的作业发送它，越界批准过一次的命令不能接收输入。作业达到终态时，App 在启动它的那次运行上追加 `job.finished` 事件，数据为 `job_id`、`call_id`、`state`、`exit_code` 和可用的 `output_ref`；前提是 Runner 实现了 `WaitJob`，且该作业仍属于当前引擎实例。重启后需要持久运行库和能恢复进程映射的 Runner：本机进程随进程消失，App 把归属未知的作业标为 `Unknown`。App 不持有进程句柄，也不会重启未确认的命令。

<a id="skills"></a>

## 技能目录和参数

```go
func loadReview(ctx context.Context, e *app.Engine, taskID string) (app.Skill, error) {
    skills, err := e.Extensions().Skills(ctx, taskID)
    if err != nil {
        return app.Skill{}, err
    }
    for _, item := range skills {
        if item.Name == "project/review" {
            return e.Extensions().LoadSkill(ctx, taskID, item.Name)
        }
    }
    return app.Skill{}, core.ErrNotFound
}
```

`app.WithExtensions(source)` 接入宿主 `ExtensionSource`。需要模型自己加载时再选 `toolset.Of(toolset.Skills, toolset.Discovery)`。宿主目录按任务返回技能，App 通过 [skills](core-schema.md#current-buckets) 保存来源、修订和正文摘要。目录列表隐藏正文，加载后构造提示词时再次确认授权和内容。同名同版的正文被替换会触发冲突，更新时请发布新版本。

模型传 `{"name":"project/review","args":{"path":"main.go"}}` 时，`args` 作为单独的工具结果返回。App 不把模型提供的路径拼入可信技能指令，也不据此授予文件读取权限。

<a id="mcp"></a>

## 把已有 MCP 客户端接入聊天

`app.MCPSource` 嵌入 `app.ExtensionSource`，另需实现 `DiscoverTools` 和 `CallTool`。服务器认证、网络或本地进程传输、密钥管理和远端工具的风险分类由宿主负责。下面的适配器只允许已审核的只读查询，并通过现有业务函数调用。示例假设宿主已经核对当前用户对 `inventory` 范围的访问权。

```go
type catalogSource struct {
    lookup func(context.Context, string) (string, error)
}

func (catalogSource) Skills(context.Context, string) ([]app.Skill, error) {
    return nil, nil
}
func (catalogSource) Servers(_ context.Context, scope string) ([]app.Server, error) {
    if scope != "inventory" {
        return nil, nil
    }
    return []app.Server{{ID: "catalog", Name: "产品目录", State: "Ready"}}, nil
}
func (catalogSource) Refresh(_ context.Context, id string) (app.Server, error) {
    if id != "catalog" {
        return app.Server{}, core.ErrNotFound
    }
    return app.Server{ID: id, Name: "产品目录", State: "Ready"}, nil
}
func (catalogSource) DiscoverTools(_ context.Context, id string) ([]app.MCPTool, error) {
    if id != "catalog" {
        return nil, core.ErrDenied
    }
    def := core.ToolDef{
        Ref: core.ToolRef{Name: "lookup", Version: "1"},
        Description: "Look up a product name by SKU.",
        Schema: json.RawMessage(`{"type":"object","properties":{"sku":{"type":"string","minLength":1}},"required":["sku"],"additionalProperties":false}`),
    }
    return []app.MCPTool{{Definition: def, ReadOnly: true}}, nil
}
func (s catalogSource) CallTool(ctx context.Context, id string, tc core.ToolContext) (json.RawMessage, error) {
    if id != "catalog" || tc.Scope != "inventory" ||
        tc.Call.Tool != (core.ToolRef{Name: "lookup", Version: "1"}) {
        return nil, core.ErrDenied
    }
    var in struct{ SKU string }
    if err := json.Unmarshal(tc.Call.Args, &in); err != nil {
        return nil, err
    }
    name, err := s.lookup(ctx, in.SKU)
    if err != nil {
        return nil, err
    }
    return json.Marshal(map[string]string{"name": name})
}

func product(ctx context.Context, model core.LanguageModel,
    lookup func(context.Context, string) (string, error)) (app.RunResult, error) {
    if lookup == nil {
        return app.RunResult{}, core.ErrInvalid
    }
    policy := core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
        if tc.Scope == "inventory" && tc.Mode == core.ReadOnly {
            return core.Decision{Verdict: "allow"}, nil
        }
        return core.Decision{Verdict: "deny"}, nil
    })
    e, err := app.New(model, app.WithToolset(toolset.Of(toolset.Discovery)),
        app.WithPolicy(policy), app.WithExtensions(catalogSource{lookup: lookup}, "catalog"))
    if err != nil {
        return app.RunResult{}, err
    }
    defer e.Close()
    s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "inventory"})
    if err != nil {
        return app.RunResult{}, err
    }
    return s.Chat(ctx, "请搜索 SKU 查询工具，查一下 A100 的名称。")
}
```

1. 宿主选择 `catalog`，只向模型提供 `tool_search`。仅传 `app.WithExtensions(source)` 不自动查询服务器。
2. 根任务查询 `{"query":"SKU"}` 时，App 在当前范围内查找宿主指定的服务，校验并保存 [mcp_servers](core-schema.md#current-buckets) 元数据和工具定义。子任务不继承父任务加载的远端引用，也不自动查询宿主选择的服务器。
3. 模型按返回的限定名称和精确版本调用 `tool_search` 的 `select`，下一次模型请求才获得定义。直接编排时，宿主可以调用 `e.DiscoverMCP(ctx, taskID, "catalog")`，从返回的定义中选择 `ref`，再用 `e.Tools().Load(ctx, taskID, ref)`。
4. 策略看到限定名称，执行器收到原始的 `lookup` 及版本。服务器下线、撤权、Schema、说明或只读属性改变时，旧引用无法执行。刷新连接可调用 `e.Extensions().Refresh(ctx, "catalog", app.Key(key))`，随后重新发现并选择。
5. `MCPTool.ReadOnly` 默认为 false。宿主核实远端确为只读操作后才应指定 true。这里的传输适配器没有给模型提供任意 URL、命令或凭据输入。

<a id="memory"></a>

## 记忆到期与主动清理

模型可用 `memory_save({"text":"测试环境使用 UTC","sources":["msg8"],"retention":"24h"})`。正的 Go 时长从首次保存起算，更新正文保留原期限。也可用未来的 RFC3339 时间指定绝对截止点。`session` 限当前会话，`task` 限当前任务并在任务结束后清理，`project` 按当前作用域隔离。无明确作用域时不会跨会话共享。

```go
func clean(ctx context.Context, e *app.Engine) (int, error) {
    return e.PurgeExpiredMemory(ctx)
}
```

返回清理的记忆条数。清理会删除记忆历史版本和来源引用，可以保留无正文的撤回标记。搜索、读取和修改会清理过期记录。希望空闲时也能按期清理，宿主应定期调用此方法。已有聊天历史、过去的工具回执、外部备份分别按各自保留策略处理。

<a id="nodes"></a>

## 通过宿主连接节点

```go
func connect(ctx context.Context, e *app.Engine, key string) (app.Node, error) {
    return e.Nodes().Connect(ctx, app.NodeConfig{
        Name: "build", Endpoint: "ssh://build", CredentialRef: "vault/build",
    }, app.Key(key))
}

func disconnect(ctx context.Context, e *app.Engine, node app.Node, key string) error {
    _, err := e.Nodes().Disconnect(ctx, node.ID, app.Key(key))
    return err
}
```

通过 `app.Config.Nodes` 提供 `NodeConnector`。连接端点不能携带用户名、密码、查询串或片段。认证成功后才记录节点和 [connections](core-schema.md#current-buckets)，断开时记录关闭时间。连接和断开使用不同的请求键。连接凭据由宿主管理，只传引用。连接成功仍需另行配置执行器与任务授权。
