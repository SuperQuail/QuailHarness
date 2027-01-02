# 工作台启动基线与测量方法

这里保存 2026-12-30 的原始样本和探针修正过程。样本编号来自首次发布前的开发历史。查看[同条件复测与结论](startup-comparison.md)。

## 原探针失败证据

2026-12-30，Windows 10 x64 19045，Intel Core i5-10400，Go 1.27.3，`CGO_ENABLED=0`。首次完整运行位于 `c30a5fa6a50c11a4cb9255904a69f187eb3524db`。补充基线 `c8e82197c8bcd36cd93d6f42f97b3875670c0987` 只增加了前端无模型提示断言，Go 源码、模块与探针相同。以下原始失败独立保留，不用后来修订的首页耗时补填。

```bash
go test -run '^$' -bench BenchmarkWorkbenchStartup -benchtime=1x ./internal/workbench
```

首次 16 个场景中 15 个有读数，退出码 1。原始记录 `desktop-runtime-cf6d191eca-baseline.md` 的 SHA-256 为 `1995253a474e265bed8e04da3e38b1ab839bc25e89d3dc27986128ae25fc1428`。其中第 35–63 行原始输出的 SHA256 为 `a5a2fb7ff1a8a5521aee36c9ab39df8e1b4de37fc5e199178c0bd9cc2c6228c6`，第 49–53 行失败块为 `705860501bbf78f7e97974c5c2e5c4b0836fc538649137e30ec3c332a837c049`，均含末尾 LF。旧 `startup_benchmark_test.go` 的 Git blob 为 `24d2202317fccb85374edf5f1b6e57ef8ce4a3a2`，文件 SHA256 为 `8727b4e83967796f3f12e184416fc5f250cdfdd1a1dddb427d7cd182c20b9f85`。

```text
--- FAIL: BenchmarkWorkbenchStartup/messages/10000
    startup_benchmark_test.go:173: startup probe: exit status 1
        --- FAIL: TestWorkbenchStartupProbe (1.71s)
            startup_benchmark_test.go:366: unexpected history: 100 messages
        FAIL
```

改动前，在独立基准树 `c8e8219` 单独重放，退出码 1。

```bash
go test -run '^$' -bench '^BenchmarkWorkbenchStartup$/^messages$/^10000$' -benchtime=1x ./internal/workbench
```

```text
--- FAIL: BenchmarkWorkbenchStartup/messages/10000
    startup_benchmark_test.go:173: startup probe: exit status 1
        --- FAIL: TestWorkbenchStartupProbe (0.55s)
            startup_benchmark_test.go:366: unexpected history: 100 messages
        FAIL
--- FAIL: BenchmarkWorkbenchStartup
FAIL
exit status 1
FAIL	github.com/superquail/quailharness/internal/workbench	8.690s
FAIL
```

旧探针用一次请求断言全部 10,000 条消息。宿主和 App 默认每页 100 条，上限 200 条。会话列表使用 `next → before`，历史使用 `previous → before`。完整历史校验需要按游标主动翻页，不能计入启动或消息首页延迟。

## 复测方法

以 `c8e82197c8bcd36cd93d6f42f97b3875670c0987` 为生产源码，仅替换下表前三个测试文件。最终候选版使用相同探针和逻辑数据，另记生产提交、实测环境、夹具差异及完整输出。Git `2.55.0.windows.5`，本机模块缓存已就绪。清空外部实测开关和旧版基准开关，在仓库根目录串行运行。

```bash
export GIT_ALLOW_PROTOCOL='' GIT_NO_LAZY_FETCH=1 GIT_TERMINAL_PROMPT=0
export GOPROXY=off GOSUMDB=off GOWORK=off GOTOOLCHAIN=local GOVCS='*:off' GOFLAGS=''
unset QUAIL_LIVE_MAGPIE QH_STARTUP_BASELINE QH_STARTUP_PROBE QH_LIVE_SSH_DIR QH_API_KEY QH_MODEL QH_ENDPOINT
unset QH_SETTINGS_LIVE QH_WORKBENCH_LIVE QH_MODELS_DEV_LIVE QH_ROLLBACK_LIVE
go test -run '^$' -bench BenchmarkWorkbenchStartup -benchtime=1x ./internal/workbench
go test -count=1 -v -run '^TestWorkbenchStartupHistoryPages$' ./internal/workbench
```

