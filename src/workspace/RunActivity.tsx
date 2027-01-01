import { memo, useEffect, useId, useState, type ReactNode } from 'react'
import { ArrowDownLeft, ArrowUpRight, BookOpen, Bot, Brain, Check, ChevronRight, CircleAlert, CircleDashed, CircleStop, Clock3, CodeXml, Ellipsis, File, Folder, ListChecks, LoaderCircle, Pencil, Search, ShieldCheck, Terminal, Wrench } from 'lucide-react'
import { Button, Collapse, Dialog, IconButton, Menu, Textarea, cn } from '@quail/ui'
import { call, isAgentTask, type Activity, type AgentTask, type Approval, type Line, type Target } from './host'
import type { Message, Part } from './types'
import { CopyText, Markdown } from './Markdown'
import { FileChangeButton } from './HostFiles'
import { segmentRowKey, splitRunSegments, userRowKey } from './timeline'

const names: Record<string, string> = {
  list_dir: '浏览目录', read_file: '读取文件', read_image: '查看图片', glob: '查找文件', grep: '搜索',
  write_file: '写入文件', edit_file: '编辑文件', apply_patch: '应用补丁', exec_command: '执行命令',
  job_list: '列出后台作业', job_output: '读取作业输出', job_input: '向作业发送输入', job_stop: '停止作业',
  agent_spawn: '委派任务', agent_wait: '等待子 Agent', agent_list: '查看子 Agent', agent_send: '发送指令',
  agent_interrupt: '停止子 Agent', agent_models: '查询模型', agent_handoff: '交接任务',
  agent_result: '提交报告', agent_progress: '发送进度', ask_user: '询问用户',
}
const roles = new Map([
  ['developer', '开发工程师'], ['code-review', '代码审阅'], ['research', '研究员'],
  ['default', '通用'], ['researcher', '研究员'], ['reviewer', '审阅员'],
])
export const agentName = (name = '') => roles.get(name) ?? name
export function agentIcon(name?: string) {
  switch (name) {
    case 'developer': return CodeXml
    case 'code-review':
    case 'reviewer': return Search
    case 'research':
    case 'researcher': return BookOpen
    default: return Bot
  }
}
export const activityStates: Record<string, string> = {
  Partial: '部分完成', CancelRequested: '正在停止', Committing: '正在保存',
  Queued: '排队中', Running: '运行中', Pending: '等待审批', StopRequested: '正在停止', Unknown: '结果未知',
  Failed: '失败', Denied: '已拒绝', Cancelled: '已取消', Stopped: '已停止', Succeeded: '已完成', Exited: '已退出',
}
const editing = new Set(['write_file', 'edit_file', 'apply_patch'])
const pretty = (v: unknown) => typeof v === 'string' ? v : JSON.stringify(v, null, 2)
const object = (v: unknown): Record<string, unknown> => v && typeof v === 'object' && !Array.isArray(v) ? v as Record<string, unknown> : {}
const string = (v: unknown) => typeof v === 'string' ? v : ''
const inProgress = (item: Activity) => ['Queued', 'Running', 'StopRequested', 'Pending'].includes(item.state ?? '')
function toolStatus(item: Activity) {
  const command = item.name === 'exec_command' || item.name === 'job_output'
  const result = command ? object(item.result) : {}
  const exitCode = item.exitCode ?? (typeof result.exit_code === 'number' ? result.exit_code : undefined)
  let issue = ''
  if (result.timed_out === true) issue = '已超时'
  else if (command && (item.state === 'Stopped' || result.state === 'Stopped')) issue = '已停止'
  else if (result.state === 'Failed' || result.state === 'Cancelled') issue = activityStates[result.state]
  else if (item.error && !exitCode && (!item.state || item.state === 'Succeeded' || item.state === 'Exited')) issue = '失败'
  const failed = !!item.error || !!issue || !!exitCode || ['Failed', 'Unknown', 'Denied'].includes(item.state ?? '')
  return { exitCode, issue, failed, stderr: failed ? string(result.stderr) : '' }
}

// A missing snapshot limits undo without changing the command's own exit status.
function checkpointNote(item: Activity) {
  if (item.name !== 'exec_command' && !item.name?.startsWith('job_')) return ''
  if (item.untrackedService) return '长期后台服务的文件改动归属不确定，请在撤销前核对。'
  const result = object(item.result)
  if (item.checkpoint_disabled || result.checkpoint_disabled === true) return '自动快照已关闭，无法通过快照撤销本次改动。'
  if (item.checkpoint_error || string(result.checkpoint_error)) return '快照未完成，无法完整撤销本次改动。'
  const skipped = item.checkpoint_skipped ?? result.checkpoint_skipped
  if (typeof skipped === 'number' && skipped > 0) return '快照跳过了 ' + skipped + ' 个文件，这些文件的改动无法通过快照撤销。'
  return ''
}

