import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { call, HostError, targetKey, type Bootstrap, type BotSnapshot, type HostSession, type SessionList, type SessionPage, type State, type Target } from './host'
import { refreshHostSettings } from '../lib/hostSettings'
import { active } from './useRun'
import { bindSSH } from './ssh'
import { watchState, type Change } from './watchState'

export const pageSize = 50
const equal = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)
const errorText = (e: unknown) => (e as Error).message || '工作台请求失败'
const sessionKey = (s: HostSession) => targetKey({ workspaceID: s.workspaceID, sessionID: s.id })

// A write invalidates the current response. A background refresh also queues
// one follow-up, but lets a valid response reach the UI as soon as it arrives.
type Fresh = boolean | 'refresh'
type Flight = { pending: Promise<unknown>; repeat: boolean; refresh?: Promise<unknown> }
class Reads {
  private flights = new Map<string, Flight>()
  pending(key: string) { return this.flights.get(key)?.pending }
  read<T>(key: string, fresh: Fresh, load: (current: () => boolean) => Promise<T>): Promise<T> {
    const active = this.flights.get(key)
    if (active) {
      if (fresh === true) {
        active.repeat = true
        active.refresh = undefined
      } else if (fresh && !active.repeat) {
        // Keep the original promise independent of refresh traffic. A write
        // queued in the meantime already covers this refresh.
        if (!active.refresh) {
          const reload = (): Promise<unknown> => active.refresh === next ? this.read(key, false, load) : active.pending
          const next = active.pending.then(reload, reload)
          active.refresh = next
        }
        return active.refresh as Promise<T>
      }
      return active.pending as Promise<T>
    }
    const flight: Flight = { pending: Promise.resolve(), repeat: false }
    this.flights.set(key, flight)
    const attempt = async (): Promise<T> => {
      for (;;) {
        flight.repeat = false
        try {
          const value = await load(() => !flight.repeat)
          if (!flight.repeat) return value
        } catch (error) {
          if (!flight.repeat) throw error
        } finally {
          if (!flight.repeat) this.flights.delete(key)
        }
      }
    }
    const pending = attempt()
    flight.pending = pending
    return pending
  }
}

// A cold list can arrive after the verified transcript or an option receipt.
// Run versions are comparable only within one run.
function reconcile(prior: HostSession | undefined, row: HostSession) {
  if (!prior) return row
  if ((prior.sessionVersion ?? 0) > (row.sessionVersion ?? 0)) return prior
  if (prior.runID === row.runID && (prior.version > row.version ||
    (prior.version === row.version && (prior.cursor ?? 0) > (row.cursor ?? 0)))) {
    return { ...row, version: prior.version, state: prior.state, cursor: prior.cursor, waitReason: prior.waitReason }
  }
  return row
}

type Snapshot = {
  catalog?: Bootstrap
  catalogError?: string
  bot?: BotSnapshot
  botError?: string
  botPaging?: boolean
  botPageError?: string
  lists: ReadonlyMap<string, SessionList>
  selected?: HostSession
}

