import { useConfirmation } from '../Confirmations'
import { Activity, useEffect, useRef, useState } from 'react'
import { cn } from '@quail/ui'
import { initialCatalog } from '../lib/models'
import { keys, modes, publicConfig, type Mode, type PublicConfig } from '../lib/preferences'
import { load, store } from '../lib/storage'
import { settingsPrefix, type OpenSettings } from '../lib/windows'
import { Composer } from './Composer'
import { Conversation } from './Conversation'
import { SearchDialog } from './Dialogs'
import { Inspector, TaskList } from './Inspector'
import { Rail } from './Rail'
import { usePanel } from './usePanel'
import { WorkspacePanels } from './WorkspacePanels'
import { SketchDialog } from './SketchDialog'
import { globalId, initialSessions, message, newSession, titleOf } from './sessions'
import type { Modal, Part, Session } from './types'

type Props = {
  visible: boolean
  closed: boolean
  config: PublicConfig
  onConfig: (config: PublicConfig) => void
  openSettings: OpenSettings
  rail: ReturnType<typeof usePanel>
}

export function Workspace({ visible, config, onConfig, openSettings, rail }: Props) {
  const ask = useConfirmation()
  const [sessions, setSessions] = useState(() => initialSessions(config))
  const [active, setActive] = useState('s1')
  const [project, setProject] = useState('p1')
  const [expanded, setExpanded] = useState(['p1'])
  const [modal, setModal] = useState<Modal | null>(null)
  const detail = usePanel(1180)
  const entry = useRef<HTMLTextAreaElement>(null)
  const timers = useRef(new Set<number>())
  const current = sessions.find((s) => s.id === active)!
  const session = active === globalId ? { ...current, model: config.defaultModel } : current
  const global = active === globalId
  const close = () => setModal(null)
  function patch(changes: Partial<Session>) {
    if (changes.model && changes.model !== config.defaultModel) {
      const next = publicConfig({ ...config, defaultModel: changes.model })
      const catalog = load(keys.models, initialCatalog)
      store(keys.models, { ...catalog, defaultModel: next.defaultModel })
      store(keys.public, next)
      onConfig(next)
    }
    setSessions((old) => old.map((s) => (s.id === active ? { ...s, ...changes } : s)))
  }
  const expand = (id: string) => setExpanded((list) => (list.includes(id) ? list : [...list, id]))
  function switchTo(next: Session) {
    if (next.project) {
      setProject(next.project)
      expand(next.project)
    }
    setActive(next.id)
    close()
    rail.collapse()
    detail.collapse()
    requestAnimationFrame(() => entry.current?.focus())
  }
  function select(id: string) {
    const next = sessions.find((s) => s.id === id)
    if (next) switchTo(next)
  }
  function create(projectID = project) {
    const next = newSession(projectID, config)
    setSessions((old) => [next, ...old])
    switchTo(next)
  }
  async function changeMode(mode: Mode) {
    if (mode === session.mode) return
    if (!session.messages.length) {
      patch({ mode })
      return
    }
    if (!await ask(`切换至「${modes[mode].label}」将新建对话并保留当前对话。是否继续？`, '新建对话')) return
    const next = { ...newSession(project, config, mode), model: session.model }
    setSessions((old) => [next, ...old])
    switchTo(next)
  }
  function compress() {
    if (!session.tokens || session.pending || session.compression) return
    patch({ compression: 'running' })
    // Prototype only. Simulate a smaller context without replacing chat history.
    const timer = window.setTimeout(() => {
      timers.current.delete(timer)
      setSessions((old) =>
        old.map((s) => {
          if (s.id !== active) return s
          const added = s.tokens - session.tokens
          return {
            ...s,
            tokens: Math.ceil(session.tokens / 2) + added,
            compression: added ? undefined : 'done',
          }
        }),
      )
    }, 900)
    timers.current.add(timer)
  }
  function send() {
    const text = session.draft.trim()
    const parts: Part[] = []
    const files = session.attachments.filter((item) => !item.preview)
    const attachments = files.length ? `附件 · ${files.map((item) => item.name).join('、')}` : ''
    if (text || attachments) parts.push({ t: 'p', text: [text, attachments].filter(Boolean).join('\n') })
    for (const { name, preview } of session.attachments) {
      if (preview) parts.push({ t: 'sketch', text: name, preview })
    }
    const title =
      !global && !session.messages.length ? titleOf(text || session.attachments[0].name) : session.title
    const user = message('user', parts)
    patch({
      messages: [...session.messages, user],
      draft: '',
      attachments: [],
      title,
      pending: true,
      tokens: session.tokens + Math.max(1, Math.ceil(text.length / 2)),
      compression: session.compression === 'running' ? 'running' : undefined,
    })
    const timer = window.setTimeout(() => {
      timers.current.delete(timer)
      const reply = message('bot', [
        { t: 'p', text: global ? '已留在 Bot 对话。' : '消息已留在当前会话。原型未调用模型或执行工具。' },
      ])
      setSessions((old) =>
        old.map((s) => (s.id === active ? { ...s, pending: false, messages: [...s.messages, reply] } : s)),
      )
    }, 350)
    timers.current.add(timer)
    entry.current?.focus()
  }
  useEffect(() => {
    const handles = timers.current
    return () => handles.forEach((id) => window.clearTimeout(id))
  }, [])
  useEffect(() => {
    if (visible) document.title = session.title + ' · QuailHarness'
  }, [session.title, visible])
  useEffect(() => {
    function navigate() {
      if (location.hash.startsWith(settingsPrefix)) return
      setModal(null)
    }
    window.addEventListener('popstate', navigate)
    return () => window.removeEventListener('popstate', navigate)
  }, [])
  useEffect(() => {
    function keydown(e: KeyboardEvent) {
      if (!visible || modal || e.defaultPrevented || e.isComposing) return
      if (e.key === 'Escape') {
        rail.collapse()
        detail.collapse()
      }
      if (!e.ctrlKey && !e.metaKey) return
      if (e.key.toLowerCase() === 'n') {
        e.preventDefault()
        create()
      }
      if (e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setModal('search')
      }
    }
    document.addEventListener('keydown', keydown)
    return () => document.removeEventListener('keydown', keydown)
  })
  return (
    <WorkspacePanels visible={visible} railOpen={rail.open} detailOpen={detail.open}>
      {rail.open && (
        <div
          aria-hidden
          onClick={rail.collapse}
          className="absolute inset-0 z-[19] hidden max-[860px]:block"
        />
      )}
      <Rail
        sessions={sessions}
        current={active}
        expanded={expanded}
        toggle={(id) =>
          setExpanded((list) => (list.includes(id) ? list.filter((x) => x !== id) : [...list, id]))
        }
        select={select}
        visible={rail.open}
        create={create}
        search={() => setModal('search')}
        settings={() => {
          rail.collapse()
          openSettings()
        }}
      />
      <Activity mode={visible ? 'visible' : 'hidden'}>
        <main id="main" className="flex min-h-0 min-w-0 flex-1 flex-col bg-white">
          {(!global || !detail.open) && (
            <header className={cn('flex h-9 shrink-0 items-center pl-7 max-[860px]:pl-4', !global && 'border-b border-neutral-100',
              detail.open ? 'pr-3' : 'pr-11')}>
              {!global && <h1 id="title" title={session.title} className="truncate text-sm font-normal">
                {session.title}
              </h1>}
            </header>
          )}
          <Conversation session={session} fontSize={config.fontSize} select={select} />
          <Composer
            key={active}
            session={session}
            config={config}
            entry={entry}
            patch={patch}
            openSettings={openSettings}
            send={send}
            compress={compress}
            changeMode={changeMode}
            sketch={() => setModal('sketch')}
          />
        </main>
        <Inspector panel={detail}>
          <TaskList key={active} agents={session.tasks} />
        </Inspector>
      </Activity>
      {modal === 'search' && <SearchDialog sessions={sessions} select={select} onClose={close} />}
      {modal === 'sketch' && (
        <SketchDialog
          onClose={close}
          onAttach={(preview) => {
            patch({ attachments: [...session.attachments, { name: '草图.png', preview }] })
            close()
            requestAnimationFrame(() => entry.current?.focus())
          }}
        />
      )}
    </WorkspacePanels>
  )
}
