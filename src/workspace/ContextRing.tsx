import { Check, LoaderCircle, Minimize2 } from 'lucide-react'
import { Button, Popover } from '@quail/ui'
import type { WorkspaceSession } from './types'

type Props = {
  session: WorkspaceSession
  limit?: number | null
  open: boolean
  onOpenChange: (open: boolean) => void
  onCompress?: () => void
  hosted?: { running: boolean }
}

export function ContextRing({ session, limit: catalogLimit, open, onOpenChange, onCompress, hosted }: Props) {
  const { compression, pending, contextUsage: usage } = session
  const tokens = usage ? (usage.requestID ? usage.usedTokens : undefined) : session.tokens
  const limit = usage ? usage.window : catalogLimit
  const percent = tokens != null && limit && limit > 0 ? (tokens / limit) * 100 : null
  const remaining = tokens != null && limit && limit > 0 ? Math.max(0, limit - tokens) : null
  const prefix = usage?.source === 'upper_bound' ? '上限估计 ' : usage && usage.source !== 'measured' ? '约 ' : ''
  const label = tokens == null ? '用量未知' : percent == null ? '上限未知'
    : prefix + (percent > 0 && percent < 0.1 ? '<0.1%' : `${+percent.toFixed(1)}%`)
  const fill = Math.min(100, percent ?? 0)
  const busy = compression === 'running' || !!usage?.compacting
  const done = compression === 'done'
  const hasContent = hosted ? session.messages.length > 0 : (tokens ?? 0) > 0
  const canCompress = hasContent && !pending && !hosted?.running && !busy && !done
  const status = busy ? '压缩中…' : done ? '已压缩' : '立即压缩'

  return (
    <Popover
      id="usage"
      label="上下文用量"
      title=""
      popupRole="dialog"
      className="size-7 shrink-0 rounded-md p-0"
      panelClassName="w-[min(292px,calc(100vw-16px))] px-4 pt-3.5 pb-2.5"
      open={open}
      onOpenChange={onOpenChange}
      content={
        <div data-autofocus tabIndex={-1} className="tabular-nums focus-visible:outline-none">
          <div className="flex items-center justify-between font-medium">
            上下文用量
            <span className="text-xs text-muted" aria-live="polite">{label}</span>
          </div>
          {percent !== null && (
            <div className="mt-2.5 h-1.5 overflow-hidden rounded-full bg-neutral-100">
              <div
                className="h-full rounded-full bg-neutral-800 motion-safe:transition-[width]"
                style={{ width: `${fill}%`, minWidth: fill > 0 ? 3 : 0 }}
              />
            </div>
          )}
          <div className="mt-2 flex flex-wrap items-center justify-between gap-1">
            <span className="text-xs text-muted">
              {tokens == null ? '—' : tokens.toLocaleString()}
              {limit ? ` / ${limit.toLocaleString()}` : ''} tokens
            </span>
            {onCompress && (
              <Button
                id="compress"
                variant="ghost"
                size="sm"
                className="-mr-2 ml-auto gap-1.5 rounded-lg font-normal"
                aria-disabled={!canCompress}
                aria-busy={busy}
                onClick={() => canCompress && onCompress()}
              >
                {busy ? (
                  <LoaderCircle size={14} className="motion-safe:animate-spin" />
                ) : done ? (
                  <Check size={14} />
                ) : (
                  <Minimize2 size={14} />
                )}
                {status}
              </Button>
            )}
          </div>
          {(remaining != null || !!usage?.soft) && (
            <div className="mt-1 flex flex-wrap justify-between gap-x-2 gap-y-1 text-xs text-muted">
              {remaining != null && <span>剩余 {remaining.toLocaleString()}</span>}
              {!!usage?.soft && <span>压缩阈值 {usage.soft.toLocaleString()}</span>}
            </div>
          )}
          <div role="status" className="text-xs text-muted">
            {busy && !onCompress ? '压缩中…' : onCompress && (busy
              ? hosted ? null : '正在模拟压缩…'
              : done
                ? hosted ? '压缩完成' : '模拟压缩完成，聊天记录已保留。'
                : pending || hosted?.running
                  ? '回复结束后可压缩。'
                  : !hasContent ? '暂无可压缩的内容。' : null)}
          </div>
        </div>
      }
    >
      <svg width="16" height="16" viewBox="0 0 16 16" fill="none" strokeWidth="2" aria-hidden="true">
        <circle cx="8" cy="8" r="6.25" stroke="currentColor" className="text-neutral-300" />
        {fill > 0 && (
          <circle
            cx="8"
            cy="8"
            r="6.25"
            pathLength="100"
            stroke="currentColor"
            strokeLinecap="round"
            strokeDasharray={`${fill} 100`}
            transform="rotate(-90 8 8)"
            className="text-neutral-700 motion-safe:transition-[stroke-dasharray]"
          />
        )}
      </svg>
    </Popover>
  )
}