// Lives for the lifetime of the main workbench, including while settings is open.
// Only expanded, selected or active workspaces are read. Selection can be outside every page.
export class Workbench {
  private value: Snapshot = { lists: new Map() }
  private listeners = new Set<() => void>()
  private reads = new Reads()
  private botRequest = 0
  private extendedBot = false
  private workspaceReads = new Map<string, { reads: Reads; request: number; stale: boolean }>()
  private expanded = new Set<string>()
  private removed = new Set<string>()
  private removalListeners = new Set<(key: string) => void>()
  private detail?: { target: Target; refresh: (runNotice?: HostSession) => void; remove: () => void }
  bindDetail = (detail: NonNullable<Workbench['detail']>) => {
    this.detail = detail
    if (this.isRemoved(detail.target)) detail.remove()
    return () => { if (this.detail === detail) this.detail = undefined }
  }
  isRemoved = (target: Target) => this.removed.has(targetKey(target))
  onRemove = (listener: (key: string) => void) => {
    this.removalListeners.add(listener)
    return () => { this.removalListeners.delete(listener) }
  }
  remove = (target: Target) => {
    const key = targetKey(target)
    if (this.removed.has(key)) return
    this.removed.add(key)
    for (const notify of this.removalListeners) notify(key)
    if (this.detail && targetKey(this.detail.target) === key) this.detail.remove()
    const { lists, selected } = this.value
    const list = lists.get(target.workspaceID)
    const patch: Partial<Snapshot> = {}
    if (list?.sessions.some(s => s.id === target.sessionID)) {
      patch.lists = new Map(lists).set(target.workspaceID, { ...list, sessions: list.sessions.filter(s => s.id !== target.sessionID) })
    }
    if (selected && sessionKey(selected) === key) patch.selected = undefined
    this.update(patch)
  }
  snapshot = () => this.value
  subscribe = (listener: () => void) => {
    this.listeners.add(listener)
    return () => { this.listeners.delete(listener) }
  }
  private update(patch: Partial<Snapshot>) {
    if (!Object.keys(patch).length) return
    this.value = { ...this.value, ...patch }
    for (const listener of this.listeners) listener()
  }
  private setList(id: string, list: SessionList) {
    if (!equal(this.value.lists.get(id), list)) this.update({ lists: new Map(this.value.lists).set(id, list) })
  }
  private catalogLists(catalog?: Bootstrap) {
    const lists = new Map(this.value.lists)
    let { selected } = this.value
    for (const id of this.workspaceReads.keys()) {
      const prior = this.value.catalog?.workspaces.find(w => w.id === id)
      if (!catalog && !prior?.host) continue
      const space = catalog?.workspaces.find(w => w.id === id)
      if (!space || space.unavailable || prior?.host !== space.host ||
        prior?.sshEpoch !== space.sshEpoch || prior?.sshAccess !== space.sshAccess) {
        lists.delete(id)
        this.workspaceReads.delete(id)
        if (selected?.workspaceID === id) selected = undefined
      }
    }
    return { lists, selected }
  }
  bootstrap = (fresh = false) => this.reads.read('catalog', fresh, async valid => {
    try {
      const catalog = await call<Bootstrap>('bootstrap')
      if (!Array.isArray(catalog.projects) || !Array.isArray(catalog.workspaces) || !Number.isSafeInteger(catalog.revision) || catalog.revision < 0) {
        throw Error('项目列表响应不完整')
      }
      bindSSH(catalog)
      if (valid() && (this.value.catalogError || !equal(catalog, this.value.catalog))) {
        this.update({ catalog, ...this.catalogLists(catalog), catalogError: '' })
      }
      return this.value.catalog ?? catalog
    } catch (e) {
      if (valid()) this.update({ ...this.catalogLists(), catalogError: errorText(e) })
      throw e
    }
  })
  botSnapshot = (runID?: string, fresh = true) => this.reads.read(`bot/${runID ?? ''}`, fresh, async valid => {
    const request = ++this.botRequest
    try {
      const bot = await call<BotSnapshot>('botSnapshot', { limit: pageSize, runID })
      if (!Array.isArray(bot.items) || !Array.isArray(bot.botMessages)) throw Error('Bot 快照响应不完整')
      if (valid() && request === this.botRequest) {
        // A new head replaces complete turns. Keep explicitly loaded older
        // turns only when the two windows still overlap without a gap.
        const previous = this.value.bot
        const first = bot.botMessages[0]?.turnID
        const index = previous && this.extendedBot && first && bot.next
          ? previous.botMessages.findIndex(line => line.turnID === first) : -1
        if (previous && index >= 0) {
          bot.botMessages = [...previous.botMessages.slice(0, index), ...bot.botMessages]
          bot.next = previous.next
        } else this.extendedBot = false
        if (!this.value.botError && !this.value.botPageError && previous && equal(previous, bot)) return previous
        this.update({ bot, botError: '', botPageError: '' })
      }
      return bot
    } catch (e) {
      if (valid() && request === this.botRequest) this.update({ botError: errorText(e) })
      throw e
    }
  })
  olderBot = () => {
    const before = this.value.bot?.next
    if (!before) return
    void this.reads.read('olderBot/' + before, false, async () => {
      this.update({ botPaging: true, botPageError: '' })
      try {
        const page = await call<BotSnapshot>('botSnapshot', { limit: pageSize, before })
        const bot = this.value.bot
        if (bot?.next !== before) return
        if (!Array.isArray(page.botMessages) || page.next === before) throw Error('历史消息响应不完整')
        const known = new Set(bot.botMessages.map(line => line.turnID).filter(Boolean))
        const prior = page.botMessages.filter(line => !line.turnID || !known.has(line.turnID))
        this.extendedBot = true
        // Historical pages must never replace current owners, controls or the live turn.
        this.update({ bot: { ...bot, botMessages: [...prior, ...bot.botMessages], next: page.next } })
      } catch (e) {
        if (this.value.bot?.next === before) this.update({ botPageError: errorText(e) })
      } finally {
        this.update({ botPaging: false })
      }
    })
  }
  private canList(id: string) {
    const { catalog, catalogError } = this.value
    const space = catalog?.workspaces.find(w => w.id === id)
    return !catalog || !!space && !space.unavailable && (!space.host || !catalogError)
  }
  // An old connection must neither publish into nor hold up the new one.
  private reader(id: string) {
    let state = this.workspaceReads.get(id)
    if (!state) {
      state = { reads: new Reads(), request: 0, stale: false }
      this.workspaceReads.set(id, state)
    }
    return state
  }
  private listError(id: string, error: unknown, more = false) {
    const denied = error instanceof HostError && (error.status === 401 || error.status === 403)
    const list = denied ? { sessions: [], loaded: false } : this.value.lists.get(id)!
    if (denied) {
      this.reader(id).request++
      if (this.value.selected?.workspaceID === id) this.select()
    }
    this.setList(id, { ...list, loading: false, error: errorText(error), retryMore: !denied && more })
  }
  page = (workspaceID: string, more = false, fresh: Fresh = false): Promise<SessionList | undefined> => {
    if (!this.canList(workspaceID)) return Promise.resolve(undefined)
    const state = this.reader(workspaceID)
    const prev = this.value.lists.get(workspaceID)
    if (!more && state.stale) {
      state.stale = false
      fresh ||= 'refresh'
    }
    if (!fresh && !more && prev?.loaded) return Promise.resolve(prev)
    const before = more ? prev?.next : undefined
    if (more && !before) return Promise.resolve(prev)
    const available = () => state === this.workspaceReads.get(workspaceID) && this.canList(workspaceID)
    // A refresh can replace the cursor. Never let an old continuation win
    // over a new first page when the user asks for more during the refresh.
    const pending = more && state.reads.pending('list')
    if (pending) return pending.then(() => available() ? this.page(workspaceID, true) : undefined)
    return state.reads.read(more ? 'more' : 'list', fresh, async valid => {
      // If pagination started first, include its rows in the refreshed window.
      const paging = !more && state.reads.pending('more')
      if (paging) await paging.catch(() => {})
      if (!valid() || !available()) return
      const request = ++state.request
      const current = () => valid() && request === state.request && available()
      const old = this.value.lists.get(workspaceID) ?? { sessions: [], loaded: false }
      if (!old.loaded || more || old.error) this.setList(workspaceID, { ...old, loading: !old.loaded || more, error: '' })
      try {
        const rows = new Map((more ? old.sessions : []).map(row => [row.id, row]))
        let cursor = before
        let result: SessionPage
        // Refresh only the pages the user has already revealed. Opaque cursors
        // must be followed from the new first page after inserts and deletes.
        const seen = new Set<string>()
        do {
          if (cursor) seen.add(cursor)
          result = await call<SessionPage>('workspaceSessions', { workspaceID, limit: pageSize, before: cursor })
          if (!current()) return
          if (!Array.isArray(result.sessions) || result.sessions.some(s => s.workspaceID !== workspaceID || !s.id) ||
            (result.next && seen.has(result.next))) throw Error('会话列表响应不完整')
          for (const row of result.sessions) rows.set(row.id, row)
          cursor = result.next
        } while (!more && cursor && rows.size < old.sessions.length)
        const latest = new Map(this.value.lists.get(workspaceID)?.sessions.map(row => [row.id, row]))
        const sessions = [...rows.values()].filter(row => !this.removed.has(sessionKey(row))).map(row => reconcile(latest.get(row.id), row))
        const list: SessionList = { ...result, sessions, loaded: true }
        this.setList(workspaceID, list)
        return list
      } catch (e) {
        if (current()) this.listError(workspaceID, e, more)
        throw e
      }
    })
  }
  expand = (ids: string[]) => {
    this.expanded = new Set(ids)
    for (const id of ids) {
      if (!this.value.lists.has(id) || this.workspaceReads.get(id)?.stale) void this.page(id).catch(() => {})
    }
  }
  refreshList = async (id: string) => {
    if (this.expanded.has(id)) await this.page(id, false, 'refresh')
    else if (this.value.lists.has(id)) this.reader(id).stale = true
  }
  lookup = (target: Target, fresh: Fresh = false) => {
    const { workspaceID, sessionID } = target
    const state = this.reader(workspaceID)
    const check = () => {
      if (state !== this.workspaceReads.get(workspaceID) || !this.canList(workspaceID)) throw Error('工作区不可用')
    }
    return state.reads.read(`session/${sessionID}`, fresh, async () => {
      check()
      const result = await call<SessionPage>('workspaceSessions', { workspaceID, sessionID, limit: pageSize })
      check()
      if (!Array.isArray(result.sessions) || result.next || result.sessions.some(s => sessionKey(s) !== targetKey(target))) {
        throw Error('无法核实所选会话')
      }
      return this.isRemoved(target) ? undefined : result.sessions[0] as HostSession | undefined
    })
  }
  private async refreshRun(workspaceID: string, sessionID: string) {
    const state = this.reader(workspaceID)
    const request = state.request
    const current = () => state === this.workspaceReads.get(workspaceID) && request === state.request
    // Let the first page establish membership. Notices waiting on the same
    // page can all share the first lookup started after it finishes.
    const pending = state.reads.pending('list')
    if (pending) await pending.catch(() => {})
    const prior = this.value.lists.get(workspaceID)
    if (!current()) return prior
    if (!prior?.loaded || prior.next || prior.loading || prior.error || !prior.sessions.some(s => s.id === sessionID)) {
      return this.page(workspaceID, false, 'refresh')
    }
    const row = await this.lookup({ workspaceID, sessionID }, pending ? false : 'refresh').catch(error => {
      if (current()) this.listError(workspaceID, error)
      throw error
    })
    const list = this.value.lists.get(workspaceID)
    if (!list || !current()) return list
    // A missing summary can also mean a change in visibility. Let the host
    // re-establish membership and pagination instead of inferring deletion.
    if (!row) return this.page(workspaceID, false, true)
    const sessions = list.sessions.map(s => s.id === sessionID ? reconcile(s, row) : s)
    const next = { ...list, sessions }
    this.setList(workspaceID, next)
    return next
  }
  select = (target?: Target) => {
    if (this.value.selected && (!target || sessionKey(this.value.selected) !== targetKey(target))) this.update({ selected: undefined })
  }
  rename = async (target: Target, version: number, name: string) => {
    try {
      const saved = await call<{ id: string; title: string; sessionVersion: number }>('renameSession', { ...target, version, name })
      if (saved.id !== target.sessionID || saved.sessionVersion !== version + 1 || saved.title !== name) throw Error('无法确认会话名称，请刷新后核对')
      const { lists, selected } = this.value
      const list = lists.get(target.workspaceID)
      const patch: Partial<Snapshot> = {}
      const renamed = (s: HostSession) => sessionKey(s) === targetKey(target) && s.sessionVersion === version
        ? { ...s, title: saved.title, sessionVersion: saved.sessionVersion } : s
      if (list) patch.lists = new Map(lists).set(target.workspaceID, { ...list, sessions: list.sessions.map(renamed) })
      if (selected && sessionKey(selected) === targetKey(target)) patch.selected = renamed(selected)
      this.update(patch)
    } catch (e) {
      void this.refreshList(target.workspaceID).catch(() => {})
      if (e instanceof HostError && e.status === 409) throw Error('会话已更改，请按 Esc 取消后重新命名')
      throw e
    }
  }
  accept = (row: HostSession) => {
    if (this.removed.has(sessionKey(row))) return
    const { selected, lists } = this.value
    const list = lists.get(row.workspaceID)
    const next = reconcile(selected && sessionKey(selected) === sessionKey(row) ? selected : undefined, row)
    const listed = list?.sessions.find(s => s.id === row.id)
    if (equal(selected, next) && (!listed || equal(listed, next))) return
    if (list && listed) {
      const sessions = list.sessions.map(s => s.id === row.id ? reconcile(s, next) : s)
      this.update({ selected: next, lists: new Map(lists).set(row.workspaceID, { ...list, sessions }) })
    } else this.update({ selected: next })
  }
  // Buffer bursts by resource. Deletions take effect before an outstanding
  // list, search or history page can be committed.
  observe = (revision: number) => {
    // A single run change can be checked by ID. Mixed batches need the page.
    const dirty = new Map<string, string | undefined>()
    let timer: ReturnType<typeof setTimeout> | undefined
    let catalog = false, bot = false, settings = false, all = false, runOnly = true
    let checkingSSH = false, disposed = false
    let detail: typeof this.detail
    let verify: typeof this.detail
    const relevant = () => {
      const ids = new Set(this.expanded)
      if (this.detail) ids.add(this.detail.target.workspaceID)
      for (const item of this.value.bot?.items ?? []) if (active(item)) ids.add(item.workspaceID)
      for (const [id, list] of this.value.lists) if (list.sessions.some(active)) ids.add(id)
      return ids
    }
    const flush = () => {
      timer = undefined
      if (disposed || checkingSSH) return
      if (catalog) {
        catalog = false
        const read = this.bootstrap(true).catch(() => undefined)
        // A single batch can also contain a run or approval notice for the
        // connection being revoked. Keep those notices until status is known.
        if (this.value.catalog?.workspaces.some(w => w.host)) {
          checkingSSH = true
          void read.then(() => {
            checkingSSH = false
            if (timer === undefined) flush()
          })
          return
        }
      }
      if (all || bot) void this.botSnapshot().catch(() => {})
      if (settings) void refreshHostSettings()
      const ids = relevant()
      const selected = this.detail && this.canList(this.detail.target.workspaceID) ? this.detail : undefined
      let runList: Promise<SessionList | undefined> | undefined
      if (all) {
        for (const id of this.value.lists.keys()) if (!ids.has(id)) this.reader(id).stale = true
        for (const id of ids) dirty.set(id, undefined)
      }
      for (const [id, sessionID] of dirty) {
        if (!ids.has(id)) void this.refreshList(id).catch(() => {})
        else if (this.canList(id)) {
          const read = (sessionID ? this.refreshRun(id, sessionID) : this.page(id, false, 'refresh')).catch(() => undefined)
          if (selected?.target.workspaceID === id) runList = read
        }
      }
      if (selected && (all || detail === selected)) {
        // run.changed can be just the cursor of the stream we already own.
        // Use the same list read to distinguish it from a control change.
        if (!all && runOnly && runList) void runList.then(async list => {
          if (selected !== this.detail) return
          const row = list?.sessions.find(s => s.id === selected.target.sessionID)
          // A new session can push the current one beyond the visible pages.
          const notice = !row && list?.next ? await this.lookup(selected.target, true).catch(() => undefined) : row
          if (selected === this.detail) selected.refresh(notice)
        })
        else selected.refresh()
      }
      runOnly = true
      if (selected && (all || verify === selected)) {
        // A missing row on an arbitrary list page is not proof of deletion.
        void this.lookup(selected.target, true).then(row => {
          if (!row && selected === this.detail) this.remove(selected.target)
        }).catch(() => {})
      }
      detail = verify = undefined
      all = bot = settings = false
      dirty.clear()
    }
    const schedule = () => { timer ??= setTimeout(flush, 70) }
    const calibrate = () => {
      if (document.hidden) return
      all = catalog = true
      schedule()
    }
    const receive = ({ kind, workspaceID, sessionID, projectID }: Change) => {
      const selected = this.detail
      const target = selected?.target
      const matches = target && (!workspaceID || workspaceID === target.workspaceID) && (!sessionID || sessionID === target.sessionID)
      if (kind === 'reset') all = settings = catalog = true
      else if (kind === 'settings.changed') settings = true
      else if (kind === 'bot.changed') bot = true
      else if (kind === 'project.updated') catalog = true
      else {
        if (kind === 'workspace.updated') {
          catalog = true
          // Read connection status before touching a remote session or its approval.
          if (workspaceID && this.value.catalog?.workspaces.some(w => w.id === workspaceID && w.host)) {
            schedule()
            return
          }
        }
        if (workspaceID) {
          const run = kind === 'run.changed' ? sessionID : undefined
          if (!dirty.has(workspaceID)) dirty.set(workspaceID, run)
          else if (dirty.get(workspaceID) !== run) dirty.set(workspaceID, undefined)
        } else for (const id of relevant()) {
          if (!projectID || this.value.catalog?.workspaces.some(w => w.id === id && w.projectID === projectID)) dirty.set(id, undefined)
        }
        if (kind === 'session.deleted') {
          if (workspaceID && sessionID) this.remove({ workspaceID, sessionID })
          else if (matches) verify = selected
          bot = true
        }
        if (kind === 'session.created' && workspaceID && sessionID) this.removed.delete(targetKey({ workspaceID, sessionID }))
        if (matches && kind !== 'session.created') {
          detail = selected
          if (kind !== 'run.changed') runOnly = false
        }
        if (this.value.bot?.items.some(i => (!workspaceID || i.workspaceID === workspaceID) && (!sessionID || i.sessionID === sessionID))) bot = true
      }
      schedule()
    }
    const stop = watchState(revision, receive)
    const interval = setInterval(calibrate, 30000)
    window.addEventListener('focus', calibrate)
    document.addEventListener('visibilitychange', calibrate)
    return () => {
      disposed = true
      stop()
      clearInterval(interval)
      clearTimeout(timer)
      window.removeEventListener('focus', calibrate)
      document.removeEventListener('visibilitychange', calibrate)
    }
  }
  refreshBot = async (runID?: string) => {
    const prior = new Map(this.value.bot?.items.map(item => [item.id, item]))
    const bot = await this.botSnapshot(runID)
    if (this.value.bot !== bot) return bot
    const affected = new Set<string>()
    for (const item of bot.items) {
      const old = prior.get(item.id)
      if (!old || old.version !== item.version || old.state !== item.state || old.runID !== item.runID) affected.add(item.workspaceID)
      prior.delete(item.id)
    }
    for (const item of prior.values()) affected.add(item.workspaceID)
    for (const id of affected) void this.refreshList(id).catch(() => {})
    return bot
  }
}

