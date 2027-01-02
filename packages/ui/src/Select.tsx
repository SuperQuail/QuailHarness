import {
  Children,
  createContext,
  isValidElement,
  useContext,
  useState,
  type ComponentPropsWithRef,
  type ReactNode,
} from 'react'
import { Check, ChevronDown } from 'lucide-react'
import { clsx } from 'clsx'
import { Button, useControllable, type Size } from './core.js'
import { Popover, type PopoverProps } from './Floating.js'

type Selection = { value?: string; defaultValue?: string; onValueChange?: (v: string) => void }
export type SelectRootProps = Omit<PopoverProps, 'content' | 'value' | 'defaultValue' | 'label'> &
  Selection & {
    label?: string
    placeholder?: ReactNode
    name?: string
    emptyText?: ReactNode
  }
type SelectState = {
  value: string
  choose: (value: string) => void
  query: string
  search: (s: string) => void
  emptyText: ReactNode
}
const Context = createContext<SelectState | null>(null)
function useSelect() {
  const state = useContext(Context)
  if (!state) throw Error('Select requires Select.Root')
  return state
}
function Trigger({ children }: { children?: ReactNode }) {
  return <>{children}</>
}
function Footer({ className, ...props }: ComponentPropsWithRef<'div'>) {
  return <div className={clsx('q-footer', className)} {...props} />
}
export type ItemProps = Omit<ComponentPropsWithRef<'button'>, 'value'> & {
  value: string
  textValue?: string
}
function itemMatches(props: ItemProps, query: string): boolean {
  if (!query) return true
  const text = props.textValue ?? (typeof props.children === 'string' ? props.children : props.value)
  return text.toLowerCase().includes(query.toLowerCase())
}
function hasMatchingItem(children: ReactNode, query: string): boolean {
  for (const node of Children.toArray(children)) {
    if (!isValidElement<{ children?: ReactNode }>(node)) continue
    if (node.type === Item) {
      if (itemMatches(node.props as ItemProps, query)) return true
    } else if (node.type !== Trigger && node.type !== Footer && node.type !== Search) {
      if (node.props.children && hasMatchingItem(node.props.children, query)) return true
    }
  }
  return false
}
function Content({ children, ...props }: ComponentPropsWithRef<'div'>) {
  const state = useSelect()
  const empty = !!state.query && !hasMatchingItem(children, state.query)
  return (
    <div {...props}>
      {children}
      {empty && (
        <div role="status" className="q-panel-empty">
          {state.emptyText}
        </div>
      )}
    </div>
  )
}
function Group({ label, children, ...props }: ComponentPropsWithRef<'div'> & { label: ReactNode }) {
  const state = useSelect()
  if (state.query && !hasMatchingItem(children, state.query)) return null
  return (
    <div role="group" aria-label={typeof label === 'string' ? label : undefined} {...props}>
      <div className="q-group">{label}</div>
      {children}
    </div>
  )
}
function Item({ value, textValue, children, className, onClick, ...props }: ItemProps) {
  const state = useSelect()
  if (!itemMatches({ value, textValue, children }, state.query)) return null
  return (
    <Button
      variant="ghost"
      role="menuitemradio"
      aria-checked={state.value === value}
      data-value={value}
      className={clsx('q-item', className)}
      {...props}
      onClick={(e) => {
        onClick?.(e)
        if (!e.defaultPrevented) state.choose(value)
      }}
    >
      {children}
      {state.value === value && <Check size={14} className="q-item-check" />}
    </Button>
  )
}
function Search({ className, onChange, onKeyDown, ...props }: ComponentPropsWithRef<'input'>) {
  const st = useSelect()
  return (
    <input
      type="search"
      aria-label="搜索"
      placeholder="搜索…"
      data-autofocus
      value={st.query}
      {...props}
      className={clsx('q-input', className)}
      onChange={(e) => {
        st.search(e.target.value)
        onChange?.(e)
      }}
      onKeyDown={(e) => {
        onKeyDown?.(e)
        if (e.key === 'Enter' && !e.defaultPrevented && !e.nativeEvent.isComposing) {
          e.preventDefault()
          e.currentTarget
            .closest('[role=menu]')
            ?.querySelector<HTMLButtonElement>('[role=menuitemradio]:enabled')
            ?.click()
        }
      }}
    />
  )
}
function findLabel(children: ReactNode, value: string): ReactNode {
  for (const node of Children.toArray(children)) {
    if (!isValidElement<{ children?: ReactNode }>(node)) continue
    if (node.type === Trigger || node.type === Footer || node.type === Search) continue
    if (node.type === Item && (node.props as ItemProps).value === value) return node.props.children
    if (node.props.children != null) {
      const label = findLabel(node.props.children, value)
      if (label != null) return label
    }
  }
}
function Root({
  value,
  defaultValue = '',
  onValueChange,
  open,
  defaultOpen = false,
  onOpenChange,
  children,
  label = '选择',
  placeholder = '请选择',
  emptyText = '无匹配选项',
  name,
  className,
  variant = 'outline',
  size = 'md',
  ...props
}: SelectRootProps) {
  const [current, choose] = useControllable(value, defaultValue, onValueChange)
  const [visible, show] = useControllable(open, defaultOpen, onOpenChange)
  const [query, search] = useState('')
  const nodes = Children.toArray(children)
  const trigger = nodes.find((n) => isValidElement(n) && n.type === Trigger)
  const body = nodes.filter((n) => n !== trigger)
  const change = (v: boolean) => {
    if (!v) search('')
    show(v)
  }
  return (
    <>
      {name && <input type="hidden" name={name} value={current} disabled={props.disabled} />}
      <Popover
        {...props}
        className={clsx('q-select', className)}
        variant={variant}
        size={size}
        open={visible}
        onOpenChange={change}
        label={label}
        popupRole="menu"
        content={(close) => (
          <Context.Provider
            value={{
              value: current,
              choose: (v) => {
                close()
                choose(v)
              },
              query,
              search,
              emptyText,
            }}
          >
            {body}
          </Context.Provider>
        )}
      >
        {isValidElement<{ children?: ReactNode }>(trigger) && trigger.props.children ? (
          trigger
        ) : (
          <>
            <span className="q-select-label">{findLabel(body, current) ?? (current || placeholder)}</span>
            <ChevronDown size={14} aria-hidden />
          </>
        )}
      </Popover>
    </>
  )
}
export type SelectOption = { value: string; label: ReactNode; disabled?: boolean; textValue?: string }
export type OptionsProps = Omit<SelectRootProps, 'onChange'> & {
  options: readonly SelectOption[]
  searchable?: boolean
  renderOption?: (option: SelectOption) => ReactNode
  size?: Size
}
export type SelectProps = OptionsProps | ComponentPropsWithRef<'select'>
function OptionsSelect({
  options,
  searchable,
  renderOption,
  value,
  defaultValue = '',
  onValueChange,
  ...p
}: OptionsProps) {
  const [current, choose] = useControllable(value, defaultValue, onValueChange)
  const selectedOption = options.find((o) => o.value === current)
  return (
    <Root {...p} value={current} onValueChange={choose}>
      {renderOption && selectedOption && (
        <Trigger>
          <span className="q-select-label">{selectedOption.label}</span>
          <ChevronDown size={14} aria-hidden />
        </Trigger>
      )}
      <Content>
        {searchable && <Search />}
        {options.map((o) => (
          <Item
            key={o.value}
            value={o.value}
            disabled={o.disabled}
            textValue={o.textValue ?? (typeof o.label === 'string' ? o.label : o.value)}
          >
            {renderOption ? renderOption(o) : o.label}
          </Item>
        ))}
      </Content>
    </Root>
  )
}
function SelectControl(props: SelectProps) {
  if (!('options' in props)) {
    const { className, ...p } = props
    return <select {...p} className={clsx('q-input', className)} />
  }
  return <OptionsSelect {...props} />
}
export const Select = Object.assign(SelectControl, { Root, Trigger, Content, Search, Group, Item, Footer })
