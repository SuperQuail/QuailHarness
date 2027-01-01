// Real host settings: one versioned snapshot, shared by every window of the app.
//
// The host owns the document (preferences, provider catalog, appearance,
// memories, public channel fields) and keeps credentials in a separate store.
// This module is the only place the settings UI talks to it: it loads once,
// never writes on load, serialises saves so rapid edits cannot overwrite each
// other, and reports a version conflict instead of silently discarding either
// side. Without a host (the standalone prototype pages) every hook here is
// inert and the pages keep their own local storage.
import { useCallback, useMemo, useSyncExternalStore } from 'react'
import type { Density, ThemeMode } from '@quail/ui'
import { call } from '../workspace/host'
import { modelEffort, reasoningLevels } from './reasoning'
import { approvalModelIssue, capabilityOverrides, modelOptions, protocols, kinds, type Catalog, type Model, type ModelKind, type Provider, type Protocol, type ProviderPreset } from './models'
import {
  defaults,
  modes,
  permissions,
  publicConfig,
  readEnvironment,
  readWindowsShell,
  type WindowsShell,
  type Agent,
  type Permission,
  type Preferences,
  type PublicConfig,
} from './preferences'

export interface HostNote {
  id: string
  scope: string
  body: string
  time: number
}
export interface HostAppearance {
  mode: ThemeMode
  density: Density
  accent: string
  radius: number
  railWidth?: number
  detailWidth?: number
}
export interface HostDocument {
  preferences: Preferences
  catalog: Catalog
  appearance: HostAppearance
  memories: HostNote[]
  channels: Record<string, Record<string, unknown>>
}
export interface SpeechAdapter {
  id: string
  name: string
  kind: string
  description: string
  maxSeconds: number
  captureSeconds: number
  secretKey: string
  sharedProvider: string
}
type ShellStatus = { shell: WindowsShell; available: boolean }
export interface HostSnapshot {
  shellStatus?: ShellStatus
  version: number
  document: HostDocument
  configured: string[]
  signedIn: string[]
  temporarySecrets: boolean
  presets: ProviderPreset[]
  speechAdapters: SpeechAdapter[]
  maxPermission: Permission
  demo: boolean
  model: string
  projects: { id: string; name: string }[]
}
/** The prop contract `Providers` uses to save real credentials. */
export interface HostedProviderConfig {
  configured: string[]
  signedIn?: string[]
  demo?: boolean
  temporarySecrets?: boolean
  save: (catalog: Catalog, secrets?: Record<string, string>) => Promise<void>
}

// A real host serves the bundle over loopback under the workbench route, and
// both the main window and the independent settings window open it there. The
// prototype pages are read from disk with no settings endpoint behind them, so
// they stay on their own local storage.
const workbench = /^#workbench(?:\/|$)/.test(location.hash)
export const hostedSettings = /^https?:$/.test(location.protocol) && workbench

const conflictNotice = '设置已在其他窗口修改，请重新载入。'
const detail = (error: unknown) => (error instanceof Error ? error.message : String(error))

// Permission values are ordered from least to most privileged. A host caps the
// highest one a window may ask for; the cap limits what this window grants and
// offers, but never rewrites a stored value that a read-only host cannot use.
const ranks: Record<Permission, number> = { 工作区只读: 0, 工作区读写: 1, 自动审批: 2, 完全权限: 3 }
export function permissionCeiling(max: Permission): Permission[] {
  return (Object.keys(permissions) as Permission[]).filter((value) => ranks[value] <= ranks[max])
}
/** The highest permission a host allows. */
export function clampPermission(value: Permission, max: Permission): Permission {
  return ranks[value] <= ranks[max] ? value : max
}
const readPermission = (value: unknown, fallback: Permission): Permission =>
  typeof value === 'string' && Object.hasOwn(permissions, value) ? (value as Permission) : fallback

const text = (value: unknown, fallback = '') => (typeof value === 'string' ? value : fallback)
const flag = (value: unknown) => value === true
const limit = (value: unknown) =>
  typeof value === 'number' && Number.isSafeInteger(value) && value > 0 ? value : null