export function describe(item: Activity) {
  const args = object(item.args)
  const name = item.name ?? ''
  const command = Array.isArray(args.argv) ? args.argv.map(v => /\s/.test(String(v)) ? JSON.stringify(v) : String(v)).join(' ') : string(args.command)
  const path = string(args.path) || string(args.root) || Object.keys(object(args.baselines))[0]
  const target = command || string(args.pattern) || path || string(args.task) || string(args.role) || (name === 'list_dir' ? '.' : '')
  const label = item.jobID ? '后台命令' : names[name] || name
  const icon = editing.has(name) ? Pencil : name === 'list_dir' ? Folder : name === 'exec_command' || name.startsWith('job_')
    ? Terminal : name === 'grep' || name === 'glob' ? Search : name.startsWith('agent_') ? Bot : name.startsWith('read_') ? File : Wrench
  return { path, label, target, icon }
}

type FileGrant = { id: string; path: string }

function FilePermissions({ target, close }: { target: Target; close: () => void }) {
  const [grants, setGrants] = useState<FileGrant[]>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    const abort = new AbortController()
    void call<{ grants: FileGrant[] }>('fileReadGrants', target, abort.signal)
      .then(data => { if (!abort.signal.aborted) setGrants(data.grants) })
      .catch(() => { if (!abort.signal.aborted) setError('无法读取本会话的文件授权。') })
    return () => abort.abort()
  }, [target])
  async function revoke(itemID: string) {
    setBusy(true)
    setError('')
    try {
      const data = await call<{ grants: FileGrant[] }>('revokeFileRead', { ...target, itemID, decision: 'confirm' })
      setGrants(data.grants)
    } catch {
      setError('撤销失败，请重新打开后检查。')
    } finally {
      setBusy(false)
    }
  }
  return <Dialog title="本会话的文件授权" onClose={close}>
    {error && <p className="text-negative" role="alert">{error}</p>}
    {!grants && !error && <p>正在读取…</p>}
    {grants?.length === 0 && <p className="text-sm text-muted">没有已授权的区外文件。</p>}
    {grants && grants.length > 0 && <>
      <p className="mb-2 text-sm text-muted">仅允许读取。撤销后再次访问需要确认，已发送的内容无法收回。</p>
      <ul>{grants.map(g => <li key={g.id} className="flex items-center gap-3 py-2">
        <code dir="ltr" className="min-w-0 flex-1 text-xs wrap-anywhere">{g.path}</code>
        <Button size="sm" disabled={busy} onClick={() => void revoke(g.id)}>撤销</Button>
      </li>)}</ul>
    </>}
  </Dialog>
}

export function PageMenu({ target, openWorkspace }: {
  target?: Target; openWorkspace?: () => void
}) {
  const [files, setFiles] = useState(false)
  const items = [
    ...(openWorkspace ? [{ label: '打开工作区', value: 'workspace', onSelect: openWorkspace }] : []),
    ...(target ? [{ label: '本会话的文件授权', value: 'grants', onSelect: () => setFiles(true) }] : []),
  ]
  if (!items.length) return null
  return <>
    <Menu label="更多页面" size="icon" className="size-7 rounded-md text-muted" items={items}>
      <Ellipsis size={16} />
    </Menu>
    {files && target && <FilePermissions key={target.sessionID} target={target} close={() => setFiles(false)} />}
  </>
}

const agentStatusIcons: Record<string, typeof Bot> = {
  Running: LoaderCircle, CancelRequested: LoaderCircle, Committing: LoaderCircle,
  Queued: Clock3, Pending: Clock3, Succeeded: Check, Partial: CircleDashed,
  Cancelled: CircleStop, Stopped: CircleStop, Failed: CircleAlert, Denied: CircleAlert,
}
export const agentStateName = (state = '') => state === 'Cancelled' ? '已停止' : activityStates[state] ?? '状态未知'

export function AgentStatus({ state = '', compact = false }: { state?: string; compact?: boolean }) {
  const Icon = agentStatusIcons[state] ?? CircleAlert
  const tone = state === 'Succeeded' ? 'text-positive' : state === 'Failed' || state === 'Denied' ? 'text-negative'
    : state === 'Running' ? 'text-ink' : 'text-muted'
  return <span className={cn('inline-flex shrink-0 items-center gap-1.5 text-xs font-normal', tone)}>
    <Icon aria-hidden size={14} className={Icon === LoaderCircle ? 'motion-safe:animate-spin' : undefined} />
    <span className={compact ? 'sr-only' : undefined}>{agentStateName(state)}</span>
  </span>
}

