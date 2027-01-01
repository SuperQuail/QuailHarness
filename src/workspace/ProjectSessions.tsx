import { useRef, useState } from 'react'
import { Ellipsis, Laptop, Pencil, Server, SquareCheck, SquarePen, Trash2 } from 'lucide-react'
import { Button, Checkbox, IconButton, Input, Menu, cn } from '@quail/ui'
import { address, targetKey, type HostSession, type SessionList, type Space, type State, type Target } from './host'
import { sshLabel, stopLabel } from './ssh'
import type { Project } from './ProjectDialogs'
import { ProjectButton, SessionButton } from './Rail'

type Workspace = Space & { sessions: State['sessions']; list?: SessionList }

export function groupProjects(state?: State) {
  const spaces = new Map<string, Workspace>()
  const projects = new Map<string, Workspace[]>()
  for (const w of state?.workspaces ?? []) {
    const space: Workspace = { ...w, sessions: [], list: state?.lists.get(w.id) }
    spaces.set(w.id, space)
    const list = projects.get(w.projectID) ?? []
    list.push(space)
    projects.set(w.projectID, list)
  }
  for (const session of state?.sessions ?? []) spaces.get(session.workspaceID)?.sessions.push(session)
  return (state?.projects ?? []).map((project) => {
    const targets = projects.get(project.id) ?? []
    const primary = targets.find((w) => w.id === project.defaultWorkspaceID) ?? (targets.length === 1 ? targets[0] : undefined)
    return { project, targets, primary }
  })
}

type Props = {
  group: ReturnType<typeof groupProjects>[number]
  open: boolean
  busy: boolean
  canOpen: boolean
  load: (id: string, more: boolean) => void
  sshEnabled?: boolean
  current?: string
  selected?: ReadonlyMap<string, Target>
  toggle: (id: string) => void
  edit: (action: 'manage' | 'rename', project: Project) => void
  create: (space: Space) => void
  reconnect: (space: Space) => void
  select: (target: Target) => void
  check: (target: Target) => void
  rename: (target: Target, version: number, title: string) => Promise<void>
  remove: (targets: Target[]) => void
}

const reveal = 'pointer-events-none opacity-0 group-hover:pointer-events-auto group-hover:opacity-100 group-has-focus-visible:pointer-events-auto group-has-focus-visible:opacity-100 [@media(hover:none)]:pointer-events-auto [@media(hover:none)]:opacity-100'

// Cold index rows can request a preview. Only the host can authorize deletion.
function canPreview(s: HostSession) {
  return s.verified || (Number.isSafeInteger(s.sessionVersion) && (s.sessionVersion ?? 0) > 0)
}

