import { useEffect, useRef, useState, type ReactNode, type ComponentPropsWithRef } from 'react'
import { clsx } from 'clsx'
import { Button } from './core.js'
import { Progress } from './Primitives.js'
export type UploadEntry = {
  id: number
  file: File
  status: 'ready' | 'uploading' | 'cancelled' | 'failed' | 'done' | 'invalid'
  progress: number
  error?: string
}
export type UploadProps = Omit<ComponentPropsWithRef<'div'>, 'onChange'> & {
  accept?: string
  multiple?: boolean
  disabled?: boolean
  maxBytes?: number
  validate?: (f: File) => string | undefined
  request?: (file: File, ctx: { signal: AbortSignal; onProgress: (n: number) => void }) => Promise<void>
  onChange?: (files: UploadEntry[]) => void
  renderFile?: (entry: UploadEntry) => ReactNode
}
const labels = {
  ready: '待上传',
  uploading: '上传中',
  cancelled: '已取消',
  failed: '失败',
  done: '已完成',
  invalid: '文件无效',
}
export function Upload({
  accept,
  multiple = true,
  disabled,
  maxBytes,
  validate,
  request,
  onChange,
  renderFile,
  className,
  children,
  ...p
}: UploadProps) {
  const input = useRef<HTMLInputElement>(null),
    counter = useRef(0),
    controllers = useRef(new Map<number, AbortController>())
  const [queue, render] = useState<UploadEntry[]>([])
  const [dragging, setDragging] = useState(false)
  const files = useRef(queue),
    callback = useRef(onChange),
    latestRequest = useRef(request)
  useEffect(() => {
    callback.current = onChange
    latestRequest.current = request
  }, [onChange, request])
  useEffect(() => {
    const map = controllers.current
    return () => {
      for (const ctrl of map.values()) ctrl.abort()
      map.clear()
    }
  }, [])
  function publish(list: UploadEntry[]) {
    files.current = list
    render(list)
    callback.current?.(list)
  }
  function update(id: number, patch: Partial<UploadEntry>) {
    publish(files.current.map((x) => (x.id === id ? { ...x, ...patch } : x)))
  }
  async function start({ id, file }: UploadEntry) {
    const req = latestRequest.current
    if (!req || controllers.current.has(id)) return
    const ctrl = new AbortController()
    controllers.current.set(id, ctrl)
    const live = () => !ctrl.signal.aborted && controllers.current.get(id) === ctrl
    update(id, { status: 'uploading', progress: 0, error: undefined })
    try {
      await req(file, {
        signal: ctrl.signal,
        onProgress: (n) => {
          if (live()) update(id, { progress: Number.isFinite(n) ? Math.max(0, Math.min(100, n)) : 0 })
        },
      })
      if (live()) update(id, { status: 'done', progress: 100 })
    } catch (err) {
      if (live()) update(id, { status: 'failed', error: err instanceof Error ? err.message : '上传失败' })
    } finally {
      if (live()) controllers.current.delete(id)
    }
  }
  function add(list: FileList | null) {
    if (!list || !list.length || disabled) return
    const rules = accept
      ? accept
          .split(',')
          .map((raw) => raw.trim().toLowerCase())
          .filter(Boolean)
      : []
    const next = Array.from(list)
      .slice(0, multiple ? list.length : 1)
      .map((file): UploadEntry => {
        const mime = file.type.toLowerCase()
        const valid =
          !rules.length ||
          rules.some(
            (a) =>
              a === '*/*' ||
              (a.startsWith('.')
                ? file.name.toLowerCase().endsWith(a)
                : a.endsWith('/*')
                  ? mime.startsWith(a.slice(0, -1))
                  : mime === a),
          )
        const error = !valid
          ? '不支持的类型'
          : maxBytes !== undefined && file.size > maxBytes
            ? '文件过大'
            : validate?.(file)
        return { id: ++counter.current, file, status: error ? 'invalid' : 'ready', error, progress: 0 }
      })
    if (!multiple) {
      for (const ctrl of controllers.current.values()) ctrl.abort()
      controllers.current.clear()
      publish(next)
    } else {
      publish([...files.current, ...next])
    }
    next.filter((x) => x.status === 'ready').forEach(start)
  }
  return (
    <div {...p} className={clsx('q-stack', className)}>
      <input
        ref={input}
        type="file"
        hidden
        multiple={multiple}
        accept={accept}
        disabled={disabled}
        onChange={(e) => {
          add(e.target.files)
          e.target.value = ''
        }}
      />
      <Button
        className="q-drop"
        data-dragging={dragging || undefined}
        disabled={disabled}
        onDragEnter={(e) => {
          e.preventDefault()
          if (!disabled) setDragging(true)
        }}
        onDragOver={(e) => {
          e.preventDefault()
          if (!disabled) setDragging(true)
        }}
        onDragLeave={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setDragging(false)
        }}
        onDrop={(e) => {
          e.preventDefault()
          setDragging(false)
          add(e.dataTransfer.files)
        }}
        onClick={() => input.current?.click()}
      >
        {children ?? '选择文件或拖放到这里'}
      </Button>
      {queue.map((x) => {
        const errored = x.status === 'failed' || x.status === 'invalid'
        return (
          <div key={x.id} className="q-queue">
            <span className="q-truncate" title={x.file.name}>
              {renderFile?.(x) ?? x.file.name}
            </span>
            <span role="status" className={errored ? 'q-queue-error' : undefined}>
              {x.error || labels[x.status]}
            </span>
            {x.status === 'uploading' ? (
              <>
                <Button
                  size="sm"
                  aria-label={`取消 ${x.file.name}`}
                  disabled={disabled}
                  onClick={() => {
                    controllers.current.get(x.id)?.abort()
                    controllers.current.delete(x.id)
                    update(x.id, { status: 'cancelled' })
                  }}
                >
                  取消
                </Button>
                <Progress aria-label={`${x.file.name} 上传进度`} value={x.progress} />
              </>
            ) : (
              <>
                {(x.status === 'failed' || x.status === 'cancelled') && (
                  <Button
                    size="sm"
                    aria-label={`重试 ${x.file.name}`}
                    disabled={disabled}
                    onClick={() => start(x)}
                  >
                    重试
                  </Button>
                )}
                <Button
                  size="sm"
                  variant="ghost"
                  aria-label={`移除 ${x.file.name}`}
                  disabled={disabled}
                  onClick={() => publish(files.current.filter((f) => f.id !== x.id))}
                >
                  移除
                </Button>
              </>
            )}
          </div>
        )
      })}
    </div>
  )
}