function relativeStart(start: number) {
  const minutes = Math.floor((Date.now() - start) / 60000)
  if (minutes < 1) return '刚刚'
  if (minutes < 60) return minutes + ' 分钟前'
  if (minutes < 1440) return Math.floor(minutes / 60) + ' 小时前'
  return Math.floor(minutes / 1440) + ' 天前'
}

export function AgentTaskRow({ item, open, openAside }: { item: AgentTask; open: () => void; openAside?: () => void }) {
  const { started, calls } = item.agent
  const reason = item.agent.messages?.find(line => line.sender === 'failure')?.text
  const [focused, setFocused] = useState(false)
  const start = Date.parse(started ?? '')
  const role = agentName(item.name) || '子 Agent'
  const meta = [role, agentStateName(item.state),
    Number.isFinite(start) && new Date(start).toLocaleString('zh-CN') + ' 开始',
    calls != null && calls + ' 次模型调用'].filter(Boolean).join(' · ')
  return <div className="relative -mx-2 flex items-center rounded-md hover:bg-sidebar">
    <Button variant="ghost" onClick={open} title={[item.summary, meta, reason].filter(Boolean).join('\n')}
      onFocus={e => setFocused(e.currentTarget.matches(':focus-visible'))} onBlur={() => setFocused(false)}
      className="h-7 flex-1 gap-2 px-2 text-left text-[13px]">
      <AgentStatus state={item.state} compact />
      <span className="min-w-0 flex-1 truncate">{item.summary || role}</span>
      {item.state === 'Running' && Number.isFinite(start) ? <time dateTime={started} className="shrink-0 text-xs text-muted tabular-nums">{relativeStart(start)}</time>
        : <span aria-hidden className={cn('shrink-0 text-xs', item.state === 'Failed' ? 'text-negative' : 'text-muted')}>{agentStateName(item.state)}</span>}
      {reason && <span className="sr-only">{reason}</span>}
    </Button>
    {focused && reason && <span role="tooltip" className="absolute top-full left-2 z-10 rounded-md border border-line bg-white p-2 text-xs shadow-sm">{reason}</span>}
    {openAside && <IconButton label={'在侧栏打开 ' + (item.summary || role)} onClick={openAside}
      className="size-7 text-muted hover:text-ink"><ChevronRight size={15} /></IconButton>}
  </div>
}

function Result({ item, stderr }: { item: Activity; stderr: string }) {
  const args = object(item.args)
  const r = object(item.result)
  const list = Array.isArray(r.items) ? r.items : undefined
  const edit = item.name === 'edit_file' && Array.isArray(args.edits) ? args.edits : []
  const patch = string(args.patch) || string(args.content)
  const merged = string(r.output)
  const stdout = string(r.stdout)
  const output = (stderr && stdout) || (merged === stderr ? '' : merged) || stdout || string(r.content) || (list ? list.map(value => {
    const row = object(value)
    if (!row.path) return pretty(value)
    return string(row.path) + (row.directory ? '/' : '') + (row.line ? ':' + row.line + '  ' + string(row.content) : '')
  }).join('\n') || '无匹配项' : '')
  const preview = output || patch
  const raw = [item.args, item.result].filter(v => v != null).map(pretty).join('\n')
  return <>
    {item.error && <div className="text-negative">{item.error}</div>}
    {stderr && <pre aria-label="标准错误" className="max-h-36 overflow-auto whitespace-pre-wrap wrap-anywhere text-negative">{stderr}</pre>}
    {item.name === 'exec_command' && describe(item).target && <code className="font-medium text-ink">$ {describe(item).target}</code>}
    {!!edit.length && <div className="max-h-64 overflow-auto font-mono">
      {edit.map((v, i) => <div key={i}>
        <pre className="bg-diff-remove px-2 whitespace-pre-wrap wrap-anywhere">− {string(object(v).old)}</pre>
        <pre className="bg-diff-add px-2 whitespace-pre-wrap wrap-anywhere">+ {string(object(v).new)}</pre>
      </div>)}
    </div>}
    {preview && <pre className="max-h-64 overflow-auto whitespace-pre-wrap wrap-anywhere">{preview}</pre>}
    {raw && <details>
      <summary className="w-fit cursor-pointer text-muted">调用详情</summary>
      <pre className="mt-1 max-h-60 overflow-auto whitespace-pre-wrap wrap-anywhere">{raw}</pre>
    </details>}
    {item.truncated && <span className="text-muted">仅展示部分内容</span>}
  </>
}

