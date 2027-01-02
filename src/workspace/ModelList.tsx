import { useRef, useState, type KeyboardEvent } from 'react'
import { ChevronRight, Search } from 'lucide-react'
import { ProviderLogo } from '../components/ProviderLogo'
import {
  Button, Collapse, OverlayScrollbar, Select, SelectOptionLabel, cn,
  useControllable, type SelectRootProps,
} from '@quail/ui'
import type { ModelOption } from '../lib/models'

type Props = {
  models: ModelOption[]
  selected: string
  choose: (id: string) => void
  inheritLabel?: string
}

type ModelSelectProps = Props & Pick<SelectRootProps,
  'id' | 'label' | 'title' | 'className' | 'variant' | 'size' | 'disabled' | 'open' | 'onOpenChange'> & {
  children: string
}

export function ModelSelect({
  models, selected, choose, inheritLabel, children, open, onOpenChange, ...trigger
}: ModelSelectProps) {
  const [visible, show] = useControllable(open, false, onOpenChange)
  return (
    <Select.Root
      {...trigger}
      value={selected}
      onValueChange={choose}
      open={visible}
      onOpenChange={show}
      panelClassName="flex w-[min(280px,calc(100vw-16px))] min-w-0 flex-col overflow-hidden p-0"
    >
      <Select.Trigger><SelectOptionLabel>{children}</SelectOptionLabel></Select.Trigger>
      <ModelList models={models} selected={selected} inheritLabel={inheritLabel}
        choose={(id) => { show(false); choose(id) }} />
    </Select.Root>
  )
}

function ModelList({ models, selected, choose, inheritLabel }: Props) {
  const [query, setQuery] = useState('')
  const [collapsed, setCollapsed] = useState(new Set<string>())
  const viewport = useRef<HTMLDivElement>(null)
  const search = useRef<HTMLInputElement>(null)
  const chat = models.filter((m) => m.kind === 'chat')
  const term = query.trim().toLowerCase()
  const showInherit = inheritLabel && inheritLabel.toLowerCase().includes(term)
  const matches = chat.filter((m) =>
    [m.name, m.request ?? m.name, m.provider].some((s) => s.toLowerCase().includes(term)),
  )
  const active = chat.find((m) => m.id === selected)
  const groups = new Map<string, ModelOption[]>()
  for (const model of matches) {
    if (!groups.has(model.provider)) groups.set(model.provider, [])
    groups.get(model.provider)!.push(model)
  }

  function toggle(provider: string) {
    const next = new Set(collapsed)
    if (next.has(provider)) next.delete(provider)
    else next.add(provider)
    setCollapsed(next)
  }

  function navigate(event: KeyboardEvent<HTMLDivElement>) {
    if (event.nativeEvent.isComposing) return
    const input = event.target === search.current
    if (input && event.key === 'Enter') {
      event.preventDefault()
      if (showInherit && (!selected || term)) choose('')
      else if (matches.length) choose(!term && active ? active.id : matches[0].id)
      return
    }
    if (input && ['Home', 'End'].includes(event.key)) {
      event.stopPropagation()
      return
    }
    if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return
    event.preventDefault()
    event.stopPropagation()
    const rows = [
      ...event.currentTarget.querySelectorAll<HTMLButtonElement>('[data-model-row]:not([inert] *)'),
    ]
    if (!rows.length) return
    const current = rows.findIndex((row) => row === event.target)
    let next = current + (event.key === 'ArrowDown' ? 1 : -1)
    if (event.key === 'Home') next = 0
    else if (event.key === 'End' || (input && event.key === 'ArrowUp')) next = rows.length - 1
    else if (input && !term)
      next = (rows.findIndex((row) => row.dataset.value === selected) + 1) % rows.length
    const target = rows[next] ?? search.current
    target?.focus({ preventScroll: true })
    target?.scrollIntoView({ block: 'nearest' })
  }

  return (
    <div onKeyDown={navigate} className="flex min-h-0 flex-col">
      <div className="flex h-[42px] shrink-0 items-center gap-2 border-b border-line px-3">
        <Search className="text-neutral-500" size={16} />
        <input
          data-autofocus
          ref={search}
          type="search"
          aria-label="搜索模型"
          placeholder="搜索模型…"
          className="h-full min-w-0 flex-1 text-sm placeholder:text-neutral-500 focus-visible:outline-none"
          autoComplete="off"
          spellCheck={false}
          value={query}
          onChange={(event) => {
            setQuery(event.target.value)
            setCollapsed(new Set())
            if (viewport.current) viewport.current.scrollTop = 0
          }}
        />
      </div>
      <div className="relative flex min-h-0 flex-col">
        <div
          ref={viewport}
          className="max-h-[330px] overflow-y-auto overscroll-contain [scrollbar-width:none] forced-colors:[scrollbar-width:auto]"
        >
          <div className="pt-1 pr-2.5 pb-0.5 pl-1">
            {showInherit && (
              <Select.Item value="" data-model-row className="mb-0.5 h-9 rounded-lg px-2 text-sm">
                {inheritLabel}
              </Select.Item>
            )}
            {[...groups].map(([provider, options]) => {
              const open = !collapsed.has(provider)
              return (
                <div key={provider} role="group" aria-label={provider}>
                  <Button
                    variant="ghost"
                    type="button"
                    role="menuitem"
                    aria-expanded={open}
                    data-model-row
                    className="mb-0.5 flex h-9 w-full items-center gap-2 rounded-lg px-2 text-sm text-muted hover:bg-neutral-100 focus-visible:-outline-offset-1"
                    onClick={() => toggle(provider)}
                  >
                    <ProviderLogo name={provider} protocol={options[0].protocol} />
                    <span className="mr-auto truncate">{provider}</span>
                    <ChevronRight size={15} className={cn('transition-transform duration-200 ease-out', open && 'rotate-90')} />
                  </Button>
                  <Collapse open={open}>
                    <div className="flow-root pl-3">
                      {options.map((model) => (
                        <Select.Item
                          key={model.id}
                          value={model.id}
                          data-model-row
                          onClick={model.id === selected ? () => choose(model.id) : undefined}
                          className="mb-0.5 grid h-8 w-full grid-cols-[16px_minmax(0,1fr)] items-center gap-2 rounded-lg px-2 text-left text-sm hover:bg-neutral-100 focus-visible:-outline-offset-1 aria-checked:bg-neutral-100/80 [&>svg]:col-start-1 [&>svg]:row-start-1"
                        >
                          <span className="col-start-2 truncate" title={model.name}>{model.name}</span>
                        </Select.Item>
                      ))}
                    </div>
                  </Collapse>
                </div>
              )
            })}
            {!matches.length && !showInherit && (
              <p role="status" className="px-3 py-5 text-center text-muted">
                {chat.length ? '没有匹配的模型' : '暂无可用的对话模型'}
              </p>
            )}
          </div>
        </div>
        <OverlayScrollbar viewport={viewport} />
      </div>
    </div>
  )
}
