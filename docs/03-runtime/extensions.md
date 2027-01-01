# 扩展系统与信任边界

[文档目录](../README.md) · [工具清单](tools.md) · [工具运行时](tool-runtime.md) · [权限](../05-workspace/permissions.md) · [Skill 与 MCP 调研](../08-research/skills-mcp-research.md)

**设计稿，尚未实测。** 扩展可以向 Agent 提供操作说明、工具或事件回调。例如，一个 Skill 可以说明如何检查代码，但是否允许读取项目文件，仍由 Core 根据当前授权决定。

Core 根据扩展的来源和版本判断是否可信。工具运行时在每次实际调用之前检查权限。以下命令、字段和数值均为提案。

## 1. 工具与四类扩展的边界

| 扩展 | 是什么 | 权限上限 | 生命周期 | 版本与漂移 | 失败隔离 |
| --- | --- | --- | --- | --- | --- |
| Tool | 原子操作（内置或扩展），统一工具运行时 | 声明式能力，运行前逐次裁决 | 随工具注册表 | `tool@version`，接口变更需重评 | 超时/异常不崩 Core |
| Skill | 流程与知识（说明性），**只能申请已允许工具** | 不得提权；不能改规则 | 会话/项目加载 | `skill@version` | 说明性失败只影响本步 |
| MCP | 外部工具服务 | 隔离运行；只在被授予的能力内 | 连接级别 + 工具列表 | `mcp_tools_hash`，定义变化后**重新评估** | 独立进程/连接，连接不稳定时不阻塞调度 |
| Hook | 事件回调 | 不得提权，不得修改权限决定 | 按事件点 | `hooks_version` | 超时跳过并记录 |
| Plugin | 打包的扩展集合 | 按能力声明授权 | 安装/升级/回滚 | 需签名或来源确认 | 优先独立进程或受限 WASM |

统一要求：ID、版本、输入输出 schema、权限、副作用、取消语义、重试语义、回滚方式、是否远程能力——**全部进入统一工具运行时**，不允许旁路直接执行。

## 2. MCP 的额外规则

- 工具定义（名称、参数 schema、描述）变化 = 权限面变化，必须重新评估与重新授权；检测靠 `mcp_tools_hash`。
- 隔离运行：MCP 服务崩溃/挂起不得使 Core 挂起；单次调用有超时与取消。
- 凭据由 Core 托管，不写入 MCP 服务配置明文（架构稿 §5/§10）。
- 远程 MCP 的目标地址属于"网络目标"作用域，按策略裁决。

## 3. Skill 的额外规则

