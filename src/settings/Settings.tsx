import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ArrowLeft,
  Box,
  MessageSquareText,
  Mic,
  Radio,
  SlidersHorizontal,
  Terminal,
  Users,
  type LucideIcon,
} from 'lucide-react'
import { Button, IconButton, OverlayScrollbar, ScrollArea, SearchInput, cn } from '@quail/ui'
import { cleanCatalog, initialCatalog, modelOptions, type Catalog } from '../lib/models'
import {
  defaults,
  isSubAgent,
  keys,
  permissions,
  publicConfig,
  readPreferences,
  type ChangePreferences,
  type Preferences,
  type PublicConfig,
  type Section,
} from '../lib/preferences'
import {
  catalogKey,
  clampPermission,
  currentHostDocument,
  editHostSettings,
  flushProviderDraft,
  hostedSettings,
  reloadHostSettings,
  saveConfirmedPermission,
  saveHostCatalog,
  useHostDocument,
  type HostedProviderConfig,
} from '../lib/hostSettings'
import { store } from '../lib/storage'
import { settingsPrefix, standalone } from '../lib/windows'
import { Agents } from './Agents'
import { Channels } from './Channels'
import { Environment } from './Environment'
import { General, Conversation, Permissions, Voice } from './Preferences'
import { Providers } from './Providers'

const sections: { id: Section; name: string; terms: string; icon: LucideIcon }[] = [
  { id: 'general', name: '通用', icon: SlidersHorizontal, terms: '工具模型 标题 字号 发送 快捷键 常规 外观 主题 密度 深色 浅色 Windows 命令环境 终端 Shell Git Bash WSL PowerShell' },
  { id: 'context', name: '对话', icon: MessageSquareText, terms: '参考范围 项目文件 历史对话 本次对话 独立 项目连续 从零 会话 上下文 默认思考等级 推理强度 reasoning effort 访问模式 AI 审批模型 授权 默认权限 ' + Object.keys(permissions).join(' ') },
  { id: 'voice', name: '语音', icon: Mic, terms: '输入 转写 朗读 ASR TTS 识别 合成 音色 语速' },
  { id: 'model', name: '提供商', icon: Box, terms: '获取模型 服务商 API Key Token 密钥 接口 Base URL' },
  {
    id: 'agent',
    name: 'Agents',
    icon: Users,
    terms: '角色 成员 智能体 提示词 技能 工具权限 子 Agent 权限上限 对话模型 思考等级 推理强度 reasoning effort',
  },
  { id: 'environment', name: '执行环境', icon: Terminal, terms: '本机 命令 自动发现 工具 检测 路径 额外搜索路径 可信目录 授权 PATH 环境变量 Go Node npm Python Git 快照 系统缓存 并行 并发 排队 全局上限' },
  {
    id: 'platform',
    name: 'Bot',
    icon: Radio,
    terms: '消息平台 渠道 机器人 QQ Telegram Discord 飞书 钉钉',
  },
]
function sectionFor(id: string) {
  return sections.find((s) => s.id === id) || sections[0]
}
function readCatalog() {
  try {
    const saved = localStorage.getItem(keys.models)
    if (saved) return { catalog: cleanCatalog(JSON.parse(saved)), issue: '' }
  } catch {
    return { catalog: initialCatalog, issue: '原有模型配置读取失败，当前显示示例。' }
  }
  return { catalog: initialCatalog, issue: '' }
}
const normalize = (s: string) => s.toLowerCase().replace(/\s+/g, '')
const emptyCatalog: Catalog = { providers: [], defaultModel: '' }

// A window over a real host never reads or writes the prototype's local
// storage: every value here is the host document, and every edit is a
// versioned host write.
type Demo = { prefs: Preferences; catalog: Catalog; issue: string }
function readDemo(): Demo {
  return { prefs: readPreferences(), ...readCatalog() }
}

type Props = { visible: boolean; onBack: () => void; onConfig: (config: PublicConfig) => void }

