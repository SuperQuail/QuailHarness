# QuailHarness 工具清单与加载规则

[目录](../README.md) · [工具运行时](tool-runtime.md) · [Skill 与 MCP 调研](../08-research/skills-mcp-research.md) · [子 Agent](../04-agents/agents.md) · [权限](../05-workspace/permissions.md)

**规划清单与实现范围**　下文 117 项为产品规划。现有 [Core 与 App 工具集](../02-architecture/core-toolsets.md#presets)分别提供 22 项通用工具和包含这些通用工具的 44 项托管工具，Git 单独绑定。额外的 [App 本轮清单](../02-architecture/core-tools.md#todo) 两项单列，不改下方三方对照表的统计口径。直接调用工具见[读取文件和按需加载 Git 历史](../02-architecture/core-tools.md#tool-use)，审批和恢复见[如何查询原调用](../02-architecture/core-tools.md#tool-recovery)。本篇说明工具进入哪一类目录，以及何时对模型可见。

编程 Agent 使用的工具来自当前任务的有效目录。独立开发者可以选用 [Core 预设工具集](../02-architecture/core-toolsets.md)，也可以注册自己的处理器。App 在可信服务端组合通用预设并注册产品能力。规划中的完整编程场景有 25 个默认候选（其中 1 个仅供子任务）和 53 个按需候选，实际请求还要根据任务、执行环境、角色和授权筛选。单独使用 Core 不会自动启动 Git、浏览器、消息适配器或远程执行器。

| 模块 | 负责的决定 | 不允许的捷径 |
|---|---|---|
| [Core 工具协议](../02-architecture/core-api.md) | 注册通用定义、校验参数、执行独立 Agent 的工具调用并实施通用权限限制 | 模型填写身份、审批结果、预算上限或执行节点来改变权限 |
| [App 托管工具服务](../02-architecture/app-runtime.md#tools) | 管理清单、任务、委派、记忆和成果工具，冻结本轮版本和授权，校验、执行并恢复调用。按工作区能力装配 Git | CLI 或 Desktop 直接改业务库、绕过工具授权或在 UI 端重做未知写入 |
| Runner 与专项执行器 | 在文件或进程实际所在的节点复核目标，执行操作，保存可核实的回执 | 把模型生成的路径、服务端标签或工具自述当成许可 |
| CLI、Desktop、Bot 视图 | 展示结果、选择目标、按审批快照收集用户决定 | 把普通用户问答或第三方内容直接当成批准 |

[Claude Code、DeepSeek Harness 与 Alma 三方对照表](#inventory)列出 117 项规划能力。按名称查阅 [工具调用和逐项 JSON 示例](../02-architecture/core-tools.md)。每项只计入一个主要类别。总数包含内部操作和适配接口，因此并非所有能力都会以独立工具的形式提供给模型。MCP 服务动态提供的其他工具另行统计。

| 主要去向 | 项数 | 何时可见 |
|---|---:|---|
| [默认加载](#default) | 25 | 有相应权限的编程 Agent 从首个请求开始可见。其中 `agent_progress` 仅供子任务向直属父任务回传进度 |
| [按需加载](#deferred) | 53 | 当前任务需要时，只加载选中的定义 |
| [全局 Bot 专用](#global-bot) | 9 | 只在全局 Bot 中按任务和授权开放 |
| [Skill 配合专项执行器](#extensions) | 6 | 文档任务需要且对应执行器可用时开放 |
| [MCP 与外部服务](#extensions) | 10 | 包括代码托管 2 项、资源 3 项、模板 2 项、连接与事件 3 项。分别由模型、客户端或 App 使用 |
| [Bot 消息适配器](#channels) | 6 | 绑定消息平台后按渠道授权提供，与全局 Bot 的跨项目能力分开 |
| [宿主与合并接口](#core) | 8 | 由 Core、App 或已有工具承接，不注册独立模型工具 |
| **合计** | **117** | **其中普通编程 Agent 的内置工具池为 78 个** |

### 浏览器、Widget 与文档工具的实施优先级

优先级只决定开发顺序。下表的能力都按需提供，默认候选集合保持不变。

| 方向 | P0 优先实现 | P1 后续补齐 |
|---|---|---|
| [浏览器](#browser-tools) | 扩展 `browser_tabs` 连接已共享标签页，扩展 `browser_act` 支持定位、滚动和拖拽，新增 `browser_upload` | 新增 `browser_eval`，在能够约束脚本权限的执行环境中开放 |
| [Widget](#widget-tools) | 新增 `widget_render`，提供受控组件渲染与文本摘要 | 新增 `widget_docs`，按需查询组件版本、参数和示例 |
| 文档 Skill | 复用已规划的转换、渲染和重算工具 | 新增 `document_inspect`、`document_extract` 和 `document_validate` |

## 加载规则

例如，模型可以通过 `tool_search` 找到文件历史查询工具。查到候选、载入工具定义和执行查询是三个独立操作。若定义已经在本轮请求内，直接使用。只有未加载时才需要下面的查询和选择。

| 操作 | 模型入口 | Go 宿主入口 | 生效范围 |
|---|---|---|---|
| 查看已加载工具 | 读取本轮请求中的工具定义 | `e.Tools().List(ctx, taskID)` | 本轮确定的工具名、版本与参数定义 |
| 找候选 | `tool_search({"query":"文件提交历史"})` | `e.Tools().Search(ctx, taskID, "git_history")` | 只返回本实例有权发现的候选，保留版本和来源 |
| 选择版本 | `tool_search({"select":{"name":"git_history","version":"1"}})` | `e.Tools().Load(ctx, taskID, def.Ref)` | 复核后在下一次模型请求中加入定义。重复选择相同版本不重复插入 |
| 执行 | 在定义已经出现时传入路径、目标等业务参数 | `e.Tools().Call(ctx, taskID, call)` | 用本轮 Ref 和实际参数按次验权 |
| 查询已有调用 | 运行时回传与模型调用 ID 对应的结果 | `e.Tools().Result(ctx, prior.CallID)` | 仅读取原操作，不再次派发 |

`query` 和 `select` 二选一。选择的必须是本实例获准的候选及其当前版本。对于同名能力，展示可区分服务的限定名。找不到、版本失效或候选不唯一时，说明可恢复的原因，禁止擅自选择首个模糊匹配项。

1. **确定可见范围**。App 根据角色、项目、工作区、执行节点、模型能力和有效授权筛选目录。禁止使用的工具不会出现在请求或检索结果中。每次调用仍须通过参数、归属和权限检查。用户只需选择[访问模式](../05-workspace/permissions.md)，默认使用工作区读写。
2. **加载工具定义**。首个请求包含可用的默认工具。按需工具和已批准的 MCP 工具可以通过查询和选择加入。当前请求的工具快照不可更改。模型协议不支持动态更改时，在请求开始前由宿主选出满足任务需要的最小集合，后续加载转为明确的能力不足提示或等待新的兼容请求。
3. **技能单独加载。** 首次仅提供允许模型调用的技能名称和简述。已知名称时直接用 `skill_load` 读取正文，未知名称时可通过 `tool_search` 找到 `skill_search` 或 `skill_list`。用户主动调用的技能按各自权限处理。技能引用的工具仍走正常发现和授权流程。
4. **控制保留范围。** 按需集合按 Agent 实例维护。同一任务中可复用，新增定义按稳定顺序加入。任务结束释放临时集合。切换工作区、角色、模型、权限或服务版本时重新筛选。撤权立即阻止执行，下一次请求移除失效定义。[子 Agent](../02-architecture/app-runtime.md#subagents)默认继承直接父实例的工具候选，加载记录相互独立。显式配置集合时按角色重新筛选，None 保持空集。
5. **记录实际调用。** 每次请求都要记录可见的工具及其版本、加载原因和目录摘要。执行前再次核验目标、参数和授权。如果调用已失效，返回具体原因，避免未经确认就改用权限更大的命令、其他服务或其他 Agent。

[自动审批](approval-review.md)下，App 对本任务的等待、列表查询、纯本地工具定义查询和[受限的工作区读取](../02-architecture/core-api.md#automatic-read)使用程序规则。写文件、执行命令、派发子任务等由独立 Reviewer 判断意图和风险。`allow` 仅允许复核后执行原调用一次，`ask` 等待用户确认，`deny` 直接拒绝。普通进度或后台完成通知不会撤销授权。新增用户指令、权限或目标变化须重新核验，收到停止请求后禁止派发。

**规模目标**　普通会话每次请求先以 15～30 个工具作为测量参考，允许随任务浮动。只读、无视觉、无交互或不允许委派的场景可能更少。不能为凑数放开权限，也不能因数量目标移除仍需收尾的作业控制工具。

<a id="default"></a>

## 默认加载的核心工具

以下是普通编程 Agent 的初始候选集合。角色和权限过滤后得到实际清单。

| 类别 | 工具 | 职责与限制 |
|---|---|---|
| 文件与搜索 | `list_dir`、`read_file`、`read_image`、`write_file`、`edit_file`、`apply_patch`、`glob`、`grep` | 查看目录、读写文件、定位代码。模型不支持视觉时省略 `read_image`。 |
| 命令与后台作业 | `exec_command`、`job_list`、`job_output`、`job_input`、`job_stop` | 执行命令或启动作业，按作业 ID 收集结果、向运行中的终端作业发送输入或停止。 |
| Git 查看 | `git_status`、`git_diff` | 查看当前仓库和差异。没有已绑定的 Git 仓库时省略。 |
| 子 Agent 通信 | `agent_spawn`、`agent_send`、`agent_wait`、`agent_interrupt` | 派发、补充要求、等待和中断。没有委派权限时不提供派发入口。 |
| 子 Agent 进度 | `agent_progress` | 仅子任务可向直属父任务报告进度并继续执行。 |
| 本轮清单 | `todo_list`、`todo_write` | 工作台中有工具授权的普通工作区主任务可读写自己的有序清单。只读模式允许更新，子任务、Bot 和从零模式无权调用。 |
| 任务管理 | `task_create`、`task_list`、`task_update` | 由 App 管理当前运行中的任务和进度。更新进度不能自行结束任务。 |
| 用户交互 | `ask_user` | 需要用户取舍时提问。不能用普通问答代替操作审批。 |
| 技能与工具入口 | `skill_load`、`tool_search` | 加载已知技能的正文，或检索本轮需要的工具定义。 |

<a id="deferred"></a>

## 按需加载的内置工具

每行是一组相关工具。触发场景用于帮助选择，命中一组不需要把整组一次载入。

| 类别 | 工具 | 触发条件与处理方式 |
|---|---|---|
| 文件与代码导航 | `move_path`、`delete_path`、`edit_notebook`、`code_intelligence` | 移动、删除、编辑笔记本或需要符号定义、引用和诊断时。 |
| 交互终端 | `terminal_open`、`terminal_read`、`terminal_send`、`terminal_signal`、`terminal_close` | 需要连续输入、交互提示或持久终端时。普通构建和测试优先用 `exec_command`。 |
| Git 写入与历史 | `git_history`、`git_stage`、`git_commit` | 追溯提交、暂存或创建本地提交时。暂存和提交分别验权。 |
| Worktree | `worktree_list`、`worktree_enter`、`worktree_exit`、`worktree_remove` | 隔离并行工作、切换现场或回收工作树时。移除前检查租约和脏文件。 |
| 联网查询 | `web_search`、`web_fetch` | 检索外部信息或读取指定网址时。向外发送查询前检查出站范围。 |
| 浏览器 | `browser_tabs`、`browser_navigate`、`browser_observe`、`browser_extract`、`browser_screenshot`、`browser_act` | [双模式](../02-architecture/architecture.md#browser-modes)共用一套工具。默认使用独立浏览器。用户明确共享后才允许连接指定标签页。 |
| 浏览器上传与脚本 | `browser_upload`、`browser_eval` | 仅在需要上传文件或调试页面时分别加载、独立验权。普通页面交互不包含这两项。 |
| 交互式 Widget | `widget_render`、`widget_docs` | 对话需要图表、表格、关系图、表单、仪表板或隔离预览时加载渲染工具。需要查组件参数时再取[组件说明](../02-architecture/architecture.md#widgets)。 |
| 子 Agent 管理 | `agent_list`、`agent_models`、`agent_result`、`agent_handoff` | 选择子模型、查看已有实例、结构化回传或交接时。 |
| 目标与计划 | `goal_create`、`goal_get`、`goal_update`、`plan_submit` | 跨任务目标、长期追踪或需要提交计划供用户确认时。 |
| 记忆 | `memory_search`、`memory_read`、`memory_save`、`memory_update`、`memory_forget` | 用户明确记忆或纠正资料，或会话允许检索相关记忆时。按读写范围分开过滤。 |
| 技能目录 | `skill_list`、`skill_search` | 不知道具体技能名，或需要按来源、用途和版本查找时。 |
| 定时任务 | `schedule_create`、`schedule_list`、`schedule_update`、`schedule_delete` | 查询或管理自动化时。创建、修改、删除须有对应授权。 |
| 成果 | `artifact_publish`、`artifact_read`、`artifact_list` | 保存本地成果版本、查阅大输出或引用历史版本时。发布到外部需要单独授权。 |
| 评审与验证 | `review_report`、`change_apply`、`checks_run` | 记录审阅结果、采纳变更或运行登记的检查时。只读审阅不能直接套用变更。 |

<a id="global-bot"></a>

## 全局 Bot 专用工具

这 9 项只在全局 Bot 内按需开放。普通项目 Agent 通过 `agent_send` 联系当前运行的协作者。跨会话联系使用 `session_send`，平台对外投递使用 `im_send`。三者的授权范围互相独立。

| 类别 | 工具 | 触发条件与处理方式 |
|---|---|---|
| 项目和节点 | `project_list`、`workspace_list`、`node_list` | 需要定位目标项目、工作区或执行节点时提供。列出节点不代表获准切换。 |
| 会话检索 | `session_list`、`session_search`、`session_read` | 需要回顾其他会话时，按摘要、搜索、原文各自的权限开放。 |
| 跨会话派发 | `session_dispatch`、`session_send` | 明确需要新建工作会话或向已有会话追加要求时。允许只派发、不读取目标历史。 |
| 通知 | `notify_user` | 需要主动通知用户时，投递到获准的收件箱或设备。 |

<a id="extensions"></a>

## 交给 Skill 和 MCP 的能力

### 专项能力如何分工

| 场景 | 工作方法 | 实际执行与加载时机 |
|---|---|---|
| PDF、Word、Excel、PPT | 文档 Skill 负责格式、排版和检查流程 | 按需加载下表中的专项执行器。无法处理的格式明确提示缺少后端 |
| 图片生成 | 图片 Skill 负责参数和输出要求 | 需要生成图片时调用已配置的图像模型服务，单独检查费用和上传范围 |
| 项目初始化 | 项目 Skill 说明模板和依赖安装步骤 | 复用文件和命令工具。工作区准备由 Runner 执行，不允许技能自行提升权限 |
| 代码审查 | 审查 Skill 配合只读子 Agent | 默认读取差异，按需加载 `review_report` 和获准的检查。应用补丁另验写权限 |
| 部署与发布 | 发布 Skill 编排步骤、目标核对和验证 | 用受控命令或部署服务 MCP 执行。外部写入必须单独授权并记录结果 |
| GitHub、GitLab | 代码托管 Skill 说明仓库约定 | 优先使用已授权的 MCP，也可使用受控 CLI。查询 PR 与发布 PR 分开 |
| 数据库、Figma | MCP 服务提供能力，Skill 可补充项目约定 | 仅加载当前连接、数据库或设计文件范围内的工具。只读身份不能调用写入动作 |
| 浏览器自动化 | 简单任务直接使用按需浏览器工具，专项流程可使用 Skill | 指定外部浏览器时可由 MCP 提供。一次任务选择一个执行来源，避免重复展示或失败后跨账号切换 |
| 第三方插件 | 第二期再处理安装、市场与分发 | 本期 Skill 和 MCP 可独立工作，不要求先安装插件管理器 |

下面列出原清单中划归这两类的具名能力。`pr_read`、`pr_publish` 是产品内部对照名，真正接入 MCP 时以服务限定名和实际参数定义为准。服务端新增工具经 `tool_search` 发现，不另设任意透传调用入口。

### Skill 配合专项执行器

| 类别 | 能力标识 | 触发条件与处理方式 |
|---|---|---|
| 结构与素材 | `document_inspect`、`document_extract` | 分析模板、版式和样式时先读结构。需要正文、图片或嵌入素材时再按范围提取。 |
| 转换与预览 | `document_convert`、`document_render`、`document_recalculate` | PDF、Word、Excel、PowerPoint 等 Skill 按格式和执行器能力选择转换、逐页预览或表格重算。 |
| 交付检查 | `document_validate` | 检查文件完整性、格式和布局。未支持或未完成的检查单列，内容审阅交给 Skill 或审阅 Agent。 |

### MCP 与外部服务

| 类别 | 能力标识 | 触发条件与处理方式 |
|---|---|---|
| 代码托管 | `pr_read`、`pr_publish` | 由 GitHub、GitLab 等服务的 MCP 或经批准的 CLI 适配器提供。保留读和外部写两个授权边界。 |
| 资源发现 | `mcp_list_resources`、`mcp_list_templates`、`mcp_read_resource` | 服务已启用且声明资源能力时，按需列目录、解析模板或读取指定 URI。 |
| 提示模板 | `mcp_list_prompts`、`mcp_get_prompt` | 服务声明模板能力，用户要求选择或预览模板时，由客户端按需请求。加入会话前展示来源。 |
| 连接与事件 | `mcp_list_servers`、`mcp_wait`、`mcp_events` | 由 App 的 MCP 管理器处理服务状态、就绪等待和事件订阅。对客户端提供诊断，不给模型独立的连接控制权。 |

<a id="channels"></a>

## 消息平台适配器

平台适配器负责连接、身份映射和回执。已绑定的 Bot 会话按需获得渠道动作。普通编程会话即使具备联网权限也不会自动获得这些工具。详见[消息平台接入协议](../04-agents/bot-protocol.md)。

| 类别 | 能力标识 | 触发条件与处理方式 |
|---|---|---|
| 平台读取 | `im_history`、`im_members`、`im_read`、`im_attachment` | QQ、Telegram、Discord、飞书、钉钉等平台按身份绑定、会话范围和平台能力提供。 |
| 平台发送 | `im_send`、`im_send_file` | 由对应平台适配器投递。检查收件人、可披露范围与外发授权，保存回执。 |

<a id="core"></a>

<a id="core-与合并接口"></a>

## 宿主与合并接口

三方对照表中的“Core / 合并”沿用旧的分类标签。实际归属按下表划分，模型工具目录不单列这 8 项。

| 类别 | 能力标识 | 触发条件与处理方式 |
|---|---|---|
| 内部管理 | `monitor`、`workspace_prepare`、`node_select`、`notification_read`、`session_trace` | App 管理运行订阅、追踪与授权，解析工作区、目标节点及收件箱。Runner 准备获准的环境。 |
| 合并查询 | `terminal_list`、`task_get`、`schedule_get` | 终端枚举由宿主提供选择器。任务详情和定时详情分别合入 `task_list`、`schedule_list` 的按 ID 查询。 |

### 运行时自动处理的职责

下列职责用于实现工具运行时，不增加上表数量。

| 职责 | 负责方 | 对模型开放的边界 |
|---|---|---|
| 权限过滤、人工审批和自动授权评审 | 工具注册表、策略、审批服务与独立 Reviewer | 模型可以发起受控动作，不能给自己授权或审批 |
| 上下文压缩、标题生成、自动记忆提取 | 上下文、会话与记忆服务 | Core 负责压缩判断与摘要。托管会话由 App 保存摘要、生成标题并按会话权限加载记忆工具 |
| 模型切换、Token 与费用统计 | 提供商管理和用量服务 | 可查询获准的子 Agent 模型，不能借此更改当前会话的提供商或预算 |
| 并发、取消传播、最终完成判定 | 调度器和 Agent Runtime | 模型可更新进度或请求中断。App 依据证据和执行端回执判定托管任务结果 |
| MCP 连接、重连、凭据与定义刷新 | MCP 管理器 | 服务就绪、模型可见和操作获批分别记录。服务断开后不自动重发结果未知的写操作 |

## 场景验收

| 场景 | 应看到的行为 |
|---|---|
| 在可写项目里修复一个函数 | 直接搜索、读取、编辑并运行测试，无需先加载浏览器、PR 或文档工具 |
| 只读子 Agent 审查差异 | 可查看文件和差异。不能通过 `tool_search`、Skill 或不受限 Shell 获得写权限 |
| 定位网页上的布局问题 | 仅加载需要的导航、观察和截图工具。没有表单提交授权时不能代为提交 |
| 向用户已登录的网站上传文件 | 仅可连接用户共享的标签页。共享不包含上传授权。授权文件或目标站点变化时重新核验，不用脚本绕过 |
| 在对话中查看用量图表 | 桌面端可切换视图，CLI 可读摘要。重连恢复图表时不重复提交表单或调用工具 |
| 套用 PPT 模板并交付 | 按需检查模板、提取指定素材、渲染预览并校验版式。未运行的检查不能报告通过 |
| 让全局 Bot 向另一项目派发任务 | 可在没有历史读取权限时派发。普通项目会话检索不到跨项目工具 |
| 将表格重算后发到群聊 | 先由 Skill 和执行器产生副本，再由消息适配器核验群与文件授权。生成副本不能自动触发外发 |
| MCP 工具在审批后更改参数定义 | 已加载的旧定义不得直接执行，重新发现、核对并按新版本申请授权 |
| 同一服务提供数百个工具 | 首个请求不包含全量定义。检索后只加入选中的工具，记录具体服务和版本 |
| 选择历史查询工具后立即撤权 | 当前请求不接受同批新工具调用，下一请求不再包含失效定义。检索、选择两步都不触碰仓库 |
| 两名子实例交错返回 | 等待下一条消息不提前结束另一任务。只读实例只能提交自己的结构化回传，父任务按原引用取结果 |

<a id="inventory"></a>

## 能力明细与参考项目对照

以下按 16 组列出输入、结果、风险与参考名称。**去向**表示该能力由谁提供或何时加载。对已合并或转交宿主的条目，能力名只用于追溯，不代表另注册一个模型工具。

- Claude Code 以[官方工具参考](https://code.claude.com/docs/en/tools-reference)的 60 行为对照，含两个注明移除的名称。安装包 `2.1.283` 的输入类型联合包含 43 种输入，不能代表全量可调用工具。产品、平台、会话和开关都会影响可用范围。
- DeepSeek Harness 以[本地版本对应的生成目录](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/docs/tool-catalog.md)为对照。86 条定义中 `bash` 和 `pwsh` 各有两份实现，合并成 84 个不同名称。包含实验功能和可选服务。另有按配置命名的别名，如 `subagent_fork`。
- Alma 以[固定版本的内置工具表](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/tools/builtInTools.ts#L65)为准。55 个静态注册名中，47 个列入主表，8 个列入[取舍表](#other-tools)。动态 MCP 工具与技能另计。
- 每家工具按主要用途只列一次。同行表示职责相近，参数、权限和覆盖范围可能不同。**—** 表示查阅的清单中没有单列对应工具，产品仍可能通过命令、技能或其他接口完成该操作。
- **边界**列标注主要风险。读操作仍要校验范围，远端读取另查出站。写入、执行、对外发送和委派取最严格的适用约束。托管任务的审批、撤权与最终验收由 App 执行，工具不能给自己授权。
- 一个工具名代表一类可独立调用、可验证结果的动作。前后台是执行参数，解释器是适配选择。任务、后台作业、交互终端、子 Agent、外部聊天的目标和生命周期各自独立。

### 1. 文件与代码（9）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `list_dir` | 默认 | 目录、深度、游标 → 目录项与下一页 | 读 | — | — | — |
| `read_file` | 默认 | 路径、行段、续读游标 → 正文、行号和字节范围 | 读 | `Read` | `read` | `Read` |
| `read_image` | 默认 | 路径、区域 → 图片及尺寸，检查模型视觉能力 | 读 | — | `read_image` | — |
| `write_file` | 默认 | 路径、完整内容 → 创建或整文件替换，自动绑定已读版本 | 写 | `Write` | `write` | `Write` |
| `edit_file` | 默认 | 路径、顺序替换项 → 默认唯一匹配，可逐项指定 `replace_all` | 写 | `Edit` | `edit` · `str_replace_editor` | `Edit` |
| `apply_patch` | 默认 | 已读文件的补丁 → 逐文件结果与可恢复记录 | 写 | — | `apply_patch` | — |
| `move_path` | 按需 | 模型指定已读源文件和新路径，自动绑定源版本，禁止覆盖已有目标 | 写 | — | — | — |
| `delete_path` | 按需 | 目标、预期身份 → 删除记录与可恢复性，单独核准 | 写 | — | — | — |
| `edit_notebook` | 按需 | 笔记本、单元格、操作 → 结构化差异 | 写 | `NotebookEdit` | — | — |

### 2. 查找与代码导航（3）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `glob` | 默认 | 目录 `path`、模式、排除项 → 路径页 | 读 | `Glob` | `glob` | `Glob` |
| `grep` | 默认 | 文件或目录 `path`、正则、筛选项、上下文行数 → 匹配片段及位置 | 读 | `Grep` | `grep` | `Grep` |
| `code_intelligence` | 按需 | 文件位置、查询类型 → 定义、引用、符号或诊断 | 读 | `LSP` | `lsp` | — |

### 3. 命令、后台作业与交互终端（11）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `exec_command` | 默认 | `command`（可用默认解释器）或 `argv`、目录、期限、前后台 → 退出码或作业标识 | 执行 | `Bash` · `PowerShell` | `bash` · `pwsh` | `Bash` |
| `job_list` | 默认 | 作用域、状态 → 本人获准查看的作业 | 读 | — | `job_list` | — |
| `job_output` | 默认 | 作业、游标、等待上限 → 增量输出与退出状态 | 读 | — | `job_output` | `BashOutput` |
| `job_stop` | 默认 | 作业、原因 → 停止申请及进程树确认状态 | 控制 | `TaskStop` | `job_kill` | `KillShell` |
| `monitor` | Core / 合并 | 事件源、过滤条件、期限 → 可取消的订阅和有界事件 | 执行 | `Monitor` | — | — |
| `terminal_open` | 按需 | 解释器、工作区 → 受管交互终端标识 | 执行 | — | `terminal_open` | — |
| `terminal_list` | Core / 合并 | 工作区、来源 → 受管终端或已共享的用户终端 | 读 | — | `terminal_list` · `user_terminal_list` | — |
| `terminal_read` | 按需 | 终端、游标 → 允许读取的屏幕片段或输出 | 读 | — | `terminal_read` · `user_terminal_read` | — |
| `terminal_send` | 按需 | 受管终端、输入 → 已写入字节数，不能推断命令已成功 | 执行 | — | `terminal_send` | — |
| `terminal_signal` | 按需 | 终端、信号 → 目标及确认状态 | 控制 | — | `terminal_signal` | — |
| `terminal_close` | 按需 | 终端、关闭策略 → 关闭与残留进程状态 | 控制 | — | `terminal_close` | — |

### 4. Git、工作区与远程节点（12）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `git_status` | 默认 | 仓库、工作树 → 分支、基线、暂存和未跟踪状态 | 读 | — | — | — |
| `git_diff` | 默认 | 基线、目标、路径 → 差异和统计 | 读 | — | — | — |
| `git_history` | 按需 | 引用、路径、范围 → 提交、单次改动或逐行来源 | 读 | — | — | — |
| `git_stage` | 按需 | 工作树、路径或块、暂存方向 → 暂存区差异 | 写 | — | — | — |
| `git_commit` | 按需 | 已核验的暂存版本、说明 → 本地提交引用 | 写 | — | — | — |
| `worktree_list` | 按需 | 仓库 → 工作树、基线、占用者和写入租约 | 读 | — | — | — |
| `worktree_enter` | 按需 | 仓库、基线、分支 → 创建或进入隔离工作树 | 写 | `EnterWorktree` | `enter_worktree` | — |
| `worktree_exit` | 按需 | 工作树 → 返回原现场、保留产物与分支 | 控制 | `ExitWorktree` | `exit_worktree` | — |
| `worktree_remove` | 按需 | 工作树、保留策略 → 检查修改和租约后回收 | 写 | — | — | — |
| `workspace_prepare` | Core / 合并 | 工作区、受信任的准备方案 → 环境与依赖就绪证据 | 执行 | — | `load_workspace_dependencies` | — |
| `node_list` | 全局 Bot | 项目范围 → 节点、连接状态与能力 | 读 | — | `list_host` | — |
| `node_select` | Core / 合并 | 工作区、节点标识 → 重新验权后的执行目标 | 控制 | — | `change_host` | — |

<a id="browser-tools"></a>

### 5. 网络与浏览器（10）

Alma 的 `Browser` 系列操作应用内浏览器，`ChromeRelay` 系列连接用户浏览器。下表按动作合并对照。读取 DOM、读取正文与结构化抽取的返回格式不同，上传文件需要另行授权。

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `web_search` | 按需 | 查询、时间和域名范围 → 标题、链接与摘要 | 出站 | `WebSearch` | `web_search` | `WebSearch` |
| `web_fetch` | 按需 | 地址、抽取范围 → 限长正文、最终来源和时间 | 出站 | `WebFetch` | `web_fetch` | `WebFetch` |
| `browser_tabs` | 按需 | 模式、节点、共享凭据引用或会话、操作 → 创建独立会话、连接已共享标签页、列举、选择或解除连接。关闭页面另验权 | 控制 | — | `stagehand_tabs` | `BrowserClose`<br>`ChromeRelayListTabs`<br>`ChromeRelayCloseTab` |
| `browser_navigate` | 按需 | 标签、地址 → 导航结果与页面标识 | 出站 | — | `stagehand_navigate` | `BrowserOpen`<br>`BrowserBack`<br>`BrowserForward`<br>`BrowserReload`<br>`ChromeRelayNavigate`<br>`ChromeRelayBack`<br>`ChromeRelayForward` |
| `browser_observe` | 按需 | 页面、区域 → 可见结构和交互候选 | 读 | — | `stagehand_observe` | `BrowserReadDom`<br>`ChromeRelayReadDom` |
| `browser_extract` | 按需 | 页面、字段 → 带来源的结构化内容 | 读 | — | `stagehand_extract` | `BrowserRead`<br>`ChromeRelayRead`（读取正文） |
| `browser_screenshot` | 按需 | 页面、区域 → 截图引用 | 读 | — | `stagehand_screenshot` | `BrowserScreenshot`<br>`ChromeRelayScreenshot` |
| `browser_act` | 按需 | 页面、目标、动作 → 定位、点击、输入、滚动或页内拖拽的结果。提交与发布另验权 | 执行 | — | `stagehand_act` | `BrowserClick`<br>`BrowserType`<br>`ChromeRelayClick`<br>`ChromeRelayType`<br>`ChromeRelayScroll` |
| `browser_upload` | 按需 | 标签页、目标站点、上传控件、文件引用及版本 → 已选择、已传输或结果未知。选择文件即可能触发外发 | 读、出站 | — | — | `ChromeRelayUpload` |
| `browser_eval` | 按需 | 页面版本、脚本、时限 → 限长返回值或异常。仅用于已授权的页面调试，执行端无法约束副作用时禁用 | 执行 | — | — | `BrowserEval`<br>`ChromeRelayEval` |

### 6. 子 Agent 协作（9）

Alma 用 `Task` 派发，用 `TaskOutput` 等待并读取结果。这里将后者归到等待一行，QuailHarness 的 `agent_result` 单独负责子 Agent 结构化回传。Alma 的静态表未单列子 Agent 发消息工具。

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `agent_spawn` | 默认 | 任务、角色、隔离方式、成果引用与文件提示 → 实例和任务标识 | 委派 | `Agent` | `subagent` · `subagent_oar` | `Task` |
| `agent_list` | 按需 | 当前运行、过滤条件 → 可见实例及可用通信方向 | 读 | `ListAgents` | `list_agents` | — |
| `agent_models` | 按需 | 子角色、任务需求 → 获准使用的模型及能力 | 读 | — | `list_subagent_models` | — |
| `agent_send` | 默认 | 目标实例、消息类型、正文、原派发成果引用 → 消息标识与接收回执 | 委派 | `SendMessage` | `send_message` | — |
| `agent_wait` | 默认 | 实例集合、事件游标、截止时间 → 消息、进度、完成或等待超时 | 读 | — | `wait_agent` | `TaskOutput`（等待并取回结果） |
| `agent_interrupt` | 默认 | 目标、原因、范围 → 已申请、已停止或未确认 | 控制 | — | `interrupt_agent` | — |
| `agent_progress` | 默认 | 进度正文 → 直属父任务的消息回执，仅子任务可用 | 委派 | — | — | — |
| `agent_result` | 按需 | 结论、证据、验证与遗留问题 → 当前子实例的结构化回传记录 | 委派 | `SubagentHandback` | — | — |
| `agent_handoff` | 按需 | 目标、任务版本、交接包 → 交接提议与接收状态 | 委派 | — | — | — |

### 7. 任务、目标与计划（8）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `task_create` | 默认 | 目标、验收条件、依赖 → 任务标识 | 控制 | `TaskCreate` | `team_task_create` | — |
| `task_list` | 默认 | 运行、状态、可选任务 ID → 任务树或单项详情、阻塞关系与证据 | 读 | `TaskList` | `team_task_list` | — |
| `task_get` | Core / 合并 | 任务标识 → 尝试、进度、证据和等待原因 | 读 | `TaskGet` | `team_task_get` | — |
| `task_update` | 默认 | 任务、预期版本、进度或依赖 → 新版本，不可自判成功 | 控制 | `TaskUpdate` · `TodoWrite` | `team_task_update` · `todo_write` | — |
| `goal_create` | 按需 | 目标、项目集合、交付条件 → 跨项目目标 | 控制 | — | `create_goal` | — |
| `goal_get` | 按需 | 目标标识 → 各项目状态和缺口 | 读 | — | `get_goal` | — |
| `goal_update` | 按需 | 目标、预期版本、更改 → 新版本和待复核项 | 控制 | — | `update_goal` | — |
| `plan_submit` | 按需 | 计划、影响范围、未决问题 → 待确认的计划版本 | 交互 | `ExitPlanMode` | `exit_plan_mode` | — |

### 8. 用户交互与调度（8）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `ask_user` | 默认 | 问题、候选、是否阻塞 → 答案或待答标识，不能替代审批 | 交互 | `AskUserQuestion` | `ask_user_question` | `AskUserQuestion` |
| `notify_user` | 全局 Bot | 状态、摘要、跳转目标 → 收件箱或获准的设备通知 | 交互 | `PushNotification` | — | — |
| `notification_read` | Core / 合并 | 来源、游标 → 获准通知和未读状态 | 读 | `ReadNotifications` | — | — |
| `schedule_create` | 按需 | 目标、时区、触发规则、执行范围 → 定时任务 | 控制 | `CronCreate` · `ScheduleWakeup` | `schedule_create` | — |
| `schedule_list` | 按需 | 范围、游标、可选计划 ID → 计划列表或单项详情、触发时间与记录 | 读 | `CronList` | `schedule_list` | — |
| `schedule_get` | Core / 合并 | 计划标识 → 触发条件、目标与运行记录 | 读 | — | `schedule_view` | — |
| `schedule_update` | 按需 | 计划、预期版本、变更 → 更新或暂停后的计划 | 控制 | `RemoteTrigger` | `schedule_edit` | — |
| `schedule_delete` | 按需 | 计划、预期版本 → 取消后续触发的回执 | 控制 | `CronDelete` | — | — |

### 9. 项目、会话与全局 Bot（8）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `project_list` | 全局 Bot | 用户范围 → 可见项目及稳定标识 | 读 | — | — | — |
| `workspace_list` | 全局 Bot | 项目 → 已授权工作区、节点与路径 | 读 | — | `list_workspace` | — |
| `session_list` | 全局 Bot | 项目或工作区、游标 → 可访问的会话摘要 | 读 | — | `list_session` | — |
| `session_search` | 全局 Bot | 关键词、来源范围 → 权限过滤后的命中与引用 | 读 | — | `session_search` · `session_event_search` | — |
| `session_read` | 全局 Bot | 会话、消息或事件范围 → 获准原文及来源 | 读 | — | `session_event_read` | — |
| `session_trace` | Core / 合并 | 会话或事件、关联范围 → 来源、派发链及因果记录 | 读 | — | `session_trace` · `session_event_trace` | — |
| `session_dispatch` | 全局 Bot | 目标工作区、原始要求、获准资料 → 新会话及首个运行 | 委派 | — | — | — |
| `session_send` | 全局 Bot | 目标会话、控制版本、指令 → 接收和应用状态 | 委派 | — | `session_send_message` | — |

### 10. 记忆（5）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `memory_search` | 按需 | 授权范围、查询 → 候选摘要与来源 | 读 | — | — | — |
| `memory_read` | 按需 | 条目标识、用途 → 当前可读正文、来源和有效期 | 读 | — | — | — |
| `memory_save` | 按需 | 内容、来源、范围、保留期 → 候选或确认后的记忆 | 写 | — | — | — |
| `memory_update` | 按需 | 条目、预期版本、纠正内容 → 新版本与被替代关系 | 写 | — | — | — |
| `memory_forget` | 按需 | 条目、范围 → 撤回检索资格及清理进度 | 写 | — | — | — |

### 11. 技能与工具发现（4）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `skill_list` | 按需 | 作用域、来源 → 可见技能名称、描述与版本 | 读 | `ListSkills` | — | — |
| `skill_search` | 按需 | 任务描述、范围 → 匹配技能与触发条件 | 读 | `SearchSkills` | — | — |
| `skill_load` | 默认 | 技能限定名、参数 → 正文、资源基址和来源版本 | 读 | `Skill` | `skill` | `Skill` |
| `tool_search` | 默认 | query 取候选，select 选择特定版本 → 下一次模型请求载入，不执行工具 | 读、选择 | `ToolSearch` | — | `ToolSearch` |

### 12. MCP 资源与服务（8）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `mcp_list_servers` | MCP 管理器 | 作用域 → 已批准的服务及连接状态 | 读 | — | — | — |
| `mcp_wait` | MCP 管理器 | 服务集合、期限 → 就绪、失败或超时 | 读 | `WaitForMcpServers` | — | — |
| `mcp_list_resources` | MCP 资源 | 服务、游标 → 可读取的资源页 | 读 | `ListMcpResourcesTool` | `list_mcp_resources` | — |
| `mcp_list_templates` | MCP 资源 | 服务、游标 → 资源 URI 模板与参数 | 读 | — | `list_mcp_resource_templates` | — |
| `mcp_read_resource` | MCP 资源 | 服务、URI、范围 → 资源内容、类型与来源 | 读 | `ReadMcpResourceTool` | `read_mcp_resource` | — |
| `mcp_list_prompts` | MCP 客户端 | 服务、游标 → 可用提示模板与参数说明 | 读 | — | — | — |
| `mcp_get_prompt` | MCP 客户端 | 服务、模板、参数 → 带来源的预览，用户选择后加入上下文 | 读 | — | — | — |
| `mcp_events` | MCP 管理器 | 服务、主题、订阅动作 → 订阅标识及事件游标 | 控制 | `McpEvents` | — | — |

### 13. 成果、评审与交付（8）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `artifact_publish` | 按需 | 文件或报告、可见范围 → 本地不可变版本和引用 | 写 | `Artifact` | `present` | — |
| `artifact_read` | 按需 | 成果、版本、页或行段 → 内容片段与完整性信息 | 读 | — | — | — |
| `artifact_list` | 按需 | 任务、类型 → 允许访问的成果和修订关系 | 读 | — | — | — |
| `review_report` | 按需 | 候选版本、位置、问题、严重度、复现场景 → 评审记录 | 写 | `ReportFindings` | — | — |
| `change_apply` | 按需 | 变更集、基线、选中块 → 冲突报告或已应用差异 | 写 | — | — | — |
| `checks_run` | 按需 | 已登记的检查、候选版本 → 退出码、用例数、日志与证据 | 执行 | — | — | — |
| `pr_read` | MCP / CLI | 仓库、变更请求 → 版本、Diff、评论与检查状态 | 出站 | — | — | — |
| `pr_publish` | MCP / CLI | 仓库、候选、已批准的交付动作 → 远端回执或待核对 | 出站 | `CodeHost` | — | — |

### 14. 外部消息与文件（6）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `im_history` | 消息适配器 | 已绑定的会话、游标 → 授权历史页 | 读 | — | `im_history` | — |
| `im_members` | 消息适配器 | 已授权群组、查询 → 可见成员和消歧信息 | 读 | — | `im_members` | — |
| `im_read` | 消息适配器 | 消息标识 → 正文、引用与附件元数据 | 读 | — | `im_read` | — |
| `im_attachment` | 消息适配器 | 消息、附件标识 → 文件或图片引用 | 读 | — | `im_read_file` · `im_read_image` | — |
| `im_send` | 消息适配器 | 平台、收件目标、正文、可选回复标识 → 投递回执 | 出站 | — | `im_send` · `im_reply` | — |
| `im_send_file` | 消息适配器 | 目标、已批准的文件引用 → 上传和投递结果 | 出站 | `SendUserFile` | `im_send_file` | — |

### 15. 文档处理（6）

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `document_inspect` | Skill 专项 | 文件版本、范围 → 结构、模板、版式、样式和占位符 | 读 | — | — | `PresentationInspectTemplate` |
| `document_extract` | Skill 专项 | 文件版本、范围、素材类型 → 文本片段、图片或素材引用及原始位置 | 读、产物 | — | — | `PresentationExtractMaterial` |
| `document_convert` | Skill 专项 | 输入文件、目标格式 → 转换后的成果 | 执行 | — | `document_convert` | — |
| `document_render` | Skill 专项 | 文件、页范围、参数 → 预览图片与页码 | 执行 | — | `document_render` | `PresentationRender`（仅演示文稿） |
| `document_recalculate` | Skill 专项 | 表格文件、计算策略 → 重算副本与错误摘要 | 执行 | — | `document_recalculate` | — |
| `document_validate` | Skill 专项 | 文件版本、检查项、预览引用 → 格式错误、溢出或遮挡位置、未检查项 | 读、校验 | — | — | `PresentationValidate` |

<a id="widget-tools"></a>

### 16. 交互式 Widget（2）

图表类型是组件参数。组件目录和界面事件遵循[Widget 渲染协议](../02-architecture/architecture.md#widgets)。

| 能力标识 | 去向 | 主要输入 → 返回或行为 | 边界 | Claude Code | DeepSeek Harness | Alma |
|---|---|---|---|---|---|---|
| `widget_docs` | 按需 | 组件类型、协议版本 → 支持的参数、交互事件、限制与示例 | 读 | — | — | `widgetReadme` |
| `widget_render` | 按需 | 组件类型、配置、数据引用、文本摘要、可选旧版本 → 校验后的组件 ID 与版本。客户端负责显示 | 展示、产物 | — | — | `widgetRenderer`<br>`pieChart`<br>`barChart` |

<a id="other-tools"></a>

## 参考项目中不单独暴露给模型的能力

| 能力 | Claude Code | DeepSeek Harness | Alma | 去向 |
|---|---|---|---|---|
| 运行时模式 | `EnterPlanMode` · `EndConversation` · `Workflow` | `run_code` | `AttemptCompletion` | 控制层处理计划切换、会话结束和多任务编排。App 判定托管任务完成，独立代码运行环境另评估 |
| 代码执行环境 | `REPL` | — | — | 交互式代码执行需要独立沙箱和会话约束，不自动并入命令执行 |
| 客户端与产品引导 | `ShareOnboardingGuide` · `SuggestSkills` · `propose_skills` | — | `SlashCommand` | 客户端处理斜杠命令解析、引导分享、推荐和保存技能 |
| 服务与插件市场 | `ListConnectors` · `SuggestConnectors` · `SearchMcpRegistry` · `ListPlugins` · `SearchPlugins` · `SuggestPluginInstall` | `plugin_manager` · `plugin_market` · `cordis_inspect` | — | 服务发现、插件市场、安装和框架诊断留在管理面。插件列入第二期 |
| 参考方已移除 | `TaskOutput` · `SendFeedback` | — | — | 仅保留历史对应，作业输出由 job_output 承担 |
| 演示文稿创建与编辑 | — | — | `PresentationCreate`<br>`PresentationUpsertSlide` | 由文档 Skill 编排，交给支持幻灯片编辑的专项执行器 |
| 演示文稿内容审阅 | — | — | `PresentationReview` | Skill 配合审阅 Agent 判断内容和表达。结构与版式检查交给 `document_validate` |
| 设计资源目录 | — | — | `PresentationListDesigns`<br>`PresentationListIcons`<br>`PresentationListLayouts` | 由文档 Skill 按需读取设计、图标和版式资源库 |

## 去重后的子 Agent 角色

Alma 的[子 Agent 模板](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/server-go/internal/subagentprompt/subagent_prompts.json)有 7 个键。`general-purpose` 与 `coder` 对应通用执行和开发；`Explore`、`Plan` 可归入研究与规划；`statusline-setup`、`alma-guide`、`alma-operator` 属于产品专项能力。它们与工具名以及可配置团队成员分别计数。

| QuailHarness 角色 | 相近来源或场景 | 决定 |
|---|---|---|
| [默认助手](../02-architecture/app-runtime.md#subagents) | 只给任务，不指定专业角色 | default 继承直接父实例的模型和工具候选，使用独立上下文 |
| 开发工程师 | 实现、修复、测试 | 保留现有子角色。按任务限定工作树和写入范围 |
| 研究员 | Claude Code 的 Explore 与 Plan、代码定位、证据收集 | 合并为只读研究角色，规划和检索是任务类型 |
| 代码审阅 | 差异检查、风险与回归复核 | 保留只读审阅角色，审批另走独立授权 |
| 用户自定义 | 翻译、设计、架构咨询等专项需求 | 保存为独立配置，按委派选择，无需增加同名派发工具 |

[Claude Code 内置子 Agent](https://code.claude.com/docs/en/sub-agents#built-in-subagents)还包括产品帮助、状态行配置、网页提炼等专用助手。DeepSeek 的[预设与后端](https://github.com/deepseek-ai/deepseek-harness/blob/9e7a0955611d/packages/subagent/tool-subagent/README.zh.md)可以配置。分叉、外部执行和并行度属于执行选项，不能由此推断固定职业列表。主 Agent 模式暂不设计，会话直接选模型，不展示角色选择器。

## 实现时容易混淆的路径

**运行命令**　短命令直接返回执行结果。后台命令先返回作业标识，后续可以使用游标继续读取输出。交互式程序使用终端标识，并限制输入来源。提交停止请求后，必须等待执行端确认。

Windows 和 Unix 解释器共用调用接口，分别保留各自的参数、编码和退出码含义。输出过大时，系统保留完整原件，并提供长度受限的预览。

**委派与通信**　如果新增实例超过[并发上限](../04-agents/agents.md#limits)，系统拒绝超出的实例并逐项说明原因。对于已接纳的实例，系统先保存子任务、限额和可访问资源，再返回实例标识。

父子实例只能沿已建立的通信关系发送消息。同级实例互相联系需要明确授权。发送成功只表示对方已收到消息。对方实际应用消息后，系统另行记录回执。等待超时不会取消任务。

每个实例都须声明是否支持继续会话、接收消息和中断操作。仅执行一次的外部程序不得标记为支持追问。返回结果只包含约定的内容和证据引用。

**权限与执行**　发送消息时，应按接收对象选择工具。以下三种工具不能相互替代。

- `agent_send` 向同一次运行中已获准通信的协作者发送消息。
- `session_send` 向另一个会话发送消息。
- `im_send` 向外部收件人发送消息。

全局 Bot 可以在新工作区派发任务，无需读取历史。对外发送消息、Git 推送、合并和部署分别需要授权。通过工程验收不会自动获得这些权限。

**技能与 MCP**　技能提供操作说明，MCP 服务提供工具或资料。系统将服务名和远端工具名组合为限定名称，通过统一的工具运行时执行调用。应避免提供能够绕过单项工具审批的通用转发接口。详见[扩展规范](extensions.md)和[实现调研](../08-research/skills-mcp-research.md)。

## 验收标准

1. 注册表中每个工具必须有稳定名称、版本、输入输出约束、所需能力、幂等性、取消语义与输出上限。工具声明变化时刷新目录并重新评估旧许可。
2. 同一调用必须有成功、拒绝、取消、失败或未确认的记录。工具并发执行可以乱序完成，回给模型时按其原调用顺序配对。
3. 真实写入发生前记录意图和基线。断线后先对账，恢复视图不触发外部操作。大输出可按引用补读，敏感字段不进展示日志。
4. 子任务无法越过父任务的授权上限。修改期间收到补充要求时区分接收与应用。没有停止确认时不得展示已终止。
5. 自动化回归应覆盖每个实际注册接口的一次正常结果、一次越权拒绝和一次异常结果，并对写入类补充重复请求与掉线用例。
