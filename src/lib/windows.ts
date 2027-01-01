import { useCallback, useEffect, useEffectEvent, useState } from 'react'
import { defaults, keys, publicConfig, readConfig, type PublicConfig, type Section } from './preferences'
import { call, hostRoute, routeOf, token } from '../workspace/host'

export type OpenSettings = (section?: Section) => void
export type WindowAction =
  | 'settings.open'
  | 'settings.close'
  | 'settings.minimize'
  | 'settings.maximize'
  | 'settings.drag'
  | 'main.close'
  | 'main.minimize'
  | 'main.maximize'
  | 'main.drag'

const page = document.getElementById('app')?.dataset.window
const workbench = /^#workbench(?:\/|$)/.test(location.hash)
const nativeMain = workbench && hostRoute === 'native'
const nativeSettings = workbench && (hostRoute === 'native-settings' || hostRoute.startsWith('native-settings/'))

/** Only the native settings window and the settings.html preview render settings alone. */
export const standalone = page === 'settings' || nativeSettings
/** Every workbench fragment is served by the Go host, which owns the bearer token and the window. */
export const hosted = workbench
/** Native windows are minimized, dragged and closed by the host instead of by page state. */
export const nativeWindow = nativeMain || nativeSettings

// The settings window keeps its section in the fragment, so a refresh restores both token and section.
export const settingsPrefix = page === 'settings' ? '#' : !workbench ? '#settings/' : `#workbench/${token}/${nativeWindow ? 'native-settings' : 'settings'}/`
const mainPrefix = `#workbench/${token}`

const sections: Section[] = ['general', 'context', 'voice', 'model', 'agent', 'environment', 'platform']

/** Host settings are the only source of truth once a host serves the page. */
const unconfigured = publicConfig({ ...defaults, models: [], defaultModel: '' })

export async function hostWindow(action: WindowAction, section?: Section) {
  await call('window', section ? { action, section } : { action })
}

export async function exitDecision(key: string, decision: 'confirm' | 'cancel' | 'saved' | 'blocked') {
  const result = await call<{ ok: boolean }>('windowDecision', { key, decision })
  return result.ok
}

// Native close requests can arrive while React is mounting. Read the last
// request once, including an empty ticket for an ordinary settings close.
export function useNativeClose(handler: (ticket: string) => void) {
  const onClose = useEffectEvent(handler)
  useEffect(() => {
    if (!nativeWindow) return
    function receive() {
      const ticket = document.documentElement.getAttribute('data-qh-close')
      if (ticket === null) return
      document.documentElement.removeAttribute('data-qh-close')
      if (nativeSettings || ticket) onClose(ticket)
    }
    window.addEventListener('qh:close', receive)
    receive()
    return () => window.removeEventListener('qh:close', receive)
  }, [])
}

// The route changes with every fragment navigation, so read it again instead of caching it.
function inSettings() {
  if (standalone) return true
  const route = hosted ? routeOf(location.hash) : ''
  return hosted ? route === 'settings' || route.startsWith('settings/') : location.hash.startsWith(settingsPrefix)
}

export function useSettingsPage(live?: PublicConfig | null) {
  const [local, setLocal] = useState<PublicConfig>(() => (hosted ? unconfigured : readConfig()))
  const [pushed, setPushed] = useState<PublicConfig | null>(null)
  const [settings, setSettings] = useState(inSettings)

  // A host change wins over the last value pushed by the settings page.
  useEffect(() => setPushed(null), [live])

  useEffect(() => {
    const navigate = () => setSettings(inSettings())
    function sync(e: StorageEvent) {
      if (e.key === keys.public) setLocal(readConfig())
    }
    window.addEventListener('popstate', navigate)
    window.addEventListener('hashchange', navigate)
    window.addEventListener('storage', sync)
    return () => {
      window.removeEventListener('popstate', navigate)
      window.removeEventListener('hashchange', navigate)
      window.removeEventListener('storage', sync)
    }
  }, [])

  // Reopening the settings window focuses it and asks it to show the requested section.
  useEffect(() => {
    if (!nativeSettings) return
    function show(e: Event) {
      const section = (e as CustomEvent<string>).detail
      if (!sections.includes(section as Section)) return
      location.hash = settingsPrefix + section
    }
    window.addEventListener('qh:section', show)
    return () => window.removeEventListener('qh:section', show)
  }, [])

  const openSettings = async (section: Section = 'general') => {
    if (standalone) return
    if (nativeWindow) return hostWindow('settings.open', section)
    history.pushState({ fromApp: true }, '', settingsPrefix + section)
    setSettings(true)
  }

  const closeSettings = async () => {
    if (nativeSettings) return hostWindow('settings.close')
    if (standalone) return location.replace('./index.html')
    if (history.state?.fromApp) {
      history.back()
      setSettings(false)
      return
    }
    history.replaceState(null, '', hosted ? mainPrefix : location.pathname + location.search)
    setSettings(false)
  }

  const setConfig = useCallback((next: PublicConfig) => {
    if (hosted) setPushed(next)
    else setLocal(next)
  }, [])

  return {
    settings,
    config: hosted ? (pushed ?? live ?? unconfigured) : local,
    setConfig,
    openSettings,
    closeSettings,
  }
}
