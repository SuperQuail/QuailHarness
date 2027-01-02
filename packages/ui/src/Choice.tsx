import { useId, type ReactNode, type ComponentPropsWithRef } from 'react'
import { clsx } from 'clsx'
import { Button, useControllable } from './core.js'
import { Radio } from './Fields.js'
export type Option<T extends string> = {
  value: T
  label: ReactNode
  description?: ReactNode
  disabled?: boolean
}
export type ChoiceProps<T extends string> = Omit<ComponentPropsWithRef<'div'>, 'defaultValue'> & {
  label: string
  value?: T
  defaultValue?: T
  onValueChange?: (v: T) => void
  options: readonly Option<T>[]
  tabClassName?: string
  name?: string
}
function nextIndex<T extends string>(options: readonly Option<T>[], current: number, key: string) {
  const indices = options.flatMap((o, j) => (o.disabled ? [] : [j]))
  if (!indices.length) return undefined
  if (key === 'Home') return indices[0]
  if (key === 'End') return indices.at(-1)
  const pos = indices.indexOf(current)
  return indices[(pos + (key === 'ArrowRight' ? 1 : -1) + indices.length) % indices.length]
}
export function Tabs<T extends string>({
  label,
  value,
  defaultValue,
  onValueChange,
  options,
  className,
  tabClassName,
  ...p
}: ChoiceProps<T>) {
  const firstEnabled = options.find((x) => !x.disabled)?.value
  const [selected, change] = useControllable(
    value,
    defaultValue ?? firstEnabled!,
    onValueChange,
  )
  const activeFocusable = options.some((x) => !x.disabled && x.value === selected)
    ? selected
    : firstEnabled
  return (
    <div {...p} role="tablist" aria-label={label} className={clsx('q-tabs', className)}>
      {options.map((o, i) => (
        <Button
          key={o.value}
          variant="ghost"
          role="tab"
          disabled={o.disabled}
          aria-selected={o.value === selected}
          tabIndex={o.value === activeFocusable ? 0 : -1}
          data-value={o.value}
          onClick={() => change(o.value)}
          onKeyDown={(e) => {
            if (!['ArrowRight', 'ArrowLeft', 'Home', 'End'].includes(e.key)) return
            e.preventDefault()
            const next = nextIndex(options, i, e.key)
            if (next === undefined) return
            change(options[next].value)
            ;(e.currentTarget.parentElement?.children[next] as HTMLElement)?.focus()
          }}
          className={clsx('q-tab', tabClassName)}
        >
          {o.label}
        </Button>
      ))}
    </div>
  )
}
export function Segmented<T extends string>({
  label,
  value,
  defaultValue,
  onValueChange,
  options,
  className,
  tabClassName,
  ...p
}: ChoiceProps<T>) {
  const firstEnabled = options.find((x) => !x.disabled)?.value ?? options[0]?.value
  const [current, set] = useControllable(value, defaultValue ?? firstEnabled, onValueChange)
  return (
    <div {...p} role="group" aria-label={label} className={clsx('q-segments', className)}>
      {options.map((o, i) => (
        <Button
          key={o.value}
          aria-pressed={current === o.value}
          disabled={o.disabled}
          data-v={o.value}
          className={tabClassName}
          onClick={() => set(o.value)}
          onKeyDown={(e) => {
            if (!['ArrowRight', 'ArrowLeft', 'Home', 'End'].includes(e.key)) return
            e.preventDefault()
            const next = nextIndex(options, i, e.key)
            if (next === undefined) return
            set(options[next].value)
            ;(e.currentTarget.parentElement?.children[next] as HTMLElement)?.focus()
          }}
        >
          {o.label}
        </Button>
      ))}
    </div>
  )
}
export function RadioGroup<T extends string>({
  label,
  value,
  defaultValue,
  onValueChange,
  options,
  className,
  tabClassName,
  name: propName,
  ...p
}: ChoiceProps<T>) {
  const firstEnabled = options.find((x) => !x.disabled)?.value ?? options[0]?.value
  const [current, set] = useControllable(value, defaultValue ?? firstEnabled, onValueChange)
  const autoName = useId()
  const name = propName ?? autoName
  return (
    <div {...p} role="radiogroup" aria-label={label} className={clsx('q-radios', className)}>
      {options.map((o) => (
        <label key={o.value} className={tabClassName}>
          <Radio
            name={name}
            disabled={o.disabled}
            checked={o.value === current}
            value={o.value}
            onChange={() => set(o.value)}
          />
          <span>
            {o.label}
            {o.description && <small>{o.description}</small>}
          </span>
        </label>
      ))}
    </div>
  )
}

export type TabsProps<T extends string = string> = ChoiceProps<T>
export type SegmentedProps<T extends string = string> = ChoiceProps<T>
export type RadioGroupProps<T extends string = string> = ChoiceProps<T>