interface HostState {
  shellStatus?: ShellStatus
  ready: boolean
  document: HostDocument | null
  version: number
  configured: string[]
  signedIn: string[]
  temporarySecrets: boolean
  presets: ProviderPreset[]
  speechAdapters: SpeechAdapter[]
  maxPermission: Permission
  demo: boolean
  model: string
  projects: { id: string; name: string }[]
  dirty: boolean
  saving: boolean
  conflict: boolean
  error: string
}

const initial: HostState = {
  ready: false,
  document: null,
  version: 0,
  configured: [],
  signedIn: [],
  temporarySecrets: false,
  presets: [],
  speechAdapters: [],
  maxPermission: '工作区只读',
  demo: false,
  model: '',
  projects: [],
  dirty: false,
  saving: false,
  conflict: false,
  error: '',
}

let state = initial
const listeners = new Set<() => void>()
function set(patch: Partial<HostState>) {
  state = { ...state, ...patch }
  for (const listener of listeners) listener()
}
const snapshot = () => state
function subscribe(listener: () => void) {
  listeners.add(listener)
  if (!state.ready && !state.error) void ensureLoaded()
  return () => {
    listeners.delete(listener)
  }
}
function useHostState() {
  return useSyncExternalStore(subscribe, snapshot, snapshot)
}

function parseAgent(raw: unknown): Agent | null {
  const item = raw as Partial<Agent> | null
  if (!item || typeof item.id !== 'string' || typeof item.name !== 'string') return null
  return {
    id: item.id,
    name: item.name,
    job: text(item.job),
    model: text(item.model),
    reasoningEffort: typeof item.reasoningEffort === 'string' ? item.reasoningEffort : undefined,
    prompt: text(item.prompt),
    skills: text(item.skills),
    limit: typeof item.limit === 'string' && Object.hasOwn(permissions, item.limit) ? (item.limit as Permission) : '',
    delegate: flag(item.delegate),
  }
}
function parsePreferences(raw: unknown): Preferences {
  const item = (raw ?? {}) as Partial<Preferences>
  const roles = Array.isArray(item.roles)
    ? (item.roles.map(parseAgent).filter(Boolean) as Agent[])
    : []
  return {
    fontSize: [13, 14, 15, 16].includes(Number(item.fontSize)) ? Number(item.fontSize) : defaults.fontSize,
    sendKey: item.sendKey === 'Ctrl + Enter' ? 'Ctrl + Enter' : 'Enter',
    windowsShell: readWindowsShell(item.windowsShell),
    environment: readEnvironment(item.environment),
    permission: readPermission(item.permission, defaults.permission),
    reasoningEffort: text(item.reasoningEffort),
    mode: typeof item.mode === 'string' && Object.hasOwn(modes, item.mode) ? item.mode : defaults.mode,
    roles: roles.length ? roles : defaults.roles,
    memory: flag(item.memory),
    asrAdapter: text(item.asrAdapter),
    tts: text(item.tts),
    voiceId: text(item.voiceId),
    rate: text(item.rate, defaults.rate),
  }
}
function parseModel(raw: unknown): Model | null {
  const item = raw as Partial<Model> | null
  if (!item || typeof item.id !== 'string' || typeof item.request !== 'string') return null
  const kind: ModelKind = typeof item.kind === 'string' && Object.hasOwn(kinds, item.kind) ? item.kind : 'chat'
  return {
    id: item.id,
    request: item.request,
    route: text(item.route) || undefined,
    overrides: kind === 'chat' ? capabilityOverrides(item.overrides) : undefined,
    name: text(item.name),
    kind,
    enabled: flag(item.enabled),
    tools: kind === 'chat' && flag(item.tools),
    vision: kind === 'chat' && flag(item.vision),
    reasoning: kind === 'chat' && flag(item.reasoning),
    reasoningLevels: kind === 'chat' && flag(item.reasoning) ? reasoningLevels(item.reasoningLevels) : undefined,
    context: ['chat', 'embedding'].includes(kind) ? limit(item.context) : null,
    output: kind === 'chat' ? limit(item.output) : null,
  }
}
function parseCatalog(raw: unknown): Catalog {
  const item = (raw ?? {}) as Partial<Catalog>
  const providers: Provider[] = (Array.isArray(item.providers) ? item.providers : []).flatMap((entry) => {
    const provider = entry as Partial<Provider> | null
    if (!provider || typeof provider.id !== 'string' || !provider.name) return []
    const models = (Array.isArray(provider.models) ? provider.models : [])
      .map(parseModel)
      .filter(Boolean) as Model[]
    return [
      {
        id: provider.id,
        preset: text(provider.preset) || undefined,
        name: provider.name,
        protocol: (typeof provider.protocol === 'string' && Object.hasOwn(protocols, provider.protocol)
          ? provider.protocol
          : 'compatible') as Protocol,
        url: text(provider.url),
        enabled: flag(provider.enabled),
        models,
      },
    ]
  })
  return { providers, defaultModel: text(item.defaultModel), toolModel: text(item.toolModel),
    approvalModel: text(item.approvalModel), embeddingModel: text(item.embeddingModel) }
}
function parseAppearance(raw: unknown): HostAppearance {
  const item = (raw ?? {}) as Partial<HostAppearance>
  return {
    mode: ['light', 'dark', 'system', 'custom'].includes(item.mode as string)
      ? (item.mode as ThemeMode)
      : 'light',
    density: ['compact', 'standard', 'comfortable'].includes(item.density as string)
      ? (item.density as Density)
      : 'standard',
    accent: /^#[0-9a-f]{6}$/i.test(item.accent ?? '') ? (item.accent as string) : '#3756b9',
    radius: Number.isInteger(item.radius) && Number(item.radius) >= 0 && Number(item.radius) <= 16
      ? Number(item.radius)
      : 6,
    railWidth: limit(item.railWidth) ?? undefined,
    detailWidth: limit(item.detailWidth) ?? undefined,
  }
}
function parseNotes(raw: unknown): HostNote[] {
  return (Array.isArray(raw) ? raw : []).flatMap((entry) => {
    const note = entry as Partial<HostNote> | null
    if (!note || typeof note.id !== 'string' || typeof note.body !== 'string' || !note.body) return []
    return [{ id: note.id, scope: text(note.scope), body: note.body, time: Number(note.time) || 0 }]
  })
}
function parseChannels(raw: unknown): Record<string, Record<string, unknown>> {
  const item = (raw ?? {}) as Record<string, unknown>
  const out: Record<string, Record<string, unknown>> = {}
  for (const [id, record] of Object.entries(item)) {
    if (record && typeof record === 'object' && !Array.isArray(record)) out[id] = { ...(record as object) }
  }
  return out
}
const maxPermissionOf = (value: unknown): Permission =>
  readPermission(value, '工作区只读')

