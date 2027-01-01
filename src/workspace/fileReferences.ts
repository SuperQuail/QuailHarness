// Offsets use the same UTF-16 units as selectionStart and String.slice.
export type FileReference = { start: number; path: string }
export const fileToken = (path: string) => '@' + (/[ "]/.test(path) ? JSON.stringify(path) : path)
export const fileEnd = (ref: FileReference) => ref.start + fileToken(ref.path).length

// Only an explicit selection makes a tag. Edits in the middle of one turn it
// back into ordinary text. Pasting an identical path never creates a new tag.
export function editReferences(before: string, after: string, refs?: FileReference[], caret?: number) {
  if (!refs?.length || before === after) return refs
  const delta = after.length - before.length
  let start = 0
  const limit = Math.min(before.length, after.length, caret ?? after.length)
  while (start < limit && before[start] === after[start]) start++
  let end = before.length
  const floor = Math.max(start, start - delta, (caret ?? 0) - delta)
  while (end > floor && before[end - 1] === after[end - 1 + delta]) end--
  return refs.flatMap(ref => {
    if (fileEnd(ref) <= start) return [ref]
    if (ref.start >= end) return [{ ...ref, start: ref.start + delta }]
    return []
  })
}

export function referenceQuery(text: string, caret: number, refs?: FileReference[]) {
  const start = text.lastIndexOf('@', caret - 1)
  if (start < 0 || start >= caret || caret - start > 257) return
  // Permit Chinese prose immediately before @, but not email addresses, URLs
  // or a second @ inside an already selected path.
  if (start && /[\w.+%/@\\-]/.test(text[start - 1])) return
  if (refs?.some(ref => start >= ref.start && start < fileEnd(ref))) return
  const raw = text.slice(start + 1, caret)
  const quoted = raw.startsWith('"')
  const query = quoted ? raw.slice(1) : raw
  if (/[\r\n"@，。！？；：、]/.test(query) || (!quoted && /\s/.test(query))) return
  return { start, end: caret, query }
}
