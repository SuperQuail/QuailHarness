import { useConfirmation } from '../Confirmations'
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Download, Pencil, Plus, Trash2 } from 'lucide-react'
import { ProviderLogo } from '../components/ProviderLogo'
import {
  Button,
  cn,
  Dialog,
  Field,
  IconButton,
  Input,
  PageHeader,
  ScrollArea,
  SearchInput,
  SecretInput,
  Select,
  Switch,
} from '@quail/ui'
import {
  kinds,
  protocols,
  type Catalog,
  type Model,
  type ModelDetail,
  type Protocol,
  type Provider,
  type ProviderPreset,
} from '../lib/models'
import type { HostedProviderConfig } from '../lib/hostSettings'
import type { Connection } from '../lib/discovery'
import { capabilityUpdate, DiscoverModels } from './DiscoverModels'
import { ModelForm, modelDraft } from './ModelForm'
import { ProviderAuth } from './ProviderAuth'
import { useSettingsCloseGuard } from './useSettingsCloseGuard'
import { reason, selectionFor, useProviderConfig, withProvider } from './useProviderConfig'

export type HostedConfig = HostedProviderConfig

type Props = {
  active: boolean
  presets: ProviderPreset[]
  catalog: Catalog
  onChange: (next: Catalog) => void
  voiceRequest: boolean
  onVoiceDone: (modelId?: string) => void
  hostedConfig?: HostedConfig
}

const protocolOptions = Object.entries(protocols).map(([value, entry]) => ({ value, label: entry.label }))

export function orderedEntries(providers: Provider[], presets: ProviderPreset[]) {
  const configuredPresets = new Set(providers.map((p) => p.preset))
  let entries: (Provider | ProviderPreset)[] = [
    ...providers.filter((p) => p.enabled),
    ...providers.filter((p) => !p.enabled),
    ...presets.filter((p) => !configuredPresets.has(p.id)),
  ]
  // Presets with `after` stay adjacent to that anchor even once saved, so a
  // configured sibling or anchor never separates them from their anchor.
  for (const preset of presets) {
    if (!preset.after) continue
    const own = entries.filter((e) => ('models' in e ? e.preset === preset.id : e.id === preset.id))
    if (!own.length) continue
    const rest = entries.filter((e) => !own.includes(e))
    const matchesAnchor = (e: Provider | ProviderPreset) =>
      'models' in e ? e.preset === preset.after || e.id === preset.after : e.id === preset.after
    let anchor = -1
    for (let i = rest.length - 1; i >= 0; i--) {
      if (matchesAnchor(rest[i])) {
        anchor = i
        break
      }
    }
    if (anchor < 0) continue
    entries = [...rest.slice(0, anchor + 1), ...own, ...rest.slice(anchor + 1)]
  }
  return entries
}

// Token counts in a one-line summary: 400000 reads faster as 400K.
function compactTokens(n: number) {
  return n >= 1000 ? `${Math.round(n / 1000)}K` : String(n)
}

function VoiceEditor({
  providers,
  selected,
  error,
  onDone,
  onSave,
}: {
  providers: Provider[]
  selected?: Provider
  error?: string
  onDone: Props['onVoiceDone']
  onSave: (p: Provider, m: Model) => Promise<boolean>
}) {
  const [draft, setDraft] = useState(() =>
    modelDraft(selected?.enabled ? selected.id : (providers.find((p) => p.enabled)?.id ?? ''), 'tts'),
  )
  const cancel = () => onDone()
  return (
    <Dialog title="添加语音合成模型" onClose={cancel}>
      <ModelForm
        providers={providers}
        voice
        draft={draft}
        setDraft={setDraft}
        error={error}
        onCancel={cancel}
        onSave={async (p, model) => {
          if (!(await onSave(p, model))) return false
          onDone(model.id)
          return true
        }}
      />
    </Dialog>
  )
}

