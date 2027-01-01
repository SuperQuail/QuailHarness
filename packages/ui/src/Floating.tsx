import {
  createContext,
  isValidElement,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type ComponentPropsWithRef,
  type ReactNode,
  type Ref,
} from 'react'
import { createPortal } from 'react-dom'
import { Check, ChevronDown, X } from 'lucide-react'
import { clsx } from 'clsx'
import { Button, IconButton, useControllable, type ButtonProps } from './core.js'

export type PopupState = { open?: boolean; defaultOpen?: boolean; onOpenChange?: (v: boolean) => void }
export type PopoverProps = Omit<ButtonProps, 'content'> &
  PopupState & {
    label: string
    content: ReactNode | ((close: () => void) => ReactNode)
    panelClassName?: string
    popupRole?: 'menu' | 'dialog' | 'listbox'
    triggerMode?: 'click' | 'contextmenu'
    footer?: ReactNode
    placement?: 'top' | 'bottom' | 'auto'
  }
function assign<T>(ref: Ref<T> | undefined, el: T | null) {
  if (typeof ref === 'function') return ref(el)
  if (ref) ref.current = el
}
function extractText(node: ReactNode): string {
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(extractText).join('')
  if (isValidElement<{ children?: ReactNode }>(node)) return extractText(node.props.children)
  return ''
}
function isTriggerLabel(target: Node, button: HTMLButtonElement) {
  if (!(target instanceof Element)) return false
  const label = target.closest('label')
  return !!label && label.control === button
}

type ChildChecker = (node: Node) => boolean
const ParentPopover = createContext<{ register: (check: ChildChecker) => () => void } | null>(null)

