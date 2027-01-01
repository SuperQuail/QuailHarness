import { useEffect, useRef, useState } from 'react'
import { Button, Dialog } from '@quail/ui'
import { Appearance } from './Appearance'

export type ConflictFile = { path: string; reason: string }
export type ConflictPayload = { title?: string; files: ConflictFile[] }
export type ConflictDecision = 'auto' | 'cancel'

const expired = '这次回退请求已过期或已处理，不能重复选择。请关闭窗口，需要回退时请重新发起。'
const invalid = '回退冲突请求无效。请关闭窗口并重新发起回退。'
const unconfirmed = '无法确认回退结果。请关闭窗口并核实，切勿重复提交。'
const defaultTitle = '回退冲突'

// Only the host page itself counts: file://, other hosts, other paths and queries never match.
const route = /^http:\/\/127\.0\.0\.1:[1-9]\d*\/index\.html#rollback-conflict\/([A-Za-z0-9._~-]+)$/

// Preserve line breaks and tabs, but make hidden direction changes and controls visible.
function visible(value: string) {
  return value.replace(/(?![\n\t])[\p{Cc}\p{Cf}\u2028\u2029]/gu, (char) => {
    const hex = char.codePointAt(0)!.toString(16)
    return hex.length > 4 ? `\\u{${hex}}` : `\\u${hex.padStart(4, '0')}`
  })
}

export function parseConflict(data: unknown): ConflictPayload {
  if (!data || typeof data !== 'object') throw new Error()
  const { title, files } = data as { title?: unknown; files?: unknown }
  if (!Array.isArray(files) || !files.length) throw new Error()
  const parsed = files.map((file) => {
    if (!file || typeof file !== 'object') throw new Error()
    const { path, reason } = file as { path?: unknown; reason?: unknown }
    if (typeof path !== 'string' || !path.trim() || typeof reason !== 'string') throw new Error()
    return { path, reason }
  })
  return { title: typeof title === 'string' && title.trim() ? title : undefined, files: parsed }
}

/**
 * The rollback conflict chooser. It offers exactly two actions, and every way out
 * (Escape, backdrop, dialog close) resolves to the safe `cancel` decision.
 */
export function ConflictDialog({
  request,
  decide,
  onDone,
}: {
  request: Promise<ConflictPayload | string>
  decide: (decision: ConflictDecision, data: ConflictPayload) => Promise<string>
  onDone?: () => void
}) {
  const [data, setData] = useState<ConflictPayload>()
  const [message, setMessage] = useState('正在加载冲突详情…')
  const [busy, setBusy] = useState(false)
  const locked = useRef(false)
  const backdrop = useRef(false)
  const cancel = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    let active = true
    request.then((result) => {
      if (!active) return
      if (typeof result === 'string') setMessage(result)
      else setData(result)
    })
    return () => {
      active = false
    }
  }, [request])

  // The dialog opens before the conflicts arrive, so the safe choice takes focus late.
  useEffect(() => {
    if (data && cancel.current) {
      cancel.current.dataset.initialFocus = ''
      cancel.current.focus()
    }
  }, [data])

  function finish(status: string) {
    setMessage(status)
    setData(undefined)
    setBusy(false)
  }

  async function submit(decision: ConflictDecision) {
    if (!data || locked.current) return
    locked.current = true
    setBusy(true)
    try {
      const status = await decide(decision, data)
      finish(status)
      onDone?.()
    } catch (error) {
      finish(error === expired ? expired : unconfirmed)
    }
  }

  return (
    <Dialog
      open
      className="rollback-conflict"
      title={defaultTitle}
      onKeyDown={(event) => {
        if (event.key !== 'Escape' || event.nativeEvent.isComposing) return
        event.preventDefault()
        void submit('cancel')
      }}
      onCancel={(event) => {
        event.preventDefault()
        void submit('cancel')
      }}
      onPointerDown={(event) => {
        backdrop.current = event.target === event.currentTarget
      }}
      onClick={(event) => {
        const outside = backdrop.current && event.target === event.currentTarget
        backdrop.current = false
        if (!outside) return
        event.preventDefault()
        void submit('cancel')
      }}
      onClose={() => void submit('cancel')}
      footer={
        data && (
          <>
            <p id="conflict-files" role="status" className="mr-auto text-xs text-muted">
              {busy ? '正在提交决定…' : `冲突文件 · ${data.files.length} 个`}
            </p>
            <Button
              ref={cancel}
              data-autofocus
              onBlur={(event) => {
                delete event.currentTarget.dataset.initialFocus
              }}
              variant="primary"
              disabled={busy}
              onClick={() => submit('cancel')}
            >
              取消回退
            </Button>
            <Button disabled={busy} onClick={() => submit('auto')}>
              自动处理
            </Button>
          </>
        )
      }
    >
      {data ? <ConflictDetails data={data} /> : <p role="status">{message}</p>}
    </Dialog>
  )
}

