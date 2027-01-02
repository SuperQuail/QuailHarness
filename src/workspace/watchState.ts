import { post, records } from './host'

export type Change = {
  kind: 'ready' | 'reset' | 'project.updated' | 'workspace.updated' | 'session.created' | 'session.updated' |
    'session.deleted' | 'run.changed' | 'approval.changed' | 'bot.changed' | 'settings.changed'
  revision: number
  projectID?: string
  workspaceID?: string
  sessionID?: string
}

// The high-water mark belongs to this stream, not to run.watch or to later
// catalog reads. Replay precedes ready. A reset can move backwards on restart.
export function watchState(after: number, receive: (change: Change) => void) {
  const controller = new AbortController()
  const { signal } = controller
  let timer: ReturnType<typeof setTimeout>
  let delay = 500
  async function connect() {
    if (signal.aborted) return
    const start = Date.now()
    try {
      const response = await post('watchState', { after }, signal)
      for await (const event of records<Change>(response)) {
        if (signal.aborted) return
        const { kind, revision } = event
        if (!Number.isSafeInteger(revision) || revision < 0 || !kind) throw Error('无效的工作台事件')
        if (kind === 'reset') receive(event)
        else {
          if (revision <= after) continue
          if (kind === 'ready' || revision !== after + 1) receive({ kind: 'reset', revision })
          if (kind !== 'ready') receive(event)
        }
        after = revision
      }
    } catch {
      // Retry the last processed revision. A failed subscription alone does
      // not invalidate any verified data or trigger a catalog scan.
    }
    if (signal.aborted) return
    if (Date.now() - start >= 15000) delay = 500
    timer = setTimeout(connect, delay)
    delay = Math.min(15000, delay * 2)
  }
  queueMicrotask(connect)
  return () => { clearTimeout(timer); controller.abort() }
}
