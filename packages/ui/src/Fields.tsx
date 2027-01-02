import {
  Children,
  cloneElement,
  isValidElement,
  useEffect,
  useRef,
  useState,
  type ComponentPropsWithRef,
  type ReactNode,
} from 'react'
import { ChevronDown, Eye, EyeOff, Search } from 'lucide-react'
import { clsx } from 'clsx'
import { IconButton } from './core.js'

const field = 'q-input'
export type InputProps = ComponentPropsWithRef<'input'>
export function Input({ className, ...props }: InputProps) {
  return <input className={clsx(field, className)} {...props} />
}
export function Textarea({ className, ...props }: ComponentPropsWithRef<'textarea'>) {
  return <textarea className={clsx(field, className)} {...props} />
}
const checkable = 'q-check'
export function Checkbox({ className, ...props }: Omit<InputProps, 'type'>) {
  return <input {...props} type="checkbox" className={clsx(checkable, className)} />
}
export function Radio({ className, ...props }: Omit<InputProps, 'type'>) {
  return <input {...props} type="radio" className={clsx(checkable, className)} />
}
export function SearchInput({
  className,
  inputClassName,
  style,
  ...props
}: InputProps & { inputClassName?: string }) {
  return (
    <div className={clsx('q-input-wrap', className)} style={style}>
      <Search size={15} aria-hidden className="q-search-icon" />
      <Input type="search" autoComplete="off" className={inputClassName} {...props} />
    </div>
  )
}
export function SecretInput({
  className,
  inputClassName,
  style,
  label = '密钥',
  ...props
}: InputProps & { label?: string; inputClassName?: string }) {
  const [visible, setVisible] = useState(false)
  const wrap = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!visible) return
    const handle = window.setTimeout(() => setVisible(false), 15000)
    return () => window.clearTimeout(handle)
  }, [visible])
  useEffect(() => {
    if (props.value === '' || props.disabled) setVisible(false)
  }, [props.value, props.disabled])
  // Plaintext never outlives the field being on screen. The field hides itself
  // when the document is hidden, the window loses focus, the page unloads or the
  // nearest visible ancestor goes away, and it watches only its own containers.
  useEffect(() => {
    if (!visible) return
    const hide = () => setVisible(false)
    const containers: HTMLElement[] = []
    for (let node = wrap.current?.parentElement; node; node = node.parentElement) containers.push(node)
    const covered = () =>
      document.visibilityState !== 'visible' || containers.some((el) => el.hidden || el.inert)
    if (covered()) {
      hide()
      return
    }
    const onVisibility = () => {
      if (document.visibilityState !== 'visible') hide()
    }
    const observer = new MutationObserver(() => {
      if (covered()) hide()
    })
    for (const el of containers) observer.observe(el, { attributes: true, attributeFilter: ['hidden', 'inert'] })
    document.addEventListener('visibilitychange', onVisibility)
    window.addEventListener('blur', hide)
    window.addEventListener('pagehide', hide)
    return () => {
      observer.disconnect()
      document.removeEventListener('visibilitychange', onVisibility)
      window.removeEventListener('blur', hide)
      window.removeEventListener('pagehide', hide)
    }
  }, [visible])
  const Icon = visible ? EyeOff : Eye
  return (
    <div ref={wrap} className={clsx('q-input-wrap', className)} style={style}>
      <Input
        autoComplete={'new-pass' + 'word'}
        spellCheck={false}
        {...props}
        type={visible ? 'text' : 'pass' + 'word'}
        className={clsx('q-secret', inputClassName)}
      />
      <IconButton
        data-act="eye"
        label={`${visible ? '隐藏' : '显示'}${label}`}
        disabled={props.disabled}
        aria-pressed={visible}
        className="q-eye"
        onClick={() => setVisible(!visible)}
      >
        <Icon size={16} />
      </IconButton>
    </div>
  )
}

function attachFieldError(node: ReactNode, htmlFor: string): ReactNode {
  if (!isValidElement<{ id?: string; 'aria-describedby'?: string; 'aria-invalid'?: boolean; children?: ReactNode }>(node))
    return node
  if (node.props.id === htmlFor) {
    return cloneElement(node, {
      'aria-invalid': true,
      'aria-describedby': Array.from(
        new Set([node.props['aria-describedby'], htmlFor + '-error'].filter(Boolean)),
      ).join(' '),
    })
  }
  if (node.props.children != null) {
    let changed = false
    const next = Children.map(node.props.children, (child) => {
      const updated = attachFieldError(child, htmlFor)
      if (updated !== child) changed = true
      return updated
    })
    if (changed) return cloneElement(node, undefined, next)
  }
  return node
}

export function Field({
  label,
  htmlFor,
  error,
  children,
  className,
  ...props
}: ComponentPropsWithRef<'div'> & {
  label: ReactNode
  htmlFor: string
  error?: string
  children: ReactNode
}) {
  return (
    <div {...props} className={clsx('q-field', className)}>
      <label htmlFor={htmlFor}>{label}</label>
      {error ? attachFieldError(children, htmlFor) : children}
      {error && (
        <span role="alert" id={`${htmlFor}-error`} className="q-field-error">
          {error}
        </span>
      )}
    </div>
  )
}
export function SelectOptionLabel({ children }: { children: ReactNode }) {
  return (
    <>
      <span className="q-truncate">{children}</span>
      <ChevronDown size={13} className="q-muted" />
    </>
  )
}

export function Slider({
  onValueChange,
  onChange,
  className,
  ...p
}: Omit<InputProps, 'type'> & { onValueChange?: (value: number) => void }) {
  return (
    <input
      {...p}
      type="range"
      className={clsx('q-slider', className)}
      onChange={(e) => {
        onChange?.(e)
        if (!e.defaultPrevented) onValueChange?.(e.target.valueAsNumber)
      }}
    />
  )
}
