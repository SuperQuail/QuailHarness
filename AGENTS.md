# AGENTS.md

## 项目简介

QuailHarness 是编程 Agent 的运行底座与工作台，支持多模型对话、工具调用和子 Agent 委派。Windows 桌面端和浏览器入口共用工作台宿主。`qhcode`（CLI/TUI）、常驻调度和跨设备接手仍在规划中。

### 当前仓库结构

- `core/` 是 Go 核心库（`github.com/superquail/quailharness/core`，模块声明 Go 1.26），负责模型协议、Prompt、单 Agent、工具、历史运算、85% 自动压缩判定、交接摘要与执行检查点。只处理调用方传入的历史，不查找、读写或管理会话，不依赖 App、Ent 或数据库驱动。
- `app/` 通过 Core 公开接口托管会话、历史、分叉、摘要、预算、恢复、审批、任务与用量。`app/workbench/` 管理项目、仓库、节点和工作区的登记与绑定，按需取得引擎和 Runner。`app/bot/` 负责全局 Bot 派发和跟进。
- `cmd/qhdesktop/` 在同一进程中启动 `internal/native/` 的 Wails 3 窗口和 `internal/workbench/` 的本机回环服务，关闭主窗即退出。`cmd/qh-workbench/` 用浏览器打开同一套服务。`internal/desktop/` 提供独立的审批和回退冲突页面。
- `internal/workbench/` 处理 HTTP、身份校验、界面字段转换和系统能力适配。宿主向 `app/workbench.SessionPolicy` 提供权限上限、配置快照、版本保护、模型解析和按授权查询凭据的能力。`internal/settings/` 依赖 App，App 不得反向导入宿主设置包。
- `runner/local/` 负责本机执行、作业、检查点和工作树管理，可通过 `app.WithRunner` 接入。`runner/ssh/` 通过 OpenSSH 桥接已部署的 Linux `cmd/qh-runner/`。桌面端支持窗口内启用 SSH，`-no-ssh` 或 `-ssh=false` 禁止本次启用。浏览器入口只认启动时的 `-ssh`。只在用户确认打开或重连时拨号，远端不可用时禁止转到本机执行。
- `src/` 是桌面与浏览器共用的 React 19 工作台（Tailwind CSS v4 + Vite 8）。`packages/ui/` 提供独立组件库 `@quail/ui`，`apps/playground/` 提供展示页。
- [文档目录](docs/README.md)汇总产品与架构说明。[桌面运行时计划](docs/02-architecture/desktop-runtime-plan.md#acceptance)单列各阶段的目标与验证记录。

## 编写规范

### 模块边界
- `core/` 仅负责通用 Agent 运行时，不引入项目、Git、Worktree、PR 或界面逻辑。`core/prompt` 与 `core/toolset` 保持独立，不反向依赖 `core` 根包。
- 手动创建、Bot 派发和会话修改共享 `app/workbench` 的 `SessionPolicy.EngineConfig()`。策略引擎用 `Engine.ChangeSession` 修改会话。模型解析、审批绑定和凭据访问在存储事务外完成，写入前核对配置源、版本及目标归属。Bot 和远端权限不得超过工作区读写。
- SSH 的启用偏好、目录读写和模型出站分别校验。授权按工作区、连接代次、配置源与版本、路由和授权修订号核对。保存须提交同一响应中的三项版本，包括零值。`409` 后丢弃旧选择并重新读取，不自动重发。主任务可在清单授权内更新 TODO，不能据此提升远端读写权限。
- 远端运行订阅先 `h.engine`，再 `bindSSHWatch`，最后交给 `h.watchRun` 校验归属和游标。换代或不可用时终止旧流，同批 `workspace.updated` 要先核对目录再处理运行通知。断线先阻止新写入，按原 `ActionID` 查询 `Reconcile`，作业退出另查 `WaitJob`，禁止补发命令或终端按键。复测 `TestSSHGrantTodoAndUsage`、`TestSSHWatch` 系列、`TestSSHWorkbenchJourney`、`tests/ssh-workbench.cjs` 和 `tests/incremental-workbench.cjs`。核对原操作回执、Run 状态和进程退出证据时分别记录。同名目录的离线回归使用本地 Runner 和模拟链路，[实机验收](docs/02-architecture/desktop-runtime-plan.md#f-live)另列。见[连接和恢复](docs/05-workspace/remote.md#current)。
- 自动标题由 `s.AutoTitle(ctx, app.TitleRequest{…})` 管理。宿主只在发送成功且版本推进后调用，传入工作区、运行、发送前版本、用户原文和可选工具模型配置。迟到的标题不得覆盖改名、换配置或后续发送。
- 工作台从 `DisplayTimelinePage` 的已核验最新页取得 `Snapshot`。旧页只补历史。运行头无法核验时保留正文原有的历史模式，宿主隐藏控制、游标和实时数据。快照、持久事件与游标在同一写事务中更新。按 `run.TaskID` 识别根任务，子任务详情另行授权。
- `watch` 续读已消费的 `seq`，`watchState` 单独跟踪 `revision`。计量和清单按各自的版本原地更新。仅这两类事件不得触发正文、全局目录、Git 或模型调用。改动消息分页时，以当轮索引偏移和行长核对实际读量，保留分页边界与正文校验断言。[启动对照](docs/02-architecture/workbench-startup-comparison.md)分开记录首页、主动翻页和完整历史的请求与实读页数。启用但未连接的 SSH 工作区在冷启动、复读、恢复、搜索和 Bot 枚举时均不得拨号。
- 上下文圆环只读已核验主任务的当前输入。按最终 `FitContext` 的来源和窗口展示，账本保留各次实际派发。每次重试生成新的 `TurnID` 和 `RequestID`，用任务、模型和两项标识校验回执。只有有效的普通请求实测值可用于 `ContextAnchor`，估算、上界、过期或缺失的回执都不能生成锚点。修改计量时对照 `TestLiveContextUsage` 系列、`TestRunWatchContextUsageFromDispatch` 和 `tests/context-workbench.cjs`。
- `app/toolset.Todo` 仅供获授权的普通工作区根任务。清单写入、版本、事件和调用回执同事务提交。按调用 ID 重放前先校验身份，子任务不能借父任务的 ID 读取或重放。重开和空闲重算预设均须保护已有会话和主任务的清单授权。修改后复测 `TestTodoIdleEditPreservesGrants`、`TestTodoAndContextUsage` 和 `tests/todo-workbench.cjs`，同时核查审批、Git 和 Task 验收语义。
- 独立 Agent 用 `core/toolset`，托管会话与角色用 `app/toolset`。清单、任务、委派、记忆和成果工具的定义、专用校验、读写分类、授权与执行由 App 管理，Git 另行授权。两层共享 `internal/toolselection` 的集合操作。变更工具时同时核对版本、模型可见范围、发现、加载、授权与实际副作用。
- 独立 Core 和 App 各自执行，共用 `FitContext` 和 `core/turn_decisions.go` 的判断。修改压缩、溢出恢复或工具回填时，用 `go test -count=1 -run '^TestTurnLoopParity$' -v ./app` 对照同一输入的模型请求和工具执行次数。App 保留预算、审批和恢复逻辑。
- `packages/ui` 不依赖 Tailwind，不引用应用配置、存储键或业务类型；组件样式不重置宿主原生标签。`src/` 仅通过 `@quail/ui` 公开入口导入组件。
- 未实现的工具不注册给模型。

### Go
- 发给模型的内置提示词、固定上下文标记、工具和参数说明必须使用英文。用户消息、宿主自定义指令和模板保留原文，回复和摘要可沿用用户的语言。
- `Store` 事务内仅读写状态，不执行模型调用、网络请求或外部命令。
- 本地 `DataDir` 支持同机多进程共享。会话正文追加到按 `Scope` 分组的 JSONL，SQLite WAL 保存索引、提供商配置和运行状态。先同步文件再提交索引，保护已有读快照并按运行归属恢复。详见 [本地会话](docs/02-architecture/local-sessions.md)。
- App 内置 SQL 存储使用 Ent ORM 生成的客户端、类型化查询与写入、事务和迁移。Ent 实体与事务仅限 App 内部使用。修改 `app/internal/store/ent/schema/` 后，需执行 `go generate ./app/internal/store/ent`，并同步更新 `docs/02-architecture/core-schema.md`。
- 默认单测须离线可运行（使用 Mock、`httptest`、`t.TempDir()`），并兼容 Windows 路径与文件锁。

### 前端
- UI 设计少用、慎用副标题。标题、控件名称或当前状态已能表达的信息，不再重复解释。
- UI 极简，减少重复无用的设计，所有设计以认知负荷理论为参考思想进行。
- 界面文案只保留用户做决定或完成操作所需的最少文字。优先用清晰的标签和按钮名称，必要时就近补一句短提示。保留关键的操作目标、风险、不可逆后果和错误处理指引。
- 遵守 TypeScript 严格检查（`strict`、`noUnusedLocals`、`noUnusedParameters`、`verbatimModuleSyntax`）。`packages/ui/src/index.ts` 保留 `.js` 相对导出后缀并导出对应 `Props` 类型。
- `@quail/ui` 的 CSS 变量统一使用 `--q-` 前缀，布局、键盘与无障碍要求遵循 `docs/07-ui/ui-design.md`。
- 桌面端构建为 IIFE，需保持 `index.html` 与 `settings.html` 在 `file://` 下可直接加载。

### 文档与验证
- 发布由 [QuailEgg](README.md#验证和发布) 管理。提交涉及 `.quailegg.toml` 中 `changes.scope` 的改动时，将对应的 `.changes/` 记录与代码一起提交。用 `qegg check` 和 `qegg plan` 核对共享版本，不提交构建产物。
- **发布范围（临时）** 仅发布 Windows x64 NSIS 安装包，随附 SHA-256 校验和。
- 文档与界面文案使用简体中文，代码标识符使用英文；变更公开接口或表结构时同步更新 `docs/`。
- Go 变更运行 `go test ./...`；前端变更运行 `npm run build`，涉及组件或页面交互时运行 `npm run test:ui`。汇报结果时区分已验证项与未覆盖范围。
