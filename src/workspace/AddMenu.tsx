import { useLayoutEffect, useRef, useState } from 'react'
import {
  ArrowLeft,
  Check,
  ChevronRight,
  FileSpreadsheet,
  FileText,
  Folder,
  Lightbulb,
  MessagesSquare,
  Paperclip,
  PenLine,
  Presentation,
  SlidersHorizontal,
  Target,
} from 'lucide-react'
import { Button, OverlayScrollbar } from '@quail/ui'
import { modes, type Mode } from '../lib/preferences'

const prompts = [
  {
    label: '文档',
    icon: FileText,
    color: 'text-blue-500',
    hint: '撰写或编辑文档',
    prefix: '请帮我撰写或编辑文档：',
  },
  {
    label: 'PDF',
    icon: FileText,
    color: 'text-red-500',
    hint: '提取内容并整理要点',
    prefix: '请提取 PDF 中的关键信息：',
  },
  {
    label: '电子表格',
    icon: FileSpreadsheet,
    color: 'text-emerald-600',
    hint: '整理和分析数据',
    prefix: '请整理并分析表格数据：',
  },
  {
    label: '演示文稿',
    icon: Presentation,
    color: 'text-orange-500',
    hint: '规划幻灯片内容',
    prefix: '请为以下主题拟一份演示文稿大纲：',
  },
]

type Props = {
  mode?: Mode
  onMode: (value: Mode) => void
  onSettings: () => void
  onFiles: () => void
  onFolder: () => void
  onSketch: () => void
  onPrompt: (prefix: string) => void
}

const row =
  'h-9 gap-2.5 rounded-lg px-2.5 font-normal focus-visible:bg-neutral-100 focus-visible:outline-none'
const heading = 'px-2.5 py-1.5 text-xs text-muted'
const hint = 'truncate text-xs text-neutral-500'

export function AddMenu({ mode, onMode, onSettings, onFiles, onFolder, onSketch, onPrompt }: Props) {
  const [showModes, setShowModes] = useState(false)
  const viewport = useRef<HTMLDivElement>(null)
  const modeButton = useRef<HTMLButtonElement>(null)
  const previousView = useRef(showModes)
  useLayoutEffect(() => {
    if (previousView.current === showModes) return
    previousView.current = showModes
    const target = showModes
      ? viewport.current?.querySelector<HTMLButtonElement>('[aria-checked=true]')
      : modeButton.current
    target?.focus()
  }, [showModes])

  return (
    <div
      className="relative flex min-h-0 flex-col"
      onKeyDown={(e) => {
        if (showModes && (e.key === 'ArrowLeft' || e.key === 'Escape')) {
          e.preventDefault()
          e.stopPropagation()
          setShowModes(false)
        }
      }}
    >
      <div
        ref={viewport}
        className="max-h-[440px] overflow-y-auto overscroll-contain [scrollbar-width:none] forced-colors:[scrollbar-width:auto]"
      >
        <div className="p-1.5">
          {showModes ? (
            <>
              <Button role="menuitem" variant="nav" className={row} aria-label="返回添加菜单" onClick={() => setShowModes(false)}>
                <ArrowLeft size={16} />
                参考范围
              </Button>
              {(Object.keys(modes) as Mode[]).map((value) => (
                <Button
                  key={value}
                  variant="nav"
                  role="menuitemradio"
                  aria-checked={mode === value}
                  data-value={value}
                  className="h-auto rounded-lg py-2 text-left font-normal whitespace-normal aria-checked:bg-neutral-100"
                  onClick={() => onMode(value)}
                >
                  <span className="flex-1">
                    {modes[value].label}
                    <span className="mt-1 block text-xs text-muted">{modes[value].description}</span>
                  </span>
                  {mode === value && <Check size={16} />}
                </Button>
              ))}
              <Button role="menuitem" variant="nav" className={row} onClick={onSettings}>
                <SlidersHorizontal size={16} />
                对话设置
              </Button>
            </>
          ) : (
            <>
              <div className={heading}>添加</div>
              <Button
                role="menuitem"
                variant="nav"
                className={row}
                onClick={onFiles}
                aria-keyshortcuts="Control+U"
              >
                <Paperclip size={16} />
                文件
                <kbd className="ml-auto rounded-md bg-neutral-100 px-1.5 font-sans text-xs text-muted">
                  Ctrl+U
                </kbd>
              </Button>
              <Button role="menuitem" variant="nav" className={row} onClick={onFolder}>
                <Folder size={16} />
                文件夹
              </Button>
              {mode && (
                <Button
                  ref={modeButton}
                  role="menuitem"
                  id="mode"
                  variant="nav"
                  className={row}
                  onClick={() => setShowModes(true)}
                  onKeyDown={(e) => {
                    if (e.key === 'ArrowRight') setShowModes(true)
                  }}
                >
                  <MessagesSquare size={16} />
                  参考范围
                  <span className="ml-auto text-muted">{modes[mode].label}</span>
                  <ChevronRight size={14} className="text-muted" />
                </Button>
              )}
              <Button
                role="menuitem"
                variant="nav"
                className={row}
                onClick={() => onPrompt('请持续推进以下目标：')}
              >
                <Target size={16} />
                目标<span className={hint}>设定要持续推进的目标</span>
              </Button>
              <Button
                role="menuitem"
                variant="nav"
                className={row}
                onClick={() => onPrompt('请先制定计划，等我确认后再执行：')}
              >
                <Lightbulb size={16} />
                计划<span className={hint}>先规划，再执行</span>
              </Button>
              <Button role="menuitem" variant="nav" className={row} onClick={onSketch}>
                <PenLine size={16} className="text-teal-600" />
                草图<span className={hint}>绘制示意图</span>
              </Button>
              <div className={heading}>快捷指令</div>
              {prompts.map(({ label, icon: Icon, color, hint: description, prefix }) => (
                <Button
                  key={label}
                  role="menuitem"
                  variant="nav"
                  className={row}
                  onClick={() => onPrompt(prefix)}
                >
                  <Icon size={16} className={color} />
                  {label}
                  <span className={hint}>{description}</span>
                </Button>
              ))}
            </>
          )}
        </div>
      </div>
      <OverlayScrollbar viewport={viewport} />
    </div>
  )
}