export function Settings({ visible, onBack, onConfig }: Props) {
  const host = useHostDocument()
  const [active, setActive] = useState(() => sectionFor(location.hash.slice(settingsPrefix.length)))
  const [query, setQuery] = useState('')
  const [demo, setDemo] = useState<Demo | null>(() => (hostedSettings ? null : readDemo()))
  const [failed, setFailed] = useState(false)
  const [voiceRequest, setVoice] = useState(false)
  const [requestedId] = useState(() => new URLSearchParams(location.search).get('role') ?? undefined)
  const lookup = useRef<HTMLInputElement>(null)
  const main = useRef<HTMLElement>(null)
  const [leaveError, setLeaveError] = useState('')
  const navSeq = useRef(0)
  const navigate = useCallback(async (id: string) => {
    const section = sectionFor(id)
    const seq = ++navSeq.current
    setLeaveError('')
    if (active.id === 'model' && section.id !== active.id) {
      try {
        await flushProviderDraft()
      } catch (err) {
        if (seq === navSeq.current) setLeaveError(err instanceof Error ? err.message : '提供商未保存')
        return
      }
    }
    if (seq !== navSeq.current) return
    setActive(section)
    setQuery('')
    if (main.current) main.current.scrollTop = 0
  }, [active.id])
  useEffect(() => {
    document.title = `${active.name} · QuailHarness`
    const hash = settingsPrefix + active.id
    if (location.hash !== hash) history.replaceState(history.state, '', hash)
  }, [active])
  useEffect(() => {
    const hash = () => {
      if (location.hash.startsWith(settingsPrefix)) navigate(location.hash.slice(settingsPrefix.length))
    }
    function shortcut(e: KeyboardEvent) {
      if (visible && (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        lookup.current?.select()
      }
    }
    window.addEventListener('hashchange', hash)
    window.addEventListener('keydown', shortcut)
    return () => {
      window.removeEventListener('hashchange', hash)
      window.removeEventListener('keydown', shortcut)
    }
  }, [navigate, visible])
  const prefs = host.hosted ? (host.document?.preferences ?? defaults) : (demo?.prefs ?? defaults)
  const catalog = host.hosted ? (host.document?.catalog ?? emptyCatalog) : (demo?.catalog ?? initialCatalog)
  const issue = host.hosted ? '' : (demo?.issue ?? '')
  const config = useMemo(
    () => publicConfig({ ...prefs, models: modelOptions(catalog), defaultModel: catalog.defaultModel }),
    [prefs, catalog],
  )
  useEffect(() => {
    if (hostedSettings) return
    onConfig(config)
    const saved = [
      store(keys.preferences, prefs),
      store(keys.public, config),
      store(keys.font, prefs.fontSize),
    ]
    setFailed(!saved.every(Boolean))
  }, [config, prefs, onConfig])
  const max = host.maxPermission
  const update: ChangePreferences = (patch) => {
    const next = { ...patch }
    // Preserve unchanged limits when editing a role under a stricter host.
    // New grants are still capped here and again by the runtime.
    if (host.hosted) {
      if (next.permission === '自动审批' || next.permission === '完全权限') {
        if (next.permission !== clampPermission(next.permission, max)) return
        void saveConfirmedPermission(next.permission).catch(() => { /* The host notice reports the failure. */ })
        return
      }
      if (next.permission) next.permission = clampPermission(next.permission, max)
      if (next.roles)
        next.roles = next.roles.map((role) => {
          const previous = prefs.roles.find((r) => r.id === role.id)
          if (!role.limit || role.limit === previous?.limit) return role
          return { ...role, limit: clampPermission(role.limit, max) }
        })
      editHostSettings((document) => ({
        ...document,
        preferences: { ...document.preferences, ...next },
      }))
      return
    }
    setDemo((old) => (old ? { ...old, prefs: { ...old.prefs, ...next } } : old))
  }
  function changeCatalog(next: Catalog) {
    if (hostedSettings) {
      // A provider write already committed this catalog; a plain catalog change
      // joins the same save queue, and an identical one is not written twice.
      try {
        const clean = cleanCatalog(next)
        const live = currentHostDocument()
        if (live && catalogKey(clean) === catalogKey(live.catalog)) return
        editHostSettings((document) => ({ ...document, catalog: clean }))
      } catch {
        /* The provider form reports invalid catalogs itself. */
      }
      return
    }
    const clean = cleanCatalog(next)
    setDemo((old) =>
      old
        ? {
            ...old,
            catalog: clean,
            issue: store(keys.models, clean) ? '' : '模型配置仅在当前窗口生效。',
          }
        : old,
    )
  }
  const providerHost = useMemo<HostedProviderConfig | undefined>(
    () =>
      host.hosted
        ? {
            configured: host.configured,
            signedIn: host.signedIn,
            demo: host.demo,
            temporarySecrets: host.temporarySecrets,
            save: saveHostCatalog,
          }
        : undefined,
    [host.hosted, host.configured, host.signedIn, host.demo, host.temporarySecrets],
  )
  const chat = config.models.filter((m) => m.kind === 'chat')
  const filter = normalize(query)
  const matches = sections.filter((s) => {
    const extra =
      s.id === 'agent'
        ? prefs.roles.filter(isSubAgent).map((r) => r.name)
        : s.id === 'model'
          ? catalog.providers.flatMap((p) => [p.name, ...p.models.map((m) => m.name + ' ' + m.request)])
          : []
    return normalize([s.name, s.terms, ...extra].join(' ')).includes(filter)
  })
  const pages = {
    general: <General prefs={prefs} update={update} models={chat} selected={catalog.toolModel ?? ''}
      onSelect={(toolModel) => changeCatalog({ ...catalog, toolModel })} />,
    context: (
      <>
        <Conversation prefs={prefs} update={update} model={chat.find((m) => m.id === catalog.defaultModel)} />
        <Permissions prefs={prefs} update={update} models={chat} selected={catalog.approvalModel ?? ''}
          onSelect={(approvalModel) => changeCatalog({ ...catalog, approvalModel })} />
      </>
    ),
    voice: (
      <Voice
        prefs={prefs}
        update={update}
        models={config.models}
        add={() => {
          setVoice(true)
          navigate('model')
        }}
      />
    ),
    model: (
      <>
        {issue && (
          <p role="alert" className="mb-3 text-xs text-muted">
            {issue}
          </p>
        )}
        <Providers
          active={active.id === 'model' && visible}
          presets={host.presets}
          hostedConfig={providerHost}
          catalog={catalog}
          onChange={changeCatalog}
          voiceRequest={voiceRequest}
          onVoiceDone={(id) => {
            if (id) update({ tts: id })
            setVoice(false)
            navigate('voice')
          }}
        />
      </>
    ),
    agent: <Agents prefs={prefs} update={update} models={chat} requestedId={requestedId} />,
    environment: <Environment active={active.id === 'environment' && visible} prefs={prefs} update={update} />,
    platform: <Channels />,
  }
  if (hostedSettings && !host.document) {
    return (
      <div
        hidden={!visible}
        className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-white"
      >
        <header className="flex h-12 shrink-0 items-center gap-1 bg-sidebar px-3">
          <IconButton label="返回工作台" onClick={onBack}>
            <ArrowLeft size={17} />
          </IconButton>
          <h1 className="text-base font-semibold">设置</h1>
        </header>
        <div className="flex flex-wrap items-center gap-3 p-6">
          <p role={host.notice ? 'alert' : 'status'} className="text-sm text-muted">
            {host.notice || '正在读取设置…'}
          </p>
          {host.notice && (
            <Button onClick={() => void reloadHostSettings()}>重新载入</Button>
          )}
        </div>
      </div>
    )
  }
  return (
    <div hidden={!visible} className="flex min-h-0 min-w-0 flex-1 overflow-hidden bg-sidebar max-[600px]:flex-col">
      <aside className="side w-[clamp(183px,21vw,222px)] shrink-0 bg-sidebar max-[790px]:w-[163px] max-[600px]:w-full">
        <ScrollArea className="h-full" viewportProps={{ className: 'px-[13px] pb-6 max-[790px]:px-2.5 max-[600px]:pb-0' }}>
          <header className="mb-2 flex h-12 items-center gap-1 max-[600px]:mb-0">
            <IconButton label="返回工作台" onClick={onBack}>
              <ArrowLeft size={17} />
            </IconButton>
            <h1 className="text-base font-semibold">设置</h1>
            {host.hosted && (host.saving || host.dirty) && (
              <span role="status" className="ml-auto text-xs text-muted">
                {host.saving ? '保存中…' : '未保存'}
              </span>
            )}
          </header>
          <SearchInput
            ref={lookup}
            id="lookup"
            placeholder="搜索设置"
            aria-label="搜索设置"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.nativeEvent.isComposing && matches[0]) navigate(matches[0].id)
              if (e.key === 'Escape') setQuery('')
            }}
          />
          <ScrollArea>
            <nav
              aria-label="设置分类"
              className="mt-4 space-y-0.5 max-[600px]:mt-1.5 max-[600px]:flex max-[600px]:w-max max-[600px]:items-center max-[600px]:space-y-0 max-[600px]:pb-2"
            >
              {matches.map(({ id, name, icon: Icon }) => (
                <Button
                  key={id}
                  variant="nav"
                  data-sec={id}
                  aria-current={id === active.id ? 'page' : undefined}
                  onClick={() => navigate(id)}
                  className="h-9 gap-3 font-normal aria-[current=page]:bg-neutral-200 aria-[current=page]:font-semibold max-[600px]:w-auto max-[600px]:gap-1.5"
                >
                  <Icon size={17} />
                  {name}
                </Button>
              ))}
              {!matches.length && <p className="p-2.5 text-xs text-muted">没有匹配项</p>}
            </nav>
          </ScrollArea>
        </ScrollArea>
      </aside>
      <div className="relative min-h-0 min-w-0 flex-1">
        <main
          ref={main}
          className="h-full overflow-y-auto bg-white px-[clamp(22px,3.8vw,54px)] pt-6 pb-12 [scrollbar-width:none] forced-colors:[scrollbar-width:auto] max-[600px]:px-4 max-[600px]:pt-4"
        >
          {leaveError && !host.notice && <p role="alert" className="mb-3 text-sm text-red-700">{leaveError}</p>}
          {host.hosted && host.notice && (
            <p role="alert" className="mb-3 flex flex-wrap items-center gap-2 text-xs">
              {host.notice}
              <Button size="sm" variant="ghost" onClick={() => void reloadHostSettings()}>
                重新载入
              </Button>
            </p>
          )}
          {failed && (
            <p role="alert" className="mb-3 text-xs">
              浏览器未允许本地存储，设置仅在当前窗口生效。
            </p>
          )}
          {sections.map(({ id }) => (
            <section
              key={id}
              id={standalone ? id : 'settings-' + id}
              hidden={id !== active.id}
              className={cn(
                'mx-auto min-w-0 max-w-[780px]',
                (id === 'model' || id === 'agent') && 'max-w-[960px]',
              )}
            >
              {pages[id]}
            </section>
          ))}
        </main>
        <OverlayScrollbar viewport={main} />
      </div>
    </div>
  )
}
