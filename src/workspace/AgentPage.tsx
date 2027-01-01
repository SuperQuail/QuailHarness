import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { ArrowLeft, Bot, ChevronDown, Maximize2, Square } from 'lucide-react'
import { Button, IconButton, Select, cn } from '@quail/ui'
import { useConfirmation } from '../Confirmations'
import type { PublicConfig } from '../lib/preferences'
import { agentActive, call, HostError, key, type Activity, type AgentLine, type AgentTask, type Run, type Target } from './host'
import { Conversation, type ScrollPositions } from './Conversation'
import { Composer } from './Composer'
import type { Message, WorkspaceSession } from './types'
import { AgentStatus, agentName, agentStateName, exchanges, visibleTool } from './RunActivity'
import { useAgentDetail, type AgentDetail } from './useAgentDetail'

type Action = 'stop' | 'send'
type Receipt = { state: string; runID?: string; taskID?: string }
const sections = [
  ['changes', '变更'], ['evidence', '依据'], ['ran', '已验证'], ['notRun', '未验证'],
  ['questions', '待确认'], ['blockers', '阻碍'],
] as const
const startedAt = new Intl.DateTimeFormat('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' })
type Props = {
  target: Target
  run: Run & { taskID?: string }
  agents: AgentTask[]
  activity: Activity[]
  selection?: { taskID?: string; aside?: boolean }
  select: (taskID?: string, aside?: boolean) => void
  dock: HTMLDivElement | null
  closeDock: () => void
  readonly: boolean
  config: PublicConfig
  sessionVersion?: number
  sync: (taskID: string, receipt?: Receipt) => Promise<void>
}

export function AgentSwitcher({ item, agents, select }: { item: AgentTask; agents: AgentTask[]; select: (id: string) => void }) {
  const siblings = agents.filter(a => a.runID === item.runID && a.agent.parentID === item.agent.parentID)
  const title = item.summary || agentName(item.name) || '子 Agent'
  if (siblings.length < 2) return <span className="truncate px-1 text-sm text-ink" title={title}>{title}</span>
  return <Select.Root label="切换子 Agent" variant="ghost" title={title} value={item.taskID} onValueChange={select}
    className="max-w-[244px] shrink px-1 text-sm" panelClassName="w-[min(360px,calc(100vw-32px))]">
    <Select.Trigger><span className="truncate">{title}</span><ChevronDown size={14} /></Select.Trigger>
    <Select.Content>
      {siblings.map(child => <Select.Item key={child.taskID} value={child.taskID} textValue={child.summary}>
        <AgentStatus state={child.state} compact />
        <span className="min-w-0 text-left">
          <span className="line-clamp-2 whitespace-normal wrap-anywhere">{child.summary || agentName(child.name) || '子 Agent'}</span>
          <span className="block truncate text-xs text-muted">{agentName(child.name)}</span>
        </span>
      </Select.Item>)}
    </Select.Content>
  </Select.Root>
}