interface Response {
  shellStatus?: { shell?: unknown; available?: unknown }
  version?: unknown
  document?: unknown
  configured?: unknown
  signedIn?: unknown
  notice?: unknown
  temporarySecrets?: unknown
  presets?: unknown
  speechAdapters?: unknown
  maxPermission?: unknown
  demo?: unknown
  model?: unknown
  projects?: unknown
  error?: unknown
}
function parseSnapshot(raw: Response): HostSnapshot {
  if (!raw || typeof raw.version !== 'number' || !Number.isSafeInteger(raw.version) || raw.version < 0)
    throw Error('宿主返回的设置无效')
  const maxPermission = maxPermissionOf(raw.maxPermission)
  const shell = raw.shellStatus?.shell === 'pwsh' ? 'powershell' : readWindowsShell(raw.shellStatus?.shell)
  const document = (raw.document ?? {}) as Record<string, unknown>
  return {
    version: raw.version,
    shellStatus: shell ? { shell, available: flag(raw.shellStatus?.available) } : undefined,
    document: {
      preferences: parsePreferences(document.preferences),
      catalog: parseCatalog(document.catalog),
      appearance: parseAppearance(document.appearance),
      memories: parseNotes(document.memories),
      channels: parseChannels(document.channels),
    },
    configured: Array.isArray(raw.configured)
      ? raw.configured.filter((id): id is string => typeof id === 'string')
      : [],
    signedIn: Array.isArray(raw.signedIn)
      ? raw.signedIn.filter((id): id is string => typeof id === 'string')
      : [],
    temporarySecrets: flag(raw.temporarySecrets),
    maxPermission,
    speechAdapters: (Array.isArray(raw.speechAdapters) ? raw.speechAdapters : []).flatMap((item) => {
      const maxSeconds = limit(item?.maxSeconds)
      const captureSeconds = limit(item?.captureSeconds)
      if (!text(item?.id) || !text(item.name) || !text(item.kind) || !maxSeconds || !captureSeconds) return []
      return [{ id: item.id, name: item.name, kind: item.kind, description: text(item.description),
        maxSeconds, captureSeconds, secretKey: text(item.secretKey), sharedProvider: text(item.sharedProvider) }]
    }),
    presets: (Array.isArray(raw.presets) ? raw.presets : []).flatMap((p) => {
      if (!p || !text(p.id) || !text(p.name) || !Object.hasOwn(protocols, p.protocol)) return []
      return {
        id: text(p.id),
        name: text(p.name),
        protocol: p.protocol as Protocol,
        url: text(p.url),
        auth: text(p.auth) || undefined,
        after: text(p.after) || undefined,
        loginLabel: text(p.loginLabel) || undefined,
        loginHint: text(p.loginHint) || undefined,
        chatOnly: flag(p.chatOnly) || undefined,
      }
    }),
    demo: flag(raw.demo),
    model: text(raw.model),
    projects: (Array.isArray(raw.projects) ? raw.projects : []).flatMap((entry) => {
      const project = entry as { id?: unknown; name?: unknown } | null
      return project && typeof project.id === 'string' && typeof project.name === 'string'
        ? [{ id: project.id, name: project.name }]
        : []
    }),
  }
}