function ToolRow({ item, group, gitWorkspace }: { item: Activity; group?: number; gitWorkspace?: string }) {
  const [open, setOpen] = useState(false)
  const { label, target, path, icon: Icon } = describe(item)
  const result = object(item.result)
  const note = checkpointNote(item)
  const { exitCode, issue, failed: isFailed, stderr } = toolStatus(item)
  const showSandboxHint = (item.name === 'exec_command' || item.name?.startsWith('job_'))
    && typeof exitCode === 'number' && exitCode !== 0 && (item.sandbox_hint === true || !!string(result.sandbox_hint))
  const meta = isFailed || inProgress(item) || item.jobID ? activityStates[item.state ?? ''] || item.state
    : Array.isArray(result.items) ? result.items.length + ' 项'
      : item.name === 'read_file' && typeof result.start === 'number' && typeof result.end === 'number' ? (result.end - result.start + 1) + ' 行'
        : typeof result.duration_ms === 'number' ? (result.duration_ms / 1000).toFixed(1) + ' 秒' : ''
  const Status = isFailed ? CircleAlert : item.state === 'Queued' ? Clock3 : inProgress(item) ? LoaderCircle : Check
  const outcome = [issue, exitCode != null && '退出码 ' + exitCode].filter(Boolean).join(' · ')
  return <div className="min-w-0">
    <Button data-action="step" data-tool={item.name} variant="ghost" size="sm" aria-expanded={open} onClick={() => setOpen(!open)}
      title={label + ' ' + target} className="h-auto min-h-8 w-full justify-start gap-2 rounded-md px-1 text-left font-normal">
      <ChevronRight className={cn('text-muted transition-transform motion-reduce:transition-none', open && 'rotate-90')} size={13} />
      <Icon size={14} className="shrink-0 text-muted" />
      <span className="truncate">{label}{' '}{target}</span>
      {group && <span className="shrink-0 text-xs text-muted">并行组 {group}</span>}
      <span className={cn('ml-auto flex shrink-0 items-center gap-1 text-xs tabular-nums', isFailed ? 'text-negative' : 'text-muted')}>
        {outcome || meta}
        <Status size={12} className={cn(Status === LoaderCircle && 'motion-safe:animate-spin')} />
      </span>
    </Button>
    {showSandboxHint && <p className="my-1 ml-5 text-xs leading-relaxed text-muted">
      若因沙箱限制失败，请先核对命令已产生的影响，再申请单次沙箱外执行审批。
    </p>}
    {note && <div className="my-1 ml-5 flex items-start gap-1.5 text-xs leading-relaxed text-muted">
      <CircleAlert aria-hidden size={13} className="mt-0.5 shrink-0" />{note}
    </div>}
    <Collapse open={open}>
      <div className="my-1 ml-5 grid min-w-0 grid-cols-1 gap-2 rounded-md bg-neutral-50 px-3 py-2 text-xs leading-relaxed wrap-anywhere">
        <div className="flex items-center justify-between gap-1">
          <code className="text-muted">{item.name}</code>
          <div className="ml-auto flex items-center gap-1">
          {item.result != null && <CopyText label="复制工具结果" text={string(result.output) || string(result.content) || pretty(item.result)} />}
          {path && editing.has(item.name ?? '') && gitWorkspace && !isFailed && !inProgress(item) &&
            <FileChangeButton workspaceID={gitWorkspace} path={path} />}
          </div>
        </div>
        <Result item={item} stderr={stderr} />
      </div>
    </Collapse>
  </div>
}

export function ActivitySection({ kind, open, toggle, meta, children, thinking }: {
  kind: 'steps' | 'summary'; thinking?: boolean; open: boolean; toggle: () => void; meta?: ReactNode; children: ReactNode
}) {
  const id = useId()
  const Icon = kind === 'steps' ? ListChecks : Brain
  return <div className="min-w-0">
    <Button variant="ghost" size="sm" data-action={kind} aria-expanded={open} aria-controls={id}
      className="max-w-full justify-start gap-2 px-1 font-normal text-muted" onClick={toggle}>
      <Icon size={15} className="shrink-0" />
      <span>{kind === 'steps' ? '操作过程' : thinking ? '思考' : '思考摘要'}</span>
      <ChevronRight size={13} className={cn('shrink-0 transition-transform motion-reduce:transition-none', open && 'rotate-90')} />
      {meta}
    </Button>
    <div id={id} className="px-[3px]">
      <Collapse open={open} keepMounted>
        <div className="my-1 ml-2 min-w-0 border-l border-line pl-3">{children}</div>
      </Collapse>
    </div>
  </div>
}

