# Windows 桌面端

## 构建 NSIS 安装包

首次构建先在仓库根目录执行 `npm ci` 和 `go mod download`。安装 [NSIS 3](https://nsis.sourceforge.io/Download) 后运行 `npm run build:installer`。脚本会重新构建带前端和图标的 Windows x64 程序，再生成 `build/bin/QuailHarness-windows-amd64-setup.exe`。可通过 `npm run build:installer -- -MakeNSIS "D:\NSIS\makensis.exe"` 指定编译器。

QuailEgg 发布时传入 `QEGG_VERSION`。手动构建可传 `-Version`，未指定时读取根目录的 `package.json`。安装包将完整版本写入文件属性和系统卸载信息。发布流程见[仓库说明](../../README.md#验证和发布)。

安装程序只为当前用户安装，默认目录为 `%LOCALAPPDATA%\Programs\QuailHarness`，并创建开始菜单快捷方式。缺少 WebView2 时会提示前往微软下载。关闭应用后可在原目录覆盖安装，或从 Windows「设置 → 应用」卸载。卸载保留 `%APPDATA%\QuailHarness` 和安装目录内的其他文件。

运行 `powershell.exe -NoProfile -ExecutionPolicy RemoteSigned -File tests/installer-windows.ps1` 可在临时目录实测静默安装、程序占用、覆盖安装和卸载。测试需要已安装 WebView2，会短暂写入当前用户的开始菜单和卸载信息。为保护已有安装，检测到同名登记或快捷方式时会退出。

## 仅构建桌面程序

双击 [scripts/build-desktop.bat](../../scripts/build-desktop.bat) 即可打包。命令行可在仓库根目录运行 `scripts\build-desktop.bat --no-pause` 跳过结束暂停，或在 Git Bash 中运行 `bash scripts/build-desktop.sh`。两种入口共用同一个构建脚本。

需要 Windows、Git for Windows、Windows PowerShell、Go 1.26 或更高版本、本地 Go 模块缓存、Node.js 和 npm。构建优先使用当前工作树的 `node_modules`，缺失时在临时副本中用 npm 离线缓存安装。运行需要 WebView2 Runtime。

每次打包都会在独立的临时目录内执行 `npm run build`。Go 通过 `-overlay` 将本次生成的 `index.html`、`app.js` 和 `app.css` 映射到 `go:embed` 指定的路径，用 `desktop_embed,production` 和 `-s -w -H windowsgui` 构建。项目原有的 `dist` 和 `cmd/qhdesktop/dist-embed` 目录可保留。脚本退出时只清理本次创建的临时目录。

[资源工具](../../scripts/desktop-resource/main.go) 将版本信息和 [taskbar.ico](../../internal/native/taskbar.ico) 写入临时 EXE，资源管理器和任务栏使用图标组 3。发布前检查 Go 构建信息并由 Windows 读回大小两种图标。可以运行 `go version -m build/bin/QuailHarness.exe` 核对构建来源。直接运行 `go run ./cmd/qhdesktop` 时，Wails 从 Go 嵌入的同一份图标加载窗口图标。

构建成功后，新程序通过同卷重命名发布到 `build/bin/QuailHarness.exe`，同名旧版未被占用时会自动覆盖。脚本在构建前和替换前检查占用，遇到占用时保留旧版，关闭程序后重试即可。构建失败时也会保留旧版。不要提交 EXE。

## 启动与运行

`-data` 指向空目录或已有工作台状态目录。默认 WebView2 配置目录在其同级，名称追加 `.webview2`。显式 `-webview-data` 也请选独立目录，并检查系统 `WEBVIEW2_USER_DATA_FOLDER` 覆盖项。`-demo` 使用离线模型，工作区仍为真实数据。未嵌入构建仅可对可信本地前端使用 `-dist`。

再次双击程序会将已有主窗带到前台。最小化的主窗会还原，最大化的主窗保持最大化，当前会话和草稿保留。Windows 限制前台切换时，任务栏图标会闪烁提醒。

同一 Windows 登录会话按用户和 `-data` 目录识别桌面实例。重复启动只发送唤起请求，原实例沿用首次启动的参数。需要更改启动参数时，请先退出再启动。工作台的数据目录锁仍然有效，浏览器入口不参与唤起。

Windows 主窗使用系统目录选择器。主窗与设置窗均禁止 WebView2 访问麦克风。用户在前台主窗点击麦克风时，宿主使用 WASAPI 共享模式采集 Windows 默认输入，遵守系统对桌面应用的麦克风隐私设置。设置窗隐藏前通知页面保存有效草稿并清空密钥输入。主窗与设置窗的按钮从左到右分别为最小化、最大化或还原、关闭。按钮图标随系统窗口状态更新。

只有主窗的受信页面能在用户操作时取得本次页面专用的录音凭证，刷新后失效。`captureAudio` 通过已认证的本地连接返回单声道、16 kHz、16 位 PCM 数据。开始录音后，切换会话、打开设置或窗口失焦时会继续录音。用户停止或取消、主页面断开、申请退出或连续录满 1 小时时会释放麦克风。录音仅在内存中暂存，点「✓」后按识别服务的单段时限切分为独立 WAV，通过 `transcribe` 逐段提交。达到录音上限时会保留音频，等待用户确认。原生录音失败时不会回退到网页录音。

可在「设置 → 对话」修改新会话默认访问模式，初始值为工作区读写。将默认值改为自动审批或完全权限时需确认。在输入框旁选中访问模式后直接保存，只影响当前空闲的本地会话。需要限制本次运行时可指定 `-read-only`、`-write` 或 `-auto-approve`。

在「项目 → ＋ → 连接 SSH 主机」确认启用后，可直接填写地址、端口和用户名登录，也可选择 OpenSSH 别名。需要密码时会单独弹窗，工作台不会保存密码。桌面端保存启用偏好，`-ssh` 仅为本次运行启用，`-no-ssh` 或 `-ssh=false` 禁止本次启用。启动不会连接远端。使用前先核实主机，逐次确认目录权限，另行授权接收工作区材料的模型。详见[SSH 试用与故障处理](../../docs/02-architecture/phase-3-usage.md#ssh)。

主窗使用 `/native`，设置使用 `/native-settings/<section>`，均追加在宿主提供的保密片段后。关闭设置时先保存再隐藏，重新打开复用原窗口。主窗关闭按钮和 Alt+F4 共用应用内退出确认框。宿主为主窗确认和设置窗保存签发独立的一次性回执标识。设置阻止关闭或保存超时时保留窗口。不要记录启动地址或回执标识。Wails 3.1.0 的公开 Windows 接口未提供可取消的 WebView2 `NavigationStarting` 回调，页面拦截不覆盖首屏脚本执行前的导航，必须使用可信前端。

从任务栏等外部入口请求关闭主窗时，先还原最小化的主窗并请求前台焦点，再显示应用内退出确认。重复请求会重新唤起同一个确认框。Windows 不允许切换前台时，任务栏图标闪烁提醒。取消后保留当前会话和草稿。

无界面验证使用 `go test ./internal/native` 和 `go test -tags production ./internal/native`。真实窗口、取消退出、设置复用和宿主退出仅在[隔离桌面](../../tests/native-live/README.md)验收。
