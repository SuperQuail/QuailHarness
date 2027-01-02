import { useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { call, HostError, post, records, targetKey, type Activity, type Approval, type HostSession, type Line, type Run, type RunEvent, type Target } from './host'
import type { Workbench } from './workbench'
import { counter, isPlan, isUsage, mergeEarlier, mergeLatest, mergeRunData, readHistory, type History, type WindowState } from './history'

type View = History & WindowState & {
  // Historical activity is for the conversation only. Side-panel controls,
  // agent details and job polling always use the verified latest window.
  headActivity?: Activity[]; paging?: boolean; pageError?: string
  id: string; toolBusy?: boolean; error?: string; parameters?: Approval; settling?: boolean
}
type ActivityData = { text?: string; reasoningKind?: string; waitReason?: string; attempt?: number; limit?: number }

function cursorOnly(row: HostSession, head: View) {
  return row.verified && !row.historyOnly && !row.loadFailed && active(head) && !head.approvalID && !head.waitReason &&
    row.sessionVersion === head.session?.sessionVersion && row.runID === head.runID && row.version === head.version &&
    row.state === head.state && !row.waitReason && (row.cursor ?? 0) > (head.session?.cursor ?? 0)
}
export function active(run?: Run) {
  return !!run?.runID && !run.historyOnly && !run.loadFailed && !['Succeeded', 'Partial', 'Failed', 'Cancelled', 'Unknown', 'Idle'].includes(run.state)
}
export function cancelling(run: Run) {
  return run.state === 'CancelRequested'
}
export function runLabel(run: Run) {
  if (cancelling(run)) return '正在停止'
  if (run.waitReason === 'approval') return '等待审批'
  if (run.waitReason === 'input') return '等待输入'
  const labels: Record<string, string> = {
    running: '运行中', queued: '排队中', committing: '正在保存', pending: '等待执行',
    cancelled: '已停止', succeeded: '已完成', partial: '部分完成',
    failed: '运行失败', unknown: '结果未知', idle: '空闲',
  }
  return labels[run.state.toLowerCase()] ?? (active(run) ? '处理中' : '已结束')
}

// A cumulative preview occupies the same place as its persisted activity.
// In particular a late reasoning event precedes the text and tools of its turn.
function insertModelItem(activity: Activity[], item: Activity) {
  const before = activity.findIndex(a => a.runID === item.runID && a.turnID === item.turnID &&
    (a.kind === 'tool' || (a.kind === 'text' && item.kind === 'summary')))
  if (before < 0) activity.push(item)
  else activity.splice(before, 0, item)
}

// Only a final answer is in messages; intermediate public text is in activity.
function committed(preview: Activity, messages: Line[]) {
  return messages.some((line, index) => {
    if (line.role !== 'assistant' || (line.runID && line.runID !== preview.runID)) return false
    if (line.turnID && preview.turnID) return line.turnID === preview.turnID
    return (line.runID === preview.runID || index >= preview.previewFrom!) && line.text.startsWith(preview.summary!)
  })
}

function reconcileActivity(result: History, prior: Activity[], keepPreviews: boolean, superseded: Set<string>) {
  const keyOf = (a: Activity) => JSON.stringify([a.runID, a.turnID, a.kind])
  const pending = new Map(prior.filter(a => a.kind === 'summary' || a.previewFrom !== undefined).map(a => [keyOf(a), a]))
  const activity = result.activity ?? []
  for (const item of activity) {
    if (item.kind !== 'summary' && item.kind !== 'text') continue
    const key = keyOf(item)
    const old = pending.get(key)
    pending.delete(key)
    // A history read can lag the full reasoning event or a longer preview.
    if (item.summaryTruncated && old?.summary && (!old.summaryTruncated || old.reasoningPreview) &&
        (item.reasoningKind ?? '') === (old.reasoningKind ?? '') &&
        (!old.reasoningPreview || old.summary.length > (item.summary?.length ?? 0))) {
      item.summary = old.summary
      item.summaryTruncated = !!old.reasoningPreview
      item.reasoningPreview = old.reasoningPreview
    }
  }
  if (keepPreviews) for (const item of pending.values()) {
    if (item.runID !== result.runID || superseded.has(item.turnID!)) continue
    if (item.kind === 'text' && committed(item, result.messages)) continue
    insertModelItem(activity, item)
  }
  return activity
}

type Subscription = { id: string; older: () => void; sync: (sentRunID?: string, reconnect?: boolean) => Promise<void> }
export function useRun(target: Target | undefined, latest: HostSession | undefined, store: Workbench, setTarget: Dispatch<SetStateAction<Target | undefined>>, sshEpoch?: number) {
  const [view, setView] = useState<View & { sshEpoch?: number }>()
  const subscription = useRef<Subscription | null>(null)

  useEffect(() => {
    if (!target) {
      setView(undefined)
      return
    }
    const id = targetKey(target)
    const { workspaceID, sessionID } = target
    let current: View | undefined
    let stream: AbortController | undefined
    let history: AbortController | undefined
    let paging: AbortController | undefined
    let resetTail = false
    let reading: Promise<void> | undefined
    let requested = false
    let timer: ReturnType<typeof setTimeout>
    let reconnectTimer: ReturnType<typeof setTimeout> | undefined
    let failures = 0
    let settlingReads = 0
    let expected = ''
    let previous = ''
    let after = 0
    let headCursor = 0
    let expired = false
    // The send receipt identifies the run, not its root. Keep just one
    // cumulative preview per task, turn and kind until the head verifies it.
    const early = new Map<number | string, RunEvent>()
    const superseded = new Set<string>()
    let disposed = false
    function publish(next: View) {
      current = next
      setView({ ...next, sshEpoch })
    }
    function patch(changes: Partial<View>) {
      if (current) publish({ ...current, ...changes })
    }
    function schedule(delay: number) {
      clearTimeout(timer)
      timer = setTimeout(() => {
        if (reading) requested = true
        else void sync()
      }, delay)
    }
    function receive(event: RunEvent) {
      if (!current || event.runID !== current.runID || !counter(event.seq) || !counter(event.version)) return
      const { kind, turnID, taskID, seq, persistent } = event
      if (persistent) {
        if (seq <= after) return
        after = seq
      }
      if (!current.taskID) {
        early.set(persistent ? seq : JSON.stringify([taskID, turnID, kind]), event)
        return
      }
      apply(event)
    }
    function apply(event: RunEvent) {
      if (!current) return
      const { kind, turnID, persistent, taskID } = event
      const root = taskID === current.taskID
      // Child records can have null payloads. Consume their seq without
      // changing the root projection or scheduling a transcript read.
      if (kind === 'context.usage' || kind === 'todo.updated') {
        if (!persistent || event.seq <= headCursor) return
        const data = event.data
        if (root && kind === 'context.usage' && isUsage(data) && data.version > (current.contextUsage?.version ?? -1)) {
          patch({ cursor: after, contextUsage: data })
        } else if (root && kind === 'todo.updated' && isPlan(data) && data.version > (current.todoPlan?.version ?? -1)) {
          patch({ cursor: after, todoPlan: data })
        } else if (current.cursor < after) patch({ cursor: after })
        return
      }
      if (persistent && current.cursor < after) patch({ cursor: after })
      if (kind.startsWith('model.') && !root) return
      if (turnID && superseded.has(turnID)) return
      const data = event.data as ActivityData | null
      if (kind === 'model.superseded' || (kind === 'model.retrying' && data?.attempt && data.limit)) {
        // A failed stream can leave a partial answer in the live view. Its
        // replacement has a new turn ID, so drop only the retired preview.
        superseded.add(turnID)
        patch({ activity: current.activity?.filter(a => a.runID !== current!.runID || a.turnID !== turnID ||
          (a.kind !== 'summary' && a.kind !== 'text')),
          toolBusy: false })
      } else if ((kind === 'model.reasoning.preview' || kind === 'model.reasoning' || kind === 'model.preview') && data?.text) {
        const activity = (current.activity ?? []).slice()
        const text = kind === 'model.preview'
        const item: Activity = { id: turnID, turnID, runID: current.runID, summary: data.text,
          ...(text ? { kind: 'text', previewFrom: current.messages.length }
            : { kind: 'summary', reasoningKind: data.reasoningKind, reasoningPreview: kind === 'model.reasoning.preview' }) }
        const index = activity.findIndex(a => a.runID === item.runID && a.turnID === turnID && a.kind === item.kind)
        const seen = activity[index]
        if (text) {
          if (seen && (seen.previewFrom === undefined || seen.summary?.startsWith(data.text))) return
          if (seen) item.previewFrom = seen.previewFrom
          if (committed(item, current.messages)) return
        } else if (item.reasoningPreview && seen && !seen.summaryTruncated && (!seen.reasoningPreview || seen.summary?.startsWith(data.text))) return
        if (index < 0) insertModelItem(activity, item)
        else activity[index] = item
        patch({ activity, toolBusy: false, error: '' })
      } else if (root && kind.includes('tool')) {
        patch({ toolBusy: kind !== 'tool.finished' })
      }
      // model.completed ends one model call, not necessarily the run. Leave
      // the reader connected through tool calls, approval checks and appends.
      if ((persistent && event.seq > headCursor) || data?.waitReason) {
        if (reading) requested = true
        else schedule(kind === 'run.finished' ? 0 : 100)
      }
    }
    async function watch(runID: string) {
      const connection = new AbortController()
      stream = connection
      try {
        const response = await post('watch', { workspaceID, sessionID, runID, after }, connection.signal)
        for await (const event of records<RunEvent>(response)) {
          if (connection.signal.aborted) return
          failures = 0
          expired = false
          receive(event)
        }
      } catch (error) {
        if (connection.signal.aborted) return
        if (error instanceof HostError && error.status === 409) {
          // One replacement head, even if its cursor is also rejected.
          if (expired) return unavailable()
          expired = true
          resetRun()
          patch({ cursor: 0, version: 0, taskID: undefined, contextUsage: null, todoPlan: null })
          void sync(undefined, true)
          return
        }
        if (error instanceof HostError && error.status < 500) return unavailable()
      } finally {
        if (stream === connection) stream = undefined
      }
      // EOF and lost connections reconnect the subscription. Transcript reads
      // (including a pending run.finished) have a separate timer.
      if (connection.signal.aborted) return
      reconnectTimer = setTimeout(() => {
        reconnectTimer = undefined
        if (!disposed && !stream && current?.runID === runID && active(current)) void watch(runID)
      }, Math.min(15000, 400 * 2 ** failures++))
    }
    function disconnect() {
      clearTimeout(reconnectTimer)
      reconnectTimer = undefined
      stream?.abort()
      stream = undefined
    }
    function resetRun() {
      disconnect()
      after = headCursor = failures = settlingReads = 0
      early.clear()
      superseded.clear()
    }
    function unavailable() {
      history?.abort()
      paging?.abort()
      paging = undefined
      resetRun()
      clearTimeout(timer)
      requested = expired = resetTail = false
      expected = ''
      store.select()
      publish({ id, state: '', runID: '', version: 0, cursor: 0, messages: [], loadFailed: true })
    }
    async function older() {
      const before = current?.previous
      if (disposed || paging || !before || !current || current.loadFailed) return
      const controller = new AbortController()
      paging = controller
      const { signal } = controller
      patch({ paging: true, pageError: '' })
      try {
        const page = await readHistory(target!, signal, before)
        if (signal.aborted || current.previous !== before) return
        if (page.loadFailed) return unavailable()
        patch(mergeEarlier(current, page))
      } catch (error) {
        if (signal.aborted) return
        if (error instanceof HostError && error.status === 403) return unavailable()
        if (current.previous !== before) return
        if (error instanceof HostError && error.status === 409) {
          // Discard this cursor and ask for just one new head. No recursive
          // cursor retries, even if the replacement head also conflicts.
          resetTail = true
          patch({ previous: undefined })
          void sync(undefined, true)
        } else patch({ pageError: (error as Error).message })
      } finally {
        if (paging === controller) {
          paging = undefined
          patch({ paging: false })
        }
      }
    }
    function sync(sentRunID?: string, reconnect = false): Promise<void> {
      if (disposed) return Promise.resolve()
      if (reading && !sentRunID && !reconnect) return reading
      history?.abort()
      requested = false
      const pending = load(sentRunID, reconnect).finally(() => {
        if (reading !== pending) return
        reading = undefined
        if (requested && !disposed) schedule(0)
      })
      reading = pending
      return pending
    }
    async function load(sentRunID?: string, reconnect = false) {
      clearTimeout(timer)
      history = new AbortController()
      const { signal } = history
      if (reconnect) disconnect()
      if (sentRunID && sentRunID !== current?.runID) {
        resetRun()
        expired = false
        previous = current?.runID ?? ''
        expected = sentRunID
        publish({ id, runID: sentRunID, state: 'Running', version: 0, cursor: 0,
          messages: current?.messages ?? [], activity: current?.activity, previous: current?.previous, gap: current?.gap, paging: current?.paging })
        // Start watching immediately. Listing workspaces or loading a long
        // transcript must not consume the window for the first delta.
        void watch(sentRunID)
      }
      try {
        const result = await readHistory(target!, signal)
        if (signal.aborted) return
        if (result.loadFailed) return unavailable()
        if (result.historyOnly || !result.session?.verified) {
          if (result.session) store.accept(result.session)
          else store.select()
          resetRun()
          clearTimeout(timer)
          requested = expired = false
          expected = ''
          paging?.abort()
          paging = undefined
          const history = result.historyOnly ? mergeLatest(!resetTail && current?.historyOnly ? current : undefined, result)
            : { activity: [], previous: undefined }
          resetTail = false
          publish({ ...result, ...history, id, runID: '', state: '', approvalID: undefined })
          return
        }
        if (expected && (!result.runID || result.runID === previous)) {
          schedule(250)
          return
        }
        expected = ''
        const same = current?.runID === result.runID
        if (same && current?.taskID && current.taskID !== result.taskID) return unavailable()
        // Compare transcript heads with heads, not with newer events that
        // arrived while this read was in flight. Never roll back the stream.
        if ((current?.session?.sessionVersion ?? 0) > (result.session.sessionVersion ?? 0) ||
            (same && current && (result.version < current.version || result.cursor < headCursor))) {
          schedule(500)
          return
        }
        if (!same) {
          resetRun()
          expired = false
        }
        headCursor = result.cursor
        if (same && current && early.size) {
          current = { ...current, taskID: result.taskID }
          for (const event of early.values()) apply(event)
          early.clear()
        }
        // A head cannot identify retired previews. A running watch still
        // needs to process its own retry and supersession records in order.
        if (!stream && !reconnectTimer) after = Math.max(after, headCursor)
        store.accept(result.session)
        const prior = same ? current : undefined
        const live = active(result)
        const done = !!current && active(current) && (!same || !live)
        const window = mergeLatest(resetTail || current?.historyOnly ? undefined : current, result)
        resetTail = false
        const { messages } = window
        // A terminal status can arrive ahead of its transcript. Keep the last
        // frame while reconciling it, without reopening a completed watch.
        if (live || !same) settlingReads = 0
        const first = prior?.activity?.find(a => a.runID === result.runID && a.previewFrom !== undefined)
        const settling = !live && !!first && ['Succeeded', 'Partial'].includes(result.state)
          && !messages.some((line, index) => line.role !== 'user' && (line.runID ? line.runID === result.runID : index >= first.previewFrom!))
          && settlingReads < 4
        if (settling) settlingReads++
        const waiting = !!result.approvalID || /^(input|approval)$/i.test(result.waitReason ?? '')
        const activity = reconcileActivity({ ...result, ...window }, prior?.activity ?? [], live || settling, superseded)
        publish({ ...result, ...window, ...mergeRunData(prior, result), cursor: Math.max(after, headCursor),
          activity, id, settling, headActivity: result.activity ?? [],
          paging: !!paging, pageError: current?.previous === window.previous ? current?.pageError : '',
          toolBusy: live && same && !waiting && current?.toolBusy,
          parameters: same && current?.approvalID === result.approvalID ? current?.parameters : undefined,
        })
        if (done) void store.refreshList(workspaceID).catch(() => {})
        if (!live || waiting) disconnect()
        else if (!stream && !reconnectTimer) void watch(result.runID)
        if (result.approvalID && !current?.parameters) {
          const info = await call<Approval>('approvalInfo', { workspaceID, approvalID: result.approvalID }, signal)
          if (signal.aborted) return
          patch({ parameters: info })
        }
        if (waiting && result.approvalID && current?.parameters?.expiresAt) {
          const delay = Date.parse(current.parameters.expiresAt) - Date.now()
          schedule(Number.isFinite(delay) ? Math.min(4000, Math.max(250, delay + 100)) : 4000)
        } else if (settling) schedule(250 * settlingReads)
        else if (live && cancelling(result)) schedule(500)
        else if (live && result.activity?.some(a => a.runID === result.runID && a.state === 'Queued')) schedule(1000)
        else if (live && waiting) schedule(4000)
        else if (result.activity?.some(a => a.jobID && ['Queued', 'Running', 'StopRequested'].includes(a.state ?? ''))) schedule(2500)
      } catch {
        if (!signal.aborted) unavailable()
      }
    }
    subscription.current = { id, sync, older }
    const unbind = store.bindDetail({
      target,
      refresh(row) {
        if (disposed || current?.loadFailed) return
        if (row && current && (stream || reconnectTimer) && cursorOnly(row, current)) return
        if (reading) requested = true
        else void sync()
      },
      remove() {
        disposed = true
        unavailable()
        setTarget(old => old === target ? undefined : old)
      },
    })
    // Strict Mode discards its first effect before the microtask starts.
    queueMicrotask(() => { if (!disposed) void sync() })
    return () => {
      disposed = true
      subscription.current = null
      unbind()
      paging?.abort()
      history?.abort()
      resetRun()
      clearTimeout(timer)
    }
  }, [target, store, setTarget, sshEpoch])

  // A list update can discover a run started by another window. Reconcile the
  // transcript without tearing down a healthy stream on every refresh.
  useEffect(() => {
    if (!latest || !target || view?.id !== targetKey(target) || view.loadFailed || cursorOnly(latest, view)) return
    if (latest.runID !== view.runID || latest.state !== view.state || latest.waitReason !== view.waitReason || latest.version > view.version || (latest.cursor ?? 0) > view.cursor) {
      void subscription.current?.sync()
    }
  }, [latest?.runID, latest?.state, latest?.waitReason, latest?.version, latest?.cursor])
  function sync(t: Target, sentRunID?: string, reconnect = false) {
    const current = subscription.current
    if (current?.id === targetKey(t)) return current.sync(sentRunID, reconnect)
  }
  const older = () => {
    const current = subscription.current
    if (target && current?.id === targetKey(target)) current.older()
  }
  const run = target && view?.id === targetKey(target) && view.sshEpoch === sshEpoch ? view : undefined
  // A lightweight state read may beat the transcript for a newly started run.
  if (run && latest && run.runID === latest.runID && active(run) && active(latest) && latest.version > run.version) {
    const { state, waitReason, version } = latest
    return { run: { ...run, state, waitReason, version }, sync, older }
  }
  return { run, sync, older }
}