function Summary({ item, live, target }: { item: Activity; live?: boolean; target?: Target }) {
  const [open, setOpen] = useState<boolean>()
  const [full, setFull] = useState<string>()
  const [error, setError] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const show = open ?? !!live
  const { runID, turnID, reasoningKind } = item
  const { workspaceID, sessionID } = target ?? {}
  const pending = show && item.summaryTruncated && full === undefined
  useEffect(() => {
    if (!pending || !workspaceID || !sessionID || !runID || !turnID) return
    const controller = new AbortController()
    setError(false)
    void call<{ text: string; reasoningKind: string }>('reasoningDetail',
      { workspaceID, sessionID, runID, turnID }, controller.signal).then(detail => {
      if (controller.signal.aborted) return
      if (!detail.text || detail.reasoningKind !== (reasoningKind ?? '')) {
        setError(true)
        return
      }
      setFull(detail.text)
    }).catch(() => { if (!controller.signal.aborted) setError(true) })
    return () => controller.abort()
  }, [pending, workspaceID, sessionID, runID, turnID, reasoningKind, attempt])
  return <ActivitySection kind="summary" thinking={reasoningKind === 'thinking'} open={show} toggle={() => setOpen(!show)}>
    {show && <div className="pl-1 text-[.94em] text-muted">
      <Markdown text={(item.summaryTruncated ? full : undefined) ?? item.summary ?? ''} />
      {pending && (error
        ? <Button variant="ghost" size="sm" onClick={() => setAttempt(n => n + 1)}>重新加载全文</Button>
        : <span role="status" className="text-xs">正在加载全文…</span>)}
    </div>}
  </ActivitySection>
}

function ToolBatch({ tools, groups, gitWorkspace }: {
  tools: Activity[]; groups: Map<string, number>; gitWorkspace?: string
}) {
  // Mount a batch on first expansion, then preserve the user's open tool details.
  const [open, setOpen] = useState<boolean>()
  const row = (item: Activity) => <ToolRow key={item.id} item={item} gitWorkspace={gitWorkspace}
    group={item.parallelGroup ? groups.get(item.parallelGroup) : undefined} />
  if (tools.length === 1) return row(tools[0])
  const errors = tools.filter(item => toolStatus(item).failed).length
  const running = tools.find(inProgress)
  return <ActivitySection kind="steps" open={!!open} toggle={() => setOpen(!open)} meta={<>
    <span className="shrink-0 tabular-nums">{tools.length} 步</span>
    {!!errors && <span className="shrink-0 text-negative">{errors} 项异常</span>}
    {!open && running && <span className="truncate">{describe(running).label} · {activityStates[running.state!]}</span>}
  </>}>
    {open !== undefined && tools.map(row)}
  </ActivitySection>
}

function Exchange({ item, open }: { item: Activity; open?: (id: string) => void }) {
  const [expanded, setExpanded] = useState(false)
  const { direction, taskID, summary = '' } = item
  const incoming = direction === 'child' || direction === 'result' || direction === 'failure'
  const Icon = incoming ? ArrowDownLeft : ArrowUpRight
  const long = summary.length > 180 || summary.split('\n').length > 3
  const label = (direction === 'delegate' ? '委派给 ' : incoming ? '' : '发送给 ') + (agentName(item.name) || '主 Agent')
  return <div className="flex min-w-0 items-start gap-2 px-1 py-1 text-[.94em]">
    <Icon aria-hidden size={15} className="mt-1 shrink-0 text-muted" />
    <div className="min-w-0">
      <button type="button" disabled={!taskID || !open} onClick={() => taskID && open?.(taskID)} className="text-left font-medium text-ink enabled:hover:underline">{label}</button>
      {item.state && <span className="ml-2 text-xs text-muted">{agentStateName(item.state)}</span>}
      <p className={cn('whitespace-pre-wrap wrap-anywhere text-muted', direction === 'failure' && 'text-negative', long && !expanded && 'line-clamp-3')}>{summary}</p>
      {long && <button type="button" aria-expanded={expanded} className="text-xs text-muted hover:text-ink" onClick={() => setExpanded(!expanded)}>{expanded ? '收起' : '展开全文'}</button>}
    </div>
  </div>
}

