# Linux SSH Runner

Windows 工作台通过 SSH 使用 Linux 账户下的 Runner。见[工作区连接指引](../../docs/guide/ssh.md)。

## 部署

Windows 安装版内置 Linux amd64 和 arm64 的 Runner。远端需要 `/bin/sh`、GNU coreutils 和支持硬链接的可执行目录。首次确认后，工作台通过现有 SSH 连接上传程序，核对 SHA-256 并试启动，成功后才将程序放入 `~/.local/bin/.qh-runners/`，权限为 0700。

桌面端按摘要选择版本，缺少时才上传。不同版本可共存，更新失败不覆盖旧程序。断开连接后，可手动清理不再使用的版本。保留 `~/.qh-runner` 中的身份和回执。

每次连接只启动所选目录的 Runner，断开后退出。同一目录只能有一个服务。

## 手动部署

安装版打开或重连时勾选「使用手动部署的 Runner」，只执行 `"$HOME/.local/bin/qh-runner" bridge`。默认模式也会识别手动安装的程序，但需要远端允许执行探测脚本。

在仓库根目录用 Git Bash 构建，先准备 Go 工具链和依赖缓存。按目标架构选用产物，传输后再次核对摘要。

```sh
export GOPROXY=off GOTOOLCHAIN=local QUAIL_LIVE_MAGPIE=0 CGO_ENABLED=0 GOOS=linux
GOARCH=amd64 go build -trimpath -o qh-runner-amd64 ./cmd/qh-runner
GOARCH=arm64 go build -trimpath -o qh-runner-arm64 ./cmd/qh-runner
sha256sum qh-runner-amd64 qh-runner-arm64
```

在 Linux 上使用专用的普通用户。以下以 amd64 为例。将示例目录替换为已存在、经核对的绝对路径，每个目录单列一个 `--root`。

```sh
mkdir -p "$HOME/.local/bin"
install -m 0700 ./qh-runner-amd64 "$HOME/.local/bin/qh-runner"
"$HOME/.local/bin/qh-runner" serve --root /srv/payments --root /srv/api
```

- 安装路径固定为 `$HOME/.local/bin/qh-runner`。远端 Shell 必须能执行该程序，且不能向标准输出写入欢迎语。
- 目录须是规范路径，不能是符号链接、文件系统根，也不能与 `~/.qh-runner` 互相包含。更改允许访问的根后重启服务。
- 手动部署时，同一用户运行一个前台服务，不能与自动启动的 Runner 并用。需要跨登录会话运行时，由用户服务管理器托管。程序不修改 SSH 配置，不监听 TCP 端口。
- 保护状态目录及其中的回执、节点身份与快照。目录权限为 0700，控制套接字为 0600。身份核对依赖可读的 `/proc`。
- 远端命令需要 `/usr/bin/bwrap` 和用户命名空间。沙箱不可用时拒绝执行。互不信任的项目请分开账户。

## 重启与故障

断线不代表在途操作已经停止。服务重启后旧进程的输入权失效。重连时核对原节点、目录和仓库身份，重新确认模型授权。

[核对原操作](../../docs/guide/ssh.md#断线后怎么办)时，将派发回执与进程退出证据分开。结果不明时保留状态目录，暂停冲突写入，禁止重发终端按键。服务不会把操作改派到本机。

## 验证

在仓库根目录运行 `go test -count=1 ./runner/ssh`。默认使用本地模拟链路和临时目录。真实主机的检查见[实机验收清单](../../tests/records/acceptance.md#f-live)。
