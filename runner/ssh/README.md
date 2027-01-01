# Linux SSH Runner

## 部署

在仓库根目录离线构建。需要本机 Go 工具链和已缓存的项目依赖。按 Linux 主机架构选择对应文件，在可信渠道核对构建产物摘要后，由账户所有者传到目标账户私有目录。

```sh
export GOPROXY=off GOTOOLCHAIN=local QUAIL_LIVE_MAGPIE=0 CGO_ENABLED=0 GOOS=linux
GOARCH=amd64 go build -trimpath -o qh-runner-amd64 ./cmd/qh-runner
GOARCH=arm64 go build -trimpath -o qh-runner-arm64 ./cmd/qh-runner
sha256sum qh-runner-amd64 qh-runner-arm64
```

下面的命令在 Linux 上执行，以 amd64 为例。选择普通专用用户，工作目录须已存在。可重复传 `--root`，也可以只指定一次。使用 `realpath` 得到的规范路径，拒绝根目录、符号链接路径和与服务状态目录相互包含的路径。

```sh
mkdir -p "$HOME/.local/bin"
install -m 0700 ./qh-runner-amd64 "$HOME/.local/bin/qh-runner"
"$HOME/.local/bin/qh-runner" serve --root /srv/payments --root /srv/api
```

服务在前台运行，SIGTERM 或 Ctrl+C 会请求停止作业并等待回收。需要跨 SSH 断线时，在独立会话或经授权的用户服务管理器中运行上述 `serve` 命令。登录会话被系统回收时可能同时停止服务。程序不自行安装、开启常驻、修改 SSH 配置或监听 TCP。同一用户运行一个服务，变更授权列表需重启。`~/.qh-runner` 权限须为 0700，`control.sock` 为 0600，双方检查 Linux 对端 UID 和用户命名空间，依赖可读的 `/proc`。此目录包含节点标识、私有回执和快照，请保护其权限并监控磁盘空间。

## 连接

**直接登录**　在工作台输入主机、端口和用户名。内置客户端用 `Login` 验证主机，先尝试本机 SSH 代理。Windows 使用系统 OpenSSH 代理管道，其他平台使用 `SSH_AUTH_SOCK`。主机信任检查用户的 `~/.ssh/known_hosts` 和工作台的 `ssh_known_hosts`，未知主机需要先核对并确认 SHA256 指纹。工作台只把新确认且登录成功的主机公钥写入自己的文件。密钥冲突会阻止登录。目录获准后，`LoginSession.Dial` 将已认证连接交给 `Client`。重连需要重新调用 `Login`。直接登录的目标为 `用户名@主机:端口`，IPv6 地址带方括号，节点 ID 为 `ssh:direct:` 加目标的 SHA256 十六进制摘要。

**OpenSSH 别名**　`Dial` 使用本机可信 OpenSSH 配置中的别名，先通过独立可信来源核验目标和每个跳板的主机密钥。跳板的密钥校验、批处理认证和转发策略必须在跳板自身的受信配置中单独落实。只使用可信 PATH 与用户配置，包括其中可执行的代理命令。客户端禁用代理转发、X11、隧道、额外端口转发、复用旧连接和自动更新主机密钥。别名仅支持 ASCII 字母、数字、点、下划线和连字符，以字母或数字开头，最多 252 字节。工作台节点 ID 为 `ssh:` 加小写别名。

两种方式在服务器提供密码认证且未通过密钥认证时返回 `ErrPasswordRequired`。工作台弹窗接受一次密码。别名通过 `DialWithPassword` 和 `SSH_ASKPASS` 交给本机 OpenSSH，走跳板机或代理的别名须用密钥。工作台不记录密码，密码不进入命令行、环境变量或 Runner 协议。多因素交互、私钥解锁口令请在工作台外配置。Linux 目录限 4096 个 UTF-8 字节，拒绝反斜杠、控制字符、非规范路径、`.git` 和 `.agents/worktrees`。

SSH 只执行固定入口 `"$HOME/.local/bin/qh-runner" bridge`。远端登录 Shell 必须支持该语法且不能向标准输出打印欢迎信息。桥接和服务运行在同一账户，桥接不会自行启动服务。握手失败只返回固定错误类别，业务数据走标准输入输出上的 4 字节大端长度和 JSON 帧，协议 `qh/1.0`，单帧上限 16 MiB，最多 16 个并发业务请求。

```go
// import "github.com/superquail/quailharness/runner/ssh"
client, err := ssh.Dial(ctx, ssh.Config{Host: "dev-api", Root: "/srv/api", NodeID: nodeID, Identity: expectedIdentity})
if err != nil { return err }
defer client.Close()
status, err := client.GitStatus(ctx, core.WorkspaceRef{})
```

首次连接可留空 `Identity`，核对后保存 `client.Identity()`，以后传回。`NodeID` 是宿主可选的稳定逻辑标识。`Root()` 为 Linux 规范路径，`RepositoryID()` 在可识别 Git 元数据时按共享目录计算，否则为空。`Generation()` 每次用户服务启动都会变化。`WorkspaceRoot`、`ValidateWorkspace` 和涉及工作区的操作仅接受 `core.WorkspaceRef{}`。`ToolContext.Root` 必须等于 `client.Root()`。非 Git 目录也可执行文件、命令和检查点操作。