// Only public settings reach the host document. Credentials travel through the
// separate `secrets` map of a dedicated save, and sample markers are dropped:
// the host has no such field and would store invented data. Values this window
// is not allowed to grant are sent back as they were, so an unrelated save on a
// read-only host never erases a permission or a role limit it cannot use.
function wireDocument(document: HostDocument) {
  const preferences = document.preferences
  const selected = modelOptions(document.catalog).find((m) => m.id === document.catalog.defaultModel)
  return {
    preferences: {
      fontSize: preferences.fontSize,
      sendKey: preferences.sendKey,
      windowsShell: preferences.windowsShell,
      environment: preferences.environment,
      permission: preferences.permission,
      reasoningEffort: modelEffort(selected, preferences.reasoningEffort),
      mode: preferences.mode,
      roles: preferences.roles.map((role) => ({
        id: role.id,
        name: role.name,
        job: role.job,
        model: role.model,
        reasoningEffort: role.reasoningEffort,
        prompt: role.prompt,
        skills: role.skills,
        limit: role.limit,
        delegate: role.delegate === true,
      })),
      memory: preferences.memory === true,
      asrAdapter: preferences.asrAdapter,
      tts: preferences.tts,
      voiceId: preferences.voiceId,
      rate: preferences.rate,
    },
    catalog: {
      defaultModel: document.catalog.defaultModel,
      toolModel: document.catalog.toolModel ?? '',
      approvalModel: document.catalog.approvalModel ?? '',
      embeddingModel: document.catalog.embeddingModel ?? '',
      providers: document.catalog.providers.map((provider) => ({
        id: provider.id,
        preset: text(provider.preset) || undefined,
        name: provider.name,
        protocol: provider.protocol,
        url: provider.url,
        enabled: provider.enabled === true,
        models: provider.models.map((model) => ({
          id: model.id,
          request: model.request,
          route: model.route,
          overrides: capabilityOverrides(model.overrides),
          name: model.name,
          kind: model.kind,
          enabled: model.enabled === true,
          tools: model.tools === true,
          vision: model.vision === true,
          reasoning: model.reasoning === true,
          reasoningLevels: model.reasoningLevels,
          context: model.context,
          output: model.output,
        })),
      })),
    },
    appearance: {
      mode: document.appearance.mode,
      density: document.appearance.density,
      accent: document.appearance.accent,
      radius: document.appearance.radius,
      railWidth: document.appearance.railWidth,
      detailWidth: document.appearance.detailWidth,
    },
    memories: document.memories.map((note) => ({
      id: note.id,
      scope: note.scope,
      body: note.body,
      time: Math.trunc(note.time),
    })),
    channels: document.channels,
  }
}
type WireDocument = ReturnType<typeof wireDocument>
/**
 * Identity of a catalog as the host stores it: sample markers are dropped and
 * the default model counts, so an equal catalog is not written twice.
 */
