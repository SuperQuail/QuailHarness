import { createContext, useContext } from 'react'
import { createPortal } from 'react-dom'
import { ChevronRight, CircleAlert, Folder, LoaderCircle, Search, Server, SlidersHorizontal, SquarePen } from 'lucide-react'
import { runLabel } from './useRun'
import type { Run } from './host'
import { Button, Collapse, IconButton, Popover, cn, type PopoverProps } from '@quail/ui'
import { WorkspacePanel } from './WorkspacePanels'
import { PROJECTS } from './examples'
import { botName, globalId } from './sessions'
import type { Session } from './types'

type Props = {
  sessions: Session[]
  current: string
  expanded: string[]
  toggle: (id: string) => void
  select: (id: string) => void
  visible: boolean
  create: (projectID: string) => void
  search: () => void
  settings: () => void
}

type FrameProps = Pick<Props, 'visible' | 'settings'> & { children: React.ReactNode }

export function Rail(props: Props | FrameProps) {
  const { visible, settings } = props
  return (
    <WorkspacePanel
      side="left"
      id="rail"
      aria-label="导航"
      inert={!visible}
      className="panel-slide z-20 flex h-full flex-col bg-sidebar max-[860px]:absolute max-[860px]:inset-y-0 max-[860px]:left-0 max-[860px]:shadow-lg"
    >
      {'children' in props ? props.children : <DemoNavigation {...props} />}
      <footer className="flex items-center justify-between p-2">
        <Button id="settingsButton" variant="nav" data-action="settings" className="w-auto px-2 font-normal" onClick={settings}>
          <SlidersHorizontal size={16} />设置
        </Button>
      </footer>
    </WorkspacePanel>
  )
}

// Keep the button outside the inert sidebar without duplicating navigation state.
export const BotTitleSlot = createContext<HTMLDivElement | null>(null)

export function BotButton({ bot, current, disabled, state }: {
  bot: () => void; current: boolean; disabled?: boolean; state?: string
}) {
  const slot = useContext(BotTitleSlot)
  const running = state === 'Running'
  return slot && createPortal(
    <Button variant="nav" onClick={bot} data-action="bot" aria-current={current ? 'page' : undefined} disabled={disabled}
      title={running ? `打开 ${botName} · 运行中` : `打开 ${botName}`}
      className="-ml-1.5 h-7 w-auto shrink gap-1.5 rounded-md px-1.5 text-sm font-semibold tracking-tight">
      <span className="truncate">QuailHarness</span>
      {running && <LoaderCircle aria-hidden size={14} className="motion-safe:animate-spin" />}
    </Button>, slot,
  )
}

export function ProjectSearch({ search, disabled }: { search: () => void; disabled?: boolean }) {
  return <IconButton label="搜索" title="搜索会话 (Ctrl+K)" className="size-7" data-action="search" disabled={disabled} onClick={search}>
    <Search size={16} />
  </IconButton>
}

export function ProjectButton({ project, open, toggle, title, remote }: {
  remote?: boolean
  project: { id: string; name: string }
  open: boolean
  toggle: (id: string) => void
  title?: string
}) {
  return (
    <Button
      variant="nav"
      data-action="project"
      data-id={project.id}
      title={title ?? project.name}
      aria-expanded={open}
      onClick={() => toggle(project.id)}
      className="h-8 gap-1.5 px-2 font-normal aria-expanded:font-semibold"
    >
      <ChevronRight className={cn('text-neutral-500 motion-safe:transition-transform duration-100', open && 'rotate-90')} size={14} />
      {remote ? <Server size={15} role="img" aria-label="SSH" /> : <Folder size={15} />}
      <span className="truncate">{project.name}</span>
    </Button>
  )
}

export function SessionButton({ id, workspaceID, title, current, disabled, select, run, menu }: {
  menu?: PopoverProps['content']
  run?: Run
  id: string
  workspaceID?: string
  title: string
  current: boolean
  disabled?: boolean
  select: () => void
}) {
  const error = run && ['Failed', 'Partial', 'Unknown'].includes(run.state)
  const running = run?.state === 'Running' && !run.waitReason && !run.loadFailed
  const status = run && !run.historyOnly && (running || error) ? runLabel(run) : ''
  const Icon = error ? CircleAlert : LoaderCircle
  const props = {
    variant: 'nav', 'data-action': 'session', 'data-id': id, 'data-workspace-id': workspaceID,
    title, disabled, 'aria-current': current ? 'page' : undefined,
    'aria-label': status ? title + ' · ' + status : run?.historyOnly ? title + ' · 只读' : title,
    className: cn('h-8 px-2 text-left font-normal text-muted aria-[current=page]:bg-neutral-200',
      workspaceID && 'group-hover:pr-8 group-has-focus-visible:pr-8 [@media(hover:none)]:pr-8'),
  } as const
  const contents = (
    <>
      <span className="truncate">{title}</span>
      {run?.historyOnly && <span className="ml-auto shrink-0 text-xs group-hover:hidden group-has-focus-visible:hidden">只读</span>}
      {status && <Icon size={13} aria-label={status} role="img" className={cn('ml-auto shrink-0 group-hover:hidden group-has-focus-visible:hidden',
        error ? 'text-negative' : 'motion-safe:animate-spin')} />}
    </>
  )
  if (!menu) return <Button {...props} onClick={select}>{contents}</Button>
  return <Popover {...props} label={`会话菜单 ${title}`} size="md" triggerMode="contextmenu" popupRole="menu"
    panelClassName="min-w-40" content={menu} onClick={select}>{contents}</Popover>
}

function DemoNavigation({ sessions, current, expanded, toggle, select, create, search }: Props) {
  return (
    <>
      <BotButton bot={() => select(globalId)} current={current === globalId}
        state={sessions.find(s => s.id === globalId)?.pending ? 'Running' : undefined} />
      <section className="project-list mt-2.5 min-h-0 flex-1 overflow-y-auto px-2" aria-label="项目">
        <div className="mb-1 flex items-center pl-2">
          <h3 className="mr-auto text-[11px] font-semibold tracking-wider text-muted">项目</h3>
          <ProjectSearch search={search} />
        </div>
        {PROJECTS.map((project) => {
          const open = expanded.includes(project.id)
          const list = sessions.filter((s) => s.project === project.id)
          return (
            <div key={project.id} data-project-id={project.id}>
              <div className="group flex items-center rounded-md hover:bg-neutral-100 has-focus-visible:bg-neutral-100">
                <div className="min-w-0 flex-1"><ProjectButton project={project} open={open} toggle={toggle} /></div>
                <IconButton className="size-7 opacity-0 group-has-focus-visible:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100"
                  label={'新建会话 ' + project.name} data-action="newSession" onClick={() => create(project.id)}><SquarePen size={15} /></IconButton>
              </div>
              <Collapse open={open}>
                <div className="grid gap-px pb-1 pl-9">
                  {list.map((s) => (
                    <SessionButton key={s.id} id={s.id} title={s.title} current={s.id === current} select={() => select(s.id)} />
                  ))}
                </div>
              </Collapse>
            </div>
          )
        })}
      </section>
    </>
  )
}
