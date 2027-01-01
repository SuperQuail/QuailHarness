# QuailHarness

QuailHarness 是编程 Agent 工作台。你可以在多个项目之间切换，选择对话模型，审批工具调用，或把任务委派给子 Agent。Windows 桌面端和浏览器入口共用同一个工作台。

## 在 Windows 上使用

版本发布后，从 [Releases](https://github.com/SuperQuail/QuailHarness/releases) 下载 `QuailHarness-windows-amd64-setup.exe`。可用 PowerShell 的 `Get-FileHash .\QuailHarness-windows-amd64-setup.exe` 与同一版本的 `checksums.txt` 核对 SHA-256。

安装包适用于 Windows x64，需要 [WebView2 运行时](https://developer.microsoft.com/microsoft-edge/webview2/)。安装完成后从开始菜单打开 QuailHarness，在「设置 → 提供商」中添加模型。更新或卸载前请退出应用。卸载会保留会话、设置和项目文件。

## 从源码构建

准备 Git for Windows、Go 1.26 或更高版本、Node.js 24、npm 和 [NSIS 3](https://nsis.sourceforge.io/Download)。在仓库根目录运行以下命令。

```powershell
npm ci
go mod download
npm run build:installer
```

程序和安装包位于 `build/bin/`。仅构建桌面程序可运行 `scripts\build-desktop.bat --no-pause`。安装包版本默认取自根目录的 `package.json`，本地预演首版可用 `npm run build:installer -- -Version 0.1.0`。

只想体验工作台时，运行 `npm run build`，再运行 `go run ./cmd/qhdesktop -demo`。演示模型离线运行，工作区文件操作仍会生效。

## 验证和发布

项目用 [QuailEgg](https://github.com/SuperQuail/QuailEgg) 管理版本。首次克隆后在仓库根目录安装工具和提交钩子。`qegg verify` 会依次执行前端构建、Go 测试和 UI 测试，需要先安装 npm 依赖和 Chrome。

```powershell
go install github.com/SuperQuail/QuailEgg/cmd/qegg@v0.15.0
qegg init --no-input --no-add-packages --no-workflows
qegg check
qegg plan
qegg verify
```

修改 [发布范围](.quailegg.toml) 内的文件时，将代码和一条 `.changes/` 记录一起提交。先暂存代码，再按改动选择 `patch`、`minor` 或 `major`。例如，修复问题时可使用以下命令。

```powershell
qegg commit -m "fix(desktop): restore the main window" --body "从任务栏重新打开应用时恢复主窗口。" --packages go@github.com/superquail/quailharness:patch
```

Go 模块和三个私有 npm 包共用版本。无标签时从 `0.0.0` 起算。推送含发布记录的提交到 `main` 后，GitHub Actions 创建或更新 `release` 分支的发布 PR。仓库需要允许 Actions 创建 PR。合并发布 PR 后，QuailEgg 构建安装包，创建版本标签和 GitHub Release。

现阶段仅发布 Windows x64 NSIS 安装包和 SHA-256 校验和。所有包都关闭了注册表发布。

修改发布工作流时，先编辑 `.quailegg.toml`，再运行 `qegg --lang zh init --no-input --force --no-add-packages --qegg-version v0.15.0` 重新生成工作流。

[桌面构建与安装测试](cmd/qhdesktop/README.md) · [试用指南](docs/02-architecture/phase-3-usage.md) · [文档目录](docs/README.md)
