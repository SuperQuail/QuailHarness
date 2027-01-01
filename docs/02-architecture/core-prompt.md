# Core 提示词 · 从模板到指令块

[Core 与 App 分层](core-design.md) · [Core 调用手册](core-api.md) · [上下文装配](../03-runtime/context.md)

<a id="prompt-api"></a>

## 第一次使用

**当前可用。** `github.com/superquail/quailharness/core/prompt` 可离线生成指令，不依赖模型、会话、数据库或 App。实现见 [Builder](../../core/prompt/prompt.go) 和[模板与格式函数](../../core/prompt/template.go)。下文保留 L1、L2、L4 分层以兼容后续上下文设计。独立 Builder 按层和顺序组装。托管会话有硬预算且模型提供可计算的用量上界时，Core 会从优先级最低的可选块开始裁剪，保留必需块和完整的工具往返。裁剪结果见 [ContextReport](core-ledger.md)。

```go
package main

import (
    "context"
    "fmt"
    "log"

    "github.com/superquail/quailharness/core/prompt"
)

func main() {
    p, err := prompt.New().
        System("Review the code for correctness.").
        Rules("Order findings by severity.", "Include file paths.").
        Build(context.Background())
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(p.Text())
}
```

预期输出如下。段落间隔一个空行，列表项各占一行。

```text
Review the code for correctness.

- Order findings by severity.
- Include file paths.
```