export const ActivityBlock = memo(function ActivityBlock({ part, openAgent }: { part: Extract<Part, { t: 'activity' }>; openAgent?: (id: string) => void }) {
  // Preserve first-occurrence order. Parallel labels span the run, but only
  // adjacent calls from one model turn share a disclosure control.
  const groups = new Map<string, number>()
  const blocks: ReactNode[] = []
  const { items } = part
  for (let i = 0; i < items.length; i++) {
    const item = items[i]
    const key = JSON.stringify([item.runID, item.kind, item.turnID || item.id])
    if (item.kind === 'exchange') {
      blocks.push(<Exchange key={key} item={item} open={openAgent} />)
    } else if (item.kind === 'summary') {
      const live = part.live && i === items.length - 1
      blocks.push(<Summary key={key} item={item} target={part.target} live={live} />)
    } else if (item.kind === 'text' && item.summary?.trim()) {
      blocks.push(<Markdown key={key} text={item.summary} />)
    } else if (item.kind === 'tool') {
      const batch = [item]
      while (items[i + 1]?.kind === 'tool' && items[i + 1].turnID === item.turnID && items[i + 1].taskID === item.taskID) {
        batch.push(items[++i])
      }
      for (const { parallelGroup } of batch) {
        if (parallelGroup && !groups.has(parallelGroup)) groups.set(parallelGroup, groups.size + 1)
      }
      blocks.push(<ToolBatch key={item.id} tools={batch} groups={groups} gitWorkspace={part.git ? part.target?.workspaceID : undefined} />)
    }
  }
  return <div className="grid min-w-0 grid-cols-1 gap-1 [&>.qh-markdown]:my-2">
    {blocks}
    {part.failureReason && <div role="alert" className="flex items-start gap-2 px-1 py-1 text-sm wrap-anywhere text-negative">
      <CircleAlert size={15} className="mt-0.5 shrink-0" />
      <span>{!/^(超时（|结果未知)/.test(part.failureReason) && '运行失败 · '}{part.failureReason}</span>
    </div>}
  </div>
})

type RunActivity = { runID: string; state: string; childConversation?: boolean; activity?: Activity[]; failureReason?: string }

// Project one side of a delegation in event order. Successful tool receipts
// carry the same payload and are replaced by the accepted message.
export function exchanges(child: AgentTask): Activity[] {
  const { taskID, runID, name, seq, summary } = child
  const items: Activity[] = [{ id: taskID, taskID, runID, name, seq, summary, kind: 'exchange', direction: 'delegate' }]
  for (const line of child.agent.messages ?? []) {
    const { id, sender, seq, text } = line
    if (sender !== 'parent' && sender !== 'child' && sender !== 'result' && sender !== 'failure') continue
    items.push({ id, runID, taskID, name, seq, kind: 'exchange', direction: sender, summary: text,
      state: sender === 'result' || sender === 'failure' ? child.state : undefined })
  }
  return items
}

export function visibleTool(item: Activity) {
  return item.kind === 'tool' && (item.state !== 'Succeeded' || !['agent_send', 'agent_spawn', 'agent_progress', 'agent_result'].includes(item.name ?? ''))
}