### 夹具版本

下列文件均在 `internal/workbench/`，按 Git 中的 LF 字节计算。前三个文件按表序逐行拼接 SHA256、两个空格、仓库相对路径、LF，再计算 SHA256，得到 `e5f09d02b2192a2db8f5da8f7a9d24f6b66ae729b7e7737f652a33e9f1efbfc3`。加上第四行得到 `694fbf1d77f0a4173ccddb2affa97bd147e4aae0a616140a15a089e80908f383`。

| 测试文件 | Git blob | SHA256 |
| --- | --- | --- |
| [startup_benchmark_test.go](../../internal/workbench/startup_benchmark_test.go) | `18506b0c1e8313d807394dd83c0ff43505285351` | `0d015518a73d918be343c3c759a2f073ad038fc5b5de3f6e94406bf05ce4d23d` |
| [startup_history_test.go](../../internal/workbench/startup_history_test.go) | `e5f7507991580086de0e1aa80390056d3d10faa1` | `3b1cd03d8cb932fee5d4484dfb64814cf1c02a3b998df8e426b59aa13acbf89e` |
| [startup_observe_test.go](../../internal/workbench/startup_observe_test.go) | `7bf858d580ccba982ca7b9e150c0617263642b23` | `c7084857b7487d8d34834df31321458189a450a25079cbbb33b83c5cd8d4cc9e` |
| [startup_recovery_test.go](../../internal/workbench/startup_recovery_test.go) | `388932aa33d0a82636e4c874a1afd4f73a1b45ab` | `f76331ac43a08a537d3a3e1f6651410a1b04fca44baceb292adcad6aa54bb9ea` |

第四个文件沿用基线。A 的 `a770bda645a3a55c8031d2160118987f04a9ad7d` 只把恢复夹具的 `core/toolset` 导入改为 `app/toolset`，文件 SHA256 为 `34f8c462ec368b40145ba82c1a6c8cda9bc3e72d6ea678e457a8a58401cb1993`。F 保留该导入。旧宿主用 `Options.SSH` 明确授权，若 E 改变授权入口或观测位置，需核对同目录、同节点、未连接、拒拨四个条件并记录新摘要。若变更计量逻辑，用同一修订重新采集两侧数据。

### 计时与计数

每项只采一次，P50 与 P95 相同。每个冷样本均新启进程，不清系统文件缓存。造数、测试二进制编译、断言和关闭耗时均不计入 `cold`。测试只用临时数据、演示模型、静态占位资源和经授权的本机回环请求。没有启动浏览器或原生窗口，不能推断 `visible`、`home`、首次打开、切回历史的 UIA 或 DOM 表现。

