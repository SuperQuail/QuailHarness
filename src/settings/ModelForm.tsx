import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Brain, Image, RotateCcw, Wrench } from 'lucide-react'
import { Actions, Button, Dialog, Field, Input, Select, cn } from '@quail/ui'
import { capabilityFields, capabilityOverrides, kinds, type Model, type ModelDetail, type ModelKind, type Provider } from '../lib/models'
import { modelHints } from '../lib/discovery'
import { hostedSettings } from '../lib/hostSettings'
import { effortLabel, supportedLevels } from '../lib/reasoning'
import { uid } from '../lib/storage'
import { useSettingsCloseGuard } from './useSettingsCloseGuard'

export const modelKindOptions = Object.entries(kinds).map(([value, label]) => ({ value, label }))

export function modelDraft(provider: string, kind: ModelKind = 'chat', model?: Model) {
  return {
    provider,
    kind: model?.kind ?? kind,
    id: model?.id,
    request: model?.request ?? '',
    name: model?.name ?? '',
    overrides: model?.overrides ?? [],
    context: model?.context?.toString() ?? '',
    output: model?.output?.toString() ?? '',
    tools: model?.tools ?? false,
    vision: model?.vision ?? false,
    reasoning: model?.reasoning ?? false,
    reasoningLevels: model?.reasoningLevels ?? [],
    dirty: false,
  }
}

type Draft = ReturnType<typeof modelDraft>
const capabilities = [
  { key: 'vision', label: '图像输入', icon: Image },
  { key: 'tools', label: '工具调用', icon: Wrench },
  { key: 'reasoning', label: '推理', icon: Brain },
] as const

function capabilityValues(draft: Draft) {
  const { vision, tools, reasoning, reasoningLevels, context, output, overrides } = draft
  return { vision, tools, reasoning, reasoningLevels, context, output, overrides }
}

// Do not update the draft from an async callback. Keep hints tied to the exact
// connection and ID, then layer edits (even false and empty) over the result.
function useModelHints(provider: Provider | undefined, request: string) {
  const [result, setResult] = useState<{ key: string; detail: ModelDetail }>()
  const { id, protocol, url, preset } = provider ?? {}
  const key = hostedSettings && id && protocol && url && request ? JSON.stringify([id, protocol, url, preset, request]) : ''
  useEffect(() => {
    if (!key || !id || !protocol || !url) return
    const controller = new AbortController()
    const timer = window.setTimeout(async () => {
      const detail = await modelHints({ id, protocol, url, preset }, request, controller.signal).catch(() => ({ id: request }))
      if (!controller.signal.aborted) setResult({ key, detail })
    }, 250)
    return () => {
      window.clearTimeout(timer)
      controller.abort()
    }
  }, [key, id, protocol, url, preset, request])
  return { pending: !!key && result?.key !== key, detail: result?.key === key ? result.detail : undefined }
}

function withHints(draft: Draft, detail: ModelDetail) {
  const manual = draft.overrides
  return {
    ...draft,
    tools: manual.includes('tools') ? draft.tools : !!detail.tools,
    vision: manual.includes('vision') ? draft.vision : !!detail.vision,
    reasoning: manual.includes('reasoning') ? draft.reasoning : !!detail.reasoning,
    reasoningLevels: manual.includes('reasoningLevels') ? draft.reasoningLevels : detail.reasoningLevels ?? [],
    context: manual.includes('context') ? draft.context : detail.context?.toString() ?? '',
    output: manual.includes('output') ? draft.output : detail.output?.toString() ?? '',
  }
}

type Props = {
  providers: Provider[]
  voice?: boolean
  chatOnly?: boolean
  isDefault?: boolean
  draft: Draft
  setDraft: (value: Draft) => void
  error?: string
  onCancel: () => void
  onSave: (provider: Provider, model: Model, more: boolean) => boolean | Promise<boolean>
}

