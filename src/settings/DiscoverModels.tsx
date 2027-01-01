import { useEffect, useState } from 'react'
import { RefreshCw } from 'lucide-react'
import { Actions, Button, Checkbox, Dialog, ScrollArea, SearchInput, Select } from '@quail/ui'
import { discoverModels, type Connection } from '../lib/discovery'
import type { Model, ModelDetail, ModelKind } from '../lib/models'
import { uid } from '../lib/storage'
import { modelKindOptions } from './ModelForm'

type Props = {
  connection: Connection
  existing: Model[]
  chatOnly?: boolean
  onClose: () => void
  onAdd: (models: Model[]) => Promise<void>
  onUpdateLevels: (model: Model, levels: string[]) => Promise<void>
  onUpdateCapabilities: (model: Model, detail: ModelDetail) => Promise<void>
}

// A fresh listing is a proposal, not a settings edit. Skip fields the user
// pinned, and leave missing fields (including unknown booleans) untouched.
export function capabilityUpdate(saved: Model, detail: ModelDetail) {
  const manual = saved.overrides ?? []
  const changes: string[] = []
  const next = { ...saved }
  for (const [key, label] of [['tools', '工具调用'], ['vision', '图像输入'], ['reasoning', '推理']] as const) {
    const value = detail[key]
    if (value === undefined || value === !!saved[key] || manual.includes(key)) continue
    if (key === 'reasoning' && manual.includes('reasoningLevels')) continue
    next[key] = value
    if (key === 'reasoning') next.reasoningLevels = value ? detail.reasoningLevels : undefined
    changes.push(`${value ? '开启' : '关闭'}${label}`)
  }
  const context = manual.includes('context') ? saved.context : detail.context ?? saved.context
  const output = manual.includes('output') ? saved.output : detail.output ?? saved.output
  if (!context || !output || output <= context) {
    if (context !== saved.context) changes.push(`上下文 ${context}`)
    if (output !== saved.output) changes.push(`最大输出 ${output}`)
    next.context = context
    next.output = output
  }
  return { next, changes }
}

function importedModel(detail: ModelDetail, kind: ModelKind): Model {
  const chat = kind === 'chat'
  return {
    id: uid(),
    request: detail.id,
    name: detail.name ?? '',
    kind,
    enabled: true,
    route: chat ? detail.route : undefined,
    tools: chat && detail.tools === true,
    vision: chat && detail.vision === true,
    reasoning: chat && detail.reasoning === true,
    reasoningLevels: chat ? detail.reasoningLevels : undefined,
    context: chat || kind === 'embedding' ? detail.context ?? null : null,
    output: chat ? detail.output ?? null : null,
  }
}

function failure(err: unknown, hosted?: boolean) {
  if (hosted) return err instanceof Error && err.message ? err.message : '获取失败，请稍后重试。'
  if (err instanceof TypeError) return '连接失败，请检查服务地址、网络和跨域设置。'
  if (err instanceof SyntaxError) return '服务未返回 JSON，请检查 Base URL。'
  return err instanceof Error && err.message ? err.message : '获取失败，请稍后重试。'
}

