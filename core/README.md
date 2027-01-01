# 独立使用 Core

适合已有消息存储和权限管理的应用。导入 `github.com/superquail/quailharness/core` 即可，无需启动工作台。

1. 校验当前用户对会话的访问权，取出按顺序排列的历史和适用的摘要。
2. 提供模型、新消息和获准的工具，运行一轮。等待模型和工具时释放存储事务。
3. 核对历史版本，保存返回的完整历史。不要用压缩后的模型输入覆盖原始消息。

从仓库根目录运行 `go test -run '^ExampleRunTurn$' -v ./core`。对应的[可运行示例](turn_test.go)也覆盖分叉、工具回执和中断后继续执行。

[Core 设计](../docs/core.md) · [提示词](prompt/) · [通用工具集](toolset/) · [交给 App 托管](../app/README.md)
