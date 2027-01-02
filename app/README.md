# 使用 App 托管会话

App 在 [Core](../core/README.md) 上提供会话、任务、审批和持久化。已有自己的聊天记录时，可以只接入需要的部分。

## 从可运行示例开始

在仓库根目录执行 `go test -run '^Example' -v ./app`。在[示例文件](example_test.go)中按需求选择入口。

| 需求 | 示例 |
| --- | --- |
| 发送第一条消息、继续会话 | `ExampleNew`、`ExampleSession_Chat` |
| 防止重复受理同一请求 | `ExampleKey` |
| 接入自己的历史或多个模型 | `ExampleWithHistory`、`ExampleWithModels` |
| 使用工具和执行器 | `ExampleNew_tools`、`ExampleWithRunner` |

## 选择运行方式

临时体验用内存即可。需要重启后继续时，给应用分配独立的本地数据目录。已有存储服务时，由宿主管理连接、用户身份与访问权。持久化示例见[重启与请求去重测试](persistent_host_test.go)。

需要管理多个目录时使用[工作区管理器](workbench/README.md)。需要跨项目派发时接入 [Bot](bot/README.md)。审批、预算和任务归属始终由 App 核对。

[App 设计](../docs/app.md) · [工具集](toolset/) · [本地执行器](../runner/local/README.md) · [开发与验证](../docs/development.md)
