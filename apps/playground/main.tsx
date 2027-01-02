import { useEffect, useRef, useState, type ReactNode, type ComponentType } from 'react'
import { createRoot } from 'react-dom/client'
import {
  Check,
  Copy,
  Moon,
  Sun,
  Monitor,
  RotateCcw,
  Menu as MenuIcon,
  ChevronRight,
  Plus,
  SwatchBook,
  Search,
  ArrowRight,
  ArrowLeft,
  SlidersHorizontal,
  Code2,
  Boxes,
  PanelLeft,
  MousePointerClick,
  TextCursorInput,
  PanelsTopLeft,
  Rows3,
  MessageCircle,
  Layers,
  Braces,
} from 'lucide-react'
import {
  ThemeProvider,
  Button,
  IconButton,
  Input,
  Switch,
  Slider,
  Segmented,
  Select,
  Flex,
  Table,
  Empty,
  type ThemeMode,
  type Density,
  type ButtonProps,
} from '@quail/ui'
import '@quail/ui/styles.css'
import './site.css'
import { catalog, controls } from './catalog'
import * as examples from './examples'
import source from './examples.tsx?raw'

const categories = [...new Set(catalog.map((x) => x.category))]
const glyphs = [
  MousePointerClick,
  PanelsTopLeft,
  TextCursorInput,
  PanelLeft,
  Layers,
  MessageCircle,
  Rows3,
  Braces,
]
const themes = [
  { value: 'light', label: '浅色', icon: Sun },
  { value: 'dark', label: '深色', icon: Moon },
  { value: 'system', label: '跟随系统', icon: Monitor },
  { value: 'custom', label: '自定义', icon: SwatchBook },
] as const
const densities = [
  { value: 'compact', label: '紧凑' },
  { value: 'standard', label: '标准' },
  { value: 'comfortable', label: '宽松' },
] as const
const colors = ['#202125', '#3c57bc', '#6741be', '#116856', '#ac442d']
const currentIndex = () =>
  Math.max(
    0,
    catalog.findIndex((x) => x.name === location.hash.slice(1)),
  )
