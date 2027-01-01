# QuailHarness 多 Agent 委派与模型选择

<a id="quailharness-多-agent--多模型委派专题"></a>

2026-12-22 · 设计稿 v0.1 · [系统架构](../02-architecture/architecture.md) · [诊断与评测](../06-observability/diagnostics.md) · [文档目录](../README.md)

假设需要比较两种修复方案。可以将实现工作分别委派给两个开发 Agent，再由一个只读的评审 Agent 比较结果。每个开发 Agent 使用独立的工作树。评审 Agent 只读取获准的补丁和测试结果，不能直接修改代码。

这个过程称为**委派**。父任务指定目标、可用资料和验收条件，Core 检查权限、预算和并发限制后创建子任务。下文详细说明架构设计第 3、5、7、9、10 节涉及的委派协议、调度规则、失败处理与验收方法。

**从代码接入**　[可运行示例](../../app/example_test.go)覆盖默认继承、自定义模型和主模型主动委派。默认委派一层，宿主可[显式开启多层委派和隔离写入](../02-architecture/core-state.md)。已支持停止后续聊、消息、子预算和结果收集。交接会记录控制者并将交接包引用送入目标任务，不迁移执行进程。详细用法见 [Core 会话委派](../02-architecture/app-runtime.md#delegation)和[模型工具往返样例](../02-architecture/core-tools.md#tool-45)。先用一层只读子任务验证委派和回传，主会话保留控制权。自动创建工作树、独立执行进程和跨机控制权迁移属于后续产品集成。

## 0. 阅读约定

| 标签 | 含义 |
| --- | --- |
| 〔提案〕 | 目标行为。当前实现范围见 [Core API](../02-architecture/app-runtime.md#agents) |
| 〔待实测〕 | 已列出假设和判断阈值，需要通过测量验证 |
| 〔已实测〕 | 需提供命令、日期和输出。本专题尚无实测记录，文中的配置数值均为建议初值 |

以下约定适用于本专题的所有示例。

- **授权范围**。Desktop 和 CLI 通过同一套 App 接口提交操作。无论选择工作区只读、工作区读写、自动审批还是完全权限，Core 都按授权范围和操作能力作出决定。下文统一说明调度器和 Runner 的行为。
- **写入隔离**。两个或更多实例同时写入 Git 项目时，每个实例必须使用独立的工作树。非 Git 目录使用独立快照和文件清单。未隔离的并行写入无法通过验收，详见第 7 节和[工作树规范](../05-workspace/worktrees.md)。
- **示例状态**。JSON、SQL 和 CLI 命令均为草案。`qhcode …` 表示[架构第 11 节](../02-architecture/architecture.md)规划的命令，目前尚不可执行。建议初值的验证方法见第 15 节。

## 1. 不变量

以下 10 项约束适用于所有委派模式。即使任务返回了预期结果，违反其中任意一项也应视为缺陷。

| ID | 不变量 | 典型破坏方式 | 检查点 |
| --- | --- | --- | --- |
| I1 | **子任务不得扩大权限**。子任务的授权范围不得超出父任务授权、项目策略与节点策略的交集。明确禁止的规则优先 | 子任务仅依据 AgentProfile 申请权限，忽略父任务的限制 | `agent.spawn` 校验、Runner 执行前复核 |
| I2 | **禁止自批**：执行者不得为自身工具调用出具有效审批决定（人工或 AI 均不允许） | 审批实例恰好由同一角色承担 | 审批决定绑定 `decider_instance_id ≠ requester_instance_id` |
| I3 | **子任务共享运行预算**。父 Run 必须扣除已经预留但尚未结算的金额，避免重复分配 | 父任务共有 5 美元，8 个实例却各自按 5 美元估算可用额度 | [原子预留](../06-observability/usage-budget.md#budget) |
| I4 | **配置可追溯**：每个实例记录实际使用的角色版本、模型绑定、策略版本、工具版本、Skill 集 | 管理员改了角色默认模型，无法解释历史实例的计费依据 | `agent_instances.config_version` |
| I5 | **引用不等于授权**：`@file`、artifact、记忆、来源引用一律不携带读取权限 | Bot 把 A 的原文引用发给 B，B 沿引用读取整个仓库 | 打开原文时二次校验，见 §10.2 |
| I6 | **取消需要执行端确认**。在收到 Runner 的停止确认前，Core 和客户端均不得将任务标记为 `Cancelled` | Core 在发出取消请求后立即将任务标记为已取消 | `CancelRequested → Cancelled` 的转换条件，见 §8.2 |
| I7 | **并行写入必须隔离** | 两个开发实例共享同一工作区提交相互覆盖 | 派发前检查 `worktree` 字段，见 §7.2 |
| I8 | **禁止静默换模型**：实际模型变化必须写 `reason` 且对用户可见；硬预算下无法给出上界就先解决计费限制 | 预算超限后擅自切换到费用较低的模型继续执行 | `usage_records.model_switch_reason` |
| I9 | **咨询无写权**：`consult` 实例只读，且不得创建可写子任务 | 咨询实例未经授权直接修改文件 | 咨询实例的工具集与 `agent.spawn` 权限 |
| I10 | **并发、深度与扇出有界**：超过上限的委派直接**拒绝**，不排队、不降级重试 | 把超限请求排进队列，永远等不到槽位 | `agent.spawn` 返回拒绝码，见 §2.5 |

## 2. 委派协议（Delegation Envelope v1）〔提案〕

### 2.1 信封字段

[Go 调用示例](../02-architecture/app-runtime.md#agents)与[模型侧委派示例](../02-architecture/core-tools.md#tool-45)都交给 Core 处理。下面列出的是内部记录的完整字段。App 解析项目和工作树，Core 从受信任的任务现场绑定身份、权限、租约和预算。调用者只指定必要的目标、角色和资料。Core 将一次委派所需的目标、输入、权限和验收条件封装为一条委派消息（Delegation Envelope）。校验通过后，Core 在同一事务中预留预算并创建子任务。下表列出消息的字段。

| 字段 | 类型 | 必填 | 语义与校验 |
| --- | --- | --- | --- |
| `envelope_id` | uuid | 是 | 信封身份 |
| `idempotency_key` | string | 是 | 重试与对账键；同键重复提交必须返回同一子任务 |
| `run_id` / `project_id` | id | 是 | 归属；跨 Run 委派不允许，跨项目必须走 §10.3 传递流程 |
| `parent_task_id` / `parent_instance_id` | id | 是（顶层 Run 除外） | 父子关系与通信边 |
| `agent_profile` | `{name, version}` | 是 | 入口可省略角色，Core 仅在已允许 default 时补齐它的名称和实际修订。所有子实例都有可追溯的版本 |
| `model_binding` | `{provider, model, reasoning, fallbacks[]}` | 是 | 派发时解析父实例当前绑定或指定模型，并验证工具、长上下文、结构化输出和多模态能力 |
| `permission_grant` | 作用域集合 | 是 | 必须是父授权的子集（I1），见 §2.5 |
| `objective` | string | 是 | 一句话交付目标；超过 1 个目标应拆多任务 |
| `context_refs` | ref[] | 否 | 引用而非拷贝；Core 按需展开（见 [上下文冲突](../03-runtime/context.md#conflicts)） |
| `constraints` | string[] | 是 | 硬约束（禁止改动、必须遵循的项目规则版本） |
| `inputs` | artifact ref[] | 否 | 已发布产物的 `id@hash`，见 §7 |
| `deliverables` | string[] | 是 | 交付物清单；决定"完成"如何判定 |
| `acceptance` | string[] | 是 | 可检查的验收条件（不是主观描述） |
| `allowed_paths` / `denied_paths` | glob[] | 是 | 路径边界；`denied` 优先 |
| `depends_on` | artifact dep[] | 否 | 按产物声明的依赖，触发就绪与过期判定 |
| `budget` | `{usd?, tokens?, seconds?, calls?, mode}` | 是 | `mode ∈ {cap, share}`，见[切分模式](../06-observability/usage-budget.md#budget) |
| `return_form` | enum | 是 | `summary` / `patch` / `report` / `decision` |
| `depth` / `max_children` | int | 是 | 由 Core 计算写入，调用方不可自行声明更小限制 |
| `worktree` | `{required, base_ref, copy_policy}` | 条件必填 | 只要 `permission_grant` 含写能力且同 Run 有 ≥2 可写实例，`required=true`（I7） |
| `created_at` | timestamp+tz | 是 | 时区必须保留 |

Core 按以下顺序检查委派请求。一旦某项检查失败，立即返回该项的失败原因。如果请求未被接纳，必须撤销已经预留的预算。

1. 解析引用和稳定 ID。
2. 检查请求的权限是否为已有权限的子集。
3. 预留预算。
4. 检查并发数、实例总数、委派深度和直接子任务数（扇出）。
5. 检查写入路径是否互斥。
6. 确认模型具备所需能力。
7. 核对 Worktree 是否满足要求。
8. 检查依赖是否就绪。

### 2.2 信封示例

```json
{
  "envelope_id": "env_01J9Z3K2",
  "idempotency_key": "run_7f3/task_api/spawn_1",
  "run_id": "run_7f3",
  "project_id": "proj_b",
  "parent_task_id": "task_chief",
  "parent_instance_id": "inst_chief_1",
  "agent_profile": { "name": "developer", "version": 4 },
  "model_binding": {
    "provider": "anthropic",
    "model": "claude-sonnet-4-5",
    "reasoning": "medium",
    "fallbacks": [{ "provider": "openai", "model": "gpt-5-codex" }]
  },
  "permission_grant": {
    "scopes": [
      { "kind": "path", "value": "services/auth/**", "write": true },
      { "kind": "exec", "value": "cargo test -p auth", "write": true }
    ]
  },
  "objective": "把 logto 登录替换为自研会话签发，保持现有 API 契约",
  "constraints": [
    "不得改动 services/billing/**",
    "遵循项目规则 rules@12",
    "不得新增第三方认证依赖"
  ],
  "context_refs": [
    { "kind": "message", "project": "proj_a", "session": "ses_a1", "message": "msg_88" },
    { "kind": "memory", "project": "proj_b", "id": "mem_policy_session" }
  ],
  "inputs": [],
  "deliverables": ["patch:services/auth/**", "report:session-design.md"],
  "acceptance": [
    "cargo test -p auth 全部通过",
    "现有 /login /refresh /logout 响应体字段不变",
    "未引入新的外部依赖"
  ],
  "allowed_paths": ["services/auth/**", "docs/session-design.md"],
  "denied_paths": ["services/billing/**", ".env*"],
  "budget": { "usd": 1.2, "tokens": 90000, "seconds": 900, "mode": "cap" },
  "return_form": "patch",
  "depth": 1,
  "max_children": 2,
  "worktree": { "required": true, "base_ref": "97c1a4e", "copy_policy": "tracked_clean_only" },
  "created_at": "2026-12-23T10:02:11+08:00"
}
```

### 2.3 生命周期

子任务状态沿用[架构稿 §10](../02-architecture/architecture.md) 的任务主状态：`Created → Queued → Running → Succeeded|Partial|Failed|Cancelled|Unknown`，中间可有 `CancelRequested`、`Recovering`。

- 已接纳的任务在等待模型、工具、审批、子任务、用户输入或节点重新连接时，必须释放并发槽。例如，若 8 个任务均在等待审批，其他符合条件的任务仍可开始执行。
- 当预算耗尽、父任务取消或节点断开连接时，`Partial` 用于表示已有部分成果。父任务可以根据这些成果决定是否追加预算并继续执行。
- 对于非幂等操作，若回执丢失且无法核实执行结果，使用 `Unknown`。只有确认操作失败时才能使用 `Failed`。详见[失败与对账](../06-observability/usage-budget.md#failure)。

### 2.4 返回契约（TaskResult）

Core 只接纳结构化报告。子实例可以调用 `agent_result`，也可以按同一结构结束最后一轮。两者都由 Core 绑定当前执行尝试，将 `summary` 映射为 `conclusion`，核查引用后补充状态和消耗。自由文本不能直接产生成功报告。

| 字段 | 说明 |
| --- | --- |
| `status` | 主状态枚举 |
| `conclusion` | 结论，建议 ≤ 400 字；细节进 artifact |
| `evidence` | 可解析引用数组（消息、命令输出、文件区间、检查结果）；不允许"我验证过了"这类无引用断言 |
| `artifacts` | 产出物 `id@hash` 及类型 |
| `changes` | 相对基线的补丁引用，**不是**工作区路径快照 |
| `verification` | `{ran: [...], not_run: [...]}`；未执行的检查必须显式列出（架构稿 §7） |
| `open_questions` | 未解决项，可转 `consult` 或用户 |
| `blocker` | 阻塞原因 + 需要的具体授权，便于父任务一次追加到位 |
| `consumed` | 四维消耗 + 预留释放量 |
| `config_version` | 实际使用的角色/模型/策略版本 |

### 2.5 拒绝码

拒绝时返回代码与结构化原因，不排队、不自动降级。已接纳任务等待依赖单独列示。

| 拒绝码 | 触发 | 系统应做 |
| --- | --- | --- |
| `PERMISSION_NOT_SUBSET` | 子授权 ⊄ 父授权 | 拒绝 + 指出越界项；如需授权回父任务走申请流程 |
| `SELF_APPROVAL` | 决策实例 == 请求实例 | 拒绝（I2） |
| `CONCURRENCY_EXCEEDED` / `RUN_LIMIT_EXCEEDED` | 实际可用槽不足 / Run 总量超限 | 拒绝超出项并说明原因，不排队（拟议拒绝码） |
| `DEPTH_EXCEEDED` / `FANOUT_EXCEEDED` | 超深度 3 / 直接子任务 16 | 拒绝（I10） |
| `BUDGET_UNAVAILABLE` | 预留失败或价格未知且硬预算 | 拒绝或转 `Partial`，附原因 |
| `PATH_CONFLICT` | 与同 Run 其他可写实例路径重叠且无 Worktree | 拒绝并要求 `worktree.required=true` |
| `WORKTREE_UNAVAILABLE` | 非 Git 目录且快照后端不可用 | 拒绝并行写，允许串行 |
| `MODEL_CAPABILITY_MISSING` | 无工具/无结构化输出/上下文不足 | 拒绝并列出缺失能力，不得静默换模型 |
| `DEPENDENCY_UNRESOLVED` | `depends_on` 产物未发布或 hash 不匹配 | 置 `Queued` 并记录等待原因 |
| `PAYLOAD_NOT_ALLOWED` | 跨项目内容未获传递授权 | 拒绝 + 保留查找结果（§10.4） |

### 2.6 开发者操作

**① 定义角色**（项目级 `.harness/agents/developer.yaml`，字段为草案）：

```yaml
name: developer
version: 4
mission: 在指定目录完成编码改动并通过项目规则定义的检查
permission_ceiling: [{kind: path, value: "**", write: true}]
tools: [read_file, write_file, grep, exec, git_diff, artifact_publish]
skills: [code-review-checklist]
mcp: []
may_delegate_to: []
max_instances: 4
delegation_depth: 1
context_policy: {include: [project_rules, acceptance, inputs], exclude: [unrelated_session]}
budget_default: {usd: 1.0, tokens: 80000, seconds: 900}
```

**② 只看信封不花钱**：给自己一个 dry-run 入口，是协议评审最省时间的抓手。

```text
qhcode run --agent main --dry-run --json "把 logto 换成自研会话"
```

期望：输出将派发的信封列表、每个信封的权限交集结果、预算预留总额、Worktree 规划。**不调用任何模型**。〔拟议〕

**③ 检查运行中的树**：

```text
qhcode task tree --run run_7f3 --json
qhcode task logs task_api --follow
qhcode agent inspect inst_dev_2 --json     # 配置版本、实际模型、权限、消耗
```

## 3. Agent 间通信

消息类型与允许方向。通信只在同一 Run 的实例图内成立；跨 Run 只能通过父任务或用户。

| 消息 | 方向 | 是否持久化 | 说明 |
| --- | --- | --- | --- |
| `instruction.append` | 父 → 子 | 是 | 纠偏指令，见 §8 |
| `question` / `answer` | 子 → 父 / 父 → 子 | 是 | 提问不得阻塞槽位；超时置 `blocked` 上报 |
| `consult.request` / `reply` | 任意 → 只读专家 | 是 | 见 §9 |
| `artifact.publish` / `supersede` | 任意 | 是 | 触发依赖就绪与过期（§7） |
| `vote` / `dissent` | 辩论实例 → 主持 | 是 | 见 §6 |
| `blocker` | 子 → 父 | 是 | 必须带"需要什么授权/输入" |
| `handoff.offer` / `handoff.accept` | 实例 → 实例 | 是 | 见 §8.3 |
| `cancel` | 父 → 子（递归） | 是 | 传播 + 等待确认 |

规则：

1. **通信范围**。系统根据 `parent_instance_id` 和显式委派关系确定收发双方。默认情况下，消息只能在父子实例之间传递。同级实例之间的通信需要由主持实例明确授权，禁止默认开放所有实例之间的通信。
2. **广播有上限**：显式广播限于同一 Run 内的辩论/评审组，其余一律点对点。初值：单次广播 ≤ 8 实例〔待实测〕。
3. **消息不携带权限**（I5）：收到的内容不能提升自身授权。
4. **通信不替代产物**：结论必须落到 `TaskResult` 或 artifact，聊天记录不作为交付证据。
5. **防互相等待**：任何 `question` 必须有超时与升级路径，禁止两个实例对等等待造成死锁。

## 4. 编排

### 4.1 模式

| 模式 | 终止条件 | 失败语义 | 成本特征 | 备注 |
| --- | --- | --- | --- | --- |
| 直接委派 | 子任务终态 | 子任务失败后，父任务可重新委派一次 | 1× | 默认 |
| 并行扇出 | 全部子任务终态或父取消 | 部分失败 → `Partial` | N×，需预算切分 | 只读可共享获准基线，并行写入使用独立工作树或快照 |
| 串行链 | 末环终态 | 在失败步骤停止，保留此前已完成的产物 | N× | 依赖以产物声明 |
| 审查-修复循环 | 通过 / 次数上限 / 预算上限 | 达上限 → `Partial` + 未解决项 | 不确定，必须设 `cap` | 初值上限 3 轮；同一失败签名重复出现必须停止并升级〔待实测〕 |
| 辩论 | 裁决完成 / 轮数上限 / 费用上限 | 无裁决 → 保留少数意见与证据 | 高（角色数 × 轮数） | 见 §6 |
| 后台任务 | 独立终态 | 不阻塞父任务，结果进入收件箱（inbox） | 独立预算 | 父任务可在执行期间取消 |

<a id="limits"></a>

### 4.2 调度限额（初值，全部〔待实测〕）

| 限额 | 初值 | 理由 | 可调维度 |
| --- | --- | --- | --- |
| 每 Run 最多 Agent | 32 | 限制单次请求产生的预算预留和记账开销 | 项目 |
| 全局同时运行 | 8 | 本地模型与磁盘 IO 的主要瓶颈 | 节点、供应商 |
| 委派深度 | 3 | 3 层之后上下文损耗大于收益 | 项目 |
| 直接子任务 | 16 | 便于追踪同一父任务下的子任务 | 角色 |
| 单实例最大工具调用 | 200 | 防止工具调用无限循环 | 角色 |
| 同类连续失败 | 3 → 暂停并报告 | 避免反复失败产生额外费用 | 全局 |

**Core 会拒绝超出并发上限的新增实例，并逐项说明原因。** 被拒绝的请求不会排队。并发上限的具体数值仍需实测。

假设并发上限为 8，用户一次申请启动 13 个 Agent，且其他条件均已满足。实际接纳的数量取决于当前已经运行的实例数。

| 当前运行的实例 | 可再启动 | 本次接纳 | 本次拒绝 |
| --- | --- | --- | --- |
| 0 | 8 | 8 | 5 |
| 3 | 5 | 5 | 8 |

- Core 在同一事务中核对限额和预算预留。响应列出已接纳的实例，并逐项说明被拒绝的对象、原因、上限和可用数量。被拒绝的实例不创建任务、工作树或待启动记录，也不占用预算。
- 即使随后有空闲的并发槽，已拒绝的实例也不会自动启动。重发原请求会返回原结果。用户可以另行提交请求，或主动分批执行。已经接纳的任务按[运行时状态](../03-runtime/runtime.md)等待依赖、审批或恢复。
- 如果预算不足，或委派深度、直接子任务数、本次 Run 的实例总数超出限制，Core 也应分别说明原因。不得将已拒绝的请求标记为等待依赖。

### 4.3 失败后的下一步

工具调用失败时，AI 按[重试规则](../03-runtime/tool-runtime.md#retry)决定是否再次调用。连接失败、首字节超时或收到 429、5xx 响应时，应先核实服务是否受理原请求，并遵守退避策略和预算限制。

参数变化时必须重新审批。模型能力不足时，Core 拒绝请求并提示更改模型绑定。模型请求的传输恢复遵循[网关契约](../03-runtime/model-gateway.md)。父任务是否重新委派失败的子任务，需要单独判断。

## 5. 预算

子任务按 `cap` 独立限额或 `share` 共享父池，两种模式都从同一 Run 原子预留。未结算金额继续占用预算。四维额度、切分模式、预留流程、SQL、价格未知及操作示例统一见[用量、预算与费用对账](../06-observability/usage-budget.md#budget)。

## 6. 辩论

配置〔提案〕：

```json
{
  "kind": "debate",
  "participants": [
    { "role": "developer", "count": 3 },
    { "role": "chief_engineer", "count": 1 },
    { "role": "reviewer", "count": 1 }
  ],
  "proposal_rounds": 2,
  "anonymous_exchange": true,
  "cross_examination_rounds": 1,
  "judge": { "role": "chief_engineer", "mode": "ruling" },
  "budget": { "usd": 4.0, "mode": "cap" },
  "stop_on": ["converged", "rounds_exhausted", "budget_exhausted"]
}
```

一次辩论分为五个阶段。

1. 参与者独立提交提案。提交前不能查看其他人的方案。
2. 主持实例隐藏作者身份，向参与者分发论据和证据。
3. 参与者针对具体提案相互质询，并引用证据。
4. 裁决者依据公开的论据和证据作出决定。
5. 系统保留少数意见及其依据。

硬要求：

- **保存公开论据、证据、立场变化与少数意见**（架构稿 §5）。立场变化用记录表，不允许只留最终结论：

```json
{ "instance": "inst_dev_2", "round": 2, "claim": "无需独立会话表",
  "evidence_refs": ["artifact:bench@9ab", "msg_88"], "prior_position": "claim@round1",
  "change_reason": "匿名交换中对方给出迁移成本证据" }
```

- **追踪观点变化。** 二轮质疑沿用第一轮的角色并关联原记录。向活跃实例追加质疑，已结束的任务由新实例接收新要求。跨 Run 的辩论单独计入新运行。
- **裁决不得抹掉少数意见**：裁决结果附少数意见条目与理由。
- **成本封顶**：`budget.mode=cap` 必填；每轮开始前检查，剩余不足一轮则直接进裁决（若裁决需要模型调用而预算不足，输出 `Partial` + 已有论据）。
- **证据不足时保留不确定性**。将无法判定的结论标记为 `unknown`，不得据此生成确定的结论。

## 7. 按产物依赖编排

<a id="71-为什么按产物而不是按任务"></a>

### 7.1 以产物判断依赖是否就绪

上游任务即使已标记为 `Succeeded`，下游任务仍可能收到不完整的文件、过期版本或格式不符的输出。因此，下游任务必须核对实际产物的版本、完整性和格式，满足依赖条件后才能开始执行。这样可以在合并前发现问题。

产物声明：

```json
{
  "id": "art_session_design",
  "kind": "report",
  "uri": "artifact://proj_b/run_7f3/session-design.md",
  "hash": "sha256:9ab41c",
  "produced_by": "inst_dev_2",
  "scope": "proj_b",
  "consumer_contract": { "schema": "doc/session-design@1" },
  "invalidated_by": ["art_api_patch"]
}
```

就绪规则：`ready(task) = ∀ dep ∈ task.depends_on: dep.published ∧ dep.hash 匹配 consumer_contract`。

过期规则：任一产物发布新版本 → 所有 `invalidated_by` 命中或有消费关系的下游标 `stale`。初值行为：标 `stale` 并**询问**是否重算（`auto_recompute: ask`），只有用户或父任务配置为 `auto` 时才自动重算受影响子图。〔待实测：自动重算的预算突发是否可接受〕

### 7.2 Worktree 必备规范

本节只说明委派时需要检查的工作树条件。工作树的身份、并发限制、清理和紧急修复流程详见 [worktrees.md](../05-workspace/worktrees.md)。两处描述如有差异，以 worktrees.md 为准，并据此修订本节。

并行写的前置流程（缺一项即非法派发）：

1. 创建前记录基线 `base_ref` + 未提交修改清单 + 未跟踪文件清单。
2. 根据 `copy_policy` 确定复制范围。默认策略 `tracked_clean_only` 只复制未修改的受跟踪文件，并排除敏感信息。复制未提交的改动需要显式授权。
3. 子工作区产出**相对基线的补丁**（`git format-patch` 或 RFC 6902 JSON Patch），不产出整个目录快照。
4. 合并队列逐个检查：当前版本是否仍是基线、路径是否重叠、内容冲突。**禁止静默覆盖**。
5. 冲突路由优先级：原实例 → 首席工程师（`consult`）→ 用户。
6. 保留可恢复变更集；恢复前检查基线之后是否有人工作业。

Worktree 共享 Git 元数据，安全隔离另行实施（架构稿 §7）——不要把它宣传成沙箱。

示例 DAG：

```text
chief(约束裁决)
  ├─ design:report ──────────────┐
  ├─ api:patch ──┐               │
  └─ ui:patch    │               │
reviewer(consume 三者) ←─────────┘
merge_queue(逐个 patch 检查) → 验证(遵循项目规则) → 汇总
```

## 8. 任务纠偏与交接

### 8.1 纠偏操作

| 操作 | 生效边界 | 副作用处理 |
| --- | --- | --- |
| `instruction.append` | 下一个模型调用前；若正在等工具，则工具返回后 | 记录到实例消息流，标记为"用户/父修正"，优先级高于旧指令（见 [来源优先级](../03-runtime/context.md#conflicts)） |
| `cancel` | 禁止后续派发并通知执行端 | 传播到活动后代，确认前状态为 `CancelRequested`（I6） |
| 用户续聊 | 用户主动停止且确认 `Cancelled` 后发送新消息 | 新建任务和实例，复核版本、预算与授权，保留原停止记录 |
| `retarget` | 安全边界 | 换模型/换角色，必须写 `reason`（I8） |
| `supersede` | 立即 | 作废该任务与下游 `stale` 产物，重派新任务 |

已下发但未回执的操作**不可撤回**：写进对账清单，结束时如实告知（远程未知结果不重试，见 [失败与对账](../06-observability/usage-budget.md#failure)）。

### 8.2 状态机约束

`CancelRequested → Cancelled` 只能由 Runner 的停止确认触发。断线时 `CancelRequested` 停留，UI 与 CLI 必须显示"已请求取消，未确认"。这是验收用例 A-07 的核心。

### 8.3 交接包（Handoff Packet）

用于换实例、换模型、父任务重派、用户接手：

```json
{
  "task_id": "task_api",
  "objective": "…",
  "done": ["会话表迁移已提交至 worktree 分支"],
  "doing": ["refresh 令牌轮换"],
  "open": ["并发续期竞态未验证"],
  "artifacts": ["art_api_patch@sha256:1f2c"],
  "workspace": { "worktree": "wt_task_api", "base_ref": "97c1a4e",
                 "uncommitted": ["services/auth/session.rs"], "untracked": [] },
  "budget_remaining": { "usd": 0.42, "tokens": 12000 },
  "approvals": [{ "id": "appr_9", "scope": "exec: cargo test -p auth",
                  "binding": { "params_hash": "…", "baseline": "97c1a4e" },
                  "expires_at": "…", "valid_after_handoff": false }],
  "blockers": [],
  "next_steps": ["修复竞态", "跑 cargo test -p auth"]
}
```

交接规则：

- 交出方必须先停止写（否则两实例并发写同一 Worktree，直接违反 I7）。
- 接手方继承权限**上限**，不得放大（I1）；`approvals` 中 `params_hash` 或 `baseline` 变化的条目自动失效，需重审。
- 未提交的改动必须通过工作树或补丁交接。仅在消息中描述修改过的文件，无法保证接收方取得相同的代码版本。
- 如果交接时任务处于 `Unknown` 状态，交接包必须突出显示尚未核实的操作。接手方须先核对这些操作的结果，再继续修改。

## 9. 专家咨询（consult）

| 维度 | 委派（delegate） | 咨询（consult） |
| --- | --- | --- |
| 目的 | 产出交付物 | 获取判断/证据 |
| 权限 | 可含写 | **只读**，不得创建可写子任务（I9） |
| 预算 | 独立或共享子预算 | 计入请求方预算，通常很小 |
| 产物 | artifact | `reply`（结论 + 证据 + 残余风险） |
| 槽位 | 占并发槽 | 占并发槽，但等待时释放请求方槽位 |
| 取消 | 随父取消传播 | 随请求方取消 |
| 超时 | 受预算与时间约束 | 初值 10 分钟，超时返回 `unknown`〔待实测〕 |
| 深度 | +1 | +1，但不得继续委派 |

出现以下任一情况时，应通过 `consult` 征询专家意见。

- 无法自动解决合并冲突，或连续 3 次出现相同的失败特征。
- 改动可能涉及 `denied_paths` 中的受限路径，或需要跨项目操作。
- 需要作出架构或数据模型决策，或涉及凭据、权限、对外发送等敏感操作。

协议：

```json
// consult.request
{ "question": "会话续期用共享锁还是乐观并发？约束是现有 SQLite 单写",
  "evidence_refs": ["artifact:bench@sha256:9ab", "msg_142"],
  "options": ["乐观并发 + 版本列", "共享锁 + WAL"],
  "need": "decision_with_tradeoff" }

// consult.reply
{ "conclusion": "乐观并发 + 版本列", "evidence_refs": ["…"],
  "residual_risk": "高并发写场景需压测验证", "unknown": ["SQLite 版本差异"] }
```

安全注意：咨询实例读取的材料同样按权限裁剪；若请求方无读权，咨询也无法带回该内容。

## 10. 全局 Bot 与跨项目检索权限

### 10.1 三层授权分离

| 层 | 授权对象 | 即使 Bot 有记忆也不能替代 |
| --- | --- | --- |
| 检索 | 读哪些项目的哪些会话/记忆 | 召回前先过滤（架构稿 §4） |
| 派发 | 在目标工作区新建 Session 和首个 Run、任务，无需读取已有对话 | 目标项目及工作区的派发授权 |
| 执行 | 该任务的工具、路径、节点、网络 | 独立审批，且不得自批（I2） |

决策类工作可交给独立审批 Agent 在明确授权范围内做实决，**执行者不能自批**。

[Bot 派发与回传](session.md#dispatch)区分在目标工作区新开会话与会话内委派子任务。派发不依赖下节检索。只有要求使用历史资料时才按[来源策略](session.md#sources)和授权筛选，目标工作区后续对话不会沿派发关系自动回传。

### 10.2 检索流程

1. 解析请求范围（用户身份 → 可访问项目集合）。
2. **召回前过滤**：索引查询带权限谓词，而不是先查再筛（避免无权内容进入上下文）。
3. 摘要仅用于定位；重要结论必须回到原文。
4. 打开原文时**再次校验**（权限可能已变更、来源可能已删除）。
5. 保留来源项目、会话、消息 ID、时间与时区；跨项目读取写 `audit_logs`。
6. 引用展示名解析为稳定 ID（`@project`、`@session`、`@agent`、`@task`、`@file`、`@node`）；重名、目标不明确或影响多个项目时，**先展示范围**再动作。

### 10.3 跨项目内容传递

示例：从 A 找登录方案，在 B 实现。传递不是"转发引用"，而是一次受限传输：

```json
{
  "kind": "cross_project_transfer",
  "from_project": "proj_a", "to_project": "proj_b",
  "payload": [{ "kind": "message_excerpt", "message": "msg_88",
                "fields": ["text"], "redact": ["secret", "token"] }],
  "purpose": "B 的会话签发重设计",
  "dest_provider": { "provider": "anthropic", "model": "claude-sonnet-4-5" },
  "approval": "required"
}
```

检查项：A 的导出限制 → B 的接收范围 → 模型供应商出站规则（项目数据出站限制，架构稿 §5）→ 最小必要片段。B 获得批准传入的内容，**不能沿引用取得 A 的全部权限**（I5）。

### 10.4 受阻降级

如果没有传递权限，系统保留“A 的查找结果”作为本次 Run 可查阅的证据，并明确指出受阻的步骤、缺少的授权和授权申请对象。**不得用摘要或记忆代替原文作为实现依据。**

### 10.5 Bot 能力 × 所需授权

| 能力 | 需要的授权 |
| --- | --- |
| 列项目 / 看任务 | 限当前身份获准的目录元数据和任务状态，派发回执不授予会话读取权 |
| 搜会话 / 读原文 / 取记忆 | 项目检索授权（召回前过滤 + 打开再校验） |
| 派发、追加指令、取消 | 目标项目派发授权 + 预算 |
| 读取成果 | 产物所在范围读权 |
| 在项目内会话调用同一 Bot | 沿用该会话与项目的限制（身份不带来提权） |

## 11. 多模型路由

### 默认助手与自定义角色〔提案〕

[Core 的内联角色与预设](../02-architecture/app-runtime.md#subagents)共用同一派发流程。启用委派时，Core 自动提供 default。Delegates 追加专业角色，空列表表示没有额外角色。合并后统一核验授权，省略角色时使用获准的 default，未知角色不会回退到 default。

角色解析按字段独立进行。ModelID 留空时跟随直接父实例当前使用的连接和模型。未声明工具时继承直接父实例的候选，显式工具集合替换继承值。自定义提示词只用于本角色。每次派发创建独立实例，强制约束、交付要求和对证据的核验始终保留。详见[工具权限](../02-architecture/core-toolsets.md#host)和[指令组装](../02-architecture/core-prompt.md#prompt-agents)。

### 用户自建角色与模型绑定〔提案〕

用户在 Agent 管理中创建「翻译家」，填写职责和提示词（例如「译成英文，保留代码块、路径和参数」），从已配置的供应商中选定擅长翻译的模型，设置工具、记忆和是否允许其他 Agent 委派。选择固定绑定时只调用所选模型。另建「润色师」可复用同一模型并使用不同提示词。翻译、润色都沿用通用角色配置，无需专门的模型类别。

| 入口 | 实例与结果 |
| --- | --- |
| 普通对话中直接要求翻译 | 当前模型完成，无需先创建角色 |
| 用「翻译家」新建会话（[待评审入口](../09-decisions/decisions.md#open-design)） | 该角色担任主 Agent，后续对话遵循本会话的[来源策略](session.md#sources) |
| 选区调用或 @翻译家 | 新建临时实例，只传选中文字、明确要求和获准的引用。结果返回预览，不替换主模型，不自动覆盖原文 |
| 主 Agent 委派 | 在允许委派的范围内创建子任务，返回译稿。写回文件另验权限，不因能翻译而获得写权 |

〔待实测〕连续两次翻译不同选区，核对实际模型、传入片段与费用。第二次请求不含第一次译稿或未选中的上下文。固定模型不可用或出站受限时保留原文并说明原因，不静默转给其他供应商。

### 路由策略

| 路由 | 行为 | 何时允许自动切换 |
| --- | --- | --- |
| 固定 | 只用声明的 provider/model | 否 |
| 显式备用 | 按预声明链回退 | 是（链内） |
| 成本优先 | 在满足能力门的候选中取最便宜 | 是，但硬预算下必须能给出上界 |
| 自适应 | 按历史成功率/成本动态选择 | 仅开 shadow 记录期，切前必须过数据出站限制〔待实测〕 |

记录要求：实际模型、切换原因、缓存使用（命中量）、失败费用。按项目、会话、角色、任务、模型、供应商六个维度汇总。能力门在派发前检查（`MODEL_CAPABILITY_MISSING`）。模型绑定按用途分开：聊天 / Bot / 开发 / 审批 / 摘要 / 记忆提取 / 向量检索。

## 12. 开发者操作手册（端到端）

```text
1. 写角色        .harness/agents/<name>.yaml（权限上限、可委派角色、预算默认）
2. 项目绑定      .harness/project.yaml 里覆盖 provider/model/预算/规则版本
3. 写委派模板    在任务模板里固定 objective/acceptance/deliverables/denied_paths
4. dry-run       qhcode run --dry-run --json "…"  看信封、权限交集、预留总额、Worktree 规划
5. 冒烟          fixture 项目（含未提交修改）跑一次扇出，检查修改被保留、补丁可合并
6. 协议单测      见 §13 用例表；预算用例必须并发跑
7. 加一条 eval   见 诊断与评测 §2（含失败用例，不只是成功路径）
```

建议按以下顺序排查委派失败的原因。

1. 查看 `task.tree`，确定哪些子任务尚未完成，以及它们正在等待的依赖。
2. 根据拒绝码检查权限、预算和委派深度。
3. 查看 `context` 快照，确认模型是否收到了所需的材料。
4. 结合模型输出和执行记录核实结果，详见[调试与评测](../06-observability/diagnostics.md#debug)。

## 13. 验收用例

| ID | 前置 | 操作 | 期望 |
| --- | --- | --- | --- |
| A-01 | 父实例只读 | 子实例请求写权限 | `PERMISSION_NOT_SUBSET`；不创建子任务（I1） |
| A-02 | 审批实例由同一角色承担 | 该实例请求审批自身工具调用 | `SELF_APPROVAL`，拒绝判决并记录安全事件（I2） |
| A-03 | Run 预算 5，8 个并发子任务各预留 1.2 | 同时提交 | 第 5 个起 `BUDGET_UNAVAILABLE`；预留总额不超过预算（I3） |
| A-04 | 运行中修改角色默认模型 | 查历史实例 | 历史实例仍显示旧 `config_version`（I4） |
| A-05 | A 项目消息无传递授权 | Bot 在 B 项目派发并要求引用 | `PAYLOAD_NOT_ALLOWED` + 保留 A 的查找结果 + 说明受阻步骤 |
| A-06 | 两个可写实例同 Run | 其中一个信封 `worktree.required=false` | 拒绝 `PATH_CONFLICT`／要求 Worktree（I7） |
| A-07 | 取消后 Runner 断线 | 观察状态 | 保持 `CancelRequested`，不显示 `Cancelled`（I6） |
| A-08 | 硬预算 + 价格未知 provider | 派发 | 拒绝并提示计费限制；不切到便宜模型（I8） |
| A-09 | 深度已达 3 | 再请求委派 | `DEPTH_EXCEEDED`，不排队（I10） |
| A-10 | 咨询实例 | 请求写文件 / 再派子任务 | 拒绝（I9） |
| A-11 | 扇出 3 个补丁路径重叠 | 合并队列 | 冲突路由到原实例/首席，无静默覆盖 |
| A-12 | 已发布产物被 supersede | 下游未运行时到达 | 下游标 `stale`，按策略询问或重算 |
| A-13 | 交接包中 `params_hash` 变化 | 接手方执行原审批 | 审批失效，需重审 |
| A-14 | 父任务有未提交修改 | 派发子任务 | 基线记录含脏文件清单；复制未提交的改动需要显式授权 |
| A-15 | 审查-修复循环 | 注入同一失败签名 | 3 轮后停止并升级，避免耗尽预算 |
| A-16 | 辩论费用上限 4 美元 | 角色数 5 × 2 轮 | 达上限即进裁决；输出含少数意见 |
| A-17 | 8 个空槽，13 个合格实例同时申请 | 重发同一批后释放 1 个槽 | 接纳 8 个，逐项说明 5 个拒绝原因，释放后被拒项仍不启动且无预留 |
| A-18 | 会话工具集排除 agent_spawn | Chat 后检查模型请求并尝试未授权角色 | 隐藏 agent_spawn，直接请求也不能派发，不泄露角色目录 |
| A-19 | 主模型只能协调，审查员可读文件 | 主模型派发后直接给出草稿，审查员稍后完成 | 等待期间释放槽，自动把报告交给主模型再生成，最终仅提交一条正式答复 |
| A-20 | 同一请求指定两项 DelegateTo | 第一项已接纳时重启，同键重发，第二项因额度拒绝 | 第一项只有一个实例和一次预留，第二项没有子任务。保留第一份有效报告，汇总为 Partial 并说明缺口 |
| A-21 | 两个报告逆序到达 | 父任务取得一个结果后断开再恢复 | 补回另一项，每份报告只交付一次，主模型按声明顺序看到指定任务结果 |
| A-22 | 会话禁止文件读取 | 要求只读代码审查，或在运行中撤权 | 缺少必需能力时创建失败。运行中撤权后旧引用、动态加载和子任务都不能继续读文件 |
| A-23 | 启用委派，分别省略 Delegates、传空列表、追加 reviewer | 只传任务派发，再显式传入拼错的名称 | 首次选 default，第二次拒绝。无副作用的失败不新增任务或预留 |
| A-24 | 父模型 M1，自定义角色固定 M2，另有只写提示词的角色 | 父模型切换到 M3 后分别派发，重启再续接旧实例 | 新 default 和只写提示词的角色使用 M3，固定角色使用 M2。原有 M1 子实例仍用 M1 |
| A-25 | 同会话包含默认助手、精确工具角色和 None 角色 | 查三个子实例真正发给模型的首轮请求 | 分别看到获准的父级候选中应默认加载的工具、仅指定工具和空集。各自使用自己的指令，不含父级私有提示和完整历史 |
| A-26 | 项目策略仅授权 test_auditor，固定模型已失效 | 先省略角色，再指定 test_auditor | 第一次拒绝未授权的 default，第二次说明固定模型不可用。两次都不擅自切换角色或模型 |
| A-27 | 追加自定义角色并重开会话 | 核对模型角色目录及省略 role 的调用 | default 只出现一次，仍继承父实例的模型和工具。旧会话按原快照复核，不自动扩大范围 |
| A-28 | 自定义名称占用 default | 用内联角色或已保存的同名角色创建会话 | 返回 ErrInvalid，不能替换内置助手 |

其中 3 条给出可执行步骤（`qhcode` 为拟议命令，`fixture/` 为自建最小项目）：

```bash
# A-03 预算不超卖：并发提交 8 个子任务
qhcode run --budget-usd 5 --and-parallel 8 --json "把 fixture 拆成 8 个小重构" > /tmp/run.json
jq '.tasks[] | select(.rejection == "BUDGET_UNAVAILABLE") | .task_id' /tmp/run.json | wc -l   # 期望 >= 1
qhcode session usage --run "$(jq -r .run_id /tmp/run.json)" --json \
  | jq '.reserved_usd + .pending_usd + .settled_usd <= 5'                                    # 期望 true

# A-06/A-14 Worktree 必备：脏工作区下扇出
echo "// local edit" >> fixture/services/auth/session.rs
qhcode run --agent main --json "在 fixture 里并行做两个小改动" --no-worktree   # 期望 PATH_CONFLICT
qhcode task tree --json | jq '.tasks[].worktree.base_ref'                      # 期望非空且基线含脏文件记录

# A-07 取消不撒谎：先取消再断网
qhcode task cancel task_api --json
qhcode node disconnect --node local-1     # 期望任务停在 CancelRequested，重复查询仍是 CancelRequested
```

## 14. 权衡

| 决定 | 选择 | 理由 | 代价 | 何时重新评估 |
| --- | --- | --- | --- | --- |
| 调度拓扑 | 单逻辑 Core 统一调度 | 预算与权限只有一个权威账本 | 主机离线即停 | 出现长期离线自治/数据驻留/跨组织再评估联邦 |
| 并行写隔离 | Worktree 必备 | 冲突在合并阶段可判定，保留用户原改动 | 磁盘与初始化成本；子模块/大仓库慢 | 非 Git 项目改用快照后端 |
| 依赖粒度 | 按产物 DAG | 就绪与过期可验证 | 需要产物契约与 hash 管理 | 产物契约维护不了时退回任务 DAG |
| 辩论 | 有费用上限的可选模式 | 提高决策质量，但成本非线性 | 角色数 × 轮数费用；新增轮次可能无法提供有效证据 | 实测收益 < 单实例+审查时默认关闭 |
| 咨询 vs 委派 | 咨询只读 | 防止咨询实例越权修改文件或引发并发写入 | 需要实施时多一次授权往返 | 若往返 > 收益则允许预约式升级 |
| 全局检索 | 召回前过滤 + 打开再校验 | 无权限内容不进上下文 | 索引查询需带权限谓词，增加实现复杂度 | 索引规模/权限模型变化时 |
| 路由 | 默认固定或显式备用链 | 可预算、可解释 | 无法自动选择费用最低的模型 | 成本优先策略能够可靠估算费用上限后 |
| 限额 | 32/8/3/16 硬拒绝 | 上限清晰、可解释 | 大任务需要用户手动分批 | §15 实测后调整 |

## 15. 待实测清单

| 假设 | 测量方法 | 门限 | 当前判断 |
| --- | --- | --- | --- |
| 8 个实例并发时磁盘负载和模型配额均在允许范围内 | 8 并发扇出 × 20 次，记录 IO 与 429 率 | 429 率 < 5% | 未验证 |
| 深度 3 足够 | 记录 ≥4 层请求的动机分类 | 无真实需求占比 > 95% | 未验证 |
| 审查-修复 3 轮收敛 | 注入 20 类失败签名 | 收敛率 vs 升级率 | 未验证 |
| 辩论收益 | 5 实例辩论 vs 单实例+审查，同 eval 集 | 质量提升 > 成本增幅 | 未验证 |
| `ask`（过期不自动重算）可接受 | 统计 `stale` 未处理比例 | < 10% | 未验证 |
| 子预算 1.2 缓冲 | 记录 `actual / estimate` 分布 | P90 ≤ 1.2 | 未验证 |
| 咨询超时 10 分钟 | 统计 reply 延迟分布 | P95 < 10min | 未验证 |
| 广播上限 8 | 辩论规模实验 | 无广播风暴或上下文溢出 | 未验证 |

测量脚本建议落在 `fixtures/perf/`，结果连同命令、日期写入本表（届时标签改为〔已实测〕）。

## 16. 参考链接

### 子 Agent 配置的实现对照

以下按本地源码修订核对，未运行参考项目的测试。对应的 Quail 约定见[默认与自定义子 Agent](../02-architecture/app-runtime.md#subagents)。

| 参考实现 | 核对位置 | 对本设计的影响 |
|---|---|---|
| DeepSeek Harness `9e7a0955611d` | `packages/subagent/subagent/src/child-agent.ts` 的 resolveChildAgentOptions、applyChildComposition，以及 `tests/activation-presets.spec.ts` | 未选择独立预设时可沿用父级组合。模型从当前绑定和显式选项解析。Quail 默认继承模型和工具，单独构建子任务指令 |
| Alma `ffd0e5582181` | `shared/lib/managedAgents.ts` 的 resolveTaskModel，`electron/tools/agentExecutor.ts` 的 getToolsForSubagent，`server-go/internal/subagentprompt/subagentprompt.go` 的 Build | 采用角色固定模型优先、角色提示词和任务输入分离的思路。Alma 的 general-purpose 有独立工具清单，Quail 的 default 跟随实际父实例 |

内部： [文档目录](../README.md)（项目总览） · [architecture.md](../02-architecture/architecture.md)（架构稿） · [worktrees.md](../05-workspace/worktrees.md)（Worktree 与并行开发现场） · [code-review.md](../05-workspace/code-review.md)（审查与合并） · [diagnostics.md](../06-observability/diagnostics.md)（含 V2 第 20–22、25、26 节的新位置）

立项讨论中查阅的外部规范与资料（本文只引用其公开规范，不声称其结论直接适用于本仓库）：

- Git worktree：<https://git-scm.com/docs/git-worktree>
- JSON Patch（RFC 6902）：<https://www.rfc-editor.org/rfc/rfc6902>
- 幂等键（IETF 草案）：<https://datatracker.ietf.org/doc/draft-ietf-httpapi-idempotency-key-header/>
- SQLite 事务与隔离：<https://www.sqlite.org/lang_transaction.html>
- [Go 上下文取消与完成确认](https://pkg.go.dev/context#CancelFunc)
- Multiagent Debate（Du 等）：<https://arxiv.org/abs/2305.14325>
- MetaGPT（多角色协作）：<https://arxiv.org/abs/2308.00352>
- ReAct（工具与推理循环）：<https://arxiv.org/abs/2210.03629>
- Building effective agents：<https://www.anthropic.com/engineering/building-effective-agents>
- W3C PROV-O（来源追踪）：<https://www.w3.org/TR/prov-o/>
- OpenTelemetry GenAI 语义约定：<https://opentelemetry.io/docs/specs/semconv/gen-ai/>
