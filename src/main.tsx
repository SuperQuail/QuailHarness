import { Confirmations } from './Confirmations'
import { Appearance } from './Appearance'
import { WindowScrollbars } from './WindowScrollbars'
import { DesktopUpdate } from './DesktopUpdate'
import { StrictMode, useEffect, useRef, useState, useSyncExternalStore, type MouseEvent } from 'react'
import { domAnimation, LazyMotion } from 'motion/react'
import { createRoot } from 'react-dom/client'
import { Minus, X, AppWindow, PanelLeft, Copy, Square } from 'lucide-react'
import { Button, Dialog, IconButton } from '@quail/ui'
import { flushHostSettings, saveHostSettings, useHostSettings } from './lib/hostSettings'
import type { Section } from './lib/preferences'
import { exitDecision, hostWindow, nativeWindow, standalone, useNativeClose, useSettingsPage, type WindowAction } from './lib/windows'
import { HostedWorkspace } from './workspace/HostedWorkspace'
import { BotTitleSlot } from './workspace/Rail'
import { usePanel } from './workspace/usePanel'
import { hosted, tokenOf } from './workspace/host'
import { markFirstPaint } from './lib/startup'
import { Settings } from './settings/Settings'
import { approvalPage } from './WorkspaceApproval'
import { rollbackConflictPage } from './RollbackConflict'
import './styles.css'
import './dialogs.css'

// Text inputs match :focus-visible even on pointer clicks. Only show their
// navigation cue when moving between controls with the keyboard.
document.addEventListener('keydown', (event) => {
  if (event.key === 'Tab') document.documentElement.setAttribute('data-tab-navigation', '')
}, true)
document.addEventListener('pointerdown', () => document.documentElement.removeAttribute('data-tab-navigation'), true)

// Fragment navigation inside one workbench page keeps the token and its conversation;
// landing on another token still needs a full reset.
const initialHash = location.hash
window.addEventListener('hashchange', () => {
  if (standalone || location.hash === initialHash) return
  if (tokenOf(location.hash) !== tokenOf(initialHash)) location.reload()
})

const detail = (e: unknown) => (e instanceof Error && e.message) || '窗口操作失败'
const controls = 'button, a, input, select, textarea, [role="button"]'

// WebView2 may publish the initial state before React subscribes.
const isMaximized = () => nativeWindow ? document.documentElement.hasAttribute('data-qh-maximized') : !!document.fullscreenElement
function watchMaximized(onChange: () => void) {
  if (!nativeWindow) {
    document.addEventListener('fullscreenchange', onChange)
    return () => document.removeEventListener('fullscreenchange', onChange)
  }
  window.addEventListener('qh:maximized', onChange)
  return () => window.removeEventListener('qh:maximized', onChange)
}

