# 桌面 UI 迁移验收记录

本次验收依据[设计规范](ui-design.md)和[组件包清单](../../packages/ui/README.md)检查桌面 UI。开发环境为 Windows、Node 24 和 React 19。浏览器检查在本机 Chrome 中完成。

## 子 Agent 与工具回执

先运行 `npm run build`、`npm run test:ui` 和 `node tests/phase3-workbench.cjs`。最后一个脚本包括 TODO 和 AGENTS 分页、键盘选择、窄栏、停止和续聊、主草稿与子任务问答隔离，以及模拟 SSH 操作。浏览器用例串行运行。

在本机 Chrome 上验证前端和 Go 宿主的实际交互时，设置 `QH_WORKBENCH_LIVE=1`，运行 `go test -count=1 -run '^TestAgentContinuationLive$' ./internal/workbench`。测试使用临时工作区、独立数据目录和离线模型，只有本机回环服务接收请求。

| 操作 | 验收条件 |
| --- | --- |
| 切换 TODO 和 AGENTS，打开子任务 | 顶栏分隔线与会话区同高同色，切换时保持连续。图标保留无障碍名称，选中项为浅灰底，无单独的下划线和计数。无内容或清单清空后页面留白。停止按钮在子任务输入区，顶部没有第二个停止按钮 |
| 从输入区停止子任务，等待主任务结束，再向原子任务发送消息 | 新实例收到原目标和本次消息，已停止记录不被覆盖。主对话中没有子任务的私信和回答 |
| 停止后重启并续聊 | `TestAgentContinuationIdleRestart` 和 `TestAgentContinuationReceiptsAndPolicy` 校验新任务归属、授权和重复请求回执 |
| 执行失败命令并回读日志 | `TestAppLocalNoisyFailureReachesModel` 核对退出码、标准错误、回执分页和完整日志 |
| 结果未知后续聊 | `TestMessagesKeepInterruptedToolTurnOnContinue` 校验模型只收到待核实的工具状态，不重复执行原命令 |

## 会话管理验证

Windows、Go 1.27.3、Node 24.20.0、本机 Chrome 与 Wails WebView2。使用临时工作区和离线模型，删除测试只操作测试数据。

| 检查 | 实测结果 |
| --- | --- |
| `GOMAXPROCS=4 go test ./...` | Go 全仓通过。此前并行运行时 `TestFailedTurnsContinueInOrder/restart` 两次触发 12 秒超时。该用例单独复跑和 App 全包串行复跑均通过，未修改重试次数或测试时限 |
| `QH_WORKBENCH_LIVE=1 go test -count=1 -run '^TestWorkbenchLive$' ./internal/workbench` | 本机 Chrome 连接真实 Go 宿主，通过临时项目的直接删除、运行中取消与停止后删除等流程 |
| `TestSessionHistoryIsolation`、`TestHistoryOnlyIdleSessionDeletable` | 当前工具不可用的会话只读，空闲时仍可删除。运行头损坏时保护该会话，其他会话仍可正常打开 |
| `TestDesktopSessionHistoryLevels`、`TestDeleteReadOnlyWorkspaceTargets` | 只读会话改名后仍禁止发送，旧预览跳过该项。跨工作区选择相同 ID，离线项保留，其他项单独回报结果。重复确认返回原回执 |
| `TestManualTitleBeforeFirstSend`、`TestAutoTitleLateResult`、`TestRenameSessionChecksScopeAndVersion` | 覆盖首次发送前手动命名、保留临时名称、迟到的自动结果、越权请求与版本冲突 |
| `npm run build`、`npm run test:ui`、`node tests/phase3-workbench.cjs` | 右键和 `Shift+F10` 打开三项菜单，方向键和 `Esc` 管理焦点。检查行内改名、空白拒绝、冲突保留输入、搜索与当前标题、跨项目选择、只读单删和批删、旧页迟到以及草稿隔离 |
| `node tests/native-live/startup.cjs git`、`node tests/native-live/startup.cjs 1` | 隔离桌面验证窄屏任务面板、设置与重启。单工作区和 50 工作区分别通过 UI Automation 切换两段历史，再返回第一段。会话行保留默认打开动作 |

另在临时构建中向 WebView2 测试页派发 `contextmenu` 和键盘 DOM 事件，核对菜单焦点、重命名、选择模式退出、单删、跨项目批删及保留当前草稿。该检查使用模拟输入，未操作用户桌面的物理键鼠。原生启动脚本默认只运行原有 UI Automation 流程。

浏览器截图可在运行 `node tests/phase3-workbench.cjs` 前分别设置 `QH_SESSION_SCREEN`、`QH_TODO_SCREEN`、`QH_AGENT_SCREEN` 输出路径。本次保存在本机 `.react-check/` 的 `session-menu.png`、`session-todo.png`、`session-agent.png` 和 `session-agent.png.failed.png`。

## 主子 Agent 协作验证

Windows、Go 1.27.3、Node 24.20.0、React 19 和本机 Chrome。测试使用临时 SQLite 目录、本机模拟提供商和 Playwright 模拟宿主。未连接外部模型服务，未在原生 Wails 窗口手动复核。