- 空闲工作区数为 0、1、10、50、100。单工作区的会话数为 0、20、500、5,000、10,000。保留 Git、本地双工作区中一库损坏、模拟 SSH、过期审批和失联作业。每次恢复重新造数，`recovered` 含观察状态的开销。
- `serve` 从调用宿主到回环监听就绪，`api` 从首次并发请求到 `bootstrap`、`settingsGet`、`botSnapshot` 的响应体全部读完。`cold` 和 `first` 从创建新进程前计到三个响应读完。`hot` 在同一进程复读。`list` 为展开会话列表，`more` 为主动翻第二页，每页至多 50 条，逐条核对 ID、归属、权限及 `next → before`。
- `requests` 在发送 HTTP 请求时递增。测试在 `go test -c -overlay` 临时二进制中记录 `Manager.SessionPage` 的实际调用数 `attempts` 和 `ReadSessionIndex` 成功返回的列表页数 `pages`。按阶段取差值，排除单条摘要。成功的空页也算一页，包含未建库的空索引，不能折算为 SQLite 物理读盘。损坏样本要求一次失败、零成功页。另查 `Sessions.List`、整段时间线和全文回退，关停后再核总数。观测点缺失或不唯一会阻止启动。
- 固定会话 `s00000`，原造数代码未变。`detail` 单独计一次默认 `messages` 响应，`detail-pages` 在 `DisplayTimelinePage` 入口记录。逐条核对 `line 9900` 至 `line 9999`、角色、运行、唯一行标识、授权、归属及上一页游标。独立回归另造同样的 10,000 条消息，单独启动无插桩进程。`history-ms` 从首页请求计到第 100 页响应体读完，包含中间页解码和传递 `previous → before`，不含最终拼接校验。各页内部正序，按旧页在前恢复整段顺序，验证 `line 0` 至 `line 9999` 及 10,000 个互异行标识。
- `offlineSSH` 和 `enabledIdleSSH` 依次在同一目录、同一模拟节点上重启，前者未授权，后者明确授权且未连接。两次首页均须显示远端不可用。临时二进制在 `runner/ssh.Dial` 入口计数并直接拒绝，无法启动外部 SSH。`ssh-dials` 覆盖从启动到关停的全过程。主动搜索在冷、热读和目录恢复完成之后单列。`bot-enumerations` 与 `recovery-scans` 分别记录目标枚举和扫描完成。

## 修订探针原始输出

指定基准和独立回归均退出 0。以下保留两条命令各自的原始输出，未拼入调试时的其他轮次。

