import { useCallback, useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react'
import { Check, LoaderCircle, Mic, RotateCw, X } from 'lucide-react'
import { IconButton } from '@quail/ui'
import { useHostDocument, type SpeechAdapter } from '../lib/hostSettings'
import { transcribe } from './hostMedia'
import { audioFormats, recordAudio, recordingSegments, type AudioClip, type Recording } from './recording'

function Waveform({ level }: Pick<Recording, 'level'>) {
  const path = useRef<SVGPathElement>(null)
  useEffect(() => {
    const line = path.current!
    const svg = line.ownerSVGElement!
    // Mirror recent levels around the newest sample. Speech is visible at
    // the centre immediately, even when most of the history is still empty.
    const levels = new Float32Array(48)
    function draw() {
      levels.copyWithin(1, 0)
      levels[0] = Math.min(10, Math.log1p(level() * 80) * 4)
      const centre = svg.clientWidth / 2
      let bars = ''
      for (let i = 0; i < levels.length && i * 5 < centre; i++) {
        const h = Math.round(levels[i] * 2) / 2
        const bar = ` ${12 - h}v${2 * h || 0.1}`
        bars += `M${centre - i * 5}${bar}`
        if (i) bars += `M${centre + i * 5}${bar}`
      }
      line.setAttribute('d', bars)
    }
    draw()
    const tick = window.setInterval(draw, 50)
    return () => window.clearInterval(tick)
  }, [level])
  return (
    <svg data-waveform role="img" aria-label="录音中" className="mx-auto h-6 min-w-0 max-w-[480px] flex-1 text-muted"
      style={{ maskImage: 'linear-gradient(90deg, transparent, black 9%, black 91%, transparent)' }}>
      <path ref={path} fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" />
    </svg>
  )
}

// Keep completed text and only the unacknowledged audio for a manual retry.
type Transcription = { remaining: Uint8Array[]; total: number; text: string }

type VoiceState =
  | { phase: 'starting' }
  | { phase: 'transcribing'; progress?: string }
  | { phase: 'recording'; recording: Recording }
  | { phase: 'ready'; clip: AudioClip }
  | { phase: 'error'; message: string; retry: 'record' | 'file' | Transcription }

type Operation = Pick<Props, 'id' | 'editDraft' | 'returnToSession'> & {
  controller: AbortController
  adapter: SpeechAdapter
  draft: string
  start: number
  end: number
}

type Props = {
  id: string
  visible: boolean
  closed: boolean
  entry: RefObject<HTMLTextAreaElement | null>
  editDraft: (edit: (draft: string) => string) => void
  returnToSession: () => void
}

// The workspace outlives keyed composers. Only the originating conversation
// displays the toolbar and receives the transcript, even after navigation.
export function useVoiceInput({ id, visible, closed, entry, editDraft, returnToSession }: Props) {
  const host = useHostDocument()
  const selected = host.speechAdapters.find(a => a.kind === 'asr' && a.id === host.document?.preferences.asrAdapter)
  const adapter = selected && !host.demo && (!selected.secretKey || selected.sharedProvider || host.configured.includes(selected.secretKey))
    ? selected : undefined
  const file = useRef<HTMLInputElement>(null)
  const [state, setState] = useState<VoiceState & { operation: Operation }>()
  const operation = state?.operation
  const owner = operation?.id === id
  const visibleId = useRef<string | undefined>(undefined)
  useLayoutEffect(() => {
    visibleId.current = visible ? id : undefined
  }, [visible, id])

  const cancel = useCallback(() => {
    operation?.controller.abort()
    setState(undefined)
    const input = entry.current
    requestAnimationFrame(() => {
      if (entry.current === input && visibleId.current === id) input?.focus({ preventScroll: true })
    })
  }, [operation, entry, id])

  useLayoutEffect(() => {
    if (!operation) return
    function discard() {
      operation?.controller.abort()
      setState(undefined)
    }
    if (closed || operation.adapter.id !== adapter?.id) return discard()
    window.addEventListener('pagehide', discard)
    return () => {
      window.removeEventListener('pagehide', discard)
      operation.controller.abort()
    }
  }, [operation, adapter?.id, closed])

  useEffect(() => {
    if (!visible || !owner) return
    function escape(event: KeyboardEvent) {
      if (event.key !== 'Escape' || event.defaultPrevented || event.isComposing || document.querySelector('dialog[open]')) return
      event.preventDefault()
      cancel()
    }
    document.addEventListener('keydown', escape, true)
    return () => document.removeEventListener('keydown', escape, true)
  }, [visible, owner, cancel])

  async function submit(operation: Operation, source: { clip: AudioClip } | Transcription) {
    const { controller: { signal }, adapter, draft, start, end } = operation
    setState({ operation, phase: 'transcribing' })
    let batch: Transcription | undefined
    let progress: string | undefined
    try {
      if ('clip' in source) {
        const remaining = await recordingSegments(source.clip, adapter, signal)
        batch = { remaining, total: remaining.length, text: '' }
      } else {
        batch = source
      }
      while (batch.remaining.length) {
        if (signal.aborted) return
        const { remaining, total, text }: Transcription = batch
        if (total > 1) {
          progress = `${total - remaining.length + 1}/${total}`
          setState({ operation, phase: 'transcribing', progress })
        }
        const part = await transcribe(remaining[0], adapter.id, signal)
        if (signal.aborted) return
        const gap = /[a-z0-9]$/i.test(text) && /^[a-z0-9]/i.test(part) ? ' ' : ''
        batch = { remaining: remaining.slice(1), total, text: text + gap + part }
      }
      if (!batch.text) throw Error('没有识别到文字')
    } catch (error) {
      if (signal.aborted) return
      const message = error instanceof Error ? error.message : '转写失败，请重试'
      setState({
        operation, phase: 'error', message: progress && batch?.remaining.length ? `第 ${progress} 段 · ${message}` : message,
        retry: batch?.remaining.length ? batch : 'clip' in source && source.clip instanceof File ? 'file' : 'record',
      })
      return
    }
    // Commit once to the original outbox. Navigation can replace the DOM
    // editor, and newer text must survive a late recognition result.
    const text = batch.text
    const input = visibleId.current === operation.id ? entry.current : null
    const caret = input?.selectionEnd
    operation.editDraft(value => {
      const from = value === draft ? start : caret ?? value.length
      const to = value === draft ? end : from
      return value.slice(0, from) + text + value.slice(to)
    })
    setState(undefined)
    if (!input) return
    const next = (input.value === draft ? start : input.selectionEnd) + text.length
    requestAnimationFrame(() => {
      if (entry.current !== input || visibleId.current !== operation.id || document.querySelector('dialog[open]')) return
      input.focus({ preventScroll: true })
      input.setSelectionRange(next, next)
    })
  }

  async function begin(clip?: File) {
    const input = entry.current
    if (!adapter || !input || !visible || (state && (!owner || state.phase !== 'error'))) return
    const controller = new AbortController()
    const operation = {
      controller, adapter, id, editDraft, returnToSession,
      draft: input.value, start: input.selectionStart, end: input.selectionEnd,
    }
    if (clip) return setState({ operation, phase: 'ready', clip })
    setState({ operation, phase: 'starting' })
    try {
      const result = await recordAudio(adapter, controller.signal, recording => {
        if (!controller.signal.aborted) setState({ operation, phase: 'recording', recording })
      })
      if (controller.signal.aborted) return
      if (result.confirmed) return submit(operation, result)
      setState({ operation, phase: 'ready', clip: result.clip })
    } catch (error) {
      if (!controller.signal.aborted)
        setState({ operation, phase: 'error', message: error instanceof Error ? error.message : '录音失败，请重试', retry: 'record' })
    }
  }

  if (!adapter) return
  if (state && !owner) {
    const recording = state.phase === 'recording' || state.phase === 'starting'
    const label = recording ? '录音中，返回原会话' : '返回语音输入所在会话'
    const trigger = (
      <IconButton id="voice" label={label} title={label} className="size-7" onClick={state.operation.returnToSession}>
        <Mic size={16} className={recording ? 'text-negative' : 'text-ink'} />
      </IconButton>
    )
    return { trigger }
  }
  const picker = <input ref={file} id="voice-file" hidden type="file" accept={audioFormats.join(',')} onChange={event => {
    const selected = event.currentTarget.files?.[0]
    event.currentTarget.value = ''
    if (selected) void begin(selected)
  }} />
  const trigger = (
    <IconButton id="voice" label="语音输入" className="size-7"
      title={`开始录音 · ${adapter.name}（右键选择音频）`}
      onClick={() => void begin()}
      onContextMenu={event => {
        event.preventDefault()
        file.current?.click()
      }}>
      <Mic size={16} />
    </IconButton>
  )
  const toolbar = state && (
    <div data-voice={state.phase} className="flex min-h-7 items-center gap-3 text-xs text-muted">
      <IconButton autoFocus label={state.phase === 'transcribing' ? '取消转写' : '取消录音'} title="取消 (Esc)"
        className="size-7 shrink-0 rounded-full bg-neutral-100" onClick={cancel}><X size={16} /></IconButton>
      {state.phase === 'recording' ? (
        <Waveform level={state.recording.level} />
      ) : state.phase === 'ready' ? (
        <span role="status" className="min-w-0 flex-1 truncate">{state.clip instanceof File ? state.clip.name : '录音已停止'}</span>
      ) : state.phase === 'error' ? (
        <span role="alert" className="min-w-0 flex-1 wrap-anywhere text-negative">{state.message}</span>
      ) : (
        <span role="status" className="mr-10 flex flex-1 items-center justify-center gap-2">
          <LoaderCircle size={15} className="motion-safe:animate-spin" />
          {state.phase === 'starting' ? '正在连接麦克风…' : state.progress ? `转写中 ${state.progress}` : '转写中…'}
        </span>
      )}
      {(state.phase === 'recording' || state.phase === 'ready') && (
        <IconButton label={state.phase === 'recording' ? '停止并转写' : '转写'} title={`使用 ${adapter.name} 转写`}
          className="size-7 shrink-0 rounded-full" variant="primary"
          onClick={state.phase === 'recording' ? state.recording.finish : () => void submit(state.operation, state)}>
          <Check size={16} />
        </IconButton>
      )}
      {state.phase === 'error' && (
        <IconButton label={state.retry === 'record' ? '重新录音' : state.retry === 'file' ? '重新选择音频' : '重试转写'}
          className="size-7 shrink-0 rounded-full" onClick={() => {
            if (state.retry === 'file') file.current?.click()
            else if (state.retry === 'record') void begin()
            else void submit(state.operation, state.retry)
          }}>
          <RotateCw size={15} />
        </IconButton>
      )}
    </div>
  )
  return { trigger, picker, toolbar }
}
