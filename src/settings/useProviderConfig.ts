import { useLayoutEffect, useRef, useState } from 'react'
import type { Connection } from '../lib/discovery'
import { currentHostDocument, registerProviderFlush, type HostedProviderConfig } from '../lib/hostSettings'
import { chatDefaultID, validUrl, type Catalog, type Provider, type ProviderPreset } from '../lib/models'
import { uid } from '../lib/storage'

type Config = Pick<Provider, 'name' | 'protocol' | 'url' | 'preset'>
type Selection = { id: string; creating: boolean; template?: ProviderPreset }
type KeyChange = { clear: boolean; sending?: boolean; queued?: string }
type Draft = { config: Config; secret?: KeyChange }
type Issue = { message: string; field?: 'name' | 'url' | 'key' }

export function selectionFor(item?: Provider | ProviderPreset): Selection {
  return item && 'models' in item
    ? { id: item.id, creating: false }
    : { id: uid(), creating: true, template: item }
}

export function withProvider(catalog: Catalog, item: Provider): Catalog {
  const { providers } = catalog
  return {
    ...catalog,
    providers: providers.some((p) => p.id === item.id)
      ? providers.map((p) => (p.id === item.id ? item : p))
      : [...providers, item],
  }
}

export function reason(err: unknown) {
  return err instanceof Error && err.message ? err.message : '保存失败，请重试。'
}

function sameEndpoint(a: Pick<Config, 'protocol' | 'url'>, b: Pick<Config, 'protocol' | 'url'>) {
  // Match the host's cosmetic normalization without folding paths, ports or
  // encoded segments. Changing a path requires a new credential.
  const normalized = (url: string) => url.trim().replace(/^(https?:\/\/[^/]+)/i, s => s.toLowerCase()).replace(/\/+$/, '')
  return a.protocol === b.protocol && normalized(a.url) === normalized(b.url)
}