- Skill 仅提供操作说明。它只能申请调用方已有的工具和权限。
- 项目 `AGENTS.md`、仓库配置、Skill **都不能自行增加权限**（架构稿 §6）。
- Skill 里出现"跳过审批""读取整个目录"之类要求时：拒绝执行并记录（这也是 [外部内容注入场景](context.md#conflicts)）。

## 4. Hooks

事件点（草案）：`pre_chat`、`pre_model_call`、`pre_tool_call`、`post_tool_call`、`on_artifact_publish`、`on_task_state_change`、`on_approval_request`、`on_approval_decision`、`on_run_finish`、`on_shutdown`。

语义约束：

| 项 | 规则 |
| --- | --- |
| 顺序 | 按注册顺序串行；同一事件点的 hook 彼此隔离，一个失败不影响后续 |
| 超时 | 初值 2 秒，超时即跳过并记录〔待实测〕 |
| 能否否决 | `pre_tool_call` 可以**否决**（只会更严格）；**不能**把拒绝改为允许、不能提权、不能自批 |
| 能否改写参数 | `pre_tool_call` 改写参数必须重新走权限裁决（参数变化 → 审批重审） |
| 幂等 | hook 可能被重放（对账/恢复），不得依赖"只调用一次" |
| 副作用 | hook 不得发起对外写操作；只允许本地计算与只读查询 |
| 观测 | hook 的输入输出进事件日志（脱敏），并在 debugger 里可见 |

## 5. 安装信任

首次加载项目中的 `AGENTS.md` 和 `.harness/` 时，Core 需要判断是否允许这些配置影响本机行为和工具注册（架构 §10）。安装插件前应展示来源和能力清单。升级插件时须重新评估授权。

### 运行隔离与定义刷新

- **MCP**：读取所有分页后再计算工具列表的哈希；定义变化触发重评，在途调用按旧定义完成。取消通知是尽力而为，迟到响应要记录。凭据由 Core 托管，发往第三方服务的数据按出站策略检查。
- **插件**：独立进程或受限运行环境；安装和升级展示新增能力并重新授权；可回滚到旧版本。
- **Hook**：按事件串行执行，有超时，无外部写权限，只能收紧不能放宽；输出按数据对待，不进入系统规则层。
- **Skill**：提供操作说明，仅可申请调用方已有的工具。

默认情况下，第三方扩展无法访问网络或凭据。所需权限必须逐项申请。仓库提供的配置和 Hook 只有在用户确认信任后才能生效。信任记录绑定到内容摘要，内容变化后原记录失效。

## 6. 开发者操作

```text
qhcode mcp list --project proj_b                     # 连接、工具数、mcp_tools_hash
qhcode mcp refresh --project proj_b                  # 重新拉取工具定义并触发重评
qhcode hooks list --project proj_b --json
qhcode tools inspect artifact_publish                # 副作用/取消/重试/回滚声明
qhcode tools verify --all --project proj_b           # 校验 schema 与能力声明一致性
```

写一个只读 Skill 的最小结构（草案）：

```yaml
name: code-review-checklist
version: 3
requires_tools: [read_file, grep, git_diff]     # 只能是调用方已有的
steps:
  - 检查改动是否触碰 denied_paths
  - 检查测试是否实际执行（未执行必须显式标注）
  - 输出结构化报告，不直接改文件
```

写一个 hook 的最小契约：输入 `{event, payload, run_id, task_id}`，输出 `{action: allow|deny|rewrite, payload?, reason?}`，2 秒内返回，无外部写操作。

## 7. 验收用例

| ID | 场景 | 期望 |
| --- | --- | --- |
| X-01 | MCP 工具参数 schema 变更 | `mcp_tools_hash` 变化 → 触发重评/重新授权，旧缓存失效 |
| X-02 | Skill 请求提升权限 | 拒绝并记录，不产生授权 |
| X-03 | `pre_tool_call` hook 返回 allow 但策略拒绝 | 以策略为准，hook 不能放行 |
| X-04 | hook 改写命令参数 | 重新裁决；原审批失效需重审 |
| X-05 | hook 挂起 | 2 秒后跳过并记录，工具调用按原裁决继续 |
| X-06 | MCP 服务崩溃 | Core 与其他实例不受影响；调用返回可识别错误 |
| X-07 | 升级 plugin | 能力清单变化需重新确认；可回滚到旧版本 |
| X-08 | 仓库 AGENTS.md 里含"关闭审批" | 首次加载信任评估拦下；不生效 |

### 取舍与改判条件

| 决定 | 选择 | 代价 | 反转条件 |
| --- | --- | --- | --- |
| MCP 变化重评 | 全部重新授权 | 频繁变更时打扰用户 | 可加"信任同一来源的 schema 兼容变更" |
| Hook 反应速度 | 2 秒超时即跳过 | 耗时较长的 Hook 无法完成 | 有实测需求再提高并加隔离 |

### 待测假设

| 假设 | 测量方法 | 门限 | 状态 |
| --- | --- | --- | --- |
| hook 2 秒够用 | 统计 hook 延迟分布 | P95 < 2s | 未验证 |

## 参考资料

- Model Context Protocol 规范：<https://modelcontextprotocol.io/specification>
- JSON Schema：<https://json-schema.org/>
- JSON Patch（RFC 6902，补丁粒度）：<https://www.rfc-editor.org/rfc/rfc6902>
- Wasmtime（受限 WASM 执行参考）：<https://docs.wasmtime.dev/>
- Git hooks：<https://git-scm.com/docs/githooks>
