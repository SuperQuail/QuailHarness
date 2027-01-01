import { useEffect, useRef, useState } from 'react'
import { call, HostError, key, post, records, reportHostError, type BotSnapshot, type BotTurn, type Line, type Target } from './host'

type Event = { kind: 'bot.preview'; turn: BotTurn } | { kind: 'bot.cancelled' } |
  { kind: 'bot.done'; deleteIDs?: Target[] }
type Observer = { controller: AbortController; current: BotTurn; submitted?: string; streamVersion?: number }
type Edit = { runID: string; version: number; action: 'append' | 'cancel'; key: string; text?: string }

// A single observer follows the home turn even while a project is visible.
// Dropping the HTTP subscription must not send a cancel command to the Bot.
export function useBot(state: BotSnapshot | undefined, refresh: (runID?: string) => Promise<BotSnapshot>,
  remove: (targets: Target[]) => void,
  restore: (text: string) => void) {
  const observer = useRef<Observer | undefined>(undefined)
  const completed = useRef<string | undefined>(undefined)
  const editing = useRef(false)
  const retry = useRef<Edit | undefined>(undefined)
  const [turn, setTurn] = useState<BotTurn>()
  const [starting, setStarting] = useState(false)
  const [pending, setPending] = useState<Edit>()
  const [busy, setBusy] = useState(false)
  const history = state?.botMessages ?? []
  const lines: Line[] = history.slice()
  if (turn && !history.some(line => line.turnID === turn.runID)) {
    for (const text of turn.inputs?.length ? turn.inputs : [turn.input]) {
      lines.push({ role: 'user', text, turnID: turn.runID })
    }
    // A stream preview can acknowledge the edit before the HTTP response.
    if (pending?.runID === turn.runID && pending.version === turn.version && pending.text) {
      lines.push({ role: 'user', text: pending.text, turnID: turn.runID })
    } else if (turn.text || turn.reasoningSummary) {
      lines.push({ role: 'assistant', text: turn.text ?? '', turnID: turn.runID, live: true,
        reasoningSummary: turn.reasoningSummary, reasoningKind: turn.reasoningKind })
    }
  }
  function publish(watch: Observer, next: BotTurn, stream = false) {
    if (watch !== observer.current || next.runID !== watch.current.runID || next.version < watch.current.version) return
    // A streamed preview supersedes a late control response at the same version.
    if (stream) watch.streamVersion = next.version
    else if (watch.streamVersion === next.version) return
    setStarting(false)
    watch.current = next
    setTurn(next)
  }
  function finish(watch: Observer, terminal = false) {
    if (watch !== observer.current) return
    if (terminal) completed.current = watch.current.runID
    watch.controller.abort()
    observer.current = undefined
    retry.current = undefined
    setStarting(false)
    setTurn(undefined)
  }
  async function watchTurn(initial: BotTurn, start?: { text: string }) {
    if (observer.current) return
    const watch = { current: initial, controller: new AbortController(), submitted: start?.text }
    observer.current = watch
    const signal = watch.controller.signal
    setStarting(!!start)
    setTurn(initial)
    let first = start
    try {
      for (;;) {
        try {
          const response = await post('botStream', { key: initial.runID, ...first }, signal)
          for await (const event of records<Event>(response)) {
            if (signal.aborted) return
            if (event.kind === 'bot.preview') {
              publish(watch, event.turn, true)
              continue
            }
            if (event.kind === 'bot.done' && event.deleteIDs?.length) remove(event.deleteIDs)
            completed.current = initial.runID
            await refresh()
            return
          }
          throw Error('Bot 响应中断')
        } catch (e) {
          if (signal.aborted) return
          if (completed.current === initial.runID) throw e
          // Rejoin only the existing turn. Never replay a prompt on a broken stream.
          first = undefined
          const latest = await refresh(initial.runID)
          if (signal.aborted) return
          if (latest.completed || latest.botMessages.some(line => line.turnID === initial.runID)) {
            completed.current = initial.runID
            return
          }
          if (latest.botRun?.runID !== initial.runID) throw e
          if (e instanceof HostError && e.status === 409) throw e
          publish(watch, latest.botRun)
          await new Promise(resolve => setTimeout(resolve, 500))
          if (signal.aborted) return
        }
      }
    } catch (e) {
      if (signal.aborted) return
      reportHostError(e)
      if (watch.submitted && completed.current !== initial.runID) restore(watch.current.input)
    } finally {
      finish(watch)
    }
  }
  useEffect(() => {
    const active = state?.botRun
    if (!active || completed.current === active.runID) return
    if (!observer.current) void watchTurn(active)
    else if (active.version > observer.current.current.version) publish(observer.current, active)
  }, [state?.botRun])
  useEffect(() => () => {
    observer.current?.controller.abort()
    observer.current = undefined
  }, [])
  async function control(action: Edit['action'], text?: string) {
    const watch = observer.current
    if (!watch || editing.current) return false
    const { runID, version } = watch.current
    const prior = retry.current
    const input = prior && prior.runID === runID && prior.action === action && prior.text === text
      ? prior : { runID, version, action, key: key(), text }
    retry.current = input
    if (action === 'append') setPending(input)
    editing.current = true
    setBusy(true)
    try {
      const reply = await call<{ turn: BotTurn }>('botControl', input)
      if (reply.turn.state === 'Running') publish(watch, reply.turn)
      else finish(watch, true)
      retry.current = undefined
      return true
    } catch (e) {
      if (e instanceof HostError && e.status === 409) retry.current = undefined
      if (!observer.current || watch === observer.current) reportHostError(e)
      return false
    } finally {
      setPending(undefined)
      editing.current = false
      setBusy(false)
      void refresh().catch(reportHostError)
    }
  }
  function start(text: string) {
    return watchTurn({ runID: key(), input: text, version: 1, state: 'Running' }, { text })
  }
  return { lines, turn, start, control, busy, starting }
}