function SessionRow({ session, disabled, current, select, check, rename, remove }: Pick<Props, 'select' | 'check' | 'rename' | 'remove'> & {
  session: HostSession; disabled: boolean; current: boolean
}) {
  const row = useRef<HTMLDivElement>(null)
  const [edit, setEdit] = useState<{ value: string; version: number }>()
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const target = { workspaceID: session.workspaceID, sessionID: session.id }
  const label = session.title || '新会话'
  const preview = canPreview(session)
  function finish(focus: boolean) {
    setEdit(undefined)
    setError('')
    if (focus) requestAnimationFrame(() => row.current?.querySelector('button')?.focus({ preventScroll: true }))
  }
  async function save() {
    if (!edit || saving) return
    const title = edit.value.trim()
    if (!title) return setError('会话名称不能为空')
    if (new TextEncoder().encode(title).length > 512) return setError('会话名称过长，请缩短后重试')
    setSaving(true)
    try {
      await rename(target, edit.version, title)
      finish(!!row.current?.contains(document.activeElement))
    } catch (e) { setError((e as Error).message) }
    finally { setSaving(false) }
  }
  return <div ref={row} className="group relative min-w-0">
    {edit ? <>
      <Input autoFocus aria-label="会话名称" className="h-8 w-full px-2 text-sm" value={edit.value} readOnly={saving}
        aria-invalid={!!error} onFocus={e => e.target.select()} onBlur={() => { if (!saving) finish(false) }}
        onChange={e => { setError(''); setEdit({ ...edit, value: e.target.value }) }}
        onKeyDown={e => {
          if (e.nativeEvent.isComposing || !['Enter', 'Escape'].includes(e.key)) return
          e.preventDefault()
          e.stopPropagation()
          if (saving || e.repeat) return
          if (e.key === 'Escape') finish(true)
          else void save()
        }} />
      {error && <p role="alert" className="px-2 py-1 text-xs text-negative wrap-anywhere">{error}</p>}
    </> : <>
      <SessionButton id={session.id} workspaceID={session.workspaceID} title={label} current={current} run={session}
        disabled={disabled} select={() => select(target)} menu={disabled ? undefined : close => <>
          <Button role="menuitem" variant="nav" disabled={!preview} onClick={() => { close(); check(target) }}>
            <SquareCheck size={15} />选择模式
          </Button>
          <Button role="menuitem" variant="nav" disabled={!session.sessionVersion} onClick={() => {
            close()
            if (session.sessionVersion) setEdit({ value: label, version: session.sessionVersion })
          }}><Pencil size={15} />重命名</Button>
          <hr className="my-1 border-line" />
          <Button role="menuitem" variant="nav" disabled={!preview} className="text-negative" onClick={() => { close(); remove([target]) }}>
            <Trash2 size={15} />删除
          </Button>
        </>} />
      <IconButton label={`删除 ${label}`} data-action="deleteSession" disabled={disabled || !preview}
        className={cn('absolute top-0.5 right-0.5 size-7 text-muted hover:text-negative', reveal)} onClick={() => remove([target])}>
        <Trash2 size={14} />
      </IconButton>
    </>}
  </div>
}