export function mergeActivity(messages: Message[], lines: Line[], run: RunActivity | undefined, live: boolean, git: boolean, target?: Target) {
  const groups = new Map<string, Activity[]>()
  const agents = new Set(run?.activity?.filter(isAgentTask).map(a => a.taskID))
  for (const item of run?.activity ?? []) {
    // A user-initiated continuation has no parent delegation or main reply.
    if (run?.childConversation && item.runID === run.runID) continue
    if (isAgentTask(item) && !agents.has(item.agent.parentID)) {
      if (!groups.has(item.runID)) groups.set(item.runID, [])
      groups.get(item.runID)!.push(...exchanges(item))
      continue
    }
    if (item.kind === 'task' || (item.taskID && agents.has(item.taskID)) || (item.kind === 'tool' && !visibleTool(item))) continue
    if (!groups.has(item.runID)) groups.set(item.runID, [])
    groups.get(item.runID)!.push(item)
  }
  for (const items of groups.values()) {
    if (items.some(item => item.kind === 'exchange')) items.sort((a, b) => (a.seq ?? Infinity) - (b.seq ?? Infinity))
  }
  let failureReason = run?.state === 'Failed' ? run.failureReason : undefined

  // Runs with user line seq (or a local pending append boundary) render activity
  // in per-utterance segments. Lines without a boundary stay in a single block.
  const usersByRun = new Map<string, number[]>()
  const assistantsByRun = new Map<string, number[]>()
  const failuresByRun = new Map<string, number[]>()
  for (const [i, line] of lines.entries()) {
    if (!line.runID) continue
    const bucket = line.role === 'user' ? usersByRun : line.role === 'assistant' ? assistantsByRun : line.role === 'failure' ? failuresByRun : undefined
    if (!bucket) continue
    if (!bucket.has(line.runID)) bucket.set(line.runID, [])
    bucket.get(line.runID)!.push(i)
  }
  const blocks = new Map<number, Message[]>()
  const consumed = new Set<number>()
  for (const [rid, userIdxs] of usersByRun) {
    if (!userIdxs.some(i => typeof lines[i].seq === 'number' || lines[i].pending)) continue
    const assistantIdxs = assistantsByRun.get(rid) ?? []
    const failureIdxs = failuresByRun.get(rid) ?? []
    for (const idx of userIdxs) consumed.add(idx)
    for (const idx of assistantIdxs) consumed.add(idx)
    for (const idx of failureIdxs) consumed.add(idx)
    const items = groups.get(rid) ?? []
    groups.delete(rid)
    const segments = splitRunSegments(lines, userIdxs, items)
    let runFailure = rid === run?.runID ? failureReason : undefined
    if (rid === run?.runID) failureReason = undefined
    const block: Message[] = []
    for (let k = 0; k < userIdxs.length; k++) {
      const idx = userIdxs[k]
      const line = lines[idx]
      block.push({ ...messages[idx], key: userRowKey(line, rid, idx) })
      if (!segments[k].length) continue
      const part: Extract<Part, { t: 'activity' }> = {
        t: 'activity', items: segments[k], live: k === userIdxs.length - 1 && rid === run?.runID ? live : false, git, target,
      }
      block.push({ role: 'bot', time: '', key: segmentRowKey(line, rid, idx), parts: [part] })
    }
    for (const [n, ai] of assistantIdxs.entries()) {
      const line = lines[ai]
      const parts = messages[ai].parts.slice()
      if (line.reasoningSummary) {
        parts.unshift({ t: 'activity', items: [{ id: 'bot', runID: '', kind: 'summary', summary: line.reasoningSummary, reasoningKind: line.reasoningKind }], live: line.live, git, target })
      }
      block.push({ ...messages[ai], parts, key: line.lineID ?? `assistant:${rid}:${line.turnID || n}` })
    }
    for (const [n, fi] of failureIdxs.entries()) {
      const reason = lines[fi].text || runFailure
      runFailure = undefined
      if (!reason) continue
      block.push({ ...messages[fi], key: lines[fi].lineID ?? `failure:${rid}:${n}`, parts: [{ t: 'activity', items: [], git, target, failureReason: reason }] })
    }
    // Always land an unconsumed failure after the last utterance, never inside
    // an earlier user's segment just because the last segment had no activity.
    if (runFailure) {
      block.push({ role: 'bot', time: '', key: `failure:${rid}`, parts: [{ t: 'activity', items: [], live: rid === run?.runID ? live : false, git, target, failureReason: runFailure }] })
    }
    blocks.set(userIdxs[0], block)
  }

  const out: Message[] = []
  for (const [i, line] of lines.entries()) {
    const emitted = blocks.get(i)
    if (emitted) out.push(...emitted)
    if (consumed.has(i)) continue
    if (line.role !== 'assistant' && line.role !== 'failure') {
      out.push(messages[i])
      continue
    }
    const items = groups.get(line.runID ?? '') ?? []
    if (line.role === 'failure') {
      messages[i].parts = [{ t: 'activity', items, git, target, failureReason: line.text }]
      if (line.runID === run?.runID) failureReason = undefined
    } else {
      if (line.reasoningSummary) items.unshift({ id: 'bot', runID: '', kind: 'summary', summary: line.reasoningSummary, reasoningKind: line.reasoningKind })
      if (items.length) messages[i].parts.unshift({ t: 'activity', items, live: line.live, git, target })
    }
    groups.delete(line.runID ?? '')
    out.push(messages[i])
  }
  const items = groups.get(run?.runID ?? '') ?? []
  // The pending user row can disappear on completion while its tools remain.
  if (items.length || failureReason) out.push({ role: 'bot', time: '', key: `activity:run:${run?.runID}`,
    parts: [{ t: 'activity', items, live, git, target, failureReason }] })
  messages.splice(0, messages.length, ...out)
}