function conversation(item: AgentTask, detail: AgentDetail | undefined, tools: Activity[], parent: string | undefined, preview?: AgentLine) {
  const { taskID, runID, agent } = item
  const fromParent = '来自' + (agentName(parent) || '主 Agent')
  const goal = [detail?.goal || item.summary, ...detail?.criteria ?? []].filter(Boolean).join('\n')
  const messages: Message[] = [{ role: 'user', time: '', key: taskID, sender: fromParent, senderTask: agent.parentID, parts: [{ t: 'p', text: goal }] }]
  const events: (Activity | AgentLine)[] = [...tools, ...detail?.messages ?? []]
  if (preview && !detail?.messages?.some(line => line.sender === 'summary' && line.turnID === preview.turnID)) events.push(preview)
  const seen = new Set<string>()
  for (const line of events.sort((a, b) => (a.seq ?? Infinity) - (b.seq ?? Infinity))) {
    if (seen.has(line.id)) continue
    seen.add(line.id)
    if ('sender' in line && (line.sender === 'user' || line.sender === 'parent')) {
      messages.push({ role: 'user', key: line.id, time: '', sender: line.sender === 'user' ? '来自用户' : fromParent,
        senderTask: line.sender === 'parent' ? agent.parentID : undefined, parts: [{ t: 'p', text: line.text }] })
      continue
    }
    const last = messages.at(-1)!
    const part = last.role === 'bot' && last.parts[0]
    const activity: Activity = 'sender' in line ? {
      id: line.id, runID, turnID: line.turnID, taskID: line.sender === 'child' ? agent.parentID : taskID, summary: line.text, name: parent,
      kind: line.sender === 'summary' || line.sender === 'text' ? line.sender : 'exchange',
      reasoningKind: line.reasoningKind, direction: 'progress',
    } : line
    if (part && part.t === 'activity') part.items.push(activity)
    else messages.push({ role: 'bot', key: activity.turnID && activity.kind === 'summary' ? 'summary/' + activity.turnID : line.id,
      time: '', parts: [{ t: 'activity', items: [activity] }] })
  }
  const failure = agent.messages?.find(line => line.sender === 'failure')
  const report = detail?.report
  if (failure || item.state === 'Failed' || item.state === 'Cancelled') {
    const reason = failure?.text || (item.state === 'Failed' ? '子任务执行失败' : '已停止')
    messages.push({ role: 'bot', time: '', key: 'failure', parts: [{ t: 'p', text: reason }] })
  } else if (report) {
    const text = [report.conclusion, ...sections.map(([field, label]) => {
      const lines = report[field]
      return lines?.length ? `**${label}**\n` + lines.map(line => `- ${line}`).join('\n') : ''
    })].filter(Boolean).join('\n\n')
    if (text) messages.push({ role: 'bot', time: '', key: 'report', parts: [{ t: 'p', text }] })
  }
  const tail = messages.at(-1)?.parts[0]
  if (tail?.t === 'activity') tail.live = !!preview && !report && tail.items.at(-1)?.id === preview.id
  return messages
}

type RowProps = Omit<Props, 'activity'> & {
  item: AgentTask
  tools: Activity[]
  parent?: string
  descendants: number
}

