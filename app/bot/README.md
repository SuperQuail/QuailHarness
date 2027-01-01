# 全局 Bot 宿主接入

包路径为 `github.com/superquail/quailharness/app/bot`。一个 `DataDir` 和稳定的 `Principal` 对应一条全局线程。空主体只适合单用户安装。桌面和终端共用这两项配置，目录按敏感信息保护。宿主负责持有各工作区的独立 `*app.Engine`，在关闭 Bot 后仍可继续运行。

```go
s, err := bot.Open(ctx, bot.Config{
    DataDir: dataDir, Principal: userID, Model: chatModel,
    Targets: authorizedWorkspaces, Engine: workspaceEngine,
})
if err != nil { return err }
defer s.Close()
reply, err := s.Send(ctx, bot.Request{Key: requestID, Text: "@前端 检查按钮\n@后端 只查超时"})
```

## 流式聊天与运行控制

桌面使用 `Service.Interact(ctx, Request, func(Preview) error)` 开始或重新订阅同一轮生成。首次传入唯一的 `Key` 和原文，重新订阅只传原键。`Service.ActiveTurn(ctx)` 返回当前轮次的编号、输入、版本和状态。断开订阅不终止模型。宿主重启后，已失去执行者的未提交轮次标记为已停止，不会自动重新生成或派发。

`Preview` 是可替换的累积快照。按 `RunID` 和 `Version` 区分不同输入，分别显示 `Text` 和 `ReasoningSummary`。`ReasoningKind == "thinking"` 表示提供商返回的可展示思考文本，其他非空内容为公开摘要。只有通过校验的聊天会保存最终思考内容，显示内容不混入后续聊天正文。普通聊天请求不携带派发目录。可能派发的输入在同一请求内完成判断，先缓存思考，确认聊天后再展示。显式命令和派发结果不生成聊天预览。

`Service.EditTurn(ctx, Control{RunID: key, Version: version, Key: actionKey, Action: action, Text: text})` 接受 `append` 和 `cancel`。追加使旧提议失效。停止后只保留该轮原始输入和已接受的各条追加，丢弃未提交的助手预览与派发决定。用新请求键发送新消息即可续聊。

宿主模型可实现 `BotRoute(context.Context) context.Context`，为本次生成绑定路由。工作台只在同一次启动中使用最近 12 轮以内、模型和 SSH 授权路由均可核验且连续一致的对话。可引用该路由中已停止轮次的用户文字，不能沿用旧派发授权。切换模型或更改 SSH 授权后，不向新路由传递旧段历史。

`Preview.Inputs`（JSON `inputs`）和 `Turn.Inputs()` 按顺序返回首句及每次追加的完整正文。已提交记录保存追加段之间的分隔符字节位置。`Preview.Input` 和 `Request.Input()` 仍返回拼接文本。追加后若需派发，最新补充须明确目标和完整任务，仍须满足原有限制。停止后使用同一请求键不会重新生成或派发。已派发的项目任务有独立编号，由 `Service.Control` 管理。

同步调用方可以使用 `Send` 或 `SendStream(ctx, in, emit func(string) error)`。后者只回调累积聊天正文，中止调用上下文或回调出错会取消本次同步发送。调用方仅在返回成功时使用完整回执。

## 授权与受理

- `Targets(ctx)` 只返回当前用户获准发现的工作区。`ID` 是稳定的 workspaceID。填写 `ProjectID`、`ProjectName`、`Name`、`Host`、规范化 `Root`、代次 `Generation` 和不含凭据的授权引用 `Grant`。重建或变更授权时轮换代次或引用。`Engine(ctx, id)` 必须再次验权，并返回该工作区绑定的本地引擎，宿主负责节点信任、Runner 和执行期撤权。回调应快速返回，不在里面等待 SSH 作业或任务结束。
- `Actions == nil` 表示允许包内全部操作。非空时逐项列出 `dispatch`、`view`、`preview`、`append`、`cancel`、`takeover`、`handback`。空切片拒绝全部。控制还要求 `view`。引擎的工具、审批和策略继续生效。模型无审批、删除或控制工具。
- `Target.Mode` 和 `Request.Mode` 默认均为 `core.ReadOnly`。仅双方明确指定 `core.WorkspaceWrite` 且引擎与作用域允许时才能写入。只查要求降为只读。并行写需独立目录，宿主负责目录别名和其他入口的写租约。`Target.Budget` 传给每个 Run，`Config.MaxActive` 限制在途项数，`TotalBudget` 按已接纳项累计预留各维度完整上限，不因结束或删除退回。零维度无限制，设总限额时对应单项维度必须有正上限。聊天模型的调用费用由宿主管理。
- `Send` 需要稳定且非空的 `Key`。`WorkspaceID` 直接选择一个目标，正文只提供给该目标。也支持每行 `@工作区ID 任务`、`@名称 任务` 或 `@项目/工作区 任务`。重复名称返回 `Reply.Choices` 中的候选 ID。多目标手动派发请分行，禁止把多个项目的原文放进同一个显式目标请求。
- `Config.Model` 接收英文指令、授权目录、派发编号与状态快照、最近 12 轮中的普通 Bot 对话和当前输入。返回 JSON，动作支持 `chat`、`status`、`choose`、`dispatch`。例如 `{"action":"dispatch","jobs":[{"workspace_id":"web","text":"检查按钮"}]}`。服务校验当前原文、分句、目标和限制，拒绝额外字段和工具调用。自然语言分句保守，歧义请用显式目标重发。未配置模型仍可显式派发和查进度。模型不接触目标历史、输出、日志、目录路径或授权凭据。
- `Send` 返回后逐项检查 `Reply.Items` 和 `WaitReason`。受理仅等待目标本地事务。`app.Engine.StartBotSession` 在一次事务里创建项目 Scope 的会话、首条输入、根任务、Run、执行归属、事件与稳定来源映射。Bot 先保存不可变请求和待处理子项，重启时仅核对未决项。目标已受理时复用映射。失败项不会自动重派。对同一个键重试返回原回执，改参返回 `core.ErrConflict`。发送与控制共用键空间。

