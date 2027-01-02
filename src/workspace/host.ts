import type { Mode, Permission } from '../lib/preferences'

// The token is only ever the second fragment segment: #workbench/<token>,
// #workbench/<token>/native, #workbench/<token>/settings/<section>. Never log or send it elsewhere.
const page = /^#workbench(?:\/([^/?#]*))?(?:\/([^?#]*))?/.exec(location.hash)
export const hosted = /^https?:$/.test(location.protocol) && /^#workbench(?:\/|$)/.test(location.hash)
export const token = page?.[1] ?? ''
/** Route below the token, such as native, native-settings/model or settings/model. */
export const hostRoute = page?.[2] ?? ''
export const tokenOf = (hash: string) => /^#workbench\/([^/?#]*)/.exec(hash)?.[1] ?? ''
export const routeOf = (hash: string) => /^#workbench(?:\/[^/?#]*)?\/([^?#]*)/.exec(hash)?.[1] ?? ''

export type Target = { workspaceID: string; sessionID: string }
export type SSHState = 'unconnected' | 'connecting' | 'ready' | 'disconnected' | 'conflict' | 'pending'
export type SSHStop = 'none' | 'requested' | 'confirmed' | 'unknown'
export type SSHAccess = 'read' | 'write'
export type Space = {
  id: string; projectID: string; name: string; root: string; host: string; nodeID: string; repositoryID: string; version: number
  unavailable?: boolean | string
  sshState?: SSHState; sshEpoch?: number; sshAccess?: SSHAccess; sshInFlight?: number; sshStop?: SSHStop; sshSandbox?: boolean
}
export type MessageImage = { messageID: string; partIndex: number; name: string }
export type ImageFile = { name: string; mime: string; data: string }
export type Line = {
  lineID?: string
  role: string; text: string; reasoningSummary?: string; reasoningKind?: string; live?: boolean; runID?: string; turnID?: string; itemIDs?: string[]; images?: MessageImage[]
  fileReferences?: import('./fileReferences').FileReference[]
  seq?: number; requestKey?: string
  // Local-only boundary for an unconfirmed appended input: visible activity seq and no-seq item keys.
  pending?: { seq: number; items: string[] }
}
export type Run = {
  runID: string; version: number; state: string; waitReason?: string; cursor?: number
  historyOnly?: boolean; loadFailed?: boolean; childConversation?: boolean
}
// These revisions are independent of both the run control version and event seq.
export type ContextUsage = {
  version: number; requestID: string; turnID: string; modelID: string
  usedTokens: number; window: number; reserve: number; soft: number; hard: number
  source: 'estimate' | 'calibrated' | 'upper_bound' | 'measured'; compacting: boolean
}
export type TodoPlan = {
  version: number; items: { id: string; text: string; status: 'pending' | 'in_progress' | 'completed' }[]
}
export type RunEvent = {
  kind: string; seq: number; persistent: boolean; runID: string; taskID: string; turnID: string; version: number
  data: unknown
}
export type AgentLine = {
  id: string; seq: number; text: string; reasoningKind?: string; turnID?: string
  sender: 'user' | 'parent' | 'child' | 'result' | 'failure' | 'summary' | 'text'
}
export type Activity = {
  id: string; runID: string; taskID?: string; turnID?: string; kind: 'tool' | 'summary' | 'text' | 'task' | 'exchange'
  direction?: 'delegate' | 'parent' | 'child' | 'result' | 'failure' | 'progress'
  agent?: {
    parentID: string; version: number; started?: string; calls?: number; note?: string; lastSeq?: number; messages?: AgentLine[]
    canContinue?: boolean; sessionVersion?: number
  }
  name?: string; state?: string; error?: string; summary?: string; reasoningKind?: string; jobID?: string; exitCode?: number
  summaryTruncated?: boolean; reasoningPreview?: boolean; previewFrom?: number; seq?: number
  checkpoint_error?: string; checkpoint_skipped?: number; checkpoint_disabled?: boolean
  sandbox_hint?: boolean
  parallelGroup?: string; untrackedService?: boolean
  args?: unknown; result?: unknown; truncated?: boolean
}
export type AgentTask = Activity & { taskID: string; agent: NonNullable<Activity['agent']> }
export function isAgentTask(item: Activity): item is AgentTask {
  return item.kind === 'task' && !!item.agent && !!item.taskID
}
export function agentActive(item: AgentTask) {
  return item.state === 'Running' || item.state === 'CancelRequested'
}
export type Approval = {
  externalRead?: boolean; expiresAt?: string
  version: number; applicant?: string; node?: string; root?: string; purpose: string; risk?: string
  command?: string; args?: string; paths?: string[]; diff?: string; recipient?: string; escalated?: boolean
}
export type Item = Target & Run & { id: string; title: string; owner: string; taskID: string }
export type HostSession = Run & {
  id: string; workspaceID: string; title: string; model: string; verified: boolean
  modelID?: string; reasoningEffort?: string; permission?: Permission; mode?: Mode; sessionVersion?: number; tokens?: number
}
export type BotTurn = Run & { input: string; inputs?: string[]; text?: string; reasoningSummary?: string; reasoningKind?: string }
export type Bootstrap = {
  revision: number
  directoryPicker?: boolean
  sshEnabled?: boolean
  sshConfigurable?: boolean
  sshBundled?: boolean
  cloneEnabled?: boolean
  projects: { id: string; name: string; defaultWorkspaceID: string; version: number }[]
  workspaces: Space[]
  model: string
}
export type SessionPage = { sessions: HostSession[]; next?: string; total?: number }
export type SearchPage = SessionPage & { partial?: boolean }
export type BotSnapshot = { items: Item[]; botMessages: Line[]; botRun?: BotTurn; next?: string; completed?: boolean }
export type SessionList = SessionPage & { loaded: boolean; loading?: boolean; error?: string; retryMore?: boolean }
// A UI projection only. Catalog, history and Bot ownership have separate read boundaries.
export type State = Bootstrap & {
  lists: ReadonlyMap<string, SessionList>
  sessions: HostSession[]
  items: Item[]
}
export const address = (w: Space) => `${w.host ? `SSH ${w.host}` : '本机'} · ${w.root}`
export const targetKey = (t: Target) => JSON.stringify([t.workspaceID, t.sessionID])
export const key = () => crypto.randomUUID()

