import { useState, type ComponentPropsWithRef, type CSSProperties, type ReactNode } from 'react'
import { clsx } from 'clsx'

export type Size = 'sm' | 'md' | 'lg'
export type ThemeMode = 'light' | 'dark' | 'system' | 'custom'
export type Density = 'compact' | 'standard' | 'comfortable'
export type Tokens = Partial<Record<`--q-${string}`, string | number>>
export type ThemeProps = ComponentPropsWithRef<'div'> & {
  mode?: ThemeMode
  density?: Density
  tokens?: Tokens
}
export function ThemeProvider({ mode, density, tokens, style, className, ...props }: ThemeProps) {
  return (
    <div
      {...props}
      data-q-theme={mode ?? 'inherit'}
      data-q-density={density}
      className={clsx('q-theme', className)}
      style={{ ...tokens, ...style } as CSSProperties}
    />
  )
}
export function useControllable<T>(value: T | undefined, initial: T, change?: (next: T) => void) {
  const [local, set] = useState(initial)
  const current = value === undefined ? local : value
  function update(next: T) {
    if (Object.is(next, current)) return
    if (value === undefined) set(() => next)
    change?.(next)
  }
  return [current, update] as const
}
export type ButtonProps = ComponentPropsWithRef<'button'> & {
  variant?: 'primary' | 'outline' | 'ghost' | 'nav' | 'danger'
  size?: Size | 'icon'
  loading?: boolean
  startIcon?: ReactNode
  endIcon?: ReactNode
}
export function Button({
  type = 'button',
  variant = 'outline',
  size = 'md',
  loading,
  disabled,
  className,
  startIcon,
  endIcon,
  children,
  ...p
}: ButtonProps) {
  return (
    <button
      type={type}
      data-variant={variant}
      data-size={size}
      aria-busy={loading || undefined}
      {...p}
      disabled={disabled || loading}
      className={clsx('q-button', className)}
    >
      {loading ? <span className="q-spinner" aria-hidden /> : startIcon}
      {children}
      {endIcon}
    </button>
  )
}
export type IconButtonProps = ButtonProps & { label: string }
export function IconButton({ label, ...p }: IconButtonProps) {
  return <Button variant="ghost" size="icon" title={label} aria-label={label} {...p} />
}
export type SwitchProps = Omit<
  ComponentPropsWithRef<'button'>,
  'role' | 'aria-checked' | 'defaultChecked'
> & { checked?: boolean; defaultChecked?: boolean; onCheckedChange?: (v: boolean) => void }
export function Switch({
  checked,
  defaultChecked = false,
  onCheckedChange,
  onClick,
  className,
  ...p
}: SwitchProps) {
  const [on, set] = useControllable(checked, defaultChecked, onCheckedChange)
  return (
    <button
      type="button"
      {...p}
      role="switch"
      aria-checked={on}
      className={clsx('q-switch', className)}
      onClick={(e) => {
        onClick?.(e)
        if (!e.defaultPrevented) set(!on)
      }}
    >
      <span />
    </button>
  )
}
