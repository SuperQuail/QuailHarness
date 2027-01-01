# Windows 隔离桌面验收

需本机已有 Go 1.26 和模块缓存。从仓库根目录在 Windows PowerShell 中运行以下命令之一。

```powershell
# 离线自检，只执行 go test 和 go vet，无需应用产物
.\tests\native-settings.ps1 -SelfCheck
# 隔离验收，默认使用本仓库 build\bin\QuailHarness.exe
.\tests\native-settings.ps1
# 隔离验收，指定带盘符的绝对路径
.\tests\native-settings.ps1 -Executable 'D:\QA Builds\QuailHarness.exe'
```

真实验收需要 64 位 Windows、64 位 Go 和支持 UI Automation（UIA）的 WebView2 Runtime。仅使用可信的、内嵌 React 资源且支持 `-demo -data -webview-data` 的正式 qhdesktop 构建。入口检查路径、文件名和非空普通文件，不核验构建来源。不要使用会调用系统浏览器的 qh-workbench。

也可从仓库根目录使用 Git Bash。Go 入口相对模块目录默认读取 `../../build/bin/QuailHarness.exe`，可用 `go run . -exe 'D:\QA Builds\QuailHarness.exe'` 指定产物。

```bash
cd tests/native-live
export GOWORK=off GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local
go test -count=1 ./... && go vet ./...
go run .
# 另测新建 Git 会话后的控制台闪窗，需要本机 Git
QH_NATIVE_GIT=1 go run .
```

启用 `QH_NATIVE_GIT` 后，验收程序在私有目录内初始化一个临时 Git 仓库，只将 Git 所在目录加进受限 PATH。双窗检查后点击「新建会话」，确认项目引擎、会话标题和权限菜单就绪。通过「更多页面」→「打开工作区」进入项目对话框，创建未跟踪文件 `native-check.txt`，点击「Git 状态」。验收程序读取对话框内可见的 JSON，确认 `untracked` 数组包含该文件，再关闭对话框，继续双窗验收。独立线程从新建会话前开始枚举隔离桌面的可见控制台窗口，覆盖 UIA 调用和「Git 状态」调用返回后至少 12 秒。可见控制台数必须为零，从点击「Git 状态」前到观察结束，Job 内至少要启动两个新进程。这个数包含 Job 内其他后台进程，间隔约 3 ms 的轮询可能漏掉极短的闪窗。

## 无 `-ssh` 启动、任务栏与退出

常规入口和 `QH_NATIVE_GIT=1` 都会执行本节。计时模式单独运行。每次执行使用新的私有目录和非输入桌面。三轮启动都只传 `-demo -data <临时状态> -webview-data <临时配置>`，每轮单独创建 Job。第一轮包含双窗、重复启动和可选的本地 Git 回归。宿主状态保留，前一轮进程退出且 Job 清空后才删除临时 WebView2 配置。重启时用空白配置验证宿主保存的偏好。

首次运行时，主进程登记实例后立即用相同参数在同一 Job 内再次启动程序，验证连续点击只有一个主窗。随后分别在设置窗遮挡主窗、主窗最小化、设置窗遮挡最大化主窗三种状态下重复启动。每次第二进程必须自行以零退出，主窗回到设置窗前，最小化时还原，最大化时保持原状。核对原有两个 HWND、工作台端口归属、草稿和设置控件，并再次将设置窗切到主窗前。

| 启动 | 通过条件 |
|---|---|
| 首次 | `state/settings/desktop-ssh` 不存在。通过「项目 → ＋ → 连接 SSH 主机」打开确认框，取消不会写偏好。再次打开并确认启用，立即出现空连接表单，偏好为 `enabled` 加换行。取消表单后继续窄屏、双窗、外观和退出检查 |
| 首次重启 | 深色外观生效。项目菜单显示已启用，可以直接进入空表单并取消。点击「禁用 SSH」，先取消并核对偏好仍启用，再确认禁用。偏好变为 `off` 加换行，重新进入时要求确认启用，选择取消 |
| 再次重启 | 仍为深色且偏好为 `off` 加换行。菜单没有禁用项，连接入口仍可操作，必须先显示启用确认框。取消后仍为 `off` |

使用空的临时 `USERPROFILE`，不创建 `.ssh`。核对默认直接登录表单的主机地址和用户名为空、「登录」按钮可见且禁用。在连接表单中只点「取消」。本场景不验证 OpenSSH、远端 Runner 或网络连通性。

窄屏用 `SetWindowPos` 仅调整已核验的隔离主窗，保留位置、层级和激活状态。按主窗 DPI 和实际客户区宽度验证 `960 ≤ 宽度 < 1180` 个逻辑像素。核对任务按钮的「打开 → 关闭 → 打开」名称、展开时两个图标页签的无障碍名称 TODO 和 AGENTS，以及收起后内容移除。恢复尺寸后核对未发送草稿。三次退出均需原主进程返回 0、该进程窗口消失、回环监听关闭。Job 收尾与正常退出分别检查。

### 正式集成后复测

