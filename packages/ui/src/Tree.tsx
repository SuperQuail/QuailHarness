import { useState, useRef, type ComponentPropsWithRef, type ReactNode } from 'react'
import { ChevronRight } from 'lucide-react'
import { clsx } from 'clsx'
import { useControllable } from './core.js'

export type TreeNode = { id: string; label: ReactNode; disabled?: boolean; children?: TreeNode[] }
export type TreeProps = Omit<ComponentPropsWithRef<'div'>, 'defaultValue'> & {
  nodes: TreeNode[]
  value?: string[]
  defaultValue?: string[]
  onValueChange?: (ids: string[]) => void
  expanded?: string[]
  defaultExpanded?: string[]
  onExpandedChange?: (ids: string[]) => void
  renderNode?: (node: TreeNode) => ReactNode
}
function leaves(n: TreeNode): string[] {
  return n.disabled ? [] : n.children?.length ? n.children.flatMap(leaves) : [n.id]
}
const interactiveSelector = 'button,a[href],input,select,textarea,[contenteditable="true"]'
function fromNestedControl(target: EventTarget | null, currentTarget: EventTarget) {
  if (!(target instanceof Element) || target === currentTarget) return false
  const found = target.closest(interactiveSelector)
  return !!found && found !== currentTarget
}
export function Tree({
  nodes,
  value,
  defaultValue = [],
  onValueChange,
  expanded,
  defaultExpanded = [],
  onExpandedChange,
  renderNode,
  className,
  ...p
}: TreeProps) {
  const [selected, set] = useControllable(value, defaultValue, onValueChange)
  const [open, expand] = useControllable(expanded, defaultExpanded, onExpandedChange)
  const [active, focus] = useState('')
  const refs = useRef(new Map<string, HTMLDivElement>())
  const rows: { node: TreeNode; parent?: string; depth: number; setSize: number; posInSet: number }[] = []
  function visit(list: TreeNode[], depth = 1, parent?: string) {
    list.forEach((node, idx) => {
      rows.push({ node, parent, depth, setSize: list.length, posInSet: idx + 1 })
      if (!node.disabled && node.children && open.includes(node.id))
        visit(node.children, depth + 1, node.id)
    })
  }
  visit(nodes)
  const ids = rows.filter((r) => !r.node.disabled).map((r) => r.node.id)
  const current = ids.includes(active) ? active : ids[0]
  return (
    <div {...p} className={clsx('q-tree', className)} role="tree" aria-multiselectable>
      {rows.map(({ node: n, parent, depth, setSize, posInSet }) => {
        const index = ids.indexOf(n.id),
          branch = !!n.children?.length,
          shown = !n.disabled && open.includes(n.id),
          all = leaves(n),
          count = all.filter((id) => selected.includes(id)).length
        const checked: boolean | 'mixed' =
          n.disabled && !branch
            ? selected.includes(n.id)
            : count === 0
              ? false
              : count === all.length
                ? true
                : 'mixed'
        const toggle = () => expand(shown ? open.filter((x) => x !== n.id) : [...open, n.id])
        const select = () => {
          if (all.length)
            set(
              checked === true
                ? selected.filter((id) => !all.includes(id))
                : [...new Set([...selected, ...all])],
            )
        }
        return (
          <div
            ref={(el) => {
              if (el) refs.current.set(n.id, el)
              else refs.current.delete(n.id)
            }}
            role="treeitem"
            aria-disabled={n.disabled}
            aria-checked={checked}
            aria-level={depth}
            aria-setsize={setSize}
            aria-posinset={posInSet}
            aria-expanded={branch ? shown : undefined}
            tabIndex={current === n.id ? 0 : -1}
            key={n.id}
            style={{ paddingInlineStart: (depth - 1) * 18 + 6 }}
            onFocus={() => focus(n.id)}
            onClick={(e) => {
              if (n.disabled || fromNestedControl(e.target, e.currentTarget)) return
              e.currentTarget.focus()
              if ((e.target as Element).closest('[data-toggle]')) toggle()
              else select()
            }}
            onKeyDown={(e) => {
              if (n.disabled || fromNestedControl(e.target, e.currentTarget)) return
              let to: string | undefined
              switch (e.key) {
                case 'ArrowDown':
                  to = ids[index + 1]
                  break
                case 'ArrowUp':
                  to = ids[index - 1]
                  break
                case 'ArrowLeft':
                  if (shown && branch) toggle()
                  else to = parent
                  break
                case 'ArrowRight':
                  if (branch && !shown) toggle()
                  else to = n.children?.find((c) => !c.disabled)?.id
                  break
                case 'Home':
                  to = ids[0]
                  break
                case 'End':
                  to = ids.at(-1)
                  break
                case 'Enter':
                case ' ':
                  select()
                  break
                default:
                  return
              }
              e.preventDefault()
              if (to) refs.current.get(to)?.focus()
            }}
          >
            {branch ? (
              <span data-toggle>
                <ChevronRight size={14} style={{ transform: shown ? 'rotate(90deg)' : undefined }} />
              </span>
            ) : (
              <span />
            )}
            <span aria-hidden className="q-mark">
              {checked === 'mixed' ? '−' : checked ? '✓' : ''}
            </span>
            {renderNode ? renderNode(n) : n.label}
          </div>
        )
      })}
    </div>
  )
}
