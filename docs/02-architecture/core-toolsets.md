# Core 与 App 预设工具集 · 先选用途，再调整范围

[Go API](app-runtime.md#tools) · [模型参数示例](core-tools.md#tool-use) · [执行、作业与 MCP](core-effects.md) · [加载规则](../03-runtime/tools.md#default) · [产品层](app-api.md#coding)

[Core 工具集](../../core/toolset/set.go)提供 9 组、22 个通用名称，其中 17 项默认、5 项按需。[App 工具集](../../app/toolset/set.go)组合通用组和 8 组业务工具，共 17 组、44 项，其中 27 项默认、17 项按需。默认项中的 `agent_progress` 仅供获准的子任务使用。Git 另由 App 按工作区能力装配。集合只声明工具范围，模型实际看到的定义还要经过现场能力和权限筛选。默认配置不启用任何工具。本文保留 App 场景和扩展方向，完整产品清单见[工具手册](core-tools.md)。

## 最短路径 · 让 Agent 只读指定目录

```go
package example

import (
    "context"

    "github.com/superquail/quailharness/core"
    "github.com/superquail/quailharness/core/toolset"
)

func inspect(ctx context.Context, m core.LanguageModel, root string) (core.Reply, error) {
    a, err := core.NewAgent(core.AgentConfig{
        Model: m,
        Root: root,
        Toolset: toolset.ReadOnly(),
    })
    if err != nil {
        return core.Reply{}, err
    }
    return a.Run(ctx, "找出测试入口，并列出依据。")
}
```

传入支持工具调用的模型和明确授权的目录。未注入 Runner 时，本地文件工具使用 `os.Root` 在授权根目录下访问文件，校验根目录身份和相对路径。该示例不打开数据库，不注册 Git，不提供写入和命令执行。没有视觉能力的模型首轮只会看到 `list_dir`、`read_file`、`glob` 和 `grep`。

<a id="presets"></a>

## 按场景直接选

独立 `core.AgentConfig` 使用 `github.com/superquail/quailharness/core/toolset`。托管引擎、会话和角色使用 `github.com/superquail/quailharness/app/toolset`。两种 `Set` 分开校验，不能混用。下文托管示例中的 `toolset` 均指 App 包，`Coordinator` 和 `Reviewer` 仅由该包提供。

| 调用 | 展开的能力组 | 适用范围 |
|---|---|---|
| `toolset.None()` | 空集 | 只对话，或明确关闭父级已经启用的工具 |
| `toolset.ReadOnly()` | Files | 读目录、查文件和搜索内容。可用于独立 Agent |
| `toolset.Editor()` | Files、Edits | 查找并生成或应用修改，不带命令执行、移动和删除 |
| `toolset.Coding()` | Files、Edits、Commands | 编程和前台测试，不带 Git、后台作业或委派。命令需宿主 Runner。工作区只读禁用命令，工作区读写须实现 `core.WorkspaceCommandRunner`（沙箱内执行，沙箱外目标一次性人工确认）。自动审批与完全权限的命令执行范围相同，前者对命令逐次评审 |
| `toolset.Coordinator()` | Tasks、Delegation、Discovery | 管理任务和派发子 Agent，需托管运行。默认不直接读写文件 |
| `toolset.Reviewer()` | Files、ArtifactRead、ChildReport、Discovery | 子 Agent 只读检查资料、提交本次结构化报告。不能修改项目或创建新实例 |

**不传与传空集的区别**　独立 Agent 或 Engine 省略 Toolset 时不启用内置工具，仍可使用宿主显式注册的工具。SessionConfig 省略时使用宿主给主会话的默认集合。子 Agent 省略 Toolset 且 Tools 为 nil 时，继承直接父实例的候选集。显式 None 在该层关闭全部模型工具，含自定义工具。仅使用纯模型接口时，工具提议由 [Generate 与 Continue](core-api.md#basics) 交给调用方处理。

**独立 Agent 与托管会话。** `NewAgent` 可用文件、编辑、移动删除、命令、发现和可信自定义处理器。缺少必要的根目录或执行器时可能返回 ErrUnsupported。涉及任务、委派、记忆、技能、成果、作业和交互请用 Engine，包括 `app.New` 创建的内存引擎。其状态只在进程内有效，重启恢复需要持久 Store。

<a id="compose"></a>

## 组合与精简

```go
func choices() (toolset.Set, toolset.Set, []string) {
    base := toolset.Coding()
    editor := base.Without("exec_command", "read_image")
    lead := toolset.Coordinator().With(toolset.Files)
    return editor, lead, base.Names()
}
```

`editor` 只保留文本读取、搜索和文件修改。单独移除 `exec_command` 会得到与 Editor 相同的候选。lead 增加文件读取。base 始终保持原样，Names 只查看声明，不读取文件或启动执行器。

| 需要什么 | 使用示例 | 结果 |
|---|---|---|
| 从几组能力开始 | `toolset.Of(toolset.Files, toolset.Tasks)` | 只含读文件和任务管理 |
| 精确选工具 | `toolset.Only("read_file", "grep")` | 只选这两个内置名称，校验时解析具体版本 |
| 增加一组 | `toolset.ReadOnly().With(toolset.Discovery, toolset.MemoryRead)` | 加入发现入口和可按需读取的记忆工具 |
| 排除个别操作 | `toolset.Editor().Without("write_file")` | 移除整文件写入。编辑与补丁仍会改文件，真正只读要收紧权限 |
| 查看候选 | `toolset.Coding().Names()` | 返回按名称排序、去重后的 9 个候选名，含可选的图片读取 |
| 判断是否显式选择 | `toolset.None().IsSet()` | 返回 true。零值 `(toolset.Set{}).IsSet()` 返回 false |
| 判断保留名称 | `toolset.Known("read_file")` | 返回 true。自定义注册表不能占用这个名字 |
| 提前校验 | `toolset.Coding().Without("exec_comand").Validate()` | 返回名称错误。建议在反序列化配置、保存角色之前检查 |
| 序列化与恢复 | `data, err := toolset.ReadOnly().MarshalJSON()` 与 `var saved toolset.Set` 后的 `err = saved.UnmarshalJSON(data)` | 保存已展开的名称，零值编码为 `null`，None 编码为 `[]`。也可直接用 encoding/json |
| 查看实际工具 | `e.Tools().List(ctx, taskID)` | 只返回当前任务这一轮可见的定义与版本 |

Set 是不可变值。Of 与 With 合并能力组，Only 从指定名字构造，Without 移除名字，按从左到右的调用顺序求值。重复加入同一内置定义只保留一份。零参数 Of、Only 产生显式空集。拼错的名称、未知分组和拼错的排除项都会保留校验错误。NewAgent、Open 和会话装配会拒绝错误集合，保存配置或角色时也可能收到 JSON 编码错误。Names 不代替合法性检查。外部工具使用注册表和版本引用，不能用内置名称覆盖宿主实现。

<a id="host"></a>

## 持久会话与子角色

**本地编辑，禁用命令。** 通过 `app.Open` 保存会话，示例参数 m 可以是已有模型客户端。调用方负责在结束时关闭 Engine。`openCoding` 使用 Coding 候选，但没有注入命令执行器，当前 Engine 会隐藏 exec_command。会话再显式选 Editor，今后即便接入命令执行器，该会话仍不能执行命令。`WorkspaceWrite` 下，工作区内的内置读写直接执行；`exec_command` 不向模型提供，因为这里没有 Runner，只有注入实现 `core.WorkspaceCommandRunner` 的 Runner 后工作区读写才会提供命令。

```go
func openCoding(ctx context.Context, m core.LanguageModel, dir, root string) (*app.Engine, error) {
    return app.Open(ctx, app.Config{
        DataDir: dir, Model: m,
        Root: root, Mode: core.WorkspaceWrite,
        Toolset: toolset.Coding(),
    })
}

func editOnly(ctx context.Context, e *app.Engine) (*app.Session, error) {
    return e.Sessions().Create(ctx, app.SessionConfig{
        Title: "仅编辑文件", Toolset: toolset.Editor(),
    })
}
```

**主模型只协调，子 Agent 只读审查。** 先给宿主启用两边需要的能力，再把主模型直接可用的工具限制为 Coordinator。按需委派和指定委派都用同一个会话。

```go
func openHost(ctx context.Context, m core.LanguageModel, dir, root string) (*app.Engine, error) {
    return app.Open(ctx, app.Config{
        DataDir: dir, Model: m, Root: root, Mode: core.ReadOnly,
        Toolset: toolset.Coordinator().With(
            toolset.Files, toolset.ArtifactRead, toolset.ChildReport,
        ),
    })
}

func newConversation(ctx context.Context, e *app.Engine) (*app.Session, error) {
    return e.Sessions().Create(ctx, app.SessionConfig{
        Title: "分析代码", MainToolset: toolset.Coordinator(),
        Delegates: []app.Delegate{app.Reviewer()},
    })
}

func checkTimeout(ctx context.Context, s *app.Session) (app.RunResult, error) {
    return s.Chat(ctx, "根据审查报告说明还缺哪些测试。",
        app.DelegateTo("reviewer", "检查测试是否覆盖超时分支，列出文件和行号"),
    )
}
```

`toolset.Reviewer()` 是一组工具，`app.Reviewer()` 是带职责说明、提示词、只读限制和这组工具的角色。上例同时提供 [default](app-runtime.md#subagents) 和 reviewer。省略角色时 default 跟随主模型的 Coordinator 候选，不能直接读文件。示例指定 reviewer，使用审查员获准的文件工具。若希望默认助手能读文件，可让父模型直接使用 `toolset.ReadOnly().With(toolset.Delegation)`。

- **宿主**　Config.Toolset 选择内置候选，Config.Tools 提供额外的受信任注册表。独立 Agent 使用相同字段。本地文件工具需要显式 Root，缺省不授予当前工作目录。注入 Runner 后，所有文件和命令调用都交给它执行。虚拟执行器可以没有本地目录。Mode 缺省为只读。App 通过可信工作区绑定提供根目录、节点和访问模式，不能把客户端传来的路径直接当作授权。
- **会话**　显式集合只允许在宿主候选范围内选择，不能增加宿主没有启用的能力。会话的选择同时约束其后代。针对既有会话重开时使用原版本，不能因新版预设新增成员而自动扩权。 显式指定 SessionConfig.Toolset 或 MainToolset 时，该层只选择列出的内置名称，不会额外合并注册表中的工具。
- **主模型**　SessionConfig.MainToolset 只筛选主模型直接使用的工具，省略时继承会话集合。Coordinator 不直接读文件。若改用 SessionConfig.Toolset 限制整棵树为 Coordinator，审查员也失去文件能力，显式要求只读审查角色时创建失败。禁止整棵树读文件时应在会话授权或 Toolset 排除文件能力。
- **子角色**　内联 Delegate 和已发布 Profile 使用相同的工具解析规则。父实例的直接候选已经考虑 MainToolset 或上级角色的筛选。显式角色可选用树内单独获准的能力，不能跳过实际的父任务授权、会话限制或明确拒绝项。
- **职责分离**　选择集合只是声明可见范围。每个工具的实际调用仍经过策略、审批和执行点检查。审查员提交自己的报告不等于获得工作区写权。内存引擎可处理任务树、审批和工具回执，关闭后无法靠默认内存库恢复。

### 如何给子角色选工具

| 子角色配置 | 派发时的候选 |
|---|---|
| 省略 Toolset，Tools 为 nil | 继承直接父实例的候选，含内置和获准的自定义工具、精确版本、排除项及默认或按需加载方式 |
| `Toolset: toolset.Only("grep", "read_file")` | 只选这两项，父级其他工具不会自动加入 |
| `Tools: []core.ToolRef{{Name: "lookup", Version: "1"}}` | 只绑定宿主已注册且获准的指定版本 |
| `Toolset: toolset.ReadOnly(), Tools: []core.ToolRef{{Name: "lookup", Version: "1"}}` | 显式的内置集合和额外引用取并集，同名版本冲突则报错 |
| `Toolset: toolset.None()` 或省略 Toolset 且传 `Tools: []core.ToolRef{}` | 禁用所有模型工具，仍可结构化答复。None 与非空 Tools 同时传入报错 |

每个子实例独立计算首轮目录，不复制父级的 MCP 动态绑定、加载记录、工具执行句柄、凭据或一次性审批。子任务需要远端工具时，宿主可在获准范围内为它单独调用 [DiscoverMCP](core-effects.md#mcp)。App 按当前任务、节点、模型和深度再次过滤。没有 ChildReport 时直接按[回传结构](app-runtime.md#delegation)完成，不额外开放工具。

**默认允许一层委派。** 主模型可以派发，子 Agent 到达深度上限后不能继续派发。确需主任务、子任务、孙任务三级协作时，给 `app.Open` 传入以下配置。中间角色本身要有委派能力，工具和引用资料只能在父级获准范围内向下传递。

```go
func nested(m core.LanguageModel) app.Config {
    return app.Config{
        Model: m,
        Toolset: toolset.Coordinator(),
        MaxDepth: 2,
    }
}
```

用 `agent_models({"role":"default","requires":["tools","stream"]})` 查询角色绑定的模型是否满足所有要求。自有模型可以实现 `Capabilities() []string`，也可通过 `SupportsTools() bool` 和 `SupportsVision() bool` 声明能力。App 还会识别 StreamingModel。未满足的能力不会触发自动换模。

### 把自定义工具加到内置集合

下例是独立 Agent，导入 `core/toolset`。`core.ToolRegistry.Register` 保留通用名称。`app.Open` 还会在筛选前拒绝与业务目录或 `git_status`、`git_diff` 同名的宿主工具，返回带名称的 `core.ErrConflict`，即使对应组未启用或显式选择 `None()`。

```go
func withCustom(m core.LanguageModel, root string, def core.ToolDef, handle core.Handler) (*core.Agent, error) {
    registry := core.NewToolRegistry()
    if err := registry.Register(def, handle); err != nil {
        return nil, err
    }
    return core.NewAgent(core.AgentConfig{
        Model: m, Root: root, Toolset: toolset.ReadOnly(), Tools: registry,
    })
}
```

def 和 handle 可直接使用[回显示例](app-runtime.md#basics)中的 spec 和 echo。内置组不会对 Go 回调提供沙箱。宿主必须信任并限制回调本身的副作用，无法判断实际权限的工具不应开放给受限角色。名称冲突在装配时整体失败，不采用后注册覆盖。

托管会话使用 `app.New(model, app.WithWorkspace(root, core.ReadOnly), app.WithToolset(toolset.ReadOnly()), app.WithTools(registry))`。自定义工具默认随当前目录加载，注册后再修改注册表不会更新已创建的实例。不同版本可登记在注册表中，但传给同一个 Engine 或 Agent 时，每个名称只能有一个版本。

<a id="groups"></a>

## 各能力组的准确成员

下表给出 `app/toolset` 可选的全部内置定义。Todo、Tasks、Delegation、ChildReport、MemoryRead、MemoryWrite、ArtifactRead、ArtifactPublish 的定义、处理器、授权和发现规则归 App。各组可通过 `toolset.Of(组名)` 单独选择。首轮与按需列沿用[模型目录](../03-runtime/tools.md)的加载方式。空列表示无成员。按需工具可由宿主显式 Load，模型自行查找需要 Discovery。

App 托管的自动审批只对特定内置调用免 AI 评审。`agent_wait`、`agent_list`、`task_list`、`job_list`、`todo_list` 和 `todo_write` 仍检查任务关系和可见范围。`tool_search` 仅在纯本地查询定义时免审，选择加载、发现外部目录仍需评审。Files 仅在内置文件执行器或 `local.Runner` 能执行[受限读取](core-api.md#automatic-read)时适用。`job_output`、`result_read`、自定义处理器和其他 Runner 的文件读取仍需评审。宿主可以要求人工确认或拒绝。

| 直接使用示例 | 首轮候选 | 按需候选 | 依赖或限制 |
|---|---|---|---|
| `toolset.Of(toolset.Files)` | `list_dir`、`read_file`、`read_image`、`glob`、`grep` | — | 本地 Root 或宿主 Runner。图片要求模型支持 SupportsVision() 且返回 true |
| `toolset.Of(toolset.Edits)` | `write_file`、`edit_file`、`apply_patch` | — | 可写现场、基线和逐次授权 |
| `toolset.Of(toolset.FileOps)` | — | `move_path`、`delete_path`、`edit_notebook` | 单独启用，模型自行选择需再加入 Discovery。删除按访问模式判定：工作区只读禁止，工作区读写直接允许，自动审批交 Reviewer |
| `toolset.Of(toolset.Commands)` | `exec_command` | — | 自动审批与完全权限提供；工作区读写另需 Runner 实现 `core.WorkspaceCommandRunner`，命令强制在文件沙箱内执行，沙箱外目标需一次性人工确认。仍需 Runner，自动审批不要求宿主先提供 Authorizer。`argv` 直调程序，`command` 执行脚本。当轮定义声明默认解释器时可省略 `shell`，审批前固定其值。`timeout_ms` 硬期限默认 30 秒、最大 300 秒，输出受限。`background`、`tty`、`wait_ms` 还要有 Jobs |
| `toolset.Of(toolset.Jobs)` | `job_list`、`job_output`、`job_input`、`job_stop` | — | 需要宿主 Runner。启动后台作业或交互进程同时需要 Commands。工作区只读禁止 `job_stop` 与 `job_input`。`job_input` 只对运行中的 `tty` 作业，在工作区读写只用于同一沙箱会话内启动的作业。自动审批时仅 `job_list` 可免 AI 评审。本地实现见[本地 Runner](../../runner/local/README.md) |
| `toolset.Of(toolset.ResultRead)` | `result_read` | — | 仅 App 托管，凭 `result_id` 和字节偏移[回查已授权的工具回执](../03-runtime/context.md#工具回查) |
| `toolset.Of(toolset.Todo)` | `todo_list`、`todo_write` | — | 普通工作区主任务的[有序清单](core-tools.md#todo)，独立于任务树和文件写权 |
| `toolset.Of(toolset.Tasks)` | `task_create`、`task_list`、`task_update` | — | 仅托管任务树，不能自行判定成功 |
| `toolset.Of(toolset.Delegation)` | `agent_spawn`、`agent_send`、`agent_wait`、`agent_interrupt` | `agent_list`、`agent_models`、`agent_handoff` | 派发需可选角色、额度和并发槽，通信需已授权的实例关系 |
| `toolset.Of(toolset.ChildReport)` | `agent_progress` | `agent_result` | 仅子实例可向直属父任务回传进度，或提交当前实例的交付物 |
| `toolset.Of(toolset.MemoryRead)` | — | `memory_search`、`memory_read` | 来源可见且允许记忆检索 |
| `toolset.Of(toolset.MemoryWrite)` | — | `memory_save`、`memory_update`、`memory_forget` | 每次更改另验权限 |
| `toolset.Of(toolset.ArtifactRead)` | — | `artifact_read`、`artifact_list` | 只读获准的成果版本 |
| `toolset.Of(toolset.ArtifactPublish)` | — | `artifact_publish` | 仅发布到指定的受控成果存储 |
| `toolset.Of(toolset.Skills)` | `skill_load` | `skill_list`、`skill_search` | 用 WithExtensions 接入技能目录。版本和正文摘要固定，撤权后停止使用 |
| `toolset.Of(toolset.Discovery)` | `tool_search` | — | 只能发现实例获准目录内的定义。接入 MCP 还需显式选服务和注入 Policy |
| `toolset.Of(toolset.Questions)` | `ask_user` | — | 仅 Engine。WaitReason 为 input 时通过 Runs.Append 回答。blocking=false 只发通知，不能替代审批 |

**产品组合规划**　App 的编程场景可以从 Coding 开始，加入 Jobs、Tasks、Delegation、Questions、Skills、Discovery，再注册 `git_status` 与 `git_diff`。完整环境下为 23 项默认候选加 2 项 Git 扩展，最多 25 项。Git、Worktree、项目目标、评审、PR、消息渠道、终端与 Widget 由 App 绑定。MCP 和浏览器按已接入服务的能力发现，不硬编码进通用预设。完整规划见[产品能力清单](../03-runtime/tools.md#inventory)。

<a id="contract"></a>

## 公开声明与解析约定

下面列出 `github.com/superquail/quailharness/app/toolset` 的候选 API。独立 [Core 配置](core-api.md#types) 对应的 `core/toolset` 仅含通用组与通用预设。

```go
type Set struct{ /* 私有不可变定义，区分未设置和显式空集 */ }
type Group string
const (
    Files Group = "files"
    Edits Group = "edits"
    FileOps Group = "file_ops"
    Commands Group = "commands"
    Jobs Group = "jobs"
    ResultRead Group = "result_read"
    Tasks Group = "tasks"
    Delegation Group = "delegation"
    ChildReport Group = "child_report"
    MemoryRead Group = "memory_read"
    MemoryWrite Group = "memory_write"
    ArtifactRead Group = "artifact_read"
    ArtifactPublish Group = "artifact_publish"
    Skills Group = "skills"
    Discovery Group = "discovery"
    Questions Group = "questions"
)
func None() Set
func ReadOnly() Set
func Editor() Set
func Coding() Set
func Coordinator() Set
func Reviewer() Set
func Of(groups ...Group) Set
func Only(names ...string) Set
func (s Set) With(groups ...Group) Set
func (s Set) Without(names ...string) Set
func (s Set) Names() []string
func Known(name string) bool
func (s Set) IsSet() bool
func (s Set) Validate() error
func (s Set) MarshalJSON() ([]byte, error)
func (s *Set) UnmarshalJSON(b []byte) error
```

1. **装配。** 预设展开为具体名称。Core 集合拒绝业务名称及分组。独立 Agent 选择需要托管执行的通用组会返回 ErrUnsupported。Engine 会按现场筛选，例如，只有自动审批、完全权限，以及具备 `core.WorkspaceCommandRunner` 能力的工作区读写才向模型发送 exec_command（自动审批不需要宿主先提供 Authorizer）；缺少 Extensions 时不发送技能工具。
2. **筛选。** 以宿主、会话和角色的允许范围求交，再核对任务、执行器与模型能力。已注册不等于模型可见。图片能力不匹配、非子实例、缺少授权等条件会缩小目录。首轮只发送有效的默认定义，按需选择在下一轮生效。
3. **执行。** 运行时从同一份快照生成模型工具 Schema 和 [Prompt 的 ToolNames](core-prompt.md#prompt-sections)。工具调用仍核验真实目标、许可、预算和基线。需要人决定但宿主没有审批通道时，阻止执行并返回明确原因。
4. **恢复。** 持久会话记录解析后的工具引用与版本，动态加载记录按任务保存。重启后宿主需要重新注入相同版本的回调和服务。重开时缺少已绑定的定义会报错。集合 JSON 不保留预设名称、修订号或原始排除表达式。

## 最小验收

| 场景 | 断言 |
|---|---|
| 不配置工具 | 独立纯对话无文件、命令或网络工具，不扫描当前目录 |
| 无工具模型 | 显式声明不支持工具的模型收不到定义和委派提示，也无法通过当前任务的 Search 或 Load 找回候选 |
| 只读目录 | 支持工具的非视觉模型只见 4 项，视觉模型可见 5 项。越界路径仍被拒绝 |
| 自定义组合 | Coding 去掉命令得到 Editor，原对象仍有 9 项。同一文件组加入两次也不重复 |
| 缩小范围 | 会话传 None 后没有工具。会话 Toolset 排除命令后，子任务和搜索都不能将它加回。仅限制 MainToolset 时，显式子角色仍可选择会话已授权的工具 |
| 默认继承 | 父级按需加载过的工具在 default 中仍按需。空工具角色不能使用发现功能加回工具。显式目录不与父级自动合并 |
| 只读审查 | MainToolset 为 Coordinator 时，主模型无法直接读取文件，获授权的审查员可读。整棵树被禁止读取时，委派和动态加载都不能绕过。父任务不能提交子报告。子任务只提交自己的证据，不具备改文件或创建下级实例的能力 |
| 版本变化 | 重开旧会话不自动补入新版预设新增项。重名冲突、未知排除名、失效版本都需显式反馈 |
| 产品集成规划 | 没有 Git 的独立宿主可用 Files。App 只在实际存在且获准的仓库中加入 Git 两项 |
