# Alma 与 QuailHarness 架构对比

[文档目录](../README.md) · [QuailHarness 架构草案](../02-architecture/architecture.md) · [三方提示词研究](prompt-assembly.md) · [Alma 组装样例](prompt-atlas.html#alma) · [Skill 与 MCP](skills-mcp-research.md)

QuailHarness 采用独立的 Go Core 和 Runner。桌面端使用 Go、Wails、React 和 TypeScript。建议保留现有 React 界面，优先将会话执行和持久化交给 Go Core。

本文分析 Alma 如何隔离主界面与预览内容、如何让客户端接手运行中的任务，以及如何用同一组样例验证不同实现的行为是否一致。

Go 和 Wails 的技术选型已写入[架构草案](../02-architecture/architecture.md)。本文仅提供技术建议，未引入产品依赖，也未实现业务代码。

<a id="1-先确认桌面端到底用了什么"></a>

## 1. 桌面端的技术选型与证据

**Alma 的主窗口采用 Go 编写的 MyGo UI，在 GPU 上绘制。网页、交互式生成内容和部分文件预览才用嵌入式 WebView。** 这回答了两个容易混淆的问题。安装包里有 Node 不代表主窗口运行 Electron，框架支持 WebView 也不代表整个界面是网页。

| 查证位置 | 可以确认的行为 |
|---|---|
| [窗口创建](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/main.go#L68) | 主窗口内容指定为 `ui.View(a.View)`，创建原生窗口，托盘重建沿用同一视图。应用启动路径还能选择只连接远端 |
| [MyGo 的两种渲染方式](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/third_party/mygo/README.md#L20) | Go UI 自绘，也能嵌入系统网页视图。Windows 使用 WebView2，macOS 使用 WKWebView，Linux 使用 WebKitGTK |
| [工作区预览](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/internal/app/ap_web.go#L55) · [生成式组件](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/internal/app/bp_genui_widget.go#L301) | 局部创建 WebView。工作区预览显式设为不受信任页面，页面就绪及布局由应用维护。不能由此推断所有预览能力都已隔离 |
| [桌面模块](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/go.mod#L46) · [打包说明](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/PACKAGING.md) | 使用仓库里修改过的 MyGo。客户端还要处理后端运行时、平台依赖、签名和安装升级。不能用空框架的体积估算完整产品 |
| [前端原型](../../package.json) · [设置导航](../../src/lib/windows.ts) · [窗口按钮](../../src/main.tsx#L13) | 当前 QuailHarness 是 React、TypeScript、Vite、Tailwind 和 Motion。设置主要通过页面切换模拟，最小化和关闭改变组件状态。仓库暂未接上 Wails 窗口管理 |

**核验口径**　下载的是 [yetone/alma 固定源码](https://github.com/yetone/alma/tree/9f58a0c971228a13c593413b80272e7165abcdcb)，[项目版本](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/package.json#L4) 为 `0.4.3031`，本机安装的 Alma 服务端为 `0.4.2999`。下文基于固定提交。下载归档后按 Git 文件对象校验并读取源码，另在本机用公开测试输入复算基础提示词。没有编译 Alma 整套桌面程序或在三种操作系统上实测。QuailHarness 一侧明确区分原型、文档规划和本报告建议。

## 2. 一条请求穿过哪些进程

```mermaid
flowchart LR
  subgraph desktop[Alma 桌面]
    ui[Go 与 MyGo 主界面]
    preview[局部系统 WebView]
    host[后端启动与健康检查]
    ui --> preview
    ui --> host
  end
  host -->|连接或启动| go[Go 服务入口]
  ui -->|HTTP 查询与命令| go
  go -->|WebSocket 推送| ui
  go -->|已迁移路径| native[Go 处理器]
  go -->|未迁移的路由| node[Node 与 TypeScript 后端]
  node <-->|按段委托和回退| native
  native --> db[(本机 SQLite)]
  node --> db
  ui -. 仅客户端模式 .-> remote[远端服务]
```

图中画出带 Go 服务入口的本地路径。连接已有后台服务、仅客户端启动以及 Node 兼容回退是其他路径，不要求每次启动都创建图中全部进程。

1. **启动。** [主程序](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/main.go#L86) 先确定窗口与目标。远端模式可跳过本地服务。[启动管理器](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/internal/sidecar/sidecar.go#L99) 尝试复用已有服务、处理端口冲突并等待就绪。客户端启动的服务有监督逻辑。另有[后台服务与版本校验](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/internal/sidecar/sidecar_version.go#L27)，应对程序更新后新旧二进制混用。
2. **读写与订阅。** [客户端 API](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/internal/api/client.go#L153) 提供会话列表、详情与按窗口取消息。[审批和提问订阅](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/internal/api/messages.go#L149) 在重连时提供重拉待办的回调。值得学的是恢复当前状态的能力。单靠 WebSocket 重连无法证明离线期间的事件已经收齐。
3. **服务迁移。** [项目说明](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/README.md) 和 [Go 代理](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/server-go/internal/proxy/proxy.go#L1) 表明 Go 服务接入已迁移请求，未迁移能力仍可交给 Node，支持流式响应与 WebSocket。[请求组装对照](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/server-go/internal/turnprep/compose.go#L3) 还逐字段比较两种实现。迁移期间，既有客户端可以继续使用原协议。
4. **持久化。** [Node 侧](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/database-sqlite.ts#L417) 使用 better-sqlite3 与 Drizzle。[Go 存储层](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/server-go/internal/store/store.go#L1) 描述了接入同一数据库的路径，使用 WAL、等待与写事务协调。两套栈并存带来迁移、事务和版本偏差成本。新系统宜让一个 Core 独占业务库的迁移和写入职责。
5. **准备模型请求。** [准备入口](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/server.ts#L29505) 接收基础系统段、动态上下文和文件记忆，继续处理工具、技能、渠道及项目资料。[临近请求处](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/server.ts#L30628) 将本轮输入分成记忆、动态、文件记忆和单次上下文。外部 Agent 与内置 Agent 的能力边界不同。

## 3. 哪些技术适合我们

| 决策 | Alma 的取舍 | QuailHarness 当前依据 | 建议及成本 |
|---|---|---|---|
| 桌面 UI | MyGo 自绘主界面，按需嵌入网页 | [架构草案](../02-architecture/architecture.md#2-产品边界与部署)采用 Go + Wails，实际原型为 React | 保留 React，使用 Wails 验证系统集成。现有聊天、设置和动画可以继续用。代价是必须处理系统 WebView 引擎差异 |
| 运行核心 | Go 与 Node 共同承载迁移中的后端 | 草案为 Go、SQLite | 由独立 Go Core 管理运行状态。先做模块化单体，按权限和恢复边界拆模块。不为跨语言过渡引入双套同职责运行时 |
| 客户端与服务 | 可附着、可启动、可选择远端 | 桌面和 CLI 共用协议，设计上 Core 独立常驻 | 借鉴启动探测和版本协商。桌面壳管理窗口及连接，任务归 Core。退出窗口、停止 Core、取消任务各有入口 |
| 存储与恢复 | 共享 SQLite，成熟路径有补拉、回退 | [运行时设计](../03-runtime/runtime.md#3-事件与事务)已规定意图、回执、幂等与未确认结果 | 保留现有事务语义，补可执行的崩溃与双客户端测试。验收前不能把协议设计当作可靠性实绩 |
| 工具与扩展 | 内置工具、工具检索、技能、MCP 和外部智能体并存 | [工具运行时](../03-runtime/tool-runtime.md)及[完整工具清单](../03-runtime/tools.md)已规划执行边界 | 让一次能力快照同时驱动目录和请求。执行时复核权限版本。预留适配接口，插件管理仍放第二期 |
| 客户端兼容 | 同时支持旧服务、远端及多平台桌面 | 原型暂无真实 Core 或协议握手 | 第一条真链路就带协议版本、能力和快照游标。新客户端遇旧服务时按缺失能力关闭局部操作 |
| 非交互运行 | 按使用场景删减桌面专属背景 | CLI、Bot、子 Agent 共享同一 Core | 输入类型和资料权限分开。切换客户端不改变当前会话能读取的历史或工具 |

<a id="desktop-choice"></a>

### Wails 和 MyGo 怎么选

[MyGo](https://github.com/egoist/mygo) 是 Go 桌面应用框架。它提供两种画界面的方式，允许一个窗口同时使用。网页模式可以继续用 React。自绘模式使用 Go 的 `ui` 包描述布局、列表、输入框等，再由框架在 GPU 上绘制。这里的“原生”主要指界面用 Go 实现和绘制，不能理解为每个按钮都直接采用操作系统自带控件。

| 选择 | 聊天和设置怎么写 | 对现有原型的影响 | 适合场景 |
|---|---|---|---|
| [Wails v3](https://v3.wails.io/) | Go 管理桌面窗口，系统 WebView 承载 React，前端通过生成的绑定访问 Go 服务 | 沿用 React、CSS、Motion 和 Vite，替换窗口模拟、存储和请求适配 | 当前主方案。主窗与设置窗独立，共享同一套界面组件 |
| MyGo 网页模式 | Go 管理窗口，React 运行在系统 WebView 中 | React 仍可复用，需要接入 MyGo 的窗口、服务绑定和打包工具 | 有明确的混合渲染需求，想先验证局部自绘 |
| MyGo 自绘与嵌入网页 | 例如 Alma 用 Go 绘制会话、侧栏及设置，局部 WebView 展示 HTML 等内容 | 自绘部分需重写交互与布局，并验证输入法、可访问性、文本选择和跨视图焦点 | 已定位出网页渲染瓶颈，且原生样机在目标硬件上有可复现收益 |

**对 QuailHarness 的选择。** 采用 Go + Wails，保留当前 React 界面。独立设置窗口、无边框标题栏和窗口生命周期可以先按 [Wails 窗口选项](https://v3.wails.io/features/windows/options/)验证。两种框架的网页模式都依赖[系统浏览器引擎](https://v3.wails.io/concepts/architecture/)，只更换宿主仍需处理三平台引擎差异。Alma 采用的 MyGo 还带有自己的补丁，照搬时要考虑维护成本。

**复评条件。** 用同一份会话数据验证大量消息、终端连续输出、中文输入和多窗口。先排除全量渲染、状态更新过频和大消息传输。若仍有能复现的渲染瓶颈，可用 MyGo 做一个目标面的对照样机，比较输入延迟、内存、滚动和维护成本。没有同机对照前，不给出两个框架的性能排名。

## 4. QuailHarness 优先优化的六处

### 一、使会话从窗口生命周期中独立出来

[原型的发送过程](../../src/workspace/Workspace.tsx#L142)先写 React 状态，再以计时器生成演示回复。第一条真实链路应只替换这条路径，先保留现有交互。

```mermaid
sequenceDiagram
  participant D as 桌面
  participant C as Go Core
  participant R as Runner
  participant T as CLI
  D->>C: 发送消息和幂等键
  C->>C: 同一事务保存接受记录和运行状态
  C-->>D: 回执、运行标识和事件游标
  C->>R: 按授权范围派发
  Note over D,C: 关闭窗口仅解除订阅
  T->>C: 取运行快照并从其游标订阅
  R-->>C: 结果或待核对状态
  C-->>T: 推送进度和最终证据
  D->>C: 重连补收或重新取快照
```

**验证**　发送后立即关窗，CLI 仍能查询同一任务。模拟回执丢失，使用相同的幂等键重新提交，确认系统未创建第二次运行。执行结果不确定时保留 `Unknown`，先向 Runner 对账。

### 二、窗口管理、设置同步与密钥分开

[当前导航](../../src/lib/windows.ts)用地址片段和浏览器存储事件模拟设置页。[公共配置存储](../../src/lib/storage.ts)使用 localStorage，[提供商令牌](../../src/settings/Providers.tsx#L95)保存在组件内存。原型退出后密钥会丢失，不能误判为已明文持久化。

建议原型保留单页切换。正式版把设置打开、聚焦和还原交给窗口宿主，配置提交带修订号，主窗按事件刷新。密钥写入系统凭据服务，Core 只给界面返回已配置状态和引用。空令牌继续表示无鉴权。两个窗口修改同一版配置时明确报告冲突。

### 三、预览与可信界面分离

主窗口只请求业务命令，文件和命令执行留给 Core 与 Runner。项目的 HTML 预览单独使用隔离的 WebView 或外部浏览器，不继承设置窗口、文件写入、密钥和执行能力。[Wails 绑定](https://v3.wails.io/features/bindings/methods/)只暴露必要的业务操作。对项目内容优先用外部浏览器，内嵌前先验证无法调用宿主服务。Core 独立验证项目、身份与动作。

**验证**　预览页尝试调用保存设置、发消息和执行命令都应被拒绝。切换预览不能中断正在运行的任务。Windows、macOS、Linux 分别测试中文输入法合成、粘贴图片、文件拖放、缩放、多窗口焦点、WebView 缺失和预览崩溃。

### 四、把滚动条外观和长列表性能分开验收

[滚动条组件](../../packages/ui/src/OverlayScrollbar.tsx)测量内容并画滑块，[消息列表](../../src/workspace/Conversation.tsx)仍遍历全部消息。历史很长时，换滑块无法减少渲染节点。

借鉴 Alma 的 [ThreadWindow](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/internal/api/client.go#L177)，先取尾部，向上分页，固定首个可见消息及相对位置。配合可变高度虚拟列表，把流式增长、代码展开、图片加载和字体变化纳入高度测量。用户已离开底部时显示新消息提示，不强拉到底部。

**验证**　同一台机器用短会话和一万条混合消息对照，记录首次可交互时间、连续滚动掉帧、内存、已挂载节点数和锚点偏移。搜索跳转后仍能复制跨消息内容。

### 五、让工具发现、会话可见性和执行授权一致

请求准备时冻结工具目录版本、模型接口、技能来源和允许的资源。稳定顺序可借鉴 [Alma 对自动选择顺序的处理](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/autoSelectionOrder.ts#L1)。新能力尽量追加，撤销权限优先于缓存。子 Agent 的基础权限来自父级和角色上限的交集。消息平台给出的转发内容和外部工具结果都不能自行增加授权。

**验证**　等待审批期间若 MCP 定义或授权发生变化，旧批准不放行新定义。独立任务可同时推进，输出回到各自调用标识。父子通信与上下文读取分别受控。

### 六、把模型发现从字符串列表升级为能力目录

[现有模型类型](../../src/lib/models.ts#L17)已经能表达上下文长度、工具和视觉能力。[发现逻辑](../../src/lib/discovery.ts#L16)会处理协议、分页和错误，但返回的是去重后的 ID。把发现移到 Core 的提供商适配层，原始请求 ID 与人类可读名称分开，按服务实例及模型 ID 唯一定位。保留字段来源、刷新时间和用户覆盖值。

## 5. Magpie 兼容的具体做法

以下依据 Alma 该提交的适配代码，未连接真实 Magpie 网关。具体部署若返回其他字段，需用脱敏响应补充契约测试。

| 场景 | Alma 如何处理 | QuailHarness 建议验收 |
|---|---|---|
| 列表与展示 | [网关提示](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/gateway-model-hints.ts#L21)按提供商信息识别，特定列表请求附 `X-Magpie-Drawers: 1`。优先使用 `magpie_label`，再尝试通用名称 | 仅已识别或显式配置的目标接收专用请求头。空令牌不加认证头。展示名称变化不改发送 ID |
| 同名与重复模型 | [列表去重](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/gateway-model-hints.ts#L73)保留首项，避免后面的纯图像项覆盖聊天模型。[桌面兜底](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/desktop-native/internal/api/modelname.go#L13)为空路由组补实际名称 | 相同 ID 不重复显示。按字段合并兼容能力，冲突保留来源，不能只保留最后一项。不同提供商的相同 ID 分开保存 |
| 接口选择 | [按模型判断](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/gateway-model-hints.ts#L178)读取 `native_endpoints`。仅支持 Responses 时升级路由，两者都支持时还有模型名判断。已指定的其他协议不被任意替换 | 优先依赖显式配置与协议能力。只支持 Responses 的条目不能误发给 Chat Completions。双协议和未声明能力的路由组分别测试 |
| 上下文与推理 | [刷新实现](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/gateway-limits-refresh.ts#L36)读取上下文、输出上限、服务层级和推理能力 | 未提供的字段保留未知状态。刷新失败沿用上次快照并显示更新时间，不把失败误判成删除全部模型 |
| 缓存参数不兼容 | [缓存标记回退](https://github.com/yetone/alma/blob/9f58a0c971228a13c593413b80272e7165abcdcb/electron/cacheControlFallback.ts#L1)按端点和模型记住拒绝该字段的情况 | 只有服务明确拒绝可选参数且尚无生成或工具副作用时才允许一次降级。超时、未知结果、鉴权失败不自动重发写动作 |

## 6. 落地顺序和决策条件

| 顺序 | 可交付的验证结果 | 何时调整方向 |
|---|---|---|
| 1. 双端运行闭环 | 窗口发起任务、关闭、CLI 接手、重开恢复。重复请求只有一次执行 | 回执丢失会重复写入时，先修幂等和对账 |
| 2. 桌面壳验证 | React 现有界面运行于 Wails，独立设置窗、中文输入、长消息和隔离预览都能测试 | 记录平台实测后再判断是否替换局部原生控件 |
| 3. 模型和工具契约 | 固定响应样本覆盖 Magpie、通用兼容接口、无鉴权、分页和只读撤权 | 发现和真实请求得到不同能力时，先统一模型目录和适配层 |
| 4. 组装回归 | 固定事实输入，比较有效段、顺序、变量来源、工具清单和长度。覆盖桌面、CLI、隔离、外部 Agent 与压缩恢复 | 只有会话时间改变却重写全部稳定段时，调整动态段位置 |

**最终判断**　Alma 在窗口启动、兼容旧服务、按模式组装和网关差异处理上已经有可读的实现。QuailHarness 的独立 Core、显式授权、任务接手和未确认结果设计更符合本项目的开发者工作流，仍需用真实闭环证明。当前最有价值的投资是让桌面与 CLI 通过同一协议操作同一次运行，随后再依据性能数据决定界面技术是否需要变化。
