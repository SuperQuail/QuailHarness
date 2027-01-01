# 工作区宿主接入

`github.com/superquail/quailharness/app/workbench` 供同一可信宿主的 Bot 和服务共用。宿主负责鉴权、选择允许访问的路径和账户、任务准入及停止前排空请求。不要把 Manager、Engine 或 Runner 直接暴露给模型或客户端。

```go
m, err := workbench.Open(ctx, workbench.Config{DataDir: privateDir, Engine: base, Remote: connect})
if err != nil { return err }
defer m.Close() // 常驻宿主退出时执行
w, err := m.OpenWorkspace(ctx, workbench.OpenInput{Root: selectedDir})
if err != nil { return err }
e, err := m.Engine(ctx, w.ID)
if err != nil { return err }
```

- `Open` 只加载目录。`ListProjects`、`ListRepositories`、`ListNodes`、`ListWorkspaces`、`Workspace` 返回持久记录，离线可查。本机的 `Runner` 和 `Engine` 按需校验并激活。重启后只恢复 SSH 目录登记，查询 `Runner` 或 `Engine` 不会拨号。用户确认目录权限后调用 `Manager.Connect(ctx, id, mode)` 恢复连接。返回对象由 Manager 关闭。宿主应在每次派发前重新取得对象，不能在关闭或连接失效后复用旧指针。
- 本机 `Host` 为空，节点 ID 为 `local`。普通目录和仓库子目录只授权所选根，无仓库 ID。Git 根按公共目录物理身份归组。`Repository.Root` 本机为公共目录，远端为首次登记的对端根，远端仓库键保存在 `Identity`。`OpenInput.ProjectID` 留空时复用既有归属或创建项目。明确指定已有项目可添加目录。`RenameProject` 和 `SetDefault` 需要当前项目版本，修改默认值不影响既有会话。
- 拒绝跨项目复用、父子目录重叠、文件系统根、Git 管理目录、受管隔离池、状态路径重叠和目录换代。已有绑定不自动迁移，历史不删除。独立 Git 工作树应位于主根之外。Linux 需要支持 `statx` 出生时间的文件系统。目录身份检测不能替代文件系统沙箱。
- SSH 使用可信别名及 Linux 绝对路径。节点 ID 按别名小写归一，宿主应为同一账户使用唯一稳定别名。`Remote` 每次返回独立连接，旧 `Workspace.Identity` 非空时必须在连接可用前严格验证主机、账户和目录身份，`Reconnect` 也要在发布新连接前验证。对端提供规范根、稳定且包含节点信息的工作区身份和 Git 公共目录键，普通目录的键为空。跨别名相同身份拒绝重复绑定。别名间的实际节点映射、远端路径重叠和写租约由可信宿主及对端执行器共同校验。
- 宿主通过 `Config.Remote` 注入 `github.com/superquail/quailharness/runner/ssh` 的 `*ssh.Client`。远端 Engine 使用对端根和原始连接，启动时校验固定根与身份。本机和远端仅在 `Workspace.RepositoryID` 非空时启用 Git 工具。普通目录可直接创建主会话和读取文件，无需调用 `GitStatus`。缺少远端能力时返回错误，不回落到本机。

## 状态与权限

桌面和浏览器宿主设置 `Config.RequireTransport`，用 `RemotePolicy` 绑定当前工作区、连接代次和模型授权。`ConnectionChanged` 通知到达后重读 `Manager.Connection(id)`，按当前状态判定可用性，防止旧通知覆盖新连接。远端权限最高为工作区读写。待核对时阻止新写入，`Manager.Reconcile(ctx, id, epoch)` 只核对原操作。全局禁用时先调用 `RequestRemoteStops` 阻止各目标继续写入，再核实作业退出。详见[远端状态与故障恢复](../../docs/05-workspace/remote.md#current)。

本机工作区默认发现安装在系统或用户搜索路径下的开发工具。可通过 `Config.LocalPreferences` 返回内存中的 `local.Preferences` 配置快照。`Manager.LocalPreferences()` 会补入已登记的本机工作区作为排除目录。宿主不得在该回调里运行命令或读取磁盘。用户的环境变量和缓存路径只用于本机，SSH 节点使用自己的环境。

本机命令继承经过筛选的宿主环境，由工具自行管理缓存。工作台不设置专属缓存路径，也没有清理系统缓存的接口。工作区读写模式下须在执行环境中手动添加需要使用的可信目录。不同工作区的并发限制由 Manager 统一协调。详见[执行环境](../../runner/local/README.md#程序与环境)。

`DataDir` 必须是宿主专用的本机私有目录，与总控引擎库和所有受管根分离。宿主应保护整个目录及祖先，禁止不可信写入或替换。进程锁覆盖 Manager 生命周期。目录变更先同步临时文件再原子替换 `workbench.json`，Windows 使用写穿透，Unix 同步父目录。每个工作区使用 `workspaces/<ID>/engine` 下独立的 App 持久库和历史，本地检查点在同级 `runner` 中。

每次创建引擎都复制 `Config.Engine`，覆盖 `Root`、`Runner`、`DataDir` 和 `GitTools`，清除外部 `Store`、`History`、`SessionSource` 和隔离基线。模型、策略等注入服务由宿主保证并发安全和权限隔离。默认采用 `WorkspaceWrite` 和文件、编辑、命令、作业工具，保留 Core 的授权和沙箱检查。需要只读时显式配置 `core.ReadOnly`。直接取得的 Runner 属于可信执行接口，调用者必须先完成授权。完全权限或经审批的沙箱外命令具有系统账户权限。

单个工作区共用一个引擎和 Runner，普通主根直接执行命令。Manager 通过拒绝重叠登记保护不同工作区，同一根内的任务并发和后台作业占用仍由宿主及 App 控制。不要同时用不同的管理目录管理相同根。当前包不自动创建隔离池，也不提供删除或重绑操作。
