import { Fragment, useEffect, useId, useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode, type RefObject } from 'react'
import { FileText } from 'lucide-react'
import { call, type Space } from './host'
import { editReferences, fileEnd, fileToken, referenceQuery, type FileReference } from './fileReferences'
import type { Session } from './types'

// Use identical ranges for the textarea backdrop, optimistic echo and history.
// The textarea still owns selection, clipboard, IME, wrapping and accessibility.
export function FileReferenceText({ text, refs, plain }: {
  text: string; refs: FileReference[]; plain?: (text: string) => ReactNode
}) {
  const parts: ReactNode[] = []
  let pos = 0
  for (const { start, path } of refs) {
    const token = fileToken(path)
    if (start < pos || !text.startsWith(token, start)) continue
    const before = text.slice(pos, start)
    parts.push(<Fragment key={start}>
      {plain ? plain(before) : before}
      <span data-file-reference={path} title={path}
        className="box-decoration-clone rounded-[4px] bg-neutral-200 ring-1 ring-neutral-300">{token}</span>
    </Fragment>)
    pos = start + token.length
  }
  return <>{parts}{plain ? plain(text.slice(pos)) : text.slice(pos)}</>
}

type Selection = NonNullable<ReturnType<typeof referenceQuery>> & { text: string }
type Results = { selection: Selection; items: string[]; error?: string; truncated?: boolean }
type Options = {
  space?: Pick<Space, 'id' | 'sshEpoch'>
  entry: RefObject<HTMLTextAreaElement | null>
  draft: string
  refs?: FileReference[]
  patch: (change: Partial<Session>) => void
}