| 验证 | 结果 |
| --- | --- |
| `TestLifecycle*`、`TestAgentProgressWakesCollectingParent` | 验证三项并发下的部分完成通知、单实例终态、等待游标、恢复去重、进度唤醒、发送拒绝与并发名额释放 |
| `TestAgentModelDispatch` | 两家本机 HTTP 服务分别核对请求模型与授权头。固定角色使用指定模型，运行中换模后新派发的跟随角色使用新模型。禁用或删除绑定后拒绝派发 |
| `TestAgentConversationDeliveryAndIsolation` | 用户、父任务和子任务三种消息来源清晰。重开数据库及按游标续读保持消息 ID 和顺序，另一同角色任务看不到正文 |
| `npm run build`、`npm run test:ui` | 桌面与浏览器共用前端通过构建、组件及历史增量回归 |
| `node tests/phase3-workbench.cjs` | 主区与侧栏共用子对话。核对切换同级、发送失败保留正文、增量续读、停止、续聊、放大、返回主对话和窄屏布局。可设置 `QH_AGENT_SCREEN` 保存子对话截图。联跑 TODO 和 SSH 工作台测试 |

## 验证结果

| 检查 | 结果与观察 |
| --- | --- |
| 构建 | `npm run build` 完成独立 ESM、声明文件及 CSS、桌面离线产物和展示页构建 |
| 展示页 | `npm run test:ui` 检查 42 个示例，1320 px 浅色、380 px 深色可加载，主区无横向溢出。42 段默认 TSX 示例均使用公开类型检查通过 |
| 组件用法 | 参数式和组合式 Select 都能搜索、用方向键跳过禁用项、Enter 确认、Esc 关闭并恢复焦点。折叠后保留子项文字，隐藏区不可聚焦 |
| 进阶控件 | 通过日期闰日、禁用和逆序检查，树形半选和键盘操作，上传超限、取消、重试、模拟失败，表格跨页选择、筛选、排序和列宽，颜色非法输入、取消和透明度检查 |
| 主题 | 通过三档按钮高度、自定义强调色、系统配色切换、草稿与密度持久化检查。独立示例确认浅色根容器内的深色弹窗和菜单继承局部主题 |
| 独立安装 | `node .react-check/consumer.cjs` 在无 Tailwind 配置的独立示例安装 npm 本地包。按钮可点击、禁用与取得 ref，宿主按钮保持原状。按需引入按钮的 JavaScript 未包含进阶组件。嵌套菜单关闭只影响最上层，选择回调触发一次 |
| 桌面回归 | 对照工作台、项目导航、设置页的宽窄屏布局，业务层通过 `@quail/ui` 公共入口引用控件 |

## 复现

安装依赖和 Chrome 后在仓库根目录执行。独立安装检查使用离线 npm 缓存，需要先成功安装过依赖。

```powershell
npm install
npm run build
npm run test:ui
node .react-check/consumer.cjs
foreach ($suite in 'flows','keyboard','chooseModel','windows','panels','scrollbar','motion','discovery','layout') {
  node ".react-check/$suite.cjs"
  if ($LASTEXITCODE -ne 0) { throw "$suite failed" }
}
```

- `flows` 覆盖工作台、Quail Bot、项目搜索与新建会话、提供商、子 Agent、执行环境离线预览，以及访问模式并入对话、隐藏记忆入口和禁用外部消息渠道。
- `keyboard`、`chooseModel` 和 `discovery` 覆盖键盘、模型分组去重、默认模型持久化、获取模型及协议模拟。
- `windows`、`panels`、`scrollbar`、`motion` 和 `layout` 覆盖窗口导航、草稿、滑块、侧栏动效、减少动效、断点与设置字号。
- `panels` 另检查左右拖动、键盘调整、两侧和对话区最小宽度、双击复位、折叠、重新加载及窄窗覆盖布局。组件展示页验证 `ResizablePanel` 的可访问名称、宽度值与实际尺寸。

## 思考流、会话控制和 Windows 命令环境

先执行 `npm run build`。`node tests/phase3-workbench.cjs` 使用模拟宿主覆盖延迟加载、版本冲突、权限与历史全文。三组桌面集成测试需安装 Chrome，在本机回环地址连接离线模拟提供商。

模拟宿主用例检查项目行悬停高亮、移除计数和占位符、会话标识与删除按钮互斥，以及停止或部分完成时输入框上方无多余提示。右栏分别核对子 Agent 未结束的数量、总数和 TODO 进度。

子 Agent 用例检查主区和侧栏打开详情、同级切换、各任务与主会话草稿隔离、工具归属、追加指令、停止确认、续聊和报告。核对详情顶部没有重复状态。主、子 Agent 运行中输入为空时显示停止，有内容时显示发送。正在停止时不可重复操作，停止后空白不能发送，获准续聊后发送新消息进入新一轮。

