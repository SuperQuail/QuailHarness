# Herdr 终端版源码研究与设计取舍

2026-12-22 · 10 位开发工程师分题阅读，3 位首席交叉复核。当前仓库暂无相关实测记录。

本研究对 [herdrdev/herdr 固定版本](https://github.com/herdrdev/herdr/tree/fc0f99a5c54e40e60270c4f91c20ebaef03bb924)公开的 Rust 终端版源码进行了静态分析。所有源码结论只适用于该提交。官网还提供[桌面产品](https://herdr.dev/)，仅凭终端版的 TUI 服务端无法推断新版 herdr-core 的内部实现。

研究过程中未运行 Herdr，未连接真实 Agent，也未复制上游代码。

<a id="1-跟着一次排查走"></a>

## 1. 关闭客户端后，终端如何继续运行

开发者在窗格中启动编码 CLI 后，由常驻服务端管理终端和子进程。客户端显示终端画面，并通过服务端将输入发送到目标终端。CLI 的输出既供用户阅读，也用于检测状态。

关闭客户端时，服务端只移除当前连接，终端可以继续运行。如果主机重启，系统需要恢复布局，并尝试重新启动支持恢复会话的 CLI。布局快照无法恢复重启前正在运行的测试。

这解释了三个容易混淆的现象。窗口消失时进程可以仍在运行。终端空闲时任务可能失败。重新看到聊天历史时进程可能已经换过。

## 2. 十项源码观察

下表的路径均相对该提交的 `src/`。链接指向主要证据，补充路径可按文件名和行号对照。最后一列属于 QuailHarness 设计判断。

| 开发分题 | Herdr 如何处理 | 我们的取舍 |
| --- | --- | --- |
| 01 常驻服务 | [headless.rs L2640](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/server/headless.rs#L2640) 分开处理主动分离和连接消失，移除客户端并重算尺寸。退出条件另在 L645 | 保留分离语义，由执行节点 Runner 持有终端，关窗口不触发取消 |
| 02 进程与伪终端 | [pty/backend.rs L33](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/pty/backend.rs#L33) Windows 创建 PTY 并通过其从端启动命令。Unix 入口在 `pty/backend/unix.rs:12`。`pty/actor.rs:205` 分离读写，`pane.rs:2819` 另等子进程退出 | 读流结束、进程退出、整组停止分别取证 |
| 03 程序主动报告 | [pane/osc.rs L592](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/pane/osc.rs#L592) 校验 OSC 7501 帧。该版本拒绝非空 id，把 idle、done、error 都映射到 Idle，clear 撤销自报。查询分支在 L540 | 在归一化前保存获准的原始状态枚举，绝不从 Idle 反推成功 |
| 04 重启恢复 | [persist/restore.rs L822](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/persist/restore.rs#L822) 先生成恢复计划，在派生进程前预留会话去重键。原生续聊时跳过旧画面回放。`persist/io.rs:49` 通过临时文件替换保存快照 | 分开处理重新连接、查看历史、另起进程续聊。恢复键不能替代操作去重 |
| 05 本地控制接口 | [api/wait.rs L177](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/api/wait.rs#L177) 需要等待时先取目标状态与事件序号，再发 prompt，检查终端身份和活动变化。L364 等候目标状态。`ipc.rs:99` 建立本地监听 | 投递、对端确认、状态观察、结果验收分别记录。取消等待不取消任务 |
| 06 多机连接 | [endpoint/supervisor.rs L180](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/client/endpoint/supervisor.rs#L180) 每个端点独立调度连接并标记新一代尝试。`remote/saved.rs:20` 建 SSH 标准流桥接 | 单 Core 按 Runner 分别重连。旧画面可丢，旧操作回执仍按操作号对账 |
| 07 工作树定位 | [worktrees.rs L69](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/app/api/worktrees.rs#L69) 打开 checkout 时创建或复用工作区，L442 查重。`workspace.rs:33` 定义工作树归属信息 | 借鉴显式绑定。保留一个工作区多个候选工作树，终端 cd 不能改变写权限 |
| 08 多端画面与输入 | [render.rs L454](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/server/headless/render.rs#L454) 按客户端维护渲染状态。[输入分支 L2360](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/server/headless.rs#L2360) 处理活跃客户端、可见窗格与交接条件 | 允许多人端观察，输入、粘贴和改变终端尺寸由一个控制端负责 |
| 09 外部 CLI 适配 | [app/actions.rs L1521](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/app/actions.rs#L1521) 对 `agent_resume.rs:163` 列出的保留来源只更新会话引用。Claude 和 Codex 脚本分别见 `integration/assets/claude/herdr-agent-state.sh:54` 与 `integration/assets/codex/herdr-agent-state.sh:52`。另有 `detect/manifests/` 的标题和画面规则 | 记录会话身份、状态上报、可否续聊三种独立能力，逐工具版本确认 |
| 10 插件命令 | [plugins/runtime.rs L16](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/app/api/plugins/runtime.rs#L16) 组织外部命令和调用环境，包含本地接口位置及上下文，另有限制并发、捕获输出和日志条数的常量 | 限流只管理资源。插件能力声明还要经 Core 批准并由 Runner 约束，默认不给全局控制入口 |

## 3. 三位首席复核后的改判

**A · 状态识别。** 03 描述通用仲裁，09 描述具体接入。两者可以同时成立。[terminal/state.rs L2584](https://github.com/herdrdev/herdr/blob/fc0f99a5c54e40e60270c4f91c20ebaef03bb924/src/terminal/state.rs#L2584) 先选程序自报，再判断可见阻塞是否满足覆盖条件，然后看有效 Hook，最后用后备检测。不能把注册了会话 Hook 等同于拥有全部生命周期事件。`done` 和 `error` 映射相同是本次复核中最直接的反例。

**B · 写权与恢复。** 观察端能看见窗格不足以授予输入权。假设桌面刚按下回车，远端已开始执行，CLI 接手时只有旧画面。自动补发回车可能重复操作。先冻结旧输入，按执行端水位对账，无法核实时展示未知。保留多端渲染，另设单一输入控制者。

**C · 产品边界。** 不采用工作区与 checkout 一一对应的建议，也不把 prompt 后的空闲当成交接完成。独立 Session 解决 Quail 内的聊天继承，第三方 CLI 自己加载的配置和记忆要单独验证。适配器不能落实要求时明确阻断受限任务，允许用户另选具备能力的执行方式。

## 4. 研究边界

〔待实测〕真实 Windows 终端与 Unix 终端的输入法和尺寸变化、各 CLI 版本对主动上报与续聊的支持、SSH 抖动时回执顺序、长输出下的资源占用。此处未对性能、隔离强度和供应商兼容性作保证。

[文档目录](../README.md) · [QuailHarness 外部 Agent 与终端方案](../04-agents/external-agents.md) · [运行时](../03-runtime/runtime.md) · [远程接管](../05-workspace/remote.md)
