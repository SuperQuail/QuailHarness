import { useId, useRef, type ComponentPropsWithRef, type CSSProperties } from 'react'
import { clsx } from 'clsx'
import { useControllable } from './core.js'

export type ResizablePanelProps = ComponentPropsWithRef<'aside'> & {
  side: 'left' | 'right'
  resizeLabel: string
  width?: number
  defaultWidth: number
  minWidth: number
  maxWidth: number
  onWidthChange?: (width: number) => void
  onWidthCommit?: (width: number) => void
}

export function ResizablePanel({
  side, resizeLabel, width, defaultWidth, minWidth, maxWidth, onWidthChange, onWidthCommit,
  id, className, style, children, ...props
}: ResizablePanelProps) {
  const generatedId = useId()
  const [value, setWidth] = useControllable(width, defaultWidth, onWidthChange)
  const drag = useRef<{ id: number; x: number; start: number; last: number } | null>(null)
  const direction = side === 'left' ? 1 : -1
  const clamp = (n: number) => Math.max(minWidth, Math.min(maxWidth, Math.round(n)))
  const current = clamp(value)
  function commit(next: number) {
    const size = clamp(next)
    if (size === value) return
    setWidth(size)
    onWidthCommit?.(size)
  }

  return (
    <aside {...props} id={id ?? generatedId} className={clsx('q-resizable-panel', className)}
      style={{ ...style, '--q-panel-width': current + 'px' } as CSSProperties}>
      {children}
      <div
        className="q-panel-resizer"
        data-side={side}
        role="separator"
        aria-label={resizeLabel}
        aria-controls={id ?? generatedId}
        aria-orientation="vertical"
        aria-valuemin={minWidth}
        aria-valuemax={maxWidth}
        aria-valuenow={current}
        aria-valuetext={current + ' px'}
        tabIndex={0}
        onPointerDown={event => {
          if (event.button !== 0 || !event.isPrimary || drag.current) return
          event.preventDefault()
          event.currentTarget.setPointerCapture(event.pointerId)
          drag.current = { id: event.pointerId, x: event.clientX, start: current, last: current }
        }}
        onPointerMove={event => {
          const active = drag.current
          if (active?.id !== event.pointerId) return
          const size = clamp(active.start + direction * (event.clientX - active.x))
          if (size === active.last) return
          active.last = size
          setWidth(size)
        }}
        onPointerCancel={event => {
          const active = drag.current
          if (active?.id !== event.pointerId) return
          drag.current = null
          setWidth(active.start)
        }}
        onLostPointerCapture={event => {
          const active = drag.current
          if (active?.id !== event.pointerId) return
          drag.current = null
          if (active.last !== active.start) onWidthCommit?.(active.last)
        }}
        onDoubleClick={() => commit(defaultWidth)}
        onKeyDown={event => {
          if (event.altKey || event.ctrlKey || event.metaKey || drag.current) return
          switch (event.key) {
            case 'ArrowLeft': commit(current - direction * 10); break
            case 'ArrowRight': commit(current + direction * 10); break
            case 'Home': commit(minWidth); break
            case 'End': commit(maxWidth); break
            case 'Enter': commit(defaultWidth); break
            default: return
          }
          event.preventDefault()
        }}
      />
    </aside>
  )
}
