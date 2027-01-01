import { useEffect, useRef, useState } from 'react'
import { call, HostError, post, records, type AgentLine, type AgentTask, type RunEvent, type Target } from './host'
import { counter } from './history'

type Report = { conclusion?: string } & Partial<Record<'changes' | 'evidence' | 'ran' | 'notRun' | 'questions' | 'blockers', string[]>>
type Reader = { read: (seq?: number) => Promise<void>; close: () => void }
export type AgentDetail = {
  goal: string; model?: string; criteria?: string[]; report?: Report; messages?: AgentLine[]; cursor: number; reset?: boolean
}

// Keep private child content out of the main timeline. The detail cursor
// describes a complete read, while the stream only observes selected events.
export function useAgentDetail(target: Target, item: AgentTask, expanded: boolean, streaming: boolean, reportVersion: number) {
  const { workspaceID, sessionID } = target
  const { runID, taskID, agent } = item
  const [detail, setDetail] = useState<AgentDetail>()
  const [preview, setPreview] = useState<AgentLine>()
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const reader = useRef<Reader | undefined>(undefined)
  const expired = useRef(false)

  useEffect(() => {
    if (!expanded) {
      setDetail(undefined)
      setLoadError('')
      expired.current = false
      return
    }
    const controller = new AbortController()
    const { signal } = controller
    let reading: Promise<void> | undefined
    let after = 0, again = false
    async function load() {
      do {
        again = false
        try {
          const value = await call<AgentDetail>('agentDetail', { workspaceID, sessionID, runID, taskID, after }, signal)
          if (signal.aborted) return
          if (!counter(value.cursor) || value.cursor < after) throw Error('子任务记录不完整，请重试。')
          const append = after > 0 && !value.reset
          setDetail(prior => append ? { ...value, messages: [...prior?.messages ?? [], ...value.messages ?? []] } : value)
          setLoadError('')
          after = value.cursor
        } catch (e) {
          if (signal.aborted) return
          if (e instanceof HostError && e.status < 500) {
            after = 0
            setDetail(undefined)
          }
          setLoadError((e as Error).message)
          return
        }
      } while (again)
    }
    // One read in flight. A report or a newer event may arrive during a read.
    function read(seq = 0) {
      if (seq && seq <= after) return Promise.resolve()
      if (reading) again = true
      else reading = load().finally(() => { reading = undefined })
      return reading
    }
    function close() {
      controller.abort()
      reader.current = undefined
    }
    reader.current = { read, close }
    return close
  }, [expanded, workspaceID, sessionID, runID, taskID, attempt])
  useEffect(() => {
    void reader.current?.read(reportVersion ? 0 : agent.lastSeq)
  }, [expanded, workspaceID, sessionID, runID, taskID, reportVersion, agent.lastSeq, attempt])

  const follow = expanded && streaming && !!detail && !detail.report && !loadError
  useEffect(() => {
    const source = reader.current
    if (!follow || !detail || !source) return
    const { read, close } = source
    const controller = new AbortController()
    const { signal } = controller
    // Open the stream at the verified detail cursor and reconnect from the last consumed record.
    let after = detail.cursor, failures = 0
    let timer: ReturnType<typeof setTimeout>
    const retired = new Set<string>()
    async function watch() {
      try {
        const response = await post('watchAgent', { workspaceID, sessionID, runID, taskID, after }, signal)
        for await (const event of records<RunEvent>(response)) {
          if (signal.aborted) return
          const { kind, turnID, seq, persistent } = event
          if (event.runID !== runID || event.taskID !== taskID || !counter(seq) || seq < after || !counter(event.version)) continue
          failures = 0
          expired.current = false
          if (!persistent) {
            const data = event.data as { text?: string; reasoningKind?: string } | null
            if (kind !== 'model.reasoning.preview' || !turnID || retired.has(turnID) ||
              typeof data?.text !== 'string' || !data.text) continue
            const line: AgentLine = { id: turnID, turnID, seq, sender: 'summary', text: data.text, reasoningKind: data.reasoningKind }
            setPreview(old => old?.turnID === turnID && old.text.length >= line.text.length ? old : line)
            continue
          }
          if (seq <= after) continue
          after = seq
          // Stop previews immediately even when the main snapshot is still
          // in flight. The main stream supplies the confirmed terminal state.
          if (kind === 'agent.interrupt') {
            setPreview(undefined)
            await read(seq)
            return
          }
          if (kind === 'agent.finished') {
            await read(seq)
            if (!signal.aborted) setPreview(undefined)
            return
          }
          if (!turnID) continue
          if (kind === 'model.reasoning' || kind === 'model.step_text' || kind === 'model.superseded') {
            // Read the durable text through agentDetail before removing the
            // preview. One committed transaction can satisfy several events.
            await read(seq)
          }
          if (signal.aborted) return
          if (kind === 'model.completed' || kind === 'model.retrying' || kind === 'model.superseded' || kind === 'model.reasoning') {
            retired.add(turnID)
            setPreview(old => old?.turnID === turnID ? undefined : old)
          }
        }
      } catch (e) {
        if (signal.aborted) return
        if (e instanceof HostError && e.status < 500) {
          // A late detail response cannot restore a revoked subscription.
          close()
          setDetail(undefined)
          if (e.status === 409 && !expired.current) {
            expired.current = true
            setAttempt(n => n + 1)
          } else setLoadError(e.message)
          return
        }
      }
      if (!signal.aborted) timer = setTimeout(watch, Math.min(15000, 400 * 2 ** failures++))
    }
    void watch()
    return () => { controller.abort(); clearTimeout(timer); setPreview(undefined) }
  }, [follow, workspaceID, sessionID, runID, taskID])

  function retryLoad() {
    expired.current = false
    setAttempt(n => n + 1)
  }
  return { detail, preview: follow ? preview : undefined, loadError, retryLoad }
}
