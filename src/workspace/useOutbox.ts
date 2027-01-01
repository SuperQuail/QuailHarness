import { useEffect, useMemo, useRef, useState } from 'react'
import { HostError, key, reportHostError, type Activity, type Line, type Run } from './host'
import { active } from './useRun'
import { globalId } from './sessions'
import { editReferences, type FileReference } from './fileReferences'
import { activityBoundary } from './timeline'
import type { Session } from './types'
import type { Workbench } from './workbench'

type Draft = Pick<Session, 'draft' | 'attachments' | 'fileReferences'>
type Submission = Draft & { key: string; appendTo?: string; version?: number; itemID?: string }
type Pending = Submission & { runID?: string; boundary?: { seq: number; items: string[] } }
type Box = Draft & {
  pending: Pending[]
  busy?: 'send' | 'files' | 'compact' | 'control' | 'options' | 'cancel'
}
const empty: Box = { draft: '', attachments: [], pending: [] }

function restore(box: Box, inputs: Draft[]) {
  let draft = ''
  const fileReferences: FileReference[] = []
  for (const input of [...inputs, box]) {
    if (!input.draft) continue
    if (draft) draft += '\n'
    for (const ref of input.fileReferences ?? []) fileReferences.push({ ...ref, start: draft.length + ref.start })
    draft += input.draft
  }
  return {
    ...box, draft, fileReferences,
    attachments: [...inputs.flatMap(input => input.attachments), ...box.attachments],
  }
}

function displayText(input: Draft) {
  const names = input.attachments.map(file => file.name).join('、')
  return [input.draft, names && `附件 · ${names}`].filter(Boolean).join('\n')
}

// The host exposes only the UUID from the persisted workbench/<UUID> key.
// An identical prompt, an array position or a window boundary is not a receipt.
function receipts(history: Line[]) {
  return new Set(history.flatMap(line => line.role === 'user' && line.requestKey ? [line.requestKey] : []))
}

function overlay(history: Line[], pending: Pending[]) {
  if (!pending.length) return history
  const confirmed = receipts(history)
  const lines = history.slice()
  for (const input of pending) {
    if (confirmed.has(input.key)) continue
    lines.push({
      role: 'user', text: displayText(input), fileReferences: input.fileReferences, requestKey: input.key, runID: input.runID ?? input.appendTo,
      ...(input.appendTo ? { pending: input.boundary ?? { seq: -1, items: [] } } : {}),
    })
  }
  return lines
}

