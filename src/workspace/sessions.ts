import type { Mode, Permission, PublicConfig } from '../lib/preferences'
import { uid } from '../lib/storage'
import { PROJECTS } from './examples'
import type { Message, Part, Session, Step } from './types'

export const globalId = 'global'
export const botName = 'Quail Bot'
export function titleOf(text: string) {
  const single = text.replace(/\s+/g, ' ').trim()
  return single.length > 16 ? single.slice(0, 16) + '…' : single
}
export function message(role: Message['role'], parts: Part[]): Message {
  return {
    role,
    parts,
    time: new Date().toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false }),
  }
}
export function newSession(
  project: string,
  config: PublicConfig,
  mode: Mode = config.mode,
  permission: Permission = config.permission,
): Session {
  return {
    id: uid(),
    project,
    title: '新会话',
    tokens: 0,
    messages: [],
    tasks: [],
    model: config.defaultModel,
    reasoningEffort: config.reasoningEffort ?? '',
    permission,
    mode,
    attachments: [],
    draft: '',
  }
}
export function initialSessions(config: PublicConfig): Session[] {
  const demo = PROJECTS.flatMap((p) =>
    p.sessions.map((s) => ({
      ...newSession(p.id, config, '独立会话'),
      ...s,
    })),
  )
  const bot = { ...newSession('', config, '独立会话', '工作区只读'), id: globalId, title: botName }
  return [...demo, bot]
}
function stepText(step: Step) {
  switch (step.icon) {
    case 'search':
      return [
        step.query,
        ...step.results.map(({ path, matches }) =>
          matches.map(([line, source]) => path + ':' + line + ' ' + source).join(' '),
        ),
      ].join(' ')
    case 'directory':
      return step.paths.join(' ')
    case 'edit':
      return step.path + ' ' + step.lines.map(([, line]) => line).join(' ')
    case 'file':
      return step.path + ' ' + step.lines.join(' ')
    case 'terminal':
      return step.command + ' ' + step.output
  }
}
export function matches(session: Session, query: string) {
  const q = query.trim().toLowerCase()
  if (!q || session.title.toLowerCase().includes(q)) return true
  return session.messages.some((m) =>
    m.parts.some((part) => {
      if (part.t === 'activity') return part.items.some(a => [a.name, a.summary].join(' ').toLowerCase().includes(q))
      if (part.t === 'images') return part.images.some(image => image.name.toLowerCase().includes(q))
      const text =
        part.t === 'steps'
          ? part.items.map((i) => [i.label, i.meta, stepText(i)].join(' ')).join(' ')
          : part.t === 'ul'
            ? part.items.join(' ')
            : part.t === 'dispatch'
              ? part.name
              : part.text
      return text.toLowerCase().includes(q)
    }),
  )
}