## 历史、跟进与交接

`History(ctx) ([]bot.Turn, error)` 按顺序返回 `Request` 和 `Reply` 的历史快照。`List(ctx) ([]bot.Item, error)` 从 App 刷新当前状态，按 `Item.ID` 更新卡片，`Number` 为稳定显示编号。进度查询和轮询不生成模型请求。撤权后隐藏受限字段。`Deleted`、`Unavailable`、`Restricted` 分别代表记录已删除、无法核实、无查看权。默认不回传目标正文。

`Control(ctx, bot.Control{Key: key, ItemID: item.ID, RunID: item.RunID, Version: item.Version, Action: "append", Text: text})` 返回最新控制回执。成功操作递增控制版本，Run 的版本另由服务读取、持久化并用 `app.Expect` 校验。重复操作复用原键。

向正在执行的项目任务发送 `append` 需具备追加权限。新指令优先于未开始的旧操作。等待回答时，追加只回答当前问题。停止用 `cancel`，提交后等待实际停止确认。`takeover` 将 `Owner` 从 `bot` 改为 `user`，用户在目标会话操作，`handback` 交还。接手冻结后续 Bot 指令，不撤销已在执行的工作。已结束的任务不会自动续跑。

### 同一输入框跟进

直接将用户原文交给 `Send`，留空 `WorkspaceID`。派发回执按 `Reply.Items` 顺序显示 `01 / 02` 等稳定编号，失败项也占用编号。每次使用新键，网络重发保留原键及全部参数。

| 用户原文 | 行为 |
| --- | --- |
| `给 02 追加 补一个测试` 或 `给 02 追加：补一个测试` | 仅投递“补一个测试”，沿用原 Run 的权限与预算 |
| `停止 02` | 仅请求停止编号为 `02` 的项目任务 |
| `接手 02`、`交还 02` | 用户接手后只接受查询和交还 |
| `02 的进度` | 从 App 读取这一项，返回 `Reply.Items[0]` |

仅接受与显示编号完全一致的单条命令。疑问、编号不明或复合操作返回选择提示，可从 `Reply.Items` 选取有查看权的任务。模型不能发起控制，审批与删除确认仍由受信界面处理。手动控制需要传入卡片版本，文字命令在写锁内绑定当前控制版本与 Run。`History` 保存原文、请求键和回执，`Item.SourceKey` 仍指向最初的派发。未执行或未确认的回执不会因同键重试而重新执行。

## 只读删除预览

- `Reply.Delete []bot.DeleteScope` 可来自“删掉刚才的 01”或“删除 pay 项目已结束的会话”。`Service.PreviewDelete(ctx, bot.DeleteScope) ([]bot.DeleteScope, error)` 也可由宿主直接调用。明确选择传 `WorkspaceID` 和 `SessionIDs`，支持手动会话的 workspaceID Scope 和 Bot 会话的 projectID Scope，返回 `Versions[sessionID]`。再次提交旧版本会得到冲突。项目筛选传 `ProjectID` 与 `FinishedOnly: true`，返回获准工作区的筛选范围。空 ID 清单绝不能解释为全选。
- 宿主将范围交给删除服务的 `PreviewDelete`，由其核查实际占用、权限、版本，冻结具体清单并由受信 UI 请用户亲自确认。Bot 的 `Versions` 是候选快照，历史回执没有确认效力。Bot 不持有删除令牌，不执行删除。确认完成后重新 `List` 即可更新卡片。

## 存储与验证

Bot 使用 App SQLite Store 和本机进程锁。同一主体串行提交状态。交互式聊天在写锁外调用模型，因此生成期间可以接收控制请求。独立目标在后台运行。当前线程以单个 JSON 快照保存，长历史会增加写入成本。目标引擎需启用持久化并在重启时重新打开原数据目录。跨库恢复依靠稳定子项和目标回执，无跨库事务。

```sh
GOPROXY=off GOTOOLCHAIN=local QUAIL_LIVE_MAGPIE=0 go test -count=1 ./app/bot
```