export function useProviderConfig(
  selection: Selection,
  active: boolean,
  catalog: Catalog,
  onChange: (catalog: Catalog) => void,
  hostedConfig?: HostedProviderConfig,
) {
  const { id, template, creating } = selection
  const provider = catalog.providers.find((p) => p.id === id)
  const source = provider ?? template
  const [draft, setDraft] = useState<Config | null>(null)
  const [issue, setIssue] = useState<Issue | null>(null)
  const [busy, setBusy] = useState(false)
  const [keyVersion, setKeyVersion] = useState(0)
  const keyField = useRef<HTMLDivElement>(null)
  const keyInput = useRef<HTMLInputElement>(null)
  const previewKey = useRef<(Pick<Provider, 'id' | 'protocol' | 'url'> & { value: string }) | null>(null)
  const [previewStored, setPreviewStored] = useState(false)
  const pending = useRef<Draft | null>(null)
  const timer = useRef<number | undefined>(undefined)
  const writing = useRef<Promise<void> | null>(null)
  const latest = useRef(catalog)
  const config: Config = draft ?? {
    name: source?.name ?? '',
    protocol: source?.protocol ?? 'compatible',
    url: source?.url ?? '',
    preset: provider ? provider.preset : template?.id,
  }
  const removed = !creating && !provider
  const stored = !!provider && sameEndpoint(provider, config) &&
    (hostedConfig ? hostedConfig.configured.includes(id) : previewStored)
  const hasKey = useRef(stored)

  useLayoutEffect(() => {
    hasKey.current = stored
  }, [id, stored])

  useLayoutEffect(() => {
    latest.current = catalog
  }, [catalog])

  // The key input is uncontrolled. No plaintext goes into React state, the
  // catalog, or a per-provider cache. Remount the eye button if it was open.
  function clearInput() {
    const input = keyInput.current
    if (!input) return
    input.value = ''
    if (input.type === 'text') {
      input.type = 'pass' + 'word'
      setKeyVersion((v) => v + 1)
    }
  }

  // Saving and leaving the field can happen in either order. Keep the live
  // edit (including its caret) while the input or its reveal button has focus.
  function clearSavedKey(focus: Element | null) {
    if (!pending.current?.secret && !keyField.current?.contains(focus)) clearInput()
  }

  function forgetPreviewKey() {
    previewKey.current = null
    setPreviewStored(false)
  }

  function forgetKey() {
    clearInput()
    forgetPreviewKey()
  }

  function stopTimer() {
    window.clearTimeout(timer.current)
    timer.current = undefined
  }

  function reset() {
    stopTimer()
    forgetKey()
    pending.current = null
    setDraft(null)
    setIssue(null)
  }

  function fail(message: string, field?: Issue['field']): never {
    setIssue({ message, field })
    throw Error(message)
  }

  function configuredItem(values: Config): Provider {
    const providers = latest.current.providers
    const current = providers.find((p) => p.id === id)
    if (!creating && !current) fail('提供商已移除，请放弃更改。')
    const name = values.name.trim()
    const url = values.url.trim()
    if (!name) fail('请输入提供商名称', 'name')
    if (providers.some((p) => p.id !== id && p.name === name)) fail('提供商名称已存在', 'name')
    if (!validUrl(url)) fail('请输入 HTTP(S) 地址，不能包含用户信息、查询参数或片段', 'url')
    return {
      id,
      enabled: current?.enabled ?? true,
      models: current && (!sameEndpoint(current, values) || current.preset !== values.preset)
        ? current.models.map((model) => ({ ...model, route: undefined }))
        : current?.models ?? [],
      ...values,
      name,
      url,
      example: false,
    }
  }

  async function persist(catalog: Catalog, secrets?: Record<string, string>) {
    const next = { ...catalog, defaultModel: chatDefaultID(catalog.providers, catalog.defaultModel) }
    if (hostedConfig) {
      await hostedConfig.save(next, secrets)
      // A real host publishes its canonical snapshot on success. Replaying the
      // pre-save catalog here could undo normalization or a newer binding.
      const saved = currentHostDocument()
      if (saved) {
        latest.current = saved.catalog
        return
      }
    }
    onChange(next)
    latest.current = next
  }

  function keyPatch(item: Provider, change?: KeyChange) {
    if (!change) return
    if (change.clear) return hostedConfig ? { [id]: '' } : undefined
    const value = change.queued ?? keyInput.current?.value
    change.queued = undefined
    if (!value) fail('请重新输入密钥，或放弃更改。', 'key')
    if (/[^!-~]/.test(value)) fail('密钥不能包含空白、控制字符或非 ASCII 字符', 'key')
    if (hostedConfig) return { [id]: value }
    // The prototype fetches directly. Bind its only temporary key to this
    // connection, even if the provider changes in another window.
    previewKey.current = { id, protocol: item.protocol, url: item.url, value }
    setPreviewStored(true)
  }

  async function saveDraft(edit: Draft) {
    const item = configuredItem(edit.config)
    const change = edit.secret
    const patch = keyPatch(item, change)
    if (change) change.sending = true
    try {
      await persist(withProvider(latest.current, item), patch)
    } catch (err) {
      if (change && !change.clear && change === pending.current?.secret && !keyInput.current?.value)
        fail(`${reason(err)} 请重新输入密钥。`, 'key')
      throw err
    } finally {
      if (change) change.sending = false
    }
    // A new edit may share the same key but have a newer name. Acknowledge
    // only the fields actually submitted, never replace the newer draft.
    if (change && pending.current?.secret === change) {
      if (hostedConfig) hasKey.current = !change.clear
      pending.current.secret = undefined
      clearSavedKey(document.activeElement)
    }
    if (pending.current === edit) {
      pending.current = null
      setDraft(null)
    }
  }

  function run(work: () => Promise<void>) {
    setBusy(true)
    setIssue(null)
    const result = work()
      .catch((err) => {
        setIssue((current) => current ?? { message: reason(err) })
        throw err
      })
      .finally(() => {
        writing.current = null
        setBusy(false)
      })
    writing.current = result
    return result
  }

  async function flush(force = true) {
    stopTimer()
    while (writing.current || pending.current) {
      const edit = pending.current
      if (writing.current) await writing.current
      else if (edit) await run(() => saveDraft(edit))
      if (!force && timer.current !== undefined) return
    }
  }

  function autosave() {
    void flush(false).catch(() => {})
  }

  function update(values: Partial<Config>, clear?: boolean) {
    const current = pending.current?.config ?? config
    const next = { ...current, ...values }
    let secret = pending.current?.secret
    if (!sameEndpoint(current, next)) {
      forgetKey()
      secret = provider || secret ? { clear: true } : undefined
    } else if (clear !== undefined) {
      // Backspacing to empty clears the credential too, but remounting a
      // revealed input here would take focus away before the next keystroke.
      if (clear) forgetPreviewKey()
      secret = { clear }
    }
    pending.current = { config: next, secret }
    setDraft(next)
    setIssue(null)
    stopTimer()
    timer.current = window.setTimeout(autosave, 450)
  }

  async function leave() {
    // A new key may be waiting for an earlier write. Only in that case move
    // it out of the input until the serial queue can hand it to the host.
    const change = pending.current?.secret
    if (writing.current && change && !change.clear && !change.sending && keyInput.current?.value)
      change.queued = keyInput.current.value
    const done = flush()
    forgetKey()
    try {
      await done
    } finally {
      if (change) change.queued = undefined
      if (previewKey.current) forgetKey()
    }
  }

  useLayoutEffect(() => {
    if (!active) return
    return registerProviderFlush(leave)
  })

  useLayoutEffect(() => {
    if (!active) {
      if (pending.current) void leave().catch(() => {})
      else forgetKey()
    }
    window.addEventListener('qh:settings-hide', forgetKey)
    return () => window.removeEventListener('qh:settings-hide', forgetKey)
  }, [active])
  useLayoutEffect(() => stopTimer, [])

  // Every model operation builds from the latest committed catalog, including
  // edits that were still being saved when the user clicked the action.
  async function mutate(build: (current: Catalog) => Catalog, secrets?: Record<string, string>) {
    do {
      await flush()
    } while (writing.current || pending.current)
    await run(async () => persist(build(latest.current), secrets))
  }

  async function ready() {
    await flush()
    return latest.current.providers.find((p) => p.id === id) ?? configuredItem(config)
  }

  async function connectionForDiscovery(): Promise<Connection> {
    const item = await ready()
    const saved = latest.current.providers.some((p) => p.id === id)
    const useStored = saved && hasKey.current
    return {
      protocol: item.protocol,
      url: item.url,
      hosted: !!hostedConfig,
      providerID: hostedConfig && saved ? id : undefined,
      preset: item.preset,
      get token() {
        if (hostedConfig) return useStored ? undefined : ''
        const key = previewKey.current
        return key?.id === id && sameEndpoint(item, key) ? key.value : undefined
      },
    }
  }

  return {
    provider, removed, config, draft, stored, busy, issue, keyField, keyInput, keyVersion, clearSavedKey,
    update, autosave, reset, leave, mutate, ready, latest, configuredItem, connectionForDiscovery,
  }
}
