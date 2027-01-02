import { createContext, useContext } from 'react'
import { createPortal } from 'react-dom'
import { ChevronRight, CircleAlert, Folder, LoaderCircle, Search, Server, SlidersHorizontal } from 'lucide-react'
import { runLabel } from './useRun'
import type { Run } from './host'
import { Button, IconButton, Popover, cn, type PopoverProps } from '@quail/ui'
import { WorkspacePanel } from './WorkspacePanels'
import { botName } from './types'

type Props = {
  visible: boolean
  settings: () => void
  children: React.ReactNode
}

export function Rail({ visible, settings, children }: Props) {
  return (
    <WorkspacePanel
      side="left"
      id="rail"
      aria-label="导航"
      inert={!visible}
      className="panel-slide z-20 flex h-full flex-col bg-sidebar max-[860px]:absolute max-[860px]:inset-y-0 max-[860px]:left-0 max-[860px]:shadow-lg"
    >
      {children}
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
