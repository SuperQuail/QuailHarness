# AGENTS.md
> 无用户许可禁止修改 AGENTS.md

## 项目介绍

QuailHarness 是 SuperQuail 开发的 Harness 底座，以 Core -> App -> Desktop/CLI 三层作为基本分层。

## 项目状况

1. 本项目处于早期开发阶段，允许出现破坏性变更。
2. 本项目目前仅兼容 Windows 10/11。
3. Core/App 层后续需构建为 Python 包以供其他项目调用。

## 项目规范

### Core

1. Core 为项目核心层，不得依赖 App、 CLI、 Desktop 。
2. Core 应包含且仅包含 LLM 请求、 Agent、 上下文压缩、 提示词组装 等基础功能。

### App

1. App 为 QuailHarness 的完整实现，基于 Core 的基础模块开发。
2. App 应考虑作为 CLI/Desktop 的底座并为其提供完整功能。

### 前端

0. 以用户交互体验为第一优先。
1. 前端 UI 为瑞典极简风，配色以黑白灰为主。
2. 减少副标题和无用的解释性文本，能写能不写的，坚决不写。


### 提示词

1. 所有提示词均使用英文编写。
2. 提示词应简洁明了，且能让 AI 充分理解。
3. 所有工具调用失败必须提供报错说明，避免影响 Agent 运行。

## 项目文档

- [文档目录](docs/README.md)
- [架构设计](docs/architecture.md)
- [Core 设计](docs/core.md)
- [App 设计](docs/app.md)
- [桌面端设计](docs/desktop.md)
- [开发与验证](docs/development.md)

## 项目发布

本项目的发布由 QuailEgg 管理。 提交涉及 `.quailegg.toml` 中 `changes.scope` 的改动时，应在 `.changes/` 下创建 markdown 记录本次变更。
