# Windows 桌面端

[安装与运行](../../README.md#在-windows-上使用) · [窗口和状态](../../docs/desktop.md) · [安装包测试](../../docs/development.md#windows-安装包)

## 构建

准备 Windows 10/11 x64、Git for Windows、PowerShell、Go 1.26 或更高版本、Node.js 24 和 npm。在仓库根目录先执行 `npm ci` 和 `go mod download`。运行程序需要 WebView2。

| 目的 | 命令 |
| --- | --- |
| 体验源码版 | 先执行 `npm run build`，再执行 `go run ./cmd/qhdesktop -demo` |
| 构建内嵌前端和 Linux Runner 的 EXE | `.\scripts\build-desktop.bat --no-pause` |
| 构建程序和 Windows x64 安装包 | 安装 [NSIS 3](https://nsis.sourceforge.io/Download) 后执行 `npm run build:installer` |

脚本在临时目录构建，成功后更新 `build/bin/`。遇到程序占用时先退出再重试。手动打包默认使用根目录的版本，可传 `-Version` 或 `-MakeNSIS` 指定版本和编译器。[QuailEgg 发布](../../README.md#验证和发布)时传入发布版本。

脚本交叉编译 Linux amd64 和 arm64 的 Runner，检查两份程序已嵌入 EXE。直接运行 `go run` 时需[手动部署 Runner](../../runner/ssh/README.md#手动部署)。

安装程序只为当前用户安装，默认位置为 `%LOCALAPPDATA%\Programs\QuailHarness`。卸载会保留会话、设置、项目文件与远端 Runner。

## 应用内更新

构建脚本把同一版本写入 Go 程序和 Windows 资源。只有当前 EXE 对应本用户注册的安装目录时才启用[更新检查](../../docs/desktop.md#更新桌面端)。主窗按需请求下载，检查和进度通知都不占用前端轮询。

更新程序将安装包和 `checksums.txt` 下载到独立临时目录。通过长度和 SHA-256 校验后，桌面端请两个窗口保存设置，再启动内嵌的 Windows PowerShell 脚本。脚本复核哈希并锁定安装包，确认接管后等待旧进程退出，运行 NSIS `/S`，安装成功后按原参数重启。任一窗口拒绝保存或脚本未能接管时，桌面端保持打开。

## 启动参数

- `-demo` 使用离线模型。文件操作仍会生效。未嵌入前端时，`-dist` 只能指向可信构建。
- `-data` 指定空目录或已有的工作台状态目录。`-webview-data` 可单独指定 WebView2 配置目录。
- `-read-only`、`-write`、`-auto-approve`、`-full-access` 可选其一，限定本次运行允许的[访问模式](../../docs/guide/workbench.md#访问模式)。
- `-ssh` 为本次运行启用 SSH。`-no-ssh` 或 `-ssh=false` 禁止本次启用，覆盖已保存的偏好。详见[连接指引](../../docs/guide/ssh.md)。

再次启动只会唤起已有窗口。更改启动参数时请先退出。
