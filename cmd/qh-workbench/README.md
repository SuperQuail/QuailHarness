# 浏览器工作台

从仓库根目录执行 [首次构建](../../docs/development.md#首次运行)中的依赖安装和前端构建步骤，再运行 `go run ./cmd/qh-workbench -demo`。宿主会打开默认浏览器。去掉 `-demo` 后，可[配置真实模型](../../docs/guide/models.md)。

关闭网页只断开订阅，按 Ctrl+C 停止宿主。启动链接含本次访问令牌，请勿分享。需要系统文件夹选择器或独立设置窗时，使用 [Windows 桌面端](../qhdesktop/README.md)。

## 启动选项

| 参数 | 用途 |
| --- | --- |
| `-dist` | 指向可信的前端构建，默认使用 `dist` |
| `-data` | 单独存放状态，与项目目录分开。桌面端运行时请使用另一个状态目录 |
| `-demo` | 使用离线模型，工具仍会访问真实工作区 |
| `-write` | 从默认只读提高到工作区读写，可使用沙箱终端 |
| `-auto-approve`、`-full-access` | 任选其一，提高本地会话可选择的[访问模式](../../docs/guide/workbench.md#访问模式)上限 |
| `-ssh` | 允许用户显式连接 [SSH 工作区](../../docs/guide/ssh.md) |

可信启动器可以同时设置 `QH_MODEL` 和 `QH_API_KEY` 提供备用对话模型。自定义 `QH_ENDPOINT` 时使用不含查询串或凭据的 HTTPS 基址。已配置的默认模型优先。