| 要完成的事 | 从这里开始 |
|---|---|
| 替换一次变量，得到字符串 | [Render](#prompt-templates) |
| 保存一份模板，每轮换一组变量 | [Template 和 BuildWith](#prompt-templates) |
| 根据可用工具添加规则 | [Section 和 HasTool](#prompt-sections) |
| 主 Agent 和只读审查员共用规则 | [Clone 和 Registry](#prompt-agents) |
| 定位没有生效的规则和渲染错误 | [Inspect 和 BuildError](#prompt-inspect) |
| 核对签名与行为 | [公开声明与默认行为](#prompt-contract) · [离线验收](#prompt-tests) |

**输出边界**　`p.Text()` 方便人阅读，`p.Instructions` 保留逐段来源、版本和顺序。手动生成请求时设置 `core.Request{Instructions: p.Instructions, Messages: messages}`，避免同时传入已拼好的全文。托管会话由 Core 合并角色约束、模板、宿主指令与已加载技能，模型接收单独的消息、工具定义和回执。记忆需要显式工具或宿主提供，完整规划见[上下文设计](../03-runtime/context.md)。

下文示例函数可追加在同一个 Go 文件中，按需在上方导入区增加 `io/fs`、`errors` 和 `github.com/superquail/quailharness/core`。最后的[接口声明](#prompt-contract)属于库本身。

<a id="prompt-templates"></a>

## 一次替换与多轮复用

只用一次时直接得到字符串。若语言为 Go，结果为“Review the code using Go conventions.”。

```go
func reviewLine(language string) (string, error) {
    return prompt.Render("Review the code using {{.Language}} conventions.", map[string]string{
        "Language": language,
    })
}
```

如果模板来自软件包内的 `review.md`，只需读取一次。下面的函数接受 `embed.FS` 或其他 `fs.FS`。调用方可多次使用返回的 Builder，每次给出不同的变量。

```go
func loadReview(files fs.FS) (*prompt.Builder, error) {
    source, err := prompt.FromFS(files, "review.md")
    if err != nil {
        return nil, err
    }
    return prompt.New().
        Template("guide", source).
        Add("format", prompt.Join(
            prompt.Heading(2, "Report format"),
            prompt.List("Location", "Steps to reproduce", "Suggested fix"),
        )), nil
}

func renderReview(ctx context.Context, b *prompt.Builder, language string) (prompt.Result, error) {
    return b.BuildWith(ctx, prompt.Input{
        Vars: map[string]string{"Language": language},
    })
}
```

例如，`b, err := loadReview(files)` 成功后，分别用 `renderReview(ctx, b, "Go")` 和 `renderReview(ctx, b, "Rust")` 构建两次。若模板为 `Review the code using {{.Language}} conventions.`，两次只有第一段不同。临时从磁盘读取可信模板时可以直接调用 `FromFile`。

```go
func localReview(ctx context.Context) (prompt.Result, error) {
    source, err := prompt.FromFile("prompts/review.md")
    if err != nil {
        return prompt.Result{}, err
    }
    return renderReview(ctx, prompt.New().Template("guide", source), "Go")
}
```

- `Add` 保留原文。只有 `Template` 和 `Render` 解析模板，支持 `{{.Key}}` 和 `{{if .Key}}…{{end}}`。实际取值的分支缺少键时返回 `ErrMissingVar`，空字符串是已提供的值。替换结果不会作为新模板执行。
- 文件调用只读取指定的 UTF-8 源码，立即返回读取错误，校验失败返回 `ErrInvalid`。调用方先确认路径的授权和可信范围。加载器不会递归搜索目录，模板不提供执行命令或访问网络的函数。
- 变量用于可信配置。用户原话、网页、仓库中的任意文件及工具回执保留原角色与来源，交给上下文引擎。将外部文本包在 XML 或 Markdown 里不改变它的信任等级。

### 在模板中放入格式示例

```go
func outputGuide() (string, error) {
    example, err := prompt.JSON(map[string]string{"severity": "high"})
    if err != nil {
        return "", err
    }
    tag, err := prompt.XML("scope", "API & CLI")
    if err != nil {
        return "", err
    }
    return prompt.Join(
        tag,
        prompt.NumberedList("List the evidence.", "Recommend a fix."),
        prompt.CodeBlock("json", example),
    ), nil
}
```

| 辅助函数 | 输出规则 |
|---|---|
| Heading、List、NumberedList | Markdown 标题级别限定在 1 到 6，越界时取最近边界。列表从第一条开始逐行输出，空列表返回空串 |
| Join、CodeBlock | Join 略过空白段，保留非空段内部的换行和缩进。代码围栏至少三个反引号，长度超过正文中最长的连续反引号 |
| XML、JSON | 上例分别得到 `<scope>API &amp; CLI</scope>` 和 `{"severity":"high"}`。非法标签返回 `ErrInvalid`，无法编码为 JSON 的值返回编码错误 |

<a id="prompt-sections"></a>

## 只有工具可用时才加入对应规则

`Section` 适合需要独立开关、来源版本或动态内容的指令。没有这些要求时直接用 `Add`。下面的模板只在本轮具备 `git_diff` 时提示检查差异。 `git_diff` 是宿主或 App 注册的业务工具，示例使用手工传入的工具名演示条件判断。

```go
func reviewer() *prompt.Builder {
    return prompt.New().
        Role("Review the code.").
        Section(prompt.Section{
            ID: "git.review", Source: "builtin/review.md", Version: "v1",
            When: prompt.HasTool("git_diff"),
            Content: "Inspect the current diff first.",
        }).
        Section(prompt.Section{
            ID: "focus", Layer: prompt.L4,
            When: func(v prompt.View) bool {
                return v.HasTool("grep") && v.Var("Focus") != ""
            },
            Provider: func(ctx context.Context, v prompt.View) (string, error) {
                if err := ctx.Err(); err != nil {
                    return "", err
                }
                return "Focus on " + v.Var("Focus") + ".", nil
            },
        })
}

func previewReview(ctx context.Context) (prompt.Result, error) {
    return reviewer().BuildWith(ctx, prompt.Input{
        Vars: map[string]string{"Focus": "error handling"},
        ToolNames: []string{"git_diff", "grep"},
    })
}
```

上例依次生成 `role`、`git.review`、`focus` 三个块。删除 `grep` 后，最后一段跳过，Provider 的调用次数为零。执行 `reviewer().Build(ctx)` 时仅保留角色。

**内置提示词**　Core 和 App 的内置提示词与固定上下文标记统一使用英文，包括角色、权限、委派规则，以及[首次摘要和增量更新](../../core/compaction.go)的指令。托管会话有可见工具时才加入 `core.tools`，说明如何选择专用工具、安排相互依赖的调用和核验结果。每项工具及其参数的说明通过 `Request.Tools` 提供，详见[工具调用手册](core-tools.md)。宿主提供的模板、指令、Skill、自定义工具和用户消息保留原文。回复和交接摘要可沿用用户的语言。

**工具名称的来源**　离线示例显式传入名称便于测试。实际执行时，Runtime 从本轮已加载且允许使用的工具定义提取名称，保持两者同源。传入名称仅影响规则选择，不会加载工具、授予权限或生成工具参数定义。每次模型调用前重新求值，撤权后失效的提示不应继续出现。

### 把规则交给独立 Agent 或托管会话

独立模式使用 `coretools "github.com/superquail/quailharness/core/toolset"`，传 `core.AgentConfig{Model: model, Prompt: reviewer(), Root: root, Toolset: coretools.ReadOnly()}` 给 `core.NewAgent`。Agent 每轮自动提供 ToolNames，不会自动填入上例的 Focus。需要变量时可用 Provider 读取受信任的配置，或在托管模式下按当前角色传入。

下面的托管示例用 `github.com/superquail/quailharness/app/toolset` 为 `app.WithToolset` 提供工具集。

```go
func reviewEngine(model core.LanguageModel, root string) (*app.Engine, error) {
    rules := reviewer()
    inject := app.InstructionFunc(func(ctx context.Context, in app.InstructionInput) ([]prompt.Block, error) {
        names := make([]string, 0, len(in.Tools))
        for _, ref := range in.Tools {
            names = append(names, ref.Name)
        }
        result, err := rules.BuildWith(ctx, prompt.Input{
            Vars: map[string]string{"Focus": "error handling"},
            ToolNames: names,
        })
        if err != nil {
            return nil, err
        }
        return result.Instructions, nil
    })
    return app.New(model, app.WithWorkspace(root, core.ReadOnly),
        app.WithToolset(toolset.ReadOnly()), app.WithInstructions(inject))
}
```

例中只声明文件工具，因此 grep 规则生效，git_diff 规则跳过。宿主指令块 ID 必须避开 `core.` 前缀。注入函数可能用于真实请求及 `e.Context().Preview`，应避免产生外部副作用。只需核对历史请求时，使用 `e.Context().Snapshot(ctx, turnID)`。

持久化模板另走 `e.Context().SaveTemplate(ctx, app.Template{Name: "rule", Source: "Your role is {{.Role}}. Available tools include {{.Tools}}."})`，将返回的 TemplateRef 放进 SessionConfig.Prompt 或 Profile.Prompt。当前模板变量为 Role、Mode、Scope、ModelID 和 Tools，Tools 是本轮工具名组成的字符串。内联 Delegate.Prompt 按原文处理。

<a id="prompt-agents"></a>

## 主 Agent 和子 Agent 分别构建

使用[默认助手](app-runtime.md#subagents)时，无需手动克隆父角色的提示词。以下是默认配置中主模型和子模型各自看到的内容示例。

| 位置 | 示例内容 |
|---|---|
| 主模型看到的角色用途 When | Handle a self-contained task that needs no specialist. |
| default 的通用角色指令节选 | Complete only the delegated task. Return a JSON report with your conclusion, supporting evidence and checks you could not run. |
| 本次输入 | 找出登录超时设置，附文件和行号 |

配置子角色 Prompt 时，Core 在通用约束和结构化回传要求之外追加角色指令。默认派发一层子 Agent，宿主可用 [WithMaxDepth](core-state.md) 调整深度，默认助手依照有效工具集合单独执行。

先定义共用规则，再克隆出各角色的 Builder。只有两个固定角色时，下面一个函数就够了。

```go
func guides() (*prompt.Builder, *prompt.Builder) {
    base := prompt.New().Rules("Support each conclusion with evidence.")
    main := base.Clone().Role("Implement the requested change.").Section(prompt.Section{
        ID: "edit", When: prompt.HasTool("edit_file"), Content: "Run relevant tests after editing.",
    })
    child := base.Clone().Role("Conduct a read-only review.").Add("format", "Report risks and evidence.")
    return main, child
}
```

需要按角色名查找时，再创建 Registry。下例把预览结果分别交给调用方。修改查到的模板不会影响已注册的版本。

```go
func compareRoles(ctx context.Context) (prompt.Result, prompt.Result, error) {
    main, child := guides()
    roles := prompt.NewRegistry()
    if err := roles.Register("reviewer", child); err != nil {
        return prompt.Result{}, prompt.Result{}, err
    }
    review, err := roles.Lookup("reviewer")
    if err != nil {
        return prompt.Result{}, prompt.Result{}, err
    }
    a, err := main.BuildWith(ctx, prompt.Input{ToolNames: []string{"edit_file"}})
    if err != nil {
        return prompt.Result{}, prompt.Result{}, err
    }
    b, err := review.BuildWith(ctx, prompt.Input{ToolNames: []string{"read_file"}})
    if err != nil {
        return prompt.Result{}, prompt.Result{}, err
    }
    return a, b, nil
}
```

两份指令都有证据规则。只有开发者包含修改后的测试要求。实际的只读限制由 Core 和执行端检查。

| 使用场景 | 谁保存什么 |
|---|---|
| 进程内按名称复用 | Registry 保存 Builder 定义的副本。模板中的 Go 回调由宿主提供，不能序列化成可恢复的角色 |
| [内联角色](app-runtime.md#subagents) | `app.Delegate{Name: "locator", When: "Locate the implementation.", Prompt: "Cite files and line numbers."}`。When 进入主模型的角色说明，Prompt 作为字面文本进入子角色指令块。任务文本作为独立输入，不能覆盖硬约束 |
| 通用子角色 | default 或省略 Prompt 的自定义角色采用内置通用说明。每次重建共享硬约束、角色指令、当前工具相关规则和交付要求。角色指令只替换自己的块，不复制父角色提示词、历史或其他子任务材料 |
| [主模型选择角色](app-runtime.md#delegation) | 会话合并 default 与 Delegates。主模型可用 agent_spawn 时，工具定义提供角色枚举和 When。角色完整 Prompt 不进入主模型的说明。已指定本轮派发计划时，模型看不到自主派发入口 |
| [持久化角色与委派](app-runtime.md#agents) | 使用模板的 Profile 绑定已保存模板的 ID 和版本。Runtime 解析该版本、计算子任务有效权限和可见资料，再按轮构建。缺失的版本须报告给调用方，不得静默换用最新版 |
| 核对实际使用情况 | 预览只说明给定输入生成的指令。可从子任务的上下文快照读取 ModelID、Sections、Tools 和摘要。要查角色版本请查看 Child.ProfileVersion |

<a id="prompt-inspect"></a>

## 查看生效的指令和跳过原因

```go
func inspect(ctx context.Context) error {
    p, err := reviewer().Build(ctx)
    if err != nil {
        return err
    }
    for _, s := range p.Inspect().Sections {
        fmt.Println(s.ID, s.Status, s.Reason)
    }
    return nil
}
```

此例中 `role` 为 `included`，`git.review` 和 `focus` 均为 `skipped`，原因为 `condition_false`。报告保留来源与版本，不复制原文和变量值。读取报告和调用 Text 均不再触发 Provider。需要定位缺失变量时，可通过错误类型取得片段 ID。

```go
func diagnose(ctx context.Context) error {
    _, err := prompt.New().Template("guide", "Use {{.Language}}.").Build(ctx)
    var detail *prompt.BuildError
    if errors.Is(err, prompt.ErrMissingVar) && errors.As(err, &detail) {
        fmt.Println(detail.SectionID, detail.Error())
    }
    return err
}
```

此例返回的片段 ID 是 `guide`。补齐 `Vars["Language"]` 后重新构建。错误链由 `BuildError.Unwrap()` 暴露，通常用 `errors.Is` 和 `errors.As` 检查，无需匹配文本。若宿主需要原始原因，可用 `cause := detail.Unwrap()` 在本地处理，避免将可能包含敏感参数的错误原文转发给模型。

<a id="prompt-contract"></a>

## 公开声明与默认行为

**接口声明块**　以下签名对应当前 `package prompt`。导入 `context` 和 `io/fs`，省略实现和私有字段。错误变量均可用 `errors.Is` 判断。

```go
type Builder struct{}
type Registry struct{}
type Input struct {
    Vars map[string]string
    ToolNames []string
}

type Layer string
const (
    L1 Layer = "L1"
    L2 Layer = "L2"
    L4 Layer = "L4"
)

type View interface {
    Var(key string) string
    HasTool(name string) bool
}
type Condition func(View) bool
type Provider func(context.Context, View) (string, error)
type Section struct {
    ID, Content, Source, Version string
    Layer Layer
    Order, Priority int
    Required bool
    When Condition
    Provider Provider
}

type Result struct {
    Instructions []Block
}
type Block struct {
    ID, Source, Version, Content string
    Layer Layer
    Priority int
    Required bool
}
type Report struct {
    Sections []SectionInfo
    Hash string
}
type SectionInfo struct {
    ID, Source, Version, Status, Reason string
    Priority int
    Required bool
    Layer Layer
}
type BuildError struct {
    SectionID string
    Err error
}
var (
    ErrInvalid error
    ErrDuplicate error
    ErrNotFound error
    ErrMissingVar error
)

func Render(source string, vars map[string]string) (string, error)
func FromFS(files fs.FS, name string) (string, error)
func FromFile(path string) (string, error)
func Heading(level int, text string) string
func List(items ...string) string
func NumberedList(items ...string) string
func Join(parts ...string) string
func CodeBlock(lang, text string) string
func XML(tag, text string) (string, error)
func JSON(value any) (string, error)

func New() *Builder
func (b *Builder) System(text string) *Builder
func (b *Builder) Role(text string) *Builder
func (b *Builder) Rules(items ...string) *Builder
func (b *Builder) Add(id, text string) *Builder
func (b *Builder) Template(id, source string) *Builder
func (b *Builder) Section(s Section) *Builder
func (b *Builder) Clone() *Builder
func (b *Builder) Build(ctx context.Context) (Result, error)
func (b *Builder) BuildWith(ctx context.Context, in Input) (Result, error)
func HasTool(name string) Condition
func NewRegistry() *Registry
func (r *Registry) Register(name string, b *Builder) error
func (r *Registry) Lookup(name string) (*Builder, error)
func (p Result) Text() string
func (p Result) Inspect() Report
func (e *BuildError) Error() string
func (e *BuildError) Unwrap() error
```

### 构建规则

1. 链式方法修改并返回当前 Builder，追加时不执行回调。用 `Clone` 创建独立副本后再修改。完成配置后允许并发构建，调用方保证回调并发安全。禁止在同一实例上同时修改与构建。
2. `Build(ctx)` 等价于 `BuildWith(ctx, Input{})`。每次读取本轮输入快照，空 Builder 成功返回空指令集。View 只读，缺少变量时 Var 返回空串。工具名大小写敏感，重复名称视为同一项。
3. 校验定义后，按注册顺序判断 When。条件不成立则跳过，包括标记为 Required 的片段。条件成立才渲染模板或执行 Provider，动态返回值按字面处理。每个启用片段的 Provider 在一次构建中最多执行一次，失败或取消后立即停止后续工作。
4. 指令按 L1、L2、L4 排列，同层按 Order 升序，再按注册顺序。L1 为稳定规则，L2 为会话级说明，L4 为本轮动态指令，默认 L1。Priority 是保留的优先级元数据。Required 决定空结果是否报错，两者均不改变排序和授权。
5. `Text()` 按输出顺序用 Join 连接正文。Inspect 按注册顺序返回每段的判定副本。Hash 覆盖实际输出的有序块和来源版本，仅用于比较指令。托管运行按轮保存上下文摘要。修改结果中的 Instructions 不会重新生成旧报告。结果切片与输入、其他轮次和报告不得共享可写存储。

| 设置或错误 | 确切行为 |
|---|---|
| System、Role、Rules | 固定 ID 依次为 `system`、`role`、`rules`。Rules 用 List 生成一段。三者与 Add、Template 默认必需。要分组可用 `Add("style", prompt.List("短句", "附证据"))` |
| 显式 Section | ID 必须非空且在同一 Builder 内唯一。Content 与 Provider 二选一。Required 默认 false，空白动态结果跳过并报告 `empty`。必需段的空白结果会导致失败 |
| Source、Version | 默认来源为 `caller`。缺少版本时记录已求值内容的摘要，跳过且无显式版本时版本留空。调用者提供的标签只用于追踪，不能自行授予权限 |
| ErrInvalid | 空 ID、非法层、无效模板语法、空白静态内容、必需段为空、同时提供正文和回调等错误。链式定义的错误在构建时返回 |
| ErrDuplicate、ErrNotFound | 构建时遇到重复 ID 返回 ErrDuplicate。Register 立即拒绝同名注册并保留旧值。Lookup 未找到模板返回 ErrNotFound。空名称或空 Builder 指针返回 ErrInvalid |
| ErrMissingVar | Render 在替换时返回，Template 在构建时返回，错误指明缺少的键名，不输出变量值 |
| 回调失败、取消、超时 | Build 和 BuildWith 返回零值 Result 与可解包的 BuildError。全局错误的 SectionID 为空。调用方可用 `errors.Is(err, context.Canceled)` 判断取消。失败时不返回部分指令 |

<a id="prompt-tests"></a>

## 离线验收

执行 `go test ./core/prompt` 验证模板、组装、错误与报告。宿主指令和子任务集成见 [Context 测试](../../app/context_test.go) 与[运行时测试](../../app/runtime_test.go)。

| 测试动作 | 预期结果 |
|---|---|
| 只依赖公开包运行首个示例 | 逐字匹配预期输出，未读取项目配置、打开数据库或访问网络 |
| 同一份模板连续生成 Go 和 Rust 指令 | 只改变已绑定变量的片段。替换值含花括号时不递归执行。Add 始终保留花括号 |
| 依次传入两项、一项、零项工具名 | 分别得到 3、2、1 个指令块。条件为假时不调用 Provider。未生成工具定义、消息或用量记录 |
| 修改 Lookup 的返回值，再查询同一角色 | 保留原定义。并发构建时各次使用独立的输入快照，宿主保证回调及闭包并发安全 |
| 固定输入，连续调用 Text 和 Inspect | 不重新读取来源或执行回调。相同输入及回调结果生成相同的指令摘要 |
| 缺少模板变量、重复 ID、取消回调 | 均无部分输出。按错误类型和片段 ID 定位原因，不依赖错误文本 |
| 联合验证只读委派 | 主任务可写、子任务只读时，子任务看不到修改提示。撤权后下一轮工具定义与相关提示一起消失，实际操作仍由执行端核验 |