`Done()` 只属于一次传输，连接关闭或心跳失败时关闭。重连后重新取得该通道。`Capabilities()` 返回当前握手能力的副本，包括 `files`、`exec`、`jobs`、`tty`、`git-read`、`checkpoints` 和 `reconcile`。Linux 服务检测到可执行的 `/usr/bin/bwrap` 时另报 `sandbox`，实际启动仍须通过系统隔离检查。客户端和服务端都在调用前核验能力。工作台通过 `BindOperations` 检查绑定代次和目录授权，拒绝提升权限。共享写通道忙时，单次取消走独立有界队列，调用结果保留未知，其他请求继续等待自己的回执。

`Run` 和 `CheckWorkspaceCommand` 复用 `runner/local`。宿主负责审批，`WorkspaceEscalated` 仅供受信宿主传递一次性批准。工作区写入模式的普通命令依赖 `/usr/bin/bwrap` 及用户命名空间，沙箱不可用时拒绝启动。沙箱主要限制写入，无法保证阻止读取同 UID 的文件或网络访问。完全权限命令、自动审批通过的非沙箱命令和明确提权的命令具有账户权限。请隔离不互信的账户和仓库，禁止在该账户存放其他凭据。根允许列表约束 Runner 路由，无法隔离完全权限 Shell。不要通过命令参数、输入、文件或输出传递口令，回执可能包含工具结果和输出。

## 工作台授权与恢复

`qhdesktop` 正常启动后可在窗口中启用 SSH，`-no-ssh` 可锁定禁用。`qh-workbench` 仍需 `-ssh`。首次连接与重连均需确认目录和读写范围。启用偏好不会授予目录写入或模型出站权限。连接后在「模型授权」选择允许接收远端内容的模型目标。工作台限制每个远端会话最高为工作区读写，禁止传递本地提权或绕开沙箱。上文关于完全权限的说明仅适用于独立使用 Runner 的其他受信宿主。

关闭主窗、禁用或断开前，工作台限时请求停止并单独检查退出回执。若结果未知，保留本地意图与服务回执，手动重连后按原 ID 核对。`pending` 期间保留同代受管作业的输出和停止入口，禁止重放原输入。启动、搜索、恢复列表和 Bot 枚举不拨号。详见[工作台连接状态](../../docs/05-workspace/remote.md#current)。

## 断线、作业与撤销

- 发起有副作用的请求前，宿主持久化唯一 `ActionID` 和参数。省略 ID 时客户端生成临时 ID，宿主将无法按该键主动对账。服务先同步落盘操作 ID、身份、代次、参数摘要和启动意图，完成后同步写入回执。同键异参拒绝，完成的操作只返回原回执。传输错误按 `core.ErrOutcomeUnknown` 处理，客户端不自动重发，也不切换到本机。
- `Reconnect(ctx)` 核对原目录、仓库、节点身份和启动代次。相同客户端在租期内重连可以继续观察原作业。服务重启后旧连接返回冲突，重新核验并用保存的身份重新 `Dial`，调用 `Reconcile(ctx, actionID)` 查询原回执。未确认操作或缺少作业退出证据会阻止新写入，须由管理员核对进程、文件和回执。不要通过删除状态目录或更换操作 ID 重试。外部命令的副作用无法承诺恰好一次。
- `exec_command` 设置 `AllowBackground=true` 及 `tty:true` 启动交互终端。保留原 `Scope`、`job_id` 和私有 `process_ref`，用不同操作 ID 发 `job_input`、`job_output` 和 `job_stop`。输出按游标分页，`WaitJob(ctx, id, ref)` 获取最终状态。`Reconcile` 给出原派发回执，最终退出以 `WaitJob` 为准。断线后不要重发按键。每 5 秒心跳续租，最后续租后 30 秒到期，服务取消前台请求并向后台作业请求停止。命令硬超时独立生效，默认 30 秒，可显式传 `timeout_ms:300000` 延长到 5 分钟，心跳不会延长硬超时。
- `CaptureCheckpoint`、`CheckpointChanges`、`ReadCheckpoint`、`PlanBetween`、`PlanChange`、`PreviewChange`、`ApplyChange`、`RecoverCheckpoints` 和 `ChangeSets` 使用本地 Runner 同名签名。撤销时以变更后的快照为起点、变更前的快照为终点预演。调用 `ApplyChangeWithID(ctx, id, ref, plan, resolutions)` 可在断线后通过 `Reconcile` 核对回滚。应用时复查当前内容版本。未开放向任意目录物化快照、Git 写入、端口映射或文件上传下载。
- 实时输出窗口及截断行为沿用本地 Runner。服务保留作业最终回执及预览，重启后不能继续向旧进程输入或按游标获取内存历史。`PublishOutput` 回调不跨 SSH 传递。回执暂无自动清理。外部进程自行脱离进程组、服务被强制杀死或目录遭替换时，需人工核实进程及副作用。

## 离线验证

```sh
GOPROXY=off GOTOOLCHAIN=local QUAIL_LIVE_MAGPIE=0 go test -count=1 ./runner/ssh
```

常规测试使用内存通道、回环地址上的临时 SSH 服务、真实临时目录和临时 Git 仓库。Linux 另测私有 Unix socket、授权根、服务重启、Git 工作树共享元数据和 PTY。默认测试不连接外部主机。

另可将 `QH_LIVE_SSH_BIN` 设为受信的本机 OpenSSH 可执行文件绝对路径，运行 `go test -count=1 -run '^TestSystemAskpassLoopback$' ./runner/ssh`。此项在临时 SSH 服务上验证密钥认证未通过后的提示、一次密码提交和固定桥接，不使用个人配置和密钥。