export function useFileMentions({ space, entry, draft, refs, patch }: Options) {
  const listID = useId()
  const composing = useRef(false)
  const backdrop = useRef<HTMLDivElement>(null)
  const caret = useRef<number | null>(null)
  const [selection, setSelection] = useState<Selection>()
  const [result, setResult] = useState<Results>()
  const [index, setIndex] = useState(0)
  const workspaceID = space?.id
  const active = workspaceID && selection?.text === draft ? selection : undefined
  const full = (refs?.length ?? 0) >= 64
  const current = active && result?.selection === active ? result : undefined
  const items = current?.items ?? []
  const optionID = (i: number) => `${listID}-${i}`

  function close() { setSelection(undefined) }
  function follow(input: HTMLTextAreaElement, tags = refs) {
    const { value, selectionStart, selectionEnd } = input
    if (!workspaceID || composing.current || selectionStart !== selectionEnd) return close()
    const range = referenceQuery(value, selectionStart, tags)
    if (!range) return close()
    if (selection?.text === value && selection.end === selectionStart) return
    setIndex(0)
    setSelection({ ...range, text: value })
  }
  useEffect(() => {
    if (!active || full) return
    const controller = new AbortController()
    const { signal } = controller
    const timer = window.setTimeout(async () => {
      try {
        const data = await call<Pick<Results, 'items' | 'truncated'>>('inspect', {
          workspaceID, action: 'fileSearch', text: active.query,
        }, signal)
        if (!signal.aborted) setResult({ ...data, selection: active })
      } catch {
        if (!signal.aborted) setResult({ selection: active, items: [], error: '文件搜索失败，请检查工作区连接后重试' })
      }
    }, 100)
    return () => { window.clearTimeout(timer); controller.abort() }
  }, [workspaceID, active, full])
  useEffect(() => { close(); setResult(undefined) }, [workspaceID, space?.sshEpoch])
  useLayoutEffect(() => {
    if (items.length) document.getElementById(optionID(index))?.scrollIntoView({ block: 'nearest' })
  }, [current, index])
  function syncScroll() {
    if (backdrop.current && entry.current) backdrop.current.scrollTop = entry.current.scrollTop
  }
  useLayoutEffect(() => {
    if (caret.current != null && entry.current) {
      entry.current.setSelectionRange(caret.current, caret.current)
      caret.current = null
    }
    syncScroll()
  }, [draft, refs])

  function replace(start: number, end: number, path?: string) {
    const suffix = draft.slice(end)
    const token = path ? fileToken(path) : ''
    const insert = path && !/^\s/.test(suffix) ? token + ' ' : token
    const shift = insert.length - (end - start)
    const before = refs?.filter(ref => fileEnd(ref) <= start) ?? []
    const after = refs?.filter(ref => ref.start >= end).map(ref => ({ ...ref, start: ref.start + shift })) ?? []
    if (path) before.push({ start, path })
    caret.current = start + insert.length
    close()
    patch({ draft: draft.slice(0, start) + insert + suffix, fileReferences: [...before, ...after] })
    entry.current?.focus({ preventScroll: true })
  }
  function choose(path: string) {
    if (active && entry.current?.selectionStart === active.end && entry.current.selectionEnd === active.end) {
      replace(active.start, active.end, path)
    }
  }
  function onKeyDown(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (composing.current || e.nativeEvent.isComposing || e.keyCode === 229) return true
    if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return false
    if (active) {
      switch (e.key) {
        case 'Escape':
          e.preventDefault()
          close()
          return true
        case 'ArrowUp':
        case 'ArrowDown':
          if (!items.length) return false
          e.preventDefault()
          setIndex(i => (i + (e.key === 'ArrowUp' ? -1 : 1) + items.length) % items.length)
          return true
        case 'Tab':
        case 'Enter':
          if (e.key === 'Tab' && !items.length) return false
          e.preventDefault()
          if (items[index]) choose(items[index])
          else if (current || full) close()
          return true
      }
    }
    const { selectionStart: pos, selectionEnd } = e.currentTarget
    if (refs?.length && pos === selectionEnd && (e.key === 'Backspace' || e.key === 'Delete')) {
      const ref = refs.find(r => e.key === 'Delete' ? r.start === pos :
        fileEnd(r) === pos || (draft[pos - 1] === ' ' && fileEnd(r) === pos - 1))
      if (ref) {
        e.preventDefault()
        replace(ref.start, Math.max(pos, fileEnd(ref)))
        return true
      }
    }
    return false
  }
  const status = full ? '每条消息最多引用 64 处' : !current ? '正在查找文件…' : current.error || (
    current.truncated ? (items.length ? '仅显示部分结果，可继续输入' : '已搜索的文件中没有匹配项')
      : !items.length ? '未找到匹配文件' : ''
  )
  return {
    onKeyDown,
    input: {
      'aria-autocomplete': space ? 'list' as const : undefined,
      'aria-controls': active ? listID : undefined,
      'aria-activedescendant': items.length ? optionID(index) : undefined,
      onChange: ({ currentTarget: input }: { currentTarget: HTMLTextAreaElement }) => {
        const fileReferences = editReferences(draft, input.value, refs, input.selectionStart)
        patch({ draft: input.value, fileReferences })
        follow(input, fileReferences)
      },
      onSelect: () => { if (active && entry.current) follow(entry.current) },
      onClick: () => { if (entry.current) follow(entry.current) },
      onBlur: close,
      onScroll: syncScroll,
      onCompositionStart: () => { composing.current = true; close() },
      onCompositionEnd: () => { composing.current = false; if (entry.current) follow(entry.current) },
    },
    highlights: !!refs?.length && <div ref={backdrop} aria-hidden="true"
      className="pointer-events-none absolute inset-0 overflow-hidden font-[family-name:var(--q-font)] leading-relaxed wrap-break-word whitespace-pre-wrap text-transparent">
      <FileReferenceText text={draft} refs={refs} />{draft.endsWith('\n') && '\n'}
    </div>,
    menu: active && <div className="absolute bottom-[calc(100%+8px)] left-0 z-10 w-full max-w-[520px] rounded-xl border border-line bg-white p-1 shadow-(--q-shadow)"
      onMouseDown={e => e.preventDefault()}>
      <div id={listID} role="listbox" aria-label="引用工作区文件" aria-busy={!current && !full}
        className="max-h-[min(280px,35vh)] overflow-y-auto overscroll-contain">
        {items.map((path, i) => {
          const split = path.lastIndexOf('/') + 1
          return <div key={path} id={optionID(i)} role="option" aria-selected={index === i} title={path}
            className="flex h-9 cursor-pointer items-center gap-2 rounded-md px-2 text-[13px] aria-selected:bg-neutral-100"
            onMouseMove={() => setIndex(i)} onClick={() => choose(path)}>
            <FileText size={15} className="text-muted" />
            <span className="min-w-0 truncate">{path.slice(split)}</span>
            {!!split && <span className="min-w-0 flex-1 truncate text-xs text-muted">{path.slice(0, split)}</span>}
          </div>
        })}
      </div>
      {status && <div role="status" className="px-2 py-2 text-xs text-muted">{status}</div>}
    </div>,
  }
}
