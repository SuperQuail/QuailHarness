import { useEffect, useEffectEvent, useState } from 'react'
import { defaults, publicConfig, type PublicConfig, type Section } from './preferences'
import { call, hosted, hostRoute, routeOf, token } from '../workspace/host'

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
const nativeMain = hosted && hostRoute === 'native'
const nativeSettings = hosted && (hostRoute === 'native-settings' || hostRoute.startsWith('native-settings/'))

export const standalone = page === 'settings' || nativeSettings
/** Native windows are minimized, dragged and closed by the host instead of by page state. */
export const nativeWindow = nativeMain || nativeSettings

// The settings window keeps its section in the fragment, so a refresh restores both token and section.
export const settingsPrefix = `#workbench/${token}/${nativeWindow ? 'native-settings' : 'settings'}/`
const mainPrefix = `#workbench/${token}`

const sections: Section[] = ['general', 'context', 'voice', 'model', 'agent', 'environment']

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
  const route = routeOf(location.hash)
  return route === 'settings' || route.startsWith('settings/')
}

export function useSettingsPage(live?: PublicConfig | null) {
  const [settings, setSettings] = useState(inSettings)

  useEffect(() => {
    const navigate = () => setSettings(inSettings())
    window.addEventListener('popstate', navigate)
    window.addEventListener('hashchange', navigate)
    return () => {
      window.removeEventListener('popstate', navigate)
      window.removeEventListener('hashchange', navigate)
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
    if (standalone) return location.replace('./index.html' + mainPrefix)
    if (history.state?.fromApp) {
      history.back()
      setSettings(false)
      return
    }
    history.replaceState(null, '', mainPrefix)
    setSettings(false)
  }

  return {
    settings,
    config: live ?? unconfigured,
    openSettings,
    closeSettings,
  }
}
