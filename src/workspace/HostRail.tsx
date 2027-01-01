import { useCallback, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { FolderOpen, X } from 'lucide-react'
import { Button, Checkbox, Dialog, IconButton } from '@quail/ui'
import { address, call, targetKey, type HostSession, type Space, type State, type Target } from './host'
import { BotButton, ProjectSearch } from './Rail'
import { SSHConsent, SSHControls } from './SSHControls'
import { useSSHConnections, useSSHRequest } from './SSHLogin'
import { routeWarning, stopLabel } from './ssh'
import type { SSHStop } from './host'
import { SearchDialog } from './Dialogs'
import type { Workbench } from './workbench'
import { ProjectSessions, groupProjects } from './ProjectSessions'
import {
  ManageProjectDialog, OpenProjectDialog, ProjectSources, pickDirectory,
  type OpenFields, type Project, type Source,
} from './ProjectDialogs'

type Props = {
  state?: State
  botState?: string
  target?: Target
  select: (target?: Target) => void
  store: Workbench
  model?: string
  catalogError?: string
  remove: (targets: Target[]) => void
  fail: (error: Error) => void
  actionsRef?: React.RefObject<{ create: () => void; search: () => void } | null>
}

type Panel =
  | { kind: 'search' | 'create' }
  | { kind: 'manage' | 'rename'; project: Project }
  | { kind: 'open'; source: Source; project?: Project }
  | { kind: 'consent'; disable: boolean; project?: Project }
  | { kind: 'ssh'; id: string; warning?: string }

type Opened = { workspaceID: string; projectID: string }

export function HostRail({ state, botState, target, select, store, model, catalogError, remove, fail, actionsRef }: Props) {
  const [panel, setPanel] = useState<Panel>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [stop, setStop] = useState<SSHStop>()
  const remote = panel?.kind === 'ssh' && state?.workspaces.find(w => w.id === panel.id && w.host)
  const [expanded, setExpanded] = useState<string[]>([])
  const [focused, setFocused] = useState<string>()
  const [selected, setSelected] = useState<Map<string, Target>>()
  const working = useRef(false)
  const openingSSH = useRef<AbortController | null>(null)
  useEffect(() => () => openingSSH.current?.abort(), [])
  const requestSSH = useSSHRequest()
  const connections = useSSHConnections()
  const groups = useMemo(() => groupProjects(state), [state])
  // settingsGet is authoritative even if an earlier catalog still has a different label.
  // An open dialog may also stay pending across a settings change in another window.
  const latestModel = useRef(model)
  useLayoutEffect(() => { latestModel.current = model }, [model])
  const canOpen = !!state && !catalogError && model !== undefined
  const current = target && targetKey(target)
  const activeProject = state?.workspaces?.find((w) => w.id === target?.workspaceID)?.projectID
  const currentGroup = groups.find((g) => g.project.id === (focused ?? activeProject)) ?? (groups.length === 1 ? groups[0] : undefined)
  const primary = currentGroup?.primary
  // Keep explicit targets across pagination and workspace disconnects so
  // the preview can explain unavailable items. A deletion clears them.
  useEffect(() => store.onRemove(key => setSelected(old => {
    if (!old?.has(key)) return old
    const next = new Map(old)
    next.delete(key)
    return next
  })), [store])

  function focusProject(id: string) {
    setFocused(id)
    setExpanded((list) => list.includes(id) ? list : [...list, id])
  }
  const soleProject = groups.length === 1 ? groups[0].project.id : undefined
  useEffect(() => {
    if (activeProject) focusProject(activeProject)
    else if (soleProject && !focused) focusProject(soleProject)
  }, [activeProject, current, soleProject])

  const syncExpanded = useCallback((projects: string[]) => {
    store.expand((state?.workspaces ?? []).filter(w => !w.unavailable && projects.includes(w.projectID)).map(w => w.id))
  }, [store, state?.workspaces])
  useEffect(() => syncExpanded(expanded), [syncExpanded, expanded])

  function toggle(id: string) {
    const opening = !expanded.includes(id)
    const next = opening ? [...expanded, id] : expanded.filter(key => key !== id)
    if (opening) setFocused(id)
    setExpanded(next)
    // Start the read in the click. The effect also covers selection and catalog changes.
    syncExpanded(next)
  }
  function show(next?: Panel) {
    setError('')
    setSelected(undefined)
    setPanel(next)
  }
  function close() {
    if (openingSSH.current) openingSSH.current.abort()
    if (!working.current || openingSSH.current) show()
  }
  function choose(next?: Target) {
    show()
    const space = state?.workspaces?.find((w) => w.id === next?.workspaceID)
    if (space) focusProject(space.projectID)
    select(next)
  }
  async function perform(task: () => Promise<void>) {
    if (working.current) return
    working.current = true
    setBusy(true)
    setError('')
    try { await task() }
    catch (e) {
      if (panel) setError((e as Error).message)
      else fail(e as Error)
    } finally {
      working.current = false
      setBusy(false)
    }
  }
  async function createIn(space: Space) {
    if (!space.host && (!latestModel.current || latestModel.current === '未配置模型')) throw Error('请先在「设置 → 提供商」添加对话模型，再新建会话。')
    const result = await call<{ id: string }>('create', { workspaceID: space.id }).catch(error => {
      if (!space.host) throw error
      const warning = routeWarning(error)
      if (!warning && !(error instanceof Error && error.message.includes('待核对'))) throw error
      if (!warning) void store.bootstrap(true).catch(fail)
      show({ kind: 'ssh', id: space.id, warning })
    })
    if (!result) return
    const { id } = result
    if (!id) throw Error('未收到新会话编号，请刷新后确认。')
    choose({ workspaceID: space.id, sessionID: id })
    void store.page(space.id, false, true).catch(() => {})
  }
  function create(space: Space) {
    if (space.unavailable || !state || !canOpen) return
    focusProject(space.projectID)
    void perform(() => createIn(space))
  }
  async function open(fields: OpenFields, parent?: Project) {
    const input = { ...fields, projectID: parent?.id }
    let result: Opened | undefined
    if (fields.host) {
      const controller = new AbortController()
      openingSSH.current = controller
      try {
        result = await requestSSH<Opened>('open', input, fields.host, controller.signal)
        if (controller.signal.aborted) return
      } catch (e) {
        if (controller.signal.aborted) return
        throw e
      } finally {
        openingSSH.current = null
      }
    } else result = await call<Opened>(fields.url ? 'clone' : 'open', input)
    if (!result) return
    if (fields.host) connections.clear(result.workspaceID)
    show()
    focusProject(result.projectID)
    try {
      const catalog = await store.bootstrap(true)
      const space = catalog.workspaces.find(w => w.id === result.workspaceID && w.projectID === result.projectID)
      // The catalog can already be offline when open returns. Keep the
      // project expanded and wait for an explicit action on its status.
      if (space?.host && space.unavailable) return
      if (!space || space.unavailable) throw Error('项目已打开，工作区暂不可用，请刷新或重连。')
      const list = await store.page(space.id, false, true)
      if (!list?.loaded || list.error) throw Error('无法核实会话列表，请重试。')
      if (target?.workspaceID === space.id && (list.sessions.some(s => s.id === target.sessionID) ||
          (list.next && await store.lookup(target, true)))) return choose(target)
      const session = list.sessions[0]
      if (session) choose({ workspaceID: space.id, sessionID: session.id })
      else if (space.host && !list.next && !list.total) show({ kind: 'ssh', id: space.id })
      else if (!list.next && !list.total) await createIn(space)
      else throw Error('会话列表不完整，请重试。')
    } catch (e) { fail(e as Error) }
  }
  function start(source: Source, parent?: Project) {
    if (!state || !canOpen || working.current) return
    if (source === 'disableSSH' || (source === 'ssh' && !state.sshEnabled)) {
      if (state.sshConfigurable) show({ kind: 'consent', disable: source === 'disableSSH', project: parent })
    } else if (source === 'local' && state.directoryPicker) {
      void perform(async () => {
        const root = await pickDirectory()
        if (root) await open({ root }, parent)
      })
    } else show({ kind: 'open', source, project: parent })
  }
  function update(p: Project, op: 'renameProject' | 'setDefault', value: string) {
    void perform(async () => {
      const fields = op === 'renameProject' ? { name: value } : { workspaceID: value }
      await call(op, { projectID: p.id, version: p.version, ...fields })
      show()
      await store.bootstrap(true).catch(fail)
    })
  }
  function reconnect(space: Space) {
    if (space.host) show({ kind: 'ssh', id: space.id })
    else void perform(async () => { await store.bootstrap(true) })
  }
  function newSession() {
    if (!groups.length) start('local')
    else if (!primary || primary.unavailable) show({ kind: 'create' })
    else create(primary)
  }
  function action(kind: 'create' | 'search') {
    if (!state || busy || panel) return
    setSelected(undefined)
    if (kind === 'search') show({ kind })
    else if (canOpen) newSession()
  }
  useImperativeHandle(actionsRef, () => ({
    create: () => action('create'), search: () => action('search'),
  }))

  function search(query: string, found: HostSession[]) {
    const tasks = new Map<string, string[]>()
    for (const item of state?.items ?? []) {
      const id = targetKey(item)
      const names = tasks.get(id) ?? []
      names.push(item.title)
      tasks.set(id, names)
    }
    const matches = new Map(found.filter(s => !store.isRemoved({ workspaceID: s.workspaceID, sessionID: s.id })).map(s => [targetKey({ workspaceID: s.workspaceID, sessionID: s.id }), s]))
    const all = groupProjects(state && { ...state, sessions: [...matches.values(), ...state.sessions.filter(s => !matches.has(targetKey({ workspaceID: s.workspaceID, sessionID: s.id })))] })
    return all.flatMap(({ project, targets }) => targets.flatMap((w) => {
      if (w.unavailable) return []
      const detail = [project.name, w.name !== project.name && w.name, address(w)].filter(Boolean).join(' · ')
      return w.sessions.flatMap((s) => {
        const t = { workspaceID: w.id, sessionID: s.id }
        const id = targetKey(t)
        const title = s.title || '新会话'
        if (`${title} ${detail}`.toLowerCase().includes(query)) return [{ id, title, detail, pick: () => choose(t) }]
        const task = tasks.get(id)?.find((name) => name.toLowerCase().includes(query))
        return task || matches.has(id) ? [{ id, title, detail: task ? `${task} · ${detail}` : detail, pick: () => choose(t) }] : []
      })
    }))
  }
  function check(target: Target) {
    const key = targetKey(target)
    const next = new Map(selected)
    if (next.has(key)) next.delete(key)
    else next.set(key, target)
    setSelected(next)
  }
  const selecting = !!selected
  useEffect(() => {
    if (!selecting) return
    function escape(e: KeyboardEvent) {
      if (e.key !== 'Escape' || e.defaultPrevented || e.isComposing || document.querySelector('dialog[open]')) return
      e.preventDefault()
      setSelected(undefined)
    }
    document.addEventListener('keydown', escape, true)
    return () => document.removeEventListener('keydown', escape, true)
  }, [selecting])

  return (
    <>
      <BotButton disabled={!state || busy} bot={() => choose()} current={!target} state={botState} />
      <section className="mt-2.5 flex min-h-0 flex-1 flex-col px-2" aria-label="项目" aria-busy={busy}>
        <div className="mb-1 flex items-center pl-2">
          <h3 className="mr-auto text-[11px] font-semibold tracking-wider text-muted">项目</h3>
          {selected ? (
            <Button size="sm" variant="ghost" data-action="cancelSelection" onClick={() => setSelected(undefined)}>取消多选</Button>
          ) : (
            <>
              <ProjectSearch search={() => action('search')} disabled={!state || busy} />
              <ProjectSources state={state} busy={busy || !canOpen} start={start} />
            </>
          )}
        </div>
        <div className="project-list -mr-2 min-h-0 flex-1 overflow-y-auto pr-2">
          {!state?.sshEnabled && stopLabel(stop) && <p role="status" className="px-2 text-xs text-muted">SSH · {stopLabel(stop)}</p>}
          {catalogError ? <div role="alert" className="px-2 text-xs text-negative">{catalogError}
            <Button size="sm" variant="ghost" onClick={() => void store.bootstrap().catch(() => {})}>重试</Button>
          </div> : !state && <p role="status" className="px-2 text-xs text-muted">正在加载项目…</p>}
          {state && !catalogError && !groups.length && <Button variant="nav" disabled={busy || !canOpen} onClick={() => start('local')}>
            <FolderOpen size={15} />打开文件夹
          </Button>}
          {groups.map((group) => (
            <ProjectSessions key={group.project.id} group={group} open={expanded.includes(group.project.id)}
              busy={busy} canOpen={canOpen} sshEnabled={state?.sshEnabled} current={current} selected={selected}
              load={(id, more) => void store.page(id, more, !more).catch(() => {})}
              toggle={toggle} edit={(kind, project) => show({ kind, project })} create={create}
              reconnect={reconnect} select={choose} check={check} rename={store.rename} remove={remove} />
          ))}
        </div>
        {selected && <Button data-action="deleteSelected" className="mt-2 text-negative" disabled={!selected.size}
          onClick={() => { setSelected(undefined); remove([...selected.values()]) }}>删除所选 ({selected.size})</Button>}
      </section>
      {/* Keyboard actions remain usable when the collapsed sidebar is inert. */}
      {panel && createPortal(<>
        {remote && panel.kind === 'ssh' && <Dialog title="SSH 连接" open onClose={close}>
          {state?.sshEnabled ? <SSHControls key={JSON.stringify([remote.id, remote.sshEpoch, remote.sshState, remote.sshStop === 'requested'])}
            space={remote} warning={panel.warning} refresh={() => store.bootstrap(true)} /> : <p>SSH 未启用</p>}
        </Dialog>}
        {panel.kind === 'consent' && <SSHConsent disable={panel.disable} busy={busy} error={error} close={close} confirm={() => void perform(async () => {
          const result = await call<{ sshEnabled: boolean; sshStop: SSHStop }>('sshEnable', { decision: panel.disable ? 'disable' : 'confirm' })
          setStop(result.sshStop)
          const catalog = await store.bootstrap(true)
          if (catalog.sshEnabled !== result.sshEnabled || result.sshEnabled === panel.disable) throw Error('SSH 授权变更未确认')
          show(panel.disable ? undefined : { kind: 'open', source: 'ssh', project: panel.project })
        })} />}
        {panel.kind === 'search' && <SearchDialog find={search} onClose={close} />}
        {panel.kind === 'create' && (
          <Dialog title="新建会话" open onClose={close}>
            {groups.map(({ project, primary }) => (
              <Button key={project.id} variant="nav" className="grid h-auto grid-cols-1 gap-1 py-2 text-left"
                disabled={busy || !primary || !!primary.unavailable} onClick={() => primary && create(primary)}>
                <span className="truncate font-medium">{project.name}</span>
                <span className="text-xs whitespace-normal text-muted wrap-anywhere">
                  {primary ? address(primary) : '未指定默认目标'}{primary?.unavailable ? ' · 不可用，请在项目中重连' : ''}
                </span>
              </Button>
            ))}
            {error && <p role="alert" className="text-negative">{error}</p>}
          </Dialog>
        )}
        {panel.kind === 'open' && (
          <OpenProjectDialog source={panel.source} project={panel.project} directoryPicker={state?.directoryPicker}
            busy={busy} error={error} clearError={() => setError('')} close={close} submit={(fields) => void perform(() => open(fields, panel.project))} />
        )}
        {(panel.kind === 'manage' || panel.kind === 'rename') && (
          <ManageProjectDialog state={state} project={panel.project} rename={panel.kind === 'rename'} busy={busy}
            error={error} close={close} start={start} update={(op, value) => update(panel.project, op, value)} />
        )}
      </>, document.getElementById('rail')?.parentElement ?? document.body)}
    </>
  )
}

const deleteReasons: Record<string, string> = {
  running: '任务仍在运行，请等它完成',
  'pending-approval': '正在等待审批',
  'pending-input': '正在等待回复',
  'cancel-unconfirmed': '正在停止，请稍后再试',
  'unknown-outcome': '有任务的结果尚未确认',
  'background-job': '后台作业尚未结束，请先检查作业状态',
  'active-child': '子任务仍在运行',
  busy: '会话正被占用，请稍后再试',
  missing: '会话已不存在',
  unavailable: '工作区不可用，请重新连接',
  unverified: '无法核实任务状态，已保留会话',
  changed: '会话已更改，请重新预览',
  recreated: '原会话已被替换，请重新核对',
}
type DeleteItem = Target & {
  title: string; reason: string; eligible: boolean; running: boolean; canDiscard?: boolean; canStop?: boolean
}
type Preview = { token: string; items: DeleteItem[] }
export type DeleteResult = { deleted: number; skipped: number; removed: Target[]; skippedItems: (Target & { reason: string })[] }
export type DeleteIssue = { targets: Target[]; message: string; items?: { title: string; reason: string }[] }

export function DeleteFeedback({ issue, close, retry }: { issue: DeleteIssue; close: () => void; retry: () => void }) {
  return <div className="mx-2 max-h-[35vh] overflow-auto rounded-md border border-line bg-white p-2 text-xs">
    <div className="flex items-center justify-between">
      <span role="alert" className="text-negative">{issue.message}</span>
      <IconButton label="关闭删除提示" className="size-7 shrink-0" onClick={close}><X size={14} /></IconButton>
    </div>
    {issue.items?.map(({ title, reason }, index) => <p key={index} className="mb-1 wrap-anywhere">
      {title || '新会话'} · {deleteReasons[reason] ?? '无法核实删除条件'}
    </p>)}
    <Button size="sm" variant="ghost" onClick={retry}>重新预览</Button>
  </div>
}
export function canDelete(i: DeleteItem) {
  return !!(i.eligible || i.canStop || i.canDiscard)
}
function deleteStatus(i: DeleteItem) {
  if (!canDelete(i)) return deleteReasons[i.reason] ?? '暂时无法删除，请检查会话状态'
  if (i.running) return '任务运行中'
  if (i.canDiscard) return '部分操作结果未知，删除不会撤销已执行的操作。'
  return deleteReasons[i.reason]
}
export async function preview(targets: Target[]) {
  const list = await call<Preview>('deletePreview', { targets: targets.map(({ workspaceID, sessionID }) => ({ workspaceID, sessionID })) })
  const expected = new Set(targets.map(targetKey))
  if (!list.token || !Array.isArray(list.items) || list.items.some(item => !expected.delete(targetKey(item))) || expected.size) {
    throw Error('无法核对删除预览，请重试')
  }
  return list
}
export async function deleteSelected(token: string, items: DeleteItem[]) {
  const targets = items.map(({ workspaceID, sessionID }) => ({ workspaceID, sessionID }))
  const decision = items.some(i => i.running) ? 'stop_and_delete'
    : items.some(i => i.canStop || i.canDiscard) ? 'delete_selected' : undefined
  const result = await call<DeleteResult>('deleteConfirm', { token, targets, decision })
  const expected = new Set(targets.map(targetKey))
  if (result.removed?.length !== result.deleted || result.skippedItems?.length !== result.skipped ||
      [...result.removed, ...result.skippedItems].some(item => !expected.delete(targetKey(item))) || expected.size) {
    throw Error('无法核对删除结果，请刷新后确认')
  }
  return result
}
export function DeleteDialog({ list, state, close, retry }: {
  list: Preview; state?: State; close: (result?: DeleteResult) => void; retry: (targets: Target[]) => void
}) {
  const [chosen, setChosen] = useState(() => list.items.filter(canDelete))
  const stopCount = chosen.filter(i => i.running).length
  const stop = stopCount > 0
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function confirmDeletion() {
    if (busy || !chosen.length) return
    setBusy(true)
    try {
      close(await deleteSelected(list.token, chosen))
    } catch (e) { setError((e as Error).message); setBusy(false) }
  }
  return <Dialog title="删除会话" open onClose={() => !busy && close()}>
    <div className="grid max-h-[50vh] gap-3 overflow-auto">
      {list.items.map(i => {
        const w = state?.workspaces?.find(w => w.id === i.workspaceID)
        const project = state?.projects?.find(p => p.id === w?.projectID)
        const status = deleteStatus(i)
        return <label key={targetKey(i)} className="flex items-center gap-2 wrap-anywhere">
          <Checkbox disabled={!canDelete(i) || busy} checked={chosen.includes(i)}
            onChange={e => setChosen(e.target.checked ? [...chosen, i] : chosen.filter(x => x !== i))} />
          <span className="min-w-0">{project?.name} / {w ? address(w) : i.workspaceID} / {i.title || '新会话'}
            {status && <span className="mt-1 block text-xs text-muted">{status}</span>}
          </span>
        </label>
      })}
    </div>
    {stop && <p className="mt-3 text-sm">确认后会先停止 {stopCount} 个会话中的任务，未完成的进度将丢失。</p>}
    <p className="my-3 text-sm">会话删除后无法恢复，项目文件保留。</p>
    {error && <p role="alert">{error}</p>}
    <div className="flex justify-end gap-2">
      <Button data-autofocus variant="ghost" disabled={busy} onClick={() => close()}>取消</Button>
      {error ? <Button onClick={() => { close(); retry(chosen) }}>重新预览</Button> : list.items.some(canDelete) && <Button disabled={busy || !chosen.length} className="text-negative" onClick={confirmDeletion}>
        {busy ? (stop ? '正在停止并删除…' : '正在删除…') : `${stop ? '停止并删除' : '确认删除'} (${chosen.length})`}
      </Button>}
    </div>
  </Dialog>
}