export function Providers({ active, presets, catalog, onChange, voiceRequest, onVoiceDone, hostedConfig }: Props) {
  const ask = useConfirmation()
  const { providers, defaultModel } = catalog
  const entries = orderedEntries(providers, presets)
  const [selection, setSelection] = useState(() => selectionFor(entries[0]))
  const { id: selected, template } = selection
  const [previous, setPrevious] = useState<string>()
  const [filter, setFilter] = useState('')
  const [search, setSearch] = useState('')
  const [editor, setEditor] = useState<ReturnType<typeof modelDraft> | null>(null)
  const [modelError, setModelError] = useState('')
  const [connection, setConnection] = useState<Connection | null>(null)
  const action = useRef(0)
  const {
    provider, removed, config, draft, stored, busy, issue, keyField, keyInput, keyVersion, clearSavedKey,
    update, autosave, reset, leave, mutate, ready, latest, configuredItem, connectionForDiscovery,
  } = useProviderConfig(selection, active, catalog, onChange, hostedConfig)
  const chatOnlyPresetIds = new Set(presets.filter((p) => p.chatOnly).map((p) => p.id))
  const selectedPresetId = provider ? provider.preset : template?.id
  const authPreset = presets.find((p) => p.auth && p.id === selectedPresetId)
  const chatOnlyModels = chatOnlyPresetIds.has(selectedPresetId ?? '')
  const signedInIds = new Set(hostedConfig?.signedIn ?? [])
  const authSignedIn = !!provider && !!authPreset && signedInIds.has(provider.id)
  const authAuthorized = !!provider && !!authPreset && !!hostedConfig && hostedConfig.configured.includes(provider.id)
  const authHiddenDelete = authSignedIn || authAuthorized
  const voiceProviders = providers.filter((p) => !chatOnlyPresetIds.has(p.preset ?? ''))
  const filtered = entries.filter((p) => p.name.toLowerCase().includes(filter.trim().toLowerCase()))
  const models =
    provider?.models.filter((m) =>
      [m.name, m.request, kinds[m.kind], m.kind]
        .join(' ')
        .toLowerCase()
        .includes(search.trim().toLowerCase()),
    ) ?? []

  useSettingsCloseGuard(!active && !!editor?.dirty, '请先在「提供商」保存或取消模型编辑。')

  useLayoutEffect(() => {
    function hide() {
      action.current++
      setConnection(null)
    }
    if (!active) hide()
    window.addEventListener('qh:settings-hide', hide)
    return () => window.removeEventListener('qh:settings-hide', hide)
  }, [active])

  useEffect(() => {
    if (provider && selection.creating) {
      setSelection(selectionFor(provider))
      setFilter('')
    } else if (!draft && !editor?.dirty) {
      const replacement = template && providers.find((p) => p.preset === template.id)
      if (removed || replacement) {
        reset()
        setSelection(selectionFor(replacement ?? entries[0]))
        setEditor(null)
        setConnection(null)
        setSearch('')
      }
    }
  }, [removed, provider, selection, template, draft, editor, providers, entries, reset])

  function show(item?: Provider | ProviderPreset) {
    reset()
    setSelection(selectionFor(item))
    setModelError('')
    setSearch('')
    setEditor(null)
    setConnection(null)
    if (!item) requestAnimationFrame(() => document.getElementById('qm-name')?.focus())
  }

  async function select(item?: Provider | ProviderPreset) {
    if (item && ('models' in item ? item.id === selected : item.id === template?.id)) return
    if (!item && !provider && !template) {
      document.getElementById('qm-name')?.focus()
      return
    }
    if (editor?.dirty && !await ask('放弃未保存的模型更改？', '放弃修改')) return
    const request = ++action.current
    try {
      await leave()
    } catch {
      return
    }
    if (request !== action.current) return
    const saved = latest.current.providers
    setPrevious(saved.find((p) => p.id === selected)?.id ?? template?.id)
    const target = item && ('models' in item
      ? saved.find((p) => p.id === item.id)
      : saved.find((p) => p.preset === item.id) ?? item)
    show(item ? target ?? saved[0] : undefined)
  }

  function changeProtocol(protocol: Protocol) {
    const preset = presets.find((p) => p.id === config.preset)
    const url = config.url.trim()
    const auto = !url || url === protocols[config.protocol].url || url === preset?.url
    update({ protocol, preset: undefined, url: auto ? protocols[protocol].url : config.url })
  }

  async function fetchModels() {
    const request = ++action.current
    try {
      const next = await connectionForDiscovery()
      if (request === action.current) setConnection(next)
    } catch {
      // Validation and host errors are displayed at the form.
    }
  }

  function discoveredProvider(current: Catalog) {
    const item = current.providers.find((p) => p.id === selected) ?? configuredItem(config)
    if (item.protocol !== connection?.protocol || item.url !== connection.url || item.preset !== connection.preset)
      throw Error('提供商已更改，请重新获取模型。')
    return item
  }

  async function updateDiscovered(model: Model, change: (saved: Model) => Model) {
    await mutate((current) => {
      const item = discoveredProvider(current)
      const saved = item.models.find(m => m.id === model.id)
      if (!saved || saved.kind !== 'chat' || saved.request !== model.request || saved.route !== model.route)
        throw Error('模型已更改，请重新获取模型。')
      const models = item.models.map(m => m === saved ? change(saved) : m)
      return withProvider(current, { ...item, models })
    })
  }

  function updateLevels(model: Model, levels: string[]) {
    return updateDiscovered(model, saved => ({ ...saved, reasoning: true, reasoningLevels: levels,
      overrides: saved.overrides?.filter(key => key !== 'reasoning' && key !== 'reasoningLevels') }))
  }

  function updateCapabilities(model: Model, detail: ModelDetail) {
    return updateDiscovered(model, saved => capabilityUpdate(saved, detail).next)
  }

  async function addModels(additions: Model[]) {
    await mutate((current) => {
      const item = discoveredProvider(current)
      const known = new Set(item.models.map((m) => m.request))
      const chatOnly = chatOnlyPresetIds.has(item.preset ?? '')
      const next = chatOnly ? additions.map((m) => ({ ...m, kind: 'chat' as const })) : additions
      const models = [...item.models, ...next.filter((m) => !known.has(m.request))]
      return withProvider(current, { ...item, models })
    })
    setSearch('')
  }

  async function changeItem(remove: boolean, model?: Model) {
    if (!provider) return
    const item = model ?? provider
    const affectsDefault = model
      ? model.id === defaultModel
      : provider.models.some((m) => m.id === defaultModel)
    if (remove || (item.enabled && (!model || affectsDefault))) {
      let message = `${remove ? '删除' : '停用'}${model ? '模型' : '提供商'}「${item.name || model?.request}」？`
      if (!model) message += ` 将影响其下全部 ${provider.models.length} 个模型。`
      if (affectsDefault) message += ' Bot 和新会话将改用首个可用的对话模型。'
      if (remove) message += ' 相关配置及未保存更改将永久移除。'
      if (!await ask(message, remove ? '删除' : '停用')) return
    }
    try {
      const deletingProvider = remove && !model
      const patch = deletingProvider && hostedConfig ? { [provider.id]: '' } : undefined
      await mutate((current) => {
        const currentProvider = current.providers.find((p) => p.id === selected)
        if (!currentProvider) throw Error('提供商已移除。')
        if (deletingProvider) return { ...current, providers: current.providers.filter((p) => p.id !== selected) }
        if (!model) return withProvider(current, { ...currentProvider, enabled: !currentProvider.enabled })
        const models = remove
          ? currentProvider.models.filter((m) => m.id !== model.id)
          : currentProvider.models.map((m) => (m.id === model.id ? { ...m, enabled: !m.enabled } : m))
        return withProvider(current, { ...currentProvider, models })
      }, patch)
      if (deletingProvider) {
        const remaining = latest.current.providers
        const preset = presets.find((p) => p.id === provider.preset)
        show(preset ?? remaining[0] ?? presets[0])
      } else if (remove && editor?.id === model?.id) setEditor(null)
    } catch {
      // Keep the selection and draft available for retry.
    }
  }

  async function openModel(model?: Model) {
    if (editor?.dirty && !await ask('放弃未保存的模型更改？', '放弃修改')) return
    const request = ++action.current
    try {
      const item = await ready()
      if (request !== action.current) return
      setEditor(modelDraft(item.id, 'chat', model))
      setModelError('')
    } catch {
      // Keep invalid provider fields in view.
    }
  }

  async function saveModel(p: Provider, model: Model) {
    const target = chatOnlyPresetIds.has(p.preset ?? '') ? { ...model, kind: 'chat' as const } : model
    try {
      await mutate((current) => {
        const item = current.providers.find((entry) => entry.id === p.id) ?? (p.id === selected && configuredItem(config))
        if (!item) throw Error('提供商已移除。')
        if (item.models.some((m) => m.id !== target.id && m.request === target.request))
          throw Error('该提供商已有相同模型 ID')
        const models = item.models.some((m) => m.id === target.id)
          ? item.models.map((m) => (m.id === target.id ? target : m))
          : [...item.models, target]
        return withProvider(current, { ...item, models })
      })
      setModelError('')
      return true
    } catch (err) {
      setModelError(reason(err))
      return false
    }
  }

  return (
    <section className="@container mx-auto w-full max-w-[960px] min-w-0 text-[13px] text-ink">
      <PageHeader title="提供商" className="flex-wrap">
        <Button variant="primary" data-act="new-provider" onClick={() => select()}>
          <Plus size={16} />
          添加提供商
        </Button>
      </PageHeader>
      <div className="settings-columns">
        <aside className="settings-list grid-rows-[auto_minmax(0,1fr)] gap-2 overflow-hidden">
          <SearchInput
            id="providerSearch"
            aria-label="搜索提供商"
            placeholder="搜索提供商"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
          <ScrollArea className="min-w-0">
            <div id="providerItems" className="flex min-w-0 flex-col gap-0.5 pr-1.5">
              {filtered.map((p) => {
                const saved = 'models' in p
                const preset = saved ? p.preset : p.id
                return (
                  <Button
                    key={saved ? p.id : 'preset:' + p.id}
                    variant="ghost"
                    data-act="pick-provider"
                    data-provider={p.id}
                    data-preset={preset}
                    data-configured={saved}
                    aria-pressed={saved ? p.id === selected : !provider && p.id === template?.id}
                    aria-label={p.name}
                    title={p.name}
                    onClick={() => select(p)}
                    className="h-9 w-full shrink-0 justify-start gap-2 rounded-md px-2 aria-pressed:bg-neutral-100 aria-pressed:font-semibold"
                  >
                    <ProviderLogo name={p.name} protocol={p.protocol} preset={preset} />
                    <span className="min-w-0 truncate text-left">{p.name}</span>
                    {saved && (
                      <span
                        aria-label={p.enabled ? '已启用' : '已停用'}
                        className={cn('ml-auto size-1.5 shrink-0 rounded-full', p.enabled ? 'bg-ink' : 'bg-neutral-300')}
                      />
                    )}
                  </Button>
                )
              })}
              {!filtered.length && (
                <p id="noProviders" className="py-2 text-muted">
                  {entries.length ? '无匹配项' : '暂无提供商'}
                </p>
              )}
            </div>
          </ScrollArea>
        </aside>
        <div className="@container min-w-0">
          <div id="qm-bar" className="flex min-h-8 flex-wrap items-center gap-2">
            <h3 className="min-w-0 flex-1 text-[15px] font-semibold wrap-anywhere">
              {provider?.name ?? template?.name ?? '添加提供商'}
              {provider?.example && <small className="font-normal text-muted"> · 示例</small>}
            </h3>
            {!issue && (
              <span id="qm-feedback" role="status" className="text-xs text-muted empty:hidden">
                {!hostedConfig && provider && !provider.example && !draft && '连接未验证'}
              </span>
            )}
            {provider ? (
              <>
                <Switch
                  data-act="toggle"
                  aria-label={`启用 ${provider.name}`}
                  checked={provider.enabled}
                  disabled={busy || (authPreset ? !authAuthorized : false)}
                  onCheckedChange={() => changeItem(false)}
                />
                {!(authPreset && authHiddenDelete) && (
                  <IconButton label="删除提供商" data-act="delete" disabled={busy} onClick={() => changeItem(true)}>
                    <Trash2 size={16} />
                  </IconButton>
                )}
              </>
            ) : (
              !template && entries.length > 0 && (
                <Button
                  data-act="cancel-provider"
                  disabled={busy}
                  onClick={() => show(entries.find((p) => p.id === previous) ?? entries[0])}
                >
                  取消
                </Button>
              )
            )}
          </div>
          {removed && (
            <p role="status" className="py-2 text-muted">
              提供商已在其他窗口移除。可复制草稿，或切换提供商。
            </p>
          )}
          {!authPreset ? (
          <form
            id="qm-config"
            autoComplete="off"
            onSubmit={(e) => {
              e.preventDefault()
              if (!removed) autosave()
            }}
            onBlur={(e) => {
              if (removed || !(e.target instanceof HTMLInputElement)) return
              const target = e.relatedTarget
              // Moving between connection fields keeps one debounced edit. Provider
              // and model actions flush explicitly before using that connection.
              if (target instanceof HTMLElement && (e.currentTarget.contains(target) || target.closest('[data-act]'))) return
              autosave()
            }}
          >
            <div className="mt-3 grid grid-cols-1 gap-3 @min-[280px]:grid-cols-2">
              <Field htmlFor="qm-name" label="提供商名称">
                <Input
                  id="qm-name"
                  value={config.name}
                  aria-invalid={issue?.field === 'name' || undefined}
                  aria-describedby={issue?.field === 'name' ? 'qm-feedback' : undefined}
                  placeholder="输入名称"
                  onChange={(e) => update({ name: e.target.value })}
                />
              </Field>
              <Field htmlFor="qm-protocol" label="接口协议">
                <Select
                  id="qm-protocol"
                  label="接口协议"
                  className="w-full px-[10px] font-normal"
                  panelClassName="w-[var(--q-trigger-width)] min-w-0"
                  value={config.protocol}
                  options={protocolOptions}
                  onValueChange={(value) => changeProtocol(value as Protocol)}
                />
              </Field>
              <Field htmlFor="qm-url" label="Base URL" className="col-span-full">
                <Input
                  id="qm-url"
                  value={config.url}
                  aria-invalid={issue?.field === 'url' || undefined}
                  aria-describedby={issue?.field === 'url' ? 'qm-feedback' : undefined}
                  placeholder={protocols[config.protocol].url || 'https://example.com/v1'}
                  onChange={(e) => update({ url: e.target.value })}
                />
              </Field>
              <Field htmlFor="qm-key" label="API Key（可选）" className="col-span-full">
                <div ref={keyField} className="flex items-center gap-2" onBlur={(e) => clearSavedKey(e.relatedTarget)}>
                  <SecretInput
                    key={selected + '-' + keyVersion}
                    ref={keyInput}
                    id="qm-key"
                    className="min-w-0 flex-1"
                    label="API Key"
                    aria-invalid={issue?.field === 'key' || undefined}
                    aria-describedby={issue?.field === 'key' ? 'qm-feedback' : undefined}
                    placeholder={stored ? '已配置，留空保持不变' : '无需鉴权时留空'}
                    onChange={(e) => update({}, e.target.value === '')}
                  />
                </div>
              </Field>
            </div>
            {issue && (
              <div className="mt-2 flex flex-wrap items-center gap-2 text-xs">
                <span id="qm-feedback" role="alert" className="text-[var(--q-danger)] wrap-anywhere">
                  {issue.message}
                </span>
                {draft && !issue.field && (
                  <Button size="sm" data-act="retry-provider" disabled={busy} onClick={autosave}>
                    重试
                  </Button>
                )}
                {draft && (
                  <Button size="sm" variant="ghost" data-act="discard-provider" disabled={busy} onClick={reset}>
                    放弃更改
                  </Button>
                )}
              </div>
            )}
          </form>
          ) : (
            <ProviderAuth
              key={provider?.id ?? selected}
              active={active}
              preset={authPreset}
              providerID={provider?.id ?? selected}
              signedIn={authSignedIn}
              authorized={authAuthorized}
              demo={!!hostedConfig?.demo}
              hosted={!!hostedConfig}
            />
          )}
          {active && removed && editor && !voiceRequest && (
            <ModelForm
              draft={editor}
              setDraft={setEditor}
              providers={providers}
              error="提供商已移除，无法保存此模型。"
              onCancel={() => setEditor(null)}
              onSave={() => false}
            />
          )}
          {!removed && (
            <section id="qm-models" className="mt-7 flex min-w-0 flex-col gap-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h3 className="text-[15px] font-semibold">
                  模型{' '}
                  <small id="qm-count" className="font-normal text-muted">
                    {provider?.models.length ?? 0}
                  </small>
                </h3>
                <div className="ml-auto flex flex-wrap gap-2">
                  <Button data-act="fetch-models" disabled={busy || (authPreset ? !authAuthorized : false)} onClick={fetchModels}>
                    <Download size={15} /> 获取模型
                  </Button>
                  <Button data-act="new-model" aria-haspopup="dialog" disabled={authPreset ? !authAuthorized : false} onClick={() => openModel()}>
                    <Plus size={15} /> 添加模型
                  </Button>
                </div>
              </div>
              {active && editor && !voiceRequest && (
                <ModelForm
                  key={editor.id ?? 'new'}
                  draft={editor}
                  chatOnly={chatOnlyModels}
                  isDefault={!!editor.id && editor.id === defaultModel}
                  setDraft={(value) => {
                    setEditor(value)
                    setModelError('')
                  }}
                  providers={provider ? providers : [{ id: selected, ...config, enabled: true, models: [] }]}
                  error={editor.id && !provider?.models.some(m => m.id === editor.id) ? '模型已移除，无法保存。' : modelError}
                  onCancel={() => {
                    setEditor(null)
                    setModelError('')
                  }}
                  onSave={async (p, model, more) => {
                    if (!(await saveModel(p, model))) return false
                    setSearch('')
                    if (!more) setEditor(null)
                    return true
                  }}
                />
              )}
              <SearchInput
                id="qm-search"
                aria-label="搜索模型"
                placeholder="搜索模型"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
              />
              <div id="qm-list">
                {models.map((m) => {
                  const active = provider?.enabled && m.enabled
                  const title = m.name || m.request
                  // The display name is often just the model ID in another case;
                  // the ID only earns a second mention when it says something new.
                  const info = [
                    m.name && m.request.toLowerCase() !== m.name.toLowerCase() && m.request,
                    kinds[m.kind],
                    m.tools && '工具调用',
                    m.reasoning && !m.reasoningLevels?.length && '推理',
                    m.context && `${compactTokens(m.context)} token`,
                    !m.enabled ? '已停用' : !provider?.enabled && '提供商已停用',
                  ]
                  return (
                    <div
                      key={m.id}
                      data-ref={m.id}
                      className={cn('flex flex-wrap items-center gap-1 py-2.5', !active && 'text-muted')}
                    >
                      <div className="min-w-0 flex-1 wrap-anywhere @max-[269px]:basis-full">
                        <strong>{title}</strong>
                        {m.example && !provider?.example && <small className="text-muted"> · 示例</small>}
                        <p className="text-xs text-muted">{info.filter(Boolean).join(' · ')}</p>
                      </div>
                      <Switch
                        className="mx-1 @min-[340px]:mx-2"
                        aria-label={`启用 ${title}`}
                        data-act="toggle"
                        checked={m.enabled}
                        disabled={busy}
                        onCheckedChange={() => changeItem(false, m)}
                      />
                      <IconButton
                        label="编辑模型"
                        className="@max-[340px]:size-7"
                        data-act="edit"
                        aria-haspopup="dialog"
                        onClick={() => openModel(m)}
                      >
                        <Pencil size={15} />
                      </IconButton>
                      <IconButton
                        label="删除模型"
                        className="@max-[340px]:size-7"
                        data-act="delete"
                        disabled={busy}
                        onClick={() => changeItem(true, m)}
                      >
                        <Trash2 size={15} />
                      </IconButton>
                    </div>
                  )
                })}
                {!models.length && (
                  <p className="py-4 text-muted">{search.trim() ? '没有匹配的模型' : '暂无模型'}</p>
                )}
              </div>
            </section>
          )}
        </div>
      </div>
      {connection && (
        <DiscoverModels
          connection={connection}
          existing={provider?.models ?? []}
          chatOnly={chatOnlyModels}
          onClose={() => setConnection(null)}
          onAdd={addModels}
          onUpdateLevels={updateLevels}
          onUpdateCapabilities={updateCapabilities}
        />
      )}
      {voiceRequest && (
        <VoiceEditor
          providers={voiceProviders}
          selected={chatOnlyModels ? undefined : provider}
          error={modelError}
          onDone={onVoiceDone}
          onSave={saveModel}
        />
      )}
    </section>
  )
}
