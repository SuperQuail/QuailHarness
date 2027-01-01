# Desktop 修改计划 · 职责拆分、TODO、上下文统计与 SSH

[文档目录](../README.md) · [开发路线](development-roadmap.md) · [当前工作台用法](phase-3-usage.md) · [远程工作区](../05-workspace/remote.md#current)

开发基线为 `c8e8219`。A 至 F 离线复核和 [Windows 原生功能回归](#f-native)通过。SSH 的实现、首败与跳过项见 [E 复核记录](#e-evidence)，**Windows → Linux 实机及最终联合场景仍待验收**。查阅[基线实测](#baseline)、[阶段验收表](#acceptance)、[对照样本](#sampling)和 [F 分层验收](#f-checks)。

本轮让用户在本机和 SSH 工作区都能看到主 Agent 的计划、当前请求的上下文占用和实际执行操作的机器。第一步把会话策略和运行状态交给 App 统一管理，接着用上下文圆环验证增量更新，再接入 TODO。SSH 可以在会话策略明确后并行推进。

## 1. 实施顺序

| 批次 | 依赖 | 独立交付与通过条件 |
| --- | --- | --- |
| A　职责拆分 | 现有代码 | 同一组配置通过 App 和工作台得到相同的模型、角色、工具与权限。现有本机、Bot 和 SSH 限制保持有效 |
| B　运行快照与增量更新 | A 的会话和权限边界 | 当前运行可查询、可续订。重复、迟到和跨会话事件不会覆盖新状态 |
| C　运行时上下文统计 | B | 一次长任务结束前，圆环已经历请求估算、回执校准、工具结果回填和压缩后的更新 |
| D　主 Agent TODO | A 的工具注册、B | 无子 Agent 也能显示计划。进度可恢复，完成清单项不改变执行任务状态 |
| E　SSH 正式接入 Desktop | A，连接状态复用现有工作台通知 | Windows 正常启动后可显式连接 Linux，断线能识别、重连可对账、本机工作不受影响 |
| F　联合验收 | C、D、E | 同一套任务在本机与真实 Linux 工作区完成。记录启动开销、请求次数、操作回执和未覆盖项 |

每批先补行为测试，再改实现和文档，独立构建、提交。A 先交付策略与工具注册入口，存量工具按组迁移。提取执行循环的重复逻辑可在 C、D、E 之后单独提交，避免把整套运行时重写设为前置条件。

<a id="acceptance"></a>

### 阶段验收表

收到来源提交后，按项核对分叉点、文件差异和行为测试。对从 `c30a5fa` 分叉的改动，单独核对 `c8e8219` 的无模型断言是否保留。只将复核过的路径或补丁纳入独立集成树。每项在对应复选框旁记下来源 SHA、实跑命令、结果及未测项。每阶段完成后形成一个正式提交，交付分支只做快进。基线实测单列，不能用来勾选阶段结果。

| 阶段 | 来源 SHA | 集成提交 | 实跑命令与结果 | 待验证范围 |
| --- | --- | --- | --- | --- |
| A | `ca22c69`、`7e0bf04`、`581a979`、`98f8431` | `a770bda645a3a55c8031d2160118987f04a9ad7d` | [四项复核、组合回归、全仓测试与构建](#a-evidence)通过 | 仅离线与模拟验证。真实 SSH、桌面打包及实机联合验收留给 E、F |
| B | `a311854`、`0165340` | `5c41bcabc09d4683380a89ad2d13f8ac5b366779` | [快照、订阅、权限、调用数和整批复测](#b-evidence)通过 | 使用临时数据与模拟模型。计量和清单的真实生产者留给 C、D，桌面与实机联合场景留给 F |
| C | `18da5a6ae93af6b7a93da4477a0a228b87b929d2` | `310f31d2917bbcab73a0e72f564e4e1677ef90cc` | [请求计量、重试、圆环与整批复测](#c-evidence)通过 | 离线模型与本机回环验证。原生窗口、实际提供商和联合验收未测 |
| D | `faccd1e3a06895a34a7e621211bb8efa236bd1e7` | `53f893a5c8588ded7e626068f3118843df568a36` | [清单授权、计量并存、版本恢复和面板四态](#d-evidence)通过 | 本机模拟和隔离数据通过。真实 SSH、原生窗口及联合验收未测 |
| E | `ad623f3`、`dd964a1` | `cdb50c0ab937ee406fc15ba9f82e955ccf4058ce` | [启用、授权、旧订阅、操作回执与离线复测](#e-evidence) | **Windows → Linux 实机待验收**。本轮使用回环模型、模拟连接与临时数据，未启动原生窗口 |
| F | `54d7a97`、`257430c`、`2819582` | [正式提交定位](#f-revision) | [分层验收记录](#f-checks) · [同名目标离线回归](#f-journey) · [启动对照](#f-startup) · [Windows 原生](#f-native) | [Windows → Linux 实机 T08–T12](#f-live)和同名项目最终实机场景均待验收 |

**每阶段复核**　在集成树记录实际版本与命令。失败时先定位原因，保留首次失败和复测结果。复测通过的单项不能替代失败的全套测试。

- Go 使用 `GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOWORK=off QUAIL_LIVE_MAGPIE=0`，运行 `go test ./...`、`go build ./...`。对本批新增和修改的 Go 文件运行 `gofmt -l`，核对输出为空。检查 `git diff --check` 和 `git diff --cached --check`，对照阶段起点核验最终路径。
- 涉及前端时在独立树按锁文件离线安装或复用同版依赖，依次运行 `npm run build`、`npm run test:ui`、`node tests/phase3-workbench.cjs`。核对 `test:ui` 确实执行启动和增量用例。扩展后另跑 `node tests/startup-workbench.cjs` 与 `node tests/incremental-workbench.cjs`，分别记录结果。
- 使用临时目录、模拟模型和离线连接替身。完整桌面打包留到 F。真实 Linux 路径仅在测试机另获授权后执行，未测时保持空框。

## 2. A · 明确谁做决定

| 层级 | 负责 | 边界检查 |
| --- | --- | --- |
| Core | 模型协议、单 Agent 执行、Prompt、历史运算、上下文预算、通用工具协议与校验 | 单独传入模型、工具和历史即可运行。无 App、存储、项目或 UI 依赖 |
| App 与 `app/workbench` | 会话策略、模型路由、角色与工具授权、任务与 TODO、预算、审批、持久化、工作区绑定和连接状态 | 直接调用 App 能创建会话、运行、观察和恢复。执行前复核授权与目标 |
| `internal/workbench` | Desktop 与浏览器共用的宿主，提供 HTTP、身份校验、用户确认、系统能力与凭据适配、对外字段过滤 | 宿主提供权限上限和用户决定。业务规则在 App 统一执行，前端禁用按钮仅作提示 |
| Desktop | `cmd/qhdesktop`、`internal/native` 和 `src/` 负责启动、窗口、系统交互、设置界面及运行状态展示 | 展示 App 给出的有效权限、占用和目标。浏览器与桌面可采用不同的宿主上限 |
| Runner | `runner/local`、`runner/ssh` 与 Linux `qh-runner` 在目标环境校验路径、执行、隔离、续租和返回回执 | App 按能力调用。Runner 拒绝越界操作，连接失败时保持原目标 |

- [x] **会话策略。** 从 [session_policy.go](../../internal/workbench/session_policy.go) 和 [session_options_policy.go](../../internal/workbench/session_options_policy.go) 提取模型路由固定、推理等级、主子角色、工具范围、审批模型和访问上限。手动创建、Bot 派发和空闲修改共享判断。运行中换模保留已冻结的角色、授权和工具范围，复核新模型能力。
- [x] **配置与标题。** `internal/settings` 已引用 App。由宿主将配置快照、版本、模型解析器和凭据访问能力传入 App，避免反向依赖。把标题生成规则移到已有 [App 标题服务](../../app/session_title.go)，保留用户改名优先、旧请求去重与无模型时的回退行为。
- [x] **工具归属。** 先打通 App 自有工具定义、选择和执行。核对 [Core 注册表](../../core/registry.go)、[工具组](../../core/toolset/set.go)、[引擎装载](../../app/engine.go)、[运行时过滤](../../app/tools.go) 和 [副作用判断](../../app/effects.go)。将 `task_*`、`agent_*`、`memory_*`、`artifact_*` 分组迁到 App，连同专用校验、工具版本、权限分类、角色预设和发现规则一起迁移。Git 继续由 App 提供。新 TODO 直接走 App 注册入口。工具描述和内置提示词使用英文，未实现或未获准的工具不发给模型。
- [x] **执行循环。** 用相同的模拟模型、历史和工具回执对照 [Core 单轮](../../core/turn.go) 与 [App 托管执行](../../app/runtime.go)。只提取仍重复的压缩触发、溢出恢复和工具回填判断，复用已有 `FitContext`。App 保留预算预留、审批、停止、追加指令、子任务和重启恢复。用对照测试决定是否继续提取单步执行接口。

**验收重点**　无工具模型、从零开始、只读、受限子角色、审批模型缺失、同 ID 模型路由改变、并发修改设置、Bot 与远端越权都要有拒绝或降权用例。保留 Core 独立调用测试，增加不启动窗口或 HTTP 服务的 App 会话测试。同步更新 [模块分工](core-design.md)、[App API](app-api.md)、[工具集](core-toolsets.md) 和仓库开发约定中已经过时的职责说明。

<a id="a-evidence"></a>

### A 逐项复核记录

复核基点为 `c8e8219`。下列来源的父提交为 `c30a5fa`，与无模型启动断言无路径重叠。基线红测使用临时 `go test -overlay` 仅加载测试，合入后去掉覆盖直接跑工作树。比较的是行为断言，接口不匹配或编译失败不算复现。

- [x] **A1 会话策略**　`ca22c69913b90b42208754ef2587ab7a3be2a908` 的 20 个路径含 19 个 Go 文件和 App API 文档。先核对原始字节，再将 7 处导入改为 `app/toolset`。入口为 [`SessionPolicy.EngineConfig`](../../app/workbench/session_policy.go)、[`Engine.ChangeSession`](../../app/session_policy.go)。`Manager.ChangeSession` 额外核实引擎和工作区绑定。
  - `go test -count=1 -v -run '^TestPolicyAppAndHostParity$' ./internal/workbench` 通过 6 例。独立构造 SDK 输入和工作台设置，比较固定模型路由、推理等级、参考模式、主工具全集、子角色名称与权限。手动创建保留授权，Bot 和模拟远端限工作区读写，空闲切换到纯文本模型清空工具，运行中换模不重建角色，缺少审批模型时拒绝。
  - `TestSessionPolicyDirectApp` 用临时目录直接打开 App，实际发送并等待手动和 Bot 请求，覆盖从零开始、无工具、只读和主角色上限。`TestSessionPolicyIdleAndLive`、`TestRunModelSessionOptions` 验证活动运行绑定、运行中换模、审批覆盖和版本冲突。`TestSessionPolicyRemoteCeiling` 使用模拟 Runner，不连接远端。
- [x] **A2 自动标题**　`7e0bf047b131c8e0dbe78ed8300824e223166717` 的 6 个文件已逐一比对。旧版按原接口复现 `TestAutoTitleLateResult/next_send` 写入 `late`。`TestSessionTitleSettingsChangedDuringGeneration` 的换路由和同版本换配置源两例均写入 `stale title`。修后这三例都保留本地标题，手动改名、重建、重放、并发去重、超时和无模型回退也通过。
  - `go test -count=3 -run '^Test(AutoTitle|SessionTitle)' -v ./app ./internal/workbench` 的 App 8 项与宿主 5 项各通过三轮。显式工具模型使用模拟传输，依次命中 `remote-b`、`remote-a`，禁用、失效、演示与未选择时没有额外派发。
  - `go test -count=1 -run '^Test(SessionOptionsTransactionalGuards|SessionOptionsRejectBusyAndConcurrentUpdate|PolicyFourLevelsAndRoutePins|PolicyRejectsReboundRoute|RunModelSessionOptions|PolicySessionRequests|BotRouteTracksEffectiveEffort|PolicyLimitsAndDemo)$' -v ./app ./internal/workbench` 通过 8 项。`go build ./app ./internal/workbench`、`go vet ./app ./internal/workbench` 通过。已核对 [App 签名](app-api.md)和[宿主路由适配](../../internal/workbench/session_title.go)。
- [x] **A2 配置接入**　与 A1 同源。`Snapshot` 提供版本、路由、模型解析器与限定范围的凭据查询。解析后由宿主核对配置源并锁定版本，写入完成后释放。`internal/settings` 依赖 App。App 不导入宿主设置或窗口包。
  - 基线用 `go test -count=1 -overlay=…` 独立复现 [7 个宿主拒绝场景](../../internal/workbench/session_policy_admission_test.go)。解析期间并发保存，新建、Bot 派发、空闲修改、运行中换模、会话审批覆盖均错误返回 `<nil>`。取消审批模型后仍能修改会话，从零模式仍接受显式扩张工具范围。修后前五项返回配置冲突，其余两项拒绝，均未写入变更。凭据缺失、解析器收窄工具、路由改绑、手动标题优先和重放去重在同树复测中通过。
- [x] **A3 工具归属**　`581a979f0baa081ddeadd681a32e05e4524e2519` 共 137 个路径。[App 目录](../../app/registry.go)接管任务 3 项、委派与子角色回报 9 项、记忆 5 项、成果 3 项。迁移前逐项读取原定义，迁移后由 [TestAppCatalogRevisions](../../app/tool_ownership_test.go) 核对 20 组名称、版本及 Schema 摘要。四种模式共 80 次授权判断通过。
  - 基线中纯文本模型仍收到 Core 5 个定义、App 8 个定义，App 可发现 14 个候选。修后两种能力声明均限制 App 可见和可发现数量为零，已知引用也不能加载。无读取权、无发现入口、模型禁用工具三例均不再提示用 `artifact_read` 取回归档。
  - 旧版允许扩展抢占 `git_status` 和 `git_diff`。迁移后 App 在筛选前拒绝业务和 Git 同名扩展。Core 可以独立注册同名自定义工具。四组参数校验、延迟加载、任务创建与回填通过。非法委派批次的 `tool_calls` 为零。原 Git 查询、审批、只读与恢复测试一并保留。

- [x] **A4 执行循环**　`98f84311ca9b4f5829c05baf0a98ddb2617a7a8c` 的 9 个文件在单独复核时与来源逐字节一致。合入 A3 时保留 `app/runtime.go` 的两组修改。基线使用同一个 `TestTurnLoopParity`，排除另一个依赖新增方法的独立重触发用例。只有裁剪达标场景失败。旧版 App 只按裁剪前压力触发，轮内计划返回 `ErrNotFound` 后又请求历史摘要，得到 `ask pair summary latest`。Core 得到 `ask pair trimmed`。修后两处复用 `FitContext`、`NeedsCompaction`、溢出判断和工具回填，App 的硬预算检查仍独立生效。保留两个执行循环，暂不提取单步接口。

| 同一组输入 | 基线请求数（Core / App） | 合入后请求轨迹（两端相同） | 请求数（Core / App） | 实际执行工具（Core / App） |
| --- | ---: | --- | ---: | ---: |
| 普通续接 | 3 / 3 | `ask pair latest` | 3 / 3 | 3 / 3 |
| 旧结果裁剪达标 | 3 / 4 | `ask pair trimmed` | 3 / 3 | 3 / 3 |
| 裁剪后仍高于目标 | 4 / 4 | `ask pair summary stage` | 4 / 4 | 3 / 3 |
| 回填后溢出 | 5 / 5 | `ask pair summary retry latest` | 5 / 5 | 3 / 3 |

请求数含摘要、失败派发和重试。模型可见回执、顺序和调用 ID 一致。原长回执在 Core 历史与 App 工具记录中均保留。详见[对照用例](../../app/turn_parity_test.go)。

- `go test -count=1 -v -run '^TestTurn(LoopParity|RearmAfterHigherRefit)$' ./app` 通过四种场景及重新估算后防重复触发检查。`go test -count=1 -v -run '^TestTurn(CompactionDecisions|OverflowDecisions|ContinueWithPreviews)$' ./core` 通过阈值、重试上限、取消、受保护协议和错序回执检查。
- A2 标题与 A4 同树运行 `go build ./core ./app ./internal/workbench`、`go vet ./core ./app ./internal/workbench`，均通过。`go list -mod=readonly -deps` 分包检查 `./core`、`./core/prompt`、`./core/toolset`、`./app`，未发现 Core 引用 App 或数据库、子包反向引用 Core、App 依赖宿主设置或窗口。
- 独立扩展回归按下列文件选择顶层测试名，逐包执行 `go test -count=1 -json -run "^($names)$" "./$pkg"`。同一包内的 `$names` 以竖线连接，按测试名逐一核对通过记录，无失败或跳过。各项计数包含前述同名用例。
  - `core` 68 项，取 `agent_file_*`、`compaction*`、`context*`、`file_read_page`、`output_allowance`、`overflow`、`prepare_tool_batch`、`tool_batch`、`tool_projection_budget`、`tool_schedule`、`turn*` 对应的 `*_test.go`。
  - `app` 100 项，取 `approval_recovery`、`compaction*`、`context*`、`delegation_inputs`、`effects`、`file_tool_plan`、`history_replay`、`interrupted_session`、`model_retry`、`output_allowance`、`overflow`、`recovery_index`、`session_options`、`session_title`、`tool_projection_budget`、`turn*` 对应的 `*_test.go`。
  - `internal/workbench` 5 项，取 `session_title_test.go`。

#### A 组合复测

首次组合测试有 119 个顶层用例通过，`TestPolicyCannotBypassReadOnly` 在 `permissions_test.go:87` 收到 `<nil> {allow }`。原测试把业务工具名直接交给已移除业务目录的 Core。保留命令和文件对 Core 的拒绝断言，记忆与成果改走 [App 实际授权入口](../../app/permissions.go)。四个写工具均验证旧版引用和真实版本，宿主即使返回 `allow`，只读任务仍须拒绝。真实版本还须返回只读原因。8 个授权与目录用例各复测 3 次通过。

加入同一配置对照后，使用原筛选条件重跑以下命令。6 包共 121 个顶层用例通过，无跳过。`app` 61 项、`app/toolset` 2 项、`app/workbench` 6 项、`internal/workbench` 22 项、`core` 28 项、`core/toolset` 2 项。四组循环的请求轨迹、回填顺序、实际执行次数与上表一致，错序回执仍被拒绝。

```bash
run='^Test(SessionPolicy|Policy|SessionTitle|RunModel|BotRouteTracksEffectiveEffort|AutoTitle|SessionOptions|TurnLoopParity|TurnRearmAfterHigherRefit|TurnCompactionDecisions|TurnOverflowDecisions|TurnContinueWithPreviews|AppCatalog|AppBuiltin|AppRejectsToolName|AppTool|AppProposal|CoreHasNoApp|Standalone|Builtin|ToolRegistry|CompactionArchive|Git|PermissionMatrix|BotSession|Delegation|HostSessionNone|PresetComposition|SetJSON|JobTools|ApprovalReviewAgentSpawn|ToolProjection)'
go test -count=1 -v -run "$run" ./app ./app/toolset ./app/workbench ./internal/workbench ./core ./core/toolset
```

#### A 整阶段验收 · 2026-12-30

- Windows amd64，Go 1.27.3，`CGO_ENABLED=0`。沿用上方离线设置并禁用 VCS 下载和在线用例。基线并发运行出现过超时，本次用 `GOFLAGS='-count=1 -p=1' go test ./...` 关闭测试缓存、按包串行执行，原超时阈值不变。根模块 41 包中 24 包通过、17 包无测试文件。`app` 用时 129.213 秒，`internal/workbench` 34.932 秒，`runner/local` 85.247 秒。
- `go build ./...`、`go vet ./...` 均通过。原生验收种子不参与根模块默认构建，另以 `go build -mod=readonly -o /dev/null ./tests/native-live/seed_windows.go` 仅编译，未执行。前端及启动脚本未改，本批未重跑 UI、打包、启动真实桌面或连接 SSH。
- `go list -mod=readonly` 核对 15 个入口的直接导入。`-deps` 检查 `./core/...`、`./core/prompt`、`./core/toolset`、`./internal/toolselection`、`./app/toolset`、`./app/...`、`./app/workbench`，未发现反向依赖。154 个新增或修改的 Go 文件执行 `gofmt -l` 无输出。93 个已有测试文件中的 411 个测试、示例及基准名称均保留。
- 四份来源共涉及 164 个不同路径。补充 `AGENTS.md`、`app/README.md`、`docs/README.md`、本计划、`core-prompt.md` 和 `03-runtime/tools.md` 的职责与示例。合计 154 个 Go 文件和 16 份规范及文档。无 EXE、模块依赖、临时测试覆盖或用户数据。无模型提示的原始差异段和完整补丁分别与基线记录中的 SHA256 一致。

## 3. B · 让 TODO 和上下文共用一次订阅

[运行快照](../../app/run_snapshot.go)与本地最新消息页共用读事务。[宿主订阅](../../internal/workbench/events.go)按任务过滤 [WatchRun](../../app/stream.go) 事件，[useRun](../../src/workspace/useRun.ts) 分别合并计量和清单版本。字段和断流处理见[运行快照与续订](app-api.md#运行快照与续订)。本批用隔离夹具注入两类更新，C、D 分别接入计量生产者和清单工具。

- [x] **B1 快照**　App 提供指定会话当前或最近一次运行的轻量快照，包含 `runID`、根 `taskID`、`cursor`、`contextUsage` 和 `todoPlan`。在同一读快照中取得状态及对应游标。只对已核验的最新会话页返回这些字段，历史翻页不替换实时状态。
- [x] **B2 授权**　复用 `WatchRun` 和现有 `watch` 流。宿主核验工作区、会话和运行归属，传递必要的 `taskID`、`turnID`、版本与公开数据。主任务用 `run.TaskID` 识别。子 Agent 详情单独授权，过滤其私有内容时仍保留持久事件的游标连续性。
- [x] **B3 续订**　首次打开用快照接续游标。发送后已提前订阅时，按工作区、会话、Run 与版本合并先到的事件和后到的快照。持久事件按 `seq` 去重，临时预览按当前请求替换。断线先续读，游标失效时重取快照。切换、删除、失权或载入失败时注销旧订阅并清除旧状态。
- [x] **B4 增量**　在 [displaySession](../../internal/workbench/state.go)、[history.ts](../../src/workspace/history.ts) 和 `useRun` 贯通快照。新增计量与清单事件原地更新后直接返回，保留原有终态、审批和正文同步。`watchState` 继续处理工作区变化，其 `revision` 与 Run 的 `seq` 分开。

**验收重点**　对同一运行比较连续订阅、刷新重载和断线补收的最终结果。模拟迟到快照、重复事件、重试、切换会话、历史翻页和终态先于正文。单独注入一批计量或 TODO 更新，额外触发的 `messages`、全局 `bootstrap`、Git 查询和模型调用均为零。

<a id="b-evidence"></a>

### B 逐项复核记录

两份来源的唯一父提交均为表中的 A。Echo `a3118545373cc75f97608b0a3f0629c4714b065b` 的 21 个路径和 Bravo `0165340b25872bb521c45fb129aef2f6c8dd68b3` 的 6 个路径互不重叠。导入后先逐文件比对，再修复集成回归并同步规范。独立启动探针 `54d7a97` 留给 F。

- **B1**　[快照测试](../../app/run_snapshot_test.go)核实内存及临时 SQLite 的最新页只用一次读事务，旧页无快照。轻量读取不扫描历史。验证提交、回滚、重启重读、重复版本和删除清理。
- **B2**　[宿主测试](../../internal/workbench/run_watch_test.go)核验工作区、会话、运行和任务归属。完整回放与分段续订一致。子任务持久记录的序号连续、数据为空，详情单独授权。损坏运行头时原正文仍可读，持旧运行 ID 和版本订阅、取消均失败，未发事件。该隔离用例连续通过三轮。
- **B3**　[增量套件](../../tests/incremental-workbench.cjs)验证先到事件、迟到快照、乱序与重复、撤回预览、切回和重载。断流从已消费的 86 续读，409 时只重取一次最新页。403、删除、失权和加载失败均清除旧状态。当前会话在列表首页外时，纯游标前进未重读正文。终态早于正文、审批和历史翻页保留原行为。
- **B4**　浏览器注入 20 条计量和 20 条清单事件，叠加 `run.changed`，游标从 40 到 80。仅有会话列表校准，额外 `messages`、`bootstrap`、Git 和模型请求均为 0。宿主另测 4 次订阅，正文、全局目录、`inspect`、模型及状态通知均为 0。App 用临时 Git 仓库和计数模型实测 `delta cursor=4 version=0 extra Git=0 model=0`。

### B 首次差异与复测

- 首轮全仓的 `TestHistoryUnreadableRunOverlayAndStrictBody/overlay_row_tolerance_with_model_strictness` 在第 1 条分页时得到 `HistoryOnly=true`，原断言要求 `false`。隔离两次均复现。原因是运行头解码失败改写了正文模式。修复后 App 保留已核验正文的原状态并留空快照，宿主将缺少快照的最新页降为只读。原分页对照、严格模型读取、正文损坏拒绝和新增隔离断言均通过。
- `TestFailedTurnsContinueInOrder/restart` 在首轮全仓和追加组合与其他门禁并行时分别用时 12.00 秒、12.01 秒并超时。首轮报 `work Running  context deadline exceeded`。原 12 秒阈值未改，隔离两轮为 10.34 秒、10.18 秒。修复后的全仓通过。其他门禁结束后原样复跑追加组合，重启用例为 10.20 秒，损坏运行头用例为 5.09 秒。负载下仍有超时风险。
- 原 `TestTimelinePageReadsBoundedJSONL` 首次最新页读 64,040 字节，范围 `[6274518,6338558)`，上一页读 64,050 字节，范围 `[6211104,6275154)`。Go 原断言通过。额外脚本误把 Echo 单轮的 64,087 当固定值，因差 47 字节报错。每轮写入的 JSONL 时间戳小数位长度可变，同样的消息数对应不同索引长度。保留原断言，另按当轮 `refs[end-101:end]` 的实际行长求和并核对首尾偏移。每页仍显示 100 条，另读一条判定上页。连续三轮最新页实测与预期分别同为 64,088、64,088、64,084 字节，上一页三轮均符合各自索引。最终组合复测两页分别为 64,088、64,087 字节，均与当轮边界及行长和一致。

### B 整批验证

- Windows amd64、Go 1.27.3、`CGO_ENABLED=0`，沿用表中离线设置。修复后 `GOFLAGS='-count=1 -p=1' go test ./...` 根模块 41 包，24 通过、17 无测试。App 143.262 秒，工作台 34.423 秒。`go build ./...`、`go vet ./...` 通过，21 个 Go 文件格式检查无输出。七组传递依赖无越层引用。
- 以下追加组合原样复跑，App 29 个顶层用例、17 个子用例，工作台 27 个顶层用例、16 个子用例，零失败、零跳过。

```bash
go test -count=1 -p=1 -v -run '^Test(RunWatch|RunSnapshot|Timeline|LatestRunForSession|WatchRun|WatchState|MessagePage|MessageImage|SessionPages|AgentDetail|AgentControl|BotStream|StartupTraceAllowlistAndStream|Serve$|HistoryUnreadableRunOverlayAndStrictBody|FailedTurnsContinueInOrder|SessionHistory|ApprovalAndDeleteRequireCurrentScope|DesktopSessionHistoryLevels|ColdBotSnapshotAndProjectBinding|MessagesFirstBotDispatchInFlight|JSONLSnapshotSurvivesDelete|ActivityReplaysFailedRunAndPublicSummary|AttachmentSendReplayAndCompact|AgentsMessagesCursorAndInterrupt|SessionUploadFirstTurnAtomicReplay)' ./app ./internal/workbench
```

- 前端按锁文件离线安装。首轮及修复后均依次通过 `npm run build`、`npm run test:ui`、`node tests/phase3-workbench.cjs`、`node tests/incremental-workbench.cjs` 和 `node tests/startup-workbench.cjs`。全套与独立脚本均实际执行启动和增量用例。万条消息首屏 100 条，锚点偏移 0 px。默认模型与目录先后到达等八种组合通过，原无模型提示断言逐字节保留。未运行真实数据库、远程连接、原生窗口或打包验收。

## 4. C · 运行时上下文统计

圆环显示**当前主 Agent 最近一次有效模型请求的输入占用**。占用率为 `usedTokens / window`。账本继续记录累计消耗和费用。子 Agent、审批、标题和压缩摘要的模型调用各自计量，只有实际回填主请求的内容才影响主圆环。

| 更新时机 | App 的处理 | Desktop 展示 |
| --- | --- | --- |
| 普通模型请求发出前 | 取 [FitContext](../../core/context_budget.go) 裁剪后的 `Tokens`、`Soft`、`Hard`，配合 `ContextLimit` 和 `ContextReserve`。记录本次使用了估算、锚点校准或可靠上界 | 立即更新圆环，标注「约」或「上限估计」 |
| 有效回执到达 | 调用 [Usage.ContextTokens()](../../core/context_usage.go)，在归一化后合计未缓存输入、缓存读和缓存写。缺失或非法时保留估算 | 同一请求的实测值替换估算值 |
| 工具返回、追加指令 | 在下次请求装配后重新取值，遵守实际预览、裁剪和回填结果 | 反映真正进入请求的内容，避免把原始文件大小计入 |
| 压缩、重试、换模 | 复用 `context.compaction.*` 及重试事件。压缩成功后重新计量，失败或跳过时结束忙碌态。换模更新窗口，丢弃过期请求的回执 | 显示压缩中、最新占用或未知，旧模型读数不能套用新窗口 |
| 运行结束、取消或失败 | 结束实时展示，按现有提交条件保留有效的会话 `ContextAnchor`。轮内压缩、交接和模型变更遵循既有失效规则 | 回到有效会话计量。无有效读数或窗口时显示「用量未知」或「上限未知」 |

- [x] **C1 计量**　在 [App runtime](../../app/runtime.go) 的派发和回执事务中按任务保存 `context.usage`，记录请求、模型、占用、窗口、预留、软阈值、硬上限、来源和压缩状态。展示估算与实测锚点分开。见[请求、回执与重试复核](#c-evidence)。
- [x] **C2 圆环**　[HostedWorkspace](../../src/workspace/HostedWorkspace.tsx) 和 [ContextRing](../../src/workspace/ContextRing.tsx) 在运行时跟随主任务，弹层显示已用、总量、剩余和实际压缩阈值，保留手动压缩条件。输出预留只影响可用输入预算。首版按请求更新，不逐 Token 落库。见[浏览器验证](#c-evidence)。

**验收样例**　模拟三次输入分别为 10,000、15,000、22,000，窗口为 128,000。第三次回执后在工具执行期间读取快照，圆环应为 17.2%，累计输入为 47,000。并发子任务再消耗 8,000，主圆环不变。再测缓存读写、缺失 Usage、阈值低于 85%、压缩成功与失败、旧回执迟到、换模、取消和重连。

<a id="c-evidence"></a>

### C 逐项复核 · 2026-12-30

来源 `18da5a6ae93af6b7a93da4477a0a228b87b929d2` 的唯一父提交为 B。先核对 22 个路径与来源树逐字节一致，再补[重试及缺失回执断言](../../app/context_usage_test.go)、[请求归属说明](app-api.md#运行快照与续订)、根规范和本计划。原有测试名称、超时、跳过条件和启动断言保留。

- **C1**　模拟模型依次返回 10,000、15,000、22,000。第三次工具执行中读取快照，主任务实测 22,000，主账本 47,000。子任务另计 8,000，运行共 55,000，主读数和版本不变。宿主实测 `messages` 与 `watch` 归一化输入一致。压缩成功后重算，失败、跳过及取消均清除忙碌标记。换模后切回原模型，旧输入 11,999 只进入账本。
- **C1 重试**　同一任务第一次调用失败后追加指令，第二次重新拟合。逐次对照 `model.started`、`model.completed`、`Context().Snapshot` 和 `UsageRecords`，两次 `turnID` 不同，分别对应自己的 `request/<turnID>`。失败输入 777 未建锚点，成功输入 901 成为新锚点。交叉替换单个标识、迟到和重复回执均未推进读数。缺少有效输入时，估算、校准值和可靠上界都未写成会话锚点。
- **C2**　离线校验 154 个依赖版本和两个本地链接。`npm run build` → `npm run test:ui` → `node tests/phase3-workbench.cjs` 通过。完整 UI 含启动、增量、上下文，另跑 `node tests/context-workbench.cjs`、`node tests/incremental-workbench.cjs`、`node tests/startup-workbench.cjs` 均通过。浏览器实测 22,000 / 128,000 为 17.2%，剩余 106,000，预留 32,000，压缩阈值 96,000。独立计量额外请求为 0，重连、终态、未知值与手动压缩通过。B 的 40 条增量加 `run.changed` 额外正文、目录、Git 和模型调用均为 0。

```bash
run='^Test(LiveContextUsage|RunWatch|RunSnapshot|DispatchBudget|ContextAnchor|ModelRetry|RunModel|AutoSummary|AutoCompaction|ManualCompaction|AppTurnCompaction|ContextOverflow|AppOverflow|AppAutomaticSummaryOverflow|ContextReserve|Ledger|TimelinePageReadsBoundedJSONL|TurnLoopParity|WatchRun|ContextCheckpoint|ContextBindingsAndSnapshot|HistoryUnreadableRunOverlayAndStrictBody|FailedTurnsContinueInOrder)'
go test -p=1 -count=1 -json -run "$run" ./core ./app ./internal/workbench
```

定向 88 个顶层用例、65 个子用例通过，无跳过。另跑 `go test -count=1 -run '^TestTurnLoopParity$' -v ./app`，四种输入在两层的请求顺序一致，每例均执行三次工具。原万条分页用例最新页与上一页分别读 64,088 和 64,087 字节，均与本轮索引边界和行长和一致。

### C 整批验证

Windows amd64，Go 1.27.3，`CGO_ENABLED=0`，Node 24.24.0，npm 11.19.0。按阶段表离线执行 `GOFLAGS='-count=1 -p=1' go test ./...`，根模块 41 包中 24 包通过、17 包无测试，App 用时 146.263 秒，工作台 34.829 秒。`go build ./...`、`go vet ./...` 和七组传递依赖检查通过。首次对工作副本执行 `gofmt -l` 列出 14 个 Go 文件。逐字节核对 24 个路径，22 个仅有 CRLF 差异，其余两个与索引完全一致。仅在隔离集成树用已核验内容恢复 LF，原索引树未变，临时索引已清理。复测工作副本及逐路径 `git show :路径 | gofmt -l` 均无输出。保留六个原有测试文件中的 28 个测试名称。仅使用临时数据和模拟模型，未启动原生窗口、访问真实数据、连接远端或打包。

## 5. D · 上方子 Agent，下方 TODO

[现有 Task](../../app/tasks.go) 有依赖、重试与验收语义。`task_update` 只更新进度，`FinishTask` 要求说明和证据。桌面默认工具集也未启用 `Tasks`。首版采用独立的轻量清单，模型可直接勾选完成，Task 原有的验收条件保持不变。

```text
任务 · 1
  子 Agent                         1
    ◉ 检查远端测试结果          运行中
  ──────────────────────────────────
  TODO                           1/3
    ✓ 确认复现步骤
    ◉ 修复并运行测试
    ○ 汇总验证结果
```

- [x] **D1 作用域**　每个普通工作区 Run 的根任务有一份可选 `TodoPlan`，含 `version` 和有序的 `{id, text, status}`。状态为 `pending`、`in_progress`、`completed`。重连和重启后读取本次运行已提交的清单。结束后保留最后一版供查看，取消或失败不自动勾完。新 Run 从空清单开始，分叉不共享可写清单，删除会话时清理相关数据。
- [x] **D2 模型工具**　在 App 提供 `todo_write` 更新整份有序清单，`todo_list` 读取当前版本。服务端从调用上下文确定目标，仅向允许工具的主 Agent 开放。只读工作区允许维护自身计划，文件和命令权限不变。简单问答无需建计划，多步骤工作按进展维护。子 Agent 回报后由主 Agent 判断是否完成。首版客户端仅展示进度。
- [x] **D3 一致性**　校验条目 ID、文本、状态、数量与长度，使用预期版本防止覆盖，重复调用按原调用 ID 去重。清单与 `todo.updated` 事件同事务提交，冲突时返回当前版本供重读。复用 App 记录存储与清理流程。清单不创建子 Agent、不占调度槽、不触发文件检查点，也不作为 Run 成功证据。
- [x] **D4 界面**　在 [Inspector](../../src/workspace/Inspector.tsx) 保留任务栏开关、拖宽和窄屏交互。上方沿用 `headActivity` 与 `isAgentTask`，下方显示清单和完成数，各区可独立折叠。仅一个区有内容时展示该区，两区都空时仍能打开并看到「暂无任务」。标题运行数只计子 Agent。继续保留工作区 Git 菜单与按需单文件差异。

**验收重点**　模拟模型实际收到工具并创建、修改、重排、完成清单。覆盖仅 TODO、仅子 Agent、两者并存、两者为空、长文本、无工具模型、子任务越权、重复写入、旧版本冲突和中断恢复。检查普通手工 Task 不被当作子 Agent 或 TODO，翻阅旧消息不会改变当前计划。

<a id="d-evidence"></a>

### D 逐项复核 · 2026-12-30

`faccd1e3a06895a34a7e621211bb8efa236bd1e7` 从 B 分出，按 30 条路径合入 C。集成补测前，27 个文件与来源逐字节一致。另三处分别核对 `app/runtime.go` 的清单冲突回填、`HostedWorkspace.tsx` 的 `todoPlan` 和 [App API](app-api.md#运行快照与续订)。API 同段冲突保留 C 的请求和重试说明，加入 D 的清单授权、版本及重放规则。

- **D1 作用域**　[模型与存储用例](../../app/todo_test.go)实际执行 7 次模型请求，创建、重排、冲突、重读、完成后关闭再打开临时 SQLite，回放版本为 1、2、3。共 1 个根任务，子 Agent、验收证据、检查点均为 0。停止、失败、成功、分叉、下轮、单删和批删已核验。`TestTodoAndContextUsage` 在第二次模型请求期间清空清单，只推进一次游标。重启后同一最新页保留清单第 2 版空数组及计量第 4 版实测 22,000 / 128,000。
- **D2 模型工具**　[授权和回放](../../app/todo_lifecycle_test.go)覆盖允许、询问、拒绝、重开与重放。只读维护清单不增加文件或命令权限。从零会话、无工具模型、Bot、子任务及冒用父任务的查询、加载、写入和回执均受限。工具版本及原有目录定义见[目录复测](../../app/tool_ownership_test.go)。
- **D2 旧会话补测**　[工作台测试](../../app/workbench/todo_test.go)首次重开时未扩权，但仅重置思考档位后，旧会话实际模型请求新增了 `todo_list` 和 `todo_write`。[修复](../../app/session_options.go)在空闲配置写事务中分别核对原会话和主任务的清单工具及版本。原工具集、收窄的主任务和新会话分别改档、换模，再验证无工具配置显式切回可用模型或参考模式。复测三轮通过。
- **D3 一致性**　注入事务错误后没有残留清单、游标推进或调用回执。同版本并发写入一项成功、一项冲突，版本和游标各推进一次，运行控制版本不变，Runner 调用为 0。原 ID 同参重放原结果，改参冲突。另测 [Task 进度和可见范围](../../app/tasks_test.go)、[依赖、证据和重试](../../app/ledger_tasks_test.go)及[权限矩阵](../../app/permission_matrix_test.go)，共 11 项通过。
- **D4 界面**　[浏览器用例](../../tests/todo-workbench.cjs)通过四种内容组合、独立折叠、任务计数、旧页隔离、512 字符、拖宽、窄屏和按需 Git 查询。清单收起时同批注入清单 v4、计量 v8、子任务 v999 及过期版本，折叠标题更新至 2/3，展开后的条目顺序正确，清空到 v5 后主圆环仍为 17.2%。原工作区 Git 菜单只查一次 `status`，查看单文件才查询 `diff` 和 `staged`。40 条增量含 `run.changed`，额外正文、目录、Git 和模型调用均为 0。

```bash
run='^Test(Todo|AppCatalogRevisions|Policy|SessionPolicy|SessionOptions|SessionSettings|HostSession|SessionApproval|Approval|Git|InspectGit|Task|Agent|JobToolsFollow|RunSnapshot|RunWatch|TimelinePageReadsBoundedJSONL|TurnLoopParity|LiveContextUsage|HistoryUnreadableRunOverlayAndStrictBody|FailedTurnsContinueInOrder)'
go test -p=1 -count=1 -json -run "$run" ./app ./app/workbench ./internal/workbench
```

定向 151 个顶层、157 个子用例通过，无跳过。顶层包括 67 项 `TestApproval`、2 项 `TestSessionApproval`、5 项 `TestGit` 和 1 项 `TestInspectGit`。万条分页本轮最新页和上一页分别读 64,088 和 64,087 字节，均与索引对应区间一致。`TestTurnLoopParity` 的四种请求顺序和工具次数保持一致。

### D 整批验证

沿用 C 的离线环境，独立执行 `GOFLAGS='-count=1 -p=1' go test ./...`，根模块 41 包中 24 包通过、17 包无测试。App 用时 182.528 秒，工作台 40.261 秒。`go build ./...`、`go vet ./...`、七组传递依赖检查通过。20 个 Go 文件逐个以 `git show :路径 | gofmt -l` 检查索引，同时比对工作副本。原有四份 Go 测试保留 21 个顶层名称及原跳过与超时条件。Phase3 原脚本仅追加清单套件入口。

首轮构建、UI、Phase3 通过。修复旧会话授权后的复跑出现 `unexpected settingsSave`，来自面板拖宽和 Home 键复位的偏好保存。原夹具在 350 毫秒延迟保存前可能已结束。现在按实际版本依次核验 356 和 240 两次宽度回执，再统计纯增量区间，未放宽超时和意外请求断言。最终按 `npm run build` → `npm run test:ui` → `node tests/phase3-workbench.cjs` 复测通过。修正夹具后连同 Phase3 前后各跑一次的独立清单套件，共三轮通过。仅用临时目录、模拟模型和回环页面，未访问实际会话库、连接远端或运行原生窗口。

## 6. E · SSH 正式接入 Desktop

[桌面入口](../../cmd/qhdesktop/main.go) 已有 `-ssh`，[项目对话框](../../src/workspace/ProjectDialogs.tsx) 已支持别名和远端目录，[工作区管理](../../app/workbench/runtime.go) 已支持连接与重连。首版交付目标是用户正常启动 Windows Desktop 后能在界面内显式启用、连接、工作、识别掉线并安全恢复。沿用预先信任的 OpenSSH 配置和已部署的 [Linux Runner](../../runner/ssh/README.md)。

下列勾选只覆盖实现、代码复核和离线验证。真实 OpenSSH 连接、桌面窗口与部署环境仍待[分层验收](#f-checks)。

### E1 · 正常启动与授权

- [x] **[E1.1 启用与被动读取](#e11)**　保留「项目 → ＋ → 连接 SSH 主机」。桌面首次使用时在界面确认启用，保存用户偏好，宿主可明确禁用。将 [宿主启动时的 `Options.SSH`](../../internal/workbench/host.go) 与当前用户授权分开，启用后立即可用。浏览器入口仍按自身启动选项授权。读取目录、搜索、恢复列表、启动和 Bot 枚举目标均不得主动拨号。
- [x] **[E1.2 目标与诊断](#e12)**　复用 `sshHosts` 和 `open`，统一前端、App 和 Runner 对别名、节点 ID 长度及 Linux 绝对路径的校验。仅在用户发起连接后检查系统 OpenSSH、非交互认证、主机密钥、固定 `qh-runner bridge`、协议、根目录和沙箱。按可确认的阶段返回脱敏诊断和处理方法，缺少服务时链接部署步骤。
- [x] **[E1.3 授权边界](#e13)**　沿用严格主机校验，主机密钥改变时阻断。界面不接收私钥、口令或任意 SSH 参数。将主机信任、目录读写和远端材料发给模型的授权分别校验。出站授权绑定工作区与模型目标，变更目标后重新核验，拒绝时阻止受限内容进入模型请求。远端权限上限为工作区读写，受宿主和角色进一步限制。缺少 `bwrap` 时拒绝依赖沙箱的命令。保留当前远端会话选项限制，禁止继承本机高权限。

### E2 · 目标、连接和回执

- [x] **[E2.1 状态与订阅](#e21)**　由 Runner 报告连接关闭与心跳失败，`app/workbench` 管理连接状态和代次，宿主通过 `workspace.updated` 通知 UI。替换仅靠 `h.online` 判断在线的路径。项目、会话、Bot、终端和审批使用同一份可用状态。区分未连接、连接中、可用、已断开、身份冲突和待核对。旧连接的迟到通知不得清掉新连接。
- [x] **[E2.2 目标与能力](#e22)**　操作前复核节点身份、规范根、仓库身份、工作区版本和 Runner 启动代次。别名仅用于选址，测试两个别名指向同一目录时不能获得第二份写权限。显示 `SSH 别名 · 远端目录`。远端路径和 `sh` 按 Linux 解释，隔离 Windows Shell、环境和本机同名目录。按能力开放文件、搜索、命令、作业、只读 Git、检查点与回退。缺失能力直接拒绝，禁止转到本机执行。
- [x] **[E2.3 持久化与原操作 ID](#e23)**　复用 [App 操作对账](../../app/effects.go)。排查 [文件恢复](../../app/file_snapshots.go)、[撤销](../../app/rollback.go) 调用 `ApplyChange` 时临时生成 ID 的路径，接入 [ApplyChangeWithID](../../runner/ssh/api.go)。补齐 [手动终端](../../internal/workbench/runner.go) 在宿主重启后核对操作所需的记录。发送前持久化稳定 `ActionID`、目标、参数摘要与操作意图，网络调用放在事务外，收到回执后再提交结果。私有进程引用留在受信后端。
- [x] **[E2.4 禁写与对账](#e24)**　断线立即停止向该目标派发新工作。重连核对身份与代次，用原 ID 调 `Reconcile`，作业最终退出另查 `WaitJob`。无法确认时显示「结果未知」，阻止冲突写入。不得重发写操作或终端按键。Runner 重启后重新握手，旧进程和输入权不能沿用。覆盖 [共享连接取消](../../runner/ssh/client.go) 时写通道繁忙的情况，防止单个取消误伤其他请求。
- [x] **[E2.5 停止与退出](#e25)**　明确断开、禁用和退出行为。用户能看到在途操作及停止结果，关闭主窗会停止当前宿主调度。按现有心跳与租约核对停止回执，不能凭超时宣称已停止。再次启动仅恢复工作区登记，手动重连后再恢复操作。

**首版边界**　Runner 自动安装升级、常驻调度、跨设备接手、独立远程终端、端口转发、文件传输和远端隔离工作树另行规划。保留已有受管终端和作业能力。实际部署、连接失败处理及可恢复范围同步到[试用指南](phase-3-usage.md#ssh)。

<a id="e-evidence"></a>

### E 逐项复核 · 2026-12-30

以 D 为父提交，依次合入 `ad623f373101bb8789d1f0867b3103307b97217f`、`dd964a1a138323231cdbf4a8bee1cc3792934b74` 的差异各一次。第一笔中的后端源到 `103ee76`，含 `4850ecd`。`9347dd3` 与 `9b6e728`、`e10ea7d` 与 `bae2618` 的回执补丁逐字节相同，各保留一份。界面只取 `34f724c`。74 个非交叉路径与预验版本相同，另四处双向比对增删行，保留会话策略中的 TODO、模型授权、工作区的计量与清单、类型定义和 Phase3 两个测试入口。第二笔只改同批连接通知及其测试。原生夹具与启动基准留给 F。

<a id="e11"></a>

**E1.1 启用与被动读取**　[启动与诊断](../../internal/workbench/ssh_models_test.go)验证桌面偏好、宿主显式禁用和浏览器开关。首次取消时 `sshHosts`、`open`、`sshEnable` 均为 0。`TestSSHExplicitOnly`、`TestRemoteCatalogReadsNeverDial`、`TestSSHInactiveNoBotDispatch` 在重启后获取引擎、恢复列表、查询目录、搜索及枚举 Bot 均无新增拨号，过期在线标记不能恢复派发权。

<a id="e12"></a>

**E1.2 目标与诊断**　`TestSSHRejectBeforeDial`、`TestRemoteSelectionBounds` 与 [SSH 界面](../../tests/ssh-workbench.cjs)覆盖 252 字符别名、256 字符节点 ID、4,096 字节路径及超限、保留目录和非法路径。`TestTransportPolicy` 核对非交互认证、严格主机校验和固定 bridge 参数。模拟启动、解析、拒绝、超时、指纹、认证、服务和协议故障，核对提示与部署入口，无原始错误细节。真实握手待测。

<a id="e13"></a>

**E1.3 授权边界**　[同代授权](../../internal/workbench/ssh_grant_test.go)核对撤销、配置更新、缺失版本和零值。浏览器初始三项版本为 `[1,0,0]`，授权修订、配置版本或连接代次变化分别返回 409，各重读一次。重读失败不能保存旧表单。`TestSSHOutboundBoundToWorkspaceEpochAndRoute`、`TestSSHBotDisclosureAndRevoke`、`TestSSHOptionalTitleRouteIsIndependent` 验证路由、工作区、Bot 和可选标题的独立授权。`TestTodoRemoteBoundToWorkspace` 验证远端最高为工作区读写。`TestTodoIdleEditPreservesGrants` 核对新旧会话及根任务原工具集。`TestCapabilitiesBeforeRPC` 核对缺少沙箱时拒绝命令。

[只读远端主会话](../../internal/workbench/ssh_routes_test.go)用模拟传输和回环模型执行 `TestSSHGrantTodoAndUsage`。同代授权、撤销、再授权的修订号为 1、2、3。旧表单被拒绝，撤销后出站 0 次。恢复授权后两次模型请求写入第 1 版三项清单，无文件写入或命令权限。第二次请求尚未返回时已能看到清单和第 3 版计量。从首个游标续读得到计量版本 2、3、4，清单事件仅一次。重连后游标仍为 11，主任务保留实测 22,000 / 128,000，旧授权不能继续发送。

<a id="e21"></a>

**E2.1 状态与订阅**　`TestMissedHeartbeatClosesLink`、`TestTransportEpoch`、[旧订阅测试](../../internal/workbench/ssh_watch_test.go)覆盖心跳丢失、链路关闭、禁用、重连和迟到事件。取得 Engine 后先 `bindSSHWatch` 再 `h.watchRun`，保留归属、子任务过滤及 `after` 校验。旧流终止不等作业回执。前端保留 `HostSession`、`resetRun` 和增量游标，按 `sshEpoch` 清除失效视图。预验发现掉线与运行通知同批到达时多读一次列表和一次正文，修复后两项均为 0，审批详情额外查询也为 0。目标仍可用时同批会话变化正常刷新。

<a id="e22"></a>

**E2.2 目标与能力**　[连接测试](../../app/workbench/connection_test.go)逐一改变节点、目录、根路径、仓库、工作区版本和服务代次，拒绝过期操作。两个别名指向同一目标时拒绝第二个写入者。`TestFixedRunnerToolsAndRecovery` 用临时目录与模拟 POSIX 根验证只读 Git、文件及回退。`TestCapabilitiesBeforeRPC` 验证缺少 Git、作业或检查点能力时拒绝调用。核对[终端路由](../../internal/workbench/runner.go)和[远端命令](../../app/remote_terminal.go)固定选用 `sh`。同名本机目录与真实 Linux 环境隔离留给 F。

<a id="e23"></a>

**E2.3 持久化与原操作 ID**　[重启用例](../../app/remote_effects_test.go)在模拟派发端核对已落库的意图和 `ActionID`。写文件、恢复、撤销、重做分别丢失回执，重启不主动查询。先给错回执再给正确回执，每项查询两次且均使用原 ID，写入各一次，应用变更次数依次为 0、1、1、2，重做含前置撤销。[恢复和回退](../../app/remote_changes.go)在事务外调用 `ApplyChangeWithID`。终端响应不含私有进程引用。

<a id="e24"></a>

**E2.4 禁写与对账**　[终端丢回执](../../internal/workbench/remote_terminal_test.go)分别覆盖启动、输入、停止。三例各启动一次、按原 ID 查询一次、等待三次，输入和停止仅在对应场景各执行一次。重复键、换代后输入及未确认的停止均不能触发补发。`TestBusyWriterCancelIsolated` 验证共享写通道忙时取消只影响单个请求。`TestSSHBotEnumerationWhileDispatching`、`TestSSHBotUnknownStillBlocksWrites` 验证在途枚举不探测远端、不改变连接状态，真实结果未知时继续阻写。

<a id="e25"></a>

**E2.5 停止与退出**　`TestSSHDisableFencesAllBeforeWaiting` 先关闭各目标写入口。`TestSSHStopRequestDoesNotConfirmExit` 与[宿主关闭测试](../../app/workbench/remote_lifecycle_test.go)区分请求、未知和已确认。按 `WaitJob` 核实退出，重启仅恢复登记。`TestLeaseStopsDisconnectedJob` 覆盖租约失效。`TestDesktopReleasesHostOnWindowExit` 在模拟窗口中验证正常关窗、挂接及消息循环失败均释放宿主。部署和现场处置见[连接与恢复](../05-workspace/remote.md#current)。

### E 离线复测

沿用 D 的 Windows amd64 离线环境。首轮 `GOFLAGS='-count=1 -p=1 -v' go test ./...` 为 23 包通过、1 包失败、18 包无测试。下文保留唯一失败和时长对照。去掉计数后独立重跑相同命令，42 包中 24 包通过、18 包无测试，`app` 123.724 秒，`internal/workbench` 36.586 秒。`restart` 10.19 秒，父用例 20.21 秒。随后 `go build ./...`、`go vet ./...` 和七组传递依赖检查均通过。Phase3 原 350 行 `assert` 断言依次保留，原无模型断言、锁文件和启动基准未改。

两轮全仓各跳过以下 13 项，含子用例。未改跳过条件。

- 需显式启用或专用夹具的 `TestModelsDevLive`、`TestDesktopInteractionLive`、`TestWorkbenchLive`、`TestSettingsLive`、`TestWorkbenchStartupProbe`、`TestLiveLoopback`。
- 文件链接权限受限的 `TestOpenRejectsSymbolicLinks`、`TestEnvironmentDirectoryLinks`、`TestReplayBaselineLinks` 和 `TestSSHHostsRejectsUnsafeConfig` 的 `folder-link`、`file-link`。
- POSIX 执行位用例 `TestMode`，以及 Windows 套接字初始化失败时按原条件跳过的 `TestSandboxGoWrite`。

```bash
run='^Test(SSH|Remote|Todo|LiveContextUsage|RunWatch|RunSnapshot|TimelinePageReadsBoundedJSONL|TurnLoopParity|SessionPolicy|HostSession|BusyWriter|MissedHeartbeat|Transport|Capabilities|Reconnect|Generation|LostReceipt|RestartUnknown|LeaseStops|GitRoot|TemporaryGit|RunnerCapabilit|HistoryUnreadableRunOverlayAndStrictBody|BootstrapAndSearchLeaveFiftyWorkspacesIdle|SessionPagesSearchScopeAndActivation|ColdBotSnapshotAndProjectBinding|WorkspaceIndexStartupCounters|WorkspaceIndexColdAndWarm|AppCatalogRevisions|AppToolSelectionAndExecution|DesktopReleasesHostOnWindowExit|DesktopEarlyLaunchAndHostFailure|JobToolsFollowWritableScope|HostStartupGates|Approval|SessionApproval|Git|InspectGit)'
go test -p=1 -count=1 -json -run "$run" ./app ./app/workbench ./internal/workbench ./runner/ssh ./cmd/qhdesktop
```

- 定向组合通过 171 个顶层及 149 个子用例。`TestSSHHostsRejectsUnsafeConfig` 的 `folder-link` 和 `file-link` 因当前环境无法创建符号链接跳过。另取授权、旧订阅、Bot、断线、终端和重连等 23 项，在 `app/workbench`、`internal/workbench`、`runner/ssh` 用 `-count=3 -p=1` 复测，三轮均通过，无跳过。
- `TestTimelinePageReadsBoundedJSONL` 本轮定向结果为 64,088 / 6,338,764 字节和 64,087 / 6,338,764 字节。最新页范围 `[6274676,6338764)`，上一页 `[6211226,6275313)`，各为 100 条正文加 1 条边界记录，与当轮索引行长和相符。
- 离线安装核对 154 个版本和两个本地链接。`npm run build` → `npm run test:ui` → `node tests/phase3-workbench.cjs` 通过。另跑 `node tests/ssh-workbench.cjs` 两次及 `incremental-workbench.cjs`、`context-workbench.cjs`、`todo-workbench.cjs`、`startup-workbench.cjs` 各一次，均通过。万条首屏 100 条，锚点偏移 0 px。40 条增量叠加 `run.changed` 后额外正文、目录、Git 和模型请求均为 0。清单清空后主圆环仍为 17.2%，子任务 8,000 不影响主任务，计量与清单均无额外读取。
- `CGO_ENABLED=0 GOOS=linux GOARCH=amd64` 与 `GOARCH=arm64` 分别执行 `go build -o <临时文件> ./cmd/qh-runner`，核验两份 ELF64 的机器类型与编译配置。未在 Linux 实机运行。

#### 重启用例首败与对照

首次全仓测试期间另有定向进程。`TestFailedTurnsContinueInOrder/restart` 在 12.00 秒报 `work Running  context deadline exceeded`。停止并行测试后，原配置只选该子项，10.21 秒通过，包耗时 10.379 秒。未改 12 秒超时、模型重试策略或原断言。

在同一隔离树用临时 `-overlay` 依次对照 D 与 E。两边仅记录模型请求及 JSONL 索引与实读行，使用相同的 `GOFLAGS='-count=1 -p=1 -v' go test -json -run '^TestFailedTurnsContinueInOrder$/^restart$' ./app`。D 的 9 个不同源文件逐个核对原对象，排除 E 新增的 4 个 App 包文件。计数文件未进入交付内容。

| 版本 | 子项 / 包耗时 | 模型请求 | JSONL 读取 | 其中覆盖当时全部已提交消息 |
| --- | --- | --- | --- | --- |
| D | 11.98 / 13.613 秒 | 15 | 7 批、18 行、10,929 字节 | 6 批 |
| E | 10.55 / 12.145 秒 | 15 | 7 批、18 行、10,929 字节 | 6 批 |

两版的请求角色、消息数和索引读取顺序相同，每批行数为 `2,2,2,2,2,4,4`。该用例未见新增请求或全量读取。模拟 429 与 503 分别触发五次间隔约一秒的重试，单轮耗时接近上限，负载下仍可能超时。单组对照不能推断整体性能变化。

## 7. F · 联合验收与交付记录

| 验证层次 | 待执行检查 | 留存依据 |
| --- | --- | --- |
| 离线 Go | `go test ./...`。补模拟模型、内存与 SQLite 重启、重复事件、连接中断、并发取消和操作对账。修改 Ent schema 时运行 `go generate ./app/internal/store/ent` 并更新[数据字典](core-schema.md) | 测试结果、计量样例、失败前后的任务版本与回执数 |
| 前端 | 依次运行 `npm run build`、`npm run test:ui` 和单独的 `node tests/phase3-workbench.cjs`。扩展[工作台用例](../../tests/phase3-workbench.cjs)、[启动用例](../../tests/startup-workbench.cjs)与[增量同步用例](../../tests/incremental-workbench.cjs) | 四种面板状态、计量与清单事件顺序、额外请求数、SSH 授权和断线提示 |
| 性能 | 改动前后用同一数据集运行 `go test -run '^$' -bench BenchmarkWorkbenchStartup -benchtime=1x ./internal/workbench`。补充已启用 SSH 但未连接的启动场景 | 首屏耗时、读取的会话页数、空闲 SSH 拨号次数。启动不新增远端探测或全量历史读取 |
| Windows 原生 | 用 [桌面构建脚本](../../scripts/build-desktop.sh) 打包，按[原生验收说明](../../tests/native-live/README.md)跑现有隔离回归，新增不带 `-ssh` 的启动、设置生效、窄屏任务栏和退出检查 | 记录构建版本、环境、界面和退出结果 |
| Windows → Linux 实机 | 独立使用获授权的测试机、临时 Git 仓库和普通目录。对照 [T08–T12](phase-3-product-integration.md#trial) 逐项标明覆盖范围。补测主机身份变化、未授权出站、缺少沙箱、回执丢失、租约到期与服务重启 | 两端文件版本、实际命令启动次数、退出码、脱敏回执与重连结果。模拟 SSH、Runner 回环测试和原生页面测试分别记录 |

**最终场景**　同时打开同名本机和 Linux 项目。在远端让主 Agent 创建三项 TODO，委派只读检查，读取文件并执行获准修改。确认圆环在 Run 结束前更新，子 Agent 用量独立。写入已发出但回执尚未送达时断开连接，切到本机继续对话，再手动重连。核实清单和圆环恢复、远端操作只执行一次或明确待核对、本机文件和 Git 索引未变。最后在远端预演撤销，分别验证版本冲突和正常恢复。

交付时逐批记录提交、命令、结果和未验证项。某批回归时单独撤回对应入口或提交，保留会话与未决操作记录。SSH 在结果未核清时保持禁写。真实 Windows 到 Linux 路径未验证前，SSH 仍标为待验收。

<a id="f-checks"></a>

### 分层验收记录

以下各项对应上表和最终场景，沿用原通过条件。每层单独附上版本、环境、命令、实测值和未覆盖范围。只完成部分检查时保留空框。

- [x] **离线 Go**　[全仓复核](#f-go)首轮通过，含构建、vet、格式、内存与 SQLite 重启、重复事件、并发取消和断线对账。13 项按原条件跳过。[同名目标联合用例](#f-journey)普通目录和 Git 各三次均通过。
- [x] **前端**　[浏览器离线复核](#f-ui)构建、组件、工作台和四个独立套件均通过，附面板四态、版本顺序、请求数及 SSH 提示。
- [x] **性能**　[启动基准](#f-startup)两版各 17 项及独立完整翻页通过。空闲 SSH 零拨号。附[同样本复测、慢项和原始输出](workbench-startup-comparison.md)。勾选范围为 Go 回环与读页核查，未另测原生窗口分位数。
- [x] **Windows 原生**　[正式原生记录](#f-native)含同版嵌入资源和 EXE 摘要、无窗口自检、隔离桌面与 Job、双窗和 Git、无 `-ssh` 启动、设置、窄屏任务栏和退出。两套共 6/6 通过。
- [ ] **Windows → Linux 实机**　按 [T08–T12 实机对照表](#f-live)分别记录临时 Git 仓库及普通目录结果，补齐上表故障场景，附两端版本、执行次数、退出码、脱敏回执与重连结果。
- [ ] **最终场景**　[离线联合回归](#f-journey)已覆盖同名目标、三项 TODO、只读子任务、主任务计量、回执丢失与重连、本机隔离及撤销冲突和恢复。仍须在真实 Windows 和 Linux 两端确认运行中圆环、远端执行、未决禁写和恢复。

<a id="f-revision"></a>

### F 的版本与来源

从 E `cdb50c0ab937ee406fc15ba9f82e955ccf4058ce` 准备，交付分支为 `desktop/runtime-cf6d191eca`，集成分支为 `desktop/integration-cf6d191eca`。三个来源各取一次，没有合并提交。

| 测试来源 | 纳入的内容 |
| --- | --- |
| `54d7a976123713fbf1d72269b8a4ee9a1d9d5717` | 三份启动测试和[原始基线记录](workbench-startup-baseline.md)。恢复夹具保留 A 的 `app/toolset` 导入 |
| `257430cf46d6afa482212ae28763b9ec55976bdc` | [Windows 原生夹具](../../tests/native-live/README.md)共九份文件 |
| `28195829ef908431cbb408ee5786b303c0b25cb2` | [同名目标联合用例](../../internal/workbench/ssh_journey_test.go)新增 572 行，启动和增量用例分别新增 32、23 行，零删除。沿用 `startupEnv(root)`、`policyHost`、`newSSHBarrier` 的签名 |

16 个来源文件逐一比对 Git 对象，工作副本仅第三组有 CRLF 行尾区别。三组差异合计 1696 增、74 删。其余修改限开发规范和本轮架构、试用及验收文档。E → F 生产代码、资源源码、依赖、表结构和原构建脚本均无变化。`c8e8219` 的无模型断言整段正文和上下文保持相同，新增行只使该段目标起点从 337 移至 341。

在本地交付分支按下列唯一主题定位正式 F。无输出表示尚未交付。交付后应只有一行，第一列是 F 的完整 SHA，第二列应为 E 的完整 SHA。

```bash
git log --first-parent --format='%H %P' --grep='^桌面运行时 F 联合离线验收与启动性能对照$' cdb50c0ab937ee406fc15ba9f82e955ccf4058ce..desktop/runtime-cf6d191eca
```

<a id="f-go"></a>

### F 离线 Go · 2026-12-30

Windows amd64、Go 1.27.3，`GOPROXY=off GOSUMDB=off GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=0`，未启用真实模型、SSH 或界面实测开关。在集成树先执行下列[联合回归](#f-journey)，再运行整批命令。

```bash
QUAIL_LIVE_MAGPIE=0 GOFLAGS='-count=1 -p=1 -v' go test ./...
go build ./...
go vet ./...
powershell.exe -NoProfile -NonInteractive -File ./tests/native-settings.ps1 -SelfCheck
```

根模块首轮退出码 0。42 包中 24 包通过，18 包无测试。通过 1184 个顶层用例和 1060 个子用例，含 `TestFailedTurnsContinueInOrder`（20.21 秒）、`TestCheckpointJob` 和 `TestTurnLoopParity`。App 141.502 秒，工作台 58.818 秒。构建、vet 和独立原生模块的无窗口测试及 vet 均返回 0。未运行 `-race`。未改 Ent schema，无需生成。

| 检查 | 结果 |
| --- | --- |
| 内存与 SQLite 重启 | [内存重开](../../app/restart_test.go)对执行中工具保留未知结果，未再次派发。[SQLite 重开](../../app/run_snapshot_test.go)核对清单 v2、主计量 22,000、运行头和游标，事务回滚及迟到写入均不推进游标，新任务不继承旧值 |
| 重放与并发取消 | `TestTodoAccessAndReplay` 同键同参返回原回执，异参冲突，清空后重放不覆盖 v2。`TestRunWatchReplayProjectionAndCalibration`、`TestLiveContextUsageCancelSummary` 和 `TestBusyWriterCancelIsolated` 均通过，取消单个在途请求保留结果未知且不关闭共享链路 |
| 回执与作业 | `TestRemoteChangeReceiptRestart` 四个分支各写一次，原 ID 各查询两次。`TestRemoteTerminalLostReceipt` 单独模拟启动、输入、停止丢回执，各启动一次、查询一次、等待三次，三组输入次数分别为 0、1、0，停止次数为 0、0、1。这些计数独立于下方未运行命令的联合测试 |
| 本轮实读 | `TestTimelinePageReadsBoundedJSONL` 的文件共 6,338,865 字节。最新页 `[6274777,6338865)` 实读 64,088 字节，前一页 `[6211327,6275414)` 实读 64,087 字节，两次均与本轮索引行长之和相等。独立完整历史用例 1147.112 ms，100 请求、100 页、99 游标、10,000 行。该全仓读数不并入性能对照 |
| 格式与范围 | 对本批 12 个 Go 文件执行 `git show :路径` 后将内容送入 `gofmt -l`，输出为空。工作副本直接检查仅列出 `ssh_journey_test.go`，核实只差 CRLF。两份扩展的浏览器脚本通过 `node --check`。`git diff --check`、`git diff --cached --check` 通过。已核对开发规范、架构现状和试用入口。F 的 22 个文件中有 8 份 Markdown，407 处本地引用（含 149 处锚点）均可解析 |

13 项按原条件跳过，包含子用例。专用开关或夹具未启用的有 `TestModelsDevLive`、`TestDesktopInteractionLive`、`TestWorkbenchLive`、`TestSettingsLive`、`TestLiveLoopback`，`TestWorkbenchStartupProbe` 仅基准子进程执行。符号链接受限的有 `TestOpenRejectsSymbolicLinks`、`TestEnvironmentDirectoryLinks`、`TestReplayBaselineLinks` 和 `TestSSHHostsRejectsUnsafeConfig` 的 `folder-link`、`file-link`。另有 POSIX 执行位的 `TestMode` 及 Windows 套接字初始化失败的 `TestSandboxGoWrite`（写文件 10093，`WSAStartup` 10107）。

<a id="f-journey"></a>

### 同名目标联合回归 · 离线

集成树执行 `go test -p=1 -count=3 -timeout 150s -v -run '^TestSSHWorkbenchJourney$' ./internal/workbench`。普通目录和 Git 仓库各三次，共 6/6 通过，无跳过。测试使用实际宿主 HTTP 处理、临时 SQLite、回环模型和 `local.Runner`，模拟 SSH 传输及回执丢失。下表为两种目录每次各自的结果。

| 步骤 | 核验结果 |
| --- | --- |
| 同名目标与运行中计量 | 主、只读子、本机模型分别调用 4、2、1 次。主子各读一次。主任务处于 `Running` 时清单 v1 共三项，计量 v8 为 14,000 / 128,000。只读子任务成功，计量 v4 为 5,200。主任务四笔输入为 11,000、12,000、13,000、14,000，子任务两笔为 5,100、5,200 |
| 写入后丢回执 | 写一次，回执返回前断链。重连前没有查询或补发，本机对话 `Succeeded`，文件保持 `local-seed`。显式打开与手动重连合计两次，连接代次 1 → 2。待核对期间发送返回 409，撤销返回 `ErrOutcomeUnknown` |
| 原 ID 对账 | 重连和手动核对各按同一 `ActionID` 查询一次。唯一写回执 `Unknown` → `Succeeded`，与实际文件版本一致。**远端 Run 保留 `Unknown`**，运行头版本 1 → 2，原运行、主子任务标识、清单和计量恢复。没有启动远端命令或终端，无远端进程退出码 |
| 冲突与撤销 | 外部改为 `concurrent-edit` 后旧预演返回 409，冲突撤销为 `Cancelled`，保留外部编辑。外部作者撤去该编辑后，正常撤销 `Applied`，仅应用一次，`remote-edit` 恢复为 `remote-seed`，快照与初始值相同。本机内容未变，Git 组两端索引字节一致，普通目录无索引 |

| 文件或快照 | SHA256 或快照 ID |
| --- | --- |
| `concurrent-edit` | `47feddfa00cdf67293c533c2b3814f0d7d94d4142c27fa019bbe8f569b8c4edb` |
| `remote-edit` | `075152f92b74d3f6dc720d3ce066302be3a3b88172c49916feb9c05e4bd2450d` |
| `remote-seed` | `1633bd65b07cc60c9bcbc0a2600f6a0d5255fd3a2d73c2ad5052388c11d6810e` |
| 冲突快照 | `16b973ec57e3ee00397abd31f7847e860f62513209bfffe8ec884e8243183f24` |
| 撤销前快照 | `d2275be72ffbe536f6951983dbd5a149dc7bdc68aeb89d724d7f3adf1441f9e6` |
| 恢复后快照 | `3858dd98bcb33287c663ba512930b90d97b15ab78af50b917202b9b1e33e409e` |

<a id="f-ui"></a>

### F 浏览器离线回归

Node 24.24.0、npm 11.19.0、Chrome 159，使用临时浏览器上下文和本机模拟响应。设置 `QH_UI_TRANSIENT=1`，按下列顺序执行，各命令首轮退出码均为 0。离线安装 156 个包，`package-lock.json` 的 Git 对象仍为 `95069747ee4cc53802832511b6c11c91b058dc7f`。

```bash
npm ci --offline --ignore-scripts --no-fund --no-audit
npm run build
npm run test:ui
node tests/phase3-workbench.cjs
node tests/startup-workbench.cjs
node tests/incremental-workbench.cjs
node tests/context-workbench.cjs
node tests/ssh-workbench.cjs
```

`test:ui` 覆盖 42 个示例的类型及 1320、380 两档宽度、组件交互、外观与草稿，依次运行 startup、incremental、context。Phase3 覆盖工作台、TODO 与 SSH。末尾四条命令分别独立复核相应结果。

| 套件 | 实测结果 |
| --- | --- |
| [startup](../../tests/startup-workbench.cjs) | 目录与配置先后到达、模型有无、手动与自动新建共八种组合通过。新增已启用未连接 SSH 的空选择与恢复旧会话两种情况，各仅有 `bootstrap`、`settingsGet`、`botSnapshot` 三个首页请求，另有 `watchState` 订阅。连接、列表和历史均为零，恢复旧会话时禁止发送 |
| [incremental](../../tests/incremental-workbench.cjs) | 万条消息首屏 100 条，翻页锚点偏移 0 px。40 条增量含 `run.changed`，额外正文、全局目录、Git、模型请求均为零。新增跨 Run 同序号、迟到和子任务尾帧混入时，保留主清单 v12 和计量 v5。断流后只多一次 `watch`，从 `after=10` 续订 |
| [context](../../tests/context-workbench.cjs) | 10,000 → 15,000 → 22,000 / 128,000，显示 17.2%，剩余 106,000，阈值 96,000。子任务 8,000 不影响主任务，额外请求零。压缩、换模、重连与终态通过 |
| [Phase3](../../tests/phase3-workbench.cjs) 与 [TODO](../../tests/todo-workbench.cjs) | 空面板、仅子任务、仅清单、两者并存四态及独立折叠通过。收起时同批清单 v4、计量 v8，忽略子任务及旧版本。清空到 v5 后主圆环保持 17.1875%，额外读取零。512 字符、拖宽和窄屏通过 |
| [SSH](../../tests/ssh-workbench.cjs) | 两次运行分别覆盖启用、目录选择、模型授权、失权、重连与待核对禁写，检查「已断开」「身份冲突」「结果未知」「停止未确认」和草稿保留。每次全套模拟请求中 `sshEnable` 4、`sshAccess` 12、`sshAuthorize` 9、`reconnect` 3、`disconnect` 2、`sshOperations` 6、`sshReconcile` 3。该计数包含用户显式操作，不代表实际网络连接 |

集成树构建的 `app.js`、`app.css` 摘要均与[原生回执](#f-native)一致。`dist/index.html` 为 LF，594 字节，SHA256 为 `c1b0d2912d4a8214820f9666b2791b9f06b0a1b4a3d65554927c725c5dd92492`。在内存中将 14 个行尾改为 CRLF 后得到原生回执的 HTML 摘要。两次构建分别记录原始字节。

<a id="f-startup"></a>

### F 启动对照

按[固定样本](#sampling)执行原命令，基线和候选各通过 17 项，再倒序各复测五次。冷启动与同进程复读各三次请求、零会话页、零消息页。两种 SSH 状态全程零拨号，已启用组有两次 Bot 枚举、一次恢复扫描，主动搜索才读取一页。每组万条消息首页一次请求一页，独立翻完 100 页，99 个游标，10,000 条逐条匹配。无全量回退。

单次万会话冷启动 3868 → 9262 ms、万条消息首页 230.6 → 3193 ms、Git 冷启动 79.35 → 444.5 ms。五次中位数分别为 888.7 → 707.6、240.1 → 192.6、80.00 → 76.67 ms。50 个空闲工作区冷启动中位数多 11.3 ms，5,000 会话展开和第二页中位数多 8.791 和 6.692 ms。保留[初测失败](workbench-startup-baseline.md)、[读页核查、慢项和四组原始输出](workbench-startup-comparison.md)。Windows 私有桌面仅使用下列实测功能记录。

<a id="f-native"></a>

### Windows 原生回归 · 2026-12-30

依据 Bravo #6 的 Windows 私有桌面实测回执。环境为 Windows 10 Pro 19045.6466、Go 1.27.3 amd64、WebView2 `159.0.4402.78`。生产文件与 E 逐字节一致。构建信息为 `vcs.revision=cdb50c0ab937ee406fc15ba9f82e955ccf4058ce`、`vcs.modified=true`，差异仅为 `tests/native-live/` 的九个文件，均与 `257430c` 一致。

- **无窗口自检**　`./tests/native-settings.ps1 -SelfCheck` 通过。自检不计入下列六次原生启动。
- **打包**　`bash scripts/build-desktop.sh` 成功，EXE 为 48,475,136 字节。三份资源均已逐字节核对嵌入内容和同版构建输出。临时构建及缓存已清理。
- **私有桌面与 Job**　按[原生验收说明](../../tests/native-live/README.md)运行标准双窗及 `QH_NATIVE_GIT=1` 两套，各启动三次，6/6 通过，无失败、无跳过。每次均不带 `-ssh`。首次取消后确认启用，启用和禁用后各清空临时 WebView2 配置再重启，核对宿主偏好、空连接表单和取消行为。实测窄屏宽度 1040 逻辑像素，任务栏收放、草稿保留、设置和双窗退出通过。每次退出码均为 0，退出后窗口、监听和 Job 成员数均为 0。
- **Git**　观察 12 秒，Job 内新进程 18 个，可见控制台 0 个。进程数包含 Job 内其他后台进程，窗口轮询可能漏掉极短闪窗。以上为 Windows 功能回归，未连接 Linux，未用这六次启动推算 UIA 或 DOM 性能分位数。

| 文件 | SHA256 |
| --- | --- |
| `QuailHarness.exe` | `8626ddaa82734c790ea5c0be35005d854ad3b03bdd00874ca4fbb911a71e8d04` |
| `index.html` | `6bdf3fecff3e2972d818a05fcd1a05d57f2f19ae1c59850c969be7e8f41c7818` |
| `app.js` | `d29cb130425039adaa1039df01052a49a004a53fa5aedcbf5fa3a79f09754445` |
| `app.css` | `21801dcb755d6162266b081cdcbdabc1fc0c75b05b1614d025f6ea064a7c5345` |

<a id="f-live"></a>

### Windows → Linux 实机对照 · 待验收

未获测试机授权，未发起实际连接。按[试用要求 T08–T12](phase-3-product-integration.md#trial)逐项列出两种目录的缺口。真实模型未实测。Windows 私有桌面、模拟传输、Runner 回环及 Linux ELF 交叉构建分别记录，均不能填入实机结果。

| 项目 | 临时 Git 仓库 | 普通目录 | 已有离线证据 | 实机仍需核对 |
| --- | --- | --- | --- | --- |
| T08 同名项目 | 未测 | 未测 | [目标与能力](#e22)及[同名目录离线联合回归](#f-journey)核对读写隔离 | Windows 和 Linux 分别查看同名文件并执行获准命令，再撤销远端修改。比对两端文件版本、节点日志、命令启动次数和退出码，核对本机工作树和 Git 索引未变 |
| T09 身份、协议、沙箱与出站 | 未测 | 未测 | [模拟诊断](#e12)、[权限与回环请求数](#e13) | 分别改变指纹、令认证失败、换用不兼容 Runner、在未安装 `bwrap` 的受控环境中尝试命令。记录各自拒绝阶段，核对无自动信任、无裸 Shell 或本机降级、未授权受限材料出站为零 |
| T10 断线、租约与重启 | 未测 | 未测 | [原 ID 对账](#e23)、[停止与退出](#e25)及 [Runner 回环](../../runner/ssh/ssh_test.go) | 分别在执行前、启动后、回执返回前断线，覆盖宿主重启、租约到期和服务重启。核对启动次数、停止优先级、原 ID 回执和 `WaitJob` 退出证据。证据不足保留 `Unknown`，旧进程未确认前禁止第二写权 |
| T11 终端与双端输入 | 未测 | 未测 | [模拟终端丢回执](#e24)覆盖启动、输入和停止 | 运行中切换项目、关闭终端、重连并尝试双端输入。核对原绑定、唯一输入者、离线回车不补发及输出缺口。指定客户端端口转发和多客户端独立游标[当前未实现](phase-3-usage.md#ssh)，完整 T11 仍有功能缺口 |
| T12 撤销冲突 | 未测 | 未测 | [重启回执](#e23)、[过期预演、冲突和正常撤销](#f-journey)及 [Runner 回环](../../runner/ssh/ssh_test.go) | 预演后让另一会话改同一路径，分别取消和自动处理。核对仅针对原目标、取消零写、版本过期即停、未授权材料出站时模型请求为零、重连不重复应用，再核对正常恢复 |

实测时两类目录分别附 Windows 桌面及 Linux Runner 版本、操作前后文件版本、实际启动次数、退出码、脱敏回执与重连结果。普通目录无 Git 索引，仍要核对本机文件隔离。上述分项及[同名项目最终场景](#f-checks)均保留实机待验状态。

## 8. 基线与对照样本

<a id="baseline"></a>

### 基线实测 · 2026-12-30

| 版本 | 本轮起点与范围 |
| --- | --- |
| `80af0cd3b45f1a59152ed1ca1b62aceaca62472c` | 原 `master`，初始暂存为空 |
| `c30a5fa6a50c11a4cb9255904a69f187eb3524db` | 移除右侧变更栏、对应测试与文档、原始计划。首次离线验证和启动基准在此执行 |
| `c8e82197c8bcd36cd93d6f42f97b3875670c0987` | 只补入 `tests/startup-workbench.cjs` 原有的无模型断言。两次提交合计原 28 个修改及新增计划，已逐文件核实。后续阶段从此版集成 |

环境为 Windows 10 x64 19045、i5-10400、Go 1.27.3（`CGO_ENABLED=0`）、Node 24.24.0、npm 11.19.0、Chrome 159、WebView2 159。集成树按锁文件安装 `highlight.js` 11.11.1。以下仅列初测记录，后续复测见[各批验收表](#acceptance)。

| 版本 | 实际命令 | 结果与限制 |
| --- | --- | --- |
| `c30a5fa` | `go test ./...` | 退出码 1。21 包通过，16 包无测试。`app/failed_turns_test.go:374` 的重启分支等待第二次 `work` 超时，`runner/local/checkpoints_test.go:176` 等待 `shell-note` 超时。超时根因未定 |
| `c30a5fa` | `go test -count=1 -v -run '^TestFailedTurnsContinueInOrder$' ./app` 和 `go test -count=1 -v -run '^TestCheckpointJob$' ./runner/local` | 串行复测分别通过，包耗时 20.412 s 和 0.373 s。未重跑全仓 |
| `c30a5fa` | `npm ci --offline --ignore-scripts --no-fund --no-audit`、`npm run build` | 154 个适用包的离线缓存和锁定版本核验通过，构建通过 |
| `c30a5fa` | `npm run test:ui` | 退出码 1。无对话模型的夹具等待“选择默认模型”超时。使用同版构建和原测试片段，等待目录加载完成后严格核验“暂无会话”和“添加模型”，八种组合通过 |
| `c30a5fa` | `node tests/phase3-workbench.cjs`、`node tests/incremental-workbench.cjs` | 分别通过。浏览器模拟的万条消息首屏为 100 条，锚点偏移 0 px |
| `c8e8219` | `npm run test:ui` | 同版构建下完整通过，含启动和增量套件。仅测试脚本变化，未重建产品 |
| `c30a5fa` | `./tests/native-settings.ps1 -SelfCheck` | 独立模块的 `go test -count=1 ./...` 和 `go vet ./...` 通过。未打包、未启动窗口、未执行实机 SSH |
| `c30a5fa` | `go test -run '^$' -bench BenchmarkWorkbenchStartup -benchtime=1x ./internal/workbench` | 退出码 1。16 个场景中 15 个产生计时，`messages/10000` 失败，见下文 |

基线未执行 `go build ./...`、整批 `gofmt -l` 或真实桌面计时。原始输出、范围清单及 8 个原 EXE 摘要在本机 Git 公共目录下的 `desktop-runtime-cf6d191eca-baseline.md`，SHA256 为 `1995253a474e265bed8e04da3e38b1ab839bc25e89d3dc27986128ae25fc1428`。该记录未入库。

<a id="sampling"></a>

### A 的行为对照设计

实际覆盖范围和结果见 [A 逐项复核记录](#a-evidence)。

固定同一份脱敏配置快照、角色、历史、模拟模型回复和工具回执，在独立临时目录中分别走无窗口、无 HTTP 的 App 路径和工作台入口。按来源、输入版本和操作逐项比对。基线尚无直接等价入口的场景先记录宿主可观察结果，待接口接入后再补 App 对照。

| 样本 | 改变的条件 | 核对的事实 |
| --- | --- | --- |
| 会话策略 | 手动创建、Bot 派发、空闲修改、运行中换模。覆盖只读、受限子角色、无工具模型、缺少审批模型及模拟远端目标 | 有效路由、推理等级、主子角色、工具集合和权限上限。记录拒绝或降权原因，验证未授权调用次数为零 |
| 配置与标题 | 空配置、同 ID 换路由、并发保存、手动改名后旧生成结果到达、无模型回退 | 生效的快照版本、实际请求目标、标题与生成次数。手动标题保持不变，旧请求不重复派发 |
| 工具归属 | 按 `task_*`、`agent_*`、`memory_*`、`artifact_*` 分组，对照允许、禁用和非法参数 | 模型收到的定义、可发现范围、校验与拒绝位置、实际执行和副作用次数。保留独立 Core 和 Git 行为检查 |
| 执行循环 | 对 Core 单轮和 App 托管路径重放相同的压缩、溢出、工具结果序列 | 比较模型输入、工具回填次序与重试决策。预算、审批、停止与重启恢复另在 App 校验 |

### 启动对照设计与原探针初测

初测使用[启动基准](../../internal/workbench/startup_benchmark_test.go)与[恢复夹具](../../internal/workbench/startup_recovery_test.go)。`messages/10000` 仅请求一次历史，旧探针按全部 10,000 条断言。[宿主](../../internal/workbench/state.go)和 [App 时间线](../../app/timeline_page.go)默认每页 100 条，上限 200 条，均与原 `master` 一致。失败样本没有有效的 `detail` 耗时。

```text
--- FAIL: BenchmarkWorkbenchStartup/messages/10000
    startup_benchmark_test.go:173: startup probe: exit status 1
        --- FAIL: TestWorkbenchStartupProbe (1.71s)
            startup_benchmark_test.go:366: unexpected history: 100 messages
```

**原探针单次实测（ms）**　每个场景只有一个样本，P50 与 P95 相同。`cold` 从新进程启动前计到首页 API 完成，含 `serve` 的监听就绪时间。`api` 是首次并发读取 `bootstrap`、`settingsGet` 和 `botSnapshot`，`hot` 在同进程复读。`list` 只计首批会话请求，原探针每页 50 条，至多读两页。`broken` 计的是预期失败的请求。`recovered` 从进程启动前算到确认恢复，含观察延迟。未清系统文件缓存。表中空缺表示此场景没有该项读数。

| 场景 | cold | serve | api | hot | list | recovered |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `idle/0` | 1928 | 7.705 | 1877 | 16.97 | — | — |
| `idle/1` | 94.44 | 13.00 | 27.00 | 14.00 | — | — |
| `idle/10` | 120.5 | 45.00 | 32.00 | 21.48 | — | — |
| `idle/50` | 222.2 | 148.2 | 36.05 | 32.76 | — | — |
| `idle/100` | 379.2 | 296.0 | 46.78 | 36.84 | — | — |
| `sessions/0` | 63.84 | 10.89 | 19.95 | 9.938 | 4.127 | — |
| `sessions/20` | 73.29 | 17.41 | 20.99 | 12.00 | 8.003 | — |
| `sessions/500` | 180.2 | 117.8 | 27.83 | 14.40 | 7.536 | — |
| `sessions/5000` | 2280 | 2014 | 233.0 | 10.40 | 14.71 | — |
| `sessions/10000` | 11356 | 6306 | 5016 | 10.31 | 13.41 | — |
| `git` | 534.3 | 31.30 | 383.1 | 15.54 | — | — |
| `broken` | 748.6 | 12.14 | 697.1 | 11.69 | 1.098 | — |
| `offlineSSH` | 541.2 | 7.451 | 495.1 | 32.84 | — | — |
| `recover/approvals` | 599.1 | 10.47 | 552.3 | 10.36 | — | 623.7 |
| `recover/jobs` | 71.73 | 13.89 | 23.37 | 10.70 | — | 117.5 |

F 使用同一份测试夹具在 `c8e8219` 和最终候选版各跑一次指定命令。记录两个源码版本、夹具摘要、环境、原始输出及失败项。基线仅装载测试改动，生产代码和分页大小保持原样。初测失败单列，与新夹具的两组结果分开报告。

- **首页与列表**　使用临时数据目录、演示模型和回环请求。空闲工作区取 0、1、10、50、100，单工作区会话数取 0、20、500、5,000、10,000。保留 Git、两个工作区中一库损坏、模拟 SSH 登记、审批和作业恢复。恢复会改变输入，每次重新造数。按启动、展开列表、主动翻页分别统计请求与实际读页数。
- **消息**　固定 `s00000` 的 `line 0` 至 `line 9999`。先独立计时默认首页，核对授权、工作区、会话、`loadFailed` 未置位及 `line 9900` 至 `line 9999` 共 100 条。再把每页的 `previous` 作为下次的 `before`，按默认页长向前读取，直到没有前页。将旧页按时间顺序拼回，核验含首页共 100 页、10,000 条逐条匹配，无重无漏、游标持续推进。记录首页和完整分页各自的耗时与请求数。主动翻页不能计入启动读取。
- **空闲 SSH**　保留原 `offlineSSH` 对照。它只登记模拟节点，测量进程未启用 SSH。另设已启用但未连接的同目录样本，用可计数且拒绝外连的替身核对启动、目录恢复、搜索与 Bot 枚举时拨号次数为零。禁止实际连接。
- **Windows 窗口**　按[原生计时说明](../../tests/native-live/README.md)分别使用各自同版资源、隔离桌面、Job 和临时数据及 WebView2 目录。1 与 50 个工作区都含两段各五轮历史，后者多 49 个空闲工作区。单独记录 `visible`、`home`、首次打开和切回历史的 UIA 与 DOM 读数。窗口计时与 Go 回环计时分列。
