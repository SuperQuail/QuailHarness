# 文件检查点、回退与重做

[返回文档目录](../README.md) · [Worktree 与环境](worktrees.md) · [本地 Runner](../../runner/local/README.md) · [App API](../02-architecture/app-api.md)

本页集中说明文件检查点、选择性撤销与重做、B0 继承基线、只读 Git 查询的**当前可操作范围**。其它文档只写接入要点并回链本页。产品化的评审、合并队列、接受/拒绝界面、远程工作区和自动回收仍属[规划](worktrees.md#1-用一次中途救火检验导航)，不在此列。源码位置见文末[实现状态](#status)。

## 两种检查点不要混淆

| 名称 | 入口 | 记录内容 | 用途 |
|---|---|---|---|
| 运行库执行检查点 | `e.Context().Checkpoint(ctx, taskID)` → `app.Checkpoint{ID, TaskID, TurnID, Digest, Cursor}` | 运行位置、轮次与上下文摘要；**不含工作区文件** | 恢复被中断的子任务（`app.ResumeChild{CheckpointID}`） |
| 文件检查点 | `local.Runner` 的 `CaptureCheckpoint` 等，快照类型 `local.Snapshot` | 工作区普通文件的内容与权限位、目录结构 | 撤销/重做文件改动、派生非 Git 副本 |

两者互不替代：回退文件不会移动运行位置，恢复运行也不会还原文件。

## 开启与默认行为

```go
r, err := local.New(local.Config{
    Root:     root,                            // 已存在的工作区根目录
    StateDir: filepath.Join(dataDir, "state"), // 必须位于 Root 之外
})
if err != nil { return err }
defer r.Close()
```

| 判据 | 结果 |
|---|---|
| `StateDir` 保持零值（不设置字段） | 不开启。Runner 行为与之前一致，检查点相关调用返回 `core.ErrUnsupported` |
| `StateDir` 已设置但落在 `Root` 之内（含解析符号链接之后） | `local.New` 返回 `core.ErrDenied` |
| `Copies` 为 true 且（`Worktrees` 为 true 或 `StateDir` 为空） | `local.New` 返回 `core.ErrInvalid`。非 Git 副本必须配 `StateDir`，且与 Git 工作树互斥 |
| `Copies` 为 true | `WorktreesEnabled()` 为真；`WorkspaceBase` 捕获当前快照并返回 `snapshot:<sha256>`；`CreateWorkspace` 在 `<StateDir>/copies/<id>/root` 物化副本并写 `record.json` |
| 存储目录或工作区根在创建后被替换（文件 ID 不一致） | 每次使用都返回 `core.ErrDenied`，不迁移、不新建 |
| 工作区已归档（工作树模式） | 读取快照仍可，写入与回退返回 `core.ErrDenied` |

### 自动记录策略

设置 `StateDir` 后，`local.Config.Checkpoints` 采用以下默认值。运行中修改宿主偏好只影响下一次操作，同一条命令的前后两次扫描使用同一份策略。

| `local.CheckpointPolicy` 字段 | 零值行为 | 可选设置 |
|---|---|---|
| `Disabled` | 在命令和文件写入前后记录可回退的变化 | `true` 关闭自动记录，仍保留写锁和防重放标记，可手动创建快照、回退和重做 |
| `IncludeGitIgnored` | Git 工作区排除被忽略的未跟踪文件。已跟踪文件即使命中忽略规则也会保留，始终排除的路径除外 | `true` 纳入被 Git 忽略的内容，仍受固定排除规则限制。此项也适用于手动快照和副本基线 |
| `MaxFileBytes` | 自动记录单文件上限为 64 MiB | 按字节调低上限，负值或超过 64 MiB 返回 `core.ErrInvalid` |

含 `.git` 的工作区通过固定参数的 `git ls-files --others --ignored --exclude-standard --directory -z` 查询仓库忽略规则，清除外部 Git 配置和环境干扰。未发现 `.git` 时不执行 Git。Git 查询、读取或存储出错时不会采用不完整的文件列表。

自动扫描遇到超限文件或 Windows 进程独占的普通文件时，会跳过其内容。命令回执的 `checkpoint_skipped` 给出前后扫描中这些路径的去重数量，按策略排除的内容不计数。目录读取失败、权限拒绝和快照库写入失败仍会报错。只有覆盖范围内的变化才能通过本次操作的变更集撤销。关闭自动记录时命令回执包含 `checkpoint_disabled: true`，不创建变更集。

手动快照、整目录恢复和副本基线要求完整捕获纳入范围的内容。它们沿用 64 MiB 硬上限，不使用自动记录的较低阈值。未排除的超限文件会让捕获失败。含超限占位的快照不能物化为副本。

`StateDir` 及其下的 `checkpoints`、每仓存储目录和变更集历史目录都以 `0700` 创建，非 Windows 平台还会拒绝宽于本人的权限位。工作台的命令组独占工作区写锁，文件写入共享该锁并按稳定顺序锁定目标和祖先。冲突时等待，支持取消。手动快照与恢复仍立即报告占用。

## 快照范围与存储

**纳入**　工作区内普通文件与目录。文件记录 SHA-256 与权限位，目录记录 `dir` 标记与权限位；空目录与可执行位都在快照内。

**始终排除**（按小写路径段匹配，任一段命中即排除）：

- 目录：`.git`、`.agents/worktrees`、`.alma-snapshots`、`.ssh`、`.aws`、`.azure`、`.kube`、`.gnupg`、`.docker`、`.cache`、`node_modules`、`__pycache__`、`.pytest_cache`、`.venv`、`.gradle`、`.next`、`target`、`dist`、`build`
- 文件：`.env` 与 `.env.*`、`*.pem`、`*.key`、`*.p12`、`*.pfx`、`.npmrc`、`.pypirc`、`.netrc`、`.git-credentials`、`credentials`、`credentials.json`、`secrets.json`、`id_rsa`、`id_ed25519`

**其它跳过与拒绝**　符号链接（含指向目录的）不进入快照也不被跟随；非普通文件视为不安全；父级不是目录（`unsafe parent`）、路径含 `\`、`:`、NUL 或段尾为 `.`、空格时不合法；Windows/macOS 上大小写冲突的路径被拒。Runner 另把根目录下的 `.quail-*` 私有临时目录加入排除。

**存储布局**　`<StateDir>/checkpoints/<根目录与目录身份哈希>/`：

| 文件 | 内容 |
|---|---|
| `blob-<sha256>` | 单个文件内容，只增不改 |
| `tree-<sha256>` | JSON 清单 `{Version: 1, Files: {路径: {Hash, Mode}}}`；`Snapshot.ID` 就是清单对象哈希 |
| `lock-<哈希>` | 存储级互斥锁，串行化同一工作区的捕获与应用 |
| `pending-<哈希>` | 未完成的写入事务日志（From/To 加自身校验哈希） |
| `history-<哈希>/<序号>-<id>.json` | 该工作区的变更集记录 |
| `write-<目录身份>` | 工作区写锁（位于 `checkpoints` 同级） |

写入先建 `.qh-stage-*` 临时文件、`Sync` 后再 `rename`/`link` 发布，中断只留垃圾对象，不会留半个清单；读取时复核对象哈希，不符即报损坏。相同内容只存一份。

自动记录使用每个工作区独立的内存缓存，最多保留 5 万项。文件身份、大小、权限、修改时间、系统变更时间一致且对象存在时，可复用之前的内容哈希。两秒内有变化或无法读取变更时间时重新读取。手动捕获、回退确认、应用与恢复均重新读取，不使用增量缓存。

自动扫描整个工作区时，最多并行检查 4 个普通文件，复用已打开的对象目录。超过 1 MiB 的文件逐个读取和写入。所有检查成功后才更新缓存并发布清单。目录、文件工具指定的目标、手动快照和恢复核验仍按顺序处理。

清单对被 Git 忽略、超过自动记录上限和被独占的路径分别保留 `ignored`、`oversized`、`locked` 标记，不存储其内容。比较两个快照时，只要任一侧存在标记，便排除该路径及其子项，避免把覆盖范围变化当成新增或删除。普通撤销通过 `CaptureForRollback` 重新读取当前工作区，允许无关的大文件留在原处。如果当前有标记挡住计划中的改动，计划会失败。

## 并行变更归属

同时执行且归属一致的命令共享一次前后扫描。每条命令有独立的防重放标记，`ParallelGroup` 关联分组，`ActionIDs` 记录实际启动的成员。最后一个成员结束才计算一份 `Uncertain` 变更集。App 校验每个成员的任务、运行和工作区，整组撤销前须人工核对。文件写工具只扫描声明的路径，避免把同时进行的其他编辑一起撤销。

显式后台命令和交互终端持有独立的服务锁，不参与自动变更集。服务可能改变文件，运行时不允许手动恢复。自动转入后台的前台命令仍属于原变更组。

## 变更集如何产生

启用自动记录后，内置写工具和 `exec_command` 都会在派发前捕获一次快照。撤销的单位是**变更集**（`local.ChangeSet`），包含 `ID`、`TaskID`、`RunID`、`ActionID`、`Before`、`After`、`Workspace`、`Changes`、`Tool` 和 `Uncertain`。

- 文件工具结束后按实际变化复核：结果里报告的路径和版本哈希要与磁盘一致才计入。只有部分能核对时，`After` 改为只含已核对变化的投影快照，撤销因此不会顺带抹掉与本次操作无关的外部编辑；一条都对不上则不记录。
- `exec_command` 的写法只能看到前后差异，无法证明改了什么，所以整条记为 `Uncertain`。这类变更集撤销前必须人工复查。
- 带 `ActionID` 的操作会在历史目录写 `action-<哈希>` 标记；同一操作再次派发遇到已存在的标记返回 `core.ErrOutcomeUnknown`，不重放。
- 本地命令在拿到工作区锁后开始计算事前快照期限，默认 5 分钟，由 `local.Config.CommandCheckpointTimeout` 指定。到期返回 `core.ErrCheckpointTimeout`，事前检查点读写失败返回 `local.ErrCheckpointFailed`。两种情况都不会启动命令。进程的 `timeout_ms` 从启动成功后开始计算。
- 文件写工具的事后复核失败返回 `core.ErrOutcomeUnknown`。对于已经确认退出的命令，保留退出状态、输出和退出码，额外返回 `checkpoint_error: "checkpoint_failed"`。此时无法保证自动撤销完整，应先检查实际文件，避免重复执行。

### 独立 Core 的命令失败回执

Runner 可实现 `core.CommandTimeoutRunner`，返回 `ManagesCommandTimeout() == true` 时自行限制排队、准备和进程执行时间，并继续遵守调用方的上下文。其他 Runner 仍由 Core 限制整个调用的时间。

确认没有启动命令时，Runner 可通过 `core.CommandFailureClassifier.CommandFailureCode(error) string` 区分 `shell_not_found`、`executable_not_found`、`process_start_failed`、`sandbox_access_denied` 和 `checkpoint_failed`。不确定时返回空字符串。Core 还直接识别 `ErrQueueTimeout`、`ErrCheckpointTimeout` 和 `ErrSandboxUnavailable`。模型收到固定的 `error`、`phase`、`reason`、`next`、`retry` 和 `started: false`，不接收底层错误原文。授权预检仍由宿主处理。

组合错误包含 `core.ErrOutcomeUnknown` 时优先按结果未知处理，禁止自动重放。已确认结束的进程若返回 `timed_out: true`，即使退出码为零，也按命令失败回填。

## 三方计划与冲突

`Plan(before, after, current)` 表示「把 before → after 这次编辑应用到当前内容」；撤销就是交换 before 与 after。

| 情形 | 处理 |
|---|---|
| 当前内容等于 after | 已达成，无需改动 |
| 当前内容等于 before | 直接写入目标版本 |
| 当前与两侧都不同，两侧都是普通文件 | 尝试行级三方合并 |
| 一侧新增、一侧删除或当前缺失 | 冲突 `concurrent addition or deletion` |
| 两侧权限不同且当前都不等于任一侧 | 冲突 `incompatible permissions` |
| 文件与目录互换 | 冲突 `incompatible file types` |
| 文件超过 2 MiB、非 UTF-8、含 NUL、超过 100000 行，或行级差异表超过 400 万格 | 冲突 `overlapping or binary edits` |
| 目录被删除但当前多了独立新增的子项 | 保留该目录，保留用户新增内容 |

`Apply` 要求每个冲突恰好一条解析：`nil` 删除该路径，`[]byte{}` 创建空文件。`Preview` 只校验计划并落盘结果对象，不动工作区。`Apply` 写入前重扫当前状态，与计划中的 `Current` 不符即返回 `stale checkpoint plan`，不做任何改动。

## 撤销与重做

`app.RollbackRequest` 按**交集**过滤，空字段不参与过滤：

```go
type RollbackRequest struct {
    SessionID, RunID, TaskID, ChangeSetID string
    Workspace  core.WorkspaceRef // 空表示任务自己的工作区，或主根
    RollbackID string            // 仅重做使用，取上一次回退返回的 ID
}
```

- 给 `TaskID` 时，`RunID` 与 `Workspace` 由任务记录补齐，显式传入但与任务不符即 `core.ErrDenied`；`SessionID` 仍必填（可由 `RunID` 推出），最终为空是 `core.ErrInvalid`。
- 给 `RunID` 时 `SessionID` 由运行补齐。会话的范围与访问模式决定上限：写操作在只读会话被拒。
- `ChangeSets` 与 `CaptureCheckpoint` 只要求读权限；回退与重做要求写。

```go
req := app.RollbackRequest{SessionID: s.ID, TaskID: run.TaskID}
sets, err := e.ChangeSets(ctx, req) // 该任务的可撤销变更集
if err != nil { return err }
if len(sets) == 0 { return nil }    // 没有可撤销的改动
req.ChangeSetID = sets[0].ID        // 只撤其中一个

res, err := e.Rollback(ctx, req, decide, model)
res, err = e.Redo(ctx, app.RollbackRequest{SessionID: s.ID, RollbackID: res.ID}, decide, model)
```

`app.RollbackResult` 给出 `ID`（重做时作为 `RollbackID`）、`State`、`Before`、`After`、`ChangeSetIDs` 与本次的 `Conflicts`。`State` 是 `Applied` 或 `Cancelled`。`decide` 为 nil 且出现冲突时也算取消，返回 `Cancelled` 与冲突清单，不改动任何文件。

回退的实际行为：

1. 取交集得到变更集，按选区逆序逐条预览（先只推到内存里的对象，不碰工作区）。第一遍把所有冲突路径留在当前内容上，以便一次收集整批冲突并提出一次询问。
2. 需要在冲突文件上取得人类决定；取消则结束。确认后必须提供 `model`，否则 `core.ErrInvalid`。
3. 重新核对范围、逐路径授权和「当前快照仍是开始时那一份」，任一变化即 `core.ErrConflict`。
4. 计划中若出现选中变更集以外的路径，返回 `core.ErrDenied`；计划仍有冲突返回 `core.ErrConflict`。
5. 先在存储中挂 `Pending` 记录，再调用 Runner 应用；应用结果与预期快照不符返回 `core.ErrOutcomeUnknown`。

每个待改文件都以 `write_file` 工具定义、`operation: "rollback"` 的调用上下文交给 `core.AuthorizeTool` 与宿主 `app.Config.Policy`，只接受 `allow`；`ask` 不会自动发起审批，直接算 `core.ErrDenied`。

重做只重放被那次回退记录的步骤，逆序变正序；期间若另有回退动过同一变更集，返回 `core.ErrConflict`；同一 `RollbackID` 已重做过时返回既有的重做结果。

| 常见错误 | 含义 |
|---|---|
| `core.ErrUnsupported` | 本机未配置检查点，或固定目标缺少检查点、稳定操作 ID 或对账能力 |
| `core.ErrDenied` | 范围、会话、权限不符，或授权不是 `allow`，或计划触及选区外的路径 |
| `core.ErrBusy` | 同一工作区已有回退在进行（同一引擎内或持久锁文件被占用） |
| `core.ErrNotFound` | 没有匹配的变更集，或 `RollbackID` 不存在 |
| `core.ErrConflict` | 变更集差异与存储不符、期间出现新记录、或有未解冲突 |
| `core.ErrOutcomeUnknown` | 上一次回退的提交结果无法由当前工作区证明，或应用后快照不一致 |
| `core.ErrInvalid` | 有冲突但没有可用模型，或模型输出不合格 |

## AI 模型要求

只有存在冲突时才使用传入的 `core.LanguageModel`；模型不参与挑选变更集，也不能放宽权限。

| 输入或输出条件 | 结果 |
|---|---|
| `model == nil` 且有冲突 | `core.ErrInvalid`，不跳过冲突、不退回任一侧 |
| 冲突数超过 64 | `core.ErrLimit` |
| 冲突原因含 `permission` 或 `file type` | `core.ErrUnsupported`，这类冲突不交给模型 |
| 单个文件超过 64 KiB，或一次请求累计超过 256 KiB | `core.ErrLimit` |
| 任一侧内容不是合法 UTF-8，或含 `\n`、`\r`、`\t` 之外的控制字符 | `core.ErrUnsupported` |

请求提供三个版本（`base`、`target`、`current`，缺失为 `null`）。指令把文件内容明确当作不可信数据，只要求「把 base 改成 target 的编辑应用到 current，同时保留用户和他人自己的改动」，并要求只返回严格 JSON：

```json
{"files":[{"path":"a.txt","content":"合并后的完整文件"}]}
```

- 每个给定路径恰好一条；`""` 表示空文件；只有在 target 或 current 缺失且删除无歧义时才可用 `{"path":"a.txt","delete":true}`（不带 `content`）。不得默认选一边。
- 回复带任何工具调用，或结束原因为 `length`/`max_tokens`，判为 `core.ErrInvalid`。
- 解析器拒绝重复键、大小写别名、`null` 与尾随内容；条目数不足、越权删除或未知路径都是 `core.ErrInvalid`。空列表同样不合格。

判定失败一律不改文件，不自动重试，不切换模型。

## 整目录快照与恢复（显式）

按变更集撤销只还原选中的改动。整目录恢复会替换**快照覆盖范围内的全部内容**，需要先预演并明确确认，不读写回退或重做的记录链。被 Git 忽略的文件仍按策略保留。若忽略的路径集合发生变化，预演返回的 `After` 会保留当前未覆盖的路径，可能与原始快照 ID 不同。

```go
base := app.RollbackRequest{SessionID: s.ID}

cp, err := e.SaveFileCheckpoint(ctx, base, "重构前")          // 1. 打命名快照
list, err := e.FileCheckpoints(ctx, base)                   // 2. 列出手动与恢复前快照（新的在前）
plan, err := e.PreviewFileRestore(ctx, base, cp.ID)         // 3. 预演：只读，列出全部待改路径
if err != nil { return err }
backup, err := e.RestoreFileCheckpoint(ctx, base, cp.ID, plan.Current) // 4. 回传预演的 Current 确认恢复
```

- `app.FileCheckpoint` 给出 `ID`（会话内记录）、`SnapshotID`（Runner 内容版本，可跨会话重复）、`SessionID`、`Scope`、`Workspace`、`Source`（`manual` 或 `before_restore`）、`Label` 与 `CreatedAt`。请求带 `ChangeSetID` 或 `RollbackID` 时返回 `core.ErrInvalid`。
- 预演包含每一条变化，不区分作者是谁；对每个待改路径以 `write_file` + `operation: "restore"` 做一次授权，只接受 `allow`；计划有冲突即 `core.ErrConflict`。预演不写任何文件。
- 恢复必须带上预演得到的 `Current`：为空是 `core.ErrInvalid`，与实时快照不符是 `core.ErrConflict`。恢复前先用该快照留一条 `before_restore` 备份，再整盘应用；应用结果与计划 `After` 不符时返回 `core.ErrOutcomeUnknown`，返回的 `backup` 就是这条备份。
- 会话正忙、该工作区仍有未结束的可写子任务，或有该工作区未结束的本地作业时返回 `core.ErrBusy`；同一工作区同样受进程内与持久锁保护。
- 记录以目录身份（Unix 设备号加 inode、Windows 创建时间）归属，工作区目录被换掉后旧记录不再匹配（`core.ErrDenied`）；拿不到稳定目录身份时返回 `core.ErrUnsupported`。

## SSH 变更回执

固定远端按登记身份和规范根绑定快照。恢复使用 `before_restore` 备份 ID，撤销和重做使用 `RollbackResult.ID` 作为 `ActionID`。App 在保存备份或 `Pending` 的同一事务记录工作区与版本、节点身份、仓库、Runner 启动代次、操作类型、计划摘要和预期 `After`。提交后才在事务外调用 `ApplyChangeWithID`。仅匹配目标快照的成功回执可推进撤销链，明确失败保留备份和失败结果。

断线、应用后快照不匹配或回执未能落盘时，保留未决记录并阻止冲突写入。手动重连后走 [App 远端对账](../02-architecture/core-effects.md#remote-receipts)，用原操作 ID 查询。即使当前文件恰好等于 `Before` 或 `After`，也不得据此重发远端写入或清掉未决记录。本机继续按已有目录身份和快照恢复机制处理。

## 桌面宿主的冲突页

```go
result, err := desktop.RollbackWithConflicts(ctx, e, req, model, assets, open)
```

`assets` 与 `open` 的信任要求同 [App 的单次审批](../../app/README.md#内置桌面宿主的单次审批)：`assets` 是构建时嵌入的可信 `dist`（`index.html`、`app.js`、`app.css`），不要用 Agent 可写的目录；`open` 打开传入的本机回环 URL，该 URL 带一次性令牌，不外传。

运行时页面与开发预览要分清：

| | 运行时调用 | 开发预览 |
|---|---|---|
| 入口 | `desktop.RollbackWithConflicts(ctx, e, req, model, assets, open)` | `src/RollbackConflict.tsx` 与本仓库的桌面构建产物 `dist` |
| 资源 | 宿主嵌入的 `dist`，只服务这一页 | 同名的页面源码与样式，用 `tests/rollback-conflict.cjs` 在浏览器里核对按钮交互、底栏计数位置与长清单滚动 |
| 断言范围 | 人类的选择被主机记录并交回 App，之后由 App 执行回退 | 只证明页面在给定数据下呈现两个按钮并发出对应请求，不申请回环端口，也不证明回退已执行 |

- 页面只提供两个按钮，固定在弹窗底栏的右侧同一行：**「自动处理」**（`{"decision":"auto"}`，让 App 用 `model` 合并冲突并继续回退）和**「取消回退」**（`{"decision":"cancel"}`，默认聚焦）。取消不改动任何文件。
- 窗口标题只有「回退冲突」。唯一的「冲突文件 · N 个」计数在底栏左下角，与两个按钮同一行并排在它们左侧；标题以下的内容区只有路径，目录与文件名分色但每行仍是完整路径。不显示品牌后缀、说明、警告、逐行原因，也不重复总数。
- 清单限高、独立纵向滚动，冲突再多（200 条以上）也逐个列出并滚到最后一个，不按条数截断；滚动只发生在清单内部，底栏的计数与按钮和弹窗本身都留在原位，窄到 320px 的窗口下同样不裁剪、不横向滚动。
- 一个窗口只接受一次决定，重复提交返回冲突；页面地址为 `index.html#rollback-conflict/<token>`，令牌只作为能力凭据，不写日志、不回显、不进错误信息。
- 成功提交得到 `{"ok":true}`，它只表示主机收到了选择，**不代表回退已经执行**；结果以 `Rollback` 的返回值为准。
- 窗口默认最多等 60 秒。关闭窗口、超时、取消宿主上下文或申请失败都得不到决定，按取消处理且不写回任何内容。只有人类确认「自动处理」时 `model` 才会被调用。

## B0：继承未提交改动的基线

B0 是候选工作区从**源工作区**继承的未提交状态，与提交基线（BaseCommit）分开记录，便于区分用户原有改动和 Agent 增量。

- **开关**　`app.Config{InheritBaseline: &local.BaselineOptions{IncludeUntracked: true, Paths: []string{"src"}}}`，或按 `local.Runner.CaptureBaseline` / `ReplayBaseline` 直接调用。打开引擎时若 Runner 不具备该能力返回 `core.ErrUnsupported`；`Copies` 快照基线不支持继承，返回 `core.ErrUnsupported`。
- **前置**　必须配置位于仓库之外的 `StateDir`，否则 `core.ErrUnsupported` / `core.ErrDenied`。基线存于 `<StateDir>/baselines/<id>/`，对象在 `objects/`，清单最后写入并带整体摘要，被手改过即拒绝。
- **采集**　`CaptureBaseline(ctx, source, base, opts)` 只读源工作区：不 stash、不切分支、不写索引、不造临时提交。采集期间源发生变化的请求被拒；有未合并路径被拒；`base` 与改动所基于的提交不符被拒。
- **范围**　已跟踪改动始终整体继承（只继承文件的一部分会得到既不像源也不像基线的树）。未跟踪文件由 `IncludeUntracked` 决定是否继承；`Paths` 为空表示继承所有通过秘密、缓存、垃圾规则的未跟踪文件。显式授权可越过缓存与垃圾规则，**永远不能越过秘密规则**（`.env`、私钥、`*.pem`、`.npmrc`、`credentials*` 等）。被跳过的路径写在 `Baseline.Excluded`。单个文件上限 32 MiB，单次采集上限 512 MiB。
- **重放**　`ReplayBaseline(ctx, target, id)` 只用于 Runner 分配的工作区：目标必须正好停在基线的 `BaseCommit` 且工作区干净，否则 `core.ErrConflict`；主工作目录一律 `core.ErrDenied`。同一 `ID` 可重放到任意多个兄弟工作区，重放不触碰源工作区。索引先整体还原，再还原工作文件，最后逐层比对实际状态。重放成功且开启 `GitTools` 时，App 立刻为这个子任务捕获一次初始快照，供 `git_diff(child_task_id)` 之后比较；捕获失败时该次委派同样不启动。
- **任务映射**　App 在父任务第一次成功派发时把提交基线与基线 ID 固定到该任务（`DelegationBase`、`DelegationBaseline`），之后的兄弟任务沿用同一份 B0，不会各自重新采集。重放失败会带上已保留工作区 ID 报错，该次委派不启动。`Child.BaseCommit`、`ChildResult.BaseCommit` 仍给出提交基线；只读任务不产生工作区，也不产生 B0。

## 只读 Git 查询

- **开关**　`app.Config{GitTools: true}` 或 `app.WithGitTools()`。需要 Runner 实现 Git 查询且 `app.Config.Policy` 非空，否则打开引擎时返回 `core.ErrUnsupported`。
- **模型工具**　`git_status`（无参数）与 `git_diff`（`staged`、`child_task_id`），版本 `app/git/1`。`child_task_id` 只能是自己名下、隔离派发且登记一致的子任务，此时会以子任务的实际检出再核对一次宿主策略，需要 `ask` 即拒绝。不带 `staged` 时比较的是该子任务重放基线之后的工作文件与它当时的初始快照（含继承的 B0），因此之后又暂存或提交也不会改变比较结果，回答形如 `{"comparison":"after_baseline_replay","diff":"..."}`；带 `staged` 或没有初始快照时走普通 Git 比较。
- **宿主入口**　`e.GitStatus(ctx, taskID)`、`e.GitDiff(ctx, taskID, staged)`、`e.ChildGitDiff(ctx, parentTaskID, childTaskID)` 与模型调用共用同一审批与审计路径，需要审批时返回带 `ApprovalID` 的结果。`e.GitLog(ctx, taskID, limit)` 与 `e.GitBranches(ctx, taskID)` 仅宿主可调，要求任务处于运行中、工具目录含 Git 只读能力且策略明确 `allow`，不会自动消费待审请求。
- **Runner 接口**　`GitStatus`、`GitDiff`、`GitLog`、`GitBranches` 返回 `local.GitStatus`、`local.GitDiffOptions`、`local.GitCommit`、`local.GitBranch` 等稳定值类型。`GitStatus` 分开给出 `Staged`（HEAD 到索引）与 `Unstaged`（索引到工作文件）、`Untracked`、`Conflicts`、`Clean`，不合并两层。
- **安全**　调用系统 Git CLI，固定参数向量、不用 Shell、清洗继承的 Git 变量：禁止传输协议、钩子、文件系统监视、用户 attributes、LFS 过滤、外部差异驱动、换行转换与 pathspec 展开，关闭标准输入，不刷新调用方索引。列表类输出上限 8 MiB、差异 2 MiB，超限报错而不是截断；`GitLog` 缺省 50 条、最多 500 条，超过即拒绝；单次调用 5 分钟超时。缺少 Git CLI 返回 `core.ErrUnsupported`。

## 安全失败与未支持边界

- 应用事务先写 `pending-*` 日志，写完重扫并逐字节比对；不一致则尽力按日志还原。中断后用 `RecoverCheckpoints`（或 `checkpoint.Recover`）恢复，只还原仍等于已知状态的路径，遇到第三方编辑会保留日志并报错，不覆盖用户新改动。
- 回退另有 `Pending` 记录，保存当次文件上限和 Git 忽略策略。重启后 `RollbackVersion` 按原策略重新计算工作区版本，不将文件内容写入对象库。仅当版本等于当次 `After` 时记为已完成，等于 `Before` 则丢弃，否则保留记录并返回 `core.ErrOutcomeUnknown`。后续操作通过 `CaptureForRollback` 重新取得当前策略和快照。
- 文件与目录互换需要拆成两步，`Apply` 直接拒绝（`file/directory replacement requires separate operations`）。
- 只处理本机单个工作区的普通文件与目录，不做提交、暂存、合并、推送，不处理钩子、LFS 与子模块指针，不跨节点。
- 不自动清理工作区、不自动删除分支或快照、不做定期回收。归档只阻止写入。
- 运行库不自动回退：编辑聊天、取消任务、关闭会话都不会还原文件，回退总是显式调用。
- 接受/拒绝选区、合并队列、候选对比、跨仓交付、全工作台接入和平台级验收仍属规划，见 [app-api.md 的设计契约](../02-architecture/app-api.md#以下为产品层设计契约)与 [worktrees.md](worktrees.md)。

<a id="status"></a>

## 实现状态

| 能力 | 源码位置 |
|---|---|
| 内容寻址快照存储、三方计划、冲突、事务与恢复 | `runner/local/internal/checkpoint` |
| `local.Config.StateDir` / `Copies`、模式互斥、目录身份与写锁 | `runner/local/runner.go`、`checkpoints_state.go`、`copies.go`、`internal/workspacelock` |
| 快照捕获、读取、计划、预览、应用、恢复、物化 | `runner/local/checkpoints.go` |
| 变更集自动记录与 `Uncertain` 标记 | `runner/local/checkpoints_tracking.go` |
| 变更集过滤、范围与逐路径授权 | `app/changesets.go` |
| `e.Rollback` / `e.Redo` 入口、请求与结果类型 | `app/checkpoints.go` |
| 回退/重做执行体、并发锁与 `Pending` 结算 | `app/rollback.go`、`app/rollback_lock_*.go` |
| 冲突合并的模型协议、限制与解析 | `app/rollback_model.go` |
| 桌面冲突页与一次性决定 | `internal/desktop/rollback.go`（页面开发预览：`src/RollbackConflict.tsx`、`tests/rollback-conflict.cjs`） |
| 只读 Git 查询与 `git_status`、`git_diff` 工具 | `runner/local/gitstate.go`、`internal/gitstate`、`app/git.go` |
| B0 捕获、重放与重放后的工作文件比较 | `app/baseline.go`、`app/baseline_diff.go`、`app/worktrees.go`、`internal/gitstate/baseline.go` |
| 整目录快照保存、列出、预演与恢复 | `app/file_snapshots.go` |
| 工作树列出、恢复、保留、归档、移除 | `runner/local/worktree_management.go`、`app/worktree_management.go`、`internal/worktree/management*.go` |
