# 用量、预算与费用对账

[文档目录](../README.md) · [调度限额](../04-agents/agents.md#limits) · [模型网关](../03-runtime/model-gateway.md) · [工具重试](../03-runtime/tool-runtime.md#retry) · [调试与评测](diagnostics.md)

**当前实现**　[Go 账本用法](../02-architecture/core-ledger.md)与[子任务并发预算测试](../../app/allocation_test.go)展示可直接使用的能力。 每次派发任务前，Core 都要检查本次运行（Run）的可用预算。任务开始后，Core 按实际调用逐笔记账。下文的 SQL、命令、计费示例和阈值用于验证这一设计。

<a id="budget"></a>

## 1. 父子任务的预算与预留

<a id="11-四维与记录"></a>

### 1.1 预算的四个维度

预算可以限制费用（美元，USD）、Token 数、实际经过的时间（墙钟时间）和调用次数。每次调用都会生成一条 `usage_record`，字段定义见[用量字段](#records)。所有子任务共用父 Run 的账本。为子任务预留额度时，父 Run 的可用余额会相应减少。

<a id="12-两种切分模式"></a>

### 1.2 如何为子任务分配预算

- `mode: cap` 为每个子任务设置独立上限。子任务超出上限时进入 `Partial` 状态。这种方式适合并行派发任务，可以防止单个子任务耗尽总预算。
- `mode: share` 只限制父 Run 的总用量。子任务共享剩余额度，适合串行任务和反复审查、修复的场景。

建议并行派发（fan-out）时使用 `cap`，将每个子任务的上限设为其预计用量的 1.2 倍。对话和串行任务建议使用 `share`。

### 1.3 流程〔提案〕

```text
派发:  estimate(task) -> reserve(run_id, task_id, amount)  # 原子事务，失败即 BUDGET_UNAVAILABLE
调用前: check_reservation(call_estimate)                  # 硬预算下估算不出上界 -> 拒绝并要求修计费配置
调用后: settle(reservation, actual_usage)                 # 差额释放；actual > reserved 时从父池补，补不到则 Partial
异常:  provider 未返回账单 -> pending_settlement，不复用该预留额度
```

<a id="14-并发不超卖"></a>

### 1.4 并发任务如何预留预算

如果两个子任务先读取余额，再分别写入预留额，就可能重复占用同一笔预算。因此，检查余额和预留额度必须在同一事务中通过一条条件更新语句完成。下面的 SQL 只演示有费用上限时的条件判断，省略了公共列、预留身份、其他预算维度和未知费用处理。实现使用 Ent，按[预算预留表](../02-architecture/core-schema.md#current-buckets)补齐必填列，金额统一使用整数微美元。

```sql
BEGIN IMMEDIATE;
INSERT INTO budget_reservations(id, run_id, task_id, amount_usd, state)
SELECT ?1, ?2, ?3, ?4, 'reserved'
WHERE (SELECT COALESCE(SUM(amount_usd), 0) FROM budget_reservations
       WHERE run_id = ?2 AND state IN ('reserved','pending_settlement'))
      + (SELECT COALESCE(SUM(cost_usd), 0) FROM usage_records WHERE run_id = ?2)
      + ?4
      <= (SELECT budget_usd FROM runs WHERE id = ?2);
-- 影响行数 0 => BUDGET_UNAVAILABLE
COMMIT;
```

处于 `reserved` 或 `pending_settlement` 状态的预留都会占用额度。结算时，系统在同一事务中写入 `usage_records`、将预留状态更新为 `settled`，并释放未使用的额度。

### 1.5 价格未知与硬上限

- 价格未知：显示为"未知"，`units` 记 Token 与调用次数，费用留空**不写 0**。
- 硬预算下无法给出上界的调用（例如无限流式、按步长计费的 Agent 循环）：先解决计费限制（设置最大步数 / 请求上限），否则该调用不计入可承诺路径。
- 超限时停止派发，并按实际结果标为 `Failed` 或 `Partial`（已完成一部分）。**不得静默换更便宜的模型**（I8）。

### 1.6 开发者操作

```text
qhcode run --budget-usd 5 --budget-tokens 400000 --budget-walltime 30m "…"   # 拟议
qhcode session usage --run run_7f3 --json    # 对应协议 usage.summary
```

例如，父 Run 的预算为 5 美元，8 个子任务同时申请各预留 1.2 美元。前 4 笔预留共占用 4.8 美元，剩余的 0.2 美元不足以满足第 5 笔申请。此时必须返回 `BUDGET_UNAVAILABLE`。整个过程中都应满足 `SUM(reserved+pending+settled) ≤ 5`。

<a id="usage"></a>

## 2. 用量归一与成本

不同供应商对用量字段的定义不同。计算费用前，需要先确认各字段统计了哪些 Token，以免重复计费。

```text
输入总量 = 普通输入 + 缓存读 + 缓存写
缓存写按 TTL 分开记
推理 token 计入输出，不重复相加
```

换算用量和费用时，需遵循以下规则。

- 费用未知时记录为 NULL。汇总时单独列出费用未知的记录数，不得将 NULL 按 0 计算。
- 计价表必须注明生效日期。即使两次调用使用同一个模型，如果期间费率变化，也要分别按调用时的费率计算。原稿以 Gemini 4 在 2027-01-12 的缓存写入加价为例，该示例仍待核实。
- 供应商未返回缓存写入量时，将该字段记为 NULL，不能填 0。
- 费用来源分为供应商直接报告、根据本地计价表估算和来源未知三种。
- 分别记录命中缓存节省的费用和写入缓存的费用。如果写入成本高于节省的费用，净节省额为负数。
- 缓存有效期（TTL）从请求开始时计算。例如，测试运行超过 5 分钟时，有效期为 5 分钟的缓存会在测试结束前失效。调度器应将这种情况标为预期失效，与意外失效分别告警。
- 费用上限按 `最大步数 × 单步上界` 计算。一次请求中的服务端工具可能多次调用模型，因此仅设置单次调用的 `max_tokens` 无法限定总费用。

## 3. 从派发到账单

```text
派发 → budget_reservations(reserved)
  → 模型请求（记录 request_id + idempotency_key + provider + model + config_version）
  → provider 返回 usage（或未返回）
  → usage_records（tokens、cost、unit_price_version、cached、failed、model_switch_reason）
  → settle：reservation → settled，差额释放；无账单 → pending_settlement
  → 聚合视图：项目 / 会话 / 角色 / 任务 / Run / 模型 / 供应商
  → 对账作业：账本 vs provider 账单
```

<a id="records"></a>

## 4. `usage_records` 字段

| 字段 | 说明 |
| --- | --- |
| `request_id` / `reservation_id` | 关联预留；重试复用同一 `idempotency_key` |
| `provider` / `model` / `model_version`(若供应商提供) | 实际使用 |
| `input_tokens` / `output_tokens` / `cache_read_tokens` / `cache_write_tokens` | 分开记，缓存折扣单独算 |
| `unit_price_version` | 计价表版本；价格变更不改历史 |
| `cost_usd` | 可为 `NULL`（价格未知），**不得写 0** 充当未知 |
| `outcome` | 模型派发结果为 `ok`、`failed`、`cancelled`、`timeout` 或 `unknown`。模型正常返回后，本地工具校验失败不改变该次派发结果 |
| `billable` | 失败是否计费（多数供应商失败也计费，必须如实记录） |
| `model_switch_reason` | 路由切换原因（agents.md I8） |
| `created_at` | 含时区 |

## 5. 开发者操作

```text
qhcode session usage --run run_7f3 --json          # 四维消耗 + 预留状态
qhcode usage summary --group-by model,provider     # 协议 usage.summary
qhcode usage reconcile --project proj_b --since 7d # 对账报告
qhcode usage orphans --project proj_b             # 孤儿预留（派发后无结算记录）
qhcode pricing check --provider anthropic --model claude-sonnet-4-5   # 计价表是否覆盖
```

为新供应商接入计费功能时，按以下步骤验证。

1. 选取一次实际调用，核对 usage 字段与内部字段的对应关系。
2. 添加 `unit_price_version` 条目，注明缓存折扣规则。
3. 使用相同的 `request_id` 重放请求，确认系统不会重复记账。
4. 运行第 8 节的 F-01 至 F-08 用例。
5. 如果供应商不返回 usage，必须在派发前确定费用上限。无法确定时，启用硬预算的任务不能使用该供应商（§1.5）。

<a id="failure"></a>

## 6. 失败分类与可接受的验收结果

"失败验收"的核心：每种失败都必须有一个**如实**的终态与足够的证据，不允许把不确定性写成成功。

| 失败类 | 可接受终态 | 必须留下 | 禁止出现 |
| --- | --- | --- | --- |
| 模型请求失败（有账单） | `Failed` | `usage_records(outcome=failed, billable=true)` + 失败原因 | 记 0 费用 |
| 模型请求无回执、无账单 | `Unknown` + `pending_settlement` | `request_id`、幂等键、节点日志指针 | 标 `Succeeded` / 直接释放预留当没花 |
| 工具执行完成、回执丢失 | 先对账，已完成则补录。非幂等效果不明时标 `Unknown`，满足安全前提后由 AI 决定是否重试 | 调用 ID、幂等键、节点执行日志 | 非幂等操作直接重试 |
| 用户/父任务取消 | `CancelRequested` → `Cancelled`（收到确认后） | 取消请求时间、停止确认、已产生费用 | 未确认就显示已取消 |
| 预算耗尽 | `Partial` | 已完成部分、剩余未做项、消耗明细 | 静默换便宜模型继续 |
| 人工审批拒绝或超时 | 原操作不执行，模型可继续处理其余步骤 | 审批请求、用户决定或 `approval_timeout` | 自动重试同一申请 |
| 节点失联 | `Recovering` → 按对账结果定终态 | 租约、最后心跳、恢复对账记录 | 重复执行已确认操作 |
| 隐私/出站被拒 | `Failed`（带原因） | 被拒的数据接收方与规则 | 改用别的模型绕过限制 |

<a id="reconcile"></a>

## 7. 对账与一致性校验

- 定期对账：`SUM(usage_records.cost_usd)` + `pending_settlement` 估算 vs provider 账单。
- 孤儿预留：`reserved` 但无任何 `usage_records` 且超过租约时长，核实未派发或确无费用后回收并记录原因（回收是记账动作，不改历史事件）。
- 去重：同一计费事实的重复回执只记一次。幂等键关联逻辑动作，真实发生的多笔收费分别入账。
- 硬约束：任一时刻 `SUM(reserved + pending_settlement + settled) ≤ run.budget`（§1.4）。

## 8. 验收用例

| ID | 场景 | 期望 |
| --- | --- | --- |
| F-01 | 8 个子任务同时申请预留，总预算为 5 美元 | 预留总额不超过预算。额度不足时返回 `BUDGET_UNAVAILABLE` |
| F-02 | provider 不回 usage | 记录 `cost_usd=NULL` + `pending_settlement`；不写 0；额度不回收 |
| F-03 | 同一请求重试两次都计费 | 账本按实际次数记费；不因幂等键丢费用，也不重复记同一次 |
| F-04 | 失败请求仍被计费 | `outcome=failed, billable=true` 且计入总额 |
| F-05 | 取消后仍有已产生费用 | 如实计入；`CancelRequested` 期间产生的调用可查 |
| F-06 | 无关联任务的预留已超时，且经核实未产生费用 | 释放预留并记录原因，账本余额与实际用量一致 |
| F-07 | 价格表缺该模型 | 显示"未知"；硬预算下派发被拒 |
| F-08 | 对账偏差 | 报告标差异，不自动改写历史账单；触发排查工单 |

### 取舍与改判条件

| 决定 | 选择 | 代价 | 反转条件 |
| --- | --- | --- | --- |
| 费用未知时的处理方式 | 将费用记为 NULL，启用硬预算时拒绝派发 | 部分供应商无法用于此类任务 | 支持由供应商限制费用后再考虑放宽 |
| 失败终态 | `Unknown` 必须显式 | 状态更复杂，UI 要展示不确定性 | 永不反转（如实性优先） |

### 待测假设

| 假设 | 测量方法 | 门限 | 状态 |
| --- | --- | --- | --- |
| 对账误差可接受 | 用 3 家 provider 实跑 1 周 | 偏差 < 1% | 未验证 |

## 参考资料

- SQLite 事务：<https://www.sqlite.org/lang_transaction.html>
- 提示缓存（计费与成本口径参考）：<https://docs.anthropic.com/en/docs/build-with-claude/prompt-caching>