function ConflictDetails({ data }: { data: ConflictPayload }) {
  return (
    <ul tabIndex={0} aria-labelledby="conflict-files" className="font-mono text-[12.5px]">
      {data.files.map((file, index) => {
        const split = Math.max(file.path.lastIndexOf('/'), file.path.lastIndexOf('\\')) + 1
        return (
          <li key={index}>
            <span className="text-muted">{visible(file.path.slice(0, split))}</span>
            <span className="inline-block max-w-full font-medium text-ink [overflow-wrap:break-word]">
              {visible(file.path.slice(split))}
            </span>
          </li>
        )
      })}
    </ul>
  )
}

function RollbackConflictPage({
  request,
  decide,
  onHide,
}: {
  request: Promise<ConflictPayload | string>
  decide: (decision: ConflictDecision, data: ConflictPayload) => Promise<string>
  onHide: () => void
}) {
  const [done, setDone] = useState(false)
  useEffect(() => {
    // Only a window the host opened by script may close itself.
    if (done && window.opener) window.close()
  }, [done])
  useEffect(() => {
    window.addEventListener('pagehide', onHide)
    return () => window.removeEventListener('pagehide', onHide)
  }, [onHide])
  return <ConflictDialog request={request} decide={decide} onDone={() => setDone(true)} />
}

/** Standalone page: index.html#rollback-conflict/<token>, same origin as the desktop host. */
export function rollbackConflictPage() {
  const match = route.exec(location.href)
  if (!match || window.top !== window) return null
  const endpoint = `/rollback-conflict/${match[1]}`
  history.replaceState(null, '', location.pathname)
  document.title = defaultTitle
  let loaded = false
  let settled = false

  async function exchange(decision?: ConflictDecision, keepalive = false) {
    const response = await fetch(endpoint, {
      method: decision ? 'POST' : 'GET',
      headers: decision ? { 'Content-Type': 'application/json' } : undefined,
      body: decision ? JSON.stringify({ decision }) : undefined,
      mode: 'same-origin',
      credentials: 'omit',
      cache: 'no-store',
      redirect: 'error',
      keepalive,
      signal: keepalive ? undefined : AbortSignal.timeout(decision ? 30_000 : 15_000),
    })
    if ([404, 409, 410].includes(response.status)) throw expired
    if (!response.ok) throw new Error()
    if (!/^application\/json\s*(;|$)/i.test(response.headers.get('Content-Type') ?? '')) {
      throw decision ? new Error() : invalid
    }
    return response.json()
  }

  async function decide(decision: ConflictDecision, data: ConflictPayload) {
    settled = true
    const result: unknown = await exchange(decision)
    if (!result || typeof result !== 'object' || (result as { ok?: unknown }).ok !== true) throw new Error()
    return decision === 'auto'
      ? `已发送「自动处理」请求：这 ${data.files.length} 个冲突文件将交给 AI 合并，校验通过后继续回退。现在可以关闭此窗口。`
      : '已取消回退，所有文件保持不变。现在可以关闭此窗口。'
  }

  // Closing the window without choosing is still a cancel, as long as nothing was sent yet.
  const onHide = () => {
    if (loaded && !settled) void exchange('cancel', true).catch(() => {})
  }

  const request = exchange()
    .then((data) => {
      try {
        const parsed = parseConflict(data)
        loaded = true
        return parsed
      } catch {
        throw invalid
      }
    })
    .catch((error) =>
      error === expired || error === invalid ? String(error) : '无法加载冲突详情。请关闭窗口并重新发起回退。',
    )

  return (
    <Appearance>
      <RollbackConflictPage request={request} decide={decide} onHide={onHide} />
    </Appearance>
  )
}

const previewFiles: ConflictFile[] = [
  { path: 'src/workspace/Workspace.tsx', reason: 'overlapping or binary edits' },
  { path: 'internal/desktop/rollback.go', reason: 'concurrent addition or deletion' },
  { path: 'runner/local/internal/proc/sandbox_windows.go', reason: 'incompatible permissions' },
  { path: 'app/internal/store/ent/usagerecord/usagerecord.go', reason: 'incompatible file types' },
]

/** Development only: index.html#rollback-conflict-preview with in-memory sample data. */
export function rollbackConflictPreview() {
  if (!import.meta.env.DEV || window.top !== window) return null
  if (location.hash !== '#rollback-conflict-preview') return null
  // Only the tab title marks the preview; the dialog itself looks exactly like the real one.
  document.title = '回退冲突预览'
  const request = Promise.resolve<ConflictPayload | string>({ files: previewFiles })

  // In-memory only: no request, no write, and nothing is claimed as applied.
  async function decide(decision: ConflictDecision, data: ConflictPayload) {
    const body = JSON.stringify({ decision })
    return decision === 'auto'
      ? `预览：内存中模拟发送 ${body}（${data.files.length} 个文件），没有发送任何请求，也没有写入任何内容。刷新页面可演示另一个操作。`
      : `预览：内存中模拟发送 ${body}，没有发送任何请求，也没有写入任何内容。刷新页面可演示另一个操作。`
  }

  return (
    <Appearance>
      <ConflictDialog request={request} decide={decide} />
    </Appearance>
  )
}
