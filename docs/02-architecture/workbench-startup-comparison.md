# 工作台启动对照 · F

[分层验收](desktop-runtime-plan.md#f-checks) · [初测失败与旧数据](workbench-startup-baseline.md) · [同一数据集](desktop-runtime-plan.md#sampling)

## 版本与方法

2026-12-30 在同一台 Windows 10 x64 19045、Intel Core i5-10400（12 个逻辑处理器）上串行测量。Go 1.27.3，`windows/amd64`，`CGO_ENABLED=0`，Git 2.55.0.windows.5。仅使用临时目录、演示模型、占位资源、经授权的本机回环和拒绝连接的 SSH 替身。没有连接真实模型或 Linux 主机。本轮未另采 Windows 窗口可见时间及 UIA、DOM 耗时，不能用这里的 API 计时推算。

| 样本 | 生产源码 | 启动夹具 |
| --- | --- | --- |
| 基线 | `c8e82197c8bcd36cd93d6f42f97b3875670c0987` | 独立树 `54d7a976123713fbf1d72269b8a4ee9a1d9d5717`，只添加或修改测试及记录 |
| 候选 | `cdb50c0ab937ee406fc15ba9f82e955ccf4058ce` | F 集成树，同一组探针。`tests/native-live/` 是独立模块，未参与本组测量 |

按[夹具表顺序和 LF 原文](workbench-startup-baseline.md#夹具版本)计算，三份探针逐字节相同，组合 SHA256 为 `e5f09d02b2192a2db8f5da8f7a9d24f6b66ae729b7e7737f652a33e9f1efbfc3`。含 `startup_recovery_test.go` 的四文件摘要分别为 `694fbf1d77f0a4173ccddb2affa97bd147e4aae0a616140a15a089e80908f383` 和 `bb97ddf2e95931847a44d65d547734080151840ca5a207e8c066d089891a191d`。该文件仅更换 `toolset` 导入。两边 `Options.SSH` 都显式启用已登记但未连接的同一模拟节点。未启用和已启用两次启动共用各自版本内的目录。所有九个观测位置各命中一次，无需调整探针。

两边均按[离线环境](workbench-startup-baseline.md#f-复测方法)在各自仓库根目录运行以下命令。旧版兼容开关和外部实测开关均关闭。每个场景单独启动进程，未清操作系统缓存。两边分别按同一规则重建临时数据，过期审批与失联作业每次单独造数。`-benchtime=1x` 每个场景只计一次，原始输出中的 P50、P95 是同一个样本。`cold` 计至并发首页响应体全部读完，已包含进程启动、`serve` 和 `api`。`hot` 使用同一进程。主动操作和恢复确认分别计时。

```bash
go test -run '^$' -bench BenchmarkWorkbenchStartup -benchtime=1x ./internal/workbench
go test -count=1 -v -run '^TestWorkbenchStartupHistoryPages$' ./internal/workbench
```

`c30a5fa` 的 16 项原探针仅有 15 行有效。`messages/10000` 在 `startup_benchmark_test.go:366` 报 `unexpected history: 100 messages`，退出码 1。旧探针只请求默认首页却期待全部一万条。保留该失败和 `c8e8219` 的单项重放，均无有效首页时间。`54d7a97` 内较早的一轮修订探针数据也保留，以下对照使用同一时段重新测量的两组数据。

## 读取计数与独立核验

[基准](../../internal/workbench/startup_benchmark_test.go)按冷读、热读、恢复、展开、翻页和搜索逐段取差值。[计数器](../../internal/workbench/startup_observe_test.go)分别在发送 HTTP 请求、调用 `Manager.SessionPage` 和 `ReadSessionIndex` 成功返回列表页时计数。单条摘要不计入列表。成功返回的空索引也算一页。`DisplayTimelinePage` 统计消息页入口，整段时间线、全文回退与 `Sessions.List` 另查。进程关停后再次核总数。页数衡量逻辑读取，不能直接换算为 SQLite 物理读盘次数。

独立定向检查在候选版执行，三个包共八项通过，无跳过。

```bash
go test -count=1 -v -p=1 -run '^Test(TimelinePageReadsBoundedJSONL|SSHExplicitOnly|WorkspaceIndexStartupCounters|RemoteCatalogReadsNeverDial|SSHInactiveNoBotDispatch|BootstrapAndSearchLeaveFiftyWorkspacesIdle|SessionPagesSearchScopeAndActivation|HostStartupGates)$' ./app ./app/workbench ./internal/workbench
```

- [索引计数](../../app/workbench/session_index_test.go)在主动读一页和本地恢复后只读打开增加 2 次，工作区 Engine、Runner、读写库、迁移和 Git 计数均未增加。50 工作区用例未激活引擎。重启后被动取得 Runner 或 Engine、读目录和列表、搜索及枚举 Bot 均无新增拨号。显式重连才让模拟连接计数由 1 增至 2。
- [独立 JSONL 用例](../../app/timeline_page_test.go)使用更长的正文和 5,000 条运行记录，与计时用的 `line 0` 至 `line 9999` 分开。文件共 6,338,495 字节。最新页实读 `[6274445,6338495)` 共 64,050 字节，前一页实读 `[6210995,6275082)` 共 64,087 字节。两次均等于本轮索引 `refs[end-101:end]` 的行长和，含 100 条正文和 1 条边界记录。窗口之外的损坏未影响最新页，读取受损页和严格历史时按预期失败。

## 预跑与采样条件

首次筛选因负载未达标退出 17，未启动计时。候选版分组预跑均通过。500 会话冷启动为 1868 ms，其中首次 API 为 1677 ms，当时另采的 CPU 读数约 35%–57%。万条消息首页为 291.8 ms。预跑不并入下表，CPU 读数无法单独证明放慢原因。首轮先跑基线再跑候选，复测倒序，串行使用相同夹具和启动前负载条件。

## 单次实测

表内为基线 → 候选，单位为毫秒。每次开始前连续采五个一秒 CPU 样本，均值低于 27%，单次低于 35%，未检测到其他 Go、测试或构建进程。两组启动前均值分别为 25.78% 和 25.02%。筛选只覆盖开始前的窗口，不保证整个造数和计时过程都空闲。

| 场景 | 冷启动 | 监听就绪 | 首次 API | 热读 | 展开列表 | 第二页 | 消息首页 | 确认恢复 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `idle/0` | 359.2 → 355.6 | 7.289 → 8.281 | 23.42 → 25.75 | 10.53 → 9.957 | — | — | — | — |
| `idle/1` | 79.33 → 78.83 | 11.43 → 11.87 | 22.17 → 22.07 | 12.50 → 10.79 | — | — | — | — |
| `idle/10` | 108.9 → 104.7 | 37.68 → 35.23 | 25.00 → 24.42 | 14.00 → 14.22 | — | — | — | — |
| `idle/50` | 214.3 → 227.9 | 143.5 → 152.2 | 27.51 → 28.87 | 25.11 → 26.82 | — | — | — | — |
| `idle/100` | 491.4 → 500.2 | 380.2 → 388.6 | 58.14 → 58.66 | 51.52 → 52.00 | — | — | — | — |
| `sessions/0` | 99.83 → 93.02 | 14.06 → 9.522 | 29.51 → 26.04 | 15.00 → 14.44 | 4.999 → 5.451 | — | — | — |
| `sessions/20` | 81.00 → 94.25 | 14.83 → 17.67 | 22.62 → 30.86 | 11.18 → 11.51 | 8.526 → 7.813 | — | — | — |
| `sessions/500` | 185.1 → 197.1 | 116.6 → 124.8 | 24.53 → 25.21 | 12.12 → 12.63 | 6.760 → 6.635 | 6.231 → 7.443 | — | — |
| `sessions/5000` | 5840 → 1628 | 1981 → 1217 | 3815 → 365.2 | 15.79 → 11.10 | 14.96 → 6.137 | 15.51 → 8.073 | — | — |
| `sessions/10000` | 3868 → 9262 | 3354 → 2565 | 466.6 → 6654 | 32.33 → 11.73 | 34.07 → 14.92 | 32.61 → 15.74 | — | — |
| `messages/10000` | 80.83 → 231.6 | 10.69 → 10.49 | 24.46 → 175.8 | 11.56 → 11.00 | — | — | 230.6 → 3193 | — |
| `git` | 79.35 → 444.5 | 11.74 → 10.95 | 22.49 → 385.9 | 12.68 → 10.86 | — | — | — | — |
| `broken` | 73.28 → 75.59 | 12.95 → 11.34 | 19.06 → 21.67 | 12.00 → 10.99 | 2.000 → 1.000 | — | — | — |
| `offlineSSH` | 75.43 → 76.66 | 8.998 → 6.423 | 22.00 → 23.18 | 12.00 → 10.06 | — | — | — | — |
| `enabledIdleSSH` | 71.81 → 69.56 | 5.785 → 6.883 | 22.04 → 21.85 | 10.19 → 10.65 | — | — | — | — |
| `recover/approvals` | 96.00 → 76.29 | 13.00 → 9.222 | 25.00 → 21.00 | 16.00 → 10.52 | — | — | — | 149.0 → 122.8 |
| `recover/jobs` | 97.00 → 78.00 | 13.00 → 9.999 | 27.00 → 24.00 | 18.00 → 13.00 | — | — | — | 154.0 → 128.1 |

两边各 17 项均通过，独立完整翻页也通过。以下按请求数、列表尝试次数和成功返回的页数核对两边原始读数。

| 阶段 | HTTP 请求 | 列表尝试 | 列表成功页 | 消息成功页 |
| --- | ---: | ---: | ---: | ---: |
| 冷启动、热读各自 | 3 | 0 | 0 | 0 |
| 展开 0、20、500、5,000 或 10,000 会话 | 1 | 1 | 1 | 0 |
| 500、5,000 或 10,000 会话主动翻第二页 | 1 | 1 | 1 | 0 |
| 展开损坏库，预期失败 | 1 | 1 | 0 | 0 |
| 已启用 SSH 的目录恢复检查点增量 | 0 | 0 | 0 | 0 |
| 随后主动搜索本机保存的索引 | 1 | 1 | 1 | 0 |
| 主动打开万条消息首页 | 1 | 0 | 0 | 1 |

两组均未触发 `Sessions.List`、整段时间线或全文回退。SSH 未启用与已启用未连接两种模式均显示远端不可用。每组启用场景均有两次 Bot 目标枚举、一次恢复扫描。启动、热读、目录恢复、主动搜索到关停，`runner/ssh.Dial` 累计均为 0，未出现隐式远端探测。主动搜索成功返回本机空索引一页。

消息首页按默认页长校验 `line 9900` 至 `line 9999`。另起无插桩进程的[完整历史测试](../../internal/workbench/startup_history_test.go)从首页计到最早一页的响应体读完，耗时 1146.355 → 1211.298 ms。两边各 100 次请求、100 个有效响应页、99 个不同游标，按时间还原 10,000 条唯一记录，逐条检查角色、运行归属与文本。这里的页数来自响应校验，未计入启动，不能把独立进程的总耗时减去另一轮首页时间。

## 五次复测

两边各 17 项通过。候选、基线开始前 CPU 五秒均值分别为 24.28%、26.44%。每次启动独立进程，常规场景在同版同一数据目录上重复启动，恢复场景逐次重建。表内按基线 → 候选列出毫秒数。首样本单列，五次的 P50 和 P95 按最近秩分别取第 3 和第 5 个值。各列独立排序，不能用相邻列分位数相减推算未测步骤。所有计数项都与单次对照一致，探针对每个样本逐项检查。

```bash
go test -run '^$' -bench BenchmarkWorkbenchStartup -benchtime=5x ./internal/workbench
go test -count=3 -v -run '^TestWorkbenchStartupHistoryPages$' ./internal/workbench
```

| 场景 | 冷启动首样本 | 冷启动 P50 | 冷启动 P95 | 监听 P50 | API P50 | 热读 P50 | 展开 P50 | 下一页 P50 | 首页或恢复 P50 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `idle/0` | 388.6 → 368.1 | 81.61 → 72.51 | 388.6 → 368.1 | 5.311 → 5.724 | 25.95 → 21.49 | 11.17 → 10.88 | — | — | — |
| `idle/1` | 74.02 → 75.54 | 78.69 → 75.54 | 537.3 → 80.64 | 6.892 → 6.001 | 25.09 → 22.00 | 12.00 → 10.39 | — | — | — |
| `idle/10` | 110.8 → 123.9 | 139.0 → 82.31 | 191.0 → 123.9 | 14.79 → 12.00 | 73.07 → 26.15 | 13.93 → 14.00 | — | — | — |
| `idle/50` | 218.6 → 237.5 | 118.3 → 129.6 | 218.6 → 237.5 | 39.61 → 44.00 | 29.51 → 33.58 | 26.39 → 31.00 | — | — | — |
| `idle/100` | 392.6 → 374.2 | 163.2 → 167.1 | 392.6 → 374.2 | 72.00 → 73.92 | 45.00 → 47.00 | 40.04 → 41.18 | — | — | — |
| `sessions/0` | 69.85 → 78.21 | 76.00 → 73.86 | 212.2 → 78.21 | 7.000 → 7.114 | 22.43 → 23.10 | 13.43 → 11.52 | 4.999 → 3.977 | — | — |
| `sessions/20` | 91.59 → 77.80 | 75.56 → 74.30 | 92.07 → 80.29 | 7.447 → 7.001 | 24.00 → 22.71 | 11.00 → 11.61 | 8.029 → 7.000 | — | — |
| `sessions/500` | 187.8 → 190.3 | 99.82 → 100.6 | 187.8 → 190.3 | 31.00 → 28.20 | 24.20 → 24.41 | 11.00 → 10.54 | 7.264 → 8.001 | 7.224 → 6.998 | — |
| `sessions/5000` | 2230 → 1984 | 453.9 → 434.6 | 2230 → 1984 | 242.1 → 261.2 | 185.2 → 123.6 | 11.68 → 12.84 | 6.999 → 15.79 | 7.308 → 14.00 | — |
| `sessions/10000` | 4770 → 4035 | 888.7 → 707.6 | 4770 → 4035 | 485.9 → 496.6 | 369.0 → 137.4 | 12.01 → 11.49 | 19.38 → 14.36 | 17.63 → 13.00 | — |
| `messages/10000` | 80.88 → 77.88 | 75.93 → 75.12 | 80.88 → 77.88 | 6.906 → 7.173 | 24.93 → 22.91 | 10.87 → 11.07 | — | — | 240.1 → 192.6 |
| `git` | 75.70 → 75.41 | 80.00 → 76.67 | 83.88 → 83.47 | 7.397 → 6.997 | 25.18 → 22.48 | 11.00 → 12.00 | — | — | — |
| `broken` | 77.04 → 95.98 | 77.04 → 80.00 | 80.67 → 95.98 | 7.760 → 6.500 | 23.14 → 25.02 | 11.95 → 12.60 | 1.593 → 1.000 | — | — |
| `offlineSSH` | 69.86 → 81.17 | 74.92 → 79.31 | 89.61 → 93.76 | 6.432 → 7.000 | 22.98 → 23.00 | 11.78 → 12.41 | — | — | — |
| `enabledIdleSSH` | 71.43 → 68.07 | 81.84 → 75.24 | 96.53 → 76.77 | 6.890 → 5.937 | 26.01 → 23.78 | 13.20 → 10.49 | — | — | — |
| `recover/approvals` | 83.96 → 81.34 | 84.06 → 76.17 | 93.90 → 81.34 | 11.59 → 9.590 | 25.39 → 23.00 | 14.68 → 11.09 | — | — | 141.6 → 121.6 |
| `recover/jobs` | 72.42 → 73.49 | 72.89 → 74.02 | 77.46 → 143.4 | 10.15 → 10.01 | 21.38 → 22.07 | 12.00 → 12.17 | — | — | 119.9 → 120.9 |

完整翻页三次分别为基线 1191.628、5133.715、2777.721 ms，候选 1280.204、1210.646、1249.868 ms。每次都返回 100 页、99 个不同游标和 10,000 个不重复的行标识。

## 慢项与判读

- **万会话。** 单次冷启动从 3868 增至 9262 ms。候选的监听就绪用时反而少了 789 ms，主要差异出现在首次并发 API（466.6 → 6654 ms）。复测时冷启动首样本 4770 → 4035 ms，中位数 888.7 → 707.6 ms，API 中位数 369.0 → 137.4 ms。两版第一次重开都慢于后续中位数。500 会话的 1868 ms 预跑也未复现，五次冷启动中位数相差 0.78 ms。
- **万条消息和 Git。** 单次首页读取 230.6 → 3193 ms，五次中位数 240.1 → 192.6 ms，最大值 343.5 → 231.0 ms。Git 单次冷启动 79.35 → 444.5 ms，其中首次 API 22.49 → 385.9 ms，五次冷启动中位数 80.00 → 76.67 ms。两处单次尖峰均未复现。完整翻页单次慢 64.943 ms，三次中位数 2777.721 → 1249.868 ms，基线自身最大为 5133.715 ms。
- **仍需留意的读数。** 50 个空闲工作区的冷启动两轮都略慢，五次中位数增加 11.3 ms，热读增加 4.61 ms。5,000 会话展开和第二页的中位数分别增加 8.791 和 6.692 ms，单次方向相反。两版的[宿主列表](../../internal/workbench/session_list.go)、[工作区分页](../../app/workbench/session_index.go)、[摘要读取](../../app/session_index.go)与[只读索引](../../app/internal/store/index.go)源码相同，每页仍是一次请求、一次尝试、一次成功读取。作业恢复确认的中位数只增加 1.0 ms，最大值从 129.9 增至 197.6 ms。

[宿主启动](../../internal/workbench/startup.go)中设置就绪后，本地恢复与 Bot 初始化并行。首次 API 统计三项响应全部读完的时间，无法从中拆出某一个请求的等待原因。消息计时也含首次激活工作区。实测排除了新增列表页、全量历史回退和隐式 SSH 拨号，未定位系统调度或磁盘耗时。样本量和顺序效应限制了结论，不能据此认定整体提速或保证尾延迟。Windows 原生功能结果见[独立记录](desktop-runtime-plan.md#f-native)，本轮未另采原生 UIA 和 DOM 分位数。

## 原始输出

### 基线 · `54d7a97`

```text
goos: windows
goarch: amd64
pkg: github.com/superquail/quailharness/internal/workbench
cpu: Intel(R) Core(TM) i5-10400 CPU @ 2.90GHz
BenchmarkWorkbenchStartup/idle/0-12         	       1	        23.42 api-p50-ms	        23.42 api-p95-ms	       359.2 cold-p50-ms	       359.2 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       359.2 first-ms	        10.53 hot-p50-ms	        10.53 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         7.289 serve-p50-ms	         7.289 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/1-12         	       1	        22.17 api-p50-ms	        22.17 api-p95-ms	        79.33 cold-p50-ms	        79.33 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        79.33 first-ms	        12.50 hot-p50-ms	        12.50 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        11.43 serve-p50-ms	        11.43 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/10-12        	       1	        25.00 api-p50-ms	        25.00 api-p95-ms	       108.9 cold-p50-ms	       108.9 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       108.9 first-ms	        14.00 hot-p50-ms	        14.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        37.68 serve-p50-ms	        37.68 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/50-12        	       1	        27.51 api-p50-ms	        27.51 api-p95-ms	       214.3 cold-p50-ms	       214.3 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       214.3 first-ms	        25.11 hot-p50-ms	        25.11 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       143.5 serve-p50-ms	       143.5 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/100-12       	       1	        58.14 api-p50-ms	        58.14 api-p95-ms	       491.4 cold-p50-ms	       491.4 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       491.4 first-ms	        51.52 hot-p50-ms	        51.52 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       380.2 serve-p50-ms	       380.2 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/0-12     	       1	        29.51 api-p50-ms	        29.51 api-p95-ms	        99.83 cold-p50-ms	        99.83 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        99.83 first-ms	        15.00 hot-p50-ms	        15.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         4.999 list-p50-ms	         4.999 list-p95-ms	         1.000 list-pages	         1.000 list-requests	        14.06 serve-p50-ms	        14.06 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/20-12    	       1	        22.62 api-p50-ms	        22.62 api-p95-ms	        81.00 cold-p50-ms	        81.00 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        81.00 first-ms	        11.18 hot-p50-ms	        11.18 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         8.526 list-p50-ms	         8.526 list-p95-ms	         1.000 list-pages	         1.000 list-requests	        14.83 serve-p50-ms	        14.83 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/500-12   	       1	        24.53 api-p50-ms	        24.53 api-p95-ms	       185.1 cold-p50-ms	       185.1 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       185.1 first-ms	        12.12 hot-p50-ms	        12.12 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         6.760 list-p50-ms	         6.760 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	         6.231 more-p50-ms	         6.231 more-p95-ms	         1.000 more-pages	         1.000 more-requests	       116.6 serve-p50-ms	       116.6 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/5000-12  	       1	      3815 api-p50-ms	      3815 api-p95-ms	      5840 cold-p50-ms	      5840 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      5840 first-ms	        15.79 hot-p50-ms	        15.79 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	        14.96 list-p50-ms	        14.96 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	        15.51 more-p50-ms	        15.51 more-p95-ms	         1.000 more-pages	         1.000 more-requests	      1981 serve-p50-ms	      1981 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/10000-12 	       1	       466.6 api-p50-ms	       466.6 api-p95-ms	      3868 cold-p50-ms	      3868 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      3868 first-ms	        32.33 hot-p50-ms	        32.33 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	        34.07 list-p50-ms	        34.07 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	        32.61 more-p50-ms	        32.61 more-p95-ms	         1.000 more-pages	         1.000 more-requests	      3354 serve-p50-ms	      3354 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/messages/10000-12 	       1	        24.46 api-p50-ms	        24.46 api-p95-ms	        80.83 cold-p50-ms	        80.83 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       230.6 detail-p50-ms	       230.6 detail-p95-ms	         1.000 detail-pages	         1.000 detail-requests	        80.83 first-ms	        11.56 hot-p50-ms	        11.56 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        10.69 serve-p50-ms	        10.69 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/git-12            	       1	        22.49 api-p50-ms	        22.49 api-p95-ms	        79.35 cold-p50-ms	        79.35 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        79.35 first-ms	        12.68 hot-p50-ms	        12.68 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        11.74 serve-p50-ms	        11.74 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/broken-12         	       1	        19.06 api-p50-ms	        19.06 api-p95-ms	        73.28 cold-p50-ms	        73.28 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        73.28 first-ms	        12.00 hot-p50-ms	        12.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         2.000 list-p50-ms	         2.000 list-p95-ms	         0 list-pages	         1.000 list-requests	        12.95 serve-p50-ms	        12.95 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/offlineSSH-12     	       1	        22.00 api-p50-ms	        22.00 api-p95-ms	        75.43 cold-p50-ms	        75.43 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        75.43 first-ms	        12.00 hot-p50-ms	        12.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         8.998 serve-p50-ms	         8.998 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/enabledIdleSSH-12 	       1	        22.04 api-p50-ms	        22.04 api-p95-ms	         2.000 bot-enumerations	        71.81 cold-p50-ms	        71.81 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        71.81 first-ms	        10.19 hot-p50-ms	        10.19 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         0 recovery-pages	         0 recovery-requests	         1.000 recovery-scans	         1.000 search-attempts	         1.000 search-pages	         1.000 search-requests	         5.785 serve-p50-ms	         5.785 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/recover/approvals-12         	       1	        25.00 api-p50-ms	        25.00 api-p95-ms	        96.00 cold-p50-ms	        96.00 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        96.00 first-ms	        16.00 hot-p50-ms	        16.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       149.0 recovered-p50-ms	       149.0 recovered-p95-ms	        13.00 serve-p50-ms	        13.00 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/recover/jobs-12              	       1	        27.00 api-p50-ms	        27.00 api-p95-ms	        97.00 cold-p50-ms	        97.00 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        97.00 first-ms	        18.00 hot-p50-ms	        18.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       154.0 recovered-p50-ms	       154.0 recovered-p95-ms	        13.00 serve-p50-ms	        13.00 serve-p95-ms	         0 ssh-dials
PASS
ok  	github.com/superquail/quailharness/internal/workbench	214.661s
```

```text
=== RUN   TestWorkbenchStartupHistoryPages
    startup_history_test.go:38: history-ms=1146.355 requests=100 pages=100 cursors=99 unique-lines=10000
--- PASS: TestWorkbenchStartupHistoryPages (6.29s)
PASS
ok  	github.com/superquail/quailharness/internal/workbench	6.500s
```

### 候选 · E 生产源码与 F 探针

```text
goos: windows
goarch: amd64
pkg: github.com/superquail/quailharness/internal/workbench
cpu: Intel(R) Core(TM) i5-10400 CPU @ 2.90GHz
BenchmarkWorkbenchStartup/idle/0-12         	       1	        25.75 api-p50-ms	        25.75 api-p95-ms	       355.6 cold-p50-ms	       355.6 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       355.6 first-ms	         9.957 hot-p50-ms	         9.957 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         8.281 serve-p50-ms	         8.281 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/1-12         	       1	        22.07 api-p50-ms	        22.07 api-p95-ms	        78.83 cold-p50-ms	        78.83 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        78.83 first-ms	        10.79 hot-p50-ms	        10.79 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        11.87 serve-p50-ms	        11.87 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/10-12        	       1	        24.42 api-p50-ms	        24.42 api-p95-ms	       104.7 cold-p50-ms	       104.7 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       104.7 first-ms	        14.22 hot-p50-ms	        14.22 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        35.23 serve-p50-ms	        35.23 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/50-12        	       1	        28.87 api-p50-ms	        28.87 api-p95-ms	       227.9 cold-p50-ms	       227.9 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       227.9 first-ms	        26.82 hot-p50-ms	        26.82 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       152.2 serve-p50-ms	       152.2 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/100-12       	       1	        58.66 api-p50-ms	        58.66 api-p95-ms	       500.2 cold-p50-ms	       500.2 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       500.2 first-ms	        52.00 hot-p50-ms	        52.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       388.6 serve-p50-ms	       388.6 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/0-12     	       1	        26.04 api-p50-ms	        26.04 api-p95-ms	        93.02 cold-p50-ms	        93.02 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        93.02 first-ms	        14.44 hot-p50-ms	        14.44 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         5.451 list-p50-ms	         5.451 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         9.522 serve-p50-ms	         9.522 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/20-12    	       1	        30.86 api-p50-ms	        30.86 api-p95-ms	        94.25 cold-p50-ms	        94.25 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        94.25 first-ms	        11.51 hot-p50-ms	        11.51 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         7.813 list-p50-ms	         7.813 list-p95-ms	         1.000 list-pages	         1.000 list-requests	        17.67 serve-p50-ms	        17.67 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/500-12   	       1	        25.21 api-p50-ms	        25.21 api-p95-ms	       197.1 cold-p50-ms	       197.1 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       197.1 first-ms	        12.63 hot-p50-ms	        12.63 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         6.635 list-p50-ms	         6.635 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	         7.443 more-p50-ms	         7.443 more-p95-ms	         1.000 more-pages	         1.000 more-requests	       124.8 serve-p50-ms	       124.8 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/5000-12  	       1	       365.2 api-p50-ms	       365.2 api-p95-ms	      1628 cold-p50-ms	      1628 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      1628 first-ms	        11.10 hot-p50-ms	        11.10 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         6.137 list-p50-ms	         6.137 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	         8.073 more-p50-ms	         8.073 more-p95-ms	         1.000 more-pages	         1.000 more-requests	      1217 serve-p50-ms	      1217 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/10000-12 	       1	      6654 api-p50-ms	      6654 api-p95-ms	      9262 cold-p50-ms	      9262 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      9262 first-ms	        11.73 hot-p50-ms	        11.73 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	        14.92 list-p50-ms	        14.92 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	        15.74 more-p50-ms	        15.74 more-p95-ms	         1.000 more-pages	         1.000 more-requests	      2565 serve-p50-ms	      2565 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/messages/10000-12 	       1	       175.8 api-p50-ms	       175.8 api-p95-ms	       231.6 cold-p50-ms	       231.6 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      3193 detail-p50-ms	      3193 detail-p95-ms	         1.000 detail-pages	         1.000 detail-requests	       231.6 first-ms	        11.00 hot-p50-ms	        11.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        10.49 serve-p50-ms	        10.49 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/git-12            	       1	       385.9 api-p50-ms	       385.9 api-p95-ms	       444.5 cold-p50-ms	       444.5 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       444.5 first-ms	        10.86 hot-p50-ms	        10.86 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        10.95 serve-p50-ms	        10.95 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/broken-12         	       1	        21.67 api-p50-ms	        21.67 api-p95-ms	        75.59 cold-p50-ms	        75.59 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        75.59 first-ms	        10.99 hot-p50-ms	        10.99 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         1.000 list-p50-ms	         1.000 list-p95-ms	         0 list-pages	         1.000 list-requests	        11.34 serve-p50-ms	        11.34 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/offlineSSH-12     	       1	        23.18 api-p50-ms	        23.18 api-p95-ms	        76.66 cold-p50-ms	        76.66 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        76.66 first-ms	        10.06 hot-p50-ms	        10.06 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         6.423 serve-p50-ms	         6.423 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/enabledIdleSSH-12 	       1	        21.85 api-p50-ms	        21.85 api-p95-ms	         2.000 bot-enumerations	        69.56 cold-p50-ms	        69.56 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        69.56 first-ms	        10.65 hot-p50-ms	        10.65 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         0 recovery-pages	         0 recovery-requests	         1.000 recovery-scans	         1.000 search-attempts	         1.000 search-pages	         1.000 search-requests	         6.883 serve-p50-ms	         6.883 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/recover/approvals-12         	       1	        21.00 api-p50-ms	        21.00 api-p95-ms	        76.29 cold-p50-ms	        76.29 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        76.29 first-ms	        10.52 hot-p50-ms	        10.52 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       122.8 recovered-p50-ms	       122.8 recovered-p95-ms	         9.222 serve-p50-ms	         9.222 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/recover/jobs-12              	       1	        24.00 api-p50-ms	        24.00 api-p95-ms	        78.00 cold-p50-ms	        78.00 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        78.00 first-ms	        13.00 hot-p50-ms	        13.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       128.1 recovered-p50-ms	       128.1 recovered-p95-ms	         9.999 serve-p50-ms	         9.999 serve-p95-ms	         0 ssh-dials
PASS
ok  	github.com/superquail/quailharness/internal/workbench	211.553s
```

```text
=== RUN   TestWorkbenchStartupHistoryPages
    startup_history_test.go:38: history-ms=1211.298 requests=100 pages=100 cursors=99 unique-lines=10000
--- PASS: TestWorkbenchStartupHistoryPages (6.73s)
PASS
ok  	github.com/superquail/quailharness/internal/workbench	6.906s
```

### 基线 · 五次复测与三次完整历史

```text
goos: windows
goarch: amd64
pkg: github.com/superquail/quailharness/internal/workbench
cpu: Intel(R) Core(TM) i5-10400 CPU @ 2.90GHz
BenchmarkWorkbenchStartup/idle/0-12         	       5	        25.95 api-p50-ms	        30.73 api-p95-ms	        81.61 cold-p50-ms	       388.6 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       388.6 first-ms	        11.17 hot-p50-ms	        12.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         5.311 serve-p50-ms	         9.782 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/1-12         	       5	        25.09 api-p50-ms	       489.0 api-p95-ms	        78.69 cold-p50-ms	       537.3 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        74.02 first-ms	        12.00 hot-p50-ms	        13.95 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         6.892 serve-p50-ms	         9.619 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/10-12        	       5	        73.07 api-p50-ms	       135.0 api-p95-ms	       139.0 cold-p50-ms	       191.0 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       110.8 first-ms	        13.93 hot-p50-ms	        16.29 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        14.79 serve-p50-ms	        37.85 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/50-12        	       5	        29.51 api-p50-ms	        36.35 api-p95-ms	       118.3 cold-p50-ms	       218.6 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       218.6 first-ms	        26.39 hot-p50-ms	        32.52 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        39.61 serve-p50-ms	       147.1 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/100-12       	       5	        45.00 api-p50-ms	        48.31 api-p95-ms	       163.2 cold-p50-ms	       392.6 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       392.6 first-ms	        40.04 hot-p50-ms	        43.03 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        72.00 serve-p50-ms	       308.7 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/0-12     	       5	        22.43 api-p50-ms	       149.2 api-p95-ms	        76.00 cold-p50-ms	       212.2 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        69.85 first-ms	        13.43 hot-p50-ms	        19.48 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         4.999 list-p50-ms	         6.275 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         7.000 serve-p50-ms	        11.00 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/20-12    	       5	        24.00 api-p50-ms	        26.80 api-p95-ms	        75.56 cold-p50-ms	        92.07 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        91.59 first-ms	        11.00 hot-p50-ms	        12.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         8.029 list-p50-ms	         9.000 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         7.447 serve-p50-ms	        17.09 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/500-12   	       5	        24.20 api-p50-ms	        26.98 api-p95-ms	        99.82 cold-p50-ms	       187.8 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       187.8 first-ms	        11.00 hot-p50-ms	        15.19 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         7.264 list-p50-ms	         8.165 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	         7.224 more-p50-ms	         8.077 more-p95-ms	         1.000 more-pages	         1.000 more-requests	        31.00 serve-p50-ms	       121.5 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/5000-12  	       5	       185.2 api-p50-ms	      1024 api-p95-ms	       453.9 cold-p50-ms	      2230 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      2230 first-ms	        11.68 hot-p50-ms	        13.23 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         6.999 list-p50-ms	         9.031 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	         7.308 more-p50-ms	         8.147 more-p95-ms	         1.000 more-pages	         1.000 more-requests	       242.1 serve-p50-ms	      1156 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/10000-12 	       5	       369.0 api-p50-ms	       487.3 api-p95-ms	       888.7 cold-p50-ms	      4770 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      4770 first-ms	        12.01 hot-p50-ms	        15.13 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	        19.38 list-p50-ms	        23.41 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	        17.63 more-p50-ms	        25.25 more-p95-ms	         1.000 more-pages	         1.000 more-requests	       485.9 serve-p50-ms	      4257 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/messages/10000-12 	       5	        24.93 api-p50-ms	        25.55 api-p95-ms	        75.93 cold-p50-ms	        80.88 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       240.1 detail-p50-ms	       343.5 detail-p95-ms	         1.000 detail-pages	         1.000 detail-requests	        80.88 first-ms	        10.87 hot-p50-ms	        11.42 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         6.906 serve-p50-ms	        12.03 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/git-12            	       5	        25.18 api-p50-ms	        27.29 api-p95-ms	        80.00 cold-p50-ms	        83.88 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        75.70 first-ms	        11.00 hot-p50-ms	        12.21 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         7.397 serve-p50-ms	        10.00 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/broken-12         	       5	        23.14 api-p50-ms	        24.32 api-p95-ms	        77.04 cold-p50-ms	        80.67 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        77.04 first-ms	        11.95 hot-p50-ms	        14.12 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         1.593 list-p50-ms	         2.002 list-p95-ms	         0 list-pages	         1.000 list-requests	         7.760 serve-p50-ms	        11.78 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/offlineSSH-12     	       5	        22.98 api-p50-ms	        25.00 api-p95-ms	        74.92 cold-p50-ms	        89.61 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        69.86 first-ms	        11.78 hot-p50-ms	        12.30 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         6.432 serve-p50-ms	         7.001 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/enabledIdleSSH-12 	       5	        26.01 api-p50-ms	        30.00 api-p95-ms	         2.000 bot-enumerations	        81.84 cold-p50-ms	        96.53 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        71.43 first-ms	        13.20 hot-p50-ms	        15.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         0 recovery-pages	         0 recovery-requests	         1.000 recovery-scans	         1.000 search-attempts	         1.000 search-pages	         1.000 search-requests	         6.890 serve-p50-ms	         7.001 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/recover/approvals-12         	       5	        25.39 api-p50-ms	        27.01 api-p95-ms	        84.06 cold-p50-ms	        93.90 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        83.96 first-ms	        14.68 hot-p50-ms	        17.99 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       141.6 recovered-p50-ms	       150.9 recovered-p95-ms	        11.59 serve-p50-ms	        14.00 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/recover/jobs-12              	       5	        21.38 api-p50-ms	        24.95 api-p95-ms	        72.89 cold-p50-ms	        77.46 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        72.42 first-ms	        12.00 hot-p50-ms	        12.69 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       119.9 recovered-p50-ms	       129.9 recovered-p95-ms	        10.15 serve-p50-ms	        11.26 serve-p95-ms	         0 ssh-dials
PASS
ok  	github.com/superquail/quailharness/internal/workbench	517.714s
```

```text
=== RUN   TestWorkbenchStartupHistoryPages
    startup_history_test.go:38: history-ms=1191.628 requests=100 pages=100 cursors=99 unique-lines=10000
--- PASS: TestWorkbenchStartupHistoryPages (6.82s)
=== RUN   TestWorkbenchStartupHistoryPages
    startup_history_test.go:38: history-ms=5133.715 requests=100 pages=100 cursors=99 unique-lines=10000
--- PASS: TestWorkbenchStartupHistoryPages (14.40s)
=== RUN   TestWorkbenchStartupHistoryPages
    startup_history_test.go:38: history-ms=2777.721 requests=100 pages=100 cursors=99 unique-lines=10000
--- PASS: TestWorkbenchStartupHistoryPages (7.87s)
PASS
ok  	github.com/superquail/quailharness/internal/workbench	29.254s
```

### 候选 · 五次复测与三次完整历史

```text
goos: windows
goarch: amd64
pkg: github.com/superquail/quailharness/internal/workbench
cpu: Intel(R) Core(TM) i5-10400 CPU @ 2.90GHz
BenchmarkWorkbenchStartup/idle/0-12         	       5	        21.49 api-p50-ms	        39.46 api-p95-ms	        72.51 cold-p50-ms	       368.1 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       368.1 first-ms	        10.88 hot-p50-ms	        14.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         5.724 serve-p50-ms	         7.802 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/1-12         	       5	        22.00 api-p50-ms	        26.88 api-p95-ms	        75.54 cold-p50-ms	        80.64 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        75.54 first-ms	        10.39 hot-p50-ms	        11.32 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         6.001 serve-p50-ms	        10.05 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/10-12        	       5	        26.15 api-p50-ms	        28.00 api-p95-ms	        82.31 cold-p50-ms	       123.9 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       123.9 first-ms	        14.00 hot-p50-ms	        17.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        12.00 serve-p50-ms	        38.90 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/50-12        	       5	        33.58 api-p50-ms	        37.00 api-p95-ms	       129.6 cold-p50-ms	       237.5 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       237.5 first-ms	        31.00 hot-p50-ms	        33.09 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        44.00 serve-p50-ms	       158.0 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/100-12       	       5	        47.00 api-p50-ms	       118.0 api-p95-ms	       167.1 cold-p50-ms	       374.2 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       374.2 first-ms	        41.18 hot-p50-ms	        44.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        73.92 serve-p50-ms	       283.9 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/0-12     	       5	        23.10 api-p50-ms	        23.23 api-p95-ms	        73.86 cold-p50-ms	        78.21 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        78.21 first-ms	        11.52 hot-p50-ms	        13.45 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         3.977 list-p50-ms	         4.706 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         7.114 serve-p50-ms	        10.28 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/20-12    	       5	        22.71 api-p50-ms	        24.51 api-p95-ms	        74.30 cold-p50-ms	        80.29 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        77.80 first-ms	        11.61 hot-p50-ms	        13.54 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         7.000 list-p50-ms	         8.001 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         7.001 serve-p50-ms	        14.13 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/500-12   	       5	        24.41 api-p50-ms	        25.75 api-p95-ms	       100.6 cold-p50-ms	       190.3 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       190.3 first-ms	        10.54 hot-p50-ms	        16.20 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         8.001 list-p50-ms	         9.564 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	         6.998 more-p50-ms	        11.00 more-p95-ms	         1.000 more-pages	         1.000 more-requests	        28.20 serve-p50-ms	       123.1 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/5000-12  	       5	       123.6 api-p50-ms	       770.8 api-p95-ms	       434.6 cold-p50-ms	      1984 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      1984 first-ms	        12.84 hot-p50-ms	        16.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	        15.79 list-p50-ms	        20.02 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	        14.00 more-p50-ms	        15.93 more-p95-ms	         1.000 more-pages	         1.000 more-requests	       261.2 serve-p50-ms	      1171 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/10000-12 	       5	       137.4 api-p50-ms	       604.6 api-p95-ms	       707.6 cold-p50-ms	      4035 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      4035 first-ms	        11.49 hot-p50-ms	        13.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	        14.36 list-p50-ms	        21.00 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	        13.00 more-p50-ms	        22.38 more-p95-ms	         1.000 more-pages	         1.000 more-requests	       496.6 serve-p50-ms	      3382 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/messages/10000-12 	       5	        22.91 api-p50-ms	        24.55 api-p95-ms	        75.12 cold-p50-ms	        77.88 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       192.6 detail-p50-ms	       231.0 detail-p95-ms	         1.000 detail-pages	         1.000 detail-requests	        77.88 first-ms	        11.07 hot-p50-ms	        13.44 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         7.173 serve-p50-ms	        10.61 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/git-12            	       5	        22.48 api-p50-ms	        28.65 api-p95-ms	        76.67 cold-p50-ms	        83.47 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        75.41 first-ms	        12.00 hot-p50-ms	        18.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         6.997 serve-p50-ms	        10.00 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/broken-12         	       5	        25.02 api-p50-ms	        27.00 api-p95-ms	        80.00 cold-p50-ms	        95.98 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        95.98 first-ms	        12.60 hot-p50-ms	        13.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         1.000 list-p50-ms	         1.165 list-p95-ms	         0 list-pages	         1.000 list-requests	         6.500 serve-p50-ms	        12.00 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/offlineSSH-12     	       5	        23.00 api-p50-ms	        31.69 api-p95-ms	        79.31 cold-p50-ms	        93.76 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        81.17 first-ms	        12.41 hot-p50-ms	        13.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         7.000 serve-p50-ms	         8.293 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/enabledIdleSSH-12 	       5	        23.78 api-p50-ms	        24.78 api-p95-ms	         2.000 bot-enumerations	        75.24 cold-p50-ms	        76.77 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        68.07 first-ms	        10.49 hot-p50-ms	        11.63 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         0 recovery-pages	         0 recovery-requests	         1.000 recovery-scans	         1.000 search-attempts	         1.000 search-pages	         1.000 search-requests	         5.937 serve-p50-ms	         6.997 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/recover/approvals-12         	       5	        23.00 api-p50-ms	        24.65 api-p95-ms	        76.17 cold-p50-ms	        81.34 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        81.34 first-ms	        11.09 hot-p50-ms	        13.13 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       121.6 recovered-p50-ms	       130.0 recovered-p95-ms	         9.590 serve-p50-ms	        10.89 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/recover/jobs-12              	       5	        22.07 api-p50-ms	        91.48 api-p95-ms	        74.02 cold-p50-ms	       143.4 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        73.49 first-ms	        12.17 hot-p50-ms	        14.13 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       120.9 recovered-p50-ms	       197.6 recovered-p95-ms	        10.01 serve-p50-ms	        13.33 serve-p95-ms	         0 ssh-dials
PASS
ok  	github.com/superquail/quailharness/internal/workbench	449.155s
```

```text
=== RUN   TestWorkbenchStartupHistoryPages
    startup_history_test.go:38: history-ms=1280.204 requests=100 pages=100 cursors=99 unique-lines=10000
--- PASS: TestWorkbenchStartupHistoryPages (6.47s)
=== RUN   TestWorkbenchStartupHistoryPages
    startup_history_test.go:38: history-ms=1210.646 requests=100 pages=100 cursors=99 unique-lines=10000
--- PASS: TestWorkbenchStartupHistoryPages (2.35s)
=== RUN   TestWorkbenchStartupHistoryPages
    startup_history_test.go:38: history-ms=1249.868 requests=100 pages=100 cursors=99 unique-lines=10000
--- PASS: TestWorkbenchStartupHistoryPages (6.81s)
PASS
ok  	github.com/superquail/quailharness/internal/workbench	15.815s
```
