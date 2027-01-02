import { call, type Activity, type ContextUsage, type HostSession, type Line, type Run, type Target, type TodoPlan } from './host'

type RunData = { contextUsage?: ContextUsage | null; todoPlan?: TodoPlan | null }
export type History = Run & RunData & {
  taskID?: string
  session?: HostSession; messages: Line[]; cursor: number; approvalID?: string; activity?: Activity[]; failureReason?: string
  previous?: string; latest?: boolean
}
export type WindowState = Pick<History, 'messages' | 'activity' | 'previous'> & {
  // A jump of more than one page leaves an unread interval before this row.
  // Fill it first without discarding rows the reader already has on screen.
  gap?: string
}

export const counter = (n: number) => Number.isSafeInteger(n) && n >= 0

export function isUsage(value: unknown): value is ContextUsage {
  const u = value as ContextUsage | null
  return !!u && counter(u.version) && typeof u.requestID === 'string' && typeof u.turnID === 'string' &&
    typeof u.modelID === 'string' && typeof u.compacting === 'boolean' &&
    [u.usedTokens, u.window, u.reserve, u.soft, u.hard].every(counter) &&
    ['estimate', 'calibrated', 'upper_bound', 'measured'].includes(u.source)
}

export function isPlan(value: unknown): value is TodoPlan {
  const p = value as TodoPlan | null
  return !!p && counter(p.version) && Array.isArray(p.items) && p.items.every(item =>
    item && typeof item.id === 'string' && typeof item.text === 'string' &&
    ['pending', 'in_progress', 'completed'].includes(item.status))
}

// A delayed head may still contain the transcript we need. Merge each
// revision separately. Only a caught-up snapshot can clear a missing value.
export function mergeRunData(prior: History | undefined, page: History): RunData {
  function choose<T extends { version: number }>(old: T | null | undefined, next: T | null | undefined) {
    if (!next) return prior && prior.cursor > page.cursor ? old : null
    return old && old.version >= next.version ? old : next
  }
  return { contextUsage: choose(prior?.contextUsage, page.contextUsage), todoPlan: choose(prior?.todoPlan, page.todoPlan) }
}

export async function readHistory(target: Target, signal: AbortSignal, before?: string) {
  const page = await call<History>('messages', { ...target, limit: 100, before }, signal)
  if (page.loadFailed) return page
  if (page.session && (page.session.id !== target.sessionID || page.session.workspaceID !== target.workspaceID)) {
    throw Error('会话摘要与所选目标不匹配')
  }
  if (page.latest !== !before || !Array.isArray(page.messages) ||
      page.messages.some(line => typeof line.lineID !== 'string' || !line.lineID) ||
      (page.previous != null && typeof page.previous !== 'string') || (before && page.previous === before)) {
    throw Error('消息窗口响应不完整')
  }
  if (before || page.historyOnly || page.session?.historyOnly || !page.session?.verified) {
    return { ...page, historyOnly: page.historyOnly || page.session?.historyOnly, runID: '', state: '', version: 0, cursor: 0,
      taskID: undefined, contextUsage: null, todoPlan: null, approvalID: undefined, waitReason: undefined }
  }
  if (page.session.runID !== page.runID || !counter(page.cursor) || !counter(page.version) ||
      (page.runID && (typeof page.taskID !== 'string' || !page.taskID)) ||
      (page.contextUsage != null && !isUsage(page.contextUsage)) || (page.todoPlan != null && !isPlan(page.todoPlan))) {
    throw Error('运行快照与会话不匹配')
  }
  if (!page.runID) return { ...page, taskID: undefined, contextUsage: null, todoPlan: null }
  return page
}

// Only persisted identifiers cross page boundaries. Tool snapshots may change
// state, and repeated prompts or several items from one turn are all distinct.
function mergeActivity(older: Activity[] = [], newer: Activity[] = []) {
  const items = new Map<string, Activity>()
  for (const item of [...older, ...newer]) {
    const identity = item.seq != null && item.seq > 0 ? item.seq : item.id || item.turnID
    items.set(JSON.stringify([item.runID, item.kind, identity]), item)
  }
  return [...items.values()]
}

function unique(lines: Line[]) {
  return [...new Map(lines.map(line => [line.lineID, line])).values()]
}

// A fresh suffix replaces its entire overlap, including failure notices the
// host has since withdrawn. Only the newly fetched suffix owns live controls.
export function mergeLatest(old: WindowState | undefined, page: History): WindowState {
  const messages = unique(page.messages)
  if (!old?.messages.length || !page.previous) {
    return { messages, activity: mergeActivity([], page.activity), previous: page.previous }
  }
  const ids = new Set(messages.map(line => line.lineID))
  const start = old.messages.findIndex(line => ids.has(line.lineID))
  const prefix = start < 0 ? old.messages : old.messages.slice(0, start)
  const retained = new Set(prefix.map(line => line.runID).filter(Boolean))
  const gap = start < 0 ? messages[0]?.lineID : old.gap && (ids.has(old.gap) || prefix.some(line => line.lineID === old.gap))
    ? old.gap : undefined
  return {
    messages: [...prefix, ...messages],
    activity: mergeActivity(old.activity?.filter(a => retained.has(a.runID) && !a.reasoningPreview && a.previewFrom === undefined), page.activity),
    previous: start < 0 ? page.previous : old.previous,
    gap,
  }
}

// A previous page can update neither the active run nor the session summary.
// Preserve the more recent copy when both windows contain the boundary row.
export function mergeEarlier(current: WindowState, page: History): WindowState {
  const split = current.gap ? current.messages.findIndex(line => line.lineID === current.gap) : 0
  const prefix = split > 0 ? current.messages.slice(0, split) : []
  const suffix = current.messages.slice(prefix.length)
  const ids = new Set(page.messages.map(line => line.lineID))
  const overlap = prefix.findIndex(line => ids.has(line.lineID))
  const kept = overlap < 0 ? prefix : prefix.slice(0, overlap)
  return {
    messages: unique([...kept, ...page.messages, ...suffix]),
    activity: mergeActivity(page.activity, current.activity),
    previous: page.previous,
    gap: kept.length && page.previous ? page.messages[0]?.lineID : undefined,
  }
}
