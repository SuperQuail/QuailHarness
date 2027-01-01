# App Go API · CLI 与 Desktop 共用的产品操作

[分层与边界](core-design.md) · [Core API](core-api.md) · [App 数据表](core-schema.md#app-storage) · [产品流程](../01-product/product.md)

## 已实现的会话与任务接口

`github.com/superquail/quailharness/app` 已实现托管会话和任务。App 创建或加载会话，选择历史与压缩节点，调用 [Core](core-api.md) 计算上下文和模型回复，再持久化消息、执行帧与回执。Wails 绑定、CLI 和 TUI 将通过 App 调用这套业务能力。Ent 客户端与事务仅限 App 内部。

模型连接支持[内置提供商与 Magpie](app-providers.md)，由 App 装配预设、凭据、目录和模型绑定。

从 [App 接入示例](../../app/README.md) 打开引擎。使用 `e.Session(ctx, id)` 挂接会话、`s.Chat(ctx, text, app.Key(key))` 发送、`s.Messages(ctx, app.Page{})` 读取消息。列取、删除、分叉、压缩和恢复见[托管运行 API](app-runtime.md#sessions)。[外部包测试](../../app/persistent_host_test.go)验证了关停、重开和请求去重。

### 工作台会话策略

直接调用 App 时，用 `workbench.SessionPolicy{Ceiling: ceiling, Workspace: w, Snapshot: snapshot}` 的 `EngineConfig()` 生成 `app.Config`，填入 `Root` 和 `DataDir` 后调用 `app.Open`。也可把这份配置传给 `workbench.Open`，由管理器为每个引擎绑定登记的工作区。两种方式都能直接调用 `e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID})`、`s.Send` 和 `e.StartBotSession`，无需窗口或 HTTP 服务。见[直连 App 测试](../../app/workbench/session_policy_test.go)。

宿主通过 `Snapshot` 返回独立的 `workbench.SessionSettings`，包含 `Version`、启用的聊天模型、角色、默认选择和权限。`Resolve` 按这份快照构造模型，通过 `Credentials` 按提供商、协议和端点取凭据。凭据和回调不写入会话。可变配置源须提供 `LockVersion`，写入前比对版本并保持到提交完成。模型解析与凭据访问在加锁和 App 存储事务之前完成。并发保存导致版本冲突时放弃写入。不可变配置可省略锁，此时仅比对版本。

手动创建、Bot 首次派发和空闲修改共用 [App 会话策略](../../app/workbench/session_policy.go)。模型绑定固定提供商、协议、端点、预设、请求名、路由和工具能力。同一目录 ID 换了目标后，旧绑定失效，须重新选择。从零会话和无工具模型不提供工具或委派。只读会话不授予写入、命令和作业权限。主角色受宿主上限约束，子角色再与主会话、自身上限和模型能力取交集。显式传入工具只能收窄范围。Bot 和远端最多为工作区读写，均不能修改会话选项。Bot 回执重放不重新选择配置。

### 桌面会话操作

使用策略的引擎以 `e.ChangeSession(ctx, app.SessionChange{WorkspaceID: w.ID, SessionID: s.ID, Version: s.Version, ModelID: id})` 修改普通本地会话，`id` 是目录 ID。`manager.ChangeSession(ctx, e, change)` 额外核对引擎归属。空闲时可改 `ReferenceMode` 和 `Mode`，切换到自动审批或完全权限须由受信宿主取得用户确认并传 `Confirmed: true`。用户在工作台的当前会话菜单中主动选中该模式即视为确认。自动审批在创建、空闲修改、运行中换模时都复核有效审批模型。策略引擎拒绝通过 `SetOptions`、`SetRunModel` 或 `Models().Switch` 跳过检查。

`SessionConfig.ReasoningEffort` 与 `SessionInfo.ReasoningEffort` 分别用于设置和读取会话档位。`SessionChange.ReasoningEffort` 为 `nil` 时尽量保留原档位，指向空字符串时重置。运行中切换到不支持原档位的模型须显式重设档位。运行中冻结角色、权限和工具范围，复核目标模型的工具、图像、推理和协议续接能力。自定义模型可实现 `SupportsReasoningEffort(string) bool` 和 `SupportsTools() bool`。审批、标题和压缩请求独立。

工作台用 `sessionOptions` 写入当前选择。活动任务须同时传 `runID` 和会话版本 `version`，限定为当前普通本地会话的主任务，只可更改 `modelID` 和 `reasoningEffort`。成功后返回同一事务的 `sessionVersion`、`runID` 和 `runVersion`，客户端核对回执后再开放发送。运行中的请求可完成。停止确认后，换模使用空闲会话配置，下一条消息创建新运行。工具结果和已受理的操作保留。校验失败时保留原设置并向用户显示原因。

`WatchRun` 以 `model.reasoning.preview` 推送公开摘要预览，成功后用 `model.reasoning` 保存同一轮的完整摘要。两者的 `Data` 均为 `{"text":"累计内容"}`，按 `TurnID` 替换。只有持久事件参与历史回放。会话正文与后续请求不携带摘要。

| 调用 | 实际行为 |
|---|---|
| `e.ChangeSession(ctx, change)` | 策略引擎返回 `app.SessionChangeReceipt`。`Session` 给出更新后的会话，传入 `RunID` 时 `Run` 包含同一次写入的运行和会话版本 |
| `s.SetOptions(ctx, cfg, app.Expect(version))` | 未配置 `SessionPolicy` 时修改空闲会话的模型、思考等级、参考范围、权限和工具，核对宿主上限、版本和归属，保持原会话历史 |
| `s.SetRunModel(ctx, app.RunModelOptions{RunID: id, ModelID: pin, ReasoningEffort: effort, Tools: tools}, app.Expect(version))` | 未配置 `SessionPolicy` 时原子更新主任务、运行与会话，返回 `app.RunModelReceipt`。`Tools` 表示目标模型的能力，不能扩大当前任务权限。校验已绑定的工具、图像与协议续接要求 |
| `s.DisplayTimeline(ctx)` | 按顺序返回展示消息、按消息下标索引的 `TimelinePosition`、`Failed` 与 `Unknown` 运行的结果、只读标志和错误。结果未知的运行仅显示待核实提示，不能视为执行失败或重试授权。工作台按 `runID` 和 `seq` 将用户发言与活动交错展示，首句位置为 0，后续发言使用 `run.append` 的事件序号，工具状态更新保留首次位置。可选的 `requestKey` 仅用于匹配本地发送回执。`TimelinePosition.ModelResponded` 表示本轮主任务已收到有效模型回复，工作台用它隐藏同一会话之前的模型服务失败提示，运行结果仍可查询。展示记录不重复加入模型上下文 |
| `s.DisplayTimelinePage(ctx, before, limit)` | 返回 `app.TimelinePage`。首次传空 `before` 取最近一页，向前传 `Previous`，为空表示到头。默认 100 条，最多 200 条。`Messages` 按时间正序，`Positions` 用页内下标，`Failures` 随该运行的末条返回。`HasLaterReply` 表示更晚页已有有效主任务回复，`HistoryOnly` 约束续聊。游标失效返回 `core.ErrConflict`，须重新取最新页 |
| `e.LatestRunForSession(ctx, sessionID)` | 只查询指定会话，按占用、活跃状态、开始时间及 ID 选择最新运行。已存在但从未运行的会话返回零值，缺失返回 `core.ErrNotFound` |
| `s.RunSnapshot(ctx)` | 返回 `app.RunSnapshot`，一次读事务取得会话 `Session`、嵌入的 `Run` 以及根任务的 `ContextUsage` 和 `TodoPlan`。不读取消息正文或重放事件。空会话的运行是零值。仅供展示的历史返回 `app.ErrHistoryOnly`。工作台打开会话时直接使用 `DisplayTimelinePage` 的 `Snapshot`，与本地最新消息页共用读事务，旧页和只读历史的 `Snapshot` 为空 |
| `e.RunUpdatesOnly(ctx, runID, after, through)` | 检查 `(after, through]` 是否完整且只含 `context.usage` 和 `todo.updated`。只有结果为真且控制状态未变时，宿主才跳过全局运行通知。SQLite 只统计给定运行和序号范围的事件，不解码载荷 |
| `s.AgentDetail(ctx, runID, taskID)` | 返回 `app.AgentDetail`。在一次读事务内核验会话、运行、任务、直接父任务的子实例登记和实例归属。只读取选定委派的目标、验收条件、模型、上下文计量和可用的最终报告，不消费父任务的回执 |
| `s.DisplayHistory(ctx)` | 返回可展示的消息、只读标志和错误。正常会话按运行顺序保留已受理但未取得终答的失败输入。`s.Messages` 仍只读取已提交的正式消息 |
| `s.DisplayConversation(ctx)` | 在消息与只读标志之间额外返回按运行 ID 索引的 `map[string]app.RunResult`。仅含失败运行的编号、状态与原因，宿主须将原因转换为安全的用户提示，不能直接显示原始错误 |
| `s.SessionActivity(ctx, runIDs)` | 返回当前会话的 `[]app.Activity`，含任务状态、主任务公开摘要、工具回执和后台作业状态及退出码。按传入的运行顺序、每次调用首次出现的顺序排列，忽略重复、缺失及其他会话的运行。本地按批核对运行归属，只读匹配的运行和相关事件，不读取 JSONL 正文。被替换的主任务摘要不再展示，已执行的工具回执仍保留 |
| `s.SendPartsWithUploads(ctx, userText, parts, images, opts...)` | `userText` 为拼接附件前的用户原文，可为空，必须与各文本部分合并后的开头一致。只用这段原文构建停止后的续聊上下文。每个 `app.ImageUpload` 按 `Index` 对应一个图片部分，图片存储与任务创建在同一事务完成。重复请求按文件名、位置和内容摘要比对 |
| `s.AppendPartsWithUploads(ctx, runID, userText, parts, images, opts...)` | 向手动会话的当前主任务追加消息，原文约束与新建运行相同。使用 `app.Expect(运行版本)` 和可选的 `app.Key`。每个图片部分须提供对应的上传内容。图片、追加事件、时间线和回执在同一事务中写入 |
| `s.UploadedImageNames(ctx, workspaceID, refs)` | 宿主从当前可见的用户消息收集图片引用，批量取得本工作区、本手动会话的 `session.image` 文件名。仅读元数据，跳过失效或无权访问的引用 |
| `s.ReadMessageImage(ctx, workspaceID, messageID, partIndex)` | 从 `DisplayTimeline` 核对当前可见的用户消息（含运行中和追加的消息）和从零开始的 `Parts` 下标，校验图片归属、版本、大小和摘要后返回单个 `app.ImageUpload`。已受理的失败输入也可读取。仅供查看的会话和 Bot 派发会话不可用 |
| `s.Rename(ctx, title, app.Expect(s.Version))` | 手动设置会话名称，返回 `app.Receipt`。去除首尾空白后须为非空单行 UTF-8 文本，最多 512 字节，禁止控制字符和双向文本控制符。核对作用域与控制版本，成功后版本加一。只读历史保留原有执行限制 |
| `s.AutoTitle(ctx, app.TitleRequest{…})` | 手动发送成功后传入 `WorkspaceID`、`RunID`、发送前的 `BeforeVersion` 和用户原文 `Text`。App 首次受理时写本地标题。可选的 `Config` 提供固定的工具模型路由及版本校验，异步结果只写回同一会话、同一版本且未改名的标题，不推进控制版本。见[自动标题示例](app-runtime.md#会话自动标题) |
| `app.SessionPolicy.Reviewer()` | 返回 `app.ReviewerSelection`，通过 `FollowSession` 跟随当前会话，或用 `ModelID` 指定审批模型。零值表示不可用 |
| `app.Config.ApprovalModelID` | 未接入会话策略时可用的全局审批模型回调。设置后优先于存储的全局绑定，返回空串表示未配置。会话覆盖始终优先 |

活动接口优先保留列表末尾的工具详情。每次请求的参数与结果合计最多 2 MiB，单条工具记录超过 256 KiB 时只保留状态等信息。省略详情时 `Activity.Truncated` 为真。单独查询旧运行可以重新分配详情预算。子任务的工具参数和结果、读图工具的图片数据及进程句柄不返回。

### 工作台启动和增量同步

本地受信页面用带令牌的 `POST /api/workbench` 发送 JSON，`op` 选择操作。目录、设置、首页 Bot 和当前会话各自加载。工作台不再请求全量 `state`。`bootstrap`、`watchState`、原生窗口操作和启动标记无需等待 Bot 或工作区引擎。目录可见不代表允许执行，操作前须核实项目、工作区、会话、权限及当前运行的绑定关系。

| `op` | 请求及结果 |
|---|---|
| `bootstrap` | 返回 `projects`、`workspaces`、`revision`、模型标签及可用能力。先读取版本再取目录，不附带会话、正文或 Bot 派发项。未连接的 SSH 工作区标记 `unavailable` |
| `sshEnable`、`sshHosts` | 桌面端在宿主允许时以 `decision` 确认启用或禁用。启用后可列出显式别名，枚举不连接目标 |
| `sshLogin`、`sshLogout` | 直接登录传 `decision=confirm` 和 `login.{host,port,username}`。重连传 `workspaceID` 和空 `login`，宿主从登记记录读取目标。未知主机返回 `host`、`algorithm`、`fingerprint`，用户核对后在 `login` 中附上指纹。成功返回 `host`、`sshLoginID`、`expiresIn`（秒）。临时连接只在内存保留 5 分钟，取消时传 `sshLoginID` 调用 `sshLogout` |
| `open`、`reconnect`、`disconnect` | 远端打开传 `host` 和 `root`，重连按 `workspaceID` 取目标。直接登录需同时传匹配的 `sshLoginID`，成功后即失效。两种方式都须确认目录权限。`sshEpoch` 标识本次连接。断开立即停止新派发，`sshStop` 区分停止请求和确认退出 |
| `sshAccess`、`sshAuthorize` | 读取或整体替换允许的模型路由。请求 `version` 取自 `sshEpoch`，与 `configVersion`、`grantRevision` 同源提交，零值也须传回。冲突时返回 409，重读后由用户重新选择 |
| `sshOperations`、`sshReconcile` | 查看当前目标的操作和退出回执。待核对时按当前连接代次查询原操作，不重新派发。见[连接状态和恢复](../05-workspace/remote.md#current) |
| `workspaceSessions` | 必传 `workspaceID`，可传 `projectID` 校验归属。列表按 `limit`、`before` 获取，返回 `sessions` 和可选 `next`。传 `sessionID` 精确查询时不能传 `before`。普通会话限本工作区作用域，项目作用域的派发会话还须核对 Bot 可见绑定 |
| `renameSession` | 传 `workspaceID`、`sessionID`、`name` 和会话的 `sessionVersion` 作为 `version`。成功返回 `id`、`title`、`sessionVersion` 并发布 `session.updated`。版本冲突时保留输入，重新读取列表 |
| `deletePreview` / `deleteConfirm` | 以 `workspaceID`、`sessionID` 组成的 `targets` 请求预览。确认时提交原 `token`、所选子集及对应的 `decision`。宿主令牌有效期为 10 分钟。结果包含 `deleted` 和 `skipped` 数量、实际删除的 `removed` 目标和带 `reason` 的 `skippedItems`。过期或目标变化后须重新预览并核对 |
| `searchSessions` | 传 `text`，按项目名、工作区名、地址、会话标题和可见派发标题匹配。沿工作区索引分页，不扫描正文。单库或绑定查询失败时 `partial=true`，只可展示已核实结果 |
| `botSnapshot` | `botMessages`、`items`、可选 `botRun` 和 `next`。按轮次从最新向前取，页内正序。重连时用原 Bot 请求键作 `runID`，`completed` 单独核实该轮是否已提交回复，不能由当前页缺少该轮推断失败 |
| `messages` | 传 `workspaceID`、`sessionID`。首次不传 `before`，默认 100 条，返回 `latest=true`、会话摘要、消息、相关活动及当前运行状态。将 `previous` 原样传入下一次 `before` 取更早记录。`latest=false` 的旧页只合并历史，不覆盖当前审批、运行版本或订阅游标。按 `lineID` 去重，同文多次输入分别保留。可选 `requestKey` 匹配本地发送回执。`loadFailed=true` 时保留失败状态，游标过期返回 HTTP 409，重新取最新页 |
| `watch` | 必传 `workspaceID`、`sessionID`、`runID` 和整数 `after`。从已处理的游标接续 `WatchRun`，返回 `application/x-ndjson`。不接受指定 `taskID` 扩大可见范围。缺参或 `after=null` 返回 HTTP 400，归属不符返回 403，负游标、超前或失效的游标返回 409 |
| `watchState` | 传 `after`，接收 `application/x-ndjson`。每条含 `kind`、`revision` 和适用的 `projectID`、`workspaceID`、`sessionID`，不含正文或凭据 |

`sshLogin` 或使用 OpenSSH 别名的 `open`、`reconnect` 返回 HTTP 428 时，界面弹出该目标的密码框。用户提交后，在原请求的 `login` 中附加 `password`，仅尝试一次。取消、认证失败或结果未知时均不自动重试。密码和临时登录编号不得写入项目、会话、日志或模型请求。

`workspaceSessions`、`searchSessions`、`botSnapshot` 默认每页 50 项，后续请求把 `next` 原样传给同一查询的 `before`。四个分页操作均限制 `limit` 最大为 200，零值使用默认值。列表摘要的 `verified` 语义见[工作区冷读与恢复](local-sessions.md#工作区冷读与恢复)。

`watchState` 首次以 `bootstrap.revision` 订阅。服务端保留最近 256 个变更，先回放 `after` 之后的记录，再以相同高水位发 `ready`。版本过旧、超前或慢读被覆盖时发送当前版本的 `reset`，随后继续推送。客户端重新拉取相关快照，按已处理的版本重连，发现版本跳跃也重新校准。这个版本独立于 `WatchRun` 的运行游标。

变更类型有 `project.updated`、`workspace.updated`、`session.created`、`session.updated`、`session.deleted`、`run.changed`、`approval.changed`、`bot.changed`、`settings.changed`。前端合并短时间内的通知，按变化范围更新目录、展开的列表、当前会话、活动任务、Bot 或设置。页面可见时每 30 秒校准，重新聚焦或恢复可见时也校准。宿主只跟踪已激活的相关运行，不为订阅遍历并打开全部引擎。

对于远端 `watch` 和 `watchAgent`，宿主取得 Engine 后先调用 `bindSSHWatch`，再由 `h.watchRun` 校验运行归属、Bot 可见范围、任务和游标。连接失效时取消订阅，发送事件前复核代次与 Engine。前端用 `sshEpoch` 隔离同名目标的旧视图。`workspace.updated` 与运行通知同批时先核实目录，再对可用的目标更新会话。出站授权与会话内原有工具授权分别检查，均不能由旧页、旧流或已保存的清单推断。

### 运行快照与续订

只有通过归属核验且可正常加载的 `messages` 最新页提供运行快照。顶层 `runID`、根 `taskID`、`cursor`、`version`、`contextUsage`、`todoPlan` 和 `sessionVersion` 取自同一读事务。SQLite 沿用消息窗口和会话内运行索引，按根任务 ID 读取两条可选记录。空会话的运行和任务 ID 为空，游标和版本为零。没有对应记录时读数或清单为 `null`。旧页只合并正文与相关活动。只读历史、失权和加载失败会清除旧订阅及实时数据。

运行头或根任务记录无法核实时，`DisplayTimelinePage` 保留已校验的消息和正文原有的 `HistoryOnly`，不返回 `Snapshot`。宿主对缺少快照的最新页返回 `historyOnly=true`，不提供运行控制、游标、附件引用或组件数据。单独调用 `s.RunSnapshot(ctx)` 会返回错误。正文校验失败仍按加载失败处理。外接历史由提供方在存储事务外读取，工作台只对本地消息页保证与运行快照共用读事务。

`watch` 每条事件顶层固定为 `kind`、`seq`、`persistent`、`runID`、`taskID`、`turnID`、`version`、`data`。顶层 `version` 是运行控制版本，持久事件保留写入时的值。两个组件分别维护自己的 `data.version`。事件的 `data` 直接使用下表的对象，与对应快照字段相同。

| 事件 | 快照字段 | 数据 |
|---|---|---|
| `context.usage` | `contextUsage` | `version`、`requestID`、`turnID`、`modelID`、`usedTokens`、`window`、`reserve`、`soft`、`hard`、`source`、`compacting`。来源为 `estimate`、`calibrated`、`upper_bound` 或 `measured`。只描述单次请求，独立于账本和校准锚点 |
| `todo.updated` | `todoPlan` | `version` 和有序的 `items`。每项包含 `id`、`text` 和 `status`，状态为 `pending`、`in_progress` 或 `completed`。空数组表示已清空 |

App 内部的 `saveContextUsage` 和 `saveTodoPlan` 由生产者在原写事务中调用，连同 `emit` 保存组件、事件和游标。重复或倒退的组件版本返回 `core.ErrConflict`，事务须回滚。清单固定绑定根任务，读数按任务隔离。删除会话时一并清理。

普通模型派发事务会在 `model.started` 前发出 `context.usage`，输入为拟合后的估算、校准值或上界。`requestID` 与账本的 `request/<turnID>` 一致，`modelID` 是实际绑定的模型标识，工作台目录使用的本地 ID 可能不同。收到有效回执后，在结算事务的 `model.completed` 前用同一请求的实测输入更新读数。缺失、非法、已被替换或已取消的回执不会变成实测值。

每次重试都生成新的 `turnID`。用它查询 `Context().Snapshot`，并按 `requestID` 在 `UsageRecords` 中关联本次结算。`model.retrying` 仍属于失败的那一轮。只有运行、任务、模型、`requestID` 和 `turnID` 均匹配且尚未实测的普通请求才接纳回执。失败尝试仍可产生费用，迟到或重复回执不会推进读数版本。没有有效输入回执时，弹层可保留派发读数，成功提交会话时不得把它当作锚点。用户停止普通运行后，保留的输入将改变下一轮上下文，原有实测锚点随之失效。单独停止手动压缩不会新增输入，已提交的锚点仍有效。

`contextUsage=null` 表示该任务还没有读数记录。压缩、换模或等待新请求时，记录可仅描述窗口或忙碌状态，此时 `requestID` 和 `turnID` 为空，`usedTokens=0` 不代表实测用量。只有非空请求对应的 `soft`、`hard` 才描述该请求的实际门槛。摘要分片不替换普通请求，子任务的读数仅通过授权后的 `agentDetail` 读取。终态保留任务末次记录供查询，圆环改用会话摘要的 `tokens`。详见[运行时输入占用](../03-runtime/context.md#运行时输入占用)。

主任务通过 [`todo_list` 和 `todo_write`](core-tools.md#todo) 维护本轮清单，客户端只读。

普通工作区按会话冻结的工具范围向有工具能力的主 Agent 提供 `app/toolset.Todo`，只读模式也可维护清单。从零模式、无工具模型、Bot 派发、子任务和仅供回放的历史无此权限。远端须通过工作区归属和当前模型路由检查。已有会话重开时不会补授新工具。[空闲修改](../../app/session_options.go)在事务内按名称与版本，分别对照原会话和主任务已获的清单工具。原有工具集不会因保存思考档位或在可用工具的模型间切换而自动补入清单。无工具会话显式切换到允许工具的参考模式或模型时，按新选择和宿主上限重新计算。运行中换模仍保留原授权范围。

`todo_list({})` 在首次写入前返回 `{"version":0,"items":[]}`，此时快照的 `todoPlan` 仍为 `null`。写入要求 `expected_version` 等于当前清单版本。每次成功写入版本加一，只追加一条 `todo.updated`，运行控制版本不变。同一轮的原工具调用 ID 重放同一回执。版本过期时返回 `Failed`，`Failure.Code` 为 `conflict`，`Data` 携带 `error` 和当前 `version`。先重读再决定如何合并。

断线重连和重开沿用最后提交的清单。运行结束后只展示，不自动勾完。新运行和分叉均从空清单开始。单删和批删随任务清理记录、持久事件、调用回执与去重键。清单不占委派槽，不创建 Task、文件检查点或验收证据。

订阅时遵循以下规则。

1. 打开会话后用最新页的 `cursor` 作为 `after`。若发送后已先从 0 订阅，核对工作区、会话和运行，再按运行版本、游标和各组件版本保留较新的结果。换运行时重新起算。
2. 持久事件按 `seq` 去重，连续消费。主任务按 `run.TaskID` 判定。主会话的 `watch` 跳过子任务的临时预览，子任务持久事件保留序号和归属，`data` 为 `null`。主任务只传两种组件、公开正文和思考摘要、工具准备状态、重试次数等约定字段。其他载荷为空，不透传工具参数、调用回执或内部记录。
3. 临时预览按 `turnID` 替换，不推进游标。断线后从最后连续处理的 `seq` 续读。流已经开始后遇到错误会收到中断提示，重连时若返回 409 则重取最新页。失权、删除或切换目标时结束旧订阅。
4. 两种组件事件只更新本地展示。宿主定期校准时只在整个区间均为这两类事件且其余运行字段未变时跳过通知。正文、审批、终态和无法核实的区间保留全局通知，`watchState.revision` 与 `watch.seq` 分开使用。
5. 当 `run.changed` 与运行流同时到达，工作台复用列表摘要检查控制状态。当前会话落在首页之外时，用 `workspaceSessions` 按 ID 查询。只有游标前进且订阅仍在跟进时，无需重读 `messages`。如果最新页已先覆盖重试事件的序号，仍须按旧 `turnID` 撤回预览。

### 启动追踪

启动前设置 `QH_STARTUP_TRACE=1`，默认关闭。标准错误中只解析以 `QH_STARTUP_TRACE ` 开头的 JSON 行，字段为 `event`、`elapsed_ms`、`counters`。不要转存原始标准错误、令牌、路径或请求正文。每个事件仅记录首次，Windows 以进程创建时间为起点。`process_start` 固定为 0，`native_ready`、`catalog_ready`、`http_ready`、`window_created`、`window_shown`、`recovery_done`、`shutdown` 分别记录各阶段。创建窗口对象后还要等待主窗显示事件，实际可见性由[隔离桌面测试](../../tests/native-live/README.md)独立核验。

宿主只在开关启用时向入口注入 `data-qh-startup-trace="1"`。本地工作台主页面通过鉴权的 `startupMark` 上报固定名称 `first_paint`、`composer_ready`、`sidebar_ready`、`settings_ready`、`bot_ready`、`interactive`。时间是宿主收到标记的时间。`first_paint` 使用挂载后的双帧回调估计，`composer_ready` 要求输入区可见可编辑，`interactive` 还要求依赖就绪、无等待或模态阻挡。异步标记到达顺序可不同。实际草稿写入、发送按钮启用另测。

`engine_open`、`runner_new`、`db_open`、`db_readonly_open`、`migration`、`git_validate`、`git_status`、`git_command`、`request` 计进入次数，相应 `_us` 累计已结束操作的微秒数，重叠耗时不能相加当作启动时长。`request_bytes`、`response_bytes` 统计工作台接口读写字节，长连接未结束时部分计数仍在更新。`git_status_join` 记录并发复用，`recovery_errors` 记录恢复失败次数。计数仅覆盖当前进程中已埋点的操作。

### 工作台子 Agent

`SessionActivity` 中实际委派的任务带有 `Activity.Agent`，包含父任务 ID、子任务版本、开始时间、模型调用次数和进度。普通手工进度项没有这个字段。按同一运行和任务 ID 关联工具状态。收到停止请求且尚未结束时显示 `CancelRequested`。`Cancelled` 表示执行已停止。只有用户主动停止且 `AgentActivity.CanContinue` 为真的子任务才接受续聊。

工作台通过 `POST /api/workbench` 传入 `workspaceID`、`sessionID`、`runID` 和 `taskID`。宿主核对会话归属、运行和父任务的直接子实例列表，拒绝根任务和手工进度项。

| 操作 | 行为 |
|---|---|
| `agentDetail` | 返回委派原文、验收条件、模型、该任务的 `contextUsage`、公开 `messages` 和运行游标 `cursor`。已结束的实例还返回报告。传入 `after` 可续读，`reset` 为真时用返回的消息替换旧记录。每次读取都验证任务、实例和直属父任务的绑定，不消费父任务的报告 |
| `watchAgent` | 另传整数 `after`，从该子任务详情的 `cursor` 开始订阅，返回 `application/x-ndjson`。每次连接都核对委派绑定。只有选中实例的 `model.reasoning.preview` 带有公开的 `text` 和可选的 `reasoningKind`。持久通知的 `data` 为 `null`，正文和报告通过 `agentDetail` 续读 |
| `agentControl` | 传请求键 `key`、子任务版本 `version` 和 `action`。支持 `send`（附 `text`）和 `stop`。向获准续聊的已停止子任务发送时还须提交 `sessionVersion`。相同请求键按原回执重放。状态冲突返回 409，保留未发送的正文。停止可先返回 `CancelRequested`，通过 `messages` 刷新终态 |

`s.AgentDetail(ctx, runID, taskID)` 读取完整对话，`s.AgentDetailAfter(ctx, runID, taskID, after)` 只补指定游标之后的记录。`AgentLine` 使用 `ID`、`Seq` 和 `Sender` 标记消息，`user` 为用户直接发送，`parent` 为父任务补充，`child` 为子任务回传，`summary` 和 `text` 为公开摘要与中间回复。活动列表中的 `agent.lastSeq` 用来触发续读。`agent.messages` 仅展示父子交换和公开的结束信息，`result` 表示结论，`failure` 表示公开错误提示。用户直接补充的正文仅进入目标子对话。

宿主用 `AgentDetail.InstanceID` 校验订阅事件，实例 ID 不发给浏览器。思考与中间回复带有 `AgentLine.TurnID`，对应界面的 `turnID`。打开活动子任务后，`watchAgent` 按轮替换累计预览，持久的 `model.reasoning`、`model.step_text` 和 `model.superseded` 通知触发详情续读。重试、失效或完成时撤下对应轮的预览。收到持久的 `agent.interrupt` 通知后清除该实例的实时预览，忽略迟到的预览，保留已保存的公开摘要。`agent.finished` 通知补读报告。

子任务流只含所选任务的部分事件，序号可能跳跃。重连用该流已消费的持久序号，不能推进主会话或详情的游标。订阅返回 409 时重新读取一次完整详情，再次冲突时提示手动重试。失权后清除详情和预览，保留未发送的草稿。切换或关闭详情即取消旧订阅。

只读历史和 Bot 尚未交给用户的会话仅供查看。主运行的 `runControl` 只支持追加（`append`）和停止（`cancel`）。停止主运行会通知所有活动后代，单独停止子 Agent 仅影响该分支，父任务仍可收到取消结果。已经产生的改动会保留。确认主运行已停止后，用 `send` 在原会话开始新运行。新运行可引用原用户文字、已接收的追加和有限的已核验进展摘要，旧提案、审批、命令和附件不会自动重放。

### 工作台文件引用

工作台通过 `POST /api/workbench` 发送 `{"op":"inspect","action":"fileSearch","workspaceID":"w1","text":"cmpsr"}`。`text` 为空时优先列出浅层常用文件。非空时按文件名和相对路径做不区分大小写的子序列匹配，优先返回文件名命中项。`items` 是最多 30 条相对路径，`truncated` 表示结果或扫描范围受限。查询只访问已登记的工作区，在 SSH 工作区由已连接的 Runner 处理。`file-search` 使用 `files` 读取能力，远端不可用时不拨号，也不转到本机。

本机 Runner 和远端服务通过 `core.IndexLocalFiles` 在已绑定的根目录下收集名称，沿用 `glob` 的目录跳过、保留路径、符号链接及 25000 项扫描上限。每个 Runner 短时复用索引，搜索不读取文件内容。`SearchFiles` 仅供宿主使用，模型的工具清单不变。

普通工作区会话的 `send` 和 `runControl` 的 `append` 操作可携带 `fileReferences`，也可同时传 `attachments`。例如，`{"text":"查看 @src/main.ts","fileReferences":[{"start":3,"path":"src/main.ts"}]}` 中的 `start` 是 `@` 在原文中的 UTF-16 偏移，从 0 开始。路径使用 `/` 分隔，含空格或双引号时显示为 `@` 加 JSON 字符串。每条消息最多 64 处，按位置递增且互不重叠。

宿主校验相对路径和原文位置，将选中的标签保存在用户消息的文本分段上。`messages` 按原位置返回 `fileReferences`。手写、粘贴的普通路径和模型回复不会自动生成引用。引用不传文件正文，不授予读取权限，不固定文件版本。模型看到用户原文，实际读取仍走现有工作区工具。

### 工作台图片发送与预览

普通工作区会话可在空闲时通过 `send` 发送附件，运行中通过 `runControl` 的 `append` 操作追加附件。追加时传入 `workspaceID`、`runID`、运行版本 `version` 和请求键 `key`。两种请求均使用 `attachments` 数组，每项包含文件名 `name`、类型 `mime` 和标准 Base64 编码的 `data`。有附件时 `text` 可为空。图片要求模型支持视觉输入。每次最多 12 个附件，解码后合计不超过 4 MiB。

工作台沿用带令牌的 `POST /api/workbench`。`messages` 在可用的用户消息上附加可选字段 `images`，例如 `[{"messageID":"m1","partIndex":2,"name":"粘贴图片.png"}]`。下标指向原始消息部分，包含文字和附件标签占用的位置。历史响应保留原文字和附件名，不携带图片字节、源路径或存储引用。

缩略图进入可视区域时，客户端按张请求 `{"op":"messageImage","workspaceID":"w1","sessionID":"s1","messageID":"m1","partIndex":2}`。宿主只从会话存储读取已上传的图片，复核文件名、格式和尺寸，返回 `{ "name": "粘贴图片.png", "mime": "image/png", "data": "…" }`。`data` 为标准 Base64，不带数据网址前缀。点击缩略图可预览，选择「添加到草稿」将图片追加到当前会话的附件中，仍需用户手动发送。图片读取失败时可单独重试，文字照常显示。

### 自动审批模型与评审审计（已实现）

自动审批优先使用本会话的 `app.SessionInfo.ApprovalModelID`。未覆盖时，工作台通过 `SessionPolicy.Reviewer()` 提供当前选择。目录中的 `approvalModel` 为空时跟随会话的 `ModelID`，手动指定时绑定该模型的有效路由。即使对话与审批使用同一模型，审批仍通过独立的无工具请求执行。手动指定的模型不可用时不会自动改用其他模型。

未配置会话策略时，宿主可通过 `app.Config.ApprovalModelID` 提供全局值，返回空串表示未配置。未设置回调时，App 读取 `Scope == ""` 且用途为 `app.PurposeApproval` 的绑定。需要 AI 评审但模型缺失或评审失败时，工具返回 `AUTO_REVIEW_FAILED`，不转人工。实际生效的审批模型 ID 改变时，尚未消费的评审结果失效。

会话覆盖与存储中的全局绑定分别记录修订号。通过以下 API 切换审批模型后再切回，原许可仍然失效。重复写入相同值不增加审批模型修订号。会话覆盖或宿主回调生效时，修改存储中的全局绑定不影响当前评审。宿主回调仅提供模型 ID，App 只能比较各次检查时读到的值。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.Models().Bind(ctx, app.Binding{Scope: "", Purpose: app.PurposeApproval, ModelID: "m1"})` | `Receipt` | 保存全局默认审批模型，已有会话覆盖或宿主回调时，以覆盖或回调为准 |
| `s.SetApprovalModel(ctx, pin, app.Expect(3))` | `Receipt` | 校验模型后覆盖当前会话。策略引擎只允许空闲普通本地会话，`pin` 取 `policy.Catalog(snapshot).Pins[id]`，提交前复核设置版本。空串可清除覆盖，分叉继承当前设置 |
| `e.ApprovalReviews(ctx, "r1", app.Page{Limit: 20})` | `app.PageOf[app.ApprovalReview]` | 按运行分页读取审批评审记录，不触发模型 |

`app.ApprovalReview` 用 `ID` 标识一次评审，`CallID` 关联原调用，内嵌 `app.ApprovalBinding`。各字段的用途如下。

| 用途 | 字段 |
|---|---|
| 授权范围 | `RunID`、`TaskID`、`Scope`、`Mode`、`Root`、`Workspace`、`TaskDigest` |
| 用户指令与策略 | `InstructionVersion`、`InstructionDigest`、`PolicyID`、`PolicyRevision`、`PolicyVersion` |
| 审批模型 | `ModelID`、`SessionReviewerRevision`、`GlobalReviewerRevision` |
| 提议的操作 | `Tool`、`ToolDigest`、`ArgsDigest`、`TargetDigest` |
| 评审时的状态与输入，仅供审计 | `TaskVersion`、`SessionVersion`、`PromptDigest`、`EvidenceDigest` |
| 决定与失败原因 | `Decision`、`Risk`、`Reason`、`FailureReason`、`StaleReason` |
| 尝试、时刻与用量 | `Attempts`、`StartedAt`、`CompletedAt`、`ConsumedAt`、`Usage` |

评审记录不保存原始提示词、参数或工具输出。`FailureReason == "stale"` 时读取 `StaleReason` 区分指令、策略、工具、目标或审批模型等变化。仅有后台通知、进度更新或工具历史变化时，原授权仍然有效。详见[审批评审](../03-runtime/approval-review.md)和[App 托管运行 API](app-runtime.md#approvals)。

桌面端在「设置 → 通用 → 工具模型」选择标题生成模型。未选择时按首条消息在本地截取标题。此选择与工具调用能力、摘要模型和审批模型相互独立。

### 本地并行委派

现有 `*app.Engine` 配合 `local.Config.Worktrees` 和宿主授权策略，支持为可写子任务自动创建独立的 Git 工作树。通过 `e.Agents().List` 和 `e.Agents().Result` 获取工作区及基线。见[接入示例](../../app/README.md#多-agent-并行写入)与[隔离和回收边界](../05-workspace/worktrees.md#local-worktrees)。`local.Config.Copies` 提供对应的非 Git 副本模式（要求 `StateDir`，与 `Worktrees` 互斥），`r.ListWorktrees`、`r.SetWorktreeKept`、`r.SetWorktreeArchived`、`r.RemoveWorktree`、`r.RecoverWorktrees` 提供工作树的列出、保留、归档、移除与恢复。

### 文件检查点、撤销与重做（已实现接口）

`local.Config.StateDir` 非空时启用文件检查点，留空则行为不变。`*app.Engine` 提供以下入口，均为「会话、运行、任务、变更集、工作区的交集过滤 + 逐路径工具授权」：

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.ChangeSets(ctx, app.RollbackRequest{SessionID: "s1", TaskID: "t1"})` | `[]local.ChangeSet` | 只读。列出该任务可撤销的变更集，`Uncertain` 标记未核对文件工具回执的观测 |
| `e.CaptureCheckpoint(ctx, req)` | `local.Snapshot` | 只读。捕获一次工作区快照，不写入 |
| `e.Rollback(ctx, req, decide, model)` | `app.RollbackResult` | 按交集应用撤销。`decide` 返回 false 即取消；有冲突时由 `model` 合并 |
| `e.Redo(ctx, app.RollbackRequest{SessionID: "s1", RollbackID: "r1"}, decide, model)` | `app.RollbackResult` | 重做上一次回退 |
| `e.SaveFileCheckpoint(ctx, req, "重构前")` | `app.FileCheckpoint` | 保存整个工作区的命名快照，需要写权限 |
| `e.FileCheckpoints(ctx, req)` | `[]app.FileCheckpoint` | 列出本会话在该工作区的手动与恢复前快照，新的在前 |
| `e.PreviewFileRestore(ctx, req, id)` | `local.ChangePlan` | 只读预演整目录恢复，逐路径授权，有冲突即失败 |
| `e.RestoreFileCheckpoint(ctx, req, id, plan.Current)` | `app.FileCheckpoint` | 回传预演的 `Current` 才恢复；先留 `before_restore` 备份，不进入回退记录链 |

`app.RollbackRequest` 字段为 `SessionID`、`RunID`、`TaskID`、`ChangeSetID`、`Workspace`、`RollbackID`；`app.RollbackResult` 给出 `ID`、`State`、`Before`、`After`、`ChangeSetIDs` 与 `Conflicts`。只读会话拒绝写操作；模型缺失、冲突涉及权限或文件类型、内容非文本、超限或输出不合格时整次回退失败且不改文件。桌面宿主用 `desktop.RollbackWithConflicts(ctx, e, req, model, assets, open)` 展示「AI 合并并回退 / 取消」两个动作。规则、存储、模型协议与边界统一见[文件检查点、回退与重做](../05-workspace/checkpoints.md)。

### 只读 Git 查询

`app.Config{GitTools: true}` 在工具目录中加入只读的 `git_status` 与 `git_diff`。Runner 需实现 `GitRoot(ctx, core.WorkspaceRef) (string, error)`、`GitStatus`、`GitDiff`、`GitLog`、`GitBranches`，并配置授权策略。初始化时调用 `GitRoot` 核对实际签出根与绑定身份，零值引用指向主工作区。本机和 SSH 适配器均提供该入口。工作台在用户点击工作区的「Git 状态」时读取完整状态。`inspect` 的 `diff` 和 `staged` 操作可传 `path` 限定文件路径，省略时查询整个工作区。

本机 `GitStatus` 只合并同一绑定下并发进行的读取，每位调用方独立复核身份并获得自己的结果切片。最后一个等待者取消后中止底层查询。并发读取跨越 Runner 管理的写入时返回 `core.ErrConflict`，应重新查询。不会把已结束查询当作状态缓存。Git 命令固定参数向量、清洗环境变量、禁用钩子与网络传输、关闭标准输入，不提交也不改索引。细节见[文件检查点、回退与重做](../05-workspace/checkpoints.md)。

### 第三批已实现接口

下面这些接口现在可用。对应的命令行入口、开关与已知边界见[第三批试用指南](phase-3-usage.md)。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `e.WatchRun(ctx, runID, after, emit)` | 依次回调 `app.Event` | 先补读 `after` 之后的持久事件再跟随。`after` 越界返回 `core.ErrCursorExpired`。正文增量与工具准备态是瞬态事件，复用已消费游标、按 `TurnID` 替换，不进历史；订阅断开不取消运行 |
| `e.PreviewDelete(ctx, ids)` | `app.DeletePreview{Token, Items}` | 固定清单与一次性令牌，预览不修改会话或停止任务。令牌保存在 App 存储中，跨进程可用，24 小时后作废。`Running` 表示会话仍有任务在执行，决定手动删除是否弹窗。`Eligible`、`CanStop`、`CanDiscard` 分别表示普通删除、需要收尾、可清理的遗留记录。`Scope` 供受信宿主核对可见性。`Reason` 提供状态原因，`unverified` 表示无法确认身份或运行状态 |
| `e.ConfirmDelete(ctx, token, ids)` | `app.DeleteResult{Deleted, Skipped}` | 用户点击删除后由受信界面调用。只删除预览中 `Eligible` 的项。`ids` 必须是预览子集，提交时复核作用域、版本、创建标记与占用，变化项跳过。相同选择与确认方式重复提交返回原结果 |
| `e.ConfirmDeleteStopping(ctx, token, ids, discard)` | `app.DeleteResult{Deleted, Skipped}` | 对所选 `CanStop` 项复核任务身份，确认停止后再删除。仍有执行中的工作时须由用户确认停止。允许同批删除空闲项。新启动的任务不受旧确认影响。选择中有 `CanDiscard` 项时传入 `discard=true` |
| `e.ConfirmDeleteIncludingUnconfirmed(ctx, token, ids)` | `app.DeleteResult{Deleted, Skipped}` | 用户明确选择删除的范围内，额外允许清理 `CanDiscard` 项。复核本机运行和作业记录、进程归属与预览时的状态，不停止作业或撤销操作。不能把普通确认回执重放为额外授权 |
| `e.StartBotSession(ctx, app.BotSession{...})` | `app.Run` | 一个派发项绑定一个新会话的首个运行。按 `bot.send.<item_id>` 去重，同 ID 异参冲突；`Scope` 为项目级，写入模式为工作区读写时要求没有其它未结束的写入子任务 |
| `bot.Open(ctx, bot.Config{...})` | `*bot.Service` | 全局 Bot。`Targets` 是白名单，`Target.Mode` 为零值即只读，`Target.Actions` 为 `nil` 时允许所有动作，空切片拒绝所有动作。`Service.Send` 兼容自然语言、`@工作区 任务` 与按派发编号的文字控制（`给 02 追加 …`、`停止 02`、`接手 02`、`02 的进度`），`Service.Interact` 以请求键开始或重新订阅首页对话，`ActiveTurn` 读取进行中的轮次，`EditTurn` 按版本追加或停止。`Service.Control` 按派发项 ID 与控制版本执行 `append/cancel/takeover/handback`，`List`/`History` 只读，`PreviewDelete` 把删除意图转成候选范围 |
| `Service.VisibleItems(ctx)` / `Service.Snapshot(ctx, page, runID)` | `[]bot.Item` / `bot.Snapshot` | 依据目标白名单隐藏无权访问的绑定。快照一次读取 `Turns`、`Items`、`Active` 和重联回执 `Completed`。`Next` 传给 `page.After` 取更早轮次。可选 `bot.Config.ReadRun` 只读核实运行，无法核实时为 `Unverified`，不激活工作区 |
| `bot.Config.OnChange` | `func(workspaceID, sessionID string)` | 可选。线程写入提交后在数据库事务外通知，只传工作区和会话标识。全局变更可为空。调用方据此更新 Bot 和对应的会话快照 |
| `workbench.Open(ctx, workbench.Config{DataDir, Engine, Remote})` | `*workbench.Manager` | 项目与工作区登记。`OpenWorkspace` 校验真实路径、目录身份与仓库身份，拒绝父子目录重叠。工作区按需创建 Runner、打开引擎，状态落在 `<DataDir>/workspaces/<id>`。`Remote` 回调返回 `core.Runner` 加 `Root/Identity/RepositoryID/Close/Reconnect` 的执行适配器 |
| `Manager.SessionPage(ctx, id, page)` / `Manager.SessionSummary(ctx, id, sessionID)` | `app.PageOf[workbench.SessionSummary]` / `workbench.SessionSummary` | 按工作区读取分页索引或指定会话，复用已打开的引擎或用独立只读快照。详见[本地会话](local-sessions.md#工作区冷读与恢复) |
| `Manager.RecoverLocal(ctx, notify)` | `error` | 由宿主在后台调用。仅扫描本地候选。`notify` 为可选 `func(id string, err error)`，用于逐工作区报告尝试结果和探测错误 |
| `workbench.Config.LocalPreferences` / `Manager.LocalPreferences()` | `local.Preferences` | 提供和获取本机命令环境与自动快照策略，配置回调只读取内存。工具目录发现会排除本机工作区，详见[本地工作台](../../app/workbench/README.md) |
| `Engine.FileReadGrants(ctx, sessionID)` / `Engine.RevokeFileRead(ctx, sessionID, id)` | `[]FileReadGrant, error` / `error` | 查看及撤销当前会话的区外单文件读取授权。工作台操作为 `fileReadGrants`、`revokeFileRead`，撤销需 `decision="confirm"` |
| `ssh.Dial(ctx, ssh.Config{Host, Root, NodeID, Identity})` | `*ssh.Client` | 调度机侧适配器，调用系统 `ssh` 走固定的 `$HOME/.local/bin/qh-runner bridge`。实现 `core.Runner`、`core.WorkspaceCommandRunner` 以及 Git 查询、检查点捕获/变更/回退、`Reconcile` 与 `WaitJob`。`Reconnect` 要求节点身份、根、仓库身份与启动代次不变，否则冲突。`ssh.Serve(ctx, roots...)` 与 `ssh.Bridge` 仅 Linux |
| 远端绑定的 Engine 检查点、Git 与回退 | 同[文件检查点](#文件检查点撤销与重做已实现接口)接口 | 改为按宿主提供的固定 Runner 校验根与身份，不在宿主解析远端路径 |

## 以下为产品层设计契约

从下一节开始，`app.App`、`Chat`、项目、Git、交付、Bot 和跨进程连接等均为规划。设计示例不代表当前 `app.Open` 返回的 `*app.Engine` 已提供这些方法；第三批新加的独立包 `app/bot`、`app/workbench` 见上一节。

## 不打开项目，直接对话

已有连接 `a` 时，直接创建对话并提交任务。此处只需导入 `context` 和 `github.com/superquail/quailharness/app`。返回的 RunResult 是稳定值对象，客户端不能通过它操作引擎。

```go
func ask(ctx context.Context, a *app.App, text string) (app.RunResult, error) {
    chat := a.Chat()
    s, err := chat.Create(ctx, app.ConversationInput{Title: "新对话"})
    if err != nil {
        return app.RunResult{}, err
    }
    run, err := chat.Start(ctx, app.SendInput{SessionID: s.ID, Text: text})
    if err != nil {
        return app.RunResult{}, err
    }
    return chat.Wait(ctx, run.ID)
}
```

## 从打开项目到读取结果

```go
package main

import (
    "context"
    "fmt"
    "log"

    "github.com/superquail/quailharness/app"
)

func main() {
    if err := investigate(context.Background()); err != nil {
        log.Fatal(err)
    }
}

func investigate(ctx context.Context) error {
    a, err := app.OpenClient(ctx, app.ClientOptions{DataDir: "./quail-app"})
    if err != nil {
        return err
    }
    defer a.Close()
    p, err := a.Projects().Create(ctx, "登录服务")
    if err != nil {
        return err
    }
    w, err := a.Workspaces().Open(ctx, app.WorkspaceInput{
        ProjectID: p.ID, NodeID: "local", Root: "./repo",
    })
    if err != nil {
        return err
    }
    run, err := a.Coding().Investigate(ctx, app.Investigation{
        WorkspaceID: w.ID, Task: "只读分析登录超时的原因",
    })
    if err != nil {
        return err
    }
    answer, err := a.Chat().Wait(ctx, run.ID)
    if err != nil {
        return err
    }
    fmt.Println(answer.State, answer.Text, answer.WaitReason)
    return nil
}
```

假设首次打开空数据目录，已有获准读取的本地样例目录和离线 Mock。后续进入已有项目使用 Projects.List 与 Workspaces.List。没有项目的对话直接 `a.Chat().Create(ctx, app.ConversationInput{Title: "新对话"})`。常驻模式下将 Open 换为 `app.Connect(ctx, app.Target{Endpoint: "local"})` 即可复用同一套业务调用。

### 客户端与可信宿主如何分工

| 位置 | 实际工作 |
|---|---|
| CLI、Desktop | 接收文字和选区，显示进度、差异和审批，管理终端尺寸与窗口生命周期 |
| App 客户端 | 生成并在首次传输前保存每次用户动作的唯一键、参数与版本，解析用户选择，连接、退订和恢复视图 |
| App 可信服务 | 校验工作区、平台身份与业务规则，固定基线并映射到托管运行的 Scope。负责产品表和适配器，不信任远端提交的路径或授权 |
| App 运行库 | 管理会话、预算、租约、审批、事件、通用成果与对账。Runner 在执行点复核目标 |
| Core | 处理显式传入的消息、模型协议、工具和执行快照 |

App 引用 Core 的稳定值类型。CLI 和 Desktop 可传递这些值，但不持有可直接操作 Engine 的接口。常驻模式下，传输层将值转换成版本化 DTO，宿主返回值不携带数据库连接、进程句柄或 SDK 客户端。

### 速查约定

表中每一行是一条独立 Go 调用。成功值为 T 时接收 `v, err`，标为 error 时只接收错误。各节按需导入 `github.com/superquail/quailharness/core` 和 `io`。a 来自上述示例，stream 由 Chat.Watch 获得，point 来自已提交消息的 ForkPoint。示例 ID、键和版本仅指某一次测试。真实调用从上一步获得它们。

[打开与退出](#start) · [项目与仓库](#projects) · [工作区与执行环境](#workspaces) · [Git 与工作树](#git) · [会话与任务工作台](#chat) · [审批工作流](#approvals) · [开发与并行方案](#coding) · [变更、评审与验证](#review) · [跨仓目标与交付](#delivery) · [全局 Bot 与渠道](#bot) · [自动化与触发](#automation) · [收件箱与通知](#inbox) · [配置、模型与用量报表](#settings) · [终端、作业与组件](#devices)

<a id="start"></a>

## 打开与退出

有常驻宿主就连接，否则选择嵌入。两种方式提供同一套 App 方法，双端只负责收集输入、展示结果和设备操作。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `app.OpenClient(ctx, options)` | `*App` | 在当前进程托管 App 和 Core，按[本地存储协议](local-sessions.md)共享会话索引 |
| `app.Connect(ctx, app.Target{Endpoint: "local"})` | `*App` | 连接既有可信宿主，协商版本和身份 |
| `a.Close()` | `error` | 常驻客户端只退订，嵌入模式需先收尾任务 |

<a id="projects"></a>

## 项目与仓库

项目决定可用目录、仓库、默认绑定和交付策略。创建项目不自动扫描其他路径，不启动模型。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Projects().Create(ctx, "支付服务")` | `Project` | 生成独立项目 ID |
| `a.Projects().List(ctx, app.Page{Limit: 20})` | `app.PageOf[Project]` | 只列出有权访问的项目 |
| `a.Projects().AddRepo(ctx, app.RepositoryInput{ProjectID: "p1", Root: "./repo"})` | `Repository` | 解析真实仓库根与基线 |

<a id="workspaces"></a>

## 工作区与执行环境

应用层持有项目与节点的对应关系。打开时签发限定到工作区及版本的 Scope。工作区选择本身不授予写权限。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Workspaces().Open(ctx, app.WorkspaceInput{ProjectID: "p1", NodeID: "local", Root: "./repo"})` | `Workspace` | 支持非 Git 目录，节点和路径由宿主复核 |
| `a.Workspaces().List(ctx, "p1", app.Page{})` | `app.PageOf[Workspace]` | 列出节点、路径和版本 |
| `a.Workspaces().Prepare(ctx, "w1", "plan1")` | `app.Receipt` | 仅执行审查过的环境准备方案 |
| `a.Workspaces().Snapshot(ctx, "w1")` | `Snapshot` | 记录实际基线和已有未提交修改 |

<a id="git"></a>

## Git 与工作树

需要写入的并行方案各用独立工作树。操作前复核目录、基线与租约。删除、提交和推送分别授权。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Git().Status(ctx, "w1")` | `GitStatus` | 区分用户修改、任务修改和未知归属 |
| `a.Git().CreateWorktree(ctx, app.WorktreeInput{RepositoryID: "repo1", Base: "HEAD", Branch: "fix-timeout"})` | `Workspace` | 解析并冻结基线后返回新工作区 |
| `a.Git().Release(ctx, "w2", app.Expect(3))` | `app.Receipt` | 释放写租约，保留分支和未采纳成果 |

<a id="chat"></a>

## 会话与任务工作台

按选中的工作区创建会话。Start 在第一次传输前由 App 客户端保存会话、请求键与版本。View 仅读取指定运行的快照。新工作区不会改变已启动的运行。

| 需要继续什么 | 应选择的操作 |
|---|---|
| 还不知道提交是否成功 | 用保存的键调用 Recover，不创建新会话 |
| 已知 Run，想取状态和历史 | 用 View 读取快照，再用 Watch 订阅增量 |
| 希望拿到本次答复 | 用 Wait 等到完成或需要人处理，已有结果时直接 Result |
| 停止后续聊 | 确认原运行已停止后，在同一会话发送新消息，创建新的 Run。读取视图不会隐式启动任务 |

**关窗后从 CLI 接手。** 已知 runID 时先取一次状态快照，再读取增量。下例展示一个持久事件的处理。若提交响应丢失，用 Chat.Recover 根据保存的请求键找回 runID。缺少有效收据时，只有确认未接纳或可按原键去重才允许重发原输入。

```go
func watchRun(ctx context.Context, a *app.App, runID string) error {
    v, err := a.Chat().View(ctx, runID)
    if err != nil {
        return err
    }
    fmt.Println(v.Run.State, v.Pending)
    stream, err := a.Chat().Watch(ctx, runID, v.Run.Cursor)
    if err != nil {
        return err
    }
    defer stream.Close()
    for {
        ev, err := stream.Next(ctx)
        if err == io.EOF {
            return nil
        }
        if err != nil {
            return err
        }
        fmt.Println(ev.Kind)
        if ev.Persistent {
            return stream.Ack(ctx, ev.Seq)
        }
    }
}
```

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Chat().Create(ctx, app.ConversationInput{WorkspaceID: "w1", Title: "超时排查"})` | `Conversation` | 返回会话摘要。留空工作区允许普通对话 |
| `a.Chat().Start(ctx, app.SendInput{SessionID: "s1", Text: "分析超时"}, app.Key("send7"))` | `app.Run` | 返回运行 ID，丢响应后按原键恢复 |
| `a.Chat().Recover(ctx, "send7")` | `app.Run` | 按主体和请求键查收据，未知时先对账 |
| `a.Chat().View(ctx, "r1")` | `View` | 取状态、游标和等待用户处理的事项 |
| `a.Chat().Watch(ctx, "r1", 12)` | `EventStream` | 续订同一流，按序去重 |
| `stream.Next(ctx)` | `app.Event` | 读取下一事件，持久事件处理完成后确认 |
| `stream.Ack(ctx, 13)` | `error` | 保存此设备已消费位置 |
| `stream.Close()` | `error` | 退订，保留运行 |
| `a.Chat().Wait(ctx, "r1")` | `app.RunResult` | 等终态或可处理的等待点，遇到审批返回 ApprovalID |
| `a.Chat().Result(ctx, "r1")` | `app.RunResult` | 按运行取正式结果或等待原因 |
| `a.Chat().Append(ctx, "r1", "补充测试", app.Expect(2))` | `app.Receipt` | 在当前运行追加指令，记录接收和生效时间 |
| `a.Chat().Cancel(ctx, "r1", "停止排查", app.Expect(2))` | `app.Receipt` | 提交明确停止请求，再查看执行端确认 |
| `a.Chat().Fork(ctx, point)` | `Conversation` | 继承选中位置的历史和压缩状态，重新绑定允许的现场 |

<a id="approvals"></a>

## 审批工作流

App 在参数、权限和宿主策略检查通过后，按[内置规则](../../app/approval_policy.go)决定是否调用审批模型。以下操作可免 AI 评审，仍须通过资源归属、可见性及派发前的权限检查。

- 内置 `agent_wait`、`agent_list`、`task_list`、`job_list`、`todo_list` 和 `todo_write`。`agent_wait` 只能等待当前任务的直接子实例。
- `tool_search` 仅查询本地定义且没有接入 MCP 目录时。选择工具或发现远程工具仍需评审。
- 使用内置文件工具或本地 Runner 的 `read_file`、`read_image`、`list_dir`、`grep` 和 `glob`。仅普通工作区路径适用。执行时逐项检查目录、文件及链接，过滤受保护的路径。显式请求敏感路径不享受免审。

读取已保存输出的 `job_output`、`result_read`、自定义工具、写入、命令与委派仍需评审。宿主明确要求人工批准时先以 `ApprovalID` 等待用户决定。用户选择 `AllowOnce` 后，仍需 AI 评审的调用才进入模型判断。

| AI 决定 | App 行为 |
|---|---|
| `allow` | 执行前复核绑定，只允许该 `CallID` 执行一次 |
| `ask` | 创建新的 `Approval`，调用返回 `Pending` 和 `ApprovalID`。`ReviewID` 关联评审，`Arguments` 保存原参数，`Risk` 展示风险和理由 |
| `deny` | 调用返回 `Denied` 和 `AUTO_REVIEW_DENIED`，不创建人工审批 |

对 AI 的 `ask`，使用 `e.Approvals().Resolve` 提交 `core.AllowOnce` 后复核绑定并消费许可，无需再调审批模型。`core.Deny` 终止本次调用。硬策略拒绝和评审故障都不执行、不转人工。审批不代表接受代码变更或允许发布。

```go
func decide(ctx context.Context, a *app.App, id string,
    choose func(app.Approval) core.Choice) (core.ToolResult, error) {
    item, err := a.Approvals().Get(ctx, id)
    if err != nil {
        return core.ToolResult{}, err
    }
    input := app.Resolution{ApprovalID: item.ID, Choice: choose(item)}
    receipt, err := a.Approvals().Resolve(ctx, input, app.Expect(item.Version))
    if err != nil {
        return core.ToolResult{}, err
    }
    return a.Approvals().Result(ctx, receipt.CallID)
}
```

choose 由展示层收集明确决定。CLI 必须能看到与桌面相同的操作依据。超时或冲突先刷新，不能把旧批准自动套在新版本。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Approvals().Pending(ctx, "w1")` | `[]app.Approval` | 把工作区解析为有效作用域后查询 |
| `a.Approvals().Get(ctx, "ap1")` | `app.Approval` | 展示实际路径、Diff、命令、期限与版本 |
| `a.Approvals().Resolve(ctx, app.Resolution{ApprovalID: "ap1", Choice: core.Deny}, app.Expect(1))` | `app.Receipt` | 重复或过期决定不再次生效 |
| `a.Approvals().Result(ctx, "call1")` | `core.ToolResult` | 查看原调用是否执行或被阻断 |

<a id="coding"></a>

## 开发与并行方案

托管引擎、会话与子角色使用 [`app/toolset` 预设](core-toolsets.md#presets)组合任务目录。`app.BuiltinTool` 查询基础定义，`app.ValidateToolArgs` 按版本恢复私有约束。实际可用项以当前任务的 `Tools().List` 和 `Tools().Search` 为准。Investigate 从 ReadOnly 开始，按仓库现场补充 Git 只读查询。可写开发方案从 Coding 开始，App 仍须验证独立写入租约与审批。产品工具由可信服务注册，CLI 和 Desktop 无需自行拼装目录。

App 可信服务通过 [托管运行库的 Delegates](app-runtime.md#subagents) 追加专业角色。App 自动提供 default，并对合并后的所有角色应用项目策略。角色设置中，模型留空表示跟随直接父实例，提示词对应 Prompt，工具区分继承、指定集合、全部禁用。关闭委派时从会话工具集中排除 `agent_spawn`。清空自定义角色只会移除额外选项。普通会话允许主模型按需委派。产品流程要求固定检查时，服务使用 DelegateTo 指定任务。CLI 和 Desktop 展示同一运行的子任务进度、报告和审批，不自行启动子 Agent。

`Delegate.ReasoningEffort` 和 `Profile.ReasoningEffort` 独立于模型绑定。`nil` 继承直接父任务的实际等级，指向空字符串时采用模型默认值，指向非空字符串时按角色指定的档位匹配目标模型。使用 `ProfileID` 时在已发布的 `Profile` 上设置该字段。工作台的 `preferences.roles[].reasoningEffort` 依次对应省略字段、空字符串和具体档位。

Compare 需要管理独立候选。App 先解析 Profiles、基线和写入现场，再按候选调用托管运行库的派发与收集接口。并发写入先租到独立现场。默认只读咨询不需要新分支。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Coding().Investigate(ctx, app.Investigation{WorkspaceID: "w1", Task: "定位超时"})` | `app.Run` | 按只读策略创建任务 |
| `a.Coding().Compare(ctx, app.Comparison{WorkspaceID: "w1", Task: "修复超时", Profiles: []string{"dev-a","dev-b"}})` | `[]Proposal` | 同基线逐项接纳、拒绝或返回缺少的隔离条件 |

<a id="review"></a>

## 变更、评审与验证

评审绑定不可变候选。修改、采纳或组合补丁后新建版本，不能沿用旧检查结果。

**直接评审未提交的改动。** 无需创建 PR 或先生成提交。以下函数返回本次评审，完成后查 Findings。检查失败或仍在运行时，不得以空问题列表宣告通过。

```go
func localReview(ctx context.Context, a *app.App, workspaceID string) (app.Review, error) {
    rev, err := a.Review().Capture(ctx, workspaceID)
    if err != nil {
        return app.Review{}, err
    }
    return a.Review().Start(ctx, rev.ID)
}
```

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Review().Capture(ctx, "w1")` | `Revision` | 允许直接审查未提交改动 |
| `a.Review().Start(ctx, "rev1")` | `Review` | 记录评审范围与基线 |
| `a.Review().Findings(ctx, "review1")` | `[]Finding` | 查询问题位置、严重性和复现依据 |
| `a.Review().Decide(ctx, app.ReviewDecision{ReviewID: "review1", Choice: "request_changes", Reason: "缺少测试"})` | `app.Receipt` | 只对当前候选做评审决定 |
| `a.Review().Apply(ctx, app.Selection{RevisionID: "rev1", Hunks: []string{"hunk3"}}, app.Expect(2))` | `Revision` | 获准后应用选中变更，返回新版本，冲突时停止 |
| `a.Review().Checks(ctx, "rev2", []string{"unit"})` | `[]Evidence` | 核对修订号、退出码、测试数和日志 |

<a id="delivery"></a>

## 跨仓目标与交付

交付可止于本地。发布、合并、部署分别审批。下游失败不撤销已确认的外部事实。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Delivery().CreateGoal(ctx, app.GoalInput{Title: "修复超时", Projects: []string{"p1","p2"}})` | `Goal` | 建立跨项目依赖 |
| `a.Delivery().Plan(ctx, app.PlanInput{GoalID: "goal1", Revisions: []string{"rev1","rev2"}})` | `DeliveryPlan` | 只生成目标与待办，不执行 |
| `a.Delivery().Publish(ctx, "target1", app.Key("publish7"))` | `app.Receipt` | 只执行该目标已批准的动作 |
| `a.Delivery().Refresh(ctx, "action1")` | `app.Receipt` | 按原平台身份核对状态，禁止重复发送 |

<a id="bot"></a>

## 全局 Bot 与渠道

Bot 确认目标、来源权限和交接意图。派发只带明确选择的引用，收件渠道不会自动获得后续会话正文。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Bot().Dispatch(ctx, app.Dispatch{WorkspaceID: "w1", Task: "分析超时", Refs: []string{"art1"}})` | `app.Run` | 独立新会话及首个运行 |
| `a.Bot().Send(ctx, app.SendInput{SessionID: "s1", Text: "补充测试"}, app.Expect(2))` | `app.Receipt` | 向已授权的现有会话追加，受控制版本限制 |
| `a.Bot().Bindings(ctx, app.Page{})` | `app.PageOf[Channel]` | 列出当前主体授权的平台绑定 |

<a id="automation"></a>

## 自动化与触发

每次实际触发独立验权。按计划版本和触发时刻去重，修改计划不重放旧任务。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Automation().Schedule(ctx, app.Schedule{WorkspaceID: "w1", Zone: "UTC", Rule: "0 8 * * *", Task: "汇总变更"})` | `Schedule` | 登记计划，下次执行时间以返回值为准 |
| `a.Automation().List(ctx, app.Page{})` | `app.PageOf[Schedule]` | 查看计划与下次运行时间 |
| `a.Automation().Pause(ctx, "sch1", app.Expect(2))` | `app.Receipt` | 只暂停后续触发 |

<a id="inbox"></a>

## 收件箱与通知

按待决定、运行中和未读结果组织。打开或标记已读不会消费审批。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Inbox().List(ctx, app.Page{Limit: 30})` | `app.PageOf[Notice]` | 返回可跳转的任务或审批目标 |
| `a.Inbox().MarkRead(ctx, "notice1")` | `app.Receipt` | 只更新当前用户的已读状态 |

<a id="settings"></a>

## 配置、模型与用量报表

App 负责编辑配置和展示汇总。Core 处理模型协议，App 负责实际授权、计价和预算。窗口尺寸和快捷键由客户端本地保存。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Settings().Models(ctx, "w1")` | `[]core.ModelInfo` | 列出当前工作区允许选择的模型 |
| `a.Settings().SetModel(ctx, app.DefaultModel{WorkspaceID: "w1", ModelID: "m1"}, app.Expect(3))` | `app.Receipt` | 只更改后续默认选择 |
| `a.Settings().Usage(ctx, "p1")` | `core.Usage` | 按可见运行去重，保留未知费用计数 |

<a id="devices"></a>

## 终端、作业与组件

此处处理产品会话和设备投影。Runner 负责实际进程控制，设备连接器核验用户共享资源，客户端负责绘制。

| 具体调用 | 成功值 | 使用条件和结果 |
|---|---|---|
| `a.Devices().OpenTerminal(ctx, "w1")` | `Terminal` | 为获准工作区建立受管终端 |
| `a.Devices().Jobs(ctx, "w1")` | `[]Job` | 查看作业与已确认的退出状态 |
| `a.Devices().Widget(ctx, "widget1")` | `Widget` | 只读取声明式组件、版本和文字摘要 |

## 失败与恢复

| 情况 | App 的处理 | 客户端保留什么 |
|---|---|---|
| 工作区路径或版本变化 | 拒绝旧映射，重新核实实际现场 | 原目标、差异和待确认提示 |
| 收到旧版本审批 | 返回版本冲突，重新读取详情 | 用户尚未提交的新意见 |
| 部分方案超过并发上限 | 返回每项 Proposal 的状态与原因，不排队 | 已接纳的分支、未接纳的原因 |
| 发布已发出但无回执 | 按原操作查证，禁止重复发布 | 待核实状态和 ActionID |
| 组件或终端不可用 | 显示有权限的历史和文字摘要 | 区分历史输出与存活进程 |

**联合验收**　CLI 和 Desktop 对相同命令使用同一组测试。分别验证关窗接手、双端同时审批、带用户改动的本地评审、并行方案独占工作树、远端掉线后仅对账。对应[联合用例](../09-decisions/acceptance.md#four)。

<a id="types"></a>

## 公开接口与数据类型

下列签名按上面的调用顺序排列。服务访问器返回按职责划分的接口。声明省略实现和私有字段，按需导入 `context`、`time` 与 `core`。

```go
func (a *App) Projects() ProjectsService
func (a *App) Workspaces() WorkspacesService
func (a *App) Git() GitService
func (a *App) Chat() ChatService
func (a *App) Approvals() ApprovalsService
func (a *App) Coding() CodingService
func (a *App) Review() ReviewService
func (a *App) Delivery() DeliveryService
func (a *App) Bot() BotService
func (a *App) Automation() AutomationService
func (a *App) Inbox() InboxService
func (a *App) Settings() SettingsService
func (a *App) Devices() DevicesService

// 打开与退出
func Open(ctx context.Context, cfg Config) (*App, error)
func Connect(ctx context.Context, target Target) (*App, error)
func (a *App) Close() error

// 项目与仓库
type ProjectsService interface {
    Create(ctx context.Context, name string, opts ...app.Option) (Project, error)
    List(ctx context.Context, page app.Page) (app.PageOf[Project], error)
    AddRepo(ctx context.Context, input RepositoryInput, opts ...app.Option) (Repository, error)
}

// 工作区与执行环境
type WorkspacesService interface {
    Open(ctx context.Context, cfg WorkspaceInput, opts ...app.Option) (Workspace, error)
    List(ctx context.Context, projectID string, page app.Page) (app.PageOf[Workspace], error)
    Prepare(ctx context.Context, workspaceID string, planRef string, opts ...app.Option) (app.Receipt, error)
    Snapshot(ctx context.Context, workspaceID string, opts ...app.Option) (Snapshot, error)
}

// Git 与工作树
type GitService interface {
    Status(ctx context.Context, workspaceID string) (GitStatus, error)
    CreateWorktree(ctx context.Context, input WorktreeInput, opts ...app.Option) (Workspace, error)
    Release(ctx context.Context, workspaceID string, opts ...app.Option) (app.Receipt, error)
}

// 会话与任务工作台
type ChatService interface {
    Create(ctx context.Context, input ConversationInput, opts ...app.Option) (Conversation, error)
    Start(ctx context.Context, input SendInput, opts ...app.Option) (app.Run, error)
    Recover(ctx context.Context, key string) (app.Run, error)
    View(ctx context.Context, runID string) (View, error)
    Watch(ctx context.Context, runID string, after int64) (EventStream, error)
    Wait(ctx context.Context, runID string) (app.RunResult, error)
    Result(ctx context.Context, runID string) (app.RunResult, error)
    Append(ctx context.Context, runID string, text string, opts ...app.Option) (app.Receipt, error)
    Cancel(ctx context.Context, runID string, reason string, opts ...app.Option) (app.Receipt, error)
    Fork(ctx context.Context, point core.ForkPoint, opts ...app.Option) (Conversation, error)
}

// 审批工作流
type ApprovalsService interface {
    Pending(ctx context.Context, workspaceID string) ([]app.Approval, error)
    Get(ctx context.Context, id string) (app.Approval, error)
    Resolve(ctx context.Context, input app.Resolution, opts ...app.Option) (app.Receipt, error)
    Result(ctx context.Context, callID string) (core.ToolResult, error)
}

// 开发与并行方案
type CodingService interface {
    Investigate(ctx context.Context, input Investigation, opts ...app.Option) (app.Run, error)
    Compare(ctx context.Context, input Comparison, opts ...app.Option) ([]Proposal, error)
}

// 变更、评审与验证
type ReviewService interface {
    Capture(ctx context.Context, workspaceID string, opts ...app.Option) (Revision, error)
    Start(ctx context.Context, revisionID string, opts ...app.Option) (Review, error)
    Findings(ctx context.Context, reviewID string) ([]Finding, error)
    Decide(ctx context.Context, input ReviewDecision, opts ...app.Option) (app.Receipt, error)
    Apply(ctx context.Context, input Selection, opts ...app.Option) (Revision, error)
    Checks(ctx context.Context, revisionID string, checks []string) ([]Evidence, error)
}

// 跨仓目标与交付
type DeliveryService interface {
    CreateGoal(ctx context.Context, input GoalInput, opts ...app.Option) (Goal, error)
    Plan(ctx context.Context, input PlanInput, opts ...app.Option) (DeliveryPlan, error)
    Publish(ctx context.Context, targetID string, opts ...app.Option) (app.Receipt, error)
    Refresh(ctx context.Context, actionID string) (app.Receipt, error)
}

// 全局 Bot 与渠道
type BotService interface {
    Dispatch(ctx context.Context, input Dispatch, opts ...app.Option) (app.Run, error)
    Send(ctx context.Context, input SendInput, opts ...app.Option) (app.Receipt, error)
    Bindings(ctx context.Context, page app.Page) (app.PageOf[Channel], error)
}

// 自动化与触发
type AutomationService interface {
    Schedule(ctx context.Context, cfg Schedule, opts ...app.Option) (Schedule, error)
    List(ctx context.Context, page app.Page) (app.PageOf[Schedule], error)
    Pause(ctx context.Context, id string, opts ...app.Option) (app.Receipt, error)
}

// 收件箱与通知
type InboxService interface {
    List(ctx context.Context, page app.Page) (app.PageOf[Notice], error)
    MarkRead(ctx context.Context, noticeID string, opts ...app.Option) (app.Receipt, error)
}

// 配置、模型与用量报表
type SettingsService interface {
    Models(ctx context.Context, workspaceID string) ([]core.ModelInfo, error)
    SetModel(ctx context.Context, input DefaultModel, opts ...app.Option) (app.Receipt, error)
    Usage(ctx context.Context, projectID string) (core.Usage, error)
}

// 终端、作业与组件
type DevicesService interface {
    OpenTerminal(ctx context.Context, workspaceID string, opts ...app.Option) (Terminal, error)
    Jobs(ctx context.Context, workspaceID string) ([]Job, error)
    Widget(ctx context.Context, id string) (Widget, error)
}
```

### 数据类型

```go
type App struct{}
type Config struct { DataDir, ModelID string }
type Target struct { Endpoint, CredentialRef string }
type Project struct { ID, Name string }
type RepositoryInput struct { ProjectID, Root string }
type Repository struct { ID, ProjectID, Root, Head string }
type WorkspaceInput struct { ProjectID, NodeID, Root string }
type Workspace struct { ID, ProjectID, NodeID, Root, WorktreeID string; Version int64 }
type Snapshot struct { ID, WorkspaceID, Digest string }
type GitStatus struct { Head string; UserPaths, TaskPaths, UnknownPaths []string }
type WorktreeInput struct { RepositoryID, Base, Branch string }
type ConversationInput struct { WorkspaceID, Title, ModelID string }
type Conversation struct { ID, WorkspaceID, Title string; Version int64 }
type SendInput struct { SessionID, Text string; Parts []core.Part }
type View struct { Run app.Run; Tasks []app.Task; Pending []app.Approval; Messages []core.Message }
type EventStream interface {
    Next(ctx context.Context) (app.Event, error)
    Ack(ctx context.Context, seq int64) error
    Close() error
}

type Investigation struct { WorkspaceID, Task string }
type Comparison struct { WorkspaceID, Task string; Profiles []string; Budget app.Budget }
type Proposal struct { ProfileID, WorkspaceID, RunID, TaskID, State, Reason string }
type Revision struct { ID, WorkspaceID, Base, Digest string; Version int64 }
type Review struct { ID, RevisionID, State string }
type Finding struct { ID, Severity, Path, EvidenceRef string; Line int }
type ReviewDecision struct { ReviewID, Choice, Reason string }
type Selection struct { RevisionID string; Hunks []string }
type Evidence struct { ID, RevisionID, Outcome, LogRef string; ExitCode, Cases int }
type GoalInput struct { Title string; Projects []string }
type Goal struct { ID, Title string; Projects []string }
type PlanInput struct { GoalID string; Revisions []string }
type DeliveryPlan struct { ID, State string; TargetIDs []string }

type Dispatch struct { WorkspaceID, Task string; Refs []string }
type Channel struct { ID, Platform, Target string }
type Schedule struct { ID, WorkspaceID, Zone, Rule, Task string; NextAt time.Time; Version int64 }
type Notice struct { ID, Kind, Summary, TargetID string }
type DefaultModel struct { WorkspaceID, ModelID string }
type Terminal struct { ID, WorkspaceID, State string }
type Job struct { ID, State string; ExitCode *int }
type Widget struct { ID, Summary, Kind string; Version int64 }
```