export function useWorkbench(target: Target | undefined, ready: boolean, version: number) {
  const [store] = useState(() => new Workbench())
  const data = useSyncExternalStore(store.subscribe, store.snapshot, store.snapshot)
  const { catalog, lists, selected, bot } = data
  useEffect(() => {
    void store.bootstrap().catch(() => {})
    void store.botSnapshot(undefined, false).catch(() => {})
  }, [store])
  useEffect(() => { store.select(target) }, [store, target])
  const started = !!catalog
  useEffect(() => {
    if (started) return store.observe(store.snapshot().catalog!.revision)
  }, [started, store])
  // The first settings snapshot is part of startup. Only a subsequent change
  // can invalidate the model label and capabilities in the catalog.
  const settings = useRef<number | undefined>(undefined)
  useEffect(() => {
    if (!ready) return
    if (settings.current !== undefined && settings.current !== version) void store.bootstrap(true).catch(() => {})
    settings.current = version
  }, [store, ready, version])
  const current = target && selected && sessionKey(selected) === targetKey(target) ? selected : undefined
  const state = useMemo<State | undefined>(() => {
    if (!catalog) return
    const sessions = [...lists.values()].flatMap(list => list.sessions)
    if (current) {
      const i = sessions.findIndex(s => s.workspaceID === current.workspaceID && s.id === current.id)
      if (i < 0) sessions.unshift(current)
      else if (!sessions[i].verified && current.verified) sessions[i] = current
    }
    return { ...catalog, sessions, lists, items: bot?.items ?? [] }
  }, [catalog, lists, current, bot?.items])
  return { ...data, store, state, current }
}