在干净的 Windows 独立验收树中使用最终集成版本。以下命令从仓库根目录运行，先拒绝已有同名产物。无窗口自检、正式构建和隔离 UIA 验收分别记录。用提交号和本次 EXE 摘要关联同版嵌入资源的构建记录。

```bash
set -euo pipefail
export GOPROXY=off GOSUMDB=off GOWORK=off GOTOOLCHAIN=local QUAIL_LIVE_MAGPIE=0 npm_config_offline=true
unset QH_NATIVE_STARTUP QH_NATIVE_SEED QH_NATIVE_DOM QH_NATIVE_GIT QH_STARTUP_TRACE
git rev-parse HEAD
powershell.exe -NoProfile -NonInteractive -File ./tests/native-settings.ps1 -SelfCheck
test ! -e build/bin/QuailHarness.exe
bash scripts/build-desktop.sh
sha256sum build/bin/QuailHarness.exe
QH_NATIVE_GIT=1 powershell.exe -NoProfile -NonInteractive -File ./tests/native-settings.ps1 -Executable "$(cygpath -aw build/bin/QuailHarness.exe)"
```

有同名 EXE 时换用空的独立验收树，保留原产物。下方 `startup.cjs git` 会构建带离线参数的临时程序，可提前验证夹具。正式集成验收使用 `scripts/build-desktop.sh` 输出的同版程序。

## 用当前源码复测启动和历史切换

从仓库根目录执行。需本机有 Node.js、Git、Go 模块缓存和同版构建的 `dist/`，无需安装额外依赖。传入的资源和 Go 映射必须来自可信的本机源码。各构建的样本数、P50 和 P95 见[实测记录](startup-results.md)。

```bash
# 单工作区和 50 工作区各跑一次，检查测试环境
node tests/native-live/startup.cjs 1
# 每组 20 次冷进程，另做全套双窗与 Git 回归
node tests/native-live/startup.cjs 20
node tests/native-live/startup.cjs git
# 可选第二、第三个参数分别为冻结的资源目录和 Go overlay 文件
node tests/native-live/startup.cjs 1 ./dist ./local-overlay.json
```

脚本禁用 Go 依赖下载和工具链切换，在独立的 `qh-probe-*` 目录用 `desktop_embed`、测试 overlay 和当前 `cmd/qhdesktop` 构建临时程序。脚本复制 `index.html`、`app.js`、`app.css`，验证源文件复制前后和副本三组 SHA-256 一致，输出哈希并嵌入副本。原生设置窗由同一入口提供。测试构建把离线参数直接传给 WebView2，并仅在追踪时向主窗注入被动历史计时器。`git` 模式走常规双窗和 Git 断言。脚本结束时清理临时构建，不读写 `build/bin`。缺少资源、宿主注入点或任一必要事件都会失败。

计时模式支持每组 1 至 20 次。一次运行先用同一 Go 映射构建独立的 `seed.exe`，用本地固定回复和真实 App 创建 SQLite 与 JSONL。两组都含一个临时 Git 工作区和两段各五轮的普通历史，50 工作区组再加 49 个有空会话的本地空闲工作区。每轮交换两组的执行顺序。每个样本从关闭的状态副本启动新进程和空的 WebView2 用户目录，退出后清理。这里没有清空操作系统文件缓存，也没有模拟首次装机。请分开记录不同构建的源码版本、资源哈希和实测结果。