export function ModelForm({ providers, voice, chatOnly, isDefault, draft: raw, setDraft, error, onCancel, onSave }: Props) {
  const form = useRef<HTMLFormElement>(null)
  const [message, setMessage] = useState('')
  const [saving, setSaving] = useState(false)
  const [problem, setProblem] = useState('')
  const [confirm, setConfirm] = useState<'discard' | 'changeType'>()
  const keepEditing = useRef<HTMLButtonElement>(null)
  const editing = !!raw.id && !voice
  const kind = voice ? 'tts' : chatOnly ? 'chat' : raw.kind
  const chat = kind === 'chat'
  const hasLimits = chat || kind === 'embedding'
  const provider = providers.find((p) => p.id === raw.provider && (!voice || p.enabled))
  const saved = provider?.models.find(m => m.id === raw.id)
  const same = saved?.request === raw.request.trim() && saved.kind === kind
  const { pending, detail } = useModelHints(provider, chat && !same ? raw.request.trim() : '')
  const draft = detail ? withHints(raw, detail) : raw
  const declared = same ? saved.reasoningLevels : detail?.reasoningLevels
  const levels = provider ? supportedLevels(provider, draft.request, declared) : []
  const base = modelDraft(draft.provider, kind, saved)
  const initial = detail ? withHints(base, detail) : base
  const reset = capabilityValues(initial)
  const changed = initial.overrides.join() !== draft.overrides.join() || capabilities.some(({ key }) => initial[key] !== draft[key]) ||
    initial.context !== draft.context || initial.output !== draft.output ||
    levels.some(level => initial.reasoningLevels.includes(level) !== draft.reasoningLevels.includes(level))
  const modified = changed || draft.request !== initial.request || draft.name !== initial.name || kind !== initial.kind
  const unsaved = editing ? modified : draft.dirty
  useLayoutEffect(() => {
    // After “保存并继续”, wait for the fresh draft and enabled fieldset before focusing.
    if (!editing && !saving && !draft.dirty) form.current?.querySelector<HTMLInputElement>('#qm-request')?.focus()
  }, [editing, saving, draft.dirty])
  useLayoutEffect(() => {
    if (confirm) keepEditing.current?.focus()
  }, [confirm])
  useSettingsCloseGuard(saving || unsaved, '请先保存或取消模型编辑。', () => {
    if (!saving) {
      setConfirm(undefined)
      setMessage('请先保存或取消编辑。')
    }
  })

  function cancel() {
    if (saving) return
    if (confirm) return setConfirm(undefined)
    if (!voice && unsaved) setConfirm('discard')
    else onCancel()
  }

  function update(values: Partial<Draft>) {
    const overrides = values.overrides ?? capabilityFields.filter(field => raw.overrides.includes(field) || Object.hasOwn(values, field))
    setDraft({ ...raw, ...values, overrides, dirty: true })
    setMessage('')
    setProblem('')
    setConfirm(undefined)
  }

  function fail(message: string, field?: string) {
    setMessage(message)
    setProblem(field ?? '')
    if (field) requestAnimationFrame(() => form.current?.querySelector<HTMLElement>(`#qm-${field}`)?.focus())
  }

  async function save(more: boolean, confirmed = false) {
    if (pending || saving || (confirm && !confirmed)) return
    if (!provider) return fail(voice ? '请选择已启用的提供商' : '提供商已移除', 'target')
    const current = provider.models.find((m) => m.id === draft.id)
    if (draft.id && !current) return fail('模型已移除，请取消编辑')
    const request = draft.request.trim()
    if (!request) return fail('请输入模型 ID', 'request')
    if (provider.models.some((m) => m !== current && m.request.trim() === request)) {
      return fail('该提供商已有相同模型 ID', 'request')
    }
    const limits: Pick<Model, 'context' | 'output'> = { context: null, output: null }
    for (const field of ['context', 'output'] as const) {
      const raw = draft[field].trim()
      if (!hasLimits || (!chat && field === 'output') || !raw) continue
      const value = Number(raw)
      if (!/^\d+$/.test(raw) || !Number.isSafeInteger(value) || value <= 0)
        return fail('token 数须为正整数', field)
      limits[field] = value
    }
    if (limits.context && limits.output && limits.output > limits.context)
      return fail('最大输出不能超过上下文上限', 'output')
    const model: Model = {
      id: current?.id ?? uid(),
      enabled: current?.enabled ?? true,
      request,
      route: chat && request === current?.request ? current.route : undefined,
      name: draft.name.trim(),
      kind,
      overrides: chat ? capabilityOverrides(draft.overrides) : undefined,
      tools: chat && draft.tools,
      vision: chat && draft.vision,
      reasoning: chat && draft.reasoning,
      reasoningLevels: chat && draft.reasoning
        ? draft.reasoningLevels.filter((level) => levels.includes(level))
        : undefined,
      example: false,
      ...limits,
    }
    if (isDefault && !chat && !confirmed) {
      setConfirm('changeType')
      return
    }
    setConfirm(undefined)
    setSaving(true)
    let ok = false
    try {
      ok = await onSave(provider, model, more)
    } catch (err) {
      setMessage(err instanceof Error && err.message ? err.message : '保存失败，请重试。')
    } finally {
      setSaving(false)
    }
    if (ok && more) {
      setDraft(modelDraft(provider.id, kind))
      setMessage('已添加')
    }
  }

  const actions = confirm ? (
    <Actions className="mt-0" status={<span role="alert">{confirm === 'discard'
      ? '放弃未保存的更改？' : '更改类型后，Bot 和新会话将改用首个可用的对话模型。'}</span>}>
      <Button variant="ghost" ref={keepEditing} onClick={() => setConfirm(undefined)}>继续编辑</Button>
      {confirm === 'discard'
        ? <Button variant="danger" onClick={onCancel}>放弃更改</Button>
        : <Button variant="primary" onClick={() => save(false, true)}>确认保存</Button>}
    </Actions>
  ) : (
    <Actions className={voice ? undefined : 'mt-0'}>
      <div className="mr-auto flex min-w-0 items-center gap-1 text-xs text-muted">
        {changed && chat && !saving && (
          <Button size="sm" variant="ghost" aria-label={editing ? '还原能力设置' : '重置'} title={editing ? '还原能力设置' : '重置'}
            className="-ml-1 mr-1 gap-1 px-1 font-normal text-muted" onClick={() => update(reset)}>
            <RotateCcw size={13} />{editing ? '还原' : '重置'}
          </Button>
        )}
        <span id="qm-error" role="status" className={cn('wrap-anywhere', (error || (message && message !== '已添加')) && 'text-negative')}>
          {voice && !providers.some((p) => p.enabled)
            ? '请先启用提供商'
            : message || (saving ? '正在保存…' : pending ? '正在识别模型能力…' : error)}
        </span>
      </div>
      <div className="flex max-w-full flex-wrap justify-end gap-2">
        <Button variant="ghost" data-act="cancel-model" disabled={saving} onClick={cancel}>取消</Button>
        {!voice && !editing && (
          <Button data-act="more" disabled={pending || saving} onClick={() => save(true)}>保存并继续</Button>
        )}
        <Button type="submit" form="qm-model-form" variant="primary" disabled={pending || saving || (!!voice && !provider) || (editing && !saved)}>
          {voice ? '保存并选用' : editing ? '保存' : '保存模型'}
        </Button>
      </div>
    </Actions>
  )

  const fields = (
    <div id="qm-editor" className="@container">
      <form id="qm-model-form" ref={form} autoComplete="off" onSubmit={(event) => {
        event.preventDefault()
        void save(false)
      }}>
        <fieldset disabled={saving} className="qm-fields">
          {voice && (
            <Field htmlFor="qm-target" label="提供商">
              <Select id="qm-target" label="提供商" placeholder="请选择已启用的提供商" value={provider?.id ?? ''}
                options={providers.filter((p) => p.enabled).map((p) => ({ value: p.id, label: p.name }))}
                onValueChange={(provider) => update({ provider })} />
            </Field>
          )}
          <Field htmlFor="qm-request" label="模型 ID" className={voice ? undefined : 'col-span-full'}>
            <Input id="qm-request" data-autofocus={!editing || undefined} value={draft.request}
              aria-invalid={problem === 'request' || undefined} aria-describedby={problem === 'request' ? 'qm-error' : undefined}
              className="font-mono text-[13px]" onChange={(e) => update({ request: e.target.value })} />
          </Field>
          <Field htmlFor="qm-display" label="显示名称" className={voice ? 'col-span-full' : undefined}>
            <Input id="qm-display" placeholder={draft.request || '同模型 ID'} value={draft.name}
              data-autofocus={editing || undefined} onChange={(e) => update({ name: e.target.value })} />
          </Field>
          {!voice && !chatOnly && (
            <Field htmlFor="qm-kind" label="类型">
              <Select id="qm-kind" label="类型" value={kind} options={modelKindOptions}
                onValueChange={(value) => update({ kind: value as ModelKind })} />
            </Field>
          )}
        </fieldset>

        {chat && (
          <div className="qm-choices">
            <div role="group" aria-labelledby="qm-capabilities-label" className="model-choice-row">
              <span id="qm-capabilities-label">模型能力</span>
              <div className="model-tags">
                {capabilities.map(({ key, label, icon: Icon }) => (
                  <Button key={key} id={'qm-' + key} size="sm" variant="ghost" disabled={saving}
                    aria-pressed={draft[key]} onClick={() => update({ [key]: !draft[key] })}>
                    <Icon size={14} aria-hidden />{label}
                  </Button>
                ))}
              </div>
            </div>
            {draft.reasoning && (
              <div role="group" aria-labelledby="qm-levels-label" className="model-choice-row">
                <span id="qm-levels-label">思考等级</span>
                <div className="min-w-0">
                  <div className="model-tags">
                    {levels.map(level => {
                      const selected = draft.reasoningLevels.includes(level)
                      return (
                        <Button key={level} size="sm" variant="ghost" aria-pressed={selected} data-effort={level}
                          className="max-w-full" title={level}
                          disabled={saving} onClick={() => update({ reasoningLevels: selected
                            ? draft.reasoningLevels.filter(v => v !== level)
                            : [...draft.reasoningLevels, level] })}>
                          <span className="truncate">{effortLabel(level)}</span>
                        </Button>
                      )
                    })}
                  </div>
                  {!levels.some(level => draft.reasoningLevels.includes(level)) && (
                    <p className="mt-1 text-xs text-muted">使用模型默认设置</p>
                  )}
                </div>
              </div>
            )}
          </div>
        )}

        {hasLimits && (
          <fieldset disabled={saving} className="qm-fields qm-limits">
            {(['context', 'output'] as const).map(field => (chat || field === 'context') && (
              <Field key={field} htmlFor={'qm-' + field} label={field === 'context' ? '上下文上限' : '最大输出'}
                className={chat ? undefined : 'col-span-full'}>
                <div className="relative">
                  <Input id={'qm-' + field} inputMode="numeric" placeholder="默认" className="w-full pr-16 tabular-nums"
                    value={draft[field]} aria-invalid={problem === field || undefined}
                    aria-describedby={problem === field ? 'qm-error' : undefined}
                    onChange={(e) => update({ [field]: e.target.value })} />
                  <span className="pointer-events-none absolute inset-y-0 right-3 flex items-center text-xs text-muted">tokens</span>
                </div>
              </Field>
            ))}
          </fieldset>
        )}
        {voice && actions}
      </form>
    </div>
  )
  if (voice) return fields
  return (
    <Dialog
      open
      title={editing ? '编辑模型' : '添加模型'}
      className="compact-dialog model-dialog"
      onClose={cancel}
      footer={actions}
    >
      {fields}
    </Dialog>
  )
}