function AgentRow({ target, run, item, agents, tools, parent, descendants, readonly, selection, select, dock, closeDock, config, sessionVersion, sync }: RowProps) {
  const ask = useConfirmation()
  const body = useRef<HTMLElement>(null)
  const entry = useRef<HTMLTextAreaElement>(null)
  const [positions] = useState<ScrollPositions>(() => new Map())
  const [busy, setBusy] = useState<Action>()
  const [error, setError] = useState('')
  const [draft, setDraft] = useState('')
  const [follow, setFollow] = useState('')
  const retry = useRef<{ text: string; key: string; version: number; sessionVersion?: number } | null>(null)
  const { taskID, runID, agent, state = '' } = item
  const { workspaceID, sessionID } = target
  const live = agentActive(item)
  // Committing closes admission before the worker publishes its final report.
  const reportVersion = live || state === 'Committing' ? 0 : agent.version
  const expanded = selection?.taskID === taskID
  const streaming = runID === run.runID && !!run.taskID && run.taskID !== taskID && !run.historyOnly &&
    run.state === 'Running' && state === 'Running'
  const { detail, preview, loadError, retryLoad } = useAgentDetail(target, item, expanded, streaming, reportVersion)
  const writable = !readonly && run.version > 0 && agent.version > 0
  const currentRun = runID === run.runID && run.state === 'Running'
  const controllable = writable && currentRun && state === 'Running'
  // A parent stop can arrive one snapshot before the child is marked.
  const stopping = writable && runID === run.runID && live &&
    (run.state === 'CancelRequested' || (run.state === 'Running' && state === 'CancelRequested'))
  // A stopped task requires explicit authorization. A continuation can
  // create a new run, so bind it to the verified session revision as well.
  const canContinue = writable && state === 'Cancelled' && agent.canContinue === true &&
    !!sessionVersion && agent.sessionVersion === sessionVersion &&
    (currentRun || ['Succeeded', 'Partial', 'Failed', 'Cancelled'].includes(run.state))
  const answering = run.childConversation && run.waitReason === 'input' &&
    tools.some(t => t.runID === run.runID && t.name === 'ask_user' && t.state === 'Pending')
  const canSend = !answering && (controllable || canContinue)
  const title = item.summary || item.name || '子 Agent'
  useEffect(() => {
    if (!expanded) return
    const frame = requestAnimationFrame(() => body.current?.focus({ preventScroll: true }))
    return () => cancelAnimationFrame(frame)
  }, [expanded, dock])

  async function control(action: Action) {
    if (busy || (action === 'send' ? !canSend || !draft.trim() : !controllable)) return
    if (action === 'stop') {
      const impact = '它委派的子 Agent 也会停止' + (descendants ? '（当前 ' + descendants + ' 个）' : '') + '。'
      if (!await ask('停止「' + title.slice(0, 80) + (title.length > 80 ? '…' : '') + '」？\n' +
        impact + '主会话不受影响，已产生的改动会保留。', '停止子 Agent')) return
    }
    setBusy(action)
    setError('')
    const previous = retry.current
    const input = action === 'send' && previous?.text === draft ? previous
      : { key: key(), version: agent.version, text: action === 'send' ? draft : undefined,
        sessionVersion: action === 'send' && canContinue ? agent.sessionVersion : undefined }
    let receipt: Receipt | undefined
    try {
      receipt = await call<Receipt>('agentControl', { workspaceID, sessionID, runID, taskID, action, ...input })
      retry.current = null
      if (action === 'send') {
        setDraft(old => old === draft ? '' : old)
        setFollow(input.key)
      }
    } catch (e) {
      if (action === 'send') {
        retry.current = e instanceof HostError && e.status < 500 ? null : { ...input, text: draft }
      }
      setError((e as Error).message)
    } finally {
      try { await sync(taskID, receipt) } finally { setBusy(undefined) }
    }
  }

  const stop = controllable && <IconButton label="停止" className="size-7 text-muted hover:bg-diff-remove hover:text-negative focus-visible:text-negative"
    disabled={!!busy} loading={busy === 'stop'} onClick={() => void control('stop')}>{busy !== 'stop' && <Square size={15} />}</IconButton>
  const feedback = error && <p className="text-xs text-negative wrap-anywhere" role="alert">{error}</p>
  const role = agentName(item.name) || '子 Agent'
  const time = agent.started && <time className="shrink-0 text-xs text-muted tabular-nums" dateTime={agent.started}>
    {startedAt.format(new Date(agent.started))}
  </time>
  if (!expanded) {
    if (!selection || selection.taskID) return null
    return <article data-agent={taskID} className="py-2">
      <div className="flex items-center gap-2">
        <Button variant="ghost" data-action="agent-detail" onClick={() => select(taskID)} title={title}
          className="-ml-2 h-auto flex-1 justify-start gap-3 border-0 px-2 py-2 text-left">
          <AgentStatus state={state} compact />
          <span className="grid min-w-0 flex-1 grid-cols-1 gap-1">
            <span className="line-clamp-2 text-sm font-medium whitespace-normal wrap-anywhere sm:line-clamp-1">{title}</span>
            <span className="truncate text-xs text-muted">{role} · {agentStateName(state)}{agent.note && ' · ' + agent.note}</span>
          </span>
          <span className="max-sm:hidden">{time}</span>
        </Button>
        <div className="w-7">{stop}</div>
      </div>
      {feedback}
    </article>
  }

  function navigate(id: string) {
    if (agents.some(a => a.taskID === id)) select(id, !!dock)
    else closeDock()
  }
  const session: WorkspaceSession = { id: taskID, title, project: workspaceID, model: '', draft, tasks: [], attachments: [],
    messages: conversation(item, detail, tools, parent, preview), pending: !!busy || stopping, followRequest: follow }
  const content = <article data-agent={taskID} ref={body} tabIndex={-1} className="flex h-full min-h-0 flex-col text-sm leading-relaxed wrap-anywhere outline-none">
    {dock && <header className="flex h-9 shrink-0 items-center gap-1 border-b border-line pr-11 pl-2">
      <IconButton label="返回任务" onClick={closeDock}><ArrowLeft size={15} /></IconButton>
      <AgentSwitcher item={item} agents={agents} select={id => select(id, true)} />
      <IconButton label="在主区域打开" className="ml-auto" onClick={() => select(taskID)}><Maximize2 size={14} /></IconButton>
    </header>}
    {loadError && <div role="alert" className="mx-4 flex items-center gap-2 text-xs text-negative">{loadError}
      <Button size="sm" onClick={retryLoad}>重试</Button>
    </div>}
    <Conversation hosted session={session} loading={!detail && !loadError} fontSize={config.fontSize} openAgent={navigate}
      agent={{ name: role, side: !!dock, positions }}
      busyLabel={stopping ? '正在停止' : live ? agentStateName(state) : undefined} />
    {error && <div className="mx-auto w-full max-w-[760px] px-4 pb-2">{feedback}</div>}
    {canSend || stopping ? <Composer session={session} config={config} entry={entry}
      agent={{ name: role, side: !!dock, model: detail?.model,
        placeholder: stopping ? '' : canContinue ? '发送消息继续…' : undefined,
        running: stopping ? { disabled: true, stopping: true }
          : controllable ? { disabled: !!busy, stop: () => void control('stop') } : undefined }}
      patch={({ draft }) => { if (draft !== undefined) setDraft(draft) }} send={() => void control('send')} />
      : (draft || stop) && <div className="mx-auto flex w-full max-w-[760px] items-end gap-2 px-4 pb-3 text-sm">
        <div className="min-w-0 flex-1">{draft && <><span className="text-xs text-muted">未发送</span>
          <p className="max-h-32 overflow-auto whitespace-pre-wrap">{draft}</p></>}</div>{stop}</div>}
  </article>
  // Keep one controller and one draft for this task as its view moves between panes.
  return dock ? createPortal(content, dock) : content
}

