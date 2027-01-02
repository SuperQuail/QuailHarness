# 开发与验证

从仓库根目录运行命令。Windows 10/11 上准备 Git for Windows、Go 1.26 或更高版本、Node.js 24 和 npm。浏览器测试使用本机 Chrome。桌面窗口需要 WebView2。

## 首次运行

```powershell
npm ci
go mod download
npm run build
go run ./cmd/qhdesktop -demo
```

也可运行 `go run ./cmd/qh-workbench -demo` 用浏览器打开工作台。演示模型离线运行，工具仍会访问真实文件。请先使用临时项目。单独查看组件用 `npm run playground`。

## 常规检查

| 改动 | 命令 | 检查内容 |
| --- | --- | --- |
| 文档 | `npm run test:docs` | 目录、文件名大小写、相对链接和章节锚点 |
| Go | `go test ./...` | 主模块的离线回归。独立原生测试另行运行 |
| 前端 | `npm run build` | 组件库、类型、工作台和展示页 |
| 界面交互 | `npm run test:ui` | 构建后检查组件、窗口、启动、增量更新、上下文与文件引用 |
| 发布范围 | `qegg check`、`qegg plan` | 核对变更记录和共享版本 |

`qegg verify` 依次运行前端构建、Go 测试和 UI 测试。文档检查单独执行。设置 `QH_UI_TRANSIENT=1` 可避免常规 UI 测试保存截图。

## Core 与 App

- 改动上下文压缩、溢出或工具回填时，运行 `go test -count=1 -run '^TestTurnLoopParity$' -v ./app`，核对独立与托管路径的模型请求和工具执行次数。
- 改动工具注册时，运行 `go test -count=1 ./core/toolset ./app/toolset ./app`，核对工具可见范围、授权和实际副作用。
- 改动 [Ent 定义](../app/internal/store/ent/schema/)后，执行 `go generate ./app/internal/store/ent`，再运行 `go test -count=1 ./app/internal/store/ent/migrate`。测试对照定义与生成结果，并在 SQLite 连续迁移两次后核对实际结构。

## 界面与宿主

先构建前端，再在仓库根目录使用 Node.js 运行相关脚本。浏览器检查建议串行执行。

| 范围 | 脚本 |
| --- | --- |
| 会话、派发、TODO、子 Agent、模拟 SSH | `node tests/hosted-workbench.cjs` |
| 提供商与模型 | `node tests/models-dev.cjs`、`node tests/model-editor.cjs`、`node tests/ui/chooseModel.cjs` |
| 审批与回退冲突 | `node tests/workspace-approval.cjs`、`node tests/rollback-conflict.cjs` |
| 语音 | `node tests/speech-adapters.cjs` |
| 面板、滚动与动效 | `node tests/ui/panels.cjs`、`node tests/ui/scrollbar.cjs`、`node tests/ui/motion.cjs` |
| 组件包与开发入口 | `node tests/ui/consumer.cjs`、`node tests/ui/dev.mjs` |

在单独的 PowerShell 会话中启用本机联调。Chrome 会连接 Go 宿主，使用临时工作区和模拟服务。检查输出，确认四个用例均已运行。

```powershell
$env:QH_WORKBENCH_LIVE = '1'
$env:QH_INTERACTION_LIVE = '1'
$env:QH_SETTINGS_LIVE = '1'
go test -count=1 -v -timeout 15m -run '^Test(AgentContinuation|DesktopInteraction|Settings|Workbench)Live$' ./internal/workbench
```

## Windows 安装包

1. 运行 `.\tests\native-settings.ps1 -SelfCheck` 检查独立原生测试模块。
2. 安装 NSIS 3 后执行 `npm run build:installer`。产物会更新到 `build/bin/`。需要保留原文件时请使用独立工作副本。
3. 用 `.\tests\native-settings.ps1` 在隔离桌面验证双窗、重启和退出。设置 `QH_NATIVE_GIT=1` 可加测 Git 工作区。
4. 在未安装 QuailHarness 的测试账号下执行 `.\tests\installer-windows.ps1`，核对静默安装、文件锁、覆盖安装与卸载。

[桌面构建](../cmd/qhdesktop/README.md) · [隔离桌面测试](../tests/native-live/README.md) · [QuailEgg 发布流程](../README.md#验证和发布)

## 发布工作流维护

推送到 `main` 时，只有命中 [qegg-release.yml](../.github/workflows/qegg-release.yml) 中 `paths` 的改动会触发发布流程。也可在 Actions 中选择 `main` 手动运行 **QuailEgg Release**。两种入口都在 Ubuntu 上执行 `qegg check`，再按 `qegg plan --json` 的 `phase` 分流。

| 阶段 | 操作 |
| --- | --- |
| `none` | 无待发布内容，结束运行。 |
| `version` | 执行 `qegg release --yes --skip-verify`，创建或更新发布 PR。跳过应用依赖安装、构建和测试。 |
| `publish` | 在 Windows 上检出合入 `.quailegg/release.json` 的提交，安装依赖并执行 `qegg verify`。通过后准备 NSIS，执行 `qegg release --yes`，构建并发布 Windows x64 安装包和 SHA-256 校验文件。 |

QuailEgg v0.15.0 只在准备版本时自动执行 `[verify]`，因此发布作业显式运行验证。验证失败会阻止打标签和发布。合并前需要完整检查时，可在本地运行 `qegg verify`。

在 [`.quailegg.toml`](../.quailegg.toml) 中维护验证命令和安装包配置。`[release.workflow]` 使用 `mode = "external"`，直接编辑 `qegg-release.yml`。以下命令重新生成 PR 检查、PR 评论和状态工作流，保留发布工作流。升级 QuailEgg 时同步更新命令和发布工作流中的 `QEGG_CLI_VERSION`。

```powershell
qegg --lang en init --no-input --force --no-hook --no-add-packages --qegg-version v0.15.0
```

## 启动追踪

需要定位启动耗时时，启动前设置 `QH_STARTUP_TRACE=1`。仅提取标记行的事件、相对耗时和计数，避免保存启动地址、令牌或原始日志。分别记录窗口可见、输入可用和实际交互，区分首屏、主动翻页与完整历史。

复测时记录当前版本和环境。以下资料是首次发布前的历史样本，模拟链路和实机结果分开使用。

[分层验收与实机清单](../tests/records/acceptance.md) · [启动基线](../tests/records/startup-baseline.md) · [同样本对照](../tests/records/startup-comparison.md) · [原生窗口采样](../tests/native-live/startup-results.md)
