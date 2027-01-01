import { useState, createContext, useContext, useEffect, useMemo, type ReactNode } from 'react'
import {
  ThemeProvider,
  Select,
  SettingRow,
  Input,
  type Density,
  type ThemeMode,
  type Tokens,
} from '@quail/ui'
import { useHostAppearance, type HostAppearance } from './lib/hostSettings'

const key = ['quail', 'appearance', 'v1'].join('.')
type Settings = HostAppearance
const defaults: Settings = { mode: 'light', density: 'standard', accent: '#3756b9', radius: 6 }
const modes = [
  { value: 'light', label: '浅色' },
  { value: 'dark', label: '深色' },
  { value: 'system', label: '跟随系统' },
  { value: 'custom', label: '自定义' },
]
const densities = [
  { value: 'compact', label: '紧凑' },
  { value: 'standard', label: '标准' },
  { value: 'comfortable', label: '宽松' },
]
function read(): Settings {
  try {
    const s = JSON.parse(localStorage.getItem(key) ?? 'null')
    if (
      s &&
      ['light', 'dark', 'system', 'custom'].includes(s.mode) &&
      ['standard', 'compact', 'comfortable'].includes(s.density) &&
      /^#[0-9a-f]{6}$/i.test(s.accent) &&
      Number.isInteger(s.radius) &&
      s.radius >= 0 &&
      s.radius <= 16
    )
      return s
  } catch {
    /* Storage may be unavailable in a local preview. */
  }
  return defaults
}
const Context = createContext<{ value: Settings; change: (next: Partial<Settings>) => void }>({
  value: defaults,
  change: () => {},
})
export function useAppearance() {
  return useContext(Context)
}
export function Appearance({ children }: { children: ReactNode }) {
  // With a host the document owns the appearance and every window sees the
  // same change; the prototype pages keep their local copy.
  const host = useHostAppearance()
  const [local, setLocal] = useState(read)
  useEffect(() => {
    function sync(e: StorageEvent) {
      if (e.key === key || e.key === null) setLocal(read())
    }
    window.addEventListener('storage', sync)
    return () => window.removeEventListener('storage', sync)
  }, [])
  const value = host.hosted ? (host.value ?? defaults) : local
  const ctx = useMemo(
    () => ({
      value,
      change: (part: Partial<Settings>) => {
        if (host.hosted) {
          host.change(part)
          return
        }
        const next = { ...local, ...part }
        setLocal(next)
        try {
          localStorage.setItem(key, JSON.stringify(next))
        } catch {
          /* Keep this window usable. */
        }
      },
    }),
    [host, local, value],
  )
  const tokens: Tokens =
    value.mode === 'custom'
      ? {
          '--q-accent': value.accent,
          '--q-on-accent': contrast(value.accent),
          '--q-radius': value.radius + 'px',
          '--q-panel-radius': value.radius * 2 + 'px',
        }
      : {}
  return (
    <Context.Provider value={ctx}>
      <ThemeProvider mode={value.mode} density={value.density} tokens={tokens}>
        {children}
      </ThemeProvider>
    </Context.Provider>
  )
}
function contrast(color: string) {
  const [r, g, b] = [1, 3, 5]
    .map((i) => parseInt(color.slice(i, i + 2), 16) / 255)
    .map((v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4))
  return 0.2126 * r + 0.7152 * g + 0.0722 * b > 0.179 ? '#000000' : '#ffffff'
}
export function AppearanceFields() {
  const { value, change } = useAppearance()
  return (
    <>
      <SettingRow label="外观" htmlFor="appearance">
        <Select
          className="w-[min(52%,280px)]"
          id="appearance"
          label="外观"
          value={value.mode}
          options={modes}
          onValueChange={(mode) => change({ mode: mode as ThemeMode })}
        />
      </SettingRow>
      {value.mode === 'custom' && (
        <>
          <SettingRow label="强调色" htmlFor="accent">
            <Input
              type="color"
              className="w-16 p-1"
              id="accent"
              value={value.accent}
              onChange={(e) => change({ accent: e.target.value })}
            />
          </SettingRow>
          <SettingRow label="控件圆角" htmlFor="radius">
            <div className="flex items-center gap-3">
              <Input
                type="range"
                id="radius"
                className="w-28 p-0"
                min={0}
                max={16}
                value={value.radius}
                onChange={(e) => change({ radius: e.target.valueAsNumber })}
              />
              {value.radius} px
            </div>
          </SettingRow>
        </>
      )}
      <SettingRow label="界面密度" htmlFor="density">
        <Select
          id="density"
          label="界面密度"
          className="w-[min(52%,280px)]"
          value={value.density}
          options={densities}
          onValueChange={(density) => change({ density: density as Density })}
        />
      </SettingRow>
    </>
  )
}