export function catalogKey(catalog: Catalog): string {
  const providers = catalog.providers.map((provider) => ({
    ...provider,
    example: undefined,
    models: provider.models.map((model) => ({ ...model, example: undefined })),
  }))
  return JSON.stringify({ providers, defaultModel: catalog.defaultModel, toolModel: catalog.toolModel ?? '',
    approvalModel: catalog.approvalModel ?? '', embeddingModel: catalog.embeddingModel ?? '' })
}

function apply(next: HostSnapshot, force: boolean) {
  const shared = {
    ready: true,
    version: next.version,
    shellStatus: next.shellStatus,
    configured: next.configured,
    signedIn: next.signedIn,
    temporarySecrets: next.temporarySecrets,
    presets: next.presets,
    speechAdapters: next.speechAdapters,
    maxPermission: next.maxPermission,
    demo: next.demo,
    model: next.model,
    projects: next.projects,
  }
  if (force || (!state.dirty && !state.saving)) {
    set({ ...shared, document: next.document, dirty: false, conflict: false, error: '' })
    return
  }
  // Local edits are pending: keep them and let the user decide, never merge or
  // discard a change made in another window.
  if (next.version > state.version) set({ ...shared, version: state.version, conflict: true })
}

let loading: Promise<void> | null = null
let timer: ReturnType<typeof setTimeout> | null = null
let chain: Promise<void> = Promise.resolve()
const SAVE_DELAY = 350

async function fetchSnapshot(force: boolean): Promise<void> {
  const seen = state.version
  try {
    const response = await call<Response>('settingsGet')
    if (response?.error) throw Error(String(response.error))
    const next = parseSnapshot(response)
    // A read that lands after a newer save or a newer read must not roll the
    // document back. Only an explicit reload accepts whatever the host has.
    if (!force) {
      if (next.version < state.version || next.version < seen) return
      if (next.version === state.version && state.ready) return
    }
    apply(next, force)
  } catch (error) {
    set({ error: `设置读取失败：${detail(error)}` })
  }
}
function ensureLoaded(): Promise<void> {
  if (!hostedSettings) return Promise.resolve()
  if (!loading) loading = fetchSnapshot(false).finally(() => (loading = null))
  return loading
}
// A save notification can arrive during the initial read or another window's
// refresh. Always read once more after that request, without discarding edits.
let scheduledRefresh: Promise<void> | undefined
export function refreshHostSettings(): Promise<void> {
  if (!hostedSettings) return Promise.resolve()
  if (!scheduledRefresh) {
    scheduledRefresh = Promise.all([loading, chain]).then(() => {
      scheduledRefresh = undefined
      return ensureLoaded()
    })
  }
  return scheduledRefresh
}

/** Re-read the host document, discarding local edits and any conflict. */
export async function reloadHostSettings(): Promise<void> {
  if (!hostedSettings) return
  if (timer) clearTimeout(timer)
  timer = null
  if (loading) await loading.catch(() => {})
  await chain.catch(() => {})
  await fetchSnapshot(true)
}

function schedule() {
  if (timer) clearTimeout(timer)
  timer = setTimeout(() => {
    timer = null
    void request().catch(() => {})
  }, SAVE_DELAY)
}

// One commit carries the version it was built from, the whole document and, only
// when the caller asked for it, the credentials of that same write. Commits run
// one at a time, so a debounced plain save can never swallow a credential that
// was handed to a later one.
type Mutator = (document: HostDocument) => HostDocument
type Entry =
  | { kind: 'pending' }
  | { kind: 'mutate'; mutate: Mutator; confirmed?: Permission | 'trusted_directory' }
  // Credentials are bound to the document as it read when the write was asked
  // for, so a later edit cannot send them to a different address.
  | { kind: 'bound'; mutate?: Mutator; document: WireDocument; secrets: Record<string, string> }

interface Request {
  confirmed?: Permission | 'trusted_directory'
  mutate?: Mutator
  secrets?: Record<string, string>
}