```text
goos: windows
goarch: amd64
pkg: github.com/superquail/quailharness/internal/workbench
cpu: Intel(R) Core(TM) i5-10400 CPU @ 2.90GHz
BenchmarkWorkbenchStartup/idle/0-12         	       1	        22.62 api-p50-ms	        22.62 api-p95-ms	       336.5 cold-p50-ms	       336.5 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       336.5 first-ms	        13.97 hot-p50-ms	        13.97 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         6.919 serve-p50-ms	         6.919 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/1-12         	       1	        22.19 api-p50-ms	        22.19 api-p95-ms	        74.15 cold-p50-ms	        74.15 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        74.15 first-ms	        12.00 hot-p50-ms	        12.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         9.963 serve-p50-ms	         9.963 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/10-12        	       1	        28.43 api-p50-ms	        28.43 api-p95-ms	       115.8 cold-p50-ms	       115.8 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       115.8 first-ms	        19.43 hot-p50-ms	        19.43 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        36.99 serve-p50-ms	        36.99 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/50-12        	       1	        29.49 api-p50-ms	        29.49 api-p95-ms	       228.2 cold-p50-ms	       228.2 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       228.2 first-ms	        30.56 hot-p50-ms	        30.56 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       149.1 serve-p50-ms	       149.1 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/idle/100-12       	       1	       912.1 api-p50-ms	       912.1 api-p95-ms	      2209 cold-p50-ms	      2209 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      2209 first-ms	        33.28 hot-p50-ms	        33.28 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	      1244 serve-p50-ms	      1244 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/0-12     	       1	       548.7 api-p50-ms	       548.7 api-p95-ms	       604.0 cold-p50-ms	       604.0 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       604.0 first-ms	        13.69 hot-p50-ms	        13.69 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         4.805 list-p50-ms	         4.805 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         9.639 serve-p50-ms	         9.639 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/20-12    	       1	        23.47 api-p50-ms	        23.47 api-p95-ms	       103.9 cold-p50-ms	       103.9 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       103.9 first-ms	        14.59 hot-p50-ms	        14.59 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         9.565 list-p50-ms	         9.565 list-p95-ms	         1.000 list-pages	         1.000 list-requests	        21.65 serve-p50-ms	        21.65 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/500-12   	       1	        22.00 api-p50-ms	        22.00 api-p95-ms	       509.5 cold-p50-ms	       509.5 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       509.5 first-ms	        11.00 hot-p50-ms	        11.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         6.001 list-p50-ms	         6.001 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	         8.003 more-p50-ms	         8.003 more-p95-ms	         1.000 more-pages	         1.000 more-requests	       342.5 serve-p50-ms	       342.5 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/5000-12  	       1	      4484 api-p50-ms	      4484 api-p95-ms	      5682 cold-p50-ms	      5682 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      5682 first-ms	        11.09 hot-p50-ms	        11.09 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	       593.0 list-p50-ms	       593.0 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	        14.38 more-p50-ms	        14.38 more-p95-ms	         1.000 more-pages	         1.000 more-requests	      1146 serve-p50-ms	      1146 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/sessions/10000-12 	       1	      1007 api-p50-ms	      1007 api-p95-ms	      4379 cold-p50-ms	      4379 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	      4379 first-ms	        15.93 hot-p50-ms	        15.93 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	        15.36 list-p50-ms	        15.36 list-p95-ms	         1.000 list-pages	         1.000 list-requests	         1.000 more-attempts	        14.58 more-p50-ms	        14.58 more-p95-ms	         1.000 more-pages	         1.000 more-requests	      3325 serve-p50-ms	      3325 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/messages/10000-12 	       1	        24.62 api-p50-ms	        24.62 api-p95-ms	        86.60 cold-p50-ms	        86.60 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	       246.2 detail-p50-ms	       246.2 detail-p95-ms	         1.000 detail-pages	         1.000 detail-requests	        86.60 first-ms	        11.03 hot-p50-ms	        11.03 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        14.57 serve-p50-ms	        14.57 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/git-12            	       1	        21.42 api-p50-ms	        21.42 api-p95-ms	        78.80 cold-p50-ms	        78.80 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        78.80 first-ms	        10.60 hot-p50-ms	        10.60 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	        10.66 serve-p50-ms	        10.66 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/broken-12         	       1	        22.05 api-p50-ms	        22.05 api-p95-ms	        81.81 cold-p50-ms	        81.81 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        81.81 first-ms	        10.52 hot-p50-ms	        10.52 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         1.000 list-attempts	         1.002 list-p50-ms	         1.002 list-p95-ms	         0 list-pages	         1.000 list-requests	        13.41 serve-p50-ms	        13.41 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/offlineSSH-12     	       1	        21.74 api-p50-ms	        21.74 api-p95-ms	        77.56 cold-p50-ms	        77.56 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        77.56 first-ms	        10.55 hot-p50-ms	        10.55 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         7.845 serve-p50-ms	         7.845 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/enabledIdleSSH-12 	       1	        31.00 api-p50-ms	        31.00 api-p95-ms	         2.000 bot-enumerations	        93.44 cold-p50-ms	        93.44 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        93.44 first-ms	        15.00 hot-p50-ms	        15.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	         0 recovery-pages	         0 recovery-requests	         1.000 recovery-scans	         1.000 search-attempts	         1.000 search-pages	         1.000 search-requests	         8.826 serve-p50-ms	         8.826 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/recover/approvals-12         	       1	        20.53 api-p50-ms	        20.53 api-p95-ms	        73.35 cold-p50-ms	        73.35 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        73.35 first-ms	        11.43 hot-p50-ms	        11.43 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       119.6 recovered-p50-ms	       119.6 recovered-p95-ms	        10.06 serve-p50-ms	        10.06 serve-p95-ms	         0 ssh-dials
BenchmarkWorkbenchStartup/recover/jobs-12              	       1	        24.01 api-p50-ms	        24.01 api-p95-ms	        81.43 cold-p50-ms	        81.43 cold-p95-ms	         0 cold-pages	         3.000 cold-requests	        81.43 first-ms	        15.00 hot-p50-ms	        15.00 hot-p95-ms	         0 hot-pages	         3.000 hot-requests	       136.4 recovered-p50-ms	       136.4 recovered-p95-ms	        11.00 serve-p50-ms	        11.00 serve-p95-ms	         0 ssh-dials
PASS
ok  	github.com/superquail/quailharness/internal/workbench	234.287s
```

```text
=== RUN   TestWorkbenchStartupHistoryPages
    startup_history_test.go:38: history-ms=1099.271 requests=100 pages=100 cursors=99 unique-lines=10000
--- PASS: TestWorkbenchStartupHistoryPages (6.55s)
PASS
ok  	github.com/superquail/quailharness/internal/workbench	6.713s
```
