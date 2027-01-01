import { createContext, useContext, useEffect, useLayoutEffect, useState, type ComponentPropsWithRef, type ReactNode } from 'react'
import { ResizablePanel, type ResizablePanelProps } from '@quail/ui'
import { useAppearance } from '../Appearance'

type Side = ResizablePanelProps['side']
type Widths = Record<Side, number>
const defaults = { left: 230, right: 300 }
const minimum = { left: 180, right: 240 }
const minConversation = 480

function readWidth(side: Side, width?: number) {
  return width && Number.isSafeInteger(width) && width >= minimum[side] ? width : defaults[side]
}

function limits(viewport: number, widths: Widths, railOpen: boolean, detailOpen: boolean): Widths {
  const available = viewport - minConversation
  const overlay = (side: Side) => Math.min(viewport, Math.max(minimum[side], Math.floor(viewport * 0.92)))
  if (viewport < 860) return { left: overlay('left'), right: overlay('right') }
  if (viewport < 1180) {
    // The right overlay must stay clear of the docked rail and its drag target.
    const room = viewport - (railOpen ? Math.min(widths.left, available) + 10 : 0)
    return { left: available, right: Math.min(overlay('right'), room) }
  }
  if (!railOpen || !detailOpen) return { left: available, right: available }

  // Fit saved widths to a smaller window without overwriting either preference.
  const left = Math.min(widths.left, available - Math.min(widths.right, defaults.right))
  const right = Math.min(widths.right, available - left)
  return { left: available - right, right: available - left }
}

const PanelContext = createContext<{
  widths: Widths
  max: Widths
  resize: (side: Side, width: number) => void
  commit: (side: Side, width: number) => void
} | null>(null)

// Keep drag updates local to the panels, outside the conversation render cycle.
export function WorkspacePanels({ visible, railOpen, detailOpen, children }: {
  visible: boolean
  railOpen: boolean
  detailOpen: boolean
  children: ReactNode
}) {
  const { value, change } = useAppearance()
  const left = readWidth('left', value.railWidth)
  const right = readWidth('right', value.detailWidth)
  const [widths, setWidths] = useState({ left, right })
  useLayoutEffect(() => setWidths({ left, right }), [left, right])
  const [viewport, setViewport] = useState(() => window.innerWidth)
  useEffect(() => {
    const update = () => setViewport(window.innerWidth)
    window.addEventListener('resize', update)
    return () => window.removeEventListener('resize', update)
  }, [])
  const max = limits(viewport, widths, railOpen, detailOpen)
  function resize(side: Side, width: number) {
    setWidths(old => ({ ...old, [side]: width }))
  }
  function commit(side: Side, width: number) {
    if (width >= minimum[side]) change(side === 'left' ? { railWidth: width } : { detailWidth: width })
  }
  return (
    <PanelContext value={{ widths, max, resize, commit }}>
      <div hidden={!visible} className="relative flex min-h-0 min-w-0 flex-1 overflow-clip bg-sidebar">
        {children}
      </div>
    </PanelContext>
  )
}

export function WorkspacePanel({ side, ...props }: ComponentPropsWithRef<'aside'> & { side: Side }) {
  const { widths, max, resize, commit } = useContext(PanelContext)!
  return <ResizablePanel {...props} side={side} resizeLabel={side === 'left' ? '调整项目栏宽度' : '调整右侧面板宽度'}
    width={widths[side]} defaultWidth={defaults[side]} minWidth={Math.min(minimum[side], max[side])} maxWidth={max[side]}
    onWidthChange={width => resize(side, width)} onWidthCommit={width => commit(side, width)} />
}
