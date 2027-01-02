import type { Activity, Line } from './host'

// Identity of an unsequenced preview/item across snapshot refreshes. Matches
// reconcileActivity's [runID, turnID, kind] identity for reasoning/text previews.
export function activityKey(a: Activity) {
  return a.kind === 'tool' ? `tool:${a.id}` : JSON.stringify([a.runID, a.kind, a.turnID || a.id])
}

// Snapshot of activity already visible when the user submits an append. Items
// with persistent seq are bounded by max seq; stream-only previews have no seq
// and are tracked by key so later previews land after the pending user row.
export function activityBoundary(activity: Activity[] | undefined, runID: string) {
  let seq = -1
  const items: string[] = []
  for (const a of activity ?? []) {
    if (a.runID !== runID || a.kind === 'task') continue
    if (typeof a.seq === 'number') {
      if (a.seq > seq) seq = a.seq
    } else {
      items.push(activityKey(a))
    }
  }
  return { seq, items }
}

function anchorBeforeItem(line: Line, item: Activity, seen?: Set<string>) {
  if (typeof item.seq === 'number') {
    if (typeof line.seq === 'number') return line.seq <= item.seq
    if (line.pending) return item.seq > line.pending.seq
    return true
  }
  if (line.pending) return !seen!.has(activityKey(item))
  return true
}

// Partition one run's activity into segments that follow each user utterance in
// userIdxs (lines order). Segment k renders after userIdxs[k]; items in segment k
// precede userIdxs[k + 1] (which is rendered as the next user row).
export function splitRunSegments(lines: Line[], userIdxs: number[], items: Activity[]) {
  const segments: Activity[][] = userIdxs.map(() => [])
  if (!userIdxs.length) return segments
  const seen = userIdxs.map(i => lines[i].pending ? new Set(lines[i].pending!.items) : undefined)
  for (const item of items) {
    let segment = 0
    for (let u = 0; u < userIdxs.length; u++) {
      if (anchorBeforeItem(lines[userIdxs[u]], item, seen[u])) segment = u
    }
    segments[segment].push(item)
  }
  return segments
}

export function userRowKey(line: Line, runID: string, index: number) {
  if (line.lineID) return line.lineID
  if (line.requestKey) return `u:req:${line.requestKey}`
  if (typeof line.seq === 'number') return `u:seq:${runID}:${line.seq}`
  return `u:line:${runID}:${index}`
}

export function segmentRowKey(line: Line, runID: string, index: number) {
  return `activity:${userRowKey(line, runID, index)}`
}
