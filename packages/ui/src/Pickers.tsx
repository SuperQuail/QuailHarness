import { Fragment, useId, useState, type ComponentPropsWithRef } from 'react'
import { clsx } from 'clsx'
import { useControllable } from './core.js'
import { Input, Slider } from './Fields.js'

type Container = Omit<ComponentPropsWithRef<'div'>, 'defaultValue'>
type Dates = [string, string]
type Value<T> = { value?: T; defaultValue?: T; onValueChange?: (v: T) => void }
export type DatePickerProps = Container & {
  label?: string
  type?: 'date' | 'datetime-local' | 'time'
  min?: string
  max?: string
  disabled?: boolean
  disabledDate?: (date: string) => boolean
  name?: string
} & (({ range?: false } & Value<string>) | ({ range: true } & Value<Dates>))
export function DatePicker(props: DatePickerProps) {
  const {
    label = '日期',
    type = 'date',
    disabledDate,
    range,
    value,
    defaultValue,
    onValueChange,
    disabled,
    min,
    max,
    name,
    className,
    ...p
  } = props
  // Keep wall-time values intact. UTC conversion belongs to the caller.
  const [current, set] = useControllable<string | Dates>(
    value,
    defaultValue ?? (range ? ['', ''] : ''),
    onValueChange as Value<string | Dates>['onValueChange'],
  )
  const errorId = useId()
  const committed = typeof current === 'string' ? [current] : current
  const committedKey = committed.join('\0')
  const [prevKey, setPrevKey] = useState(committedKey)
  const [draft, setDraft] = useState<string[]>(committed)
  const [error, fail] = useState('')
  const [invalidIndices, setInvalidIndices] = useState<number[]>([])

  if (prevKey !== committedKey) {
    setPrevKey(committedKey)
    setDraft(committed)
    fail('')
    setInvalidIndices([])
  }

  const isDisallowed = (v: string) => !!v && ((!!min && v < min) || (!!max && v > max) || !!disabledDate?.(v))

  const update = (index: number, next: string) => {
    const vals = draft.slice()
    vals[index] = next
    setDraft(vals)
    const bad = vals.flatMap((v, idx) => (isDisallowed(v) ? [idx] : []))
    if (bad.length) {
      fail('这个日期或时间不可选')
      setInvalidIndices(bad)
      return
    }
    if (range && vals[0] && vals[1] && vals[0] > vals[1]) {
      fail('结束时间不能早于开始时间')
      setInvalidIndices([0, 1])
      return
    }
    fail('')
    setInvalidIndices([])
    set(range ? [vals[0], vals[1]] : next)
  }
  return (
    <div {...p} className={clsx('q-picker', className)}>
      {draft.map((d, i) => {
        const bad = !!error && invalidIndices.includes(i)
        return (
          <Fragment key={i}>
            {range && i === 1 && (
              <span className="q-picker-sep" aria-hidden>
                至
              </span>
            )}
            <Input
              type={type}
              aria-label={range ? (i ? '结束' : '开始') + label : label}
              aria-invalid={bad || undefined}
              aria-describedby={bad ? errorId : undefined}
              name={name ? (range ? `${name}[${i ? 'end' : 'start'}]` : name) : undefined}
              min={min}
              max={max}
              disabled={disabled}
              value={d}
              onChange={(e) => update(i, e.target.value)}
            />
          </Fragment>
        )
      })}
      {error && (
        <span id={errorId} role="alert" className="q-field-error">
          {error}
        </span>
      )}
    </div>
  )
}

export type ColorPickerProps = Container &
  Value<string> & { alpha?: boolean; disabled?: boolean; label?: string; name?: string }
const hex6 = /^#[0-9a-f]{6}$/i
const hex8 = /^#[0-9a-f]{8}$/i
export function ColorPicker({
  value,
  defaultValue = '#3659c7',
  onValueChange,
  alpha = false,
  disabled,
  label = '颜色',
  name,
  className,
  ...p
}: ColorPickerProps) {
  const [color, set] = useControllable(value, defaultValue, onValueChange)
  const errorId = useId()
  const rgb = hex6.test(color.slice(0, 7)) ? color.slice(0, 7) : '#000000'
  const normalized = alpha ? (hex8.test(color) || hex6.test(color) ? color : rgb) : rgb
  const opacity = alpha && hex8.test(color) ? parseInt(color.slice(-2), 16) : 255
  const [prevNormalized, setPrevNormalized] = useState(normalized)
  const [draft, edit] = useState(normalized)
  if (prevNormalized !== normalized) {
    setPrevNormalized(normalized)
    edit(normalized)
  }
  const valid = (s: string) => hex6.test(s) || (alpha && hex8.test(s))
  const isValid = valid(draft)
  return (
    <div {...p} className={clsx('q-picker', className)}>
      {name && <input type="hidden" name={name} value={normalized} disabled={disabled} />}
      <Input
        type="color"
        aria-label={label}
        value={rgb}
        disabled={disabled}
        onChange={(e) => set(e.target.value + (alpha ? opacity.toString(16).padStart(2, '0') : ''))}
      />
      <Input
        aria-label={label + '值'}
        disabled={disabled}
        value={draft}
        maxLength={alpha ? 9 : 7}
        aria-invalid={!isValid}
        aria-describedby={!isValid ? errorId : undefined}
        onChange={(e) => {
          edit(e.target.value)
          if (valid(e.target.value)) set(e.target.value)
        }}
        onBlur={() => edit(normalized)}
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            edit(normalized)
            e.stopPropagation()
          }
        }}
      />
      {alpha && (
        <Slider
          aria-label="不透明度"
          aria-valuetext={`${Math.round((opacity / 255) * 100)}%`}
          disabled={disabled}
          value={opacity}
          min={0}
          max={255}
          onValueChange={(n) => set(rgb + n.toString(16).padStart(2, '0'))}
        />
      )}
      {!isValid && (
        <span id={errorId} className="q-field-error" role="alert">
          请输入 #RRGGBB{alpha ? ' 或 #RRGGBBAA' : ''}
        </span>
      )}
    </div>
  )
}
