# Skill 与 MCP 实现对照

[文档目录](../README.md) · [完整工具清单](../03-runtime/tools.md) · [工具运行时](../03-runtime/tool-runtime.md) · [提示词组装对照页](prompt-atlas.html)

三个项目都会先列出可用能力，再根据当前任务决定加载哪些内容。Skill 提供执行任务所需的操作说明。MCP 用于连接外部服务，由这些服务执行操作或提供数据。

建议 QuailHarness 分别管理技能目录和 MCP 连接。两者可以共用已有设计中的工具注册、上下文装配与权限检查机制。插件安装、市场和分发安排在第二期。

## 1. 证据范围

| 对象 | 核对方式 | 能说明什么 |
|---|---|---|
| DeepSeek Harness | 本地源码树 `0.3.0-rc.4`，HEAD `9e7a0955611d`。查阅发现、注册、加载、连接与调用代码，未启动外部服务 | 下文的包名、函数、默认值和处理顺序可回到源码核查。链接指向同一提交，行号取自本地工作树 |
| Claude Code | 本机 `2.1.283` 的 `sdk-tools.d.ts`、可执行文件中的静态名称，另核对官方文档 | 可确认声明和公开行为。内部类、缓存、打包后分支的实际运行次序无法仅凭字符串确认。官方文档可能比安装版本新 |
| Alma | [公开提交 9f58a0c97122](https://github.com/yetone/alma/tree/9f58a0c971228a13c593413b80272e7165abcdcb)，参见第 3.1 节 | 核对技能目录、按需加载和 MCP 连接管理。未连接真实服务 |
| QuailHarness | 当前 React 界面、[架构草案](../02-architecture/architecture.md)、[权限](../05-workspace/permissions.md)、[上下文隔离](../04-agents/session.md#sources) | 本文最后两节是建议与验收题，未实现。此处只讨论技能与 MCP，未实测供应商或服务器 |

## 2. Skill 从文件到模型

| 环节 | Claude Code | DeepSeek Harness |
|---|---|---|
| 发现 | 读取个人、仓库及受管理范围内的技能目录，支持额外工作目录。进入子目录并处理相关文件时可发现嵌套技能。[目录规则](https://code.claude.com/docs/en/skills#choose-where-skills-load) | 文件提供方扫描项目与用户的 `.dsh/skills`、`.agents/skills` 及自定义目录。接受顶层 `名称/SKILL.md` 和 `名称.md`，不任意递归。[发现实现](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/skill/skill-filesystem/src/discover.ts#L184) |
| 解析 | Markdown 正文承载工作流程，文件头声明描述、调用条件、参数和执行上下文。[技能文档](https://code.claude.com/docs/en/skills) | 解析 YAML 文件头，检查名称、描述和调用开关。目录与正文分开，真正加载时重读文件。[文件提供方](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/skill/skill-filesystem/src/index.ts#L221) |
| 同名冲突 | 常规同名技能按受管理、个人、项目的顺序处理。嵌套目录和追加目录有额外的限定名规则。[同名规则](https://code.claude.com/docs/en/skills#resolve-skills-that-share-a-name) | 先比较作用域层，同一层内按来源顺序和稳定的次序裁决。项目优先于运行时注册，再到用户来源。[合并与排序](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/skill/skill/src/index.ts#L460) |
| 给模型看什么 | 先给名称和限额内的描述，使用时才载入正文。目录太大时可省略部分低频描述。[上下文占用](https://code.claude.com/docs/en/skills#claude-doesn-t-see-all-my-skills) | 首次请求前按 Agent 可见范围生成目录，目录改变后追加替换记录。用 `skill` 按名称获取正文、提供方及资源基址。[目录和加载](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/skill/tool-skill/src/index.ts#L136) |
| 触发 | 用户可用斜杠命令，模型可按描述选择。可分别控制模型主动调用与用户菜单可见性。[调用控制](https://code.claude.com/docs/en/skills#control-who-invokes-a-skill) | 用户命令与模型工具各自校验可调用性。禁止模型调用的条目不会通过模型加载器取回。[实现](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/skill/tool-skill/src/index.ts#L213) |
| 执行位置 | 可在当前会话展开，也可通过 `context: fork` 交由隔离的子 Agent 执行。特定条件下 `allowed-tools` 会影响逐次确认。[独立上下文](https://code.claude.com/docs/en/skills#run-skills-in-a-subagent) | 技能工具交付正文及资源定位。派发另走子 Agent 工具，加载技能本身不代表已创建子任务。[子任务入口](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/subagent/tool-subagent/src/index.ts) |

**同名技能的选择**　如果个人目录和仓库都包含同名技能，两套产品可能加载不同的文件。迁移时，应列出每份技能的来源，标明实际生效的文件和被遮蔽的文件。仅复制技能名称无法保证迁移前后加载的内容一致。

## 3. MCP 从连接到调用

| 环节 | Claude Code | DeepSeek Harness |
|---|---|---|
| 配置和信任 | 可在本机、项目和用户范围配置。仓库内的 `.mcp.json` 有工作区信任与批准环节。[项目服务审批](https://code.claude.com/docs/en/mcp#project-server-approvals-and-workspace-trust) | Manager 管理配置、启动、停止、探测和重启。每个启用项挂载独立 Client，服务凭据可用引用。[管理器](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/mcp/mcp-manager/src/index.ts) |
| 传输 | 本地标准输入输出、远端 HTTP，文档另列旧 SSE 与 WebSocket 的适用限制。[连接方式](https://code.claude.com/docs/en/mcp#installing-mcp-servers) | 本地标准输入输出和远端 Streamable HTTP。连接、认证、重连与工具桥接分离。[传输层](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/mcp/mcp-client/src/transport.ts) |
| 工具发现 | 支持的环境通常用 `ToolSearch` 按需取工具定义。模型、网关或配置不支持时可提前加载。[工具搜索](https://code.claude.com/docs/en/mcp#scale-with-mcp-tool-search) | 默认 `eager` 直接注册。选 `on-demand` 时按服务提供 `mcp__服务名__load_tools`，每个 Agent 记录自己的已加载集合。[配置](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/mcp/mcp-client/src/config.ts#L67) · [按需加载](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/mcp/mcp-client/src/tool-loading.ts#L17) |
| 工具执行 | 外部工具有带服务器标识的名字，可单独配置权限。项目服务批准和具体调用授权分开。[权限规则](https://code.claude.com/docs/en/permissions) | `syncTools` 获取服务工具列表，为工具构造限定名，保留远端原名。执行时调用 SDK，合并取消信号和超时，校验结果。[工具桥接](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/mcp/mcp-client/src/tools.ts#L186) |
| 工具变化 | 服务器变更通知可触发刷新。交互会话与非交互模式刷新范围不同。[动态更新](https://code.claude.com/docs/en/mcp#dynamic-tool-updates) | 连接层重新同步工具，旧连接失效后不再接收新请求。按需模式恢复仍存在的已选工具。[连接生命周期](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/mcp/mcp-client/src/connection.ts#L415) |
| 资源与提示模板 | 可用 `@` 引用服务器资源，服务公开的提示模板可显示为斜杠命令。[资源和命令](https://code.claude.com/docs/en/mcp#use-mcp-prompts-as-commands) | 资源列表、资源模板列表、读取资源分别注册。该版本文档注明不支持 MCP 提示模板，服务器说明另行处理。[资源源码](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/mcp/mcp-resources/src/tools.ts#L35) · [客户端范围](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/mcp/mcp-client/README.zh.md) |

资源模板描述可读取地址的参数。提示模板生成会话内容。实现了资源模板列表，并不代表支持提示模板。

## 3.1 Alma 的技能和 MCP

对照 [Alma 0.4.3031](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/package.json#L4) 源码。可在[双语库](prompt-atlas.html#alma-library)选择 Skill 查看 52 份随包技能。该数量只统计 `electron/skills/bundled/*/SKILL.md`，不包含用户自行安装或运行时创建的内容。

| 阶段 | Alma 的选择 | 适合 QuailHarness 的部分 |
|---|---|---|
| 目录选择 | [turn-skills](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/turn-skills.ts#L130)区分常驻、自动选中、其他已启用项和禁用工具的场景。可在系统段保留其他候选的简短说明 | 目录的稳定顺序和简述能降低漏选代价。自动选择失败仍能发现启用项，隔离范围外的条目不能参与回退 |
| 加载 | [内置技能工具](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/tools/skill.ts#L39)按名称取得正文。ACP 模式没有同一个工具时会描述指定文件路径 | 外部进程必须能看到同一工作区。远端路径不可直接当作本机路径，优先提供受控的读取接口 |
| 顺序与缓存 | [历史选择合并](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/autoSelectionOrder.ts#L1)尽量沿用原有次序，新增项追加到末尾 | 缓存稳定性排在权限与禁用变更之后。撤销的能力必须立即从有效集合中移除 |
| MCP 生命周期 | [客户端管理](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/mcp-client.ts#L519)初始化、刷新、启动、停止及重连，分别处理标准输入输出和远程连接 | 服务状态机与会话执行分开，重新连接后重新确认可见目录 |
| 发现与调用 | [分页收集](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/mcp-client.ts#L185)分别列工具、资源与模板。[工具检索](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/tools/toolSearch.ts#L193)按意图发现定义。[调用入口](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/mcp-client.ts#L820)通过服务名和工具名执行 | 语义检索只负责缩小候选范围，最终绑定到确定的服务、版本和参数结构。断线不自动重放有副作用的调用 |

## 4. QuailHarness 的建议

```mermaid
flowchart LR
  A[已信任的技能目录] --> B[按来源解析和去重]
  B --> C[会话可见摘要]
  C --> D[调用时读正文]
  D --> E[上下文装配]
  F[已批准的 MCP 服务] --> G[连接与发现]
  G --> H[按 Agent 筛选工具定义]
  H --> E
  E --> I[模型提出操作]
  I --> J[工具运行时校验与审批]
  J --> K[本地 Runner]
  J --> L[MCP 客户端调用]
  K --> E
  L --> E
```

- **技能目录**。建议支持项目与用户两处 `.quail/skills`，兼容 `.agents/skills`。仓库取得信任后才参与覆盖。优先选显式固定来源，再选可信项目，再选用户目录。同名条目可用来源限定名打开。设置页展示路径、来源、启用状态、被覆盖原因和解析错误。
- **调用方式**。用户用斜杠命令，模型用 `skill_load`。两者共用解析器，分别判断是否允许调用。技能声明的工具需求只用于检查缺口。脚本、网络、写文件仍逐次走授权。子 Agent 只得到已授权的技能引用，无需给主会话选角色。
- **目录变化**。记录技能来源、内容版本和作用域。会话中追加目录更新，已使用的正文保留版本引用。运行中同名文件被替换时，不把新正文冒充旧正文。跨主机资源要带执行节点。
- **连接管理**。Core 维护连接和凭据引用。设置页负责添加、探测、启停、重连和查看失败原因。一个服务异常不阻塞其他服务。先发现全部分页并验证完整性，再发布新版本。命名冲突须报告。
- **按需加载**。同一份工具索引按会话、节点、权限和子 Agent 裁剪。用统一的 `tool_search` 找工具并加载选中的定义，对不支持延迟加载的模型提供受限的预加载。连接成功、模型可见、获得执行批准是三个独立状态。
- **调用与恢复**。记录服务器身份、远端原名、定义版本、参数摘要和审批。服务重连后重新核对。已派发的写请求丢失回执时先对账，不自动再发。工具输出、资源和服务端说明标记来源，不能修改本地权限。
- **提示模板**。允许用户预览填参后的服务模板再加入会话。展示来源，不并入最高优先级的系统规则。技能和 MCP 都能独立于插件市场运作。

## 5. 验收题

| 场景 | 应观察到的结果 |
|---|---|
| 仓库与个人目录有同名技能 | 未信任仓库无法覆盖个人技能。信任后可看见最终来源，旧任务仍能追溯原版本 |
| 技能只允许用户主动调用 | 斜杠命令可用，模型目录、直接加载、搜索均不能绕过限制 |
| 技能请求一个未获准的写工具 | 明确报告缺少授权，不自动放开。只读子 Agent 仍保持只读 |
| 两台 MCP 服务都有同名工具 | 分别定位、授权和记录。禁用其中一台不会影响另一台 |
| 服务器返回多页或中途断开 | 收全才切换目录版本。失败时提示不完整，旧连接不可执行 |
| 工具定义在审批后变化 | 原批准失效，重新校验。未授权 Agent 看不到工具摘要 |
| 写请求已发送后断线 | 显示结果待核对。重连不会自动重复写入 |
| 技能正文或 MCP 结果很大 | 记录完整内容引用和已读范围，仅在需要时追加具体片段 |

具体工具名称、输入和结果见[完整工具清单](../03-runtime/tools.md)。