// All callbacks capture the submitting session, including after a navigation.
export function useOutbox(store: Workbench, id: string, history: Line[], run?: Run & { settling?: boolean; previous?: string; activity?: Activity[] }) {
  const [boxes, setBoxes] = useState<Record<string, Box>>({})
  const locks = useRef(new Set<string>())
  const retry = useRef(new Map<string, Submission>())
  useEffect(() => store.onRemove(key => {
    retry.current.delete(key)
    setBoxes(old => {
      if (!old[key]) return old
      const next = { ...old }
      delete next[key]
      return next
    })
  }), [store])
  const box = boxes[id] ?? empty
  const lines = useMemo(() => overlay(history, box.pending), [history, box.pending])
  function update(change: (value: Box) => Box) {
    setBoxes(old => ({ ...old, [id]: change(old[id] ?? empty) }))
  }
  function patch(changes: Partial<Box>) {
    update(value => ({ ...value, ...changes,
      fileReferences: changes.fileReferences ?? (changes.draft === undefined ? value.fileReferences
        : editReferences(value.draft, changes.draft, value.fileReferences)),
    }))
  }
  useEffect(() => {
    if (!box.pending.length) return
    const confirmed = receipts(history)
    if (box.pending.some(input => confirmed.has(input.key))) {
      update(value => ({ ...value, pending: value.pending.filter(input => !confirmed.has(input.key)) }))
      return
    }
    if (box.busy === 'send' || run?.settling || run?.loadFailed || run?.historyOnly) return
    const belongs = (input: Pending) => (input.runID ?? input.appendTo) === run?.runID
    if (run && !active(run) && box.pending.some(belongs)) {
      // Only unrecorded inputs are restored on failure; committed appends
      // matched by requestKey stay in history and are never restored twice.
      // A truncated tail cannot prove an accepted input was never recorded.
      const unrecorded = run.previous ? [] : box.pending.filter(belongs)
      const restoreInput = unrecorded.length > 0 && /^(Failed|Unknown)$/i.test(run.state)
      update(value => ({
        ...(restoreInput ? restore(value, unrecorded) : value),
        pending: value.pending.filter(input => !belongs(input)),
      }))
    }
  }, [id, history, run?.runID, run?.state, run?.settling, run?.previous, run?.loadFailed, run?.historyOnly, box.pending, box.busy])

  async function perform(busy: NonNullable<Box['busy']>, task: () => Promise<void>) {
    if (locks.current.has(id)) return
    locks.current.add(id)
    patch({ busy })
    try {
      await task()
    } catch (error) {
      reportHostError(error)
    } finally {
      locks.current.delete(id)
      patch({ busy: undefined })
    }
  }
  function submit(
    draft: string, item: { id: string; version: number } | undefined,
    send: (input: Submission) => Promise<{ runID?: string }>,
  ) {
    const appendTo = active(run) ? run?.runID : undefined
    const { attachments, fileReferences } = box
    const previous = retry.current.get(id)
    const same = previous && previous.draft === draft && previous.itemID === item?.id && previous.appendTo === appendTo
      && (previous.fileReferences?.length ?? 0) === (fileReferences?.length ?? 0)
      && (fileReferences ?? []).every((ref, i) => ref.path === previous.fileReferences?.[i]?.path && ref.start === previous.fileReferences[i].start)
      && previous.attachments.length === attachments.length && attachments.every((file, i) => file === previous.attachments[i])
    const appendRun = appendTo ?? run?.runID
    const input: Pending = {
      draft, attachments, fileReferences, appendTo, key: same ? previous.key : key(),
      version: same ? previous.version : item?.version ?? run?.version, itemID: item?.id,
      ...(appendTo && appendRun ? { runID: appendTo, boundary: activityBoundary(run?.activity, appendRun) } : {}),
    }
    function amend(changes: Partial<Pending>) {
      update(value => ({ ...value, pending: value.pending.map(p => p.key === input.key ? { ...p, ...changes } : p) }))
    }
    return perform('send', async () => {
      retry.current.set(id, input)
      update(value => ({ ...value, ...(value.draft === draft ? { draft: '', fileReferences: undefined } : {}),
        attachments: [], pending: [...value.pending, input] }))
      try {
        const result = await send(input)
        amend(result)
        retry.current.delete(id)
      } catch (error) {
        // After a version rejection the next explicit send must target the
        // refreshed run. A transport error can still mean a committed edit.
        if (input.appendTo && error instanceof HostError && error.status === 409) retry.current.delete(id)
        update(value => {
          if (!value.pending.some(p => p.key === input.key)) return value
          const next = { ...value, pending: value.pending.filter(p => p.key !== input.key) }
          return restore(next, [input])
        })
        throw error
      }
    })
  }
  function clearDraft(text: string) {
    update(value => value.draft === text ? { ...value, draft: '', fileReferences: undefined } : value)
  }
  function restoreBot(text: string) {
    setBoxes(old => {
      const value = old[globalId] ?? empty
      return { ...old, [globalId]: { ...value, draft: [text, value.draft].filter(Boolean).join('\n') } }
    })
  }
  return {
    ...box, lines, patch, perform, submit, restoreBot, clearDraft,
    editDraft: (edit: (draft: string) => string) => update(value => {
      const draft = edit(value.draft)
      return { ...value, draft, fileReferences: editReferences(value.draft, draft, value.fileReferences) }
    }),
    attach: (files: Draft['attachments']) => update(value => ({ ...value, attachments: [...value.attachments, ...files] })),
  }
}