function request(edit?: Request): Promise<void> {
  if (!hostedSettings) return Promise.resolve()
  if (timer) clearTimeout(timer)
  timer = null
  let entry: Entry = { kind: 'pending' }
  // An empty string is a credential the user cleared, so every string value is
  // passed on; only a field the caller omits is left as the host has it.
  const secrets = edit?.secrets ?? {}
  const keys = Object.keys(secrets).filter((key) => typeof secrets[key] === 'string')
  if (keys.length && state.document) {
    const source = edit?.mutate ? edit.mutate(state.document) : state.document
    entry = {
      kind: 'bound',
      mutate: edit?.mutate,
      document: wireDocument(source),
      secrets: Object.fromEntries(keys.map((key) => [key, secrets[key]])),
    }
  } else if (edit?.mutate) entry = { kind: 'mutate', mutate: edit.mutate, confirmed: edit.confirmed }
  const step = chain.then(() => commit(entry))
  chain = step.catch(() => {})
  return step
}

async function commit(entry: Entry): Promise<void> {
  if (!hostedSettings || !state.document) return
  const captured = state.document
  const wasDirty = state.dirty
  const fields: Record<string, unknown> = { version: state.version }
  if (entry.kind === 'bound') {
    fields.document = entry.document
    fields.secrets = entry.secrets
  } else {
    if (entry.kind === 'pending' && !state.dirty) return
    const doc = entry.kind === 'mutate' ? entry.mutate(captured) : captured
    fields.document = wireDocument(doc)
    if (entry.kind === 'mutate' && entry.confirmed === 'trusted_directory') {
      fields.decision = 'trusted_directory'
    } else if (entry.kind === 'mutate' && entry.confirmed && doc.preferences.permission === entry.confirmed) {
      fields.decision = 'confirm'
    }
  }
  const base = state.version
  // A write carrying the current document settles the pending edits; a
  // credential write is bound to an earlier document and settles nothing.
  set({ dirty: entry.kind === 'bound' ? wasDirty : false, saving: true, error: '' })
  let next: HostSnapshot
  try {
    const response = await call<Response>('settingsSave', fields)
    if (response?.error) throw Error(String(response.error))
    next = parseSnapshot(response)
  } catch (error) {
    // The host did not take the write. Report it, keep the local document and
    // never replay credentials: the address may have changed since.
    set({
      saving: false,
      dirty: wasDirty,
      error: `设置保存失败：${detail(error)}`,
      conflict: entry.kind === 'pending' && conflicted(error),
    })
    throw error
  }
  if (next.version <= base) {
    // The host did not move forward: another window saved first.
    set({ saving: false, dirty: wasDirty, conflict: true, error: '' })
    throw Error(conflictNotice)
  }
  const shared = {
    saving: false,
    ready: true,
    version: next.version,
    shellStatus: next.shellStatus,
    configured: next.configured,
    signedIn: next.signedIn,
    temporarySecrets: next.temporarySecrets,
    presets: next.presets,
    speechAdapters: next.speechAdapters,
    maxPermission: next.maxPermission,
    demo: next.demo,
    model: next.model,
    projects: next.projects,
    conflict: false,
    error: '',
  }
  if (!state.dirty && state.document === captured) {
    // Nothing moved locally while the write was in flight: the host copy is the
    // one the page shows, including anything the host normalised.
    set({ ...shared, document: next.document, dirty: false })
  } else {
    // The page kept editing. Re-apply this write to the newer document so
    // neither change is dropped, and write it again.
    const document =
      entry.kind === 'pending' || !entry.mutate ? state.document :
        entry.kind === 'mutate' && entry.confirmed === 'trusted_directory'
          ? { ...state.document, preferences: { ...state.document.preferences, environment: {
            ...readEnvironment(state.document.preferences.environment), trusted: readEnvironment(next.document.preferences.environment).trusted,
          } } }
          : entry.mutate(state.document)
    const pending = document !== state.document || state.dirty
    set({ ...shared, document, dirty: pending })
    if (pending) schedule()
  }
  notice(next.version)
}

// The loopback endpoint answers a failed operation with 409 and does not say
// why, so a rejected write is shown as a conflict the user resolves by
// reloading rather than by retrying over someone else's change.
function conflicted(error: unknown) {
  return /\b409\b|冲突|版本/.test(detail(error))
}