| 输出项 | 测量口径 |
|---|---|
| `process_start` | Windows 进程创建时间为 0 ms，含恢复挂起前的 Job 绑定时间。其余宿主事件参见[启动追踪](../../docs/02-architecture/app-api.md#启动追踪) |
| `window_created`、`window_shown`、`visible` | 窗口对象创建、主窗显示消息、隔离桌面首次枚举到主进程唯一可见的目标 Wails 窗口。用 `visible` 对照 500 ms |
| `first_paint`、`composer_ready`、`interactive` | 宿主收到 React 挂载后双帧回调、输入区可编辑、首页依赖就绪且无阻挡的标记。首绘为绘制机会估计，未采集显示器像素 |
| `input`、`send_enabled`、`home` | UIA 写入并回读草稿、确认「发送」可见且启用。没有发出消息。`home` 取可见、首绘、可操作、实际输入和可发的最晚值，含自动化往返。另列 `uia_find_entry`、`uia_set_value`、`uia_read_value`、`uia_find_send` 的分段耗时 |
| `history_first`、`history_second`、`history_return` | 在列表依次打开 A、B、A。从 UIA 调用 `Invoke` 前计到本 Job 内预期的第五轮回复可见，另核对会话标题。`uia_invoke_*` 和 `uia_wait_*` 分列调用和返回后查找耗时 |
| `dom_first`、`dom_second`、`dom_return` | 同一次点击，在 WebView2 内从捕获点击起算，到标题及末条回复匹配后再经一帧复核。只取三个时长，无网络请求。此口径不含 UIA 传递点击和回读结果的时间 |

每组按最近秩取 P50、P95，20 次对应升序第 10、第 19 项。差值为 50 工作区分位数减单工作区同一分位数。对照首页 1 秒、组间差值 100 ms、首次历史 300 ms、已加载切回 100 ms 时同时保留页内和 UIA 口径。性能目标仅供比较，退出码反映检查是否完成及功能断言是否通过。

计时模式只向主进程传递空设备和专用管道句柄。只解析白名单启动事件，丢弃原始标准错误。空闲时在 `bot_ready`、`interactive` 和 `recovery_done` 检查没有打开工作区引擎、创建 Runner、调用 Git 或报告恢复失败。允许全局 Bot 自有一次数据库打开和迁移，`bot_ready` 时须已发生，恢复完成时只读打开次数至少达到工作区数。`shutdown` 包含历史操作和退出步骤消耗的总时间。

## 隔离和交互断言

`go test` 和 `go vet` 只做无窗口自检。`go run .` 运行验收。缺产物、桌面隔离或 Job 分配失败时直接失败，无默认桌面回退。每个等待阶段最多轮询约 25 秒，超时报告阶段、进程状态和计数。外观菜单的查找、展开状态读取和操作失败时报告对应的 UIA 方法及 HRESULT。获取操作接口时即使返回 `S_OK`，空接口也会单独报错。日志不记录地址、凭据、窗口标题或配置内容。

- `CreateDesktopW` 创建随机命名的非输入桌面。仅将 helper 的调用线程绑定到该桌面，明确指定子进程 `STARTUPINFO.Desktop`。不切换输入桌面，不发送全局键鼠事件。挂起创建后先加入关闭即终止的 Job，再恢复执行。
- 创建随机临时根目录时直接传入仅当前用户可访问、向子目录和文件继承的受保护 DACL。读取偏好前核对临时根、状态目录、设置目录以及已有偏好文件的所有者、授权项和文件类型，拒绝重解析点。启动目录、状态、用户环境目录和 `-webview-data` 都指向本次临时目录。子进程只接收白名单环境。使用演示模型，不发送消息，不连接提供商。Wails v3.1.0 加载器会清空 WebView2 额外参数和用户目录环境变量，不能依赖这些参数阻断运行时后台流量。需要系统级断网保证时应在已有断网环境执行。
- 无需 CDP 或专用构建。通过 Windows TCP 表确认主进程在 Job 内且只有一个 IPv4 回环监听，检查临时配置目录及同一 Job 中的 WebView2 进程。helper 不连接端口。
- 核对私有桌面中主进程的 Wails 顶层窗口类、标题和 HWND。仅在这些窗口的 UIA 子树里按控件 ID 写入未发送草稿并点击设置。检查设置窗没有输入区，`appearance` 按钮的无障碍名称为“外观：浅色”。再次点击设置后检查原有两个 HWND 和原控件引用仍有效。
- 对主窗和设置窗分别读取三个可见窗口按钮的 UIA 边界，检查从左到右为最小化、最大化、关闭。通过 UIA 调用中央按钮两次，每次等待 Win32 `IsZoomed` 和中央按钮的名称同步切换。窗口最大化后中央按钮应为“还原窗口”，还原后应为“最大化窗口”。检查主窗草稿保留。此步骤不点击最小化或关闭按钮。
- WebView2 将 `appearance` 暴露为支持 `ExpandCollapse` 的弹出菜单按钮。核对原按钮状态为 `Collapsed`，调用一次 `Expand`，等待同一按钮报告 `Expanded`。弹层由 Portal 挂在触发器外，在同一设置窗下查找名为“外观”的 `menu`，读取它的动态 `AutomationId`。
- 仅在该菜单内查找名为“深色”的 `menuitemradio`，对该选项调用一次 `Invoke`。核对元素属于本 Job、可见、启用且边界非空。找不到匹配项、操作接口不可用或调用失败时验收失败。轮询只读状态，不重试点击，不发送按键或鼠标事件。
- 选中后验证原按钮恢复 `Collapsed` 且名称为“外观：深色”，按原菜单 ID 确认弹层已从设置窗的 UIA 子树移除。只有查询成功且结果为空才算移除。切换期间持续核对原来的两个 HWND。独立核对主窗草稿内容未变，文字的 UIA 前景色从 `#191919` 切换为 `#f0f1f3`。
- 向设置窗发送 `WM_CLOSE`，验证主窗和草稿保留。重新打开设置核对原 HWND、深色按钮名称以及主窗草稿和深色前景色。
- 设置窗遮挡主窗时向主窗发送 `WM_CLOSE`。取消退出后，通过 UIA 最小化主窗并用 `IsIconic` 确认，再连续发送两次 `WM_CLOSE`。两次都核对原主窗位于设置窗前且未最小化，退出确认框的「取消」按钮位于主窗 UIA 子树，且未新增系统窗口。取消后检查双窗及草稿保留。最后通过标题栏关闭按钮打开同一确认框，选择「退出」，验证设置窗回应保存请求后主进程以零退出、工作台端口停止监听、窗口关闭，清理 Job 及临时目录。
- 可见性由 Win32 可见状态、UIA 可见性和控件边界判断。这里不验证用户桌面前台焦点、物理输入、屏幕像素或 DOM 计算样式。若控件与主题色约定变化，应核对失败阶段，勿切回用户桌面重试。强制杀死 helper 时 Job 自动清理进程，临时目录可能残留。
