import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ComponentPropsWithRef,
  type CSSProperties,
  type ReactNode,
} from 'react'
import { createPortal } from 'react-dom'
import { X } from 'lucide-react'
import { clsx } from 'clsx'
import { Button, useControllable } from './core.js'
import { OverlayScrollbar } from './OverlayScrollbar.js'
type Div = ComponentPropsWithRef<'div'>
type LayoutProps = Div & {
  gap?: CSSProperties['gap']
  align?: CSSProperties['alignItems']
  justify?: CSSProperties['justifyContent']
  wrap?: CSSProperties['flexWrap']
  direction?: CSSProperties['flexDirection']
}
export function Flex({ className, gap, align, justify, wrap, direction, style, ...p }: LayoutProps) {
  return (
    <div
      className={clsx('q-flex', className)}
      style={{ gap, alignItems: align, justifyContent: justify, flexWrap: wrap, flexDirection: direction, ...style }}
      {...p}
    />
  )
}
export function Stack({ className, gap, align, justify, wrap, style, ...p }: LayoutProps) {
  return (
    <div
      className={clsx('q-stack', className)}
      style={{ gap, alignItems: align, justifyContent: justify, flexWrap: wrap, ...style }}
      {...p}
    />
  )
}
export function Grid({
  columns = 2,
  gap,
  align,
  justify,
  style,
  className,
  ...p
}: LayoutProps & { columns?: number | string }) {
  return (
    <div
      className={clsx('q-grid', className)}
      style={{
        gridTemplateColumns:
          typeof columns === 'string' ? columns : 'repeat(' + columns + ', minmax(0,1fr))',
        gap,
        alignItems: align,
        justifyContent: justify,
        ...style,
      }}
      {...p}
    />
  )
}
export function ScrollArea({
  children,
  className,
  viewportProps,
  ...p
}: Div & { viewportProps?: Omit<Div, 'ref'> }) {
  const ref = useRef<HTMLDivElement>(null)
  const [scrollable, setScrollable] = useState(false)
  useLayoutEffect(() => {
    const el = ref.current
    if (!el) return
    const check = () =>
      setScrollable(el.scrollHeight > el.clientHeight + 1 || el.scrollWidth > el.clientWidth + 1)
    const observer = new ResizeObserver(check)
    observer.observe(el)
    if (el.firstElementChild) observer.observe(el.firstElementChild)
    check()
    return () => observer.disconnect()
  }, [])
  return (
    <div className={clsx('q-scroll', className)} {...p}>
      <div
        tabIndex={viewportProps?.tabIndex ?? (scrollable ? 0 : undefined)}
        {...viewportProps}
        className={clsx('q-viewport', viewportProps?.className)}
        ref={ref}
      >
        <div>{children}</div>
      </div>
      <OverlayScrollbar viewport={ref} orientation="vertical" />
      <OverlayScrollbar viewport={ref} orientation="horizontal" />
    </div>
  )
}
export type SplitterProps = Omit<Div, 'defaultValue'> & {
  value?: number
  defaultValue?: number
  min?: number
  max?: number
  onValueChange?: (v: number) => void
  children: [ReactNode, ReactNode]
  label?: string
}
export function Splitter({
  value,
  defaultValue = 40,
  min = 15,
  max = 85,
  onValueChange,
  children,
  className,
  label = '调整宽度',
  ...p
}: SplitterProps) {
  const [width, set] = useControllable(value, defaultValue, onValueChange)
  const clamp = (n: number) => Math.max(min, Math.min(max, n))
  const current = clamp(width)
  return (
    <div {...p} className={clsx('q-split', className)}>
      <div style={{ width: current + '%', flexShrink: 0 }}>{children[0]}</div>
      <div
        role="separator"
        aria-orientation="vertical"
        aria-label={label}
        aria-valuemin={min}
        aria-valuemax={max}
        aria-valuenow={current}
        tabIndex={0}
        onPointerDown={(e) => {
          if (e.button !== 0) return
          e.preventDefault()
          e.currentTarget.setPointerCapture(e.pointerId)
        }}
        onPointerMove={(e) => {
          if (e.currentTarget.hasPointerCapture(e.pointerId)) {
            const box = e.currentTarget.parentElement!.getBoundingClientRect()
            if (box.width > 0) set(clamp(Math.round(((e.clientX - box.left) * 100) / box.width)))
          }
        }}
        onKeyDown={(e) => {
          if (['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(e.key)) {
            e.preventDefault()
            set(
              clamp(
                e.key === 'Home' ? min : e.key === 'End' ? max : current + (e.key === 'ArrowLeft' ? -2 : 2),
              ),
            )
          }
        }}
      />
      <div style={{ flex: 1 }}>{children[1]}</div>
    </div>
  )
}
type Span = ComponentPropsWithRef<'span'>
export function Icon({
  label,
  size = 16,
  style,
  className,
  ...p
}: Span & { label?: string; size?: number }) {
  return (
    <span
      role={label ? 'img' : undefined}
      aria-label={label}
      aria-hidden={label ? undefined : true}
      {...p}
      className={clsx('q-icon', className)}
      style={{ width: size, height: size, ...style }}
    />
  )
}
type TypographyTag = 'h1' | 'h2' | 'h3' | 'h4' | 'h5' | 'h6' | 'p' | 'span' | 'div' | 'code'
export function Typography({
  variant = 'body',
  as,
  className,
  ...p
}: Span & { variant?: 'title' | 'heading' | 'body' | 'caption' | 'code'; as?: TypographyTag }) {
  const Tag = (
    as ??
    (variant === 'title' ? 'h2' : variant === 'heading' ? 'h3' : variant === 'code' ? 'code' : 'span')
  ) as 'span'
  return <Tag {...p} data-type={variant} className={clsx('q-type', className)} />
}
export function Divider({ vertical, className, ...p }: Div & { vertical?: boolean }) {
  return (
    <div
      role="separator"
      aria-orientation={vertical ? 'vertical' : 'horizontal'}
      {...p}
      className={clsx('q-divider', className)}
    />
  )
}
export function Sidebar({
  collapsed,
  className,
  ...p
}: ComponentPropsWithRef<'aside'> & { collapsed?: boolean }) {
  return <aside hidden={collapsed} {...p} className={clsx('q-sidebar', className)} />
}
export function Breadcrumb({
  items,
  children,
  className,
  ...p
}: ComponentPropsWithRef<'nav'> & { items?: readonly ReactNode[] }) {
  return (
    <nav aria-label="路径" {...p} className={clsx('q-flex q-breadcrumb', className)}>
      {items?.map((x, i) => (
        <span key={i} aria-current={i === items.length - 1 ? 'page' : undefined}>
          {x}
        </span>
      )) ?? children}
    </nav>
  )
}
export function Pagination({
  page,
  defaultPage = 1,
  total,
  onPageChange,
  className,
  ...p
}: ComponentPropsWithRef<'nav'> & {
  page?: number
  defaultPage?: number
  total: number
  onPageChange?: (n: number) => void
}) {
  const [current, update] = useControllable(page, defaultPage, onPageChange)
  const pages = Math.max(0, total)
  const n = Math.max(1, Math.min(pages, current))
  return (
    <nav aria-label="分页" {...p} className={clsx('q-flex', className)}>
      <Button size="sm" disabled={n <= 1} onClick={() => update(n - 1)}>
        上一页
      </Button>
      <span aria-live="polite">
        {pages ? n : 0} / {pages}
      </span>
      <Button size="sm" disabled={n >= pages} onClick={() => update(n + 1)}>
        下一页
      </Button>
    </nav>
  )
}
type Tone = { tone?: 'neutral' | 'success' | 'danger' | 'accent' }
export function Badge({ className, tone, ...p }: Span & Tone) {
  return <span {...p} data-tone={tone} className={clsx('q-badge', className)} />
}
export function Alert({ className, tone, ...p }: Div & Tone) {
  return <div role="alert" {...p} data-tone={tone} className={clsx('q-alert', className)} />
}
export function Toast({
  duration = 3200,
  open,
  defaultOpen = true,
  onOpenChange,
  className,
  children,
  onMouseEnter,
  onMouseLeave,
  onFocus,
  onBlur,
  onKeyDown,
  ...p
}: Div &
  Tone & {
    duration?: number
    open?: boolean
    defaultOpen?: boolean
    onOpenChange?: (open: boolean) => void
  }) {
  const [shown, change] = useControllable(open, defaultOpen, onOpenChange)
  const [paused, setPaused] = useState(false)
  const [host, setHost] = useState<HTMLElement | null>(null)
  const anchor = useRef<HTMLSpanElement>(null)
  const latest = useRef(change)
  useEffect(() => {
    latest.current = change
  })
  useLayoutEffect(() => {
    if (!shown) return
    setHost(anchor.current?.closest<HTMLElement>('dialog,[data-q-theme]') ?? document.body)
  }, [shown])
  useEffect(() => {
    if (shown && duration > 0 && !paused) {
      const timer = setTimeout(() => latest.current(false), duration)
      return () => clearTimeout(timer)
    }
  }, [duration, shown, paused])
  return (
    <>
      <span ref={anchor} hidden />
      {shown &&
        host &&
        createPortal(
          <Alert
            role="status"
            {...p}
            className={clsx('q-toast', className)}
            onMouseEnter={(e) => {
              setPaused(true)
              onMouseEnter?.(e)
            }}
            onMouseLeave={(e) => {
              setPaused(false)
              onMouseLeave?.(e)
            }}
            onFocus={(e) => {
              setPaused(true)
              onFocus?.(e)
            }}
            onBlur={(e) => {
              if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setPaused(false)
              onBlur?.(e)
            }}
            onKeyDown={(e) => {
              if (e.key === 'Escape') {
                e.stopPropagation()
                change(false)
              }
              onKeyDown?.(e)
            }}
          >
            {children}
            <Button size="sm" variant="ghost" aria-label="关闭通知" onClick={() => change(false)}>
              <X size={14} aria-hidden />
            </Button>
          </Alert>,
          host,
        )}
    </>
  )
}
export function Progress({ className, ...p }: ComponentPropsWithRef<'progress'>) {
  return <progress max={100} {...p} className={clsx('q-progress', className)} />
}
export function Spinner({
  className,
  'aria-label': ariaLabel = '加载中',
  children,
  ...p
}: Span) {
  return (
    <span role="status" {...p} className={clsx('q-spinner-wrap', className)}>
      <span className="q-spinner" aria-hidden />
      {children ? <span>{children}</span> : <span className="q-spinner-label">{ariaLabel}</span>}
    </span>
  )
}
export function Skeleton({ className, ...p }: Div) {
  return <div aria-hidden {...p} className={clsx('q-skeleton', className)} />
}
export function Avatar({
  src,
  alt = '',
  children,
  className,
  ...p
}: Span & { src?: string; alt?: string }) {
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    setFailed(false)
  }, [src])
  const showImage = !!src && !failed
  return (
    <span
      role={!showImage && alt ? 'img' : undefined}
      aria-label={!showImage && alt ? alt : undefined}
      {...p}
      className={clsx('q-avatar', className)}
    >
      {showImage ? (
        <img src={src} alt={alt} onError={() => setFailed(true)} />
      ) : (
        (children ?? alt.slice(0, 1))
      )}
    </span>
  )
}
export function Card({ className, ...p }: Div) {
  return <div {...p} className={clsx('q-card', className)} />
}
export function Empty({ children = '暂无内容', className, ...p }: Div) {
  return (
    <div role="status" {...p} className={clsx('q-empty', className)}>
      {children}
    </div>
  )
}
export function Table({ className, ...p }: ComponentPropsWithRef<'table'>) {
  return <table {...p} className={clsx('q-table', className)} />
}
