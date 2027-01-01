# App 数据字典 · 托管运行库与产品表规划

[工程设计](core-design.md#storage) · [Core 调用示例](core-api.md) · [App 调用示例](app-api.md) · [事务与恢复](../03-runtime/runtime.md#recovery)

**独立 Core 不建库。** 宿主直接向 `core.RunTurn` 提供消息，自行存取历史和检查点。选择托管会话时，`app.New(model)` 默认使用内存，`app.Open` 可按 `DataDir` 使用[SQLite WAL 与 JSONL](local-sessions.md)。App 通过 Ent ORM 迁移并读写 [6 张运行表](#core-storage)，也允许宿主[注入自己的 Store](#current-storage)。

**排查数据时**，先按[操作找表](#target-storage)，再查[逻辑分区到物理表的映射](#current-buckets)和[重启恢复规则](#current-recovery)。[33 张 App 产品表](#app-storage)目前处于设计阶段，App 运行库的建库、访问和恢复都不依赖它们。

<a id="current-storage"></a>

## 当前实现 · 为宿主选择存储

| 用途 | 调用 | 数据归属 |
|---|---|---|
| 独立调用模型、Prompt 或 Agent | `core.NewAgent(core.AgentConfig{Model: model})` | 无需运行库，独立 Agent 由调用方提供输入 |
| 进程内会话 | `app.New(model)` | 每个 Engine 有独立内存库（`sync.RWMutex` 支持并发只读） |
| 按目录持久化（SQLite） | `app.Open(ctx, app.Config{Model: model, DataDir: dir})` | 同机多进程共享，Engine 关闭自有连接并释放运行归属锁 |
| 接入已有 SQL 数据库 | `app.OpenSQL(ctx, dialect, db)` + `app.WithStore(st)` | 支持 `"sqlite"` / `"postgres"` / `"mysql"`；Ent 自动迁移 6 张 `quail_` 表，`*sql.DB` 生命周期归宿主管理 |
| 注入自定义运行库 | `app.New(model, app.WithStore(st))` | `st` 由宿主管理。可用 `app.NewMemoryStore()`、`app.OpenSQLite`、`app.OpenSQL` 或自定义适配器。`Store` 与 `DataDir` 同时设置返回 `core.ErrInvalid` |
| 仅接管会话记录 | `app.New(model, app.WithHistory(history))` | `HistoryStore` 负责读取和原子追加正式消息。其余运行数据仍由 Store 管理。两项可以同时注入 |

### 用原请求键恢复一次运行

下面的函数适用于同一个持久化目录。宿主为每次新请求分配独立的 `key`，重试时传入原键、会话 ID 和原文。若进程在收到响应前退出，重新打开目录后可直接调用 `e.Runs().ByKey(ctx, key)` 获取运行，再用 `e.Runs().Result(ctx, run.ID)` 查询当前状态。

```go
// 导入 context 和 github.com/superquail/quailharness/app。
func chat(ctx context.Context, dir, sessionID, key, text string) (app.RunResult, error) {
    e, err := app.Open(ctx, app.Config{ModelID: "mock/demo", DataDir: dir})
    if err != nil {
        return app.RunResult{}, err
    }
    defer e.Close()
    s, err := e.Session(ctx, sessionID)
    if err != nil {
        return app.RunResult{}, err
    }
    return s.Chat(ctx, text, app.Key(key))
}
```

`mock/demo` 可离线运行。长期服务复用同一个 Engine。

- 需要自己管理本地 SQLite 生命周期时，先调用 `st, err := app.OpenSQLite(ctx, dir)`，再把 `st` 传给 `app.WithStore(st)`。先关闭 Engine，再调用 `st.(io.Closer).Close()`。
- 需要复用业务系统已有的 PostgreSQL、MySQL 或 SQLite 连接池时，调用 `st, err := app.OpenSQL(ctx, "postgres", db)`（方言支持 `sqlite`/`sqlite3`、`postgres`/`postgresql`/`pgx`、`mysql`/`mariadb`），再传入 `app.WithStore(st)`。`OpenSQL` 不会关闭宿主传入的 `*sql.DB`，所有表统一带 `quail_` 前缀避免与宿主表冲突。宿主负责配置驱动，使时间列可扫描为 `time.Time`。使用 `go-sql-driver/mysql` 时在 DSN 中设置 `parseTime=true`，采用 UTC 时区。
- `DataDir` 与直接使用 `OpenSQLite` 的 Engine 按运行归属恢复。`OpenSQL`、包装后的 Store 和其他自定义运行库由宿主协调恢复，避免多引擎重复执行。

### 实现 Store 接口

接口定义见 [types.go](../../app/types.go)。`bucket` 表示逻辑分区，`key` 只在该分区内唯一。自定义适配器可以将值按原字节保存，无需解析模型、会话或工具的数据结构。内置 SQL 适配器会把热点可查询分区映射到 5 张结构化表，其余分区与宿主自用分区统一保存到 `quail_records`。

```go
type Store interface {
    View(context.Context, func(Reader) error) error
    Update(context.Context, func(Transaction) error) error
}
type Reader interface {
    Get(bucket, key string) ([]byte, error)
    List(bucket string) (map[string][]byte, error)
}
type Transaction interface {
    Reader
    Put(bucket, key string, data []byte) error
    Delete(bucket, key string) error
}
```

以下函数在独立的 `st := app.NewMemoryStore()` 上验证读写和删除。将 `st` 换成宿主实现或 `app.OpenSQL` / `app.OpenSQLite` 返回的存储即可复用。宿主自用分区请使用独立名称，例如 `myapp.notes`，避开[App 分区](#current-buckets)。业务数据通过 [App 服务](core-api.md)修改。SQL 适配器会拒绝将非合法 JSON 字节串写入结构化 App 分区（如 `sessions`、`runs`）。

```go
// 导入 context、errors、github.com/superquail/quailharness/app 和 github.com/superquail/quailharness/core。
func checkStore(ctx context.Context, st app.Store) error {
    err := st.Update(ctx, func(tx app.Transaction) error {
        if err := tx.Put("demo", "k", []byte("saved")); err != nil {
            return err
        }
        values, err := tx.List("demo")
        if err != nil {
            return err
        }
        if string(values["k"]) != "saved" {
            return errors.New("本事务读不到刚写入的记录")
        }
        return nil
    })
    if err != nil {
        return err
    }
    err = st.View(ctx, func(r app.Reader) error {
        value, err := r.Get("demo", "k")
        if err != nil {
            return err
        }
        if string(value) != "saved" {
            return errors.New("已提交的记录发生变化")
        }
        return nil
    })
    if err != nil {
        return err
    }
    return st.Update(ctx, func(tx app.Transaction) error {
        return tx.Delete("demo", "k")
    })
}
```

| 接口行为 | 宿主适配器需要保证的语义 |
|---|---|
| `View` | 回调读取一致的只读快照。回调结束后释放 Reader。回调内不重入同一个 Store |
| `Update` | 同一事务可跨分区，读到自己的写入和删除。并发修改不能丢失更新。仅在回调返回 nil 且提交成功后生效，回调报错、异常中止或提交前取消时回滚。向调用方返回实际错误 |
| `Get`、`List` | 缺键返回 `core.ErrNotFound`，存在但值为空时仍可成功读取。空分区返回空集合。列表返回完整的键值映射，顺序由上层决定。修改返回的字节或映射不能改动库内记录 |
| `Put`、`Delete` | 按二元键新增或覆盖整条记录，保存输入字节的独立副本。重复删除不存在的键成功。保留键和值的原始内容，包括 Unicode、引号和二进制数据 |

内置实现见 [storage.go](../../app/storage.go) 与 [sqlstore.go](../../app/sqlstore.go)。内存实现使用 `sync.RWMutex` 支持并发 `View`，`Update` 暂存修改并在成功后合并；本地 SQLite 使用 `WAL`、`synchronous=FULL`、`busy_timeout=5000` 与 `wal_autocheckpoint=1000`，每个连接池组有 1 个 `IMMEDIATE` 写连接和最多 `SQLiteReaders` 个只读连接（默认 4）；PostgreSQL / MySQL 交由数据库自身并发事务引擎处理，`View` 使用只读事务。网络、模型、Runner 和外部历史回调均在事务外执行。可用 [storage_test.go](../../app/storage_test.go) 核对隔离、回滚、取消、并发、锁和重新打开后的内容。

<a id="sqlite-schema"></a>

### Ent 如何建库与跨数据库迁移

[SQL 适配器](../../app/internal/store/sqlite.go)提供两种入口：
- `OpenPool(ctx, dir, readers)` 使用 `quail.lock` 短暂串行化打开与建表。`modernc.org/sqlite` 打开 `quail.db` 并验证 WAL。后续按事务协调写入，`Open(ctx, dir)` 使用默认读池。详见[本地会话与恢复](local-sessions.md)。
- `OpenDB(ctx, sqlDialect, db)`：接管宿主已打开的 `*sql.DB`，将方言规范化为 Ent 的 `sqlite3`、`postgres` 或 `mysql`，不施加单连接限制，也不在 `Close()` 时关闭宿主连接池。

建库迁移流程：
1. [Ent Schema](../../app/internal/store/ent/schema/core.go) 定义 6 个实体、字段长度和索引，[公共字段](../../app/internal/store/ent/schema/base.go)由所有实体复用。主键与索引列统一设置 `MaxLen(191)` 等兼容约束，避免 MySQL `utf8mb4` 索引超长。
2. [生成器](../../app/internal/store/ent/generate/main.go)调用 `entc.Generate` 生成[客户端](../../app/internal/store/ent/client.go)、实体、类型化谓词、查询与写入构造器、[事务](../../app/internal/store/ent/tx.go)和[迁移代码](../../app/internal/store/ent/migrate/migrate.go)。修改实体后在仓库根目录执行下方命令。生成文件随源码提交，应用启动时无需执行生成器。
3. 每次实际打开运行库时，适配器将 `*sql.DB` 包装为 Ent 驱动，创建 `ent.Client`，通过 `migrate.Create(ctx, client.Schema, tables, migrate.WithForeignKeys(false))` 迁移。每次复制 `migrate.Tables`，避免多次建库时共享可变的表描述。空库得到 **6 张 `quail_` 前缀表、73 列、0 个外键和 10 个显式索引**（2 个唯一索引、8 个普通索引，不计主键索引）。无方言专有的部分索引或跨表外键，可在 SQLite、PostgreSQL、MySQL 间平滑复用。

```sh
go generate ./app/internal/store/ent
go test ./app/internal/store/... -count=1
go test ./... -count=1
```

[结构测试](../../app/internal/store/ent/migrate/schema_test.go)比对本文表名、字段类型、可空性和声明的索引，连续迁移两次后使用 Atlas 检查实际数据库。新增或变更字段时同步更新本页、实体、[读取与删除](../../app/sqlstore.go)、[写入映射](../../app/sqlstore_write.go)及相关恢复和删除路径。

### Ent 事务和类型化读写

`Store.View` 和 `Store.Update` 通过 `client.BeginTx` 创建 Ent 事务。回调中所有表共用 `tx.Client()`。只读回调只拿到 `Reader`，结束时回滚释放快照。写回调成功且上下文有效时才提交。回调返回错误、发生 panic 或提交前取消时回滚。模型调用、网络请求和外部命令均在事务外执行。

- [结构化读取与删除](../../app/sqlstore.go)使用实体谓词定位记录。消息按会话、序号和主键排序，事件按运行和序号查询。删除会话时在同一事务里先清除子会话的父引用，相关清理由 [purge.go](../../app/purge.go) 协调。
- [结构化写入](../../app/sqlstore_write.go)使用生成的实体构造器和类型化 Mutation。更新保留创建时间，刷新更新时间并递增行版本。写入时区分空值、零和 false。服务层在事务内另行校验 `app.Expect(...)` 对应的业务版本。未变化的消息保留行版本。
- [通用记录](../../app/internal/store/rows.go)使用同一事务的 `Record` 客户端，按分区和键读写原始字节。写入时先按主键更新，缺行再创建。唯一键冲突交给事务调用方处理。
- App 内部可直接传递领域类型。宿主看到的 `Reader` 和 `Transaction` 保持字节接口，内存库及自定义 Store 使用相同契约。桌面端通过 App 使用托管服务。App 调用 Core 处理传入的消息，Core 不接触数据库客户端或事务。


<a id="current-buckets"></a>

## 当前实现 · 逻辑分区与 6 张物理表映射

下表列出 `Reader`、`Transaction` 的逻辑分区和 Ent 实体对应的物理表。尖括号内替换为实际 ID，例如 `events:r1`。除 `artifact_data` 与宿主自定义分区外，记录使用 Go JSON 编码，字段名取自 [Go 类型](../../app/types.go)。

### 五张结构化核心表对应的分区

| 逻辑分区 | 键 | 物理表与查询列 |
|---|---|---|
| `sessions` | 会话 ID | [quail_sessions](#quail_sessions)：`scope`、`parent_id`、`title`、`model_id`、`access_mode`、`control_version`、`temporary` 映射为独立列，其余配置和占用状态保存在 `runtime_state` |
| `messages` | 会话 ID | [quail_messages](#quail_messages)：逻辑上读写有序 `[]Message`。物理上拆分为多行，按 `(session_id, seq)` 索引与排序，每行保存 `role`、`revision` 与 `body`。本地目录的 `body` 是 JSONL 定位信息，外接 SQL 是消息载荷 |
| `runs` | 运行 ID | [quail_runs](#quail_runs)：`session_id`、`scope`、`request_key`、`state`、`model_id`、`control_version`、`started_at`、`ended_at` 映射为独立列，根任务、等待原因、委派计划、预算和结果保存在 `runtime_state` |
| `events:<RunID>` | 20 位十进制序号，高位补零 | [quail_events](#quail_events)：以 `(run_id, seq)` 唯一索引定位，独立保存 `kind`、`task_id`、`instance_id`、`outcome`、`decision_reason`，事件主体和写入时的运行控制版本 `Version` 保存在 `payload`。审计和决策摘要（`e.Audit`、`e.Decisions`）直接从本表派生 |
| `usage_records` | 用量记录 ID（`usage/<TurnID>`） | [quail_usage_records](#quail_usage_records)：逐次记录模型派发的 `run_id`、`task_id`、`provider`、`model`、四类 token、`unit_price_version`、`cost_usd`、`cost_source`、`outcome`、`billable`、`model_switch_reason` 及完整回执 `raw`。金额单位为整数微美元 |

### 保存在 `quail_records` 中的运行与扩展分区

`session_file_reads` 以原会话 ID 为键，保存用户批准的单文件路径、文件与工作区身份和撤销用 ID。该分区不随分叉复制，随原会话删除。人工审批的截止时间与结果沿用 `approvals` 和 `tool_calls`，排队状态和并行组也保存在工具记录中，不新增物理表。

`session_last_run` 只用于无会话索引的内存和自定义字节存储。写入 `run.started` 时以会话 ID 记录最近接纳的运行 ID，删除会话时清理。内置 SQL 通过会话索引和占用字段选择运行，无需维护这个指针。

其余低基数或按主键精确访问的 App 逻辑分区，以及宿主自定义分区，统一落入 [quail_records](#quail_records)（唯一键 `(bucket, record_key)`，索引 `(bucket)`）。

| 分类 | 逻辑分区 | 键与用途 |
|---|---|---|
| 控制与幂等 | `requests`、`external_results`、`acks` | `requests` 仅在调用方显式传入 `app.Key(...)` 时写入，保存幂等回执与参数摘要；`external_results` 保存节点/扩展异步令牌回执；`acks` 保存已确认事件序号 |
| 运行快照 | `context_usage`、`todo_plans` | 键为任务 ID。值含 `RunID`、`TaskID` 和带版本的 `Value`。读数按任务隔离，清单只属于根任务。一次事务同时更新记录、持久事件与运行游标，删除会话时随任务清理。见[快照与续订](app-api.md#运行快照与续订) |
| 本地文件与执行归属 | `transcripts`、`retired_transcripts`、`storage_format`、`run_owners` | 按会话记录项目、文件代次、已提交末尾和末行 UUID，另存待回收代次、格式标记与活动运行对应的引擎 ID |
| 历史修订与授权 | `revisions:<SessionID>`、`sources`、`context_heads`、`context_points:<SessionID>`、`user_inputs:<SessionID>` | `revisions:<SessionID>` 保存消息被 `EditMessage` 修订前的历史版本（本地存 JSONL 定位信息）；`sources` 保存 `SourceGrant`；`context_heads` / `context_points:<SessionID>` 分别保存当前压缩点及按 Previous 相连的历史压缩点。每个节点含位置、创建时的原消息数 `Count`、实际覆盖的前缀长度 `Through`、原文校验值 `Digest` 和模型生成的交接文本 `Summary`。分叉时只继承该位置已生效的边界，编辑时回退至未受影响的前缀。`user_inputs:<SessionID>` 是内部会话分区，唯一键 `log`，值为 JSON 数组，每项含 `Text` 与 `Seq`，保存已消费的 `runs.Append` 用户约束及其消息序号供后续评审继续使用；Fork 复制截至分叉点的条目，随会话 purge 删除 |
| 任务与委派 | `tasks`、`frames`、`attempts`、`leases`、`profiles`、`instances`、`transfers` | `tasks` 保存任务树、依赖和预算；`frames` 保存进行中的 `executionFrame`（终结时清空）；`attempts` / `leases` 保存尝试记录与资源租约；`profiles` / `instances` / `transfers` 保存角色、子实例与交接 |
| 模型与上下文 | `providers`、`provider_catalogs`、`models`、`model_bindings`、`prices`、`prompt_templates`、`context_snapshots`、`checkpoints` | 供应商配置及凭据引用、Magpie 最近一次成功的目录快照、已选模型及其协议与作用域绑定、不可变价格版本、Prompt 模板版本、轮次上下文快照与任务检查点 |
| 权限、工具与执行 | `policy_scopes`、`policy_grants`、`tools`、`tool_calls`、`approvals`、`approval_reviews`、`grants`、`jobs`、`nodes` | 策略范围与授权、工具目录、工具调用与动作回执（`EffectState` / `DispatchedAt` / `Receipts` 随 `tool_calls` 存储）、人工审批单、自动审批评审记录（模型、判决、摘要、用量）、单次执行许可、后台作业、远端节点 |
| 记忆、成果与扩展 | `memory`、`forgotten_memory`、`artifacts`、`artifact_data`、`skills` | 记忆条目与撤回记录、成果元数据与原始字节（读取时校验 SHA-256）、Skill 目录 |
| 宿主自用数据 | 任意非 App 分区名（如 `myapp.notes`） | 宿主直接通过 `Store` 读写的自定义字节数据，与 App 事务共享原子性 |

**修订消息与来源许可。** `e.EditMessage(ctx, sessionID, messageID, text, app.Expect(messageVersion))` 仅修改空闲会话中由 App 管理的用户纯文本消息，并将旧版保存到 `revisions:<SessionID>`，原运行仍引用提交时的版本。[来源服务](../../app/sources.go)用 `e.GrantSource` / `e.Sources` / `e.ReadSource` / `e.RevokeSource` 管理 `sources` 分区内的版本化访问许可，来源修订后返回 `core.ErrConflict`，撤销后返回 `core.ErrDenied`。

**审计与决策。** 持久事件在写入 `events:<RunID>` 时由 `classifyEvent` 标记 `outcome` 与 `decision_reason`，并同步映射到 [quail_events](#quail_events) 对应列。`e.Audit(ctx, runID, app.Page{})` 和 `e.Decisions(ctx, runID, app.Page{})` 直接按运行读取和分页，无需维护额外的冗余审计表。

**自动审批绑定。** `approval_reviews` 继续使用 `quail_records` 的 JSON 记录。每条 `app.ApprovalReview` 关联一个 `CallID`，内嵌的 [ApprovalBinding](../../app/approval_binding.go) 保存所属运行和任务、作用域、权限模式、工作区、工具、审批模型、策略标识及版本。`InstructionVersion` 标识用户追加指令，`InstructionDigest` 和 `TaskDigest` 覆盖裁剪前的用户约束与任务授权。`ToolDigest`、`ArgsDigest` 和 `TargetDigest` 绑定工具定义、参数及执行目标，目标摘要包含调用基线和已解析的执行绑定。文件版本、租约和命令环境仍在执行前复核。

会话的 `quail_sessions.runtime_state` 和 `model_bindings` 分区中的全局 `approval` 记录各自保存 `ApprovalModelRevision`，仅当对应配置值实际改变时递增。评审始终绑定 `SessionReviewerRevision`，确保设置后又清除会话覆盖也会使旧许可失效。只有使用存储中的全局模型时才绑定该记录的修订号 `GlobalReviewerRevision`，其余情况该字段为 0。外部宿主回调在事务外采样，只提供模型 ID。

`TaskVersion`、`SessionVersion`、`PromptDigest` 和 `EvidenceDigest` 保留评审当时的状态供审计。后台作业通知、进度或近期工具历史单独变化时，评审可以继续使用。授权条件变化时，`FailureReason` 记为 `stale`，`StaleReason` 记录具体原因，如 `instruction_changed`、`policy_changed` 或 `approval_model_changed`。完整字段见[审批模型与评审审计](app-api.md#自动审批模型与评审审计已实现)。

<a id="current-recovery"></a>

## 当前实现 · 提交与恢复

**会话权限。** 新运行和分叉沿用 `quail_sessions.access_mode` 的权限上限。恢复执行时将当前引擎权限、任务原权限、会话上限、作用域授权、父任务限制及已有租约取交集。收窄后的模式写回活动任务和租约，再次使用更高权限启动也不会把这一尝试改回可写。子任务重试重新核验权限，旧审批无法绕过新的只读限制。例见[权限回归测试](../../app/session_mode_test.go)。

下表按 Go 字段描述提交边界。

| 已提交的边界 | 重启或重试时要检查的记录 | 当前行为 |
|---|---|---|
| 请求被接纳 | `requests`（带键请求）、`sessions.Busy`、`runs.Input`、根任务与 `run.started` | 同一事务写入。请求键在整份 Store 内唯一，宿主可将主体、会话与请求号组合成键。同键同参返回原回执，异参返回 `core.ErrConflict`；未指定 `app.Key` 的请求不落盘 `requests`，避免无界增长 |
| 主动停止 | `runs.UserStopped`、`runs.State`、`run.cancel` | 显式停止时记录用户意图，先进入 `CancelRequested`，收尾后按实际结果提交终态。停止并删除不会设置该标记。确认用户停止后，下一次发送开启新运行，不重新派发此前的调用 |
| 模型派发 | `frames.InFlight`、`context_snapshots`、运行与任务的预算、`model.started` | 在发送前提交。重启时仍处于派发中且没有已提交回复，任务进入 `Unknown` 并结算一条 `outcome=unknown` 的 `quail_usage_records`，防止重复生成和扣费 |
| 模型已回复 | `frames.Pending`、`Final` 或 `Failure`，`quail_usage_records` 以及 `model.completed` | 保存回复或错误并结算用量。`Pending` 按 `TurnID/模型调用ID` 读取或提交工具调用。`Final` 可继续合并子任务报告或直接提交终答 |
| 工具等待审批 | `tool_calls.Result.State=Pending`、`approvals`、`runs.ApprovalID` | 保留原审批，用 `e.Approvals().Get(ctx, id)` 读取详情。决定提交后按调用 ID 查询回执。任务终结时取消仍待定的关联审批 |
| 免 AI 评审的调用 | `tool_calls`、`tool_calls.AutomaticRead`、`tool_calls.Result` | 仅符合[内置规则](../../app/approval_policy.go)的调度、目录查询和受限工作区读取适用。保留调用与回执，不生成 AI 评审记录。`AutomaticRead` 要求执行器逐项复核实际读取目标 |
| 自动审批评审 | `tool_calls.ReviewID`、`approval_reviews`、`tool_calls.Result` | `allow` 允许复核后执行。`ask` 创建关联审批，人工批准后只放行原请求一次。`deny` 直接终止调用。派发或宿主创建子任务时，在同一事务复核绑定并写入 `ConsumedAt`。失效或已消费的许可不能重放 |
| `ask_user` 等待输入 | `runs.WaitReason=input`，`runs.QuestionID` 指向 `Pending` 状态的 `tool_calls` | 宿主用 `e.Runs().Append(ctx, run.ID, text, app.Expect(run.Version))` 回答。同一事务内把调用改为 `Succeeded`，将 `Result.Data` 写为 `{"answer":"…"}` 并清空 `QuestionID`。如另有待审批项，继续等待审批。普通追加指令进入任务的 `Inbox` |
| 已派发工具缺少回执 | `tool_calls.Result.State=Running` | 启动恢复时改为 `Unknown` 并保留 `ActionID`。用 `e.Tools().Result(ctx, callID)` 查询，支持对账的 Runner 可经 `e.Actions().Reconcile(ctx, actionID)` 复核。禁止自动重派 |
| 子任务派发与收集 | `runs.Plans`、`runs.RejectedPlans`、`tasks.Children`、`instances`、`frames.PlanDone` 和 `frames.Delivered` | 指定派发按 `plan/<RunID>/<序号>` 去重。实例的 `FinishedSeq` 记录结束事件序号，`CancelOrigin` 标记直接中断的来源。用户主动停止得到 `user_stopped`，父模型中断或删除会话得到 `parent_stopped`。结果仅附公开原因 `Reason` 与处理建议 `Next`。检查点按实例 ID 标记已交付的报告。实例交付标记同时阻止旧尝试被重新执行 |
| 子任务通信 | `tasks.Inbox`、`agent.message`、`agent.progress`、`agent.finished` | 发送方由受理入口确定。相同消息 ID 关联收件箱和事件，按运行内 `Seq` 排序。`agent.progress` 仅发给直属父任务。会话快照中的 `UnavailableRoles` 仅记录无法派发的角色及公开原因，不授予角色权限 |
| 正式消息提交 | `runs.State=Committing`、`frames.Final`、`runs.Result.Message` | 本地先同步 JSONL，再把消息定位信息和终态同事务提交。成功后输入、终答及根任务目标从原消息版本还原。外部历史先按稳定消息 ID 原子追加本轮输入和终答，回执丢失时宿主按 ID 去重。完成后清空会话占用并删除执行帧 |

**压缩运行。** 摘要分段沿用模型派发、预留和回执流程。`frames` 中保存尚未完成的分段和中间摘要，活动帧可能含原文。最后一段通过校验后，压缩节点、执行帧和 `context.compacted` 事件一起提交。`quail_runs.runtime_state` 的结果只引用压缩位置，`quail_messages` 不写入交接摘要。

**保留边界。** 使用外部 `HistoryStore` 时，正式消息由宿主保留和删除。App 的本轮消息回执、`runs.Input`、`runs.Result`、活动帧、工具参数与回执仍可能含正文，应按敏感数据管理。临时会话目前限默认纯内存 Engine，配置 `DataDir`、`Store` 或 `History` 会返回 `core.ErrUnsupported`。

**删除会话。** 本地 JSONL 的索引先在事务内移除，文件在提交后且无旧读快照时回收，遇到占用则在后续打开时重试。 `e.Sessions().Delete(ctx, s.ID, app.Expect(s.Version))` 校验版本，运行占用时返回 `core.ErrBusy`。[清理逻辑](../../app/purge.go)在单一 `Store.Update` 事务内通过统一接口删除会话、消息、运行、事件、用量记录、任务、执行帧、尝试、租约、审批、审批评审记录、用户约束日志、工具调用、单次许可、后台作业、上下文快照、检查点、来源授权与归属该会话的旧请求，同时保留其他会话、宿主独立写入的记忆和分支历史。其他内部会话消息仍引用的成果由 `RetainedBy` 保留，最后一个引用被清理后再删字节。外部历史及其引用的留存由宿主协调。

**复核实现。** 事务与重启测试见 [storage_test.go](../../app/storage_test.go)、[restart_test.go](../../app/restart_test.go)。宿主接入和分支清理见 [host_test.go](../../app/host_test.go)、[purge_test.go](../../app/purge_test.go)。真实 SQL 与多表落盘验证见 [relational_test.go](../../app/relational_test.go) 与 [relational_coverage_test.go](../../app/relational_coverage_test.go)。

---

<a id="target-storage"></a>

## 按操作查找数据表

前八项使用已实现的 6 张 App 表，最后两项使用规划中的 App 表。分区名称与物理表的对应关系见[逻辑分区](#current-buckets)。

| 要实现或排查的操作 | 从哪里开始 | 读写约定 |
|---|---|---|
| 发消息后丢失响应 | [quail_records](#quail_records) (`requests`) → [quail_runs](#quail_runs) | 按 `request_key` 恢复已受理结果。新命令使用新键，同键异参拒绝 |
| 只读本次最终回答 | [quail_runs](#quail_runs) → [quail_messages](#quail_messages) | 从 `quail_runs.runtime_state` 核对运行状态与终答消息引用，本地按运行引用读取对应 JSONL 行，外接 SQL 可读取消息正文，不能把会话最后一条当作答案 |
| 在压缩位置分叉 | [quail_records](#quail_records) (`context_points:<SessionID>`) → [quail_sessions](#quail_sessions) | 用不可变位置固定消息版本、压缩摘要和前缀长度；子会话通过 `quail_sessions.parent_id` 关联来源 |
| 核对角色提示词与可用工具 | [quail_records](#quail_records) (`profiles` / `instances` / `context_snapshots`) | 区分角色声明、实例有效绑定与实际派发给模型的上下文快照 |
| [主会话委派](app-runtime.md#delegation) | [quail_sessions](#quail_sessions) → [quail_runs](#quail_runs) → [quail_records](#quail_records) (`tasks` / `instances`) | 冻结会话允许的角色。指定任务按输入顺序记录，接纳与预算核验同事务 |
| 并行委派后收集结果 | [quail_records](#quail_records) (`instances` / `tasks` / `attempts`) | 按子实例和任务树取结论、证据和依赖关系，未交付项从 `frames` 补回 |
| 查看人工审批 | [quail_records](#quail_records) (`approvals` / `grants`) → [quail_events](#quail_events) | 人工审批来自宿主 `ask`、工作区读写的沙箱外命令或审批模型的 `ask`。按版本提交决定，`ReviewID` 可关联原评审，`Arguments` 保存待确认调用的完整参数 |
| 查看自动审批评审 | [quail_records](#quail_records) (`approval_reviews`) → [quail_events](#quail_events) | 按运行用 `e.ApprovalReviews` 分页读取模型、判决、风险、理由、摘要、尝试次数、用量和失效原因。评审记录不存原始提示词、参数或工具输出 |
| 查询原调用是否执行 | [quail_records](#quail_records) (`tool_calls` / `jobs`) → [quail_usage_records](#quail_usage_records) | 用同一个调用 ID 查工具状态、动作回执和关联作业；状态为 `Unknown` 时沿原 `ActionID` 对账，禁止重发写操作 |
| 定位实际工作区和写入者 | [app_scopes](#app_scopes) → [workspace_bindings](#workspace_bindings) → [worktree_leases](#worktree_leases) | App 解析工作区和工作树，运行库核验资源身份、版本与代次 |
| 按版本评审与交付 | [revisions](#revisions) → [evidence](#evidence) → [delivery_targets](#delivery_targets) | 以实际验收版本为基线。评审决定不产生执行许可 |

<a id="migrations"></a>

## 迁移、依赖与写入权限

- **依赖方向。** Core 不依赖 App 或数据库。App 的托管运行库与规划中的产品表通过稳定 ID 关联。App 服务从已认证主体和工作区版本解析 `Scope`，运行库将它视为不透明值，连同版本一起固定在会话、运行与任务上。无工作区时使用宿主为该主体分配的独立作用域。字符串本身不授予访问权限。
- **当前实现。** 每次实际打开 App 运行库时，Ent 统一检查全部 6 张带 `quail_` 前缀的表并执行迁移，不创建跨表外键，可安全与宿主业务表共库（SQLite / PostgreSQL / MySQL）。本地目录可供多个 App 实例使用，写事务由 SQLite 串行化。
- **App 设计。** 产品模块由可信 App 服务维护，CLI 和 Desktop 通过 App API 调用。将来采用同库方案时，产品表迁移在运行表之后执行，通过稳定 ID 关联托管运行库的会话、运行与任务。采用分库方案时需改用带版本的引用并单独设计跨库恢复。

| 归属 | 模块与数据表 | 表数 | 说明 |
|---|---|---:|---|
| App 运行库 | [6 张通用运行表](#core-storage) | 6 | 统一 `quail_` 前缀，无外键，支持 SQLite / PostgreSQL / MySQL |
| App | [项目与工作区](#app-workspace) | 11 | 规划中：管理项目、仓库、工作区、工作树与租约映射 |
| App | [跨项目目标](#app-goals) | 3 | 规划中：跨项目目标及运行归属 |
| App | [变更、评审与交付](#data-7) | 12 | 规划中：补丁、评审、证据与交付流程 |
| App | [自动化、通知与渠道](#app-channels) | 7 | 规划中：定时触发、收件箱、终端与 Bot 渠道 |

### 原有产品字段归属

下表对照早期设计中的业务字段与规划中的 App 存储位置。App 表只保留通用作用域、身份和资源引用。

| 原列 | 现在从哪里读取 |
|---|---|
| `sessions.project_id`、`sessions.workspace_id` | [session_bindings](#session_bindings) 通过 `scope_id` 指向 [app_scopes](#app_scopes) 的 `project_id` 和 `workspace_id` |
| `agent_profiles.project_id`、`memories.project_id` | 按 `scope`、`scope_version` 查询 [app_scopes](#app_scopes) 的 `project_id`。独立宿主的作用域无需创建 App 记录 |
| `runs.goal_id` | [goal_runs](#goal_runs) 中的 `goal_id`，由 App 按 `run_id` 反查 |
| `execution_leases.worktree_id` | [worktree_leases](#worktree_leases) 中的 `worktree_id`，由 App 按 `lease_id` 反查 |

## 如何读数据字典

| 每张表都有的列 | Ent 类型 | 必填与默认值 |
|---|---|---|
| `id` | String | 主键（`MaxLen(191)` 兼容 MySQL `utf8mb4` 索引），由所属服务生成不透明 ID，创建后不可修改 |
| `created_at` | Time | 创建时写入 UTC 时间，创建后不可修改 |
| `updated_at` | Time | 初始同创建时间，变更时自动刷新 |
| `version` | Int64 | 默认从 1 开始，每次更新递增。业务版本由服务另行校验，例如 `quail_sessions.control_version` |

每张表只列额外字段。类型后带 `?` 表示可空，默认 SQL NULL。可空标量使用 Ent 的 `Optional` 和 `Nillable`，JSON 字段使用 `schema.JSON` 保存原始 JSON，是否可空由字段定义决定。其他字段均必填，写入方或字段默认值负责给值。String 为 UTF-8，Time 为 UTC，Bytes 为二进制内容，JSON 可保存对象、数组和回执标量。金额用 Int64 存百万分之一美元，未知费用保留 NULL。布尔值不与未知混用。

<a id="core-storage"></a>

## 已实现 · App 运行库 6 张表

以下 6 张表对应 [app/internal/store/ent/schema/core.go](../../app/internal/store/ent/schema/core.go) 中的 Ent 实体，统一使用 `quail_` 前缀、无跨表外键，支持 SQLite、PostgreSQL 和 MySQL 自动建表迁移。核心可查询对象（会话、消息、运行、事件与审计、用量账单）拥有独立结构化列与索引，其余控制态与扩展数据统一存于 `quail_records`。

<a id="quail_records"></a>

### `quail_records` · 通用键值分区表

保存任务、执行帧、审批、工具调用、角色配置、记忆、成果、价格版本、带键请求以及宿主自定义分区记录。

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `bucket` | String | 逻辑分区名称（`MaxLen(191)`），例如 `tasks`、`approvals` 或宿主自定义分区 |
| `record_key` | String | 分区内唯一键（`MaxLen(512)`） |
| `data` | Bytes? | 原始记录字节（JSON 或二进制成果内容） |

唯一键 `(bucket, record_key)` · 索引 `(bucket)`

<a id="quail_sessions"></a>

### `quail_sessions` · 会话

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `scope` | String | 宿主传入的不透明作用域（`MaxLen(191)`） |
| `parent_id` | String? | 分叉来源会话 ID（`MaxLen(191)`） |
| `title` | String | 会话标题 |
| `model_id` | String | 当前绑定的默认模型 ID（`MaxLen(191)`） |
| `access_mode` | String | 会话权限上限（`MaxLen(64)`），如 `read_only`、`workspace_write` |
| `control_version` | Int64 | 业务乐观锁版本，默认 1，供 `app.Expect` 校验 |
| `temporary` | Bool | 是否为临时会话，默认 false |
| `runtime_state` | JSON? | 冻结的委派角色、工具集、模板、历史模式、占用运行及消息序号等状态 |

索引 `(scope, updated_at)` · 索引 `(parent_id)`

`ReferenceMode` 和 `ApprovalModelID` 保存在 `quail_sessions.runtime_state`，分别记录会话参考范围与审批模型覆盖。`SetOptions` 按会话版本修改空闲会话。`SetApprovalModel` 写入前校验模型，空串清除，分叉继承。`ContextTokens` 是只读投影，来自上次完成的上下文计量。会话图片使用现有 `artifacts` 和 `artifact_data`，消息里仅保存引用。

<a id="quail_messages"></a>

### `quail_messages` · 会话消息

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `session_id` | String | 所属会话 ID（`MaxLen(191)`） |
| `seq` | Int64 | 会话内消息顺序号，从 1 开始 |
| `role` | String | 消息角色（`MaxLen(32)`），如 `user`、`assistant`、`tool` |
| `revision` | Int64 | 消息内容修订号，默认 1 |
| `body` | JSON | 本地目录存 `Offset`、`Length`、`Hash`，通过文件索引读取消息。宿主注入 `OpenSQL` 时存 `core.Message`（含多模态分块与引用元数据） |

索引 `(session_id, seq)`

<a id="quail_runs"></a>

### `quail_runs` · 运行

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `session_id` | String | 所属会话 ID（`MaxLen(191)`） |
| `scope` | String | 冻结的作用域（`MaxLen(191)`） |
| `request_key` | String? | 显式幂等键（`MaxLen(255)`），未传 `app.Key` 时为空 |
| `state` | String | 运行状态（`MaxLen(32)`），如 `Running`、`CancelRequested`、`Succeeded`、`Failed`、`Cancelled` |
| `model_id` | String | 本次运行使用的模型 ID（`MaxLen(191)`） |
| `control_version` | Int64 | 业务乐观锁版本，默认 1 |
| `started_at` | Time? | 启动时间（UTC） |
| `ended_at` | Time? | 结束时间（UTC） |
| `runtime_state` | JSON? | 输入消息、已接受的追加、用户停止标记、根任务、等待原因、审批/问答标识、委派计划、累计用量、预算与终态结果 |

保留非唯一索引 `(session_id, created_at)` 和 `(request_key)`。新增一个非唯一覆盖索引 `run_session_id_started_at_id_state`，列顺序为 `(session_id, started_at, id, state)`。侧栏选取会话运行摘要和时间线定位运行边界时可直接读取运行头，减少访问 `runtime_state`。

[工作区冷读](local-sessions.md#工作区冷读与恢复)和恢复探测只使用现有结构。每次实际打开工作区引擎时，包括为恢复运行而打开时，`app.Open` 都会执行 Ent 迁移检查。旧库缺少覆盖索引时，Ent 在这一步补建索引。

SQLite 读回时间列的默认值时会去掉 `CURRENT_TIMESTAMP` 外层的括号。适配器在迁移用的表描述副本中使用相同写法，避免因默认值的表示差异重建全部六张表和索引。[重开测试](../../app/internal/store/sqlite_test.go)核对结构未变时 `schema_version` 保持不变，并验证缺失的索引仍会补建。

<a id="quail_events"></a>

### `quail_events` · 运行事件与审计

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `run_id` | String | 所属运行 ID（`MaxLen(191)`） |
| `seq` | Int64 | 运行内单调递增事件序号，从 1 开始 |
| `kind` | String | 事件类型（`MaxLen(64)`），如 `run.started`、`tool.completed`、`approval.resolved` |
| `task_id` | String? | 关联任务 ID（`MaxLen(191)`） |
| `instance_id` | String? | 关联子 Agent 实例 ID（`MaxLen(191)`） |
| `outcome` | String? | 审计/决策结果分类（`MaxLen(64)`） |
| `decision_reason` | String? | 拒绝、审批、预算调整或模型切换等决策原因 |
| `payload` | JSON? | 事件的 `ApprovalID`、`TurnID` 和 `Data`，与同一行的结构化列合成完整事件 |

唯一键 `(run_id, seq)`

<a id="quail_usage_records"></a>

### `quail_usage_records` · 模型用量账单

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `run_id` | String | 所属运行 ID（`MaxLen(191)`） |
| `task_id` | String | 所属任务 ID（`MaxLen(191)`） |
| `provider` | String | 供应商名称或标识（`MaxLen(191)`） |
| `model` | String | 实际调用的远端模型标识（`MaxLen(191)`） |
| `model_version` | String? | 模型版本（`MaxLen(191)`） |
| `input_tokens` | Int64? | 输入 token 数，未知时为空 |
| `output_tokens` | Int64? | 输出 token 数，未知时为空 |
| `cache_read_tokens` | Int64? | 缓存命中读取 token 数，未知时为空 |
| `cache_write_tokens` | Int64? | 缓存写入 token 数，未知时为空 |
| `unit_price_version` | String? | 结算采用的价格版本（`MaxLen(191)`） |
| `cost_usd` | Int64? | 费用（整数微美元，1 USD = 1,000,000），未知时为空 |
| `cost_source` | String | 计费来源（`MaxLen(64)`），取 `provider`、`price_version` 或 `unknown` |
| `outcome` | String | 派发结果（`MaxLen(64)`），取 `ok`、`failed`、`cancelled`、`timeout` 或 `unknown` |
| `billable` | Bool? | 是否产生计费，费用未知时为空 |
| `model_switch_reason` | String? | 发生模型切换时的原因说明 |
| `raw` | JSON? | 完整 `app.UsageRecord` 载荷 |

索引 `(run_id, created_at)` · 索引 `(task_id)`

<a id="app-storage"></a>

## 规划中 · App 产品表 33 张

以下表尚未进入现有 Ent 迁移。将来由可信 App 服务维护，产品表可以引用托管会话、运行和成果。停用产品模块不改变独立调用 Core 的约定。

<a id="app-workspace"></a>

## App · 项目与工作区

将仓库、节点目录、隔离工作树和工作区版本转换为运行库可用的范围与资源引用。

[项目](#projects) · [项目配置历史](#project_settings) · [仓库](#repositories) · [节点目录](#workspaces) · [产品范围及版本](#app_scopes) · [会话与产品范围](#session_bindings) · [工作树](#worktrees) · [环境版本](#environments) · [现场快照](#snapshots) · [任务现场](#workspace_bindings) · [工作树占用关系](#worktree_leases)

<a id="projects"></a>

### `projects` · 项目

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `owner_id` | String | [users.id](#users) |
| `name` | String | 当前作用域内的可读名称 |
| `slug` | String | 稳定短名，按所有者去重 |
| `archived_at` | Time? | UTC |

唯一键 `(owner_id, slug)` · 索引 `(owner_id, archived_at)`

<a id="project_settings"></a>

### `project_settings` · 项目配置历史

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `project_id` | String | [projects.id](#projects) |
| `revision` | Int64 | 同一对象的内容版本 |
| `settings` | JSON | 该版本的项目配置，凭据仅保留引用 |
| `author_id` | String | [users.id](#users) |

唯一键 `(project_id, revision)`

<a id="repositories"></a>

### `repositories` · 仓库

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `project_id` | String | [projects.id](#projects) |
| `name` | String | 当前作用域内的可读名称 |
| `remote_ref` | String? | 远端资源引用 |
| `default_branch` | String? | 默认分支，未知时留空 |

唯一键 `(project_id, name)`

<a id="workspaces"></a>

### `workspaces` · 节点目录

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `project_id` | String | [projects.id](#projects) |
| `node_id` | String | [nodes.id](#nodes) |
| `repository_id` | String? | [repositories.id](#repositories) |
| `name` | String | 当前作用域内的可读名称 |
| `root_path` | String | 节点上的工作区根路径 |
| `canonical_key` | String | 节点核验后的规范路径标识，用于判重 |
| `trust_state` | String | 未核验、已信任或已撤销 |

唯一键 `(node_id, canonical_key)` · 索引 `(project_id, name)`

<a id="app_scopes"></a>

### `app_scopes` · 产品范围及版本

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `owner_id` | String | [users.id](#users) |
| `scope` | String | 传给运行库的不透明范围标识 |
| `scope_version` | Int64 | 每次改变绑定均生成新版本 |
| `project_id` | String | [projects.id](#projects) |
| `workspace_id` | String? | [workspaces.id](#workspaces)，仅项目级范围可空 |
| `workspace_version` | Int64? | 工作区版本，与工作区同时指定 |
| `revoked_at` | Time? | 撤销后停用原范围，不删除历史绑定 |

唯一键 `(scope, scope_version)` · 索引 `(project_id, workspace_id)` · 索引 `(workspace_id, workspace_version)`

<a id="session_bindings"></a>

### `session_bindings` · 会话与产品范围

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `session_id` | String | [quail_sessions.id](#quail_sessions) |
| `scope_id` | String | [app_scopes.id](#app_scopes)，与会话冻结的 scope 和 scope_version 一致 |
| `bound_at` | Time | 此时起对产品可见 |
| `released_at` | Time? | 关闭绑定后保留历史，不能沿用旧权限 |

唯一键 `(session_id, scope_id)` · 索引 `(scope_id, released_at)`

<a id="worktrees"></a>

### `worktrees` · 工作树

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `repository_id` | String | [repositories.id](#repositories) |
| `node_id` | String | [nodes.id](#nodes) |
| `path` | String | 由执行节点核验的目标路径 |
| `branch` | String? | 绑定分支，分离头指针时可空 |
| `base_sha` | String | 比较基线 |
| `head_sha` | String | 候选提交 |
| `lease_epoch` | Int64 | 当前工作树写入代次，接管时递增 |
| `state` | String | 状态迁移由所属模块校验 |

唯一键 `(node_id, path)` · 索引 `(repository_id, state)`

<a id="environments"></a>

### `environments` · 环境版本

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `workspace_id` | String | [workspaces.id](#workspaces) |
| `revision` | Int64 | 同一对象的内容版本 |
| `manifest` | JSON | 已核验的环境和依赖配置 |
| `digest` | String | 内容完整性摘要 |
| `state` | String | 状态迁移由所属模块校验 |

唯一键 `(workspace_id, revision)`

<a id="snapshots"></a>

### `snapshots` · 现场快照

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `workspace_id` | String | [workspaces.id](#workspaces) |
| `base_sha` | String? | 比较基线 |
| `manifest_ref` | String | 不可变清单引用 |
| `digest` | String | 内容完整性摘要 |
| `author_id` | String | [users.id](#users) |

索引 `(workspace_id, created_at)`

<a id="workspace_bindings"></a>

### `workspace_bindings` · 任务现场

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `task_id` | String | App 任务 ID |
| `workspace_id` | String | [workspaces.id](#workspaces) |
| `worktree_id` | String? | [worktrees.id](#worktrees) |
| `environment_id` | String? | [environments.id](#environments) |
| `snapshot_id` | String? | [snapshots.id](#snapshots) |
| `mode` | String | 本次占用方式，写入使用 write |
| `bound_at` | Time | UTC |
| `released_at` | Time? | UTC |
| `scope_id` | String | [app_scopes.id](#app_scopes)，当前任务使用的工作区版本 |
| `resource_ref` | String | 交给运行库作为执行现场的资源身份 |
| `resource_version` | String | 交给运行库复核的资源版本 |

索引 `(task_id, released_at)` · 索引 `(worktree_id, released_at)`

<a id="worktree_leases"></a>

### `worktree_leases` · 工作树占用关系

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `lease_id` | String | App 租约 ID |
| `worktree_id` | String | [worktrees.id](#worktrees) |
| `binding_id` | String | [workspace_bindings.id](#workspace_bindings) |
| `lease_epoch` | Int64 | 派发时看到的工作树代次，旧值不得提交 |

唯一键 `(lease_id)` · 索引 `(worktree_id, lease_epoch)`

<a id="app-goals"></a>

## App · 跨项目目标

产品目标可以跨项目，单个 Run 只在一个已解析的作用域中执行。

[跨项目目标](#goals) · [参与项目](#goal_projects) · [跨项目运行归属](#goal_runs)

<a id="goals"></a>

### `goals` · 跨项目目标

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `owner_id` | String | [users.id](#users) |
| `title` | String | 用户可见标题 |
| `criteria` | JSON | 各项目共同采用的验收条件 |
| `state` | String | 状态迁移由所属模块校验 |

索引 `(owner_id, state)`

<a id="goal_projects"></a>

### `goal_projects` · 参与项目

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `goal_id` | String | [goals.id](#goals) |
| `project_id` | String | [projects.id](#projects) |
| `role` | String | 此记录参与者的角色 |
| `state` | String | 状态迁移由所属模块校验 |

唯一键 `(goal_id, project_id)` · 索引 `(project_id)`

<a id="goal_runs"></a>

### `goal_runs` · 跨项目运行归属

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `goal_id` | String | [goals.id](#goals) |
| `run_id` | String | [quail_runs.id](#quail_runs) |
| `project_id` | String | [projects.id](#projects)，该项目必须属于此目标 |

唯一键 `(run_id)` · 索引 `(goal_id, project_id)`

<a id="data-7"></a>

## App · 变更、评审与交付

把通用成果绑定到确定的代码版本。评审决定、操作授权和远端执行是三种独立记录。

[变更集](#change_sets) · [候选版本](#revisions) · [补丁](#patches) · [评审](#reviews) · [问题定位](#findings) · [验证证据](#evidence) · [评审决定](#review_decisions) · [远端变更请求](#pull_requests) · [交付方案](#delivery_plans) · [交付目标](#delivery_targets) · [发布尝试](#deployments) · [远端操作](#external_operations)

<a id="change_sets"></a>

### `change_sets` · 变更集

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `workspace_id` | String | [workspaces.id](#workspaces) |
| `task_id` | String? | App 任务 ID |
| `base_id` | String | [snapshots.id](#snapshots) |
| `state` | String | 状态迁移由所属模块校验 |

索引 `(workspace_id, state)`

<a id="revisions"></a>

### `revisions` · 候选版本

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `change_set_id` | String | [change_sets.id](#change_sets) |
| `revision` | Int64 | 同一对象的内容版本 |
| `parent_id` | String? | [revisions.id](#revisions) |
| `snapshot_id` | String | [snapshots.id](#snapshots) |
| `digest` | String | 内容完整性摘要 |

唯一键 `(change_set_id, revision)`

<a id="patches"></a>

### `patches` · 补丁

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `revision_id` | String | [revisions.id](#revisions) |
| `artifact_id` | String | App 成果 ID |
| `base_digest` | String | 生成差异时的内容基线摘要 |
| `path` | String | 由执行节点核验的目标路径 |
| `hunk_key` | String | 变更块的稳定标识 |

唯一键 `(revision_id, path, hunk_key)`

<a id="reviews"></a>

### `reviews` · 评审

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `revision_id` | String | [revisions.id](#revisions) |
| `reviewer_id` | String? | 评审者主体 ID |
| `instance_id` | String? | App 子 Agent 实例 ID |
| `state` | String | 状态迁移由所属模块校验 |
| `summary_ref` | String? | 受控摘要引用 |

索引 `(revision_id, state)`

<a id="findings"></a>

### `findings` · 问题定位

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `review_id` | String | [reviews.id](#reviews) |
| `path` | String | 由执行节点核验的目标路径 |
| `line_start` | Int64 | 问题起始行，从 1 开始 |
| `line_end` | Int64 | 问题结束行，包含该行 |
| `severity` | String | 问题严重程度 |
| `issue_ref` | String | 问题说明和复现材料引用 |
| `fingerprint` | String | 同次评审内的问题去重依据 |
| `state` | String | 状态迁移由所属模块校验 |

唯一键 `(review_id, fingerprint)`

<a id="evidence"></a>

### `evidence` · 验证证据

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `revision_id` | String? | [revisions.id](#revisions) |
| `task_id` | String? | App 任务 ID |
| `artifact_id` | String | App 成果 ID |
| `kind` | String | 记录类型，由所属模块限定取值 |
| `input_digest` | String | 验证时实际输入内容的摘要 |
| `exit_code` | Int64? | 确认退出后的返回码，未知时留空 |
| `case_count` | Int64? | 实际执行的用例数，零用例不能视为通过 |
| `outcome` | String | 处理结果 |

索引 `(revision_id, kind)` · 索引 `(task_id)`

<a id="review_decisions"></a>

### `review_decisions` · 评审决定

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `review_id` | String | [reviews.id](#reviews) |
| `finding_id` | String? | [findings.id](#findings) |
| `author_id` | String | 评审者主体 ID |
| `outcome` | String | 处理结果 |
| `reason_ref` | String? | 决定依据的引用 |
| `revision_digest` | String | 决定所绑定的候选版本摘要 |

索引 `(review_id, created_at)`

<a id="pull_requests"></a>

### `pull_requests` · 远端变更请求

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `repository_id` | String | [repositories.id](#repositories) |
| `platform` | String | 目标系统或托管平台 |
| `remote_id` | String | 外部系统返回的稳定标识 |
| `revision_id` | String | [revisions.id](#revisions) |
| `base_sha` | String | 比较基线 |
| `head_sha` | String | 候选提交 |
| `state` | String | 状态迁移由所属模块校验 |

唯一键 `(repository_id, platform, remote_id)`

<a id="delivery_plans"></a>

### `delivery_plans` · 交付方案

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `goal_id` | String? | [goals.id](#goals) |
| `owner_id` | String | 所属主体 ID |
| `revision` | Int64 | 同一对象的内容版本 |
| `steps` | JSON | 经确认的操作顺序与前置条件 |
| `state` | String | 状态迁移由所属模块校验 |

索引 `(owner_id, state)`

<a id="delivery_targets"></a>

### `delivery_targets` · 交付目标

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `plan_id` | String | [delivery_plans.id](#delivery_plans) |
| `revision_id` | String | [revisions.id](#revisions) |
| `pr_id` | String? | [pull_requests.id](#pull_requests) |
| `target_key` | String | 方案内唯一定位目标的标识 |
| `action` | String | 要执行或已审计的操作类型 |
| `state` | String | 状态迁移由所属模块校验 |

唯一键 `(plan_id, target_key, action)`

<a id="deployments"></a>

### `deployments` · 发布尝试

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `target_id` | String | [delivery_targets.id](#delivery_targets) |
| `environment_id` | String | [environments.id](#environments) |
| `attempt_no` | Int64 | 同一父记录中的尝试次数，从 1 开始 |
| `state` | String | 状态迁移由所属模块校验 |
| `remote_ref` | String? | 远端资源引用 |
| `started_at` | Time? | UTC |
| `ended_at` | Time? | UTC |

唯一键 `(target_id, attempt_no)`

<a id="external_operations"></a>

### `external_operations` · 远端操作

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `intent_id` | String | App 工具动作 ID |
| `target_id` | String? | [delivery_targets.id](#delivery_targets) |
| `service` | String | 对端平台或服务 |
| `remote_key` | String | 外部系统提供的业务标识 |
| `state` | String | 状态迁移由所属模块校验 |
| `last_checked_at` | Time? | UTC |

唯一键 `(intent_id)` · 索引 `(service, remote_key)`

<a id="app-channels"></a>

## App · 自动化、通知与渠道

产品流程使用可重放的事件，按设备和平台范围记录触发、确认与投递。

[触发计划](#schedules) · [触发记录](#schedule_runs) · [收件箱](#notifications) · [终端实例](#terminals) · [渠道绑定](#bot_bindings) · [渠道回执](#bot_deliveries) · [组件版本](#widgets)

<a id="schedules"></a>

### `schedules` · 触发计划

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `owner_id` | String | 所属主体 ID |
| `workspace_id` | String? | [workspaces.id](#workspaces) |
| `timezone` | String | 触发时区，如 Asia/Shanghai |
| `rule` | String | 触发条件表达式 |
| `target_ref` | String | 目标对象引用 |
| `state` | String | 状态迁移由所属模块校验 |
| `next_at` | Time? | UTC |

索引 `(state, next_at)`

<a id="schedule_runs"></a>

### `schedule_runs` · 触发记录

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `schedule_id` | String | [schedules.id](#schedules) |
| `scheduled_at` | Time | UTC |
| `run_id` | String? | [quail_runs.id](#quail_runs) |
| `state` | String | 状态迁移由所属模块校验 |

唯一键 `(schedule_id, scheduled_at)`

<a id="notifications"></a>

### `notifications` · 收件箱

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `user_id` | String | 所属主体 ID |
| `event_id` | String? | [quail_events.id](#quail_events) |
| `kind` | String | 记录类型，由所属模块限定取值 |
| `target_ref` | String | 目标对象引用 |
| `summary_ref` | String | 受控摘要引用 |
| `read_at` | Time? | UTC |

索引 `(user_id, read_at, created_at)`

<a id="terminals"></a>

### `terminals` · 终端实例

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `workspace_id` | String | [workspaces.id](#workspaces) |
| `node_id` | String | 执行节点 ID |
| `instance_key` | String | 本次受管终端的稳定身份 |
| `owner_id` | String | 所属主体 ID |
| `state` | String | 状态迁移由所属模块校验 |
| `screen_ref` | String? | 允许恢复的历史画面引用 |
| `last_seq` | Int64 | 最近确认的输出序号 |

唯一键 `(node_id, instance_key)`

<a id="bot_bindings"></a>

### `bot_bindings` · 渠道绑定

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `owner_id` | String | 所属主体 ID |
| `channel` | String | 平台适配器类型 |
| `account_ref` | String | 已验证的平台账号引用 |
| `chat_ref` | String | 已绑定会话或群组引用 |
| `permissions` | JSON | 渠道允许的操作和目标范围 |
| `revoked_at` | Time? | 非空时已撤销 |

唯一键 `(channel, account_ref, chat_ref)`

<a id="bot_deliveries"></a>

### `bot_deliveries` · 渠道回执

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `binding_id` | String | [bot_bindings.id](#bot_bindings) |
| `direction` | String | 入站或出站 |
| `remote_key` | String | 外部系统提供的业务标识 |
| `event_id` | String? | [quail_events.id](#quail_events) |
| `payload_ref` | String? | 受控载荷位置，日志不复制正文 |
| `state` | String | 状态迁移由所属模块校验 |
| `message_key` | String? | 平台消息稳定标识 |
| `event_kind` | String? | 消息动作类型 |
| `message_version` | String? | 平台消息版本 |
| `body_digest` | String | 去重时识别同键异参，正文受限保存 |

唯一键 `(binding_id, direction, remote_key)` · 唯一键 `(binding_id, direction, message_key, event_kind, message_version)`

<a id="widgets"></a>

### `widgets` · 组件版本

| 字段 | Ent 类型 | 关联或约定 |
|---|---|---|
| `artifact_id` | String | App 成果 ID |
| `widget_key` | String | 组件跨版本的稳定标识 |
| `revision` | Int64 | 同一对象的内容版本 |
| `kind` | String | 记录类型，由所属模块限定取值 |
| `config` | JSON | 白名单允许的配置属性，不含执行脚本 |
| `summary_ref` | String | 受控摘要引用 |

唯一键 `(widget_key, revision)`

<a id="constraints"></a>

## 并发、恢复与迁移验收

App 的 6 张通用表采用跨数据库兼容的主键、唯一键和查询索引（不含方言专有的部分唯一索引和跨表外键），权限、跨运行校验、幂等及恢复由服务和数据库事务共同保证。以下为验收场景，其中涉及产品表或其他数据库的要求供后续实现使用。

| 写入场景 | 必须验证的行为 |
|---|---|
| 首次提交 | 在一个短事务中写入请求（带键时）、输入消息、运行、根任务、首次尝试和事件。同键同参只返回原结果，异参拒绝。模拟提交成功但响应丢失，用原键查到同一运行。任何单项失败全部回滚 |
| 消息与分叉 | 消息正文修订保留历史版本，不覆盖已提交旧版。返回答复前校验消息与运行属于同一会话。切换压缩点后，从两个位置分别分叉应得到不同快照和正确的原始历史 |
| 任务与依赖 | 每次运行恰好一个根任务。父子、依赖与实例必须属于同一 Run。拒绝自环、跨运行依赖和间接环。重发子任务不重复预留额度 |
| 轮次与恢复 | 持有有效租约的尝试才能推进模型派发。重启只补读已提交事件与原回执，处于派发中的模型轮次转为 `Unknown` 并结算一条 `outcome=unknown` 账单，禁止因重放再次调用模型或工具 |
| 工具与回执 | 同轮工具回执按声明次序和原模型调用 ID 配对。一次工具调用的动作状态与回执随调用保存。未获得停止证明前不可记录 Cancelled，状态不明不得重派。Runner 独立保存接收与执行回执 |
| 授权与撤销 | approvals 仅允许 pending 在有效期内按版本变更一次。决策前和实际执行前分别核验主体、范围、策略、详情摘要和基线。消费 grants 时原子更新并保证 0 ≤ used ≤ max_uses。可变目标一旦改变，旧许可失效。`allow` 与人工批准的 `ask` 仅对同一 `CallID` 有效，在派发或创建子任务的事务内复核绑定并设置 `ConsumedAt`。重复、已消费或过期判决不得派发 |
| 费用 | 实际派发逐次计费并落盘 `quail_usage_records`。结算时同事务更新预留与用量，子任务分得的预留从父任务未分配额度中扣减。未知费用保留待结算占用，详见[用量字段](../06-observability/usage-budget.md#records) |
| 内容保留 | 普通会话保留至用户主动删除，清理前核对分支快照的独立引用。临时会话不得持久化正文、可逆摘要、索引或调试副本。日志与事件不复制密钥和敏感原文 |
| 产品范围与现场 | session_bindings 在 released_at 为空时对 session_id 建部分唯一索引。workspace_bindings 在 worktree_id 非空、mode 为 write、released_at 为空时对 worktree_id 建部分唯一索引。撤权和接管使原范围或旧租约代次失效 |
| 模块建库与重启 | 分别验证 SQLite、PostgreSQL、MySQL 下的独立 App 建库（含重复打开幂等性）和启用 App 模块时的建库与重启。校验唯一键、读取游标和未确认动作 |

内置模板由代码嵌入，离线 [Prompt 组装](core-prompt.md)、设备输入草稿和原始凭据均不入业务表。全文检索索引按数据库能力单独建设，允许根据获准来源重建。
