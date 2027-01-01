import { useCallback, useEffect, useMemo, useRef, useState, type ComponentProps } from 'react'
import { ArrowLeft } from 'lucide-react'
import { modelEffort } from '../lib/reasoning'
import { ApprovalCard, ChildQuestion, mergeActivity, PageMenu } from './RunActivity'
import { AgentPage, AgentSwitcher } from './AgentPage'
import { Button, IconButton, cn } from '@quail/ui'
import { permissionCeiling, refreshHostSettings, saveHostSettings, useHostSettings } from '../lib/hostSettings'
import type { Workspace } from './Workspace'
import { Rail } from './Rail'
import { Conversation } from './Conversation'
import { Composer } from './Composer'
import { useVoiceInput } from './VoiceInput'
import { Inspector, TaskList } from './Inspector'
import { usePanel } from './usePanel'
import { WorkspacePanels } from './WorkspacePanels'
import { botName, globalId, newSession } from './sessions'
import { address, agentActive, call, HostError, isAgentTask, key, reportHostError, targetKey, type HostSession, type Target } from './host'
import { canDelete, deleteSelected, DeleteDialog, DeleteFeedback, HostRail, preview, type DeleteIssue, type DeleteResult } from './HostRail'
import { routeWarning, sshLabel } from './ssh'
import { SSHAuthentication } from './SSHLogin'
import { WorkspaceTools } from './HostTools'
import { readAttachments, sketchAttachment } from './hostMedia'
import { SketchDialog } from './SketchDialog'
import { active, cancelling, runLabel, useRun } from './useRun'
import { useBot } from './useBot'
import { useWorkbench } from './workbench'
import { startupMark, tracingStartup } from '../lib/startup'
import { useOutbox } from './useOutbox'
import type { ImageAttachment, Session, WorkspaceSession } from './types'

type RailActions = { create: () => void; search: () => void }
type Option = Pick<HostSession, 'modelID' | 'permission' | 'mode' | 'reasoningEffort'>

