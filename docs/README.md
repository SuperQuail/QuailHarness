# QuailHarness 文档

[安装 Windows 版](../README.md#在-windows-上使用) · [从源码运行](../README.md#离线体验) · [路线图](roadmap.md)

## 使用工作台

| 我想做什么 | 从这里开始 |
| --- | --- |
| 配好第一个模型，或用语音输入 | [提供商与模型](guide/models.md) · [语音识别](guide/models.md#语音输入) |
| 打开项目，发送任务，找回改动 | [工作台指南](guide/workbench.md) · [访问模式](guide/workbench.md#访问模式) · [快照恢复](guide/workbench.md#快照与恢复) |
| 同时给几个项目派任务 | [Quail Bot](guide/workbench.md#quail-bot) |
| 连接 Linux 目录或排查断线 | [SSH 工作区](guide/ssh.md) |

## 开发与接入

- [架构设计](architecture.md)说明三层职责和主要设计取舍。
- [Core](core.md)负责模型调用、单 Agent 运行和上下文。
- [App](app.md)管理会话、工具授权、任务委派和恢复。
- [桌面端](desktop.md)说明窗口、浏览器入口和本机宿主如何协作。
- [开发与验证](development.md)列出构建、测试和发布入口。
