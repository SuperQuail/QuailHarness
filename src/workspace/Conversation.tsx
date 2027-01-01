import { Fragment, memo, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import {
  ChevronRight,
  File,
  Folder,
  Pencil,
  Search,
  Terminal,
} from 'lucide-react'
import { Actions, Button, Collapse, Dialog, OverlayScrollbar, cn } from '@quail/ui'
import { OperationDetail } from './OperationDetail'
import { ActivityBlock, ActivitySection } from './RunActivity'
import { CopyText, Markdown } from './Markdown'
import { FileReferenceText } from './FileMentions'
import { call, type ImageFile, type MessageImage, type Target } from './host'
import { imageFormats, SpeakButton } from './hostMedia'
import { botName, globalId } from './sessions'
import type { ImageAttachment, Part, Step, WorkspaceSession } from './types'

const Inline = memo(function Inline({ text }: { text: string }) {
  return (
    <>
      {text.split(/(`[^`]+`)/g).map((part, i) =>
        i % 2 ? (
          <code key={i} className="rounded-xs bg-neutral-100 px-1 py-px font-mono text-[.9em]">
            {part.slice(1, -1)}
          </code>
        ) : (
          <Fragment key={i}>{part}</Fragment>
        ),
      )}
    </>
  )
})
const icons = { directory: Folder, edit: Pencil, terminal: Terminal, file: File, search: Search }
function Operation({ step, initial }: { step: Step; initial: boolean }) {
  const detailId = useId()
  const [open, setOpen] = useState(initial)
  const Icon = icons[step.icon]
  return (
    <div>
      <Button
        data-action="step"
        variant="ghost"
        aria-expanded={open}
        aria-controls={open ? detailId : undefined}
        className="h-auto min-h-8 w-full justify-start gap-2 rounded-md px-1 py-0.5 text-left text-[.95em] font-normal"
        onClick={() => setOpen((value) => !value)}
      >
        <ChevronRight
          size={14}
          className={cn('text-muted transition-transform duration-200', open && 'rotate-90')}
        />
        <Icon size={14} className="text-muted" />
        <span className="truncate">{step.label}</span>
        <span className="shrink-0 text-[.92em] text-muted tabular-nums">{step.meta}</span>
      </Button>
      <Collapse open={open}>
        <div
          id={detailId}
          className="pt-0.5 pr-1 pb-2.5 pl-12 text-[.92em] leading-[1.7] text-neutral-700 max-sm:pl-5"
        >
          <OperationDetail step={step} />
        </div>
      </Collapse>
    </div>
  )
}
function OperationGroup({ part, initial }: { part: Extract<Part, { t: 'steps' }>; initial: boolean }) {
  const [open, setOpen] = useState(true)
  return (
    <ActivitySection kind="steps" open={open} toggle={() => setOpen(!open)}
      meta={<span className="text-muted tabular-nums">{part.total}</span>}>
      {part.items.map((step, i) => (
        <Operation key={i} step={step} initial={initial && i === 3} />
      ))}
    </ActivitySection>
  )
}
type Events = {
  select?: (id: string) => void
  openAgent?: (id: string) => void
  reuseImage?: (file: ImageAttachment) => void
}

function HistoryImage({ target, image, reuseImage }: Pick<Events, 'reuseImage'> & { target: Target; image: MessageImage }) {
  const { workspaceID, sessionID } = target
  const { messageID, partIndex, name } = image
  const tile = useRef<HTMLButtonElement>(null)
  const [visible, setVisible] = useState(false)
  const [open, setOpen] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const [file, setFile] = useState<ImageAttachment | null>()
  const active = visible || open

  // Keep bytes only near the viewport. Polling and streamed updates replace
  // the line objects, so fetch by stable identifiers and abort on navigation.
  useEffect(() => {
    const observer = new IntersectionObserver(([entry]) => setVisible(entry.isIntersecting), { rootMargin: '160px' })
    observer.observe(tile.current!)
    return () => observer.disconnect()
  }, [])
  useEffect(() => {
    setFile(undefined)
    if (!active) return
    const controller = new AbortController()
    const { signal } = controller
    call<ImageFile>('messageImage', { workspaceID, sessionID, messageID, partIndex }, signal).then(result => {
      if (signal.aborted) return
      const { mime, data } = result
      if (result.name !== name || !imageFormats.includes(mime) || typeof data !== 'string' || !data) return setFile(null)
      setFile({ name, mime, data, preview: `data:${mime};base64,${data}` })
    }).catch(() => { if (!signal.aborted) setFile(null) })
    return () => controller.abort()
  }, [active, workspaceID, sessionID, messageID, partIndex, name, attempt])

  return <>
    <Button ref={tile} variant="outline" className="h-24 w-36 max-w-full overflow-hidden bg-white p-0 text-xs text-muted"
      aria-label={file === null ? `重新加载 ${name}` : `预览 ${name}`} disabled={file === undefined}
      onClick={() => file ? setOpen(true) : setAttempt(n => n + 1)}>
      {file ? <img className="size-full object-contain" alt={name} src={file.preview} onError={() => { setOpen(false); setFile(null) }} />
        : file === null ? '图片不可用，点击重试' : '加载中…'}
    </Button>
    {open && file && <Dialog title={<span className="block max-w-[70vw] truncate">{name}</span>} onClose={() => setOpen(false)}
      style={{ width: 'min(960px, 94vw)' }} footer={<Actions>
        <Button variant="primary" disabled={!reuseImage} onClick={() => { setOpen(false); reuseImage?.(file) }}>添加到草稿</Button>
      </Actions>}>
      <img className="mx-auto max-h-[68vh] max-w-full object-contain" src={file.preview} alt={name} />
    </Dialog>}
  </>
}

function Block({ part, initial, rich, select, reuseImage, openAgent }: Events & { part: Part; initial: boolean; rich?: boolean }) {
  switch (part.t) {
    case 'images':
      return <div className="flex min-w-0 flex-wrap gap-2">
        {part.images.map(image => typeof image?.messageID === 'string' && image.messageID && typeof image.name === 'string' &&
          Number.isSafeInteger(image.partIndex) && image.partIndex >= 0 && (
            <HistoryImage key={`${image.messageID}/${image.partIndex}`} image={image} target={part.target} reuseImage={reuseImage} />
          ))}
      </div>
    case 'activity':
      return <ActivityBlock part={part} openAgent={openAgent} />
    case 'sketch':
      return (
        <img src={part.preview} alt={part.text} className="w-full max-w-md rounded-lg border border-line" />
      )
    case 'p':
      if (rich) return <Markdown text={part.text} />
      return (
        <p className="whitespace-pre-wrap wrap-anywhere">
          {part.fileReferences?.length
            ? <FileReferenceText text={part.text} refs={part.fileReferences} plain={text => <Inline text={text} />} />
            : <Inline text={part.text} />}
        </p>
      )
    case 'ul':
      return (
        <ul className="list-disc space-y-0.5 pl-5">
          {part.items.map((item, i) => (
            <li key={i}>
              <Inline text={item} />
            </li>
          ))}
        </ul>
      )
    case 'steps':
      return <OperationGroup part={part} initial={initial} />
    case 'dispatch':
      return (
        <Button
          className="dispatchLink max-w-full justify-self-start"
          disabled={part.disabled}
          data-action="session"
          onClick={() => select?.(part.id)}
        >
          <Folder size={16} />
          <span className="truncate">{part.name}</span>
          <ChevronRight size={15} />
        </Button>
      )
  }
}

export type ScrollPositions = Map<string, { top: number; follow: boolean }>
type Props = Events & {
  agent?: { name: string; side: boolean; positions: ScrollPositions }
  hosted?: boolean
  loading?: boolean
  busyLabel?: string
  earlier?: { next: string; loading?: boolean; error?: string; load: () => void }
  session: WorkspaceSession
  fontSize: number
}
export function Conversation({ session, fontSize, hosted, loading, busyLabel, earlier, agent, ...events }: Props) {
  const panel = useRef<HTMLElement>(null)
  const article = useRef<HTMLElement>(null)
  const positions = useRef<ScrollPositions>(agent?.positions ?? new Map())
  const lastFollow = useRef('')
  const global = session.id === globalId
  const count = session.messages.length
  const anchor = useRef<{ id: string; next: string; node: Element; top: number; height: number; scrollTop: number } | null>(null)
  function loadEarlier() {
    const scroll = panel.current
    if (!scroll || !earlier || earlier.loading) return
    const top = scroll.getBoundingClientRect().top
    const row = Array.from(scroll.querySelectorAll('.msg')).find(node => node.getBoundingClientRect().bottom > top)
    if (row) anchor.current = { id: session.id, next: earlier.next, node: row, top: row.getBoundingClientRect().top,
      height: scroll.scrollHeight, scrollTop: scroll.scrollTop }
    earlier.load()
  }
  // Anchor a real message, not just the scroll height. Concurrent streaming at
  // the bottom and browser scroll anchoring must not move the reader twice.
  useLayoutEffect(() => {
    const saved = anchor.current
    if (!saved) return
    if (saved.id !== session.id || earlier?.error) { anchor.current = null; return }
    if (saved.next === earlier?.next) return
    anchor.current = null
    const scroll = panel.current!
    const position = positions.current.get(session.id)
    if (!position || !scroll.clientHeight) return
    position.follow = false
    scroll.scrollTop = saved.node.isConnected ? scroll.scrollTop + saved.node.getBoundingClientRect().top - saved.top
      : saved.scrollTop + scroll.scrollHeight - saved.height
    position.top = scroll.scrollTop
  }, [session.id, earlier?.next, earlier?.error])
  useLayoutEffect(() => {
    const scroll = panel.current!
    if (loading) return
    const saved = positions.current.get(session.id)
    const position = saved ?? { top: 0, follow: !!hosted }
    positions.current.set(session.id, position)
    function restore() {
      if (scroll.clientHeight) scroll.scrollTop = position.follow ? scroll.scrollHeight : position.top
    }
    function remember() {
      if (!scroll.clientHeight) return
      position.top = scroll.scrollTop
      position.follow = scroll.scrollHeight - scroll.clientHeight - scroll.scrollTop <= 24
    }
    restore()
    if (!hosted && !saved) remember()
    // Cumulative previews change the height without adding another message.
    const observer = new ResizeObserver(() => {
      if (position.follow) restore()
    })
    observer.observe(article.current!)
    observer.observe(scroll)
    scroll.addEventListener('scroll', remember)
    return () => {
      observer.disconnect()
      scroll.removeEventListener('scroll', remember)
    }
  }, [session.id, hosted, loading])
  // An explicit send (including append) follows bottom once and resumes
  // bottom-following until the reader scrolls away from the bottom.
  useLayoutEffect(() => {
    const request = session.followRequest
    if (!request) return
    const token = `${session.id}\n${request}`
    if (lastFollow.current === token) return
    lastFollow.current = token
    let position = positions.current.get(session.id)
    if (!position) {
      position = { top: 0, follow: true }
      positions.current.set(session.id, position)
    }
    anchor.current = null
    position.follow = true
    const scroll = panel.current
    if (scroll && scroll.clientHeight) {
      scroll.scrollTop = scroll.scrollHeight
      position.top = scroll.scrollTop
    }
  }, [session.id, session.followRequest])
  return (
    <div className="relative min-h-0 flex-1">
      <section
        id={agent ? 'agent-scroll' : 'scroll'}
        tabIndex={0}
        aria-label="会话内容"
        ref={panel}
        onScroll={event => {
          const scroll = event.currentTarget
          if (hosted && !global && !loading && !earlier?.error && scroll.scrollTop <= 1 && scroll.scrollHeight > scroll.clientHeight) loadEarlier()
        }}
        className={cn(
          'peer h-full overflow-y-auto [scrollbar-width:none] forced-colors:[scrollbar-width:auto] px-10 max-[1180px]:px-7 max-[860px]:px-4',
          (count > 0 || !global) && 'pt-8 pb-7 max-[860px]:pt-5',
          agent?.side && 'px-3! pt-4! pb-4!',
          !count && !busyLabel && 'grid items-center',
        )}
      >
        <article
          key={session.id}
          ref={article}
          id={agent ? 'agent-conversation' : 'conversation'}
          style={{ fontSize }}
          className="mx-auto grid w-full max-w-[760px] min-w-0 grid-cols-1 gap-7"
        >
          {earlier && <div className="grid justify-items-center gap-1 text-xs text-muted">
            {earlier.error && <span role="alert">{earlier.error}</span>}
            <Button size="sm" variant="ghost" disabled={earlier.loading} data-action="earlierMessages" onClick={loadEarlier}>
              {earlier.loading ? '正在加载…' : earlier.error ? '重试' : '加载更早消息'}
            </Button>
          </div>}
          {session.messages.map((m, i) => (
            <div
              className={cn(
                'msg grid min-w-0 grid-cols-1 gap-3',
                m.role === 'user' && 'max-w-[88%] justify-self-end gap-1.5',
              )}
              key={m.key ?? i}
              data-role={m.role}
            >
              <div
                className={cn(
                  'group flex items-center gap-2 text-xs text-muted',
                  m.role === 'user' && 'order-last justify-end pr-1',
                )}
              >
                {m.role === 'user' ? (m.senderTask
                  ? <button type="button" className="hover:text-ink hover:underline" onClick={() => events.openAgent?.(m.senderTask!)}>{m.sender}</button>
                  : <span className={m.sender ? undefined : 'sr-only'}>{m.sender || '你'}</span>)
                  : <b className="text-[13px] font-semibold text-ink">{agent?.name ?? (global ? botName : 'QuailHarness')}</b>}
                {m.time && <time>{m.time}</time>}
                {hosted && m.role === 'bot' && m.parts.some(part => part.t === 'p' && part.text) && (
                  <div className="opacity-0 transition-opacity group-hover:opacity-100 focus-within:opacity-100 [@media(hover:none)]:opacity-100">
                    <CopyText label="复制回复" text={m.parts.flatMap(part => part.t === 'p' ? [part.text] : []).join('\n')} />
                  </div>
                )}
                {hosted && m.role === 'bot' && (
                  <SpeakButton text={m.parts.flatMap(part => part.t === 'p' ? [part.text] : []).join('\n')} />
                )}
              </div>
              <div
                className={cn(
                  'grid min-w-0 grid-cols-1 gap-4 leading-[1.75] text-neutral-800',
                  m.role === 'user' && 'rounded-xl bg-neutral-100 px-4 py-2.5 text-ink',
                )}
              >
                {m.parts.map((part, j) => (
                  <Block key={j} part={part} rich={hosted && m.role === 'bot'} initial={i === 1 && j === 0} {...events} />
                ))}
              </div>
            </div>
          ))}
          {busyLabel && (
            <div role="status" className={cn('flex items-center text-xs text-muted', session.messages.at(-1)?.role === 'bot' && '-mt-3')}>
              <span className="run-dots" aria-hidden="true"><span /><span /><span /></span>
              <span className="sr-only">{busyLabel}</span>
            </div>
          )}
          {!count && loading && !busyLabel && <p role="status" className="text-center text-sm text-muted">正在加载会话…</p>}
          {!count && !loading && !busyLabel && (global ? (
            <p className="text-center text-lg font-medium text-muted">和 {botName} 对话</p>
          ) : (
            <h1 className="text-center text-xl font-normal">新会话</h1>
          ))}
        </article>
      </section>
      <OverlayScrollbar key={session.id} viewport={panel} />
    </div>
  )
}