export function Popover({
  label,
  open: controlled,
  defaultOpen = false,
  onOpenChange,
  footer,
  content,
  panelClassName,
  children,
  className,
  title,
  popupRole = 'dialog',
  triggerMode = 'click',
  placement = 'auto',
  ref,
  id: propId,
  'aria-label': ariaLabel,
  'aria-labelledby': ariaLabelledBy,
  onClick,
  onContextMenu,
  onKeyDown,
  ...props
}: PopoverProps) {
  const panelId = useId()
  const contextual = triggerMode === 'contextmenu'
  const point = useRef<{ x: number; y: number } | null>(null)
  const [open, set] = useControllable(controlled, defaultOpen, onOpenChange)
  const trigger = useRef<HTMLButtonElement>(null),
    panel = useRef<HTMLDivElement>(null)
  const [host, setHost] = useState<HTMLElement | null>(null)
  const parent = useContext(ParentPopover)
  const childChecks = useRef(new Set<ChildChecker>())
  const restoreFocus = useRef(false)
  const wasOpen = useRef(false)
  const latest = useRef(set)
  useLayoutEffect(() => {
    latest.current = set
  })
  useLayoutEffect(() => {
    if (!open) return
    setHost(trigger.current?.closest<HTMLElement>('dialog,[data-q-theme]') ?? document.body)
  }, [open])
  useLayoutEffect(() => {
    if (wasOpen.current && !open && restoreFocus.current) {
      trigger.current?.focus({ preventScroll: true })
    }
    if (!open) restoreFocus.current = false
    wasOpen.current = open
  }, [open])

  const containsTarget = (node: Node): boolean => {
    if (panel.current?.contains(node)) return true
    for (const check of childChecks.current) {
      if (check(node)) return true
    }
    return false
  }
  const latestContains = useRef(containsTarget)
  useLayoutEffect(() => {
    latestContains.current = containsTarget
  })

  useEffect(() => {
    if (!open || !parent) return
    return parent.register((node) => latestContains.current(node))
  }, [open, parent])

  function close() {
    restoreFocus.current = true
    set(false)
  }

  useLayoutEffect(() => {
    const button = trigger.current,
      root = panel.current
    if (!open || !root || !button) return
    const place = () => {
      const triggerBox = button.getBoundingClientRect()
      const at = point.current
      const box = at ? new DOMRect(triggerBox.left + at.x, triggerBox.top + at.y, 0, 0) : triggerBox
      const vw = document.documentElement.clientWidth
      const vh = document.documentElement.clientHeight
      root.style.setProperty('--q-trigger-width', box.width + 'px')
      const spaceBelow = vh - box.bottom - 14
      const spaceAbove = box.top - 14
      const above =
        placement === 'top' ||
        (placement === 'auto' && spaceBelow < root.scrollHeight && spaceAbove > spaceBelow)
      const left = Math.max(8, Math.min(box.left, vw - root.offsetWidth - 8))
      root.style.left = left + 'px'
      root.style.transformOrigin =
        box.left + box.width / 2 - left + 'px ' + (above ? 'bottom' : 'top')
      root.style.top = above ? 'auto' : box.bottom + 5 + 'px'
      root.style.bottom = above ? vh - box.top + 5 + 'px' : 'auto'
      root.style.maxHeight = Math.max(0, above ? spaceAbove : spaceBelow) + 'px'
    }
    const outside = (e: Event) => {
      if (
        e.target instanceof Node &&
        !latestContains.current(e.target) &&
        !button.contains(e.target) &&
        !isTriggerLabel(e.target, button)
      ) {
        restoreFocus.current = false
        latest.current(false)
      }
    }
    place()
    const observer = new ResizeObserver(place)
    observer.observe(root)
    const target =
      root.querySelector<HTMLElement>('[data-autofocus]') ??
      root.querySelector<HTMLElement>('[aria-checked=true]:enabled') ??
      root.querySelector<HTMLElement>('button:enabled,input:enabled') ??
      root
    target.focus({ preventScroll: true })
    if (target !== root) target.scrollIntoView({ block: 'nearest' })
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    document.addEventListener('pointerdown', outside)
    document.addEventListener('focusin', outside)
    return () => {
      observer.disconnect()
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
      document.removeEventListener('pointerdown', outside)
      document.removeEventListener('focusin', outside)
    }
  }, [open, host, placement])

  const visibleText = extractText(children).trim()
  const hasVisibleText = visibleText.length > 0
  const hasCustomName = ariaLabel !== undefined || ariaLabelledBy !== undefined
  const sameAsLabel = hasVisibleText && visibleText === label.trim()
  const computedAriaLabel =
    ariaLabel ??
    (hasCustomName
      ? undefined
      : !hasVisibleText
        ? label
        : sameAsLabel || !label.trim()
          ? undefined
          : `${label}：${visibleText}`)

  const childCtx = useRef({
    register: (check: ChildChecker) => {
      childChecks.current.add(check)
      return () => {
        childChecks.current.delete(check)
      }
    },
  }).current

  return (
    <>
      <Button
        variant="ghost"
        size="sm"
        {...props}
        id={propId}
        ref={(el) => {
          trigger.current = el
          return assign(ref, el)
        }}
        title={title ?? (!hasVisibleText ? label : undefined)}
        aria-label={computedAriaLabel}
        aria-labelledby={ariaLabelledBy}
        // A context menu is secondary. WebView2 drops the UIA Invoke action
        // when a normal button advertises itself as an expandable trigger.
        aria-haspopup={contextual ? undefined : popupRole}
        aria-keyshortcuts={contextual ? 'Shift+F10' : props['aria-keyshortcuts']}
        aria-controls={open ? panelId : undefined}
        aria-expanded={contextual ? undefined : open}
        className={clsx('q-trigger', className)}
        onContextMenu={(e) => {
          onContextMenu?.(e)
          if (!contextual || e.defaultPrevented || e.currentTarget.disabled) return
          e.preventDefault()
          const box = e.currentTarget.getBoundingClientRect()
          point.current = { x: e.clientX - box.left, y: e.clientY - box.top }
          set(true)
        }}
        onClick={(e) => {
          onClick?.(e)
          if (!e.defaultPrevented) {
            if (open) restoreFocus.current = false
            if (open || !contextual) set(!open)
          }
        }}
        onKeyDown={(e) => {
          onKeyDown?.(e)
          const shortcut = contextual ? e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')
            : ['ArrowDown', 'ArrowUp'].includes(e.key)
          if (!e.defaultPrevented && !e.nativeEvent.isComposing && shortcut) {
            e.preventDefault()
            point.current = null
            set(true)
          }
        }}
      >
        {children}
      </Button>
      {open &&
        host &&
        createPortal(
          <ParentPopover.Provider value={childCtx}>
            <div
              ref={panel}
              role={popupRole}
              id={panelId}
              aria-label={label}
              tabIndex={-1}
              className={clsx('q-panel', panelClassName)}
              onKeyDown={(e) => {
                if (e.defaultPrevented || e.nativeEvent.isComposing) return
                if (e.key === 'Escape') {
                  e.preventDefault()
                  e.stopPropagation()
                  close()
                  return
                }
                if (e.key === 'Tab' && popupRole !== 'dialog') {
                  e.preventDefault()
                  close()
                  return
                }
                if (popupRole === 'dialog' || !['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(e.key))
                  return
                if (e.target instanceof HTMLInputElement && ['Home', 'End'].includes(e.key)) return
                e.preventDefault()
                const rows = Array.from(
                  e.currentTarget.querySelectorAll<HTMLButtonElement>('button:enabled:not([inert] *)'),
                ).filter((x) => x.getClientRects().length)
                const searchInput = e.currentTarget.querySelector<HTMLInputElement>(
                  'input[type="search"]:enabled',
                )
                if (!rows.length) {
                  searchInput?.focus()
                  return
                }
                const i = rows.indexOf(document.activeElement as HTMLButtonElement)
                if (e.key === 'ArrowUp' && i === 0 && searchInput) {
                  searchInput.focus()
                  return
                }
                rows[
                  e.key === 'Home'
                    ? 0
                    : e.key === 'End' || (i < 0 && e.key === 'ArrowUp')
                      ? rows.length - 1
                      : (i + (e.key === 'ArrowDown' ? 1 : -1) + rows.length) % rows.length
                ]?.focus()
              }}
            >
              {typeof content === 'function' ? content(close) : content}
              {footer}
            </div>
          </ParentPopover.Provider>,
          host,
        )}
    </>
  )
}
export type MenuEntry = {
  label: ReactNode
  value: string
  description?: ReactNode
  group?: string
  disabled?: boolean
  selected?: boolean
  onSelect: () => void
}
export type MenuProps = Omit<PopoverProps, 'content'> & { items: MenuEntry[] }
export function Menu({ items, ...props }: MenuProps) {
  const renderEntry = (item: MenuEntry, close: () => void) => (
    <Button
      key={item.value}
      variant="ghost"
      role={item.selected === undefined ? 'menuitem' : 'menuitemradio'}
      aria-checked={item.selected}
      disabled={item.disabled}
      data-value={item.value}
      className="q-item"
      onClick={() => {
        close()
        item.onSelect()
      }}
    >
      <span>
        {item.label}
        {item.description && <small>{item.description}</small>}
      </span>
      {item.selected && <Check size={16} className="q-item-check" />}
    </Button>
  )
  return (
    <Popover
      {...props}
      popupRole="menu"
      content={(close) => {
        const blocks: { group?: string; entries: MenuEntry[] }[] = []
        for (const item of items) {
          const prev = blocks.at(-1)
          if (item.group && prev && prev.group === item.group) prev.entries.push(item)
          else if (!item.group && prev && !prev.group) prev.entries.push(item)
          else blocks.push({ group: item.group, entries: [item] })
        }
        return blocks.map((block, idx) =>
          block.group ? (
            <div key={block.group + idx} role="group" aria-label={block.group}>
              <div className="q-group">{block.group}</div>
              {block.entries.map((item) => renderEntry(item, close))}
            </div>
          ) : (
            block.entries.map((item) => renderEntry(item, close))
          ),
        )
      }}
    />
  )
}
export function Dropdown({ children, label, variant = 'outline', size = 'md', ...props }: MenuProps) {
  return (
    <Menu {...props} label={label} variant={variant} size={size}>
      {children ?? label} <ChevronDown size={14} aria-hidden />
    </Menu>
  )
}
export type DialogProps = Omit<ComponentPropsWithRef<'dialog'>, 'title' | 'onClose'> &
  PopupState & { title: ReactNode; onClose?: () => void; closeLabel?: string; footer?: ReactNode }
export function Dialog({
  title,
  children,
  onClose,
  open: controlled,
  defaultOpen = true,
  onOpenChange,
  closeLabel = '关闭',
  footer,
  className,
  ref,
  onClick,
  onPointerDown,
  onCancel,
  ...props
}: DialogProps) {
  const [open, set] = useControllable(controlled, defaultOpen, onOpenChange)
  const el = useRef<HTMLDialogElement>(null),
    heading = useId(),
    returnFocus = useRef<HTMLElement | null>(null),
    backdropDown = useRef(false)
  const close = () => {
    set(false)
    onClose?.()
  }
  useLayoutEffect(() => {
    const root = el.current
    if (!root || !open) return
    returnFocus.current =
      document.activeElement instanceof HTMLElement && !root.contains(document.activeElement)
        ? document.activeElement
        : null
    if (!root.open) root.showModal()
    root.querySelector<HTMLElement>('[data-autofocus]')?.focus()
    return () => {
      const shouldRestore =
        !document.activeElement ||
        document.activeElement === document.body ||
        root.contains(document.activeElement)
      if (root.open) root.close()
      const prev = returnFocus.current
      returnFocus.current = null
      if (shouldRestore && prev && prev.isConnected) prev.focus({ preventScroll: true })
    }
  }, [open])
  return open ? (
    <dialog
      {...props}
      ref={(e) => {
        el.current = e
        return assign(ref, e)
      }}
      aria-labelledby={heading}
      onCancel={(e) => {
        onCancel?.(e)
        if (!e.defaultPrevented) {
          e.preventDefault()
          close()
        }
      }}
      onPointerDown={(e) => {
        backdropDown.current = e.target === e.currentTarget
        onPointerDown?.(e)
      }}
      onClick={(e) => {
        onClick?.(e)
        const fromBackdrop = backdropDown.current
        backdropDown.current = false
        if (!e.defaultPrevented && fromBackdrop && e.target === e.currentTarget) close()
      }}
      className={clsx('q-dialog', className)}
    >
      <header>
        <h2 id={heading}>{title}</h2>
        <IconButton label={closeLabel} onClick={close}>
          <X size={17} />
        </IconButton>
      </header>
      <div className="q-body">{children}</div>
      {footer && <footer>{footer}</footer>}
    </dialog>
  ) : null
}
export function Drawer({ side = 'right', className, ...p }: DialogProps & { side?: 'right' | 'left' }) {
  return <Dialog {...p} className={clsx('q-drawer', className)} data-side={side} />
}

const focusableSelector =
  'button:not(:disabled),a[href],input:not(:disabled),select:not(:disabled),textarea:not(:disabled),[tabindex]:not([tabindex="-1"])'

export function Tooltip({
  label,
  children,
  className,
  tabIndex,
  'aria-describedby': ariaDescribedBy,
  onMouseEnter,
  onMouseLeave,
  onFocus,
  onBlur,
  onKeyDown,
  ref,
  ...p
}: Omit<ComponentPropsWithRef<'span'>, 'title'> & { label: ReactNode }) {
  const id = useId()
  const [show, set] = useState(false)
  const [hasInteractiveChild, setHasInteractiveChild] = useState(false)
  const [host, setHost] = useState<HTMLElement | null>(null)
  const anchor = useRef<HTMLSpanElement>(null)
  const bubble = useRef<HTMLSpanElement>(null)

  useLayoutEffect(() => {
    const el = anchor.current
    if (!el) return
    setHasInteractiveChild(!!el.querySelector(focusableSelector))
  }, [children])

  useLayoutEffect(() => {
    if (!show) return
    setHost(anchor.current?.closest<HTMLElement>('dialog,[data-q-theme]') ?? document.body)
  }, [show])

  useLayoutEffect(() => {
    const el = anchor.current,
      tip = bubble.current
    if (!show || !el || !tip) return
    const place = () => {
      const box = el.getBoundingClientRect()
      const vw = document.documentElement.clientWidth
      const vh = document.documentElement.clientHeight
      const w = tip.offsetWidth
      const h = tip.offsetHeight
      const below = box.top < h + 10 && vh - box.bottom > box.top
      const left = Math.max(8, Math.min(box.left + box.width / 2 - w / 2, vw - w - 8))
      const top = below ? Math.min(vh - h - 8, box.bottom + 6) : Math.max(8, box.top - h - 6)
      tip.style.left = left + 'px'
      tip.style.top = top + 'px'
    }
    place()
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    return () => {
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
    }
  }, [show, host])

  const describedBy = show ? [ariaDescribedBy, id].filter(Boolean).join(' ') : ariaDescribedBy

  return (
    <>
      <span
        {...p}
        ref={(el) => {
          anchor.current = el
          return assign(ref, el)
        }}
        className={clsx('q-tooltip', className)}
        tabIndex={tabIndex ?? (hasInteractiveChild ? undefined : 0)}
        aria-describedby={describedBy}
        onMouseEnter={(e) => {
          set(true)
          onMouseEnter?.(e)
        }}
        onMouseLeave={(e) => {
          set(false)
          onMouseLeave?.(e)
        }}
        onFocus={(e) => {
          set(true)
          onFocus?.(e)
        }}
        onBlur={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node | null)) set(false)
          onBlur?.(e)
        }}
        onKeyDown={(e) => {
          if (e.key === 'Escape' && show) {
            set(false)
            e.stopPropagation()
          }
          onKeyDown?.(e)
        }}
      >
        {children}
      </span>
      {show &&
        host &&
        createPortal(
          <span ref={bubble} role="tooltip" id={id} className="q-tooltip-bubble">
            {label}
          </span>,
          host,
        )}
    </>
  )
}