思考预览检查累计替换、手动折叠、重试撤回、失效轮次清除、断线续读、持久记录去重和跨任务隔离。收起侧栏时断开订阅，重新展开时保留草稿并恢复预览，从侧栏放大到主区时沿用现有订阅。连续两次 409 只自动重读一次详情，403 后清除详情和预览。执行 `go test ./internal/workbench -run '^TestAgent(Control|ReasoningWatch)'` 可用离线模型验证订阅归属、控制边界、检查点、Bot 接手和报告交付。

执行环境的模拟宿主用例检查自动发现、重新检测、长路径窄窗换行、目录和变量增删、敏感名称拦截、自动快照与单文件上限。检查手动添加与撤销可信目录、单文件弹窗、会话授权列表和超时后继续。并发设置检查开关、两种上限及重新载入后的值。操作过程检查排队到运行的刷新、并行组号、长期服务改动归属提示、快照降级与沙箱提示，确保命令退出状态单独显示。`TestSettingsLive` 通过真实宿主检测工具并验证变量、缓存模式、工作区并发上限和文件上限在重启后保留。

在本仓库根目录使用本机 Go、npm 和 Windows PowerShell 7 验证命令时，可选用下列独立测试。测试使用临时工作台数据与测试审批，不读取现有会话或联系模型。单次审批用例只允许在空目录内执行两个版本查询。设置 `QH_LIVE_TOOL_ROOT` 后还会在指定目录检查程序版本和 Go 环境。仅对本仓库设置 `QH_LIVE_TOOL_BUILD=1`，它会运行 `go test ./core/prompt` 和 `npm run build`，重新生成前端产物。

```powershell
$env:QH_LIVE_TOOL_ROOT = (Get-Location).Path
$env:QH_LIVE_TOOL_BUILD = '1'
go test -tags live -count=1 ./app ./internal/workbench -run '^Test(LiveDevelopmentTools|LiveToolApproval)$' -v
```

```powershell
$env:QH_INTERACTION_LIVE='1'
$env:QH_WORKBENCH_LIVE='1'
$env:QH_SETTINGS_LIVE='1'
go test -count=1 ./internal/workbench -run '^Test(DesktopInteractionLive|WorkbenchLive|SettingsLive|AgentContinuationLive)$' -v
```

真实环境测试单独启用。Magpie 测试通过本机 3425 端口发现 `auto/deepseek-v4.1-flash`，每个用例仅在独立的临时环境发送一道数学题，会产生模型用量。浏览器记录思考是否先于回答出现、更新次数、自动折叠和重新打开后的内容一致性，不打印模型回复。WSL 测试使用默认发行版，检查工作目录、中文路径、退出码和停止后子进程是否继续写临时文件。

`TestLiveMagpieKimiFirstMessage` 使用同一网关的 `auto/kimi-k3.2-flash`，将临时会话的上下文窗口与最大输出都设为 1,048,576，推理强度选 `high`。它从空的只读项目发送 `1`，检查工作台收到非空回复，记录状态和字符数。该用例也会产生真实模型用量。

```powershell
$env:QUAIL_LIVE_MAGPIE='1'
go test -tags live -count=1 ./internal/workbench -run '^TestLiveMagpieKimiFirstMessage$' -v
go test -tags live -count=1 ./internal/workbench -run '^TestLiveMagpie(Project)?Reasoning$' -v
$env:QUAIL_LIVE_WSL='1'
go test -tags live -count=1 ./runner/local -run '^TestLiveWindowsWSL(Stop)?$' -v
```

### 系统缓存与并行执行实测

需要本机已经缓存当前项目依赖。在项目根目录执行以下测试，使用临时工作台和两个本机工作区。脚本模型发起两条独立的工具调用，模拟审批模型逐条允许。实际执行系统 Go 和 npm，比较两个工作区的缓存目录与系统终端并在禁止下载时构建。检查两个进程的运行区间有重叠、退出码均为零。

```powershell
$env:QH_LIVE_TOOL_ROOT = (Get-Location).Path
go test -tags live -count=1 ./app/workbench -run '^TestLiveSystemCachesAndParallelGo

展示页仅在本地模拟上传。接入方需要通过 request 提供实际传输逻辑。

本次验收使用 React 19 和 Chrome，尚未覆盖 Wails 原生宿主、其他浏览器和读屏软件。本次验收未对所有自定义配色进行无障碍认证。组件包尚未发布至 npm。
 -v
go test -tags live -count=1 ./runner/local -run '^TestLiveTrustedSDKRead

展示页仅在本地模拟上传。接入方需要通过 request 提供实际传输逻辑。

本次验收使用 React 19 和 Chrome，尚未覆盖 Wails 原生宿主、其他浏览器和读屏软件。本次验收未对所有自定义配色进行无障碍认证。组件包尚未发布至 npm。
 -v
```

第二条使用 Go 可执行文件的临时副本与目录标记，验证 Windows 受限令牌下的读取、授权与撤销，不修改系统 SDK。

## 边界

展示页仅在本地模拟上传。接入方需要通过 request 提供实际传输逻辑。

本次验收使用 React 19 和 Chrome，尚未覆盖 Wails 原生宿主、其他浏览器和读屏软件。本次验收未对所有自定义配色进行无障碍认证。组件包尚未发布至 npm。