// Other windows only broadcast a version; every receiver pulls the document it
// needs, so a single save cannot diverge between windows.
const bus =
  hostedSettings && typeof BroadcastChannel === 'function' ? new BroadcastChannel('quail.settings') : null
function notice(version: number) {
  try {
    bus?.postMessage({ version })
  } catch {
    /* A closed channel only means this window hears nothing new. */
  }
}
if (bus) bus.onmessage = (event: MessageEvent<{ version?: unknown }>) => {
  const version = event.data?.version
  if (typeof version !== 'number' || version > state.version || !state.ready) void refreshHostSettings()
}
if (hostedSettings) {
  const onFocus = () => { if (!loading) void refreshHostSettings() }
  window.addEventListener('focus', onFocus)
  window.addEventListener('qh:section', refreshHostSettings)
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') onFocus()
  })
}

// Provider secrets live only in the form until it explicitly hands a valid
// edit to the serial save queue. Leaving a tab must also flush that edit.
let providerFlush: (() => Promise<void>) | undefined
export function registerProviderFlush(flush: () => Promise<void>) {
  providerFlush = flush
  return () => { if (providerFlush === flush) providerFlush = undefined }
}
export async function flushProviderDraft() {
  await providerFlush?.()
}
if (hostedSettings) {
  window.addEventListener('qh:settings-hide', () => {
    void flushHostSettings().catch((error) => set({ error: detail(error) }))
  })
}

// The access-mode picker calls this only after an explicit user confirmation.
// Bind that decision to one queued mutation, never to an unrelated later save.
export function saveTrustedDirectory(mutate: Mutator) {
  return request({ confirmed: 'trusted_directory', mutate })
}

export function saveConfirmedPermission(permission: Permission) {
  return request({
    confirmed: permission,
    mutate: (doc) => ({ ...doc, preferences: { ...doc.preferences, permission } }),
  })
}

/** The working document as it stands now, outside the render cycle. */
export function currentHostDocument(): HostDocument | null {
  return state.document
}

/** Edit the working document; the host save is debounced and serialised. */
export function editHostSettings(mutate: (document: HostDocument) => HostDocument): void {
  if (!hostedSettings || !state.document) return
  const next = mutate(state.document)
  if (next === state.document) return
  set({ document: next, dirty: true, error: '' })
  schedule()
}

/**
 * Write a change to the host. The page only shows it once the host confirms it,
 * so a rejected write never looks saved. Rejects on failure or conflict.
 */
export async function saveHostSettings(
  mutate?: (document: HostDocument) => HostDocument,
  secrets?: Record<string, string>,
): Promise<void> {
  if (!hostedSettings) throw Error('当前没有可用的宿主')
  if (!state.document) throw Error('设置尚未载入')
  await request({ mutate, secrets })
}

/**
 * Wait for pending saves before the window closes. Resolves only when nothing is
 * left unwritten; a window that still holds edits or a conflict has to be told,
 * because closing would drop them.
 */
export async function flushHostSettings(): Promise<void> {
  await flushProviderDraft()
  if (!hostedSettings) return
  for (let round = 0; round < 2; round++) {
    if (timer) clearTimeout(timer)
    timer = null
    if (state.dirty && !state.conflict) void request().catch(() => {})
    await chain
    if (!state.dirty) return
  }
  if (state.conflict) throw Error(conflictNotice)
  throw Error(state.error || '设置未保存')
}

/** Save a provider catalog change, carrying credentials only on this write. */
export async function saveHostCatalog(catalog: Catalog, secrets?: Record<string, string>): Promise<void> {
  await saveHostSettings((document) => ({ ...document, catalog }), secrets)
}

export interface ProviderSignResult {
  notice: string
  aborted: boolean
}

function applyAuthSnapshot(next: HostSnapshot) {
  if (next.version >= state.version) apply(next, false)
  notice(next.version)
}

/**
 * Run a host browser sign-in and publish its resulting snapshot. The host opens
 * the system browser and saves the preset itself; tokens never reach this module.
 * Flushes pending edits first so the versioned request builds on current work.
 */