export function ProjectSessions({ group, open, busy, canOpen, load, sshEnabled, current, selected, toggle, edit, create, reconnect, select, check, rename, remove }: Props) {
  const { project, primary, targets } = group
  const [menu, setMenu] = useState(false)
  const title = primary ? `${project.name} · ${address(primary)}` : project.name
  return (
    <section data-project-id={project.id}>
      <div className="group relative rounded-md hover:bg-neutral-100 has-focus-visible:bg-neutral-100" onContextMenu={(e) => {
        if (selected || busy) return
        e.preventDefault()
        setMenu(true)
      }}>
        <div className={cn(!selected && 'group-hover:pr-14 group-has-focus-visible:pr-14 [@media(hover:none)]:pr-14', menu && 'pr-14')}>
          <ProjectButton project={project} open={open} toggle={toggle} title={title} remote={targets.length === 1 && !!primary?.host} />
        </div>
        {!selected && (
          <div className={cn('absolute inset-y-0 right-0 flex items-center', !menu && reveal)}>
            <Menu label={`项目菜单 ${project.name}`} size="icon" className="size-7" data-action="projectMenu"
              open={menu} onOpenChange={setMenu} disabled={busy}
              items={[
                { label: '管理目标', value: 'manage', onSelect: () => edit('manage', project) },
                { label: '重命名项目', value: 'rename', onSelect: () => edit('rename', project) },
              ]}>
              <Ellipsis size={15} />
            </Menu>
            <IconButton label={`${targets.length > 1 ? '新建默认会话' : '新建会话'} ${project.name}`} title={`新建会话 · ${title}`} className="size-7"
              data-action="newSession" disabled={busy || !canOpen || !primary || !!primary.unavailable} onClick={() => primary && create(primary)}>
              <SquarePen size={15} />
            </IconButton>
          </div>
        )}
      </div>
      {open && (
        <div className="grid min-w-0 gap-px pb-1 pl-9">
          {targets.map((w) => (
            <div key={w.id} data-workspace-id={w.id} aria-busy={w.list && !!w.list.loading} className="grid min-w-0 gap-px">
              {targets.length > 1 && (
                <div className="flex h-8 min-w-0 items-center gap-1 pl-2 text-xs text-muted" title={`${w.name} · ${address(w)}`}>
                  {w.host ? <Server size={14} role="img" aria-label="SSH" className="shrink-0" />
                    : <Laptop size={14} role="img" aria-label="本机" className="shrink-0" />}
                  <span className="min-w-0 flex-1 truncate">{w.name}</span>
                  {w.id === primary?.id && <span>默认</span>}
                  {!selected && <IconButton label={`新建会话 ${w.name}`} className="size-7" title={`新建会话 · ${address(w)}`}
                    data-action="newAtTarget" disabled={busy || !canOpen || !!w.unavailable} onClick={() => create(w)}><SquarePen size={14} /></IconButton>}
                </div>
              )}
              {w.host && <Button variant="ghost" size="sm" data-action="sshTarget" title={address(w)}
                disabled={busy || !sshEnabled} onClick={() => reconnect(w)} className="h-auto min-w-0 justify-start text-left text-xs whitespace-normal">
                {targets.length === 1 && <Server size={14} role="img" aria-label="SSH" className="shrink-0" />}
                <span className="min-w-0 truncate">{w.host}</span>
                <span className={w.unavailable ? 'text-negative' : 'text-muted'}>{sshEnabled ? sshLabel(w) : 'SSH 未启用'}</span>
                {!!w.sshInFlight && <span>在途 {w.sshInFlight}</span>}
              </Button>}
              {w.host && stopLabel(w.sshStop) && <span className="px-2 text-xs text-muted">{stopLabel(w.sshStop)}</span>}
              {!w.host && !!w.unavailable && (
                <Button size="sm" variant="ghost" className="h-auto min-h-7 justify-start text-left whitespace-normal text-negative"
                  title={`${address(w)} · ${typeof w.unavailable === 'string' ? w.unavailable : '工作区不可用'}`}
                  disabled={busy} onClick={() => reconnect(w)}>
                  {typeof w.unavailable === 'string' ? w.unavailable : '工作区不可用'}，重试
                </Button>
              )}
              {!w.unavailable && !w.list && <span className="px-2 text-xs text-muted">会话未加载</span>}
              {w.sessions.map((s) => {
                const target = { workspaceID: w.id, sessionID: s.id }
                const key = targetKey(target)
                const label = s.title || '新会话'
                return selected ? (
                  <label key={key} data-action="selectSession" data-id={s.id} data-workspace-id={w.id}
                    className="flex h-8 min-w-0 cursor-pointer items-center gap-2 rounded-md px-2 hover:bg-neutral-100" title={label}>
                    <Checkbox aria-label={`选择 ${label}`} checked={selected.has(key)} autoFocus={selected.has(key)}
                      disabled={!!w.unavailable || !canPreview(s)} onChange={() => check(target)} />
                    <span className="truncate">{label}</span>
                  </label>
                ) : (
                  <SessionRow key={key} session={s} current={current === key} disabled={busy || !!w.unavailable}
                    select={select} check={check} rename={rename} remove={remove} />
                )
              })}
              {w.list?.loading ? <span role="status" className="px-2 text-xs text-muted">正在加载会话…</span>
                : w.list?.error ? <div role="alert" className="px-2 text-xs text-negative wrap-anywhere">{w.list.error}
                  <Button size="sm" variant="ghost" onClick={() => load(w.id, !!w.list?.retryMore)}>重试</Button>
                </div> : w.list?.next && <Button size="sm" variant="ghost" data-action="moreSessions"
                  onClick={() => load(w.id, true)}>加载更多会话</Button>}
            </div>
          ))}
        </div>
      )}
    </section>
  )
}
