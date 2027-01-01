# 本地 Runner

导入 `github.com/superquail/quailharness/runner/local`。它实现 `core.Runner`，在一个工作区根目录里启动本机进程，处理硬期限、后台作业、TTY 输入、输出分页和平台限制。审批、作业授权、持久化、事件与重启恢复由 [App 托管运行库](../../app/README.md)负责，本包不判断“该不该执行”，只核对自己能核对的边界。

协议见[后台作业与续接](../../docs/02-architecture/core-effects.md#jobs)与[命令、作业与终端](../../docs/02-architecture/core-tools.md#tool-12)。

## 宿主接入

```go
package example

import (
    "context"
    "errors"
    "fmt"

    "github.com/superquail/quailharness/app"
    "github.com/superquail/quailharness/core"
    "github.com/superquail/quailharness/app/toolset"
    "github.com/superquail/quailharness/runner/local"
)

// runOnce 在 root 内跑一条消息，模型可用命令与后台作业。model 由宿主提供。
func runOnce(ctx context.Context, model core.LanguageModel, root, message string) (err error) {
    r, err := local.New(local.Config{Root: root})
    if err != nil {
        return err
    }
    defer func() { err = errors.Join(err, r.Close()) }()

    e, err := app.New(model,
        app.WithWorkspace(root, core.FullAccess),
        app.WithToolset(toolset.Coding().With(toolset.Jobs)),
        app.WithRunner(r))
    if err != nil {
        return err
    }
    defer func() { err = errors.Join(err, e.Close()) }()

    s, err := e.Session(ctx, "local/once")
    if err != nil {
        return err
    }
    result, err := s.Chat(ctx, message, app.Key("local/once/1"))
    if err != nil {
        return err
    }
    fmt.Println(result.RunID, result.State, result.Text)
    return nil
}
```

`defer` 逆序执行，所以先注册 Runner 的关闭、再注册 Engine 的关闭，实际先停 Engine 后关 Runner；两条关闭错误用 `errors.Join` 一起返回。需要重启恢复时改用 `app.Open(ctx, app.Config{DataDir: dir, ModelID: id, Root: root, Mode: core.FullAccess, Toolset: toolset.Coding().With(toolset.Jobs), Runner: r})`，`app.Open` 没有 Option 参数，Runner 从 `Config.Runner` 传入，仍由调用方创建和关闭。

前台命令只需要命令工具。后台管理和交互输入需要额外的作业工具。

| 条件 | 缺失时 |
|---|---|
| `local.Config.Root` 是存在的目录 | `local.New` 返回错误（空字符串为 `core.ErrInvalid`） |
| Engine 的 Root 与它相同 | 每次调用 `core.ErrDenied`（比较 `Abs` + `EvalSymlinks` 后的路径和目录身份） |
| 模式与 Runner 能力 | 只读从不提供命令；工作区读写要求 Runner 实现 `core.WorkspaceCommandRunner`，只提供 `RunnerFunc` 时不具备该能力 |
| Engine 注入 Runner | 不给 Runner 时 `exec_command` 不在工具目录中 |
| 工具集含 `toolset.Commands` | 没有命令工具 |
| 工具集含 `job_list`、`job_output`、`job_stop` | `background`、`wait_ms` 被拒绝，也不会自动转入后台；`tty` 另需 `job_input` |
| 主机支持本机进程 | 见[平台能力](#platforms) |

## 多工作区模式

`local.Config.Worktrees` 默认关闭。开启时配合 [App 并行委派](../../app/README.md#多-agent-并行写入) 使用。`WorkspaceBase` 固定提交，`CreateWorkspace` 在主仓库 `.agents/worktrees/` 建立 `qh/<id>` 分支和目录，`WorkspaceRoot` 返回核验后的路径。零引用仅指向主目录。重新打开时必须能核对受管记录、代次、Git 双向登记和分支，无法确认时拒绝访问。执行前需要任务 ID、租约 ID、代次及匹配的绝对根路径。App 负责验证持久租约。

开启后，内置文件工具通过 `core.RunLocalToolExcept` 或 `core.RunAutomaticRead` 为直接路径、补丁和搜索设置保留目录，排除 `.agents/worktrees` 和 `.git`。主目录禁止启动 Shell。独立工作树下的命令强制开启文件沙箱，即使在自动审批或完全权限下也不允许提权。平台不支持沙箱时拒绝执行命令。共享作业登记表按工作区引用、任务和租约核对归属。关闭 Runner 时释放目录句柄，保留分支及工作文件。

## 文件检查点与工作树管理

文件检查点默认关闭。`local.Config.StateDir` 非空时启用，必须位于 `Root` 之外，否则 `local.New` 返回 `core.ErrDenied`；留空时本包行为不变，检查点调用返回 `core.ErrUnsupported`。`Copies` 是非 Git 的副本模式，要求 `StateDir` 非空且 `Worktrees` 为 false，否则 `local.New` 返回 `core.ErrInvalid`；此时 `WorkspaceBase` 返回 `snapshot:<sha256>`，`CreateWorkspace` 在 `<StateDir>/copies/<id>/root` 物化副本。

| 调用 | 用途 |
|---|---|
| `CaptureCheckpoint(ctx, ref)` | 捕获工作区快照，返回 `local.Snapshot`（`ref` 为零值表示主根） |
| `ChangeSets(ctx, ref)` / `CheckpointChanges(ctx, before, after)` | 列出变更集 / 读取两个快照之间的差异 |
| `PlanChange`、`PlanBetween`、`PreviewChange`、`ApplyChange` | 三方计划、只应用对象、应用到工作区 |
| `ReadCheckpoint(ctx, id, path)` / `MaterializeCheckpoint(ctx, id, emptyRoot)` | 读取单个文件 / 把快照物化到空目录 |
| `RecoverCheckpoints(ctx, ref)` | 按 `pending-*` 日志还原中断的写入事务 |

写入前对工作区取非阻塞操作系统锁，已占用返回 `core.ErrConflict`；归档工作区拒绝写入。存储布局、排除清单、冲突规则与模型协议见[文件检查点、回退与重做](../../docs/05-workspace/checkpoints.md)。

只读 Git 与基线继承同样可选：

| 调用 | 用途 |
|---|---|
| `GitStatus(ctx, ref)` | 返回 `local.GitStatus`：`Root`、`Head`、`Branch`、`Detached`、分层且不合并的 `Staged` 与 `Unstaged`、`Untracked`、`Conflicts`、`Clean` |
| `GitDiff(ctx, ref, GitDiffOptions)` | 可带 `Staged`、`Base`、`Paths`；`Paths` 按字面匹配，拒绝 Git 管理目录与工作树池内的路径 |
| `GitLog(ctx, ref, limit)` / `GitBranches(ctx, ref)` | 分支历史与本地分支；`limit` 为 0 取 50 条，超过 500 直接拒绝 |
| `CaptureBaseline(ctx, source, base, BaselineOptions)` | 只读采集源工作区的未提交状态为 B0，返回 `local.Baseline`（含 `Excluded` 与整体摘要） |
| `ReplayBaseline(ctx, target, id)` | 把 B0 重放到停在基线上且干净的受管工作区，可重复用于多个兄弟工作区；主目录与脏工作区被拒 |

零值 `ref` 指向主工作目录，其余引用先按受管工作区核验。这些调用要求系统 Git CLI，缺失返回 `core.ErrUnsupported`；单次调用 5 分钟超时，列表类输出 8 MiB、差异 2 MiB 上限，超限报错而不截断。基线采集与重放要求 `StateDir` 位于仓库之外，否则 `core.ErrUnsupported` / `core.ErrDenied`，记录存于 `<StateDir>/baselines/<id>/`。

`Config.Worktrees` 开启后另提供管理接口：`ListWorktrees` 对照 Git 登记、工作树池与受管记录列出主目录、受管、用户手建、缺失与未登记现场（`WorktreeInfo` 给出 `Ref`、`Path`、`Branch`、`BaseCommit`、`Head`、`State`、`Managed`、`Dirty`、`Locked`、`Kept`、`Archived`、`Problem`）；`RecoverWorktrees` 额外恢复仅凭代次标记可证明归属的缺失记录；`SetWorktreeKept`、`WorktreeArchived`、`SetWorktreeArchived` 维护保留与归档标记；`RemoveWorktree` 在确认工作区无活跃作业、无未知结果后移除目录与登记。未开启 `Worktrees` 时这些调用返回 `core.ErrUnsupported`。归档只阻止写入，不等于删除。

## 模式与权限

| 模式 | `exec_command`、`job_input` | `job_output` | 写工具、`job_stop` |
|---|---|---|---|
| `read_only` | 不向模型提供，直接调用也拒绝 | 允许 | 拒绝 |
| `workspace_write` | `exec_command` 强制沙箱，沙箱外目标走一次性人工确认；`job_input` 只发沙箱内会话的作业 | 允许 | 允许 |
| `auto_approve` | 逐次评审，命令执行范围同 `full_access` | 逐次评审 | 逐次评审 |
| `full_access` | 硬策略内直接执行 | 允许 | 允许 |

App 可按规则放行内置的普通工作区读取。收到 `ToolContext.AutomaticRead` 时，Runner 使用 `core.RunAutomaticRead` 检查直接目标和遍历条目，排除敏感路径、符号链接、目录联接和多硬链接文件。需要 AI 评审时，`allow` 仍需通过派发复核，`ask` 等待人工确认，`deny` 拒绝本次操作。详见[访问模式与审批](../../docs/05-workspace/permissions.md)。

`auto_approve` 与 `full_access` 默认都不强制沙箱。进程以宿主身份运行，参数和脚本可读写工作区外的路径。需要隔离时显式设置 `local.Config{Sandbox: true}`。两种模式都不接受 `sandbox_permissions` 和 `justification`。内置文件工具的路径和命令 `cwd` 必须相对工作区。参数校验、`timeout_ms` 硬期限、`core.MaxToolBytes` 上限和宿主硬策略照常生效。Runner 在派发时复核执行边界，Engine、会话和父任务逐层限制权限。

### 沙箱预检与一次性确认

本包实现 `core.WorkspaceCommandRunner`，因此 `workspace_write` 也能执行命令。`CheckWorkspaceCommand(ctx, ToolContext)` 是只读预检：它不启动进程，与 `Run` 共用同一份命令判定。

| 预检结果 | 条件 | 效果 |
|---|---|---|
| `allow` | 工作区读写下的普通命令 | 在文件沙箱内执行 |
| `ask` | 识别出工作区外的目标，或模型显式带 `sandbox_permissions: "require_escalated"` 加 `justification` | 需要一次性人工批准后才能在沙箱外运行 |
| `deny` | 只读模式、参数非法、越界申请带 `background` 或 `tty`、宿主用 `Config.Sandbox` 强制沙箱等 | 不执行 |

`Run` 再核对一次：预检 `ask` 与 `ToolContext.WorkspaceEscalated` 必须同时成立；`WorkspaceEscalated` 只接受 `exec_command`、`workspace_write` 和非空的 `CallID`、`ActionID`，并且不能转为后台作业。宿主设置 `Config.Sandbox` 时始终启用沙箱。工作区读写默认启用沙箱，只有获批的那条前台命令可以例外。预检只依据命令文本、程序名和静态可见参数，解释器内拼出的路径、运行期才确定的目标与动态脚本无法保证提前识别。

## 单一工作区与调用约束

一个 `local.Runner` 绑定一个工作区。`Run` 在派发前核对：

- `ToolContext.Root` 等于构造时的根目录，且目录身份（文件 ID）未变。
- `ToolContext.Workspace` 为零值：绑定了工作区或租约的任务由其他执行端负责。
- `Mode` 合法，参数不超过 `core.MaxToolBytes`（4 MiB），JSON 无重复键与未知字段。
- 带版本的工具引用必须是当前内置定义，否则 `core.ErrConflict`；本包只执行内置工具，不执行宿主注册的处理器。
- 其余内置文件工具也在同一根目录由本包执行。

`cwd` 相对工作区根目录，缺省为根目录。每段用 `os.Lstat` 检查，禁止 `..`、符号链接与越界，最后还要与已打开的根句柄指向同一目录。

## exec_command 参数

| 参数 | 取值 | 说明 |
|---|---|---|
| `argv` | 非空字符串数组 | 程序与字面参数，`shell` 只能是 `none` 或省略 |
| `command` | 非空字符串 | 脚本正文，必须配 `shell` |
| `shell` | `none`、`bash`、`sh`、`powershell`、`pwsh`、`git-bash`、`wsl` | Bash 与 sh 使用 `-c`。PowerShell 使用 `-NoLogo -NoProfile`，非 TTY 再加 `-NonInteractive`，再接 `-Command`。最后两项仅适用于 Windows |
| `cwd` | 工作区内相对目录 | 缺省为根目录 |
| `timeout_ms` | 1–300000 | 硬执行上限，缺省 30000 |
| `wait_ms` | 0–300000 | 仍在运行时等多久再返回作业回执，缺省 10000 |
| `background` | 布尔 | 立即返回作业回执 |
| `tty` | 布尔 | 启动可接受 `job_input` 的交互进程，调用立即返回作业回执 |
| `approval_timeout_ms` | 1–2147483647 | 只对人工等待计时，省略时等到决定、取消或请求失效 |
| `parallel` | 布尔 | 可选调度提示，false 要求单独执行，true 仍须通过独立性及审批检查 |
| `sandbox_permissions` | `require_escalated` | 申请一次性在文件沙箱外执行，只在工作区读写且宿主具备预检能力时下发 |
| `justification` | 非空字符串 | 说明需要的具体访问与沙箱为何阻止它；必须与 `sandbox_permissions` 同时出现，两者都要求 `background` 与 `tty` 为 false |

Schema 的 `oneOf` 强制 `argv` 与 `command`+`shell` 二选一；Core 的校验再拒空 `argv`、空 `command`，并把越界的 `cwd` 判为 `core.ErrDenied`。工具共 12 个字段，按能力下发：`sandbox_permissions` 与 `justification` 只在工作区读写且 Runner 具备沙箱预检能力时出现，其余情况由 `core.CommandToolForMode` 去掉；缺 `job_list`、`job_output`、`job_stop` 时 App 去掉 `background`、`wait_ms` 及对应的 `if`/`then` 约束，缺 `job_input` 时去掉 `tty`；直接用 Core 的 `NewAgent` 时 `background`、`tty`、`wait_ms` 始终不提供。

### Windows 命令环境

宿主通过 `local.Config.WindowsShell` 提供偏好回调。工作台用 `local.EnvironmentWindowsShell` 预览解释器，组装模型请求和新建终端时按本机 Runner 的工具路径解析。未指定时依次查找 Git Bash、PowerShell 7 和系统自带的 Windows PowerShell。明确选择的环境缺失时报告不可用，不换解释器重跑脚本。

| 设置 | 工具参数 | 启动方式 |
|---|---|---|
| Git Bash | `git-bash` | 在 Git 安装目录内找 `bin\bash.exe`，排除 System32 下的旧版 WSL 启动器 |
| WSL | `wsl` | 使用系统 `wsl.exe --cd <工作目录> --exec /bin/bash -c <脚本>`，需要已配置默认发行版和 Bash |
| PowerShell | `pwsh` 或 `powershell` | 从允许的工具目录查找 `pwsh.exe`，其次使用系统 Windows PowerShell |

在工作区读写模式下，Runner 用私有临时目录和固定脚本探测受限令牌能否启动 Git Bash 或 PowerShell，分别缓存管道与终端的探测结果。探测不执行用户命令。WSL 通过独立服务运行 Linux 进程，Windows 令牌不能保证相同的隔离边界。WSL 或探测失败时，Agent 的前台非交互脚本需要一次性沙箱外审批，后台、交互和强制沙箱场景拒绝执行。内置终端始终受限，无法使用所选环境时提示更换环境或使用系统终端。

### 程序与环境

`local.New` 的直接调用方通过 `Config.Environment` 提供 `EnvironmentConfig`。本机工作台默认打开 `AutoDiscover`，独立 Runner 的零值关闭自动发现。`Config.Preferences` 可为每次派发提供新的环境和检查点策略，只能读取内存状态。`Config.TrustedPath` 由宿主固定，`ExtraPath` 只影响程序搜索。使用 `ValidateEnvironment` 静态检查配置，使用 `InspectEnvironment(root, cfg)` 查看路径和工具位置，检测不会运行任何候选程序。

- 程序裸名和子进程的 `PATH` 共用同一顺序。系统目录优先，其后依次为宿主 `TrustedPath`、用户 `ExtraPath`、自动发现的宿主目录和常见安装目录。Windows 还会读取系统与用户注册表的 Path。自动发现跳过空项、相对目录、工作区及其链接目标、项目依赖目录和 Windows 网络盘。额外目录必须是本机绝对路径。工作台把登记的本机工作区加入 `ExcludedRoots`。
- Windows 裸名按 `.exe`、`.com`、`.cmd`、`.bat` 顺序查询。批处理通过系统 `cmd.exe /d /s /v:off /c` 启动，直接参数包含命令连接符、重定向、变量展开或歧义引号时拒绝。需要 Shell 语法请使用显式脚本调用。
- 程序从宿主继承通用环境，过滤应用内部值、敏感名称、明显的凭据格式、代理和可在启动时加载代码的变量。新工具自行读取本机用户配置并选择缓存目录。过滤无法识别所有秘密，非沙箱命令也可能读取账户配置文件。自定义变量以明文保存。
- 可以显式设置 `GOFLAGS`、`PYTHONPATH` 和常用的 `NODE_OPTIONS`。Python 搜索目录须为工作区外的绝对路径。Node 支持内存上限（如 `--max-old-space-size=4096`）、源映射、警告、弃用和未处理拒绝的选项，不允许预加载脚本。
- 每条命令只分配独立的临时目录。QuailHarness 不解析、迁移、清理或重定向开发工具缓存。即使知道缓存位置，受限命令仍须获得相应的目录权限。
- `Config.Checkpoints` 配置自动快照开关、Git 忽略范围和单文件上限，详见[文件检查点](../../docs/05-workspace/checkpoints.md)。关闭自动快照仍保留写锁和防重放标记。

#### 可信目录与调度

`EnvironmentConfig.Trusted` 由用户手动配置。宿主通过 `BindTrustedDirectory` 记录本机目录身份并核对访问范围，`read` 允许读取和执行，`write` 另允许写入。目录被替换时旧授权失效。文件发现、单个文件的会话授权、程序搜索均不会增加可信目录。`PrepareRead` 只处理主工作区中请求的单个文件，App 决定是否弹窗。`ReadApproved` 在打开后比对文件身份，再复用 Core 的文件内容格式和大小限制。

工作台的本机 Runner 共用一个 `Scheduler`。宿主在独立授权后通过 `WithExecution` 传入组号、排队通知和派发前复核。默认每个工作区最多 4 个进程，全局最多 8 个。审批等待不占名额。显式后台服务和交互终端不锁住普通写入，运行期间禁止恢复。等待超时返回 `queue_timeout`，表示尚未启动。完成回执包含 `started_at`、`finished_at`，并行组带 `parallel_group`，服务带 `untracked_service`。

## 期限、自动后台与回执

本机 Runner 实现 `core.CommandTimeoutRunner`。宿主传入的取消信号和总期限在整个调用期间有效。各阶段另行计时，准备工作不会消耗进程的执行时间。

| 阶段 | 期限 | 到期结果 |
|---|---|---|
| 等待进程名额与工作区锁 | 共用 `Config.CommandQueueTimeout`，默认 30 秒 | `core.ErrQueueTimeout`，命令未启动 |
| 获得工作区锁后创建事前快照 | `Config.CommandCheckpointTimeout`，默认 5 分钟 | `core.ErrCheckpointTimeout`，命令未启动 |
| 进程启动后 | `timeout_ms`，默认 30 秒 | 请求停止并等待回收，回执给出 `timed_out` |

两项配置为 `time.Duration`，零值使用默认值，负值被拒绝。只有明确确认进程未启动时才返回上述准备错误。进程进入 `StopRequested` 后，Runner 会等待进程树真正退出。无法确认结果时保留 `Unknown`，不能自动重放命令。

启用后台作业且 `wait_ms` 小于 `timeout_ms` 时，命令到 `wait_ms` 仍未结束就自动转入后台并返回带 `job_id` 的回执，不必显式传 `background`；因为 `wait_ms` 缺省 10 秒，跑得久的命令默认会被转入后台。`tty` 和 `background` 从一开始就返回作业回执。转入后台的这次回执带首页输出但不消耗游标，第一次 `job_output` 仍从 `cursor: 0` 读。`wait_ms` 不小于 `timeout_ms` 时一直等到终态。

| 回执字段 | 含义 |
|---|---|
| `state` | `Running`、`StopRequested`、`Exited`、`Stopped`、`Unknown` |
| `exit_code` | 仅 `Exited`、`Stopped` 出现；被信号终止时按 `128+信号` 折算 |
| `exit_reason` | 已退出且退出码非零时为 `non_zero_exit`，保留命令输出与退出码 |
| `checkpoint_skipped` | 自动记录中超过单文件上限或被 Windows 进程独占的普通文件数量 |
| `checkpoint_disabled` | 已关闭自动记录时为 true |
| `checkpoint_error` | 命令退出后记录变更失败时为 `checkpoint_failed`，不会覆盖已确认的退出状态 |
| `sandboxed` | 本次是否在文件沙箱内运行 |
| `sandbox_hint` | 仅工作区读写、宿主未强制沙箱且命令非零退出时出现：先核对已有副作用，再考虑在新的前台调用里申请一次性越界，不要自动重试 |
| `timed_out` | 停止由 `timeout_ms` 触发为 true，人为 `job_stop` 为 false |
| `duration_ms` | 从启动到当前（未结束）或到回收（已结束） |
| `job_id`、`process_ref` | 仅转入后台的作业出现；`process_ref` 是进程代次，模型看不到，由 App 保存后回填 |
| `output`、`stdout`、`stderr`、`cursor`、`has_more` | 本次读取的合并流片段、非 TTY 的分流片段、下一页游标、是否还有数据 |
| `truncated`、`skipped_bytes`、`evicted_bytes`、`output_limit_bytes`、`invalid_utf8` | 预览或淘汰、跳过与被淘汰的字节数、保留上限、片段是否合法 UTF-8 |
| `output_ref`、`output_refs` | 已发布的完整输出引用（见下节） |
| `output_error` | 发布失败原因，同时置 `truncated` 为 true |

`state` 为 `Unknown` 时回执照样返回，同时返回 `core.ErrOutcomeUnknown`：宿主和模型都不能把它当成成功或失败。

## 输出缓冲与 output_ref 存档

单进程最多保留 8 MiB：前缀填满 `8 MiB - 64 KiB`，末尾另留一页 64 KiB 环形缓冲保存最新输出。游标是合并流的绝对字节偏移，包含已被淘汰的字节。每次读取返回一页 64 KiB，跨页时不会切坏多字节字符；落进已淘汰区间时给出 `skipped_bytes` 并从尾部页继续，真的淘汰过时同时给出 `evicted_bytes` 与 `output_limit_bytes`。前台等待结束时给的是“头半页 + `\n...\n` + 尾半页”预览，`cursor` 已前移，按它继续读。TTY 不区分 stdout 与 stderr。

注入了 `ToolContext.PublishOutput`（App 会注入）时，输出边产生边按 `core.MaxToolBytes-1` 分块存档，每满一块立即发布为成果，文件名 `command-<job_id>-NNN.log`；进程回收时若已发布过、最后一页超过一页、或不是合法 UTF-8，再补发最后一块。回执因此带 `output_ref`，多块时另有 `output_refs`。最多 256 块，超限或引用为空、过长、不是合法 UTF-8 时置 `output_error` 与 `truncated`。没有注入发布函数时不产生引用，也不报错。

## 作业控制

`job_output`、`job_stop`、`job_input` 由 App 路由到本包，参数带 `job_id`、`process_ref`（App 从 `jobs` 补入，模型不填写）、`cursor`、`wait_ms`，`job_input` 另有 `chars`，`job_stop` 另有 `reason`。未知字段与越界 `wait_ms` 为 `core.ErrInvalid`，缺 `process_ref` 为 `core.ErrDenied`。

| 调用 | 本地行为 |
|---|---|
| `job_output` | 先按 `cursor` 判断有无新数据；无新数据时最多等 `wait_ms`（上限 300000），等到新输出、作业结束或超时。返回下一页与最新状态 |
| `job_stop` | `reason` 必填。请求停止后返回当前状态；通常先是 `StopRequested`，进程树确认退出后才是 `Stopped`，期间用 `job_output` 复查 |
| `job_input` | `{"job_id":"j1","chars":"y\n"}`。非 `tty` 作业拒绝；同一作业同时只允许一次写入，非运行中或并发写入为 `core.ErrConflict`；写入长度不符、失败、被取消或超过 2 秒为 `core.ErrOutcomeUnknown`；空 `chars` 为 `core.ErrInvalid` |
| `job_list` | 本包返回 `core.ErrUnsupported`。列表由 App 的 `jobs` 表提供 |

只有转入后台且代次匹配的作业能被控制：前台等待中的命令、代次不符或不属于当前 Scope 的调用都是 `core.ErrDenied`。自动审批对每次 `job_input` 独立评审。工作区读写只允许向同一沙箱会话和作用域的作业发送输入，越界批准过一次的命令不能接收输入。本包只保留最近 16 个已终态的后台作业，更早的从作业表删除，之后的控制调用返回 `core.ErrDenied`，`WaitJob` 返回 `core.ErrOutcomeUnknown`。

作业达到终态时，App 在发起运行上记录一次 `job.finished` 事件，包含 `job_id`、`call_id`、`state`、`exit_code` 和可用的 `output_ref`。本地 Runner 通过 `WaitJob` 主动报告结果。发起任务仍活跃时，下一次模型请求会带上状态摘要。摘要不携带命令输出和私有进程引用，也不计入用户授权证据。已结束的任务不会被重新启动。

## 沙箱与平台能力

<a id="platforms"></a>

`local.Config{Root: root, Sandbox: true}` 强制对命令进程启用系统沙箱。工作区读写默认启用沙箱，只有用户批准过的那一条前台命令例外。各平台侧重限制文件写入，不能据此承诺隔离网络、读取或进程通过其他服务发起的操作。

| 平台 | 进程树与停止 | TTY | 沙箱 |
|---|---|---|---|
| Windows（10 及以上） | Job Object，创建即绑定，`TerminateJobObject` 后逐个等待成员退出（5 秒上限） | ConPTY | 受限令牌（随机 SID 加 Restricted Code）与工作区目录 DACL |
| Linux | 独立进程组，`SIGTERM` 后 300 毫秒转 `SIGKILL`，3 秒内未确认则报错 | `/dev/ptmx` | `/usr/bin/bwrap` |
| macOS | 同上 | `/dev/ptmx` | `/usr/bin/sandbox-exec` |
| 其他（含 android、ios） | 不支持 | 不支持 | 不支持 |

- Windows 受限命令使用独立随机 SID。为工作区和用户明确批准的目录按权限临时设置 ACL，逐个核对已有文件的句柄和真实路径，跳过重解析点及存在多个硬链接的普通文件。进程树回收后撤销临时授权。目录较大时检查及撤销会耗时，缺少设置 ACL 的权限时部分条目可能不可用。仅支持具有持久 ACL 的本机固定磁盘。系统已向 Restricted Code 开放的对象及空 DACL 对象不受同等限制。
- Windows 受限进程的兼容性有限。旧版 `powershell.exe` 在无终端时可能返回 0 却没有执行命令。配置命令环境的宿主仅对显式 `shell=powershell` 使用内部 ConPTY，仍按前台非交互作业管理，输出流合并。其余受限非交互启动返回 `core.ErrUnsupported`。受限令牌还可能使 Winsock 初始化失败，导致 Go 的 `os.WriteFile` 返回错误 10093 并留下空文件。请同时核对退出码、输出与实际文件内容。
- Linux 使用 bubblewrap，挂载必需的只读系统目录、独立临时目录、可写工作区及手动授权目录，未挂载的用户目录不可见。
- macOS 用 sandbox-exec 限制文件读取和写入，开放必要系统运行库、工作区和明确授权的目录。
- Unix 执行前用 `/usr/bin/true` 探测沙箱，限时 3 秒。探测失败、Windows 令牌或 ACL 准备失败时，Runner 拒绝启动并返回 `core.ErrSandboxUnavailable`（经 App 对模型呈现为稳定类别 `sandbox_unavailable`），不会切换到无限制模式，也不要重发这条命令。Unix 负责停止同一进程组中的进程，显式脱离该组的后代不在保证范围内。

进程无法确认终止时，回执 `state` 是 `Unknown` 并附 `core.ErrOutcomeUnknown`，不要重试这条命令。

## 重启与未知结果

本包的作业表、回执和输出都在进程内存里。宿主重启后：

- 旧作业无法再控制，也没有回执可查；App 恢复时把归属进程已消失的作业标为 `Unknown`，不会重新启动命令。
- `Reconcile(ctx, actionID)` 只返回本次进程内已记录的派发结果：没有记录或尚未结束返回 `core.ErrOutcomeUnknown`；有确认回执时 `State` 为 `Succeeded`，`core.ErrDenied` 记 `Denied`，其他错误记 `Failed`，`core.ErrOutcomeUnknown` 记 `Unknown` 并返回该错误。它绝不重跑命令。
- 带 `ActionID` 的重发按签名去重。签名包括 `TaskID`、工具引用、基线、访问模式、`AutomaticRead`、后台许可和参数摘要等。一致时返回同一结果，不一致返回 `core.ErrConflict`，不会第二次启动进程。这类回执只保留最近 512 条且不超过 16 MiB，被淘汰后同签名重发返回 `core.ErrOutcomeUnknown`。
- `Reconcile` 与去重记录同样是进程内的，跨进程结论以 App 的 `tool_calls` 与 `jobs` 为准。

`Close` 停止仍在运行的作业并等待回收；有作业无法确认终止时返回 `core.ErrOutcomeUnknown`。关闭后再调用 `Run` 返回 `os.ErrClosed`。

## 不在本包范围

审批与评审、工具授权、作业归属与可见范围、运行事件、跨进程恢复、远端节点、进程监控与终端列表都由 App 或后续产品层提供。本包不注册工具定义，不决定模型的工具目录，也不改写 Core 的模式判定。