// A private run has no parent inbox. Keep answers separate from its host
// session's outbox, attachments and references, even while changing panes.
export function ChildQuestion({ item, disabled, sendOnEnter, answer }: {
  item: Activity; disabled: boolean; sendOnEnter: boolean; answer: (text: string) => void
}) {
  const [text, setText] = useState('')
  const args = object(item.args)
  const question = string(args.question)
  const choices = Array.isArray(args.choices) ? args.choices.map(string).filter(Boolean) : []
  return <form aria-label="子 Agent 提问" className="mx-auto mb-3 grid w-[calc(100%-32px)] max-w-[760px] gap-2 rounded-lg border border-line p-3 text-sm"
    onSubmit={event => {
      event.preventDefault()
      if (!disabled && question && text.trim()) answer(text)
    }}>
    <div role="status" className="max-h-[25vh] overflow-auto whitespace-pre-wrap wrap-anywhere">{question || '无法读取子 Agent 的问题'}</div>
    {!!choices.length && <div className="flex max-h-24 flex-wrap gap-1 overflow-auto">
      {choices.map((choice, i) => <Button key={i} type="button" size="sm" variant="outline" disabled={disabled}
        className="h-auto whitespace-normal wrap-anywhere" onClick={() => setText(choice)}>{choice}</Button>)}
    </div>}
    <div className="flex items-end gap-2">
      <Textarea aria-label="回答子 Agent" rows={2} className="min-w-0 flex-1" value={text} disabled={disabled || !question}
        onChange={e => setText(e.target.value)} onKeyDown={e => {
          if (e.key !== 'Enter' || e.nativeEvent.isComposing || e.shiftKey || !(sendOnEnter || e.ctrlKey || e.metaKey)) return
          e.preventDefault()
          e.currentTarget.form?.requestSubmit()
        }} />
      <Button type="submit" size="sm" variant="primary" disabled={disabled || !question || !text.trim()}>回答</Button>
    </div>
  </form>
}

export function ApprovalCard({ info, disabled, decide }: {
  info?: Approval; disabled: boolean; decide: (decision: 'deny' | 'allow_once' | 'allow_session_read') => void
}) {
  const deadline = info?.expiresAt ? Date.parse(info.expiresAt) : 0
  const [clock, setClock] = useState(Date.now)
  useEffect(() => {
    if (!deadline) return
    const id = window.setInterval(() => setClock(Date.now()), 250)
    return () => window.clearInterval(id)
  }, [deadline])
  const expired = !!deadline && clock >= deadline
  const remaining = deadline && !expired ? '（' + Math.ceil((deadline - clock) / 1000) + ' 秒）' : ''
  if (expired) return <p className="mx-auto py-3 text-sm text-muted" role="status">审批已超时，操作未执行。</p>
  if (info?.externalRead) return <Dialog open title="允许读取工作区外的文件？" closeLabel="拒绝" onClose={() => { if (!disabled) decide('deny') }}
    footer={<div className="flex flex-wrap justify-end gap-2">
      <Button data-autofocus size="sm" disabled={disabled} onClick={() => decide('deny')}>拒绝{remaining}</Button>
      <Button size="sm" variant="outline" disabled={disabled} onClick={() => decide('allow_once')}>仅允许这一次</Button>
      <Button size="sm" variant="primary" disabled={disabled} onClick={() => decide('allow_session_read')}>本会话允许读取此文件</Button>
    </div>}>
    <code dir="ltr" className="block rounded-md bg-neutral-50 p-3 text-xs wrap-anywhere">{info.paths?.[0]}</code>
    {info.risk && <p className="my-3 text-sm wrap-anywhere">{info.risk}</p>}
    <p className="text-xs leading-relaxed text-muted">内容将发送给模型。会话授权在重启后保留，可在标题栏的「更多页面」中撤销。</p>
  </Dialog>
  const detail = info && [info.command, info.args !== info.command && info.args, info.paths?.join('\n'), info.diff, info.recipient].filter(Boolean).join('\n')
  return <section aria-label="待审批" className="mx-auto mb-2 w-[calc(100%-32px)] max-w-[760px] rounded-lg border border-line p-3 text-sm">
    <div className="flex items-center gap-2 font-medium"><ShieldCheck size={16} />{info ? names[info.purpose] || info.purpose : '正在读取审批请求'}</div>
    {info && <div className="my-2 max-h-[25vh] overflow-auto text-xs leading-relaxed wrap-anywhere">
      {info.escalated && <div className="font-medium text-negative">本次命令将在沙箱外执行，可访问工作区外的文件。</div>}
      {info.risk && <div>{info.risk}</div>}
      {info.applicant && <div className="text-muted">申请者　{info.applicant}</div>}
      {(info.root || info.node) && <div className="text-muted">执行位置　{[info.node, info.root].filter(Boolean).join(' · ')}</div>}
      {detail && <pre dir="ltr" className="mt-2 rounded-md bg-neutral-50 p-2 whitespace-pre-wrap wrap-anywhere">{detail}</pre>}
    </div>}
    <div className="flex justify-end gap-2">
      <Button size="sm" disabled={disabled || !info} onClick={() => decide('deny')}>拒绝{remaining}</Button>
      <Button size="sm" variant="primary" disabled={disabled || !info} onClick={() => decide('allow_once')}>允许一次</Button>
    </div>
  </section>
}