export async function signInHostProvider(
  preset: string,
  providerID: string,
  signal: AbortSignal,
): Promise<ProviderSignResult> {
  if (!hostedSettings) throw Error('当前没有可用的宿主')
  await flushHostSettings()
  if (signal.aborted) return { notice: '', aborted: true }
  const response = await call<Response>('settingsSignIn', { preset, providerID, version: state.version }, signal)
  if (response?.error) throw Error(String(response.error))
  const next = parseSnapshot(response)
  if (signal.aborted) return { notice: '', aborted: true }
  applyAuthSnapshot(next)
  return { notice: typeof response.notice === 'string' ? response.notice : '', aborted: false }
}

/** Sign out a browser-auth provider; keeps its models and disables it. */
export async function signOutHostProvider(preset: string, providerID: string): Promise<ProviderSignResult> {
  if (!hostedSettings) throw Error('当前没有可用的宿主')
  await flushHostSettings()
  const response = await call<Response>('settingsSignOut', { preset, providerID, version: state.version })
  if (response?.error) throw Error(String(response.error))
  const next = parseSnapshot(response)
  applyAuthSnapshot(next)
  return { notice: typeof response.notice === 'string' ? response.notice : '', aborted: false }
}

export interface HostSettings {
  shellStatus?: ShellStatus
  version: number
  hosted: boolean
  ready: boolean
  saving: boolean
  dirty: boolean
  conflict: boolean
  notice: string
  document: HostDocument | null
  configured: string[]
  signedIn: string[]
  temporarySecrets: boolean
  presets: ProviderPreset[]
  speechAdapters: SpeechAdapter[]
  maxPermission: Permission
  /** The permission this window may actually use, capped by the host. */
  permission: Permission
  demo: boolean
  model: string
  projects: { id: string; name: string }[]
}

/** The host document a settings page edits, or an inert placeholder. */
export function useHostDocument(): HostSettings {
  const current = useHostState()
  return {
    hosted: hostedSettings,
    shellStatus: current.shellStatus,
    version: current.version,
    ready: current.ready,
    saving: current.saving,
    dirty: current.dirty,
    conflict: current.conflict,
    notice: current.error || (current.conflict ? conflictNotice : ''),
    document: current.document,
    configured: current.configured,
    signedIn: current.signedIn,
    temporarySecrets: current.temporarySecrets,
    presets: current.presets,
    speechAdapters: current.speechAdapters,
    maxPermission: current.maxPermission,
    permission: clampPermission(current.document?.preferences.permission ?? '工作区只读', current.maxPermission),
    demo: current.demo,
    model: current.model,
    projects: current.projects,
  }
}

/** The public configuration the workbench renders with, from the host. */
export function useHostSettings() {
  const current = useHostState()
  const config = usePublicConfig(current.document, current.maxPermission)
  if (!hostedSettings) return { config: null, ready: true, error: '', maxPermission: current.maxPermission, approvalIssue: '', version: 0, model: '' }
  return {
    config,
    version: current.version,
    model: current.model,
    maxPermission: current.maxPermission,
    approvalIssue: approvalModelIssue(current.document?.catalog.approvalModel, config?.models ?? [], current.demo),
    ready: current.ready,
    error: current.error || (current.conflict ? conflictNotice : ''),
  }
}

// Keyed on the document identity, so a snapshot that only moves the version
// keeps the same config object and the workbench is re-rendered instead of
// rebuilt. The permission a window runs with never exceeds the host cap, even
// when the stored preference asks for more.
function usePublicConfig(document: HostDocument | null, max: Permission): PublicConfig | null {
  const permission = document ? clampPermission(document.preferences.permission, max) : null
  return useMemo(
    () =>
      document && permission
        ? publicConfig({
            ...document.preferences,
            permission,
            models: modelOptions(document.catalog),
            defaultModel: document.catalog.defaultModel,
          })
        : null,
    [document, permission],
  )
}

/** Appearance from the host document, or the prototype defaults. */
export function useHostAppearance(): {
  hosted: boolean
  value: HostAppearance | null
  change: (next: Partial<HostAppearance>) => void
} {
  const current = useHostState()
  const change = useCallback(
    (next: Partial<HostAppearance>) =>
      editHostSettings((document) => ({
        ...document,
        appearance: { ...document.appearance, ...next },
      })),
    [],
  )
  return { hosted: hostedSettings, value: current.document?.appearance ?? null, change }
}