// A rejected operation and a lost receipt require different retry keys.
export class HostError extends Error {
  readonly status: number
  constructor(message: string, status: number) {
    super(message)
    this.status = status
  }
}

export function reportHostError(error: unknown) {
  // Keep request bodies and host messages out of the console.
  if (import.meta.env.DEV) console.warn('工作台请求失败', error instanceof HostError ? error.status : 'local')
}

export async function post(op: string, fields: object, signal?: AbortSignal) {
  if (!token) throw Error('缺少工作台令牌')
  const response = await fetch('/api/workbench', {
    method: 'POST', mode: 'same-origin', redirect: 'error', signal,
    headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
    body: JSON.stringify({ op, ...fields }),
  })
  if (!response.ok) {
    const body = await response.json().catch(() => null)
    throw new HostError(body?.error || `工作台请求失败 (${response.status})`, response.status)
  }
  return response
}

// A record can straddle UTF-8 chunks, and the last line need not end in a newline.
export async function* records<T>(response: Response): AsyncGenerator<T> {
  if (!response.body) throw Error('响应流不可用')
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
  let buffer = ''
  try {
    for (;;) {
      const { value, done } = await reader.read()
      const lines = (buffer + (value ?? '')).split('\n')
      buffer = done ? '' : lines.pop()!
      for (const line of lines) {
        if (!line.trim()) continue
        const event = JSON.parse(line)
        if (event.error) throw Error(event.error)
        yield event
      }
      if (done) return
    }
  } finally {
    await reader.cancel().catch(() => {})
  }
}

export async function call<T = unknown>(op: string, fields: object = {}, signal?: AbortSignal): Promise<T> {
  const result = await (await post(op, fields, signal)).json()
  if (result?.error) throw Error(result.error)
  return result
}
