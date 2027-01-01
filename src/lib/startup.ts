import { call, hostRoute, token } from '../workspace/host'
import { hosted, standalone } from './windows'

const marks = ['first_paint', 'composer_ready', 'sidebar_ready', 'settings_ready', 'bot_ready', 'interactive'] as const
type Milestone = typeof marks[number]
const sent = new Set<Milestone>()
const enabled = hosted && !standalone && !!token && (!hostRoute || hostRoute === 'native') &&
  /^https?:$/.test(location.protocol) && ['127.0.0.1', '[::1]', 'localhost'].includes(location.hostname) &&
  document.documentElement.getAttribute('data-qh-startup-trace') === '1'

export const tracingStartup = () => enabled && sent.size < marks.length

// No timestamps, identifiers or user input cross the tracing boundary.
export function startupMark(name: Milestone) {
  if (!enabled || !marks.includes(name) || sent.has(name)) return
  sent.add(name)
  void call('startupMark', { name }).catch(() => {})
}

export function markFirstPaint() {
  if (!enabled) return
  // The second frame follows a paint opportunity for the mounted window.
  let frame = requestAnimationFrame(() => {
    frame = requestAnimationFrame(() => startupMark('first_paint'))
  })
  return () => cancelAnimationFrame(frame)
}
