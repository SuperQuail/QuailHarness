import { useState, type ReactNode } from 'react'
import { Bot, Check, ChevronRight, Circle, CircleDot, ListChecks, PanelRight } from 'lucide-react'
import { Button, IconButton, Tabs, cn } from '@quail/ui'
import { WorkspacePanel } from './WorkspacePanels'
import type { AgentTask, TodoPlan } from './host'
import { agentIcon, agentName, AgentTaskRow } from './RunActivity'
import type { Session } from './types'
import type { usePanel } from './usePanel'

export function Inspector({ panel, children }: { panel: ReturnType<typeof usePanel>; children: ReactNode }) {
  return <>
    <IconButton id="inspect" label={panel.open ? '关闭任务面板' : '打开任务面板'} aria-controls="detail" aria-expanded={panel.open}
      onClick={panel.toggle} className="absolute top-1 right-2 size-7 z-[11] rounded-md bg-white">
      <PanelRight size={16} />
    </IconButton>
    {panel.open && <div aria-hidden onClick={panel.collapse} className="absolute inset-0 z-[9] hidden max-[1180px]:block" />}
    <WorkspacePanel
      side="right"
      id="detail"
      aria-label="任务"
      inert={!panel.open}
      className="panel-slide z-10 flex h-full flex-col border-l border-line bg-white max-[1180px]:absolute max-[1180px]:inset-y-0 max-[1180px]:right-0 max-[1180px]:shadow-lg"
    >
      {children}
    </WorkspacePanel>
  </>
}

const progress = {
  pending: { label: '待办', Icon: Circle, color: 'text-muted' },
  in_progress: { label: '进行中', Icon: CircleDot, color: 'text-ink' },
  completed: { label: '已完成', Icon: Check, color: 'text-positive' },
}

function Checklist({ items }: Pick<TodoPlan, 'items'>) {
  return <ol aria-label="TODO" className="space-y-1">
    {items.map(({ id, status, text }) => {
      const { Icon, label, color } = progress[status]
      return <li key={id} aria-label={`${label}，${text}`} className="flex items-start gap-2 py-0.5 text-[13px] leading-5">
        <Icon aria-hidden size={14} className={cn('mt-[3px] shrink-0', color)} />
        <span className={cn('min-w-0 wrap-anywhere', status === 'completed' && 'text-muted line-through', status === 'in_progress' && 'font-medium')}>{text}</span>
      </li>
    })}
  </ol>
}

type TaskListProps = {
  agents: AgentTask[]
  todoPlan?: TodoPlan | null
  openAgent: (taskID?: string) => void
  openAside?: (taskID: string) => void
} | { agents: Session['tasks']; todoPlan?: never; openAgent?: never; openAside?: never }

export function TaskList({ agents, todoPlan, openAgent, openAside }: TaskListProps) {
  const [selected, setSelected] = useState<'todo' | 'agents'>()
  const items = todoPlan?.items ?? []
  // While the first verified page loads, show whichever list has content.
  // Once the user chooses a page, retain it across incoming run updates.
  const page = selected ?? (agents.length && !items.length ? 'agents' : 'todo')
  const tab = 'grid size-full place-items-center'
  return <>
    <header className="h-9 shrink-0 border-b border-neutral-100 pr-11 pl-3">
      <h2 className="sr-only">任务</h2>
      <Tabs<'todo' | 'agents'> label="任务页面" value={page} onValueChange={setSelected}
        className="h-full items-center gap-1 border-0"
        tabClassName="size-7 rounded-md border-0 p-0 hover:bg-neutral-50 aria-selected:bg-neutral-100"
        options={[
          { value: 'todo', label: <span className={tab} title="TODO"><ListChecks role="img" aria-label="TODO" size={17} /></span> },
          { value: 'agents', label: <span className={tab} title="AGENTS"><Bot role="img" aria-label="AGENTS" size={17} /></span> },
        ]} />
    </header>
    <div id="detailContent" className="min-h-0 flex-1">
      <section role="tabpanel" aria-label="TODO" tabIndex={0} hidden={page !== 'todo'} className="h-full overflow-auto p-4">
        {items.length > 0 && <Checklist items={items} />}
      </section>
      <section role="tabpanel" aria-label="AGENTS" tabIndex={0} hidden={page !== 'agents'} className="h-full overflow-auto p-4">
        {openAgent && agents.length > 0 && <Button variant="ghost" size="sm" aria-label="查看全部子 Agent"
          className="-mx-2 mb-1 gap-1.5 text-xs text-muted hover:text-ink" onClick={() => openAgent()}>
          全部委派<ChevronRight aria-hidden size={13} />
        </Button>}
        {openAgent ? agents.map(a => (
          <AgentTaskRow key={a.id} item={a} open={() => openAgent(a.taskID)}
            openAside={openAside && (() => openAside(a.taskID))} />
        )) : agents.length > 0 && (
          <ul>
            {agents.map(({ name, summary }) => {
              const Icon = agentIcon(name)
              return <li key={summary} className="flex h-7 items-center gap-2 text-[13px]">
                <Icon aria-hidden size={14} className="shrink-0 text-muted" />
                <span className="min-w-0 flex-1 truncate" title={summary}>{summary}</span>
                <span className="shrink-0 text-xs text-muted">{agentName(name)}</span>
              </li>
            })}
          </ul>
        )}
      </section>
    </div>
  </>
}
