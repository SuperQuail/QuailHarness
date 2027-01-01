# 工具调用手册 · 从发现到回执

[App 工具 API](app-runtime.md#tools) · [审批、作业和 MCP 实例](core-effects.md) · [App 产品服务](app-api.md) · [工具目录](../03-runtime/tools.md) · [执行和重试](../03-runtime/tool-runtime.md)

**先区分当前实现和产品规划。** [托管目录的 44 个内置定义](core-toolsets.md#groups)（Core 22 项，App 22 项）已经提供 JSON Schema、参数校验和执行入口。下面的 117 项清单保留未来产品集成所需的参数示例，包含 App、渠道和适配器的设计。判断一项工具今天能否调用，先用 `toolset.Known(name)` 区分内置名称，再查看 `e.Tools().List(ctx, taskID)` 和 `Search` 返回的实际版本。

**模型实际收到的说明**　[通用工具](../../core/registry.go)和 [App 工具](../../app/registry.go)的 Description 和各参数的 description 均使用英文。工具说明交代适用场景、结果与失败后的处理，参数说明交代取值、单位和来源。运行时只下发本轮可用的定义。`agent_spawn` 还会把会话角色的用途和可选名称写入定义。宿主自定义的文字按原文传递。

例如，`edit_file` 的模型说明为下列英文。模型只提供路径和替换项，运行时根据本任务的读取记录绑定文件版本。

> Read first. Apply replacements in order. On conflict, reread and adjust the edit.

`app.BuiltinTool` 查询业务和通用基础定义。`app.DefaultTool` 与 `app.WriteTool` 分别判定首轮加载和写权限。App 在目录中为清单、任务、委派、记忆和成果工具绑定执行器。宿主扩展抢占保留名时，`app.Open` 返回 `core.ErrConflict`。

同名同版本的工具必须使用相同的参数 Schema。修改 Schema 时请更新工具版本。注册校验发现冲突时返回 `app.ErrToolSchemaConflict`，同时匹配 `core.ErrConflict`。引擎启动时保留原登记，排除冲突的定义，依赖该定义的会话仅供回看。其他会话继续使用可用的工具。见[工具注册测试](../../app/registry_test.go)。

**模型纠正工具参数。** 独立 Agent 和 App 按本轮下发的定义检查整批调用。`core.PrepareToolBatch` 为执行生成副本，只转换明确支持的参数格式，例如把 `grep.context` 的 `"2"` 转为整数。App 通过受信定义声明 `agent_wait.timeout_ms` 和 `artifact_read` 的 `start`、`end` 数字转换，校验委派文件提示与成果引用。批次保留模型原始提议，不猜命令、路径或权限。错误项按原编号返回 `invalid_arguments`。只含独立内置读取的批次可继续执行有效项，其他批次的未执行项返回 `batch_skipped`。例如 `grep` 收到 `root` 时需要改用 `path`。纠错仍计入步数与预算，重提时仍需校验和审批。

模型调用 `exec_command` 时，`cwd` 可省略，或填写不含 `..` 路径段的工作区相对目录。非法目录返回 `invalid_arguments`，原因为 `invalid_cwd`，字段为 `cwd`。系统不会替换目录、自动重试或申请提权。调用编号重复、工具不可用、参数无法解析为 JSON 对象、硬性权限或资源限制等错误仍返回给宿主。宿主直接调用 `core.ValidateToolArgs`（通用工具）、`app.ValidateToolArgs`（按精确版本恢复业务约束）或 `e.Tools().Call` 时仍按原接口处理错误。

内置工具按基础参数定义生成版本标识（`s` 加 SHA-256 摘要的前 24 个十六进制字符）。运行时按模型、角色或访问模式收窄参数不会改变登记版本。会话按选定的工具标识和版本核验可用性。已创建的任务、审批和回执保留原版本，禁止按新定义重新执行旧请求。无法识别的工具登记按[分层读取](local-sessions.md#分层读取)处理。

<a id="tool-use"></a>

## 先看最短调用

如果要让 Agent 自己选工具，可以直接给 AgentConfig 传 [`toolset.ReadOnly()` 或 `toolset.Coding()`](core-toolsets.md)。本节演示宿主如何精确调用已启用的某一项工具。

已从当前任务的 `List` 获取 `read_file` 的工具定义 `file` 时，直接传入 `file.Ref`。下列 Go 片段可以按顺序放在同一个文件中，使用同一模块的 `app` 和 `core` 包，示例的 taskID 必须属于仍在运行的任务。

```go
package example

import (
    "context"
    "fmt"

    "github.com/superquail/quailharness/app"
    "github.com/superquail/quailharness/core"
)

func readIntro(ctx context.Context, e *app.Engine, taskID string, file core.ToolDef) (core.ToolResult, error) {
    if file.Ref.Name != "read_file" {
        return core.ToolResult{}, fmt.Errorf("需要 read_file，实际为 %s", file.Ref.Name)
    }
    return e.Tools().Call(ctx, taskID, core.ToolCall{
        Tool: file.Ref,
        Args: []byte(`{"path":"README.md","start":1,"end":20}`),
    })
}
```

成功时从 `ToolResult.Data` 获取正文、行号和文件版本。先检查 Go 错误，再检查 `State`。操作被接纳后可能仍在执行或等待审批。文件名、版本和授权边界来自本次任务，不能复用其他任务的凭据。

## 按需加载一次，再调用

导入 `github.com/superquail/quailharness/app/toolset`，先用 `app.New(model, app.WithToolset(toolset.Of(toolset.ArtifactRead, toolset.Discovery)))` 设置当前会话可查询的成果工具和发现入口。获取运行中的 taskID 后，下面的 `requestReports` 先检查当前任务已有的定义。缺少 `artifact_list` 时，才查找并加载指定版本。返回值包括版本引用和可选加载回执。目录对每个限定名只提供一个有效版本。搜索未命中就停止，不能猜一个版本号尝试执行。

```go
func requestReports(ctx context.Context, e *app.Engine, taskID string) (core.ToolRef, *app.Receipt, error) {
    tools := e.Tools()
    loaded, err := tools.List(ctx, taskID)
    if err != nil {
        return core.ToolRef{}, nil, err
    }
    for _, def := range loaded {
        if def.Ref.Name == "artifact_list" {
            return def.Ref, nil, nil
        }
    }

    candidates, err := tools.Search(ctx, taskID, "artifact_list")
    if err != nil {
        return core.ToolRef{}, nil, err
    }
    for _, def := range candidates {
        if def.Ref.Name == "artifact_list" {
            receipt, err := tools.Load(ctx, taskID, def.Ref)
            if err != nil {
                return core.ToolRef{}, nil, err
            }
            return def.Ref, &receipt, nil
        }
    }
    return core.ToolRef{}, nil, fmt.Errorf("当前任务没有可用的 artifact_list")
}
```

调用 `ref, receipt, err := requestReports(ctx, e, taskID)`。无错误且回执为空时，立即调用 `result, err := listReports(ctx, e, taskID, ref)`。拿到回执时先检查 `receipt.State`。如果返回 `Loaded`，宿主可以重新 List 后调用 listReports。模型则要等下一次请求中出现新定义。若加载被拒绝，报告原因并停止。以下函数在真正调用前用 `List` 核对同一名称和版本。中途切换权限、模型或连接导致定义失效时，重新检查可见目录和原任务的执行意图。

```go
func listReports(ctx context.Context, e *app.Engine, taskID string, ref core.ToolRef) (core.ToolResult, error) {
    defs, err := e.Tools().List(ctx, taskID)
    if err != nil {
        return core.ToolResult{}, err
    }
    for _, def := range defs {
        if ref.Name == "artifact_list" && def.Ref == ref {
            return e.Tools().Call(ctx, taskID, core.ToolCall{
                Tool: ref,
                Args: []byte(`{"kind":"report"}`),
            })
        }
    }
    return core.ToolResult{}, fmt.Errorf("工具尚未生效或已失效，请核对加载回执与当前目录")
}
```

### 模型如何选择同一工具

`Search` 和 `tool_search` 都只能发现当前实例已获准的候选。示例使用内置的 artifact_list，版本取自查询回执，当前为 `s5b30c03b6d21012262d5f9c9`。下表表示托管会话的一次调用流程。独立 Agent 的 select 返回 `{"state":"pending","effective":"next_request"}`，同样只在后续请求向模型展示对应工具。

| 时机 | 模型调用和参数 | 系统返回或处理 |
|---|---|---|
| 尚不知道工具名 | `tool_search({"query":"artifact_list"})` | 只返回获准候选及用途，例如 `{"candidates":[{"name":"artifact_list","version":"s5b30c03b6d21012262d5f9c9","description":"List visible artifacts."}]}` |
| 已选定候选 | `tool_search({"select":{"name":"artifact_list","version":"s5b30c03b6d21012262d5f9c9"}})` | 按任务可选目录核验版本并调用 Load，返回 `State` 为 `Loaded` 的回执 |
| 下一轮定义出现后 | `artifact_list({"kind":"report"})` | App 按本轮定义校验参数，执行端核对任务可见范围后列出报告 |
| 已加载时 | 直接调用 `artifact_list` | 无需再次查找、加载 |

`tool_search` 只接受 `query` 和 `select` 两种互斥输入。查询按工具名和描述做不区分大小写的子串匹配，同时可刷新宿主指定的 MCP 候选。查询不会自动加载工具。选择需要准确的名称和版本，不执行目标工具。模型不能在同一批调用里先选工具再抢先使用。定义变化或选择未生效时，不得改用 Shell 或另一连接绕过限制。

<a id="tool-recovery"></a>

## 审批和断线后如何继续

以修改一个文件为例，`version` 使用前一次读取所得的版本，`ref` 使用已加载的 `edit_file` 定义。宿主在派发前为本次操作生成并保存 `key`，仅在恢复这次提交时复用。新操作换新键。

```go
func editTimeout(ctx context.Context, e *app.Engine, taskID string, ref core.ToolRef, version, key string) (core.ToolResult, error) {
    if ref.Name != "edit_file" || version == "" || key == "" {
        return core.ToolResult{}, fmt.Errorf("缺少编辑工具、文件版本或操作键")
    }
    return e.Tools().Call(ctx, taskID, core.ToolCall{
        Tool: ref, Baseline: version,
        Args: []byte(`{"path":"main.go","edits":[{"old":"timeout = 10","new":"timeout = 12"}]}`),
    }, app.Key(key))
}

func resumeTool(ctx context.Context, e *app.Engine, prior core.ToolResult) (core.ToolResult, error) {
    return e.Tools().Result(ctx, prior.CallID)
}
```

| 已发生的情况 | 调用方应该怎么做 |
|---|---|
| `Call` 返回 `core.ErrDenied`，工具未注册或尚未加载 | 用 `List` 核对名称和版本。按需工具须先加载。未注册的工具不会创建调用记录 |
| 首次响应丢失，没有 CallID | 恢复原任务、原参数、基线与原 Key 后重发同一次提交。Core 查回已有记录。相同键对应不同参数必须拒绝 |
| `Pending` 且 ApprovalID 非空 | 保存 CallID，通过 `e.Approvals().Get(ctx, prior.ApprovalID)` 让有权决定的用户查看可用的目标、命令或差异、基线和有效期。批准后由 App 继续复核原操作。收到状态事件后调用 `resumeTool` |
| `Pending` 且运行的 WaitReason 为 `input` | 这是用户提问。读取等待中的问题，按[问答示例](#tool-54)用 Runs.Append 提交回答。无需 Resolve |
| `Succeeded` | 读取 Data 与证据，按实际结果继续。批准本身不能证明文件已经写入 |
| 执行前发现版本过期 | 旧许可失效。重新读取目标，按新版本重新生成差异并申请授权。不能只在旧请求上替换版本号 |
| `Unknown` 且有 ActionID | 用 `e.Actions().Reconcile(ctx, prior.ActionID)` 对账。用原 CallID 查询回执，禁止新建第二次写入。需要 Runner 或对应的 MCP 适配器实现 Reconciler。未接入或对账无结论时保留未确认状态 |

`AllowOnce` 仅对原请求有效。宿主显式 `ask` 先交人工，批准后仍按该调用适用的自动审批规则处理。App 在派发前复核任务状态、授权、策略和目标，原子消费一次性许可并记录派发状态。任务或会话控制版本单独变化不会撤销 AI 判决。重启只恢复已记录的事实。具体见[授权、撤权和对账示例](core-effects.md#approval)。

独立 `core.Agent` 遇到 `core.VerdictReview` 返回 `core.ErrReviewRequired`，尚未执行。App 托管的自动审批模式下，部分内置调度和[受限本地读取](core-api.md#automatic-read)由程序直接判断。其余通过硬校验的调用交给独立 Reviewer。高风险操作不得由 Reviewer 直接放行。

| 判决或故障 | `e.Tools().Call` 如何处理 |
|---|---|
| `allow` | 派发前复核，只允许原调用执行一次 |
| `ask` | 返回 `Pending` 和 `ApprovalID`。用户确认后复核原调用，不重复评审 |
| `deny` | 返回 `Denied` 和 `AUTO_REVIEW_DENIED`，不创建人工审批 |
| 评审失败或失效 | 返回 `Denied` 和 `AUTO_REVIEW_FAILED`。按 `Failure.Reason` 和 `Next` 处理，不自动重放工具。见[审批评审](../03-runtime/approval-review.md) |

宿主直接调用时仍用 `ToolCall.Baseline` 或执行参数传单文件版本，两处同时提供时必须相符。`core.BuiltinTool` 保留执行所需的 `baseline`、`baselines`、`expected_version`。`core.ModelTool` 隐藏这些文件参数，沿用原 `ToolRef`。模型无需抄写内容摘要，任务和记忆等工具自身的版本约束不变。

模型收到 `read_required` 时先读取目标。`file_changed` 表示文件已变化，须重读后修订操作。`text_not_found`、`ambiguous_edit` 和 `patch_context_mismatch` 分别提示核对原文、补足唯一上下文和修订补丁定位。宿主仍可按原 `CallID` 查回执。结果不明时先对账。

## 选对调用入口

117 项是产品设计的完整能力清单。表中的默认和按需指产品目标。当前内置名称的默认与加载规则见[预设工具集](core-toolsets.md#groups)。宿主通过注册表加入的扩展会随候选直接加载。下表区分谁能发起调用、谁实现功能。仅导入 Core 时无需初始化 Git、代码评审、消息平台或部署服务。

| 使用者 | 能力范围与入口 | 由谁实现 |
|---|---|---|
| 普通编程 Agent | 25 项默认候选（其中 1 项仅供子任务）、53 项按需候选，模型只使用本轮实际定义 | Core 提供工具装配与基础校验，App 负责授权、回执、任务和委派。宿主按需接入文件与命令执行器。App 注册 Git、Worktree、目标、自动化、评审、Widget 等产品工具 |
| Go 宿主 | 通过 [App 工具服务](app-runtime.md#tools) 查找、加载、提交和读回结果。8 项内部或合并能力由宿主服务或其他工具承接 | 订阅、调度和策略由 App 实现。工作区选择、终端列表、通知、跨项目导航由 [App](app-api.md) 提供 |
| 全局 Bot | 9 项跨项目操作，普通编程 Agent 不可见 | App 解析授权范围和项目，调用对应 Core 服务 |
| 消息平台 | 6 项渠道动作，需要已绑定会话 | App 的消息适配器复核接收方、附件及外发授权 |
| MCP 或代码托管 | 10 项资源、模板、管理与代码托管能力。模型不能控制连接或直接发送任意请求 | Core 通过 ExtensionSource 查询与刷新服务目录。MCP 传输、远端调用和受控资源由宿主接入。App 展示提示模板并适配 PR 服务，实际调用使用服务限定名和协商后的参数 |
| 文档 Skill | 6 项文档处理能力 | Skill 描述流程，宿主接入有权限的文档执行器，缺少执行器时不注册 |

### 哪些参数由系统填写

- Core 从运行上下文绑定当前 Run、父任务、发送者、实例、工具版本、授权、预算与幂等键。宿主负责用户身份校验，App 解析当前项目、工作区、工作树和当前已绑定的渠道。模型不能通过 JSON 替换这些身份或覆盖授权。
- 模型只选择必要的目标，例如另一个受权项目、一个已列出的子实例或待查看的成果。涉及多个候选时使用查询返回的唯一引用，禁止猜测标识。旧快照的版本不匹配时返回冲突。
- 以下为最小输入示例。默认和按需行给出投影给模型的参数。带有“合并”“管理器”“客户端”“适配器”的行描述相应宿主接口的输入，不能把这些名称批量注册为模型工具。具体版本以当前 Schema 为准。

[文件操作](#tool-0) · [代码检索](#tool-9) · [命令、作业与终端](#tool-12) · [Git、工作区与远程节点](#tool-23) · [网络和浏览器](#tool-35) · [子 Agent 委派](#tool-45) · [任务、目标与用户交互](#tool-54) · [定时任务](#tool-65) · [跨项目与会话](#tool-70) · [记忆](#tool-78) · [技能与工具发现](#tool-83) · [MCP](#tool-87) · [成果、评审与交付](#tool-95) · [消息适配器](#tool-103) · [文档处理](#tool-109) · [组件](#tool-115)

<a id="tool-0"></a>

## 文件操作

内置本地文件工具支持工作区相对路径，也接受当前任务实际工作区根目录及其子路径的绝对写法。独立工作树使用该工作树的根目录。Windows 支持常规盘符、大小写差异和两种分隔符。根目录折算为 `.`，文件读取、版本校验、写入和审批沿用相对路径。`..`、越界路径、设备路径、UNC 和备用数据流均不作为工作区路径接受。原有外部单文件审批单独处理，`exec_command.cwd` 仍使用相对路径。

`core.LocalFilePath` 做词法检查，`core.NormalizeLocalFileCall` 统一内置文件调用中的路径。`core.LocalFileRunner` 用于判断是否适用本机路径规则。`core.OrdinaryAbsoluteFile` 只检查语法，不授予访问权。实际访问仍通过 `os.Root` 约束工作区路径。单文件读取和工具输出上限各为 4 MiB。`read_file` 的 `start`、`end` 按行号从 1 起算并包含两端。每页最多 2000 行、50 KiB，入模前还受[工具正文预算](../03-runtime/context.md#工具回查)限制。

- 响应中的 `start`、`end` 是本页实际行号。`start_byte`、`end_byte` 是相对于整个文件的字节区间，从 0 起算，左闭右开。`total` 和 `total_bytes` 分别为文件总行数和总字节数。
- `truncated` 表示请求范围还有未读内容。普通分页把 `next_start` 传为下一次的 `start`。`partial_line` 标记行片段，续读时把 `next` 原样传给 `cursor`，保留原路径和请求范围。游标绑定路径、版本与范围，文件变化后重新读取。
- 修改已有文件前先读取目标。全量覆盖须读完全文，局部改动优先用 `edit_file`。未读取时的 `write_file` 只会尝试创建新文件。读取和依赖它的写入分两次提交。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `list_dir` | 默认 · 读 | `{"path":".","depth":1}` | 目录项与下一页 |
| `read_file` | 默认 · 读 | `{"path":"README.md","start":1,"end":20}` | 正文、实际行号和字节范围，未读完时返回续读位置 |
| `read_image` | 默认 · 读 | `{"path":"ui.png","region":[0,0,100,80]}` | 图片及尺寸，检查模型视觉能力 |
| `write_file` | 默认 · 写 | `{"path":"note.md","content":"OK"}` | 创建或完整覆盖，返回路径与写入字节数 |
| `edit_file` | 默认 · 写 | `{"path":"main.go","edits":[{"old":"timeout = 10","new":"timeout = 12"}]}` | 顺序替换，每项默认唯一。要替换所有匹配，在该项内加 `"replace_all":true` |
| `apply_patch` | 默认 · 写 | `{"patch_ref":"art2"}` | 更新已读文件。多文件提交失败后尝试按版本回滚 |
| `move_path` | 按需 · 写 | `{"from":"a.md","to":"b.md"}` | 模型移动前须读取源文件。执行时核对源版本，目标已存在时拒绝覆盖 |
| `delete_path` | 按需 · 写 | `{"path":"scratch.tmp"}` | 按当前授权删除一个已读常规文件 |
| `edit_notebook` | 按需 · 写 | `{"path":"a.ipynb","cell_id":"c1","action":"replace","content":"print(1)"}` | 替换指定单元格的 source |

宿主直接调用 `move_path` 时可用 `ToolCall.Baseline` 指定源文件版本。只有宿主在获得授权后才能显式指定 `overwrite: true` 覆盖目标。

`edit_file` 按文本匹配，允许 LF 和 CRLF 对齐，保留未改动区域的换行。`replace_all` 仅接受布尔值，按不重叠的匹配替换。完全未命中时仍报错。

`apply_patch` 只能更新已读文件。托管引擎可用已授权的 `patch_ref` 或内联 `patch`，二选一。独立 Agent 只支持内联补丁。每个 `*** Update File: 路径` 下使用 `@@`，也可写 `@@ 上文原行` 指定修改位置之前的精确上下文。行首空格、`-`、`+` 分别表示保留、删除、新增。文件最后一块可追加 `*** End of File`，要求匹配到文件结尾。

```json
{"patch":"*** Begin Patch\n*** Update File: main.go\n@@ func main() {\n-    old()\n+    newCall()\n }\n*** End of File\n*** End Patch"}
```

<a id="tool-9"></a>

## 代码检索

`grep` 和 `glob` 的 `path` 默认指向工作区根目录。`grep` 可直接搜索一个文件或一个目录，`pattern` 是 Go 正则表达式，`include` 是单个文件通配模式，`exclude` 是要跳过的模式数组。`context` 为前后各 0 到 20 行，`ignore_case` 控制是否忽略大小写。`glob` 的 `path` 只接受目录。两者都返回 `items`，有下一页时把 `next` 传给 `cursor`，其他参数保持不变。`code_intelligence` 需要宿主语言服务。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `glob` | 默认 · 读 | `{"path":".","pattern":"**/*.go","exclude":["vendor"]}` | 路径页 |
| `grep` | 默认 · 读 | `{"pattern":"timeout","path":"src/main.go","include":"*.go","exclude":["*_test.go"],"ignore_case":true,"context":2}` | 匹配片段及位置 |
| `code_intelligence` | 按需 · 读 | `{"path":"main.go","line":8,"column":3,"query":"definition"}` | 定义、引用、符号或诊断 |

<a id="tool-12"></a>

## 命令、作业与终端

**Windows 本机命令环境。** 「设置 → 通用 → Windows 命令环境」同时控制本机 Agent 脚本与内置终端。可选 Git Bash、WSL、PowerShell。未选择时优先使用 Git Bash，缺失时依次尝试 PowerShell 7 和系统 Windows PowerShell。WSL 仅在主动选择后使用。SSH 工作区沿用远端环境。

工作台 `preferences.environment` 保存工具发现、额外搜索路径、明文变量、手动授权目录 `trusted`、并发开关与两级上限，以及文件快照选项。`inspectEnvironment` 返回 `paths`、`tools`，不会执行候选程序。只有用户手动确认的 `settingsSave` 可以一次增删一个可信目录，参数为 `decision="trusted_directory"`。会话活动保留排队状态、并行组、后台服务、快照结果及沙箱提示。

内置工具允许传入可选的 `approval_timeout_ms`。App 从请求进入人工审批后计时，与命令运行时限无关。省略时等待用户决定。到期后只结算一次，工具不执行，模型收到 `approval_timeout`。同一调用迟到的确认不会触发执行。独立 Core 只报告需要审批，等待和持久化由宿主负责。

`exec_command.parallel` 仅提示独立性。普通的 Go 构建与检查可自动并行。显式 false、具有输出冲突、切换工作区、提权或无法安全分析的复合脚本单独调度。后台服务单独登记。详见[并行调用](../03-runtime/tool-runtime.md)。

「设置 → 执行环境」控制搜索目录、明文变量和自动快照。直接调用和 Shell 都从[本机 Runner](../../runner/local/README.md#程序与环境)取得基础环境。设置和宿主实际解析出的搜索路径、程序裸名或解释器的目标摘要参与本机审批绑定。App 在存储事务外通过 `ProgramRevision` 取得解析摘要，派发时用 `WithProgramRevision` 和 `WithCommandRevision` 传递约束，Runner 校验即将使用的配置，目标变化后原审批失效。

本地 Runner 实现可选接口 `core.CommandTimeoutRunner`。当 `ManagesCommandTimeout()` 返回 true 时，Runner 分别限制排队、执行前快照和实际进程运行时间，`timeout_ms` 从进程启动后计时。父级取消和预算仍作用于全过程。未声明此能力的 Runner 仍由 Core 限制调用时间。包装 Runner 时应转发实际实现的能力。

| 结果 | 模型收到的信息 | 后续处理 |
|---|---|---|
| 未取得调度名额或工作区锁 | `queue_timeout`，`started=false` | 等待资源可用 |
| 执行前快照超时 | `core.ErrCheckpointTimeout` 映射为 `checkpoint_timeout`，`phase=checkpoint`，`started=false` | 检查工作区和快照开销，调整进程的运行时限不会延长快照时限 |
| 确认未启动 | `checkpoint_failed`、`executable_not_found`、`shell_not_found`、`process_start_failed` 或 `sandbox_access_denied` | 根据具体原因检查文件、程序或权限 |
| 已取得进程回执 | `state`、`exit_code`、`timed_out` 和输出 | 非零退出或已停止会回填失败结果。事后快照错误单列，不重复已执行命令 |
| 无法核实执行结果 | 本轮以 `Unknown` 结束 | 按原操作编号对账。下次用户继续时提供安全状态摘要，不自动重派 |

App 在 `core.Failure.Code` 上保留错误大类，可用 `ReasonCode` 补充固定的细分类。模型侧常规失败包含 `error`、`phase`、`reason`、`next`、`retry`，有细分类时附 `reason_code`。重试条件仅供判断，不代表新的授权。工作台按相同分类展示中文提示。本地 `Diagnostic` 的系统错误号、系统路径、原始策略文本和进程错误不会直接写入模型提示。参数校验、文件操作、审批和清单冲突仍保留各自的专用字段。

创建子 Agent 失败时，`limit` 可附 `child_capacity`（本轮总数）或 `child_concurrency`（并发名额），`denied` 可附 `parallel_workspace`（并行写入需要隔离）。子任务达到模型调用步数上限时报告 `step_limit`，耗尽任务预算时报告 `budget_exceeded`。自动审批无法允许沙箱外执行时返回 `review_escalation`。同批可处理的失败与成功的回执按原调用顺序回填，不跳过已确认的结果。

长命令日志保留退出状态、可用的归档引用和标准错误摘要。标准错误单独截短时带上 `stderr_truncated`，不改变 `job_output` 的合并流游标。模型预览含 `result_id` 时可以用 `result_read` 读取本任务保存的回执，完整分块日志依次读取 `output_refs`。

设置文档的 `preferences.windowsShell` 可省略，取值为 `git-bash`、`wsl` 或 `powershell`。Windows 宿主另返回只读的 `shellStatus`，包含实际解释器名称与启动文件是否存在。工作台通过 `workbench.Config.WindowsShell` 将读取偏好的回调交给本地 Runner。App 在每次模型请求前调用 `Runner.CommandShell`，由 `core.CommandToolForShell` 把脚本的 `shell` 限定为 `git-bash`、`wsl`、`pwsh` 或 `powershell` 中实际选中的一个，并说明对应语法。程序直调 `argv` 保持原样。改动从下一次模型请求或新终端生效，已有脚本、待审批命令与运行中的作业保持原解释器。

工作区读写模式下，脚本只声明沙箱已验证可用的后台或 TTY 能力。WSL 和受限令牌下无法启动或尚未验证的解释器按权限处理。工作区读写模式下只有单条前台非交互命令可请求沙箱外审批。内置终端不会借用会话的更高权限。详见[本地 Runner 的 Windows 命令环境](../../runner/local/README.md#windows-命令环境)。

`exec_command` 需要 Runner。只读模式禁用命令。工作区读写模式还要求 Runner 实现 `core.WorkspaceCommandRunner`，默认在文件沙箱内执行。沙箱外目标或显式申请需[单次人工确认](../05-workspace/permissions.md#escalation)。仅在支持此预检的工作区读写模式下，才能一起提供 `sandbox_permissions: "require_escalated"` 和具体的 `justification`，并保持前台、非交互。系统不补写提权参数，不自动重试。

- 脚本用 `command`。当轮工具声明了默认解释器时可省略 `shell`。本地非 Windows 工作区和 Linux SSH 工作区默认用 `sh`。没有声明默认值的宿主需要显式指定解释器，选中的解释器不可用时只开放 `argv`。`core.BindCommandShell` 按本轮定义校验并在审批前固定解释器，保留原始模型提议。
- 直调程序用 `argv`，例如 `{"argv":["go","test","./..."]}`。数组原样传递，`shell` 省略或用 `none`，不能和 `command` 混用。`cwd` 必须相对工作区。
- `timeout_ms` 限制执行时长，默认 30 秒，最大 300 秒。`wait_ms` 默认 10 秒，超过后若进程仍在运行且支持作业则返回 `job_id`。`background` 立即返回作业标识。两者需要 `job_list`、`job_output`、`job_stop`，`tty` 另需 `job_input`。
- `Running` 表示尚未结束，使用 `job_output` 续查。`exit_code` 非零表示命令失败。App 记录作业归属并在操作时绑定进程代次，由 Runner 核验。停止请求须由执行端确认。结果为 `Unknown` 时先对账，禁止直接重跑。参见[后台作业与续接](core-effects.md#jobs)和[本地 Runner](../../runner/local/README.md)。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `exec_command` | 默认 · 执行 | `{"command":"go version"}` | 在已声明的解释器运行，返回 `state`、`exit_code`、`timed_out` 或 `job_id` |
| `job_list` | 默认 · 读 | `{"state":"Running"}` | 本人获准查看的作业 |
| `job_output` | 默认 · 读 | `{"job_id":"j1","cursor":0,"wait_ms":500}` | 增量输出、下一页游标与退出状态，必要时附 `output_ref` |
| `job_input` | 默认 · 控制 | `{"job_id":"j1","chars":"y\n"}` | 只写给仍在运行的 `tty` 作业，返回当前状态，不保证命令成功 |
| `job_stop` | 默认 · 控制 | `{"job_id":"j1","reason":"用户取消"}` | 停止申请及进程树确认状态 |
| `monitor` | 宿主 / 合并 · 执行 | `{"source":"jobs","filter":{"job_id":"j1"},"timeout_ms":5000}` | 可取消的订阅和有界事件 |
| `terminal_open` | 按需 · 执行 | `{"shell":"pwsh"}` | 受管交互终端标识 |
| `terminal_list` | App / 合并 · 读 | `{"workspace_id":"w1","source":"managed"}` | 受管终端或已共享的用户终端 |
| `terminal_read` | 按需 · 读 | `{"terminal_id":"term1","cursor":0}` | 允许读取的屏幕片段或输出 |
| `terminal_send` | 按需 · 执行 | `{"terminal_id":"term1","text":"go version\n"}` | 已写入字节数，不能推断命令已成功 |
| `terminal_signal` | 按需 · 控制 | `{"terminal_id":"term1","signal":"interrupt"}` | 目标及确认状态 |
| `terminal_close` | 按需 · 控制 | `{"terminal_id":"term1","mode":"graceful"}` | 关闭与残留进程状态 |

<a id="tool-23"></a>

## Git、工作区与远程节点

本节是产品接入设计。Git、工作区准备和工作树管理依赖 App。App 的节点 API 需要宿主注入 NodeConnector，节点连接成功也不会自动注册 Git 或绑定命令执行器。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `git_status` | 默认 · 读 | `{}` | 分支、基线、暂存和未跟踪状态 |
| `git_diff` | 默认 · 读 | `{"base":"HEAD","target":"worktree","paths":["main.go"]}` | 差异和统计 |
| `git_history` | 按需 · 读 | `{"ref":"HEAD","path":"main.go","limit":10}` | 提交、单次改动或逐行来源 |
| `git_stage` | 按需 · 写 | `{"paths":["main.go"],"action":"stage"}` | 暂存区差异 |
| `git_commit` | 按需 · 写 | `{"index_digest":"sha1","message":"修复超时"}` | 本地提交引用 |
| `worktree_list` | 按需 · 读 | `{}` | 工作树、基线、占用者和写入租约 |
| `worktree_enter` | 按需 · 写 | `{"base":"sha1","branch":"fix-timeout"}` | 创建或进入隔离工作树 |
| `worktree_exit` | 按需 · 控制 | `{"keep_branch":true}` | 返回原现场、保留产物与分支 |
| `worktree_remove` | 按需 · 写 | `{"worktree_id":"wt1","keep_artifacts":true}` | 检查修改和租约后回收 |
| `workspace_prepare` | App / 合并 · 执行 | `{"workspace_id":"w1","plan_ref":"plan1"}` | 环境与依赖就绪证据 |
| `node_list` | 全局 Bot · 读 | `{"project_id":"p1"}` | 节点、连接状态与能力 |
| `node_select` | App / 合并 · 控制 | `{"workspace_id":"w1","node_id":"n1"}` | 重新验权后的执行目标 |

<a id="tool-35"></a>

## 网络和浏览器

本节为扩展规划。Core 默认不会注册这些网络或浏览器工具。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `web_search` | 按需 · 出站 | `{"query":"Go context","domains":["go.dev"],"days":30}` | 标题、链接与摘要 |
| `web_fetch` | 按需 · 出站 | `{"url":"https://example.org/","selector":"main"}` | 限长正文、最终来源和时间 |
| `browser_tabs` | 按需 · 控制 | `{"mode":"isolated","action":"list"}` | 创建独立会话、连接已共享标签页、列举、选择或解除连接。关闭页面另验权 |
| `browser_navigate` | 按需 · 出站 | `{"tab_id":"tab1","url":"https://example.org/"}` | 导航结果与页面标识 |
| `browser_observe` | 按需 · 读 | `{"page_id":"page1","region":"main"}` | 可见结构和交互候选 |
| `browser_extract` | 按需 · 读 | `{"page_id":"page1","fields":["title"]}` | 带来源的结构化内容 |
| `browser_screenshot` | 按需 · 读 | `{"page_id":"page1","region":"viewport"}` | 截图引用 |
| `browser_act` | 按需 · 执行 | `{"page_id":"page1","target":"button1","action":"click"}` | 定位、点击、输入、滚动或页内拖拽的结果。提交与发布另验权 |
| `browser_upload` | 按需 · 读、出站 | `{"tab_id":"tab1","origin":"https://example.org/","target":"file1","file_ref":"art1","version":1}` | 已选择、已传输或结果未知。选择文件即可能触发外发 |
| `browser_eval` | 按需 · 执行 | `{"page_id":"page1","version":1,"script":"document.title","timeout_ms":500}` | 限长返回值或异常。仅用于已授权的页面调试，执行端无法约束副作用时禁用 |

<a id="tool-45"></a>

## 子 Agent 委派

无论配置多少个专业角色，主模型都能省略 `role` 调用获准的 `default`。App 自动将 `default` 和 [SessionConfig.Delegates](app-runtime.md#subagents) 合并，在 agent_spawn 定义中提供当前会话的角色枚举与 When。默认只允许一层委派。宿主可用 `app.Config{MaxDepth: 2}` 允许子 Agent 再委派一层。每一层都需有派发权限，子角色只能使用父级获准的工具和资料。模型不能自填系统指令、模型 ID 或工具列表。

`artifact_refs` 只接收已授权的成果 ID 或引用。`files` 是工作区相对文件路径数组，仅向子任务提示位置，不预读文件、不增加权限。`core.ValidFileHint(path)` 按两种路径分隔符检查输入，拒绝绝对路径、上级跳转和控制字符。`isolation:"read_only"` 在没有开启工作树时也可显式选择。只有支持隔离且权限允许时才提供 `isolated`。隔离失败时拒绝派发，不退回共享写入。

| 当前可选角色 | 模型参数 | 结果 |
|---|---|---|
| 仅 default | `{"task":"定位登录超时设置"}` | 使用默认助手，继承直接父实例的模型和工具候选 |
| default 和 test_auditor | `{"role":"test_auditor","task":"核对登录测试的断言"}` | 采用自定义模型、角色指令和明确指定的工具集 |
| default 和 test_auditor | `{"task":"检查断言"}` | 仍由 default 执行，不根据任务关键词或列表顺序改派 |
| 仅 test_auditor 获授权 | `{"task":"检查断言"}` | 策略看到的 role 为 default，拒绝该请求。需要显式选择 test_auditor |
| default 和 test_auditor | `{"role":"test_audtor","task":"检查断言"}` | 名称错误，不能回退到 default |

启用委派时，角色列表始终保留 default。宿主可在 `Authorizer` 中针对具体角色拒绝 `agent_spawn`。省略角色名时，该回调会收到 `"role":"default"`。宿主为本轮指定委派计划时，主模型不再看到自主派发入口。下面的并行示例在 [analysisSession](app-runtime.md#delegation) 中明确选择 researcher 和 reviewer，default 仍然可用。

| 顺序 | 工具或事件 | 输入或回执 |
|---|---|---|
| 1 | `agent_spawn` | `{"role":"researcher","task":"定位登录超时设置，附文件位置"}` → `{"instance_id":"a1","task_id":"t2"}` |
| 2 | `agent_spawn` | `{"role":"reviewer","task":"核对登录测试有无超时断言"}` → `{"instance_id":"a2","task_id":"t3"}` |
| 3 | `agent_wait` | `{"instance_ids":["a1","a2"],"cursor":0,"timeout_ms":5000}` → `{"kind":"agent.finished","cursor":8,"instance_id":"a2","state":"Succeeded","report":{"conclusion":"现有用例只覆盖成功登录","evidence":["ev2"]}}` |
| 4 | `agent_wait` | `{"instance_ids":["a1"],"cursor":8,"timeout_ms":5000}` → `{"kind":"agent.finished","cursor":11,"instance_id":"a1","state":"Succeeded","report":{"conclusion":"登录请求超时为 3 秒","evidence":["ev1"]}}` |
| 5 | 主模型答复 | 登录请求的超时为 3 秒（ev1）。现有测试只覆盖成功登录（ev2），建议补充超时断言。 |

`agent_wait` 每次只返回一条匹配事件，仅 `agent.finished` 附带报告。`timeout_ms` 省略或为 0 时等 30 秒，上限 300 秒。`{"timeout":true,"cursor":8}` 表示本次等待到期，不取消子任务，也不能据此判断终态。用返回的游标继续等待。

单独等待一个已结束的实例会立即返回终态。报告已经交给父模型时，返回 `already_delivered` 并省略重复正文。等待多个实例时按同一 Run 的事件序号续读。子任务的 `agent.progress` 可唤醒等待，正文从父任务收件箱交付。App 也会在父模型下一次请求前[自动补入已完成的报告](app-runtime.md#delegation)。宿主用 DelegateTo 指定任务时，由 App 直接交付报告。

| 想做什么 | 模型入口 | Go 宿主的等价操作 |
|---|---|---|
| 新建子任务并补充资料 | `agent_spawn`、`agent_send` | `e.Agents().Spawn` 与 `Send`。使用返回的实例 ID 发消息，任务 ID 用于查询执行记录 |
| 等到下一条进度 | `agent_wait`，携带上次返回的游标 | `WaitNext`。命中任一实例或超时即返回，超时不取消子任务 |
| 等待全部结束 | 继续按游标等待，已结束实例不再重复计算 | `WaitAll` 一次收集全部终态。部分失败时保留成功项和各自证据 |
| 子实例交付 | 子角色用 `agent_result` 或同结构的最终输出提交报告 | `SubmitResult` 绑定当前实例和尝试，summary 映射到 Conclusion。用量和配置版本由 App 附加，普通宿主上下文直接调用 SubmitResult 会返回 ErrDenied |
| 父任务读取 | 读取 `agent_wait` 的完成事件和获准的成果引用 | `Result` 按子实例取已提交结果。不得以子实例身份再次提交 |
| 请求停止 | `agent_interrupt` 请求停止指定子实例 | `Interrupt`。未收到执行端确认前不能报告已停止 |
| 转移控制 | `agent_handoff` 只提出交接 | `Handoff` 提议，接收方 `Accept` 后使旧控制版本失效 |

以下 JSON 中的 `a1` 和 `a2` 代表上一步返回的两个实例。报告应明确列出已运行和未运行的检查，详见[回传契约](../04-agents/agents.md)。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `agent_spawn` | 默认 · 委派 | `{"role":"reviewer","task":"检查重试逻辑","isolation":"read_only","files":["retry.go"],"artifact_refs":["art1"]}` | 返回可见的 instance_id 和 task_id |
| `agent_list` | 按需 · 读 | `{"state":"Running"}` | 可见实例的 instance_id、task_id 和状态 |
| `agent_models` | 按需 · 读 | `{"role":"reviewer","requires":["tools"]}` | 仅检查角色绑定的模型。满足全部 requires 时返回该模型 ID，否则返回空列表。不会切换模型或枚举其他供应商 |
| `agent_send` | 默认 · 委派 | `{"instance_id":"a1","type":"instruction.append","text":"附上证据","artifact_refs":["art1"]}` | 追加消息的接收回执。`artifact_refs` 只能重用派发时已提供的引用 |
| `agent_progress` | 子任务默认 · 进度 | `{"text":"已复现，正在补测试"}` | 将消息发给直属父任务并继续运行。无需提供目标 ID，不能指定同级任务，单条正文最多 256 KiB |
| `agent_wait` | 默认 · 读 | `{"instance_ids":["a1","a2"],"cursor":0,"timeout_ms":5000}` | 消息、进度、完成或等待超时 |
| `agent_interrupt` | 默认 · 控制 | `{"instance_id":"a1","reason":"停止","scope":"subtree"}` | 已申请、已停止或未确认 |
| `agent_result` | 按需 · 委派 | `{"summary":"已核对超时分支","evidence":["ev1"],"artifacts":[],"changes":[],"verification":{"ran":["unit"],"not_run":["integration"]},"blockers":[],"open_questions":[]}` | 当前子实例的结构化报告，等待父任务核验 |
| `agent_handoff` | 按需 · 委派 | `{"target":"a2","task_version":3,"packet_ref":"art1"}` | 交接提议与接收状态 |

<a id="tool-54"></a>

## 任务、目标与用户交互

<a id="todo"></a>

**本轮清单**　工作台只向有工具权限的普通工作区主 Agent 开放这两项 App 工具。简单问答可跳过，多步骤工作随进展更新。主 Agent 核实子任务报告后再标记完成。

| 工具 | 输入示例 | 结果 |
| --- | --- | --- |
| `todo_list` | `{}` | 当前版本和有序条目，初始为 `{"version":0,"items":[]}` |
| `todo_write` | `{"expected_version":0,"items":[{"id":"test","text":"运行定向测试","status":"in_progress"}]}` | 完整替换后返回新版本和全部条目，传空数组清空 |

服务端从调用上下文确定运行和根任务。`expected_version` 为非负安全整数。一次最多 64 项，`id` 由 1～64 个 ASCII 字母、数字、下划线或连字符组成，首字符为字母或数字，同一清单内唯一，编辑与重排保留原 ID。`text` 为 1～512 个 Unicode 码点，禁止纯空白和控制字符。`status` 仅接受 `pending`、`in_progress`、`completed`。

冲突返回 `{"error":"conflict","version":1}` 这样的当前版本。先读最新内容，再用新的调用 ID 提交。原调用 ID 仅用于重放相同调用。清单不改变任务验收条件，详见[快照与订阅](app-api.md)。

任务属于单次运行，`task_create`、`task_list`、`task_update` 依次对应 App 的 `e.Tasks().Create`、`List` 和 `Update`。查单项时使用 `task_list({"task_id":"t1"})`，宿主调用 `Get`。跨项目目标、待确认计划和通知属于 App。询问用户如何取舍与批准一次写入分开处理。

`task_create` 在父任务下创建手工进度项，不启动模型。需要真正委派时使用 `agent_spawn`。模型只可读取和更新当前任务及其后代，更新需携带当前版本。

**回答用户提问。** `ask_user` 在托管运行中留下 Pending 回执，`s.Chat` 可以返回 `WaitReason == "input"`，问题 JSON 在 `RunResult.Reason`。同一运行只维护一个待答问题。持久运行库可恢复这个等待点。应用按原 RunID 查询 `e.Runs().Result(ctx, runID)`，向用户展示问题，取得答案后执行下列操作。为避免回答错问题，保留展示时读取的 Run 快照和版本。

```go
func answerQuestion(ctx context.Context, e *app.Engine, run app.Run, text, key string) (app.Receipt, error) {
    if run.WaitReason != "input" || text == "" || key == "" {
        return app.Receipt{}, fmt.Errorf("缺少待答问题、回答或请求键")
    }
    return e.Runs().Append(ctx, run.ID, text, app.Key(key), app.Expect(run.Version))
}
```

展示前调用 `run, err := e.Runs().Status(ctx, runID)`。版本冲突时先刷新问题。成功提交后原调用以 `{"answer":"测试"}` 这类数据完成，继续订阅事件或用 Result 查询同一次运行。若仍可能遇到审批或另一项提问，避免只调用等待终态的 Wait。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `task_create` | 默认 · 控制 | `{"objective":"复现","criteria":["记录退出码"],"dependencies":[]}` | 任务标识 |
| `task_list` | 默认 · 读 | `{"state":"Running"}` | 任务树或单项详情、阻塞关系与证据 |
| `task_get` | App / 合并 · 读 | `{"task_id":"t1"}` | 进度、依赖、证据和等待原因 |
| `task_update` | 默认 · 控制 | `{"task_id":"t1","expected_version":2,"progress":"已复现"}` | 新版本，不可自判成功 |
| `goal_create` | 按需 · 控制 | `{"title":"修复","projects":["p1","p2"],"criteria":["测试通过"]}` | 跨项目目标 |
| `goal_get` | 按需 · 读 | `{"goal_id":"g1"}` | 各项目状态和缺口 |
| `goal_update` | 按需 · 控制 | `{"goal_id":"g1","expected_version":2,"title":"修复并复验"}` | 新版本和待复核项 |
| `plan_submit` | 按需 · 交互 | `{"steps":["复现","修复"],"questions":[]}` | 待确认的计划版本 |
| `ask_user` | 默认 · 交互 | `{"question":"目标环境？","choices":["本地","测试"],"blocking":true}` | 默认 Pending，通过 Runs.Append 续接。显式设为 false 时发出 input.notified 并立即返回 Notified。两种模式均不能代替审批 |
| `notify_user` | 全局 Bot · 交互 | `{"state":"Partial","summary":"待复核","target":"r1"}` | 收件箱或获准的设备通知 |
| `notification_read` | App / 合并 · 读 | `{"source":"inbox","cursor":""}` | 获准通知和未读状态 |

<a id="tool-65"></a>

## 定时任务

定时任务由 App 按工作区和时区管理。模型传 `schedule_list({"schedule_id":"sch1"})` 查看具体触发记录。删除只影响未来触发，已经创建的运行单独取消。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `schedule_create` | 按需 · 控制 | `{"task":"汇总变更","timezone":"UTC","rule":"0 8 * * *"}` | 定时任务 |
| `schedule_list` | 按需 · 读 | `{"cursor":""}` | 计划列表或单项详情、触发时间与记录 |
| `schedule_get` | App / 合并 · 读 | `{"schedule_id":"sch1"}` | 触发条件、目标与运行记录 |
| `schedule_update` | 按需 · 控制 | `{"schedule_id":"sch1","expected_version":1,"paused":true}` | 更新或暂停后的计划 |
| `schedule_delete` | 按需 · 控制 | `{"schedule_id":"sch1","expected_version":2}` | 取消后续触发的回执 |

<a id="tool-70"></a>

## 跨项目与会话

只在全局 Bot 中开放跨项目操作。委派给同一运行内的子任务用 `agent_spawn`，去另一个工作区新开会话用 `session_dispatch`，向已有会话追加要求用 `session_send`。对外发送消息走渠道适配器。每一步分别检查授权。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `project_list` | 全局 Bot · 读 | `{}` | 可见项目及稳定标识 |
| `workspace_list` | 全局 Bot · 读 | `{"project_id":"p1"}` | 已授权工作区、节点与路径 |
| `session_list` | 全局 Bot · 读 | `{"workspace_id":"w1","cursor":""}` | 可访问的会话摘要 |
| `session_search` | 全局 Bot · 读 | `{"project_id":"p1","query":"超时"}` | 权限过滤后的命中与引用 |
| `session_read` | 全局 Bot · 读 | `{"session_id":"s1","from_seq":1,"to_seq":8}` | 获准原文及来源 |
| `session_trace` | App / 合并 · 读 | `{"session_id":"s1","scope":"source"}` | 来源、派发链及因果记录 |
| `session_dispatch` | 全局 Bot · 委派 | `{"workspace_id":"w1","task":"分析重试","refs":["art1"]}` | 新会话及首个运行 |
| `session_send` | 全局 Bot · 委派 | `{"session_id":"s1","control_version":2,"text":"补充用例"}` | 接收和应用状态 |

<a id="tool-78"></a>

## 记忆

当前按任务范围和文本子串搜索。写入需要非只读授权。sources 记录来源。retention 可取 `project`、`session`、`task`、正的 Go 时长（如 `24h`）或未来的 RFC3339 时间。作用域内共享默认采用 project 语义，未绑定 Scope 时仍隔离会话。搜索、读取和修改时清理过期记忆，宿主可调用 [PurgeExpiredMemory](core-effects.md#memory) 主动清理。示例中显式传入的 scope 需与当前任务 Scope 相同。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `memory_search` | 按需 · 读 | `{"query":"时区"}` | 候选摘要与来源 |
| `memory_read` | 按需 · 读 | `{"memory_id":"mem1","purpose":"编写测试"}` | 当前可读正文、来源和保留意图 |
| `memory_save` | 按需 · 写 | `{"text":"使用 UTC","sources":["msg8"],"retention":"project"}` | 保存的记忆和版本 |
| `memory_update` | 按需 · 写 | `{"memory_id":"mem1","expected_version":1,"text":"默认 UTC"}` | 更新后的记忆与递增版本 |
| `memory_forget` | 按需 · 写 | `{"memory_id":"mem1","scope":"project"}` | 删除回执，后续检索不再返回该记录 |

<a id="tool-83"></a>

## 技能与工具发现

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `skill_list` | 按需 · 读 | `{"source":"project"}` | 可见技能名称、描述与版本 |
| `skill_search` | 按需 · 读 | `{"query":"评审"}` | 匹配名称和描述的技能资料 |
| `skill_load` | 默认 · 读 | `{"name":"project/review","args":{"path":"main.go"}}` | 返回正文、说明、版本和单独的 args。参数只作为工具结果数据，不拼入技能指令 |
| `tool_search` | 默认 · 读、选择 | `{"query":"git"}` | 获准候选与版本，选定后在下一次模型请求加入定义 |

<a id="tool-87"></a>

## MCP

宿主通过 `app.WithExtensions(source, "catalog")` 指定可查询的服务，并启用 Discovery 和明确的 Policy。根任务首次查询时按作用域发现可用工具。也可由宿主显式调用 `e.DiscoverMCP(ctx, taskID, serverID)`。模型沿用 `tool_search` 查询和选择，下一轮才获得带完整 Schema 的定义。调用前 App 重新核验服务器状态、工具版本和参数定义。定义变更后须重新搜索、加载。参见[完整接入示例](core-effects.md#mcp)。

下列管理、资源、模板和事件入口属于适配器设计。内置的发现流程不会给模型开放管理权限或任意 URI 读取权限。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `mcp_list_servers` | MCP 管理器 · 读 | `{"project_id":"p1"}` | 已批准的服务及连接状态 |
| `mcp_wait` | MCP 管理器 · 读 | `{"server_ids":["srv1"],"timeout_ms":3000}` | 就绪、失败或超时 |
| `mcp_list_resources` | MCP 资源 · 读 | `{"server_id":"srv1","cursor":""}` | 可读取的资源页 |
| `mcp_list_templates` | MCP 资源 · 读 | `{"server_id":"srv1","cursor":""}` | 资源 URI 模板与参数 |
| `mcp_read_resource` | MCP 资源 · 读 | `{"server_id":"srv1","uri":"docs://repo/readme","limit":1000}` | 资源内容、类型与来源 |
| `mcp_list_prompts` | MCP 客户端 · 读 | `{"server_id":"srv1","cursor":""}` | 可用提示模板与参数说明 |
| `mcp_get_prompt` | MCP 客户端 · 读 | `{"server_id":"srv1","name":"review","args":{"file":"main.go"}}` | 带来源的预览，用户选择后加入上下文 |
| `mcp_events` | MCP 管理器 · 控制 | `{"server_id":"srv1","topic":"resources","action":"subscribe"}` | 订阅标识及事件游标 |

<a id="tool-95"></a>

## 成果、评审与交付

前三项成果工具由 App 托管。发布时可以传工作区路径，或直接传 `{"name":"report.md","text":"复核通过"}`。两种方式互斥，路径方式还需 read_file。宿主直接保存字节可以用 `e.Publish(ctx, taskID, "report.md", data)`。后续评审与交付由 App 或宿主适配器提供。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `artifact_publish` | 按需 · 写 | `{"path":"report.md","scope":"project"}` | 本地不可变版本和引用 |
| `artifact_read` | 按需 · 读 | `{"artifact_id":"art1","version":1,"start":1,"end":20}` | 内容片段与完整性信息 |
| `artifact_list` | 按需 · 读 | `{"kind":"report"}` | 允许访问的成果和修订关系 |
| `review_report` | 按需 · 写 | `{"revision_id":"rev1","path":"main.go","line":9,"issue":"超时","severity":"high","repro":"运行测试"}` | 评审记录 |
| `change_apply` | 按需 · 写 | `{"change_set_id":"cs1","base":"sha1","hunks":["h1"]}` | 冲突报告或已应用差异 |
| `checks_run` | 按需 · 执行 | `{"revision_id":"rev1","checks":["unit"]}` | 退出码、用例数、日志与证据 |
| `pr_read` | MCP / CLI · 出站 | `{"repository_id":"repo1","number":12}` | 版本、Diff、评论与检查状态 |
| `pr_publish` | MCP / CLI · 出站 | `{"repository_id":"repo1","revision_id":"rev1","action":"create_draft"}` | 远端回执或待核对 |

<a id="tool-103"></a>

## 消息适配器

以下是宿主交给适配器的请求。绑定与渠道由 App 根据当前已认证的来源解析。跨目标发送时从获准候选中选择具体收件对象，成功的本地提交要与平台最终回执分开记录。

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `im_history` | 消息适配器 · 读 | `{"binding_id":"b1","cursor":""}` | 授权历史页 |
| `im_members` | 消息适配器 · 读 | `{"binding_id":"b1","query":"开发组"}` | 可见成员和消歧信息 |
| `im_read` | 消息适配器 · 读 | `{"binding_id":"b1","message_id":"msg1"}` | 正文、引用与附件元数据 |
| `im_attachment` | 消息适配器 · 读 | `{"binding_id":"b1","message_id":"msg1","attachment_id":"att1"}` | 文件或图片引用 |
| `im_send` | 消息适配器 · 出站 | `{"binding_id":"b1","platform":"qq","target":"chat1","text":"检查完成"}` | 投递回执 |
| `im_send_file` | 消息适配器 · 出站 | `{"binding_id":"b1","target":"chat1","file_ref":"art1"}` | 上传和投递结果 |

<a id="tool-109"></a>

## 文档处理

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `document_inspect` | Skill 专项 · 读 | `{"file_ref":"art1","version":1,"range":"all"}` | 结构、模板、版式、样式和占位符 |
| `document_extract` | Skill 专项 · 读、产物 | `{"file_ref":"art1","version":1,"range":"1-2","kind":"text"}` | 文本片段、图片或素材引用及原始位置 |
| `document_convert` | Skill 专项 · 执行 | `{"file_ref":"art1","version":1,"format":"pdf"}` | 转换后的成果 |
| `document_render` | Skill 专项 · 执行 | `{"file_ref":"art1","version":1,"pages":[1],"dpi":120}` | 预览图片与页码 |
| `document_recalculate` | Skill 专项 · 执行 | `{"file_ref":"art1","version":1,"mode":"full"}` | 重算副本与错误摘要 |
| `document_validate` | Skill 专项 · 读、校验 | `{"file_ref":"art1","version":1,"checks":["overflow"],"preview_ref":"art2"}` | 格式错误、溢出或遮挡位置、未检查项 |

<a id="tool-115"></a>

## 组件

| 名称 | 入口与权限 | 参数样例 | 预期结果 |
|---|---|---|---|
| `widget_docs` | 按需 · 读 | `{"kind":"table","protocol_version":1}` | 支持的参数、交互事件、限制与示例 |
| `widget_render` | 按需 · 展示、产物 | `{"kind":"table","config":{"columns":["耗时"]},"data_ref":"art1","summary":"测试耗时 2 秒"}` | 校验后的组件 ID 与版本。客户端负责显示 |