// Reloading the page or opening settings must return to the same conversation.
const storageKey = 'quail.workspace.target.v1'
function remember(target?: Target) {
  try {
    if (target) sessionStorage.setItem(storageKey, JSON.stringify(target))
    else sessionStorage.removeItem(storageKey)
  } catch {
    /* Without storage the selection is only kept for this page. */
  }
}
function recalled(): Target | undefined {
  try {
    const value = JSON.parse(sessionStorage.getItem(storageKey) ?? 'null')
    if (typeof value?.workspaceID === 'string' && typeof value?.sessionID === 'string') {
      return { workspaceID: value.workspaceID, sessionID: value.sessionID }
    }
  } catch {
    /* Ignore an unreadable entry. */
  }
  return undefined
}
export function HostedWorkspace({ visible, closed, config, openSettings, rail }: ComponentProps<typeof Workspace>) {
  const host = useHostSettings()
  const [target, setTarget] = useState<Target | undefined>(recalled)
  const [base] = useState(() => newSession('', config))
  const [deletions, setDeletions] = useState<Awaited<ReturnType<typeof preview>>[]>([])
  const [deleteIssue, setDeleteIssue] = useState<DeleteIssue>()
  const directDeletes = useRef(new Set<string>())
  const [modal, setModal] = useState<'sketch' | 'workspace'>()
  const [warning, setWarning] = useState<{ id: string; epoch?: number; text: string }>()
  const [lastSend, setLastSend] = useState<{ id: string; key: string }>()
  const [agentPage, setAgentPage] = useState<{ taskID?: string; aside?: boolean }>()
  const [agentDock, setAgentDock] = useState<HTMLDivElement | null>(null)
  const conversationPanel = usePanel(1180)
  const agentPanel = usePanel(1180, false)
  const entry = useRef<HTMLTextAreaElement>(null)
  const modelChoice = useRef(0)
  const actionsRef = useRef<RailActions | null>(null)
  const { store, state, current: summary, bot: snapshot, botError, botPaging, botPageError, catalogError } = useWorkbench(target, host.ready, host.version)
  useEffect(() => remember(target), [target])
  async function refresh() {
    if (target) void store.refreshList(target.workspaceID).catch(() => {})
    await store.botSnapshot()
  }
  function afterDelete(list: Awaited<ReturnType<typeof preview>>, result: DeleteResult) {
    for (const t of result.removed) store.remove(t)
    const ids = new Set(list.items.map(t => t.workspaceID))
    for (const id of ids) void store.refreshList(id).catch(() => {})
    void store.botSnapshot().catch(() => {})
    const skipped = new Map(result.skippedItems.map(i => [targetKey(i), i.reason]))
    const items = list.items.filter(i => !canDelete(i) || skipped.has(targetKey(i))).map(i => ({
      ...i, reason: skipped.get(targetKey(i)) ?? i.reason,
    }))
    if (items.length) setDeleteIssue({ targets: items, message: `已删除 ${result.deleted} 个，跳过 ${items.length} 个`, items })
  }
  const spaces = state?.workspaces ?? []
  const id = target ? targetKey(target) : globalId
  const listed = state?.lists.get(target?.workspaceID ?? '')?.sessions.find(s => s.id === target?.sessionID)
  const current = summary ?? listed
  const space = spaces.find(w => w.id === target?.workspaceID)
  const canRead = !!space && (!space.host || (!space.unavailable && !catalogError))
  const { run, sync, older } = useRun(canRead ? target : undefined, listed?.verified ? listed : undefined, store, setTarget, space?.sshEpoch)
  const viewingHistory = !!(current?.historyOnly || run?.historyOnly || run?.loadFailed)
  const showAgents = !!agentPage && !agentPage.aside && !!target && !!run && !run.loadFailed
  const agents = (run?.headActivity ?? []).filter(isAgentTask)
    .reverse().sort((a, b) => Number(agentActive(b)) - Number(agentActive(a)))
  const historyAgent = agentPage?.taskID && !agents.some(a => a.taskID === agentPage.taskID)
    ? run?.activity?.filter(isAgentTask).find(a => a.taskID === agentPage.taskID) : undefined
  const visibleAgents = historyAgent ? (run?.activity ?? []).filter(isAgentTask).filter(a => a.runID === historyAgent.runID) : agents
  const items = snapshot?.items ?? []
  const detail = showAgents ? agentPanel : conversationPanel
  const box = useOutbox(store, id, run?.messages ?? [], run)
  const voice = useVoiceInput({
    id, visible: visible && !viewingHistory, closed, entry, editDraft: box.editDraft, returnToSession: () => select(target),
  })
  const bot = useBot(snapshot, store.refreshBot, suggestDeletion, box.restoreBot)
  const lines = target ? viewingHistory ? run?.messages ?? [] : box.lines : bot.lines
  const item = items.find(i => targetKey(i) === id)
  const botOwned = item?.owner?.toLowerCase() === 'bot'
  const sameRun = item && run && item.runID === run.runID
  const busy = !!box.busy || (!target && (bot.busy || bot.starting))
  const running = !viewingHistory && active(run)
  const childConversation = running && run?.childConversation
  const question = childConversation && run.waitReason === 'input'
    ? run.headActivity?.find(a => a.runID === run.runID && a.kind === 'tool' && a.name === 'ask_user' && a.state === 'Pending') : undefined
  const stopping = !!run && cancelling(run)
  // File lookup is scoped to the verified workspace. Keep the next draft
  // usable while a newly sent run is still waiting for its first snapshot.
  const draftReady = !!state && !catalogError && !!snapshot && !botError && host.ready && !!host.config &&
    (target ? !!space && !space.unavailable && !!summary?.verified && !run?.error
      : !snapshot.botRun || snapshot.botRun.runID === bot.turn?.runID)
  const ready = draftReady && (!target || !!run?.session?.verified)
  const unavailable = !ready || viewingHistory || !!run?.settling || !!space?.unavailable || (botOwned && !sameRun)
  const blocked = unavailable || (running && run?.state !== 'Running')
  const botRunning = !target && !!bot.turn
  const editable = !busy && !blocked && !running && !botRunning && !!host.config && (!target ||
    (!!current?.sessionVersion && !!run && !run.error && !item && !space?.host))
  const modelEditable = editable || (!busy && !blocked && !childConversation && !!host.config && (botRunning ||
    (!!target && running && !item && !space?.host && !!current?.sessionVersion && current.runID === run?.runID && !!run?.version && !run.error)))
  const imageTarget = ready && !item && !viewingHistory ? target : undefined
  // List loading and draft edits leave the current transcript unchanged.
  const git = !!space?.repositoryID && !space.unavailable
  const messages = useMemo(() => {
    const turnRows = new Map<string, number>()
    function lineKey(turnID?: string) {
      if (!turnID) return
      const index = turnRows.get(turnID) ?? 0
      turnRows.set(turnID, index + 1)
      return JSON.stringify([turnID, index])
    }
    const rows: WorkspaceSession['messages'] = lines.map(line => ({
      role: line.role === 'user' ? 'user' : 'bot', time: '', key: line.lineID ?? lineKey(line.turnID),
      parts: [
        { t: 'p', text: line.text, fileReferences: line.role === 'user' ? line.fileReferences : undefined },
        ...(imageTarget && line.role === 'user' && Array.isArray(line.images) && line.images.length
          ? [{ t: 'images' as const, target: imageTarget, images: line.images }] : []),
        ...(line.itemIDs ?? []).flatMap(itemID => {
          const card = items.find(i => i.id === itemID)
          const w = spaces.find(w => w.id === card?.workspaceID)
          return card?.sessionID ? [{ t: 'dispatch' as const, id: card.id, disabled: !w || !!w.unavailable, name: `${card.title} · ${w ? `${w.name} · ${address(w)}` : card.workspaceID} · ${w?.host && w.unavailable ? sshLabel(w) : runLabel(card)}` }] : []
        }),
      ],
    }))
    mergeActivity(rows, lines, run, running, git, target)
    return rows
  }, [lines, imageTarget, items, spaces, run, running, git, target])
  const session: WorkspaceSession = {
    ...base, project: target?.workspaceID ?? '', id, draft: box.draft, attachments: box.attachments, fileReferences: box.fileReferences,
    // Only the verified root supplies live usage. Its model ID is a pinned
    // route, while the catalog uses a local ID. Never mix their windows.
    contextUsage: running ? run?.contextUsage : undefined,
    tokens: !running && run?.session?.verified ? current?.tokens : undefined,
    title: target ? current ? current.title || '新会话' : run?.loadFailed || run?.error ? '会话加载失败' : '正在加载会话…' : botName,
    // A missing or retired route must not silently follow a new catalog default.
    model: target ? current?.modelID ?? '' : config.defaultModel,
    reasoningEffort: target ? current?.reasoningEffort ?? '' : config.reasoningEffort,
    mode: current?.mode, permission: current?.permission,
    followRequest: lastSend?.id === id ? lastSend.key : undefined,
    compression: box.busy === 'compact' ? 'running' : undefined,
    pending: busy || blocked || (!!target && (!run || !current || !!run.error ||
      (running ? !run.version : botOwned))),
    messages,
  }
  useEffect(() => {
    if (!tracingStartup()) return
    if (state) startupMark('sidebar_ready')
    if (host.ready) startupMark('settings_ready')
    if (snapshot) startupMark('bot_ready')
    const input = entry.current
    if (!visible || !input || input.disabled || input.readOnly || !input.getClientRects().length || input.closest('[inert]')) return
    startupMark('composer_ready')
    if (ready && !session.pending && !document.querySelector('dialog[open]')) startupMark('interactive')
  }, [visible, state, host.ready, snapshot, ready, session.pending, showAgents, id])
  const model = config.models.find(m => m.kind === 'chat' && m.id === session.model)
  function busyLabel() {
    if (!running || !run || showAgents || childConversation || run.approvalID || run.error || stopping || run.waitReason || run.state === 'Committing') return
    if (run.toolBusy) return '正在调用工具'
    if (run.headActivity?.at(-1)?.previewFrom === undefined) return '处理中'
  }
  useEffect(() => {
    if (visible) document.title = `${session.title} · QuailHarness`
  }, [session.title, visible])
  useEffect(() => {
    const input = entry.current
    if (!visible || !input || showAgents || question) return
    input.style.height = 'auto'
    input.style.height = `${Math.min(input.scrollHeight, 200)}px`
    const frame = requestAnimationFrame(() => {
      if (!document.querySelector('dialog[open]')) input.focus({ preventScroll: true })
    })
    return () => cancelAnimationFrame(frame)
  }, [visible, id, showAgents, question?.id])
  useEffect(() => {
    function keydown(e: KeyboardEvent) {
      if (!visible || e.defaultPrevented || e.isComposing || document.querySelector('dialog[open]')) return
      if (e.key === 'Escape') {
        rail.collapse()
        detail.collapse()
      }
      if (!(e.ctrlKey || e.metaKey) || e.altKey || e.shiftKey) return
      const command = { n: 'create', k: 'search' } as const
      const action = command[e.key.toLowerCase() as keyof typeof command]
      if (!action || !actionsRef.current) return
      e.preventDefault()
      if (!e.repeat) actionsRef.current[action]()
    }
    document.addEventListener('keydown', keydown)
    return () => document.removeEventListener('keydown', keydown)
  })
  function select(next?: Target) {
    const value = next && { workspaceID: next.workspaceID, sessionID: next.sessionID }
    setTarget(old => old && value && targetKey(old) === targetKey(value) ? old : value)
    setModal(undefined)
    setWarning(undefined)
    setAgentPage(undefined)
    rail.collapse()
    detail.collapse()
    requestAnimationFrame(() => entry.current?.focus({ preventScroll: true }))
  }
  // A Bot suggestion is never a click on the user's delete control.
  function suggestDeletion(targets: Target[]) {
    setDeleteIssue(undefined)
    preview(targets).then(list => setDeletions(old => [...old, list])).catch(e => setDeleteIssue({ targets, message: e.message }))
  }
  async function remove(targets: Target[]) {
    const keys = targets.map(targetKey)
    if (!keys.length || keys.some(key => directDeletes.current.has(key))) return
    keys.forEach(key => directDeletes.current.add(key))
    setDeleteIssue(undefined)
    try {
      const list = await preview(targets)
      if (list.items.some(i => i.running)) {
        setDeletions(old => [...old, list])
        return
      }
      const chosen = list.items.filter(canDelete)
      const result = chosen.length ? await deleteSelected(list.token, chosen) : { deleted: 0, skipped: 0, removed: [], skippedItems: [] }
      afterDelete(list, result)
    } catch (e) { setDeleteIssue({ targets, message: (e as Error).message }) }
    finally { keys.forEach(key => directDeletes.current.delete(key)) }
  }
  async function act(action: 'append' | 'cancel' | 'handback' | 'takeover', input: { key: string; text?: string; attachments?: Session['attachments']; fileReferences?: Session['fileReferences'] } = { key: key() }, version?: number) {
    if (!ready || !target || !run) throw Error('会话尚未加载')
    const fields = { action, ...input }
    if (item && (botOwned || action === 'handback' || action === 'takeover')) {
      await call('control', { ...fields, itemID: item.id, version: version ?? item.version })
    } else {
      await call('runControl', { ...fields, workspaceID: target.workspaceID, runID: run.runID, version: version ?? run.version })
    }
  }
  async function rememberModel(modelID: string, choice: number) {
    if (choice !== modelChoice.current || modelID === config.defaultModel) return
    await saveHostSettings(doc => ({ ...doc, catalog: { ...doc.catalog, defaultModel: modelID } }))
  }

  // Show only a confirmed selection. Keep controls locked until the
  // session and the current task agree on the model and control version.
  function saveSessionOptions(t: Target, version: number, change: Option) {
    const runID = running ? run?.runID : undefined
    const choice = modelChoice.current
    void box.perform('options', async () => {
      try {
        const saved = await call<Option & { id: string; sessionVersion: number; runID?: string; runVersion?: number }>('sessionOptions', {
          ...t, version, runID, ...change, modelID: change.modelID ?? (runID ? session.model : undefined),
          // Selecting the mode in the session menu is the user's confirmation.
          decision: change.permission === '自动审批' || change.permission === '完全权限' ? 'confirm' : undefined,
        })
        if (saved.id !== t.sessionID || !Number.isSafeInteger(saved.sessionVersion) || saved.sessionVersion <= version ||
          ((change.modelID || runID) && saved.modelID !== (change.modelID ?? session.model)) ||
          (change.reasoningEffort !== undefined && (saved.reasoningEffort ?? '') !== change.reasoningEffort) ||
          (runID && (saved.runID !== runID || !Number.isSafeInteger(saved.runVersion) || !saved.runVersion))) {
          throw Error('未能确认会话设置，请重试。')
        }
        const s = store.snapshot().selected
        if (s && s.workspaceID === t.workspaceID && s.id === t.sessionID && (s.sessionVersion ?? 0) < saved.sessionVersion) {
          store.accept({ ...s, sessionVersion: saved.sessionVersion, modelID: saved.modelID ?? s.modelID,
            version: runID && runID === s.runID && saved.runVersion ? Math.max(s.version, saved.runVersion) : s.version,
            tokens: change.modelID && change.modelID !== s.modelID ? undefined : s.tokens,
            reasoningEffort: saved.reasoningEffort ?? '', permission: saved.permission ?? s.permission, mode: saved.mode ?? s.mode })
        }
        void store.refreshList(t.workspaceID).catch(() => {})
        if (runID) await sync(t, undefined, true)
      } catch (error) {
        // A conflicting writer may have moved the session to another version.
        await Promise.all([sync(t, undefined, true), store.refreshList(t.workspaceID).catch(() => {})])
        throw error
      }
      // An effort-only update can also carry the run's model on the wire.
      // Only an explicit, acknowledged model choice changes future chats.
      if (change.modelID) await rememberModel(change.modelID, choice)
    })
  }
  function mutate(task: () => Promise<unknown>, kind: 'control' | 'compact' = 'control') {
    void box.perform(kind, async () => {
      try { await task() } finally {
        await Promise.all([
          target && sync(target, undefined, true),
          refresh().catch(reportHostError),
        ])
      }
    })
  }
  function approve(decision: 'allow_once' | 'deny' | 'allow_session_read') {
    if (blocked || !target || !run?.approvalID || !run.parameters) return
    mutate(() => call('approval', { workspaceID: target.workspaceID, approvalID: run.approvalID, version: run.parameters?.version, decision, key: key() }))
  }
  function options(change: Option) {
    if (change.modelID || change.reasoningEffort !== undefined) {
      if (!modelEditable) return
      if (change.modelID) {
        const modelID = change.modelID
        const next = config.models.find(m => m.kind === 'chat' && m.id === modelID)
        if (!next) return
        const choice = ++modelChoice.current
        if (!target || modelID === session.model) {
          void box.perform('options', () => rememberModel(modelID, choice))
          return
        }
        change.reasoningEffort = modelEffort(next, session.reasoningEffort)
      } else if (change.reasoningEffort === modelEffort(model, session.reasoningEffort)) return
    } else if (!editable) return
    const { permission, mode } = change
    if ((permission && permission === current?.permission) || (mode && mode === current?.mode)) return
    if (permission && !permissionCeiling(host.maxPermission).includes(permission)) return
    if (permission === '自动审批' && host.approvalIssue) return
    if (!target) {
      if (change.reasoningEffort !== undefined) {
        const effort = change.reasoningEffort
        void box.perform('options', () => saveHostSettings(doc => ({ ...doc, preferences: { ...doc.preferences, reasoningEffort: effort } })))
      }
      return
    }
    if (!current?.sessionVersion) return
    saveSessionOptions(target, current.sessionVersion, change)
  }
  function patch(changes: Partial<Session>) {
    if (changes.model) options({ modelID: changes.model })
    else if (changes.reasoningEffort !== undefined) options({ reasoningEffort: changes.reasoningEffort })
    else if (changes.permission) options({ permission: changes.permission })
    else if (changes.draft !== undefined) box.patch({ draft: changes.draft, fileReferences: changes.fileReferences })
    else if (changes.attachments) box.patch({ attachments: changes.attachments })
  }
  function close() {
    setWarning(undefined)
    setModal(undefined)
    requestAnimationFrame(() => entry.current?.focus({ preventScroll: true }))
  }
  function reuseImage(image: ImageAttachment) {
    void box.perform('files', async () => {
      if (!model?.vision) throw Error('当前模型未启用图像输入')
      const size = (encoded = '') => encoded.length / 4 * 3 - (encoded.endsWith('==') ? 2 : encoded.endsWith('=') ? 1 : 0)
      const total = session.attachments.reduce((sum, file) => sum + size(file.data), size(image.data))
      if (session.attachments.length >= 12 || total > 4 * 1024 * 1024) throw Error('每次最多 12 个附件，合计不超过 4 MiB')
      box.attach([image])
      requestAnimationFrame(() => entry.current?.focus({ preventScroll: true }))
    })
  }
  // Preserve the rejection for the outbox. No authorization decision is a send.
  async function modelFailure(error: unknown): Promise<never> {
    if (space?.host && target) {
      const text = routeWarning(error)
      const selected = store.snapshot().selected
      if (text && selected?.id === target.sessionID && selected.workspaceID === target.workspaceID) {
        setWarning({ id, epoch: space.sshEpoch, text })
      }
      if (error instanceof HostError && error.status === 409 && error.message.includes('待核对')) {
        await store.bootstrap(true).catch(reportHostError)
      }
    }
    throw error
  }
  function send() {
    if (session.pending || childConversation) return
    const text = session.draft
    if (session.attachments.some(file => file.mime?.startsWith('image/') && !model?.vision)) return
    entry.current?.focus({ preventScroll: true })
    setLastSend({ id, key: key() })
    if (!target) {
      if (bot.turn) {
        // The reply can finish before the edit reaches the host. Keep the
        // submitted draft until the host acknowledges this specific edit.
        void bot.control('append', text).then(accepted => { if (accepted) box.clearDraft(text) })
      } else {
        box.clearDraft(text)
        void bot.start(text)
      }
      return
    }
    void box.submit(text, botOwned ? item : undefined, async input => {
      const attachments = input.attachments.map(({ name, data, mime }) => ({ name, data, mime }))
      const fields = { text: input.draft, key: input.key, attachments: attachments.length ? attachments : undefined,
        fileReferences: input.fileReferences?.length ? input.fileReferences : undefined }
      if (input.appendTo) {
        try {
          await act('append', fields, input.version).catch(modelFailure)
        } catch (error) {
          if (error instanceof HostError && error.status === 409) {
            await Promise.all([sync(target, undefined, true), refresh().catch(reportHostError)])
          }
          throw error
        }
        await sync(target, undefined, true)
        return { runID: input.appendTo }
      }
      const { runID } = await call<{ runID: string }>('send', { ...target, ...fields }).catch(modelFailure)
      if (!runID) throw Error('宿主未返回运行编号，请刷新会话确认发送结果。')
      void sync(target, runID)
      return { runID }
    }).then(() => refresh().catch(reportHostError))
  }
  const controls = running && run ? {
    disabled: !!session.pending,
    stopping,
    stop: !blocked && run.version > 0 && run.state === 'Running' ? () => mutate(() => act('cancel')) : undefined,
  } : botRunning ? {
    disabled: !!session.pending,
    stop: !blocked && !bot.starting && bot.turn?.state === 'Running' ? () => void bot.control('cancel') : undefined,
  } : undefined
  const selectedAgent = visibleAgents.find(a => a.taskID === agentPage?.taskID)
  const docked = !!selectedAgent && agentPage?.aside
  // A collapsed panel keeps the selection and its draft, but closes the private stream.
  const visibleAgentPage = visible && (!docked || detail.open) ? agentPage : undefined
  const showAgent = useCallback((taskID?: string, aside = false) => {
    setAgentPage({ taskID, aside })
    if (!aside) detail.collapse()
  }, [detail.collapse])
  return (
    <SSHAuthentication enabled={visible && !!state?.sshEnabled}>
    <WorkspacePanels visible={visible} railOpen={rail.open} detailOpen={detail.open}>
      {rail.open && <div aria-hidden onClick={rail.collapse} className="absolute inset-0 z-[19] hidden max-[860px]:block" />}
      <Rail visible={rail.open} settings={() => { rail.collapse(); openSettings() }}>
        <HostRail actionsRef={actionsRef} state={state} store={store} model={host.ready ? host.model : undefined} catalogError={catalogError}
          botState={bot.turn?.state} target={target} select={select} remove={remove} fail={reportHostError} />
        {deleteIssue && <DeleteFeedback issue={deleteIssue} close={() => setDeleteIssue(undefined)} retry={() => suggestDeletion(deleteIssue.targets)} />}
      </Rail>
      <main id="main" className="flex min-h-0 min-w-0 flex-1 flex-col bg-white">
        <header hidden={!target && !space && !controls && detail.open}
          className={cn('flex h-9 shrink-0 items-center gap-2 pl-7 max-[860px]:pl-4', target && 'border-b border-neutral-100',
          detail.open ? 'pr-3' : 'pr-11')}>
          <div className="flex min-w-0 flex-1 items-center gap-1">
            {showAgents ? <>
              <IconButton label="返回主对话" title={session.title} className="-ml-2" onClick={() => setAgentPage(undefined)}><ArrowLeft size={16} /></IconButton>
              {selectedAgent ? <>
                <Button variant="ghost" className="px-1 text-sm text-muted" onClick={() => showAgent()}>子 Agent</Button>
                <span className="text-muted">/</span>
                <AgentSwitcher item={selectedAgent} agents={visibleAgents} select={showAgent} />
              </> : <h1 id="title" className="truncate text-sm font-normal">子 Agent</h1>}
            </> : target && <h1 id="title" title={session.title} className="truncate text-sm font-normal">{session.title}</h1>}
          </div>
          <div className="flex items-center gap-1">
            {!viewingHistory && sameRun && <Button size="sm" variant="ghost" disabled={busy || blocked} onClick={() => mutate(() => act(botOwned ? 'takeover' : 'handback'))}>
              {botOwned ? '接手' : '交还 Bot'}
            </Button>}
            {!showAgents && <PageMenu openWorkspace={space && (ready || (space.host && state?.sshEnabled)) ? () => setModal('workspace') : undefined}
              target={ready && !viewingHistory && !space?.host && !botOwned ? target : undefined} />}
          </div>
        </header>
        {!viewingHistory && host.error && <div role="alert" className="mx-4 mt-2 flex items-center gap-2 rounded-lg border border-line px-3 py-2 text-xs">
          <span className="wrap-anywhere flex-1">{host.error}</span>
          {!host.ready && <Button size="sm" onClick={() => void refreshHostSettings()}>重新读取设置</Button>}
        </div>}
        {botError && <div role="alert" className="mx-4 flex items-center gap-2 text-sm">
          Bot 加载失败，{botError}<Button size="sm" onClick={() => void store.botSnapshot(undefined, false).catch(() => {})}>重试</Button>
        </div>}
        {target && state && !space && <div role="alert" className="mx-4 text-sm">找不到所选工作区</div>}
        {target && run && !viewingHistory && !run.error && !run.session?.verified && (!run.runID || run.version !== 0) && <div role="status" className="mx-4 flex items-center gap-2 text-sm">
          会话尚未核实，仅供查看<Button size="sm" onClick={() => void sync(target)}>重试</Button>
        </div>}
        {!!space?.unavailable && <div className="mx-4 flex items-center gap-2 text-sm">
          {typeof space.unavailable === 'string' ? space.unavailable : '工作区不可用'}
          {space.host && state?.sshEnabled && <Button disabled={busy} onClick={() => setModal('workspace')}>SSH 连接</Button>}
        </div>}
        {target && run && !run.loadFailed && <AgentPage key={'agents/' + id} selection={visibleAgentPage} select={showAgent} target={target} run={run}
          dock={docked ? agentDock : null} closeDock={() => setAgentPage(undefined)}
          agents={visibleAgents} activity={run.activity ?? []} config={config} sessionVersion={current?.sessionVersion}
          sync={async (from, receipt) => {
            await sync(target, receipt?.runID, true)
            const next = receipt?.taskID
            if (next && next !== from) setAgentPage(page => page?.taskID === from ? { ...page, taskID: next } : page)
          }}
          readonly={unavailable || botOwned || !current || !!run.error || (!!historyAgent && running)} />}
        {run?.loadFailed && target ? (
          <div role="alert" className="grid flex-1 place-content-center justify-items-center gap-3 text-sm">
            <span>此会话加载失败</span>
            <Button variant="outline" size="sm" onClick={() => void sync(target)}>重试</Button>
          </div>
        ) : <div className="contents" hidden={showAgents}><Conversation
          hosted openAgent={showAgent} loading={target ? !run || !!run.error || (running && !session.messages.length) : !snapshot} session={session} fontSize={config.fontSize}
          earlier={target && run?.previous ? { next: run.previous, loading: run.paging, error: run.pageError, load: older }
            : !target && snapshot?.next ? { next: snapshot.next, loading: botPaging, error: botPageError, load: store.olderBot } : undefined}
          busyLabel={busyLabel()}
          reuseImage={imageTarget && !session.pending && !question ? reuseImage : undefined}
          select={itemID => { const matched = items.find(i => i.id === itemID); if (matched?.sessionID && spaces.some(w => w.id === matched.workspaceID && !w.unavailable)) select(matched) }}
        /></div>}
        {(showAgents || question) && voice?.toolbar && <div className="mx-auto w-full max-w-[760px] px-4 pb-3">
          {voice.toolbar}
          {voice.picker}
        </div>}
        {!viewingHistory && run?.approvalID && <ApprovalCard key={run.approvalID} info={run.parameters} disabled={busy || blocked} decide={approve} />}
        {question && <ChildQuestion key={question.id} item={question} disabled={!!session.pending || !!botOwned}
          sendOnEnter={config.sendKey === 'Enter'} answer={text => mutate(() => act('append', { text, key: key() }).catch(modelFailure))} />}
        {viewingHistory && !run?.loadFailed && (
          <div role="status" className="mx-auto mb-4 px-4 text-center text-sm text-muted">此会话仅供查看，请新建会话继续</div>
        )}
        {!showAgents && !viewingHistory && !question && <Composer
          key={id} session={session} config={config} entry={entry} openSettings={openSettings}
          patch={patch} send={send} sketch={() => setModal('sketch')}
          compress={ready && target && current?.sessionVersion && !item ? () => mutate(() => call('compact', {
            ...target, version: current.sessionVersion, key: key(),
          }).catch(modelFailure), 'compact') : undefined}
          changeMode={mode => options({ mode })}
          hosted={{
            voice, maxPermission: host.maxPermission, approvalIssue: host.approvalIssue, editable,
            openChild: childConversation ? () => showAgent(agents.find(a => a.runID === run.runID && a.agent.parentID === run.taskID)?.taskID) : undefined,
            modelEditable, savingOptions: box.busy === 'options',
            fileWorkspace: visible && draftReady && target && !item ? space : undefined,
            allowAttachments: !!target && !item, running: controls,
            modelLabel: target ? current?.model : host.ready ? host.model : state?.model,
            attach: (files, vision) => void box.perform('files', async () => box.attach(await readAttachments(files, vision))),
          }}
        />}
      </main>
      <Inspector panel={detail}>
        <div hidden={!docked} ref={setAgentDock} className="flex min-h-0 flex-1 flex-col" />
        <div hidden={docked} className="contents">
          <TaskList key={id} agents={agents} todoPlan={run?.todoPlan} openAgent={showAgent}
            openAside={!showAgents ? taskID => showAgent(taskID, true) : undefined} />
        </div>
      </Inspector>
      {space && <WorkspaceTools open={modal === 'workspace'} close={close}
        warning={warning?.id === id && warning.epoch === space.sshEpoch && canRead ? warning.text : undefined}
        key={JSON.stringify([space.id, space.sshEpoch])} space={space} sessionID={current?.id} botOwned={botOwned || !ready} refresh={async () => { await store.bootstrap(true); if (!space.host) await refresh() }}
        writable={ready && !viewingHistory && host.maxPermission !== '工作区只读'} ssh={!!state?.sshEnabled} />}
      {modal === 'sketch' && <SketchDialog onClose={close} onAttach={preview => {
        close()
        void box.perform('files', async () => box.attach([{ ...await sketchAttachment(preview), preview }]))
      }} />}
      {deletions[0] && <DeleteDialog key={deletions[0].token} list={deletions[0]} state={state} retry={suggestDeletion} close={result => {
        setDeletions(old => old.slice(1))
        if (!result) return
        afterDelete(deletions[0], result)
      }} />}
    </WorkspacePanels>
    </SSHAuthentication>
  )
}