export function DiscoverModels({ connection, existing, chatOnly, onClose, onAdd, onUpdateLevels, onUpdateCapabilities }: Props) {
  const [models, setModels] = useState<ModelDetail[] | null>(null)
  const [error, setError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [query, setQuery] = useState('')
  const [selected, setSelected] = useState(() => new Set<string>())
  const [overrides, setOverrides] = useState(() => new Map<string, ModelKind>())
  const [adding, setAdding] = useState(false)
  const [addError, setAddError] = useState('')
  const known = new Map(existing.map((m) => [m.request.trim(), m]))
  const term = query.trim().toLowerCase()
  const filtered = models?.filter((m) => `${m.id} ${m.name ?? ''}`.toLowerCase().includes(term)) ?? []
  const available = filtered.filter((m) => !known.has(m.id))
  const all = available.length > 0 && available.every((m) => selected.has(m.id))
  const chosen = models?.filter((m) => selected.has(m.id) && !known.has(m.id)) ?? []
  const kindOf = (m: ModelDetail) => chatOnly ? 'chat' : (overrides.get(m.id) ?? m.kind ?? 'chat')

  useEffect(() => {
    const controller = new AbortController()
    const timeout = window.setTimeout(() => {
      controller.abort()
      setError('请求超时，请检查服务是否可用。')
    }, 15000)
    discoverModels(connection, controller.signal)
      .then((details) => {
        if (!controller.signal.aborted) setModels(details)
      })
      .catch((err) => {
        if (controller.signal.aborted) return
        setError(failure(err, connection.hosted))
      })
      .finally(() => window.clearTimeout(timeout))
    return () => {
      controller.abort()
      window.clearTimeout(timeout)
    }
  }, [connection, attempt])

  function check(items: ModelDetail[], checked: boolean) {
    setSelected((current) => {
      const next = new Set(current)
      for (const { id } of items) {
        if (checked) next.add(id)
        else next.delete(id)
      }
      return next
    })
  }

  async function save(action: () => Promise<void>) {
    if (adding) return
    setAdding(true)
    setAddError('')
    try {
      await action()
    } catch (err) {
      setAddError(err instanceof Error && err.message ? err.message : '保存失败，请重试。')
    } finally {
      setAdding(false)
    }
  }

  function add() {
    if (!chosen.length) return
    void save(async () => {
      await onAdd(chosen.map((m) => importedModel(m, kindOf(m))))
      onClose()
    })
  }

  return (
    <Dialog id="qm-discovery" title="获取模型" open onClose={adding ? undefined : onClose}>
      {error ? (
        <p role="alert">{error}</p>
      ) : !models ? (
        <p role="status">正在获取模型…</p>
      ) : !models.length ? (
        <p role="status">提供商未返回可用模型，可手动添加。</p>
      ) : (
        <>
          <SearchInput
            autoFocus
            aria-label="搜索可用模型"
            placeholder={`搜索 ${models.length} 个模型`}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
          <div className="my-2 flex items-center justify-between gap-2">
            <Button
              size="sm"
              variant="ghost"
              data-act="select-all"
              disabled={adding || !available.length}
              onClick={() => check(available, !all)}
            >
              {all ? '取消全选' : '全选'}
            </Button>
            <span id="qm-selected" role="status" className="text-xs text-muted">已选 {chosen.length} 个</span>
          </div>
          <ScrollArea className="@container" viewportProps={{ className: 'max-h-[42dvh] pr-1.5' }}>
            {filtered.map((m) => {
              const saved = known.get(m.id)
              const added = !!saved
              const kind = kindOf(m)
              const levels = m.reasoningLevels
              const changes = connection.hosted && saved?.kind === 'chat' && kind === 'chat'
                ? capabilityUpdate(saved, m).changes : []
              const canUpdate = saved?.kind === 'chat' && kind === 'chat' && !!levels?.length &&
                !(saved.overrides?.includes('reasoning') && !saved.reasoning) &&
                (levels.length !== saved.reasoningLevels?.length || levels.some((level, i) => level !== saved.reasoningLevels?.[i]))
              const info = [
                m.name !== m.id && m.name,
                !added && (kind === 'chat' || kind === 'embedding') && m.context && `${m.context} token`,
                !added && kind === 'chat' && m.tools && '工具调用',
                !added && kind === 'chat' && m.vision && '图像输入',
                changes.join(' · '),
                canUpdate && levels.join(' / '),
                !added && kind === 'chat' && m.reasoning && '推理',
              ].filter(Boolean).join(' · ')
              return (
                <div
                  key={m.id}
                  data-request={m.id}
                  className="flex flex-wrap items-center gap-2 rounded-md px-2 py-1 hover:bg-neutral-50"
                >
                  <label className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 py-1.5 has-disabled:cursor-default has-disabled:text-muted @max-[255px]:basis-full">
                    <Checkbox
                      aria-label={m.id}
                      disabled={added || adding}
                      checked={added || selected.has(m.id)}
                      onChange={(e) => check([m], e.target.checked)}
                    />
                    <span className="min-w-0 wrap-anywhere">
                      <span>{m.id}</span>
                      {info && <span className="block text-xs text-muted">{info}</span>}
                    </span>
                  </label>
                  {!!changes.length && saved && (
                    <Button variant="ghost" size="sm" disabled={adding} data-act="update-capabilities"
                      title={changes.join(' · ')} onClick={() => void save(() => onUpdateCapabilities(saved, m))}>
                      <RefreshCw size={13} />更新能力
                    </Button>
                  )}
                  {canUpdate ? (
                    <Button variant="ghost" size="sm" disabled={adding} data-act="update-levels"
                      title={`更新思考档位：${levels.join(' / ')}`}
                      onClick={() => void save(() => onUpdateLevels(saved, levels))}>
                      <RefreshCw size={13} />更新档位
                    </Button>
                  ) : added ? (
                    !changes.length && <span className="text-xs text-muted">已添加</span>
                  ) : chatOnly ? (
                    <span className="px-1.5 text-xs text-muted">对话</span>
                  ) : (
                    <Select
                      label="模型类型"
                      aria-description={m.id}
                      size="sm"
                      variant="ghost"
                      data-act="model-kind"
                      className="w-auto gap-1 px-1.5 text-xs text-muted"
                      options={modelKindOptions}
                      value={kind}
                      disabled={adding}
                      onValueChange={(value) => setOverrides((prev) => new Map(prev).set(m.id, value as ModelKind))}
                    />
                  )}
                </div>
              )
            })}
            {!filtered.length && <p className="py-3 text-muted">没有匹配的模型</p>}
          </ScrollArea>
          {addError && <p role="alert" className="mt-2 text-xs text-[var(--q-danger)]">{addError}</p>}
        </>
      )}
      <Actions>
        <Button variant="ghost" disabled={adding} onClick={onClose}>取消</Button>
        {error || models?.length === 0 ? (
          <Button
            variant="primary"
            onClick={() => {
              setError('')
              setModels(null)
              setAttempt(attempt + 1)
            }}
          >
            重试
          </Button>
        ) : (
          models && (
            <Button variant="primary" data-act="add-models" loading={adding} disabled={!chosen.length} onClick={add}>
              添加{chosen.length ? `（${chosen.length}）` : ''}
            </Button>
          )
        )}
      </Actions>
    </Dialog>
  )
}