function sample(name: string, setting: unknown) {
  const body = source
    .split('export function Demo' + name + '(')[1]
    .split('export function Demo')[0]
    .trimEnd()
    .replace(/^[\s\S]*?\)\s*\{/, '){')
    .replaceAll('{setting}', '{' + JSON.stringify(setting) + '}')
  const imports = catalog.map((x) => x.name).filter((n) => new RegExp('<' + n + '\\b').test(body))
  return (
    (body.includes('useState') ? "import { useState } from 'react'\n" : '') +
    'import { ' +
    imports.join(', ') +
    " } from '@quail/ui'\nimport '@quail/ui/styles.css'\n\n" +
    (name === 'Upload'
      ? source.slice(
          source.indexOf('export function simulateUpload'),
          source.indexOf('export function Demo'),
        )
      : '') +
    'export function Example(' +
    body
  )
}
function Code({ value }: { value: string }) {
  const [copied, set] = useState('')
  return (
    <section className="snippet">
      <div className="line">
        <Code2 size={15} /> 示例代码 <small>TSX</small>
        <Button
          variant="ghost"
          size="sm"
          onClick={async () => {
            try {
              await navigator.clipboard.writeText(value)
              set('已复制')
            } catch {
              set('请手动复制')
            }
            setTimeout(() => set(''), 1800)
          }}
        >
          {copied ? <Check size={14} /> : <Copy size={14} />}
          {copied || '复制'}
        </Button>
      </div>
      <pre>
        <code>
          {value
            .split(
              /('[^'\n]*'|"[^"\n]*"|\b(?:function|import|from|export|const|return|true|false)\b|<\/?[A-Z][\w.]*)/g,
            )
            .map((word, i) =>
              i % 2 ? (
                <span
                  key={i}
                  className={/^['"]/.test(word) ? 'literal' : word[0] === '<' ? 'tag' : 'keyword'}
                >
                  {word}
                </span>
              ) : (
                word
              ),
            )}
        </code>
      </pre>
    </section>
  )
}
function Control({ label, children }: { label: string; children: ReactNode }) {
  return (
    <label className="control">
      <span>{label}</span>
      {children}
    </label>
  )
}
function Preview({ name }: { name: string }) {
  const [variant, setVariant] = useState<NonNullable<ButtonProps['variant']>>('primary')
  const [size, setSize] = useState<'sm' | 'md' | 'lg'>('md')
  const [disabled, disable] = useState(false),
    [loading, load] = useState(false),
    [icon, toggle] = useState(true)
  const [hits, hit] = useState(0),
    [compound, compose] = useState(false),
    [width, resize] = useState(100)
  const example = compound ? 'Compound' : name
  const control = controls[example]
  const [param, adjust] = useState<string | number | boolean>()
  const setting = param ?? control?.[2]
  const Component: ComponentType<{ setting?: unknown }> = examples[
    ('Demo' + example) as Exclude<keyof typeof examples, 'simulateUpload'>
  ] as ComponentType<{ setting?: unknown }>
  const btn = name === 'Button'
  const code = btn
    ? "import { Button } from '@quail/ui'\nimport '@quail/ui/styles.css'\n" +
      (icon ? "import { Plus } from 'lucide-react'\n" : '') +
      '\nexport function Example() {\n  return <Button variant="' +
      variant +
      '" size="' +
      size +
      '"' +
      (disabled ? ' disabled' : '') +
      (loading ? ' loading' : '') +
      (icon ? ' startIcon={<Plus size={16} />}' : '') +
      '>\n    新建项目\n  </Button>\n}'
    : sample(example, setting)
  return (
    <>
      <div className="stage">
        <div className="canvas">
          <div className="example" style={{ width: width + '%' }}>
            {btn ? (
              <>
                <Button
                  variant={variant}
                  size={size}
                  startIcon={icon ? <Plus size={16} /> : null}
                  disabled={disabled}
                  loading={loading}
                  onClick={() => hit((n) => n + 1)}
                >
                  新建项目
                </Button>
                {hits > 0 && <output>已点击 {hits} 次</output>}
              </>
            ) : (
              <Component setting={setting} />
            )}
          </div>
        </div>
        <div className="params">
          <div className="line">
            <SlidersHorizontal size={14} /> 参数调试
          </div>
          {btn ? (
            <>
              <Control label="样式">
                <Select value={variant} onChange={(e) => setVariant(e.target.value as typeof variant)}>
                  {['primary', 'outline', 'ghost', 'danger', 'nav'].map((v) => (
                    <option key={v}>{v}</option>
                  ))}
                </Select>
              </Control>
              <Control label="尺寸">
                <Segmented
                  label="按钮尺寸"
                  options={[
                    { value: 'sm', label: '小' },
                    { value: 'md', label: '中' },
                    { value: 'lg', label: '大' },
                  ]}
                  value={size}
                  onValueChange={setSize}
                />
              </Control>
              <Control label="前置图标">
                <Switch aria-label="前置图标" checked={icon} onCheckedChange={toggle} />
              </Control>
              <Control label="加载">
                <Switch aria-label="加载" checked={loading} onCheckedChange={load} />
              </Control>
              <Control label="禁用">
                <Switch aria-label="禁用" checked={disabled} onCheckedChange={disable} />
              </Control>
            </>
          ) : (
            <>
              {name === 'Select' && (
                <Control label="组合模式">
                  <Switch aria-label="组合模式" checked={compound} onCheckedChange={compose} />
                </Control>
              )}
              {control && (
                <Control label={control[1]}>
                  {typeof control[2] === 'boolean' ? (
                    <Switch aria-label={control[1]} checked={Boolean(setting)} onCheckedChange={adjust} />
                  ) : typeof control[2] === 'number' ? (
                    <Input
                      type="number"
                      style={{ width: 86 }}
                      aria-label={control[1]}
                      min={Number(control[3])}
                      max={control[4]}
                      value={Number(setting)}
                      onChange={(e) =>
                        adjust(
                          Math.min(
                            Number(control[4]),
                            Math.max(Number(control[3]), Number(e.target.value)),
                          ),
                        )
                      }
                    />
                  ) : (
                    <Select
                      aria-label={control[1]}
                      value={String(setting)}
                      onChange={(e) => adjust(e.target.value)}
                    >
                      {Array.isArray(control[3]) && control[3].map((s) => <option key={s}>{s}</option>)}
                    </Select>
                  )}
                </Control>
              )}
              <Control label="容器宽度">
                <output>{width}%</output>
              </Control>
              <Slider aria-label="容器宽度" min={45} max={100} value={width} onValueChange={resize} />
              <p className="small">调整可用空间，检查换行和对齐。通过顶部工具栏切换主题与密度。</p>
              {name === 'Upload' && <p className="small">文件名以 fail 开头时模拟失败。</p>}
            </>
          )}
        </div>
      </div>
      <Code value={code} />
    </>
  )
}
function App() {
  const [index, select] = useState(currentIndex),
    [query, search] = useState(''),
    [mobile, show] = useState(false)
  const [theme, setTheme] = useState<ThemeMode>('light'),
    [density, setDensity] = useState<Density>('standard')
  const [accent, color] = useState(colors[1]),
    [radius, round] = useState(6),
    [rev, reset] = useState(0)
  const input = useRef<HTMLInputElement>(null),
    main = useRef<HTMLElement>(null)
  const item = catalog[index]
  const matches = catalog.filter((x) =>
    (x.name + x.title + x.category).toLowerCase().includes(query.trim().toLowerCase()),
  )
  useEffect(() => {
    const change = () => {
      select(currentIndex())
      show(false)
      main.current?.scrollTo(0, 0)
    }
    const keys = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        show(true)
        requestAnimationFrame(() => input.current?.focus())
      }
      if (e.key === 'Escape') show(false)
    }
    window.addEventListener('hashchange', change)
    window.addEventListener('keydown', keys)
    return () => {
      window.removeEventListener('hashchange', change)
      window.removeEventListener('keydown', keys)
    }
  }, [])
  useEffect(() => {
    document.title = item.name + ' ' + item.title + ' · Quail UI'
    document.querySelector('.directory [aria-current]')?.scrollIntoView({ block: 'nearest' })
  }, [item])
  return (
    <ThemeProvider
      mode={theme}
      density={density}
      tokens={
        theme === 'custom'
          ? {
              '--q-accent': accent,
              '--q-on-accent': 'white',
              '--q-radius': radius + 'px',
              '--q-panel-radius': radius * 2 + 'px',
            }
          : {}
      }
      className="studio"
    >
      <aside className={'directory' + (mobile ? ' shown' : '')}>
        <div className="brand">
          <svg viewBox="0 0 32 32" width="30" height="30" aria-hidden>
            <rect width="32" height="32" rx="9" fill="var(--q-accent)" />
            <path
              stroke="var(--q-on-accent)"
              fill="none"
              strokeWidth="2.5"
              strokeLinecap="round"
              d="M22 15a7 7 0 1 1-14 0 7 7 0 1 1 14 0Zm-6 2 8 7"
            />
          </svg>
          Quail UI <small>v0.1.0</small>
        </div>
        <div className="finder">
          <Search size={15} />
          <Input
            type="search"
            ref={input}
            placeholder="搜索组件…"
            aria-label="搜索组件"
            value={query}
            onChange={(e) => search(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.nativeEvent.isComposing && matches[0]) {
                location.hash = matches[0].name
                show(false)
              }
              if (e.key === 'Escape') search('')
            }}
          />
          {!query && <kbd>Ctrl K</kbd>}
        </div>
        <nav>
          {categories.map((c, i) => {
            const subset = matches.filter((x) => x.category === c)
            const Glyph = glyphs[i]
            return subset.length ? (
              <section key={c}>
                <h3>
                  <Glyph size={14} />
                  {c}
                  <span>{subset.length}</span>
                </h3>
                {subset.map((x) => (
                  <a
                    href={'#' + x.name}
                    key={x.name}
                    aria-current={x === item ? 'page' : undefined}
                    onClick={() => show(false)}
                  >
                    {x.name}
                    <span>{x.title}</span>
                  </a>
                ))}
              </section>
            ) : null
          })}
          {!matches.length && <Empty>没有匹配的组件</Empty>}
        </nav>
        <div className="foot">
          <Boxes size={15} /> {catalog.length} 个组件 <span>React 19</span>
        </div>
      </aside>
      {mobile && <button aria-label="关闭目录" className="shade" onClick={() => show(false)} />}
      <main ref={main}>
        <header className="toolbar">
          <IconButton className="hamburger" label="组件目录" onClick={() => show(!mobile)}>
            <MenuIcon size={18} />
          </IconButton>
          <div className="crumb">
            <span>组件</span>
            <ChevronRight size={13} />
            {item.category}
            <ChevronRight size={13} />
            <strong>{item.name}</strong>
          </div>
          <div className="tools">
            <Select
              aria-label="密度"
              value={density}
              onChange={(e) => setDensity(e.target.value as Density)}
            >
              {densities.map((d) => (
                <option key={d.value} value={d.value}>
                  {d.label}密度
                </option>
              ))}
            </Select>
            <Flex gap={2}>
              {themes.map(({ value, label, icon: Glyph }) => (
                <IconButton
                  key={value}
                  label={label}
                  aria-pressed={theme === value}
                  onClick={() => setTheme(value)}
                >
                  <Glyph size={16} />
                </IconButton>
              ))}
            </Flex>
          </div>
        </header>
        <article>
          {theme === 'custom' && (
            <Flex className="palette">
              <span>强调色</span>
              {colors.map((c) => (
                <button
                  key={c}
                  aria-label={c}
                  aria-pressed={c === accent}
                  style={{ background: c }}
                  onClick={() => color(c)}
                />
              ))}
              <span>圆角 {radius}px</span>
              <Slider aria-label="圆角" min={0} max={16} value={radius} onValueChange={round} />
            </Flex>
          )}
          <h1>
            {item.name} <span>{item.title}</span>
          </h1>
          <p className="intro">{item.summary}</p>
          <div className="section-title">
            <h2>交互预览</h2>
            <Button size="sm" variant="ghost" onClick={() => reset((n) => n + 1)}>
              <RotateCcw size={13} />
              重置示例
            </Button>
          </div>
          <Preview key={item.name + rev} name={item.name} />
          <h2>参数说明</h2>
          <div className="props">
            <Table>
              <thead>
                <tr>
                  {['参数', '类型', '默认值', '说明'].map((t) => (
                    <th key={t}>{t}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {item.params.map(([name, type, initial, desc]) => (
                  <tr key={name}>
                    <td>
                      <code>{name}</code>
                    </td>
                    <td>{type}</td>
                    <td>{initial}</td>
                    <td>{desc}</td>
                  </tr>
                ))}
              </tbody>
            </Table>
          </div>
          <footer>
            {index > 0 && (
              <a href={'#' + catalog[index - 1].name}>
                <ArrowLeft size={15} />
                {catalog[index - 1].name}
              </a>
            )}
            {index < catalog.length - 1 && (
              <a href={'#' + catalog[index + 1].name}>
                {catalog[index + 1].name}
                <ArrowRight size={15} />
              </a>
            )}
          </footer>
        </article>
      </main>
    </ThemeProvider>
  )
}
createRoot(document.getElementById('root')!).render(<App />)