export function AgentPage({ agents, activity, ...props }: Props) {
  const byID = new Map(agents.map(item => [item.taskID, item]))
  const tools = new Map<string, Activity[]>()
  const descendants = new Map<string, number>()
  for (const item of activity) {
    if (!visibleTool(item) || !item.taskID || !byID.has(item.taskID)) continue
    const list = tools.get(item.taskID) ?? []
    list.push(item)
    tools.set(item.taskID, list)
  }
  for (const child of agents) {
    const id = child.agent.parentID
    if (byID.has(id)) tools.set(id, [...tools.get(id) ?? [], ...exchanges(child)])
  }
  for (const agent of agents.filter(agentActive)) {
    for (let p = byID.get(agent.agent.parentID); p; p = byID.get(p.agent.parentID)) {
      descendants.set(p.taskID, (descendants.get(p.taskID) ?? 0) + 1)
    }
  }
  const selection = props.selection?.taskID && !byID.has(props.selection.taskID) ? {} : props.selection
  return <section id="agents" hidden={!selection || selection.aside} aria-label="子 Agent" tabIndex={0}
    className={cn('min-h-0 flex-1', !selection?.taskID && 'overflow-y-auto px-7 py-3 max-[860px]:px-4')}>
    {!agents.length ? <div className="flex h-full flex-col items-center justify-center gap-3 text-sm text-muted">
      <Bot size={28} />本会话暂无子 Agent
    </div> : <div className={selection?.taskID ? 'h-full' : 'mx-auto max-w-[760px] divide-y divide-line'}>
      {agents.map(item => <AgentRow key={item.taskID} {...props} selection={selection} agents={agents} item={item} parent={byID.get(item.agent.parentID)?.name}
        tools={tools.get(item.taskID) ?? []} descendants={descendants.get(item.taskID) ?? 0} />)}
    </div>}
  </section>
}
