# Core 与 App · 从使用场景确定模块边界

[架构总览](architecture.md) · [Core Go API](core-api.md) · [App 托管运行](app-runtime.md) · [App 产品设计](app-api.md) · [Prompt](core-prompt.md) · [工具](core-tools.md) · [数据字典](core-schema.md) · [开发路线](development-roadmap.md)

**Core 负责理解和处理历史，App 负责拥有和管理历史。** 独立调用者可以自己承担 App 的职责。例如，已有 MySQL 用户表和聊天表的应用，从自己的表读取有序消息，调用 `core.RunTurn`，再把返回的增量追加到原表。全程不需要 App 实例或第二份会话记录。

| 使用场景 | 入口 | 谁保留状态 |
| --- | --- | --- |
| 只发模型请求 | [NewModel、Generate](core-models.md) | 调用方负责请求及协议续接 |
| 带历史运行一轮 | [core.RunTurn、Agent.RunTurn](core-api.md#basics) | 调用方提供原历史并追加两条新消息 |
| 压缩、筛选、分叉 | [core.History](core-api.md#types) | 调用方保存原文与压缩节点，选择分支位置 |
| 继续单 Agent 执行 | [core.BeginTurn、Agent.Resume](core-api.md) | 受信任的宿主保存检查点，核实没有回执的操作 |
| 创建并持久化会话 | [app.Open、Session.Chat](app-runtime.md#sessions) | App 管理版本、请求键与事务，可注入外部聊天记录 |
| 委派和审批 | [默认助手与指定委派](app-runtime.md#subagents)、[操作回执](core-effects.md) | App 管理运行、权限、租约和预算 |
| 登记项目与工作区 | [workbench.Open、Manager.OpenWorkspace](../../app/workbench/README.md) | Manager 保存目录和身份绑定，各工作区的 App 引擎分别管理会话 |
| 在桌面或浏览器中工作 | [第三批试用指南](phase-3-usage.md) | 同进程工作台宿主装配 App、Bot 和 Runner，React 展示已授权的状态 |
| PR 评审和发布 | [产品接口设计](app-api.md) | 产品服务规划，尚未接入工作台 |

<a id="1-进程与依赖"></a>
<a id="layers"></a>

## 1. 分层与依赖

当前有两种工作台入口。Windows 的 [qhdesktop](../../cmd/qhdesktop/main.go) 创建 Wails 3 主窗和可复用的设置窗。[qh-workbench](../../cmd/qh-workbench/main.go) 打开系统浏览器。两者分别在自己的进程内调用 `internal/workbench.Serve`，页面通过受保护的本机回环 HTTP 访问工作台。桌面关闭主窗会结束宿主进程，没有托盘或独立调度服务继续接管任务。

```text
自有聊天系统 → Core

qhdesktop    → internal/native → WebView2 中的 React 工作台
qh-workbench → 系统浏览器中的 React 工作台
两种页面 → 本机回环 HTTP → internal/workbench
                              ├─ internal/settings → App
                              ├─ app/bot、app/workbench → App → Core
                              │                            └─ Store
                              └─ 注入远端连接 → runner/ssh → Linux qh-runner
```

`app/workbench` 按工作区取得本机 Runner，宿主通过 `Config.Remote` 注入远端连接。桌面端可在窗口内启用 SSH，浏览器入口按启动参数 `-ssh` 开放。启用后读取登记和恢复列表都不拨号。用户确认目录权限后显式连接，`RemotePolicy` 将模型访问限制在获授权的工作区、连接代次和路由。连接失效立即停止旧订阅并阻止写入，重连后按[原操作回执](core-effects.md#remote-receipts)核对结果。具体权限和部署边界见[远端工作区](../05-workspace/remote.md#current)。

App 通过 Core 公开接口组装上下文、计算分叉与压缩、请求模型、续接工具并生成消息增量。事务内只更新执行帧、意图、回执和消息等状态，事务外调用模型和工具。历史压缩点用于选择上下文，执行检查点用于续跑，两者不可互换。

独立 Core 与 App 保留各自的执行循环。两端共用 `FitContext` 和[压缩触发、溢出恢复、工具回填判断](../../core/turn_decisions.go)。旧结果裁剪后已经达到目标时，窗口压力不会再触发摘要。App 另行处理硬预算、预留与结算、审批、停止、追加指令、委派和故障恢复。[四组行为对照](../03-runtime/context.md#独立执行与托管执行的对照)同时核对模型请求顺序和工具回执。

同机多个 App 引擎可按[本地会话协议](local-sessions.md)共享 App 数据目录。工作台 Manager 对自己的管理目录持有进程锁，工作区引擎各用独立子目录。`qhcode` 和 `quail-core serve` 的常驻协议仍属设计，历史文档将后一种部署简称“常驻 Core”。关闭客户端只取消订阅是常驻模式的目标。

<a id="packages"></a>

## 2. 包与决策归属

| 目录 | 状态与职责 |
| --- | --- |
| `core/` | 已实现模型协议、单 Agent、消息与工具类型、工具校验、历史运算和检查点续跑。无会话仓库和数据库依赖 |
| `core/prompt/`、`core/toolset/` | 独立提示词和通用工具候选集，不反向导入根包。Core 提供工具协议、通用参数校验及独立 Agent |
| `app/toolset/`、`app/registry*.go` | 组合通用组和业务组，管理任务、委派、记忆、成果的定义、版本、专用校验、授权与处理器。Git 由 App 另行绑定 |
| `internal/toolselection/` | 两套工具集共用的集合操作和序列化。解码时分别按 Core 或 App 的目录校验名称 |
| `app/` | 托管会话、任务、子 Agent、审批、事件、用量、记忆、授权和重启恢复，提供只读 Git 查询、变更集、撤销与重做 |
| `app/internal/store/` | 托管侧数据库驱动、迁移锁、运行归属锁和 Ent ORM。六张运行表已实现，33 张产品表仍为规划 |
| `app/workbench/` | 登记项目、仓库、节点和工作区，按需取得引擎与 Runner，提供会话索引、恢复与重连入口 |
| `app/bot/` | 管理全局 Bot 的工作区目标、派发与跟进，复用 App 的会话与授权机制 |
| `cmd/qhdesktop/`、`internal/native/` | Windows 桌面入口与 Wails 3 窗口，负责主窗、设置窗、目录选择、音频采集与退出决策 |
| `cmd/qh-workbench/`、`internal/workbench/` | 前者启动浏览器，后者为两种入口提供回环服务，校验身份、适配宿主能力、过滤返回字段并转发订阅 |
| `internal/settings/` | 管理宿主配置和模型目录，引用 App。变更设置时保持这一依赖方向 |
| `internal/desktop/` | 独立的审批和回退冲突页面适配，Wails 窗口实现位于 `internal/native/` |
| `runner/local/` | 在授权根内执行命令和作业，配置状态目录后提供检查点、工作树与非 Git 副本管理 |
| `runner/ssh/`、`cmd/qh-runner/` | [SSH 客户端与 Linux 用户级服务](../../runner/ssh/README.md)，支持桥接、身份核验、作业租约和操作回执。远端缺少能力时保持原目标并返回错误 |
| `src/`、`packages/ui/`、`apps/playground/` | React 工作台、独立组件库和组件展示页 |
| `qhcode`、`quail-core serve` | CLI / TUI、独立常驻服务与跨端接手仍在规划中 |

用 `go list -deps ./core` 检查 Core 依赖。App 默认使用内存，按需选择 SQLite 目录、已有 SQL 连接、自定义 Store 或独立 HistoryStore。见[存储与数据字典](core-schema.md#current-storage)。

**会话准入**　[App 工作台策略](app-api.md#工作台会话策略)通过 `SessionPolicy.EngineConfig()` 装配引擎。手动创建、Bot 首次派发、空闲修改与运行中换模共用 `SelectSession`。`Engine.ChangeSession` 核对归属、版本和活动运行。工作台经 `Manager.ChangeSession` 额外核对已绑定的引擎。宿主只转换字段、提供权限上限、快照和解析能力。凭据查询与模型解析在事务外完成，写入前锁定配置源和版本。Bot 与远端最多取得工作区读写权限。

**工具归属**　[两套工具集](core-toolsets.md#presets)按使用场景区分。Core 的通用定义与校验适用于独立 Agent。App 在筛选前保护业务和 Git 名称，按会话授权、角色、版本和模型能力决定可见范围。只读任务的业务写入由 App 在调用通用授权器前拒绝。见 [A 阶段验收](desktop-runtime-plan.md#a-evidence)。下节的统一协议和交付接口仍属设计目标。

[自动标题](app-runtime.md#会话自动标题)由 App 判断是否首次受理、保存本地标题并按需异步生成。宿主只传发送前版本、工作区、运行 ID、用户原文和可选配置回调。回调固定显式选择的工具模型路由，提供解析器并校验设置源与版本。App 不导入 `internal/settings`，不在存储事务内调用模型。

<a id="protocol"></a>

### Harness Protocol

同一操作可在进程内或经协议访问。领域对象与线上字段在边界映射，客户端不重建授权。下列示例区分产品入口、内部命令与模型可见工具。

| 使用场景 | 调用链与状态所有者 |
|---|---|
| 发送消息 | App Chat.Start 解析会话和控制版本，`session.send` 交给 App 运行库。Go 宿主调用 app.Session.Send。一个键只接纳一次 |
| 查看进展 | App Chat.View 组合 `run.status`、`task.tree` 与 `approval.pending`。Chat.Watch 订阅同一条流，事件携带 ID、序号、时间、关联对象与版本 |
| 处理审批 | App Approvals.Get 展示快照，`approval.resolve` 交给 App 运行库，按原 CallID 查结果 |
| 委派子任务 | [按需委派](app-runtime.md#delegation)的模型工具 `agent_spawn`、本轮指定的 DelegateTo 和宿主 Agents.Spawn 共用 `agent.spawn`。模型不填写宿主能确定的权限、身份或租约 |
| 交付代码 | App Delivery.Publish 核验目标版本和平台规则，受控动作由 App 验权与对账。数据库不以一次 HTTP 返回推断平台已完成 |

协议独立维护版本。连接时协商能力，客户端缺少功能时返回明确原因。消息平台通过 [QBP](../04-agents/bot-protocol.md) 接入 App Bot 服务，禁止通过渠道直连 Runner。

## 3. 调用契约

1. **先让主路径可用。** 每个模块先写调用方最短成功示例，给出输入来源、返回值与错误。常规调用使用默认设置，后台运行或需要可靠重发时才传额外选项。
2. **把输入和返回接起来。** 每个后续操作的 ID、版本和引用都来自上一步。最终答复按 RunID 读取，分叉按不可变 ForkPoint 恢复。多个不同含义的标识优先放入具名请求对象。
3. **区分请求和事实。** 已接纳、已批准、已派发、已确认完成是不同事件。停止须等执行端确认。状态未知先对账。发起和恢复示例见 [Runs](app-runtime.md#runs)。
4. **保持权限不变量。** App 将项目、工作区和版本解析为不透明 Scope。App 按可信策略求交，子任务只继承获准片段。撤权后旧游标、模板或缓存不能重新授予访问。
5. **区分模型与宿主接口。** 工具按任务选择，模型只填必要的业务参数。详细输入、失败原因、下一步与 Go 映射见[工具手册](core-tools.md)。后台宿主方法不直接暴露给模型。

### 从提示词到模型请求

```text
能力、权限与来源快照 → Prompt 生成带来源的指令块
                     → Context 合并消息、工具、记忆与历史，统一计算预算
                     → Model Gateway 转换协议，解析有序内容与调用
                     → Runtime 执行、回填、保存检查点，推进下一轮
```

指令可以离线预览。预览没有执行权限，也不会替代真实请求的上下文快照。历史、工具 Schema 和当前任务各自只进入一次。独立生成时调用方可以自行提供结构化 Request，或由 Agent 自动处理循环。

<a id="routing"></a>

## 4. 工具执行路由

| 操作 | 谁定义意图 | 谁负责落实 |
|---|---|---|
| 文件读写、命令、浏览器、文档执行 | App 绑定产品现场，Core 校验参数，App 验权并登记意图 | 本地或远端 Runner 复核实际目标，记录可查询回执 |
| 任务、子 Agent、记忆、工具检索 | App 运行库 | App 在同一实例内更新状态或触发后续调度 |
| Git、PR、工作树、Bot、Widget | App 提供具体业务动作与适配器 | App 验权、跟踪动作并解析结果与产品对象，客户端只渲染获准内容 |
| 共享标签页、用户设备交互 | App 标记共享范围 | 设备连接器核验共享状态，掉线时暂停依赖动作，禁止换机重做 |

[执行与重试](../03-runtime/tool-runtime.md) · [浏览器双模式](architecture.md#browser-modes) · [Widget](architecture.md#widgets)

<a id="storage"></a>

## 5. 事务、事件与保留

使用 [Ent](https://entgo.io/docs/getting-started/) 和默认 SQLite，持久化实现封装数据库方言。其他后端在完成迁移、权限、并发和检索验证后才列为支持项。详见 [App 运行表](core-schema.md#core-storage)、[规划产品表](core-schema.md#app-storage)与[迁移依赖](core-schema.md#migrations)。

- **写入归属**　同机各引擎以 SQLite WAL 串行提交写事务，按运行归属启动工作任务。JSONL 文件先同步再发布索引。各层只维护自己的实体。跨层同库操作由宿主协调事务。独立 Core 不建库，分库场景须另行设计补偿和恢复协议。
- **提交顺序**　先校验请求键和控制版本，在短事务内提交事件、投影、预算预留与待派发意图。事务外联系模型或执行端。根据操作 ID 去重写入回执并推进状态，提交后再通知订阅者。
- **补读与恢复**　慢订阅者不阻塞提交。持久事件按流序号补读，临时分片允许丢失。投影重放不能再调用模型和工具。
- **保留期限**　普通会话历史保留至用户主动删除，压缩只影响模型可见内容。临时会话不保存可反推正文的副本。审计、诊断和成果按来源与授权保存。凭据存系统安全存储，数据库仅保留引用。

## 6. 首批工程验收

| 测试场景 | 验收标准 |
|---|---|
| 纯 SDK 程序 | 单独导入 prompt、单次聊天和内存 Agent 不启动产品服务，不创建业务库。只启用 App 托管持久化不建规划产品表 |
| 请求重发与恢复 | 同键同参返回原 Run，异参拒绝。分别在提交、派发和回执后终止进程，按[恢复矩阵](../03-runtime/runtime.md#recovery)核对真实执行次数 |
| 工具与模型 | 两个工具逆序完成仍按声明顺序回填。工具被撤权后无法通过缓存继续调用。未知写入结果只对账 |
| 主子 Agent | 同一角色的两个实例隔离上下文。可按版本定位模板、工具、结果、证据和未验证项，超额不排队 |
| 双端 | 常驻模式下从 `qhdesktop` 发起任务，关窗后用 `qhcode` 接手，重新打开桌面可补读。对同一审批版本同时提交只生效一次 |
| 业务现场 | 两个可写候选各自使用独立工作树。采纳后重新验证，评审结论不能代替发布授权 |

<a id="go-runtime"></a>

## 7. Go 库、取消和契约验证

主模块包含 Core、App、Runner 和工作台宿主。[Windows 隔离桌面验收](../../tests/native-live/README.md)使用独立 Go 模块，根目录的 `go test ./...` 不会执行它。无窗口自检、真实窗口与 Linux 实机分别记录。Wails 类型留在 `internal/native/`。

通过 `context.Context` 取消本地等待，已接纳任务用显式 Cancel 停止。Windows 当前核验主窗关闭、进程树退出和重新启动后的恢复。常驻协议和跨端续订仍按设计验收。

维护新接口时，先展示一条可独立理解的使用路径，再补签名、数据结构、可恢复错误和验证步骤。新增持久化字段同步更新数据字典。文档中的示例可做类型检查，行为验收仍需真实实现和对应测试。

<a id="prompt-api"></a>
<a id="prompt-templates"></a>
<a id="prompt-sections"></a>
<a id="prompt-agents"></a>
<a id="prompt-inspect"></a>
<a id="prompt-contract"></a>
<a id="prompt-tests"></a>

**原 Prompt 章节**　[快速开始](core-prompt.md#prompt-api) · [模板](core-prompt.md#prompt-templates) · [片段](core-prompt.md#prompt-sections) · [子 Agent](core-prompt.md#prompt-agents) · [检查报告](core-prompt.md#prompt-inspect) · [接口签名](core-prompt.md#prompt-contract) · [测试](core-prompt.md#prompt-tests)
