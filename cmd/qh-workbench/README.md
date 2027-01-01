# 本机工作台

在包含第三批 React 工作台和各 Go 服务的集成分支根目录运行。需要 Go 1.26 或更新版本，以及本机已经安装的前端构建依赖。构建目录必须可信，不能选择待检查项目提供的网页。

```sh
export GOPROXY=off GOTOOLCHAIN=local QUAIL_LIVE_MAGPIE=0
npm run build
go run ./cmd/qh-workbench -demo
```

启动后自动打开默认浏览器，按 Ctrl+C 停止宿主。关闭页面或切换会话只会断开订阅。入口仅监听 `127.0.0.1` 随机端口，令牌随 `#workbench/` 片段交给浏览器。不要复制地址、截图地址栏或记录启动参数。测试可用 `workbench.Serve(ctx, workbench.Options{DataDir: dir, Dist: dist, Demo: true}, launch)` 接收地址，`launch` 应及时返回。宿主不会将地址打印到终端。

`-dist` 默认读取 `dist` 的 `index.html`、`app.js` 和 `app.css`。`-data` 默认位于用户配置目录的 `QuailHarness/workbench`，可指定专用空目录。该目录仅供当前用户使用，不能与工作区重叠，同一时间仅允许一个 Manager。会话、工具结果、Bot 历史和检查点会落盘，请勿在聊天或终端输入凭据。

## 离线试用

1. 通过工作台打开两个本机测试目录，分别命名为 `alpha` 和 `beta`。第二个目录可在同一项目下添加。直接新建会话并发送消息，离线模型调用真实 `list_dir` 并流式返回工具结果。
2. 回到全局 Bot。不选目标输入“你好”获得离线说明，选择一个目标输入“检查目录”会新开任务。也可一次发送以下两行。输入“进度”查看实际状态。

   ```text
   @alpha 检查文件
   @beta 检查目录
   ```

3. 在派发项接手后，运行中追加使用带版本的 `runControl`，空闲时可直接发送。删除会话先预览并勾选，确认只能由用户在页面发起。宿主重启或十分钟后需重新预览。

默认权限只读。需要写入工具和用户终端时显式添加 `-write`，终端使用 Runner 的工作区沙箱，Windows 使用 PowerShell，其他目标使用 sh。缺少沙箱或需要越界权限时拒绝启动。终端作业受五分钟时限约束。`-demo` 只替换模型，工具仍操作实际文件。

SSH 默认禁用。添加 `-ssh` 启动后，可[直接登录或选择 OpenSSH 别名](../../docs/02-architecture/phase-3-usage.md#ssh)。需要密码时会单独弹窗，工作台不会保存密码。打开 Linux 目录需要远端已部署兼容的用户级 Runner。重启后需手动重连远端。离线测试不要启用 SSH。

## 真实模型

模型供应商与默认模型保存在状态目录的设置中，由工作台的“设置 · 模型”页配置。首次启动不需要任何环境变量：没有配置模型时仍可浏览项目、工作区和设置页，新建会话、Bot 聊天和派发会明确提示尚未配置模型。运行 `go run ./cmd/qh-workbench`。仅在允许向所选供应商发送对话、目录信息和工具结果时保存并启用它。

可信启动器仍可注入 `QH_MODEL` 和 `QH_API_KEY` 作为兜底模型，使用 OpenAI Chat Completions。兼容服务可设置 `QH_ENDPOINT` 为 HTTPS API 基址，不含查询串、账号或密钥。省略时使用 OpenAI 默认端点。宿主进程先移除 `QH_API_KEY`，再启动 Git、SSH、终端和浏览器；凭据不写入响应、日志或子进程环境。`-demo` 始终使用离线模型，不会调用已保存的付费供应商。请为演示和实际使用指定不同的专用状态目录以隔离历史。

保存默认模型后，Bot、新建的普通会话和新的派发立即使用新模型，无需重启；已经存在的会话和正在运行的任务保留各自固定的模型和供应商。保存时若版本已过期会返回 `409` 并提示重新载入，界面不得覆盖其他窗口的修改。

## 本机验证

```sh
GOPROXY=off GOTOOLCHAIN=local QUAIL_LIVE_MAGPIE=0 go test ./internal/workbench ./cmd/qh-workbench
```

测试使用临时目录和本机回环。`POST /api/workbench` 需要精确同源 Origin、Bearer 令牌和 `application/json`，请求体上限 1 MiB。`watch` 返回 NDJSON。项目操作 `renameProject` 和 `setDefault` 分别携带 `projectID`、当前项目 `version` 以及 `name` 或 `workspaceID`。

## 宿主接口

- `workbench.Options.Assets` 接受实现 `fs.FS` 的可信构建（`index.html`、`app.js`、`app.css`）。非空时直接使用，不再读取磁盘；为空时读取 `-dist` 目录。
- `workbench.Options.Window` 是原生窗口回调。为 `nil` 时（浏览器启动）任何窗口请求都被拒绝。
- `op=window` 携带 `action` 与 `section`。动作白名单为 `main.close`、`main.minimize`、`main.maximize`、`main.drag`、`settings.open`、`settings.close`、`settings.minimize`、`settings.maximize`、`settings.drag`。`section` 取值 `general`、`context`、`model`、`voice`、`agent`、`perm`、`platform`、`memory`；`settings.open` 必须给出，`main.*` 不允许携带。回调失败只返回固定原因，窗口地址不会回到页面。
- `op=settingsGet` 返回 `{version, document, configured, maxPermission, demo, model, projects}`。`configured` 只列出已保存凭据的供应商 ID，凭据本身不出现在任何响应中。`maxPermission` 是本次启动允许的上限，由 `-write` 决定，任何请求都不能提升。
- `op=settingsSave` 携带 `version`、`document` 和可选的 `secrets`，返回与 `settingsGet` 相同的结构。版本过期返回 `409`，需要重新载入后再保存。未知字段在任意层级都会被拒绝。
- `op=settingsDiscover` 携带 `providerID`、`protocol`、`url` 和可选的 `secret`，返回 `{models}`。失败只返回固定原因，不回显地址或凭据。
