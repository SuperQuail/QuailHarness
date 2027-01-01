import { Fragment } from 'react'
import { FileCode2, FileText } from 'lucide-react'
import { cn } from '@quail/ui'
import type { DiffLine, Step } from './types'

const gutter = 'mr-3 w-[4ch] shrink-0 text-right text-muted select-none'

function DiffRows({ lines, start }: { lines: DiffLine[]; start: number }) {
  let before = start
  let after = before
  return lines.map(([op, text], i) => {
    const oldLine = op !== '+' ? before++ : null
    const newLine = op !== '-' ? after++ : null
    return (
      <div
        key={i}
        className={cn(
          'flex px-3 whitespace-pre-wrap wrap-anywhere',
          op === '+' && 'bg-diff-add',
          op === '-' && 'bg-diff-remove',
        )}
      >
        <span className={cn(gutter, 'max-sm:hidden')}>{oldLine}</span>
        <span className={gutter}>{newLine}</span>
        <span
          className={cn(
            'w-5 shrink-0 select-none',
            op === '+' && 'text-positive',
            op === '-' && 'text-negative',
          )}
        >
          {op}
        </span>
        <span>{text}</span>
      </div>
    )
  })
}

function Highlight({ source, query }: { source: string; query: string }) {
  if (!query) return source
  return source.split(query).map((chunk, index) => (
    <Fragment key={index}>
      {index > 0 && <mark className="rounded-xs bg-amber-400/30 font-semibold text-ink">{query}</mark>}
      {chunk}
    </Fragment>
  ))
}

export function OperationDetail({ step }: { step: Step }) {
  switch (step.icon) {
    case 'search':
      return (
        <div className="space-y-2 rounded-md bg-neutral-50 px-3 py-2">
          {step.results.map(({ path, matches }) => (
            <div key={path}>
              <div className="flex items-center gap-2 font-mono wrap-anywhere text-muted">
                <FileCode2 size={13} />
                {path}
              </div>
              {matches.map(([line, source]) => (
                <div key={line} className="flex font-mono">
                  <span className={gutter}>{line}</span>
                  <code className="whitespace-pre-wrap wrap-anywhere">
                    <Highlight source={source} query={step.query} />
                  </code>
                </div>
              ))}
            </div>
          ))}
        </div>
      )
    case 'directory':
      return (
        <ul className="rounded-md bg-neutral-50 px-3 py-2 font-mono">
          {step.paths.map((path) => (
            <li key={path} className="flex items-center gap-2 wrap-anywhere">
              <FileText size={13} className="text-muted" />
              {path}
            </li>
          ))}
        </ul>
      )
    case 'file':
    case 'edit':
      return (
        <figure className="overflow-hidden rounded-md border border-line">
          <figcaption className="flex min-h-8 items-center gap-2 bg-neutral-50 pr-2 pl-3 text-muted">
            <FileCode2 size={14} />
            <span className="min-w-0 flex-1 font-mono wrap-anywhere">{step.path}</span>
            {step.icon === 'file' && (
              <span className="shrink-0 pr-1 tabular-nums">
                第 {step.start}–{step.start + step.lines.length - 1} 行
              </span>
            )}
          </figcaption>
          <div className="py-1 font-mono">
            {step.icon === 'edit' ? (
              <DiffRows lines={step.lines} start={step.start} />
            ) : (
              step.lines.map((line, i) => (
                <div key={i} className="flex px-3 whitespace-pre-wrap wrap-anywhere">
                  <span className={gutter}>{step.start + i}</span>
                  <span>{line}</span>
                </div>
              ))
            )}
          </div>
        </figure>
      )
    case 'terminal':
      return (
        <div className="rounded-md bg-neutral-50 px-3 py-2">
          <div className="flex flex-wrap items-baseline justify-between gap-x-3">
            <code className="font-medium wrap-anywhere text-ink">
              <span aria-hidden className="text-muted select-none">
                ${' '}
              </span>
              {step.command}
            </code>
            <span
              className={cn(
                'shrink-0 tabular-nums',
                step.exitCode === 0 ? 'text-positive' : 'text-negative',
              )}
            >
              退出码 {step.exitCode}
            </span>
          </div>
          <pre className="mt-1 font-mono whitespace-pre-wrap wrap-anywhere">{step.output}</pre>
        </div>
      )
  }
}
