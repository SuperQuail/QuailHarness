import { type Key, type ReactNode, type ComponentPropsWithRef, useState } from 'react'
import { clsx } from 'clsx'
import { Button, useControllable } from './core.js'
import { Checkbox, SearchInput } from './Fields.js'
import { Table, Empty, Pagination } from './Primitives.js'
export type Column<Row> = {
  key: string
  label: ReactNode
  get?: (row: Row) => string | number
  cell?: (row: Row) => ReactNode
  sortable?: boolean
  compare?: (a: Row, b: Row) => number
  width?: number
}
export type Sort = { key: string; direction: 'asc' | 'desc' } | null
export type DataTableProps<Row> = Omit<ComponentPropsWithRef<'div'>, 'defaultValue'> & {
  columns: readonly Column<Row>[]
  data: readonly Row[]
  rowKey: (row: Row) => Key
  pageSize?: number
  page?: number
  defaultPage?: number
  onPageChange?: (n: number) => void
  selectable?: boolean
  selected?: Key[]
  defaultSelected?: Key[]
  onSelectionChange?: (v: Key[]) => void
  sort?: Sort
  defaultSort?: Sort
  onSortChange?: (s: Sort) => void
  filter?: string
  defaultFilter?: string
  onFilterChange?: (s: string) => void
  filterable?: boolean
  resizable?: boolean
  empty?: ReactNode
}
const numericPattern = /^-?\d+(?:\.\d+)?$/
function compareValues(a: unknown, b: unknown) {
  const numA =
    typeof a === 'number'
      ? Number.isFinite(a)
        ? a
        : null
      : typeof a === 'string' && numericPattern.test(a.trim())
        ? Number(a)
        : null
  const numB =
    typeof b === 'number'
      ? Number.isFinite(b)
        ? b
        : null
      : typeof b === 'string' && numericPattern.test(b.trim())
        ? Number(b)
        : null
  if (numA !== null && numB !== null) return numA - numB
  return String(a ?? '').localeCompare(String(b ?? ''), undefined, { numeric: true })
}
export function DataTable<Row>({
  columns,
  data,
  rowKey,
  pageSize = 10,
  page,
  defaultPage = 1,
  onPageChange,
  selectable,
  selected,
  defaultSelected = [],
  onSelectionChange,
  sort,
  defaultSort = null,
  onSortChange,
  filter,
  defaultFilter = '',
  onFilterChange,
  filterable = true,
  resizable = true,
  empty,
  className,
  ...p
}: DataTableProps<Row>) {
  const [query, search] = useControllable(filter, defaultFilter, onFilterChange)
  const [order, sortBy] = useControllable(sort, defaultSort, onSortChange)
  const [keys, select] = useControllable(selected, defaultSelected, onSelectionChange)
  const [current, go] = useControllable(page, defaultPage, onPageChange)
  const [widths, setWidths] = useState<Record<string, number>>({})
  const raw = (c: Column<Row>, row: Row) => (c.get ? c.get(row) : row[c.key as keyof Row])
  const text = (c: Column<Row>, row: Row) => String(raw(c, row) ?? '')
  const rows = data.filter(
    (row) => !query || columns.some((c) => text(c, row).toLowerCase().includes(query.toLowerCase())),
  )
  const column = columns.find((c) => c.key === order?.key)
  if (column && order)
    rows.sort(
      (a, b) =>
        (order.direction === 'desc' ? -1 : 1) *
        (column.compare?.(a, b) ?? compareValues(raw(column, a), raw(column, b))),
    )
  const size = Math.max(1, pageSize),
    total = Math.ceil(rows.length / size),
    index = Math.max(1, Math.min(total, current))
  const width = (c: Column<Row>) => widths[c.key] ?? c.width ?? 140
  const resize = (key: string, n: number) =>
    setWidths((w) => ({ ...w, [key]: Math.max(80, Math.min(900, Math.round(n))) }))
  const rowKeys = rows.map(rowKey)
  const selectedInFiltered = rowKeys.filter((k) => keys.includes(k)).length
  const allSelected = rowKeys.length > 0 && selectedInFiltered === rowKeys.length
  const someSelected = selectedInFiltered > 0 && !allSelected
  return (
    <div {...p} className={clsx('q-stack', className)}>
      {filterable && (
        <SearchInput
          aria-label="筛选表格"
          placeholder="筛选…"
          value={query}
          onChange={(e) => {
            search(e.target.value)
            go(1)
          }}
        />
      )}
      <div className="q-table-scroll">
        <Table
          style={{
            tableLayout: 'fixed',
            minWidth: columns.reduce((s, c) => s + width(c), selectable ? 44 : 0),
          }}
        >
          <colgroup>
            {selectable && <col style={{ width: 44 }} />}
            {columns.map((c) => (
              <col key={c.key} style={{ width: widths[c.key] ?? c.width }} />
            ))}
          </colgroup>
          <thead>
            <tr>
              {selectable && (
                <th>
                  <Checkbox
                    aria-label="全选"
                    checked={allSelected}
                    disabled={!rowKeys.length}
                    ref={(el) => {
                      if (el) el.indeterminate = someSelected
                    }}
                    onChange={(e) => {
                      if (e.target.checked) select([...new Set([...keys, ...rowKeys])])
                      else select(keys.filter((k) => !rowKeys.includes(k)))
                    }}
                  />
                </th>
              )}
              {columns.map((c) => {
                const colLabel = typeof c.label === 'string' ? c.label : c.key
                return (
                  <th
                    key={c.key}
                    aria-sort={
                      order?.key === c.key
                        ? order.direction === 'asc'
                          ? 'ascending'
                          : 'descending'
                        : undefined
                    }
                  >
                    {c.sortable ? (
                      <Button
                        size="sm"
                        variant="ghost"
                        onClick={() => {
                          sortBy(
                            order?.key !== c.key
                              ? { key: c.key, direction: 'asc' }
                              : order.direction === 'asc'
                                ? { key: c.key, direction: 'desc' }
                                : null,
                          )
                          go(1)
                        }}
                      >
                        {c.label} {order?.key === c.key ? (order.direction === 'asc' ? '↑' : '↓') : '↕'}
                      </Button>
                    ) : (
                      c.label
                    )}
                    {resizable && (
                      <span
                        className="q-grip"
                        role="separator"
                        aria-label={colLabel + ' 列宽'}
                        aria-orientation="vertical"
                        tabIndex={0}
                        aria-valuenow={width(c)}
                        aria-valuemin={80}
                        aria-valuemax={900}
                        onKeyDown={(e) => {
                          if (['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(e.key)) {
                            e.preventDefault()
                            resize(
                              c.key,
                              e.key === 'Home'
                                ? 80
                                : e.key === 'End'
                                  ? 900
                                  : width(c) + (e.key === 'ArrowRight' ? 10 : -10),
                            )
                          }
                        }}
                        onPointerDown={(e) => {
                          if (e.button !== 0) return
                          e.preventDefault()
                          const renderedWidth = e.currentTarget.parentElement?.offsetWidth ?? width(c)
                          e.currentTarget.setPointerCapture(e.pointerId)
                          e.currentTarget.dataset.start = String(e.clientX - renderedWidth)
                        }}
                        onPointerMove={(e) => {
                          if (e.currentTarget.hasPointerCapture(e.pointerId))
                            resize(c.key, e.clientX - Number(e.currentTarget.dataset.start))
                        }}
                      />
                    )}
                  </th>
                )
              })}
            </tr>
          </thead>
          <tbody>
            {rows.slice((index - 1) * size, index * size).map((row) => {
              const key = rowKey(row)
              return (
                <tr key={key}>
                  {selectable && (
                    <td>
                      <Checkbox
                        aria-label={'选择 ' + String(key)}
                        checked={keys.includes(key)}
                        onChange={(e) =>
                          select(
                            e.target.checked
                              ? keys.includes(key)
                                ? keys
                                : [...keys, key]
                              : keys.filter((v) => v !== key),
                          )
                        }
                      />
                    </td>
                  )}
                  {columns.map((c) => (
                    <td key={c.key}>{c.cell ? c.cell(row) : text(c, row)}</td>
                  ))}
                </tr>
              )
            })}
          </tbody>
        </Table>
        {!rows.length && <Empty>{empty}</Empty>}
      </div>
      {total > 1 && <Pagination page={index} total={total} onPageChange={go} />}
    </div>
  )
}
