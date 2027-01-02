import { isValidElement, memo, useState, type ReactNode } from 'react'
import ReactMarkdown, { type Components } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import hljs from 'highlight.js/lib/core'
import js from 'highlight.js/lib/languages/javascript'
import ts from 'highlight.js/lib/languages/typescript'
import go from 'highlight.js/lib/languages/go'
import python from 'highlight.js/lib/languages/python'
import shell from 'highlight.js/lib/languages/bash'
import json from 'highlight.js/lib/languages/json'
import css from 'highlight.js/lib/languages/css'
import xml from 'highlight.js/lib/languages/xml'
import rust from 'highlight.js/lib/languages/rust'
import { Check, Copy, X } from 'lucide-react'
import { IconButton } from '@quail/ui'
import { nativeWindow } from '../lib/windows'
import './markdown.css'

for (const [key, grammar] of Object.entries({ javascript: js, typescript: ts, go, python, bash: shell, json, css, xml, rust })) {
  hljs.registerLanguage(key, grammar)
}

export function CopyText({ text, label }: { text: string; label: string }) {
  const [state, set] = useState<'idle' | 'success' | 'failed'>('idle')
  async function copy() {
    try { await navigator.clipboard.writeText(text); set('success') }
    catch { set('failed') }
    window.setTimeout(() => set('idle'), 1800)
  }
  const Icon = state === 'idle' ? Copy : state === 'success' ? Check : X
  return <IconButton size="sm" label={state === 'idle' ? label : state === 'success' ? '已复制' : '复制失败'} className="size-7 text-muted" onClick={copy}>
    <Icon size={13} />
  </IconButton>
}

const CodeBlock = memo(function CodeBlock({ language, source }: { language: string; source: string }) {
  // highlight.js escapes the source before adding its own token spans. No
  // HTML, embedded images or arbitrary attributes from the model are parsed.
  const highlighted = source.length < 50000 && hljs.getLanguage(language)
    ? hljs.highlight(source, { language, ignoreIllegals: true }).value : undefined
  return <figure className="min-w-0 overflow-hidden rounded-lg border border-line bg-neutral-50">
    <figcaption className="flex items-center justify-between gap-2 px-3 py-1 text-xs text-muted">
      <span className="truncate font-mono">{language || '代码'}</span><CopyText label="复制代码" text={source} />
    </figcaption>
    <pre className="max-h-[52vh] overflow-auto px-3 pt-1 pb-3 font-mono text-[.93em] leading-relaxed whitespace-pre">
      {highlighted ? <code dangerouslySetInnerHTML={{ __html: highlighted }} /> : <code>{source}</code>}
    </pre>
  </figure>
})
function Pre({ children }: { children?: ReactNode }) {
  if (!isValidElement<{ className?: string; children?: string }>(children)) return <pre>{children}</pre>
  const language = /language-([^\s]+)/.exec(children.props.className ?? '')?.[1] ?? ''
  return <CodeBlock language={language} source={String(children.props.children ?? '').replace(/\n$/, '')} />
}

const components: Components = {
  pre: Pre,
  img: ({ alt }) => <span>{alt || '图片'}</span>,
  a: ({ children, href }) => !/^https?:\/\//i.test(href ?? '') ? <span>{children}</span> : nativeWindow
    ? <span className="inline-flex max-w-full items-center gap-1 align-middle" title={href}>{children}<CopyText text={href!} label="复制链接" /></span>
    : <a href={href} target="_blank" rel="noopener noreferrer">{children}</a>,
  table: ({ children }) => <div className="overflow-x-auto"><table>{children}</table></div>,
}
const plugins = [remarkGfm]
export const Markdown = memo(function Markdown({ text }: { text: string }) {
  return <div className="qh-markdown min-w-0 wrap-anywhere">
    <ReactMarkdown skipHtml components={components} remarkPlugins={plugins}>{text}</ReactMarkdown>
  </div>
})
