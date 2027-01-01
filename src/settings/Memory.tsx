import { useConfirmation } from '../Confirmations'
import { useMemo, useRef, useState } from 'react'
import { Pencil, Trash2 } from 'lucide-react'
import {
  Actions,
  Button,
  IconButton,
  PageHeader,
  SearchInput,
  Select,
  SettingRow,
  Switch,
  Textarea,
} from '@quail/ui'
import { keys } from '../lib/preferences'
import { load, store, uid } from '../lib/storage'
import { flushHostSettings, hostedSettings, saveHostSettings, useHostDocument } from '../lib/hostSettings'
import type { ModelOption } from '../lib/models'
import { call } from '../workspace/host'
import { ModelPicker } from './Preferences'
import { PROJECTS } from '../workspace/examples'

interface Note {
  id: string
  scope: string
  body: string
  time: number
}
// The stored scope and the host's memorySearch contract use the same key.
const botScope = '全局 Bot'
const scopeLabel = (value: string) => value === botScope ? 'Bot' : value === 'Bot' ? 'Bot（项目）' : value
const localScopes = [...PROJECTS.map((p) => p.name), botScope]

type Props = {
  enabled: boolean
  onChange: (value: boolean) => void
  models: ModelOption[]
  selected: string
  onSelect: (id: string) => void
}
export function Memory({ enabled, onChange, selected, models, onSelect }: Props) {
  const ask = useConfirmation()
  const host = useHostDocument()
  // With a host the notes and the project list come from the host document;
  // the prototype page keeps its own local list.
  const scopes = useMemo(
    () => (host.hosted ? [...host.projects.map((project) => project.name), botScope] : localScopes),
    [host.hosted, host.projects],
  )
  const scopeOptions = [...new Set(scopes)].map((value) => ({ value, label: scopeLabel(value) }))
  const [local, setLocal] = useState<Note[]>(() => {
    if (hostedSettings) return []
    const data = load<Note[]>(keys.memory, [])
    return Array.isArray(data) ? data.filter((n) => n && typeof n.body === 'string') : []
  })
  const notes = host.hosted ? (host.document?.memories ?? []) : local
  const [query, setQuery] = useState('')
  const [filter, setFilter] = useState('')
  const [editing, setEditing] = useState('')
  const [scope, setScope] = useState(() => scopes[0] ?? botScope)
  const [body, setBody] = useState('')
  const [error, setError] = useState('')
  const textbox = useRef<HTMLTextAreaElement>(null)
  const [ranked, setRanked] = useState<{ query: string; filter: string; model: string; version: number; ids: string[] }>()
  const [searching, setSearching] = useState(false)
  const [searchError, setSearchError] = useState('')
  const ids = ranked && ranked.query === query && ranked.filter === filter && ranked.model === selected && ranked.version === host.version ? ranked.ids : undefined
  const visible = ids ? ids.flatMap((id) => notes.filter((n) => n.scope === filter && n.id === id)) : notes.filter(
    (n) => (!filter || n.scope === filter) && n.body.toLowerCase().includes(query.trim().toLowerCase()),
  )
  async function semanticSearch() {
    if (searching || !selected || !filter || !query.trim()) return
    setSearchError('')
    const candidates = notes.filter(n => n.scope === filter)
    if (!candidates.length) return setSearchError('当前范围没有记忆')
    if (scopes.filter(s => s === filter).length !== 1) return setSearchError('存在同名范围，请先重命名项目')
    if (!await ask('将搜索词和「' + scopeLabel(filter) + '」范围内的记忆发送至选定的向量模型进行检索？', '发送并检索')) return
    setSearching(true)
    try {
      await flushHostSettings()
      const result = await call<{ ids: string[]; version: number }>('memorySearch', { name: filter, text: query.trim(), modelID: selected })
      setRanked({ query, filter, model: selected, version: result.version, ids: result.ids })
    } catch (err) {
      setSearchError(err instanceof Error ? err.message : '向量检索失败')
    } finally {
      setSearching(false)
    }
  }
  function edit(note?: Note) {
    setEditing(note?.id || '')
    setScope(note?.scope || filter || scopes[0])
    setBody(note?.body || '')
    setError('')
    if (note) textbox.current?.focus()
  }
  async function persist(list: Note[]) {
    if (hostedSettings) {
      try {
        await saveHostSettings((document) => ({ ...document, memories: list }))
        setError('')
        return true
      } catch (e) {
        setError(e instanceof Error ? e.message : '保存失败')
        return false
      }
    }
    if (!store(keys.memory, list)) {
      setError('本机存储不可用，未保存')
      return false
    }
    setLocal(list)
    setError('')
    return true
  }
  return (
    <>
      <PageHeader title="记忆" />
      {host.hosted && <SettingRow label="向量模型" htmlFor="embeddingModel">
        <ModelPicker id="embeddingModel" label="向量模型" className="w-[min(52%,280px)]" value={selected} onSelect={onSelect} models={models} empty="不使用" />
      </SettingRow>}
      <SettingRow label="允许「历史对话」模式使用项目记忆">
        <Switch id="allowMemory" aria-label="使用长期记忆" checked={enabled} onCheckedChange={onChange} />
      </SettingRow>
      <form
        className="mt-2 border-b border-line pb-6"
        onSubmit={async (e) => {
          e.preventDefault()
          if (!body.trim()) return
          const note = { id: editing || uid(), body: body.trim(), scope, time: Date.now() }
          if (!(await persist([note, ...notes.filter((n) => n.id !== note.id)]))) return
          setEditing('')
          setBody('')
          setQuery('')
          if (filter) setFilter(scope)
        }}
      >
        <div className="mb-3 flex items-center justify-between gap-2">
          <h3 className="text-sm font-semibold">{editing ? '编辑记忆' : '添加记忆'}</h3>
          <Select
            id="memoryScope"
            className="w-auto max-w-1/2"
            aria-label="保存范围"
            value={scope}
            onValueChange={setScope}
            options={scopeOptions}
          />
        </div>
        <Textarea
          id="memo"
          aria-label="记忆内容"
          ref={textbox}
          rows={3}
          placeholder="输入要保留的内容…"
          required
          value={body}
          onChange={(e) => setBody(e.target.value)}
        />
        <Actions status={error || undefined}>
          {editing && <Button onClick={() => edit()}>取消</Button>}
          <Button type="submit" id="saveMemo" disabled={!body.trim()} variant="primary">
            {editing ? '保存' : '添加'}
          </Button>
        </Actions>
      </form>
      <div className="mt-5 grid grid-cols-[minmax(0,1fr)_auto] gap-3">
        <SearchInput
          id="query"
          aria-label="搜索记忆"
          placeholder="搜索记忆"
          value={query}
          onChange={(e) => { setQuery(e.target.value); setRanked(undefined); setSearchError('') }}
        />
        <Select
          id="filter"
          aria-label="筛选范围"
          value={filter}
          options={[{ value: '', label: '全部范围' }, ...scopeOptions]}
          onValueChange={(value) => {
            setFilter(value)
            setRanked(undefined)
            setSearchError('')
            if (!editing) setScope(value || scopes[0])
          }}
        />
      </div>
      {host.hosted && selected && <div className="mt-2 flex items-center justify-end gap-2 text-xs text-muted">
        {searchError && <span role="alert">{searchError}</span>}
        {!filter && <span>选择范围后可用向量搜索</span>}
        {ids ? <Button size="sm" onClick={() => setRanked(undefined)}>返回关键词搜索</Button> :
          <Button size="sm" disabled={searching || !filter || !query.trim()} onClick={semanticSearch}>{searching ? '检索中…' : '向量搜索'}</Button>}
      </div>}
      <div id="memories">
        {!visible.length && (
          <p className="py-7 text-center text-muted">{query ? '没有匹配的记忆' : '暂无记忆'}</p>
        )}
        {visible.map((n) => (
          <article key={n.id} className="memoryItem flex items-start border-b border-line py-4">
            <div className="min-w-0 flex-1">
              <p className="whitespace-pre-wrap wrap-anywhere">{n.body}</p>
              <p className="mt-2 text-xs text-muted">
                {scopeLabel(n.scope)} · 手动添加 · {new Date(n.time).toLocaleDateString()}
              </p>
            </div>
            <IconButton label="编辑记忆" onClick={() => edit(n)}>
              <Pencil size={16} />
            </IconButton>
            <IconButton
              label="删除记忆"
              onClick={async () => {
                if (
                  await ask('删除这条记忆？', '删除记忆') &&
                  (await persist(notes.filter((x) => x.id !== n.id))) &&
                  editing === n.id
                )
                  edit()
              }}
            >
              <Trash2 size={16} />
            </IconButton>
          </article>
        ))}
      </div>
    </>
  )
}