function Desktop() {
  useEffect(markFirstPaint, [])
  const host = useHostSettings()
  const { settings, config, openSettings, closeSettings } = useSettingsPage(host.config)
  const [state, setState] = useState<'open' | 'minimized' | 'closed'>('open')
  const maximized = useSyncExternalStore(watchMaximized, isMaximized)
  const [error, setError] = useState('')
  const [exitTicket, setExitTicket] = useState<string | null>(null)
  const [deciding, setDeciding] = useState(false)
  const exitPending = useRef(false)
  const settingsSave = useRef<Promise<void> | null>(null)
  const lastSaveTicket = useRef('')
  const [leaving, setLeaving] = useState(false)
  const visible = state === 'open'
  const rail = usePanel(860)
  const [botSlot, setBotSlot] = useState<HTMLDivElement | null>(null)
  const scope = standalone ? 'settings' : 'main'

  function run(action: WindowAction, section?: Section) {
    void hostWindow(action, section).catch((e) => setError(detail(e)))
  }
  function open(section?: Section) {
    void openSettings(section).catch((e) => setError(detail(e)))
  }

  async function validateSettings() {
    const check = new CustomEvent('qh:before-settings-close', { cancelable: true, detail: { message: '' } })
    if (!window.dispatchEvent(check)) {
      throw Error(check.detail.message || '请先保存或取消正在编辑的内容。')
    }
    await flushHostSettings()
    if (settings && host.ready) await saveHostSettings()
  }

  // A main-window exit asks the settings window to validate its own drafts.
  // A regular settings close only hides the panel after the save completes.
  async function leaveSettings(ticket = '') {
    if (settingsSave.current && !ticket) return
    if (ticket && lastSaveTicket.current === ticket) return
    if (ticket) lastSaveTicket.current = ticket
    setError('')
    setLeaving(true)
    settingsSave.current ??= validateSettings()
    try {
      await settingsSave.current
      if (ticket) await exitDecision(ticket, 'saved')
      else await closeSettings()
    } catch (e) {
      setError(detail(e))
      if (ticket) await exitDecision(ticket, 'blocked').catch(() => {})
    } finally {
      settingsSave.current = null
      setLeaving(false)
    }
  }

  useNativeClose((ticket) => {
    if (standalone || ticket.startsWith('update-')) void leaveSettings(ticket)
    else if (!exitPending.current) setExitTicket(ticket)
  })

  async function finishExit(confirm: boolean) {
    if (exitTicket === null || exitPending.current) return
    exitPending.current = true
    setDeciding(true)
    try {
      if (confirm) await flushHostSettings()
      if (nativeWindow) {
        const done = await exitDecision(exitTicket, confirm ? 'confirm' : 'cancel')
        if (!done) setError('请先在设置窗口处理未保存的更改。')
      } else if (confirm) {
        setState('closed')
      }
    } catch (e) {
      setError(detail(e))
    } finally {
      setExitTicket(null)
      exitPending.current = false
      setDeciding(false)
    }
  }

  function interactive(e: MouseEvent) {
    return !!(e.target as Element).closest(controls)
  }
  function drag(e: MouseEvent) {
    if (!nativeWindow || e.button !== 0 || interactive(e)) return
    run(`${scope}.drag`)
  }
  function toggleMaximize() {
    if (nativeWindow) return run(`${scope}.maximize`)
    if (!document.fullscreenEnabled) return setError('浏览器不允许全屏，请使用系统窗口按钮。')
    const action = document.fullscreenElement ? document.exitFullscreen() : document.documentElement.requestFullscreen()
    void action.catch(() => setError('无法切换全屏，请检查浏览器权限。'))
  }
  function maximize(e: MouseEvent) {
    if (!interactive(e)) toggleMaximize()
  }
  function minimize() {
    if (nativeWindow) run(`${scope}.minimize`)
    else setState('minimized')
  }
  function close() {
    if (nativeWindow && !standalone) run('main.close')
    else if (nativeWindow || settings) void leaveSettings()
    else setExitTicket('')
  }

  return (
    <div className="flex h-dvh min-w-0 flex-col overflow-hidden" inert={leaving}>
      {visible && (
        <header
          id="titlebar"
          data-native={nativeWindow || undefined}
          className="flex h-9 shrink-0 items-center gap-1.5 bg-sidebar pl-2.5 select-none"
          onPointerDown={drag}
          onDoubleClick={maximize}
        >
          {!settings && (
            <IconButton
              id="expand"
              data-action="rail"
              label={rail.open ? '收起侧栏' : '展开侧栏'}
              aria-controls="rail"
              aria-expanded={rail.open}
              className="size-7 rounded-md hover:bg-neutral-100"
              onClick={rail.toggle}
            >
              <PanelLeft size={16} />
            </IconButton>
          )}
          {settings ? <span className="mr-auto truncate text-sm font-semibold tracking-tight">QuailHarness</span>
            : <div ref={setBotSlot} className="mr-auto flex min-w-0 items-center" />}
          {nativeWindow && !standalone && <DesktopUpdate />}
          <div role="group" aria-label="窗口控制" className="flex h-full shrink-0">
            <IconButton
              label="最小化窗口"
              className="h-full w-11 rounded-none hover:bg-neutral-100"
              onClick={minimize}
            >
              <Minus size={15} />
            </IconButton>
            <IconButton
              label={maximized ? '还原窗口' : '最大化窗口'}
              className="h-full w-11 rounded-none hover:bg-neutral-100"
              onClick={toggleMaximize}
            >
              {maximized ? <Copy size={14} /> : <Square size={13} />}
            </IconButton>
            <IconButton
              label="关闭窗口"
              className="h-full w-11 rounded-none hover:bg-red-600 hover:text-[#fff]"
              onClick={close}
            >
              <X size={15} />
            </IconButton>
          </div>
        </header>
      )}
      {!!error && (
        <div role="alert" className="flex shrink-0 items-center gap-2 bg-sidebar px-3 py-1 text-xs">
          <span className="wrap-anywhere flex-1">{error}</span>
          {settings && (
            <Button size="sm" onClick={() => void leaveSettings()}>
              重试
            </Button>
          )}
          <IconButton label="关闭提示" onClick={() => setError('')}>
            <X size={14} />
          </IconButton>
        </div>
      )}
      {!standalone && (
        <BotTitleSlot value={botSlot}>
          <HostedWorkspace visible={visible && !settings} closed={state === 'closed'} config={config} openSettings={open} rail={rail} />
        </BotTitleSlot>
      )}
      {settings && <Settings visible={visible} onBack={() => void leaveSettings()} />}
      {exitTicket !== null && (
        <Dialog
          open
          id="exitDialog"
          className="compact-dialog"
          title="退出 QuailHarness？"
          aria-describedby={nativeWindow ? 'exitReason' : undefined}
          onClose={() => void finishExit(false)}
          footer={
            <div className="flex justify-end gap-2">
              <Button id="cancelExit" variant="ghost" data-autofocus disabled={deciding} onClick={() => void finishExit(false)}>取消</Button>
              <Button id="confirmExit" variant="primary" disabled={deciding} onClick={() => void finishExit(true)}>退出</Button>
            </div>
          }
        >
          {nativeWindow && <p id="exitReason" className="text-muted">退出会中断运行中的会话和终端任务。</p>}
        </Dialog>
      )}
      {!visible && (
        <div
          className={
            state === 'minimized'
              ? 'flex h-dvh items-end bg-sidebar p-3'
              : 'grid h-dvh place-items-center bg-sidebar'
          }
        >
          <Button
            autoFocus
            variant="outline"
            className="gap-2 rounded-lg shadow-sm"
            onClick={() => setState('open')}
          >
            <AppWindow size={16} />
            {state === 'closed' ? '重新打开 QuailHarness' : settings ? '还原设置窗口' : '还原 QuailHarness'}
          </Button>
        </div>
      )}
    </div>
  )
}

const approval = standalone || hosted ? null : approvalPage()
const conflict = standalone || hosted ? null : rollbackConflictPage()

function LaunchHelp() {
  return (
    <main className="grid h-dvh place-content-center gap-2 p-6 text-center">
      <h1 className="text-lg font-semibold">QuailHarness</h1>
      <p className="text-sm text-muted">
        {standalone ? '请在 QuailHarness 侧栏打开设置。' : '请启动 QuailHarness 或打开工作台提供的链接。'}
      </p>
    </main>
  )
}

createRoot(document.getElementById('app')!).render(
  <StrictMode>
    <LazyMotion features={domAnimation}>
      <WindowScrollbars />
      {approval ?? conflict ?? (hosted ? (
        <Appearance>
          <Confirmations><Desktop /></Confirmations>
        </Appearance>
      ) : <LaunchHelp />)}
    </LazyMotion>
  </StrictMode>,
)
