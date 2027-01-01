import { useEffect, useState } from 'react'
import { call, type HostSession, type SearchPage } from './host'
import { pageSize } from './workbench'
import { Button, Dialog, SearchInput } from '@quail/ui'
import { PROJECTS } from './examples'
import { globalId, matches } from './sessions'
import type { Session } from './types'

type SearchRow = { id: string; title: string; detail: string; pick: () => void }
type SearchProps = { onClose: () => void } & (
  | { sessions: Session[]; select: (id: string) => void }
  | { find: (query: string, found: HostSession[]) => SearchRow[] }
)

function useSearch(text: string) {
  const [request, setRequest] = useState<{ text: string; before?: string }>({ text: '' })
  const [page, setPage] = useState<SearchPage & { text: string; error?: string; loading?: boolean }>()
  const before = request.text === text ? request.before : undefined
  useEffect(() => {
    if (request.text !== text) {
      setRequest({ text })
      return
    }
    if (!text) {
      setPage(undefined)
      return
    }
    const controller = new AbortController()
    const { signal } = controller
    const base = { text, sessions: [] }
    setPage(old => ({ ...(before && old?.text === text ? old : base), loading: true, error: '' }))
    const timer = setTimeout(async () => {
      try {
        const result = await call<SearchPage>('searchSessions', { text, before, limit: pageSize }, signal)
        if (signal.aborted) return
        if (!Array.isArray(result.sessions) || (before && result.next === before)) throw Error('搜索结果不完整')
        setPage(old => before && old?.text === text ? {
          ...result, text, sessions: [...old.sessions, ...result.sessions], partial: old.partial || result.partial,
        } : { ...result, text })
      } catch (e) {
        if (!signal.aborted) setPage(old => ({ ...(old ?? base), loading: false, error: (e as Error).message }))
      }
    }, before ? 0 : 150)
    return () => { clearTimeout(timer); controller.abort() }
  }, [text, request])
  const current = text && text === page?.text ? page : undefined
  return { ...current, loading: !!text && (!current || current.loading),
    more: () => setRequest({ text, before: current?.next }), retry: () => setRequest({ text, before }) }
}

export function SearchDialog(props: SearchProps) {
  const { onClose } = props
  const [query, setQuery] = useState('')
  const text = query.trim().toLowerCase()
  const search = useSearch('find' in props ? text : '')
  const results = 'find' in props
    ? props.find(text, search.sessions ?? [])
    : props.sessions.filter((s) => s.id !== globalId && matches(s, query)).map((s) => ({
        id: s.id,
        title: s.title,
        detail: `${PROJECTS.find((p) => p.id === s.project)?.name} · ${s.messages.length} 条消息`,
        pick: () => props.select(s.id),
      }))
  return (
    <Dialog title="搜索会话" onClose={onClose}>
      <SearchInput
        id="searchField"
        data-autofocus
        aria-label="搜索会话"
        placeholder={'find' in props ? '按会话、任务、项目或目录搜索' : '按标题或内容搜索'}
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        onKeyDown={(e) => {
          if (e.nativeEvent.isComposing) return
          if (e.key === 'Escape') {
            e.preventDefault()
            onClose()
          }
          if (e.key === 'Enter') {
            e.preventDefault()
            results[0]?.pick()
          }
        }}
      />
      <div className="mt-2 grid max-h-[min(50dvh,360px)] gap-0.5 overflow-y-auto">
        {results.map((s) => (
          <Button
            key={s.id}
            variant="nav"
            className="grid h-auto min-w-0 grid-cols-1 gap-0.5 border-0 py-2 text-left focus-visible:bg-neutral-100 focus-visible:-outline-offset-2"
            onClick={s.pick}
            data-action="pickSearch"
            title={`${s.title} · ${s.detail}`}
          >
            <span className="truncate font-medium text-ink">{s.title}</span>
            <span className="truncate text-xs font-normal text-muted">{s.detail}</span>
          </Button>
        ))}
        {search.loading ? <p role="status" className="py-3 text-xs text-muted">正在搜索…</p>
          : search.error ? <div role="alert" className="text-xs text-negative">{search.error}
            <Button size="sm" variant="ghost" onClick={search.retry}>重试</Button>
          </div> : search.next ? <Button size="sm" variant="ghost" onClick={search.more}>更多结果</Button>
            : !results.length && !search.partial && <p className="py-3 text-xs text-muted">{'find' in props && !text ? '输入关键词搜索全部会话' : '没有匹配的会话。'}</p>}
        {search.partial && <p role="status" className="text-xs text-muted">部分工作区暂时无法搜索</p>}
      </div>
    </Dialog>
  )
}
