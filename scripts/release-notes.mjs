import { readFileSync } from 'node:fs'

const sectionOrder = ['Breaking Changes', 'Features', 'Bug Fixes', 'Improvements', 'Engineering & Docs']

function sectionFor({ bump, type }) {
  // In qegg v0.15.0 each change's packages array holds names. Its bump is
  // the highest level requested by that record across those packages.
  if (bump === 'major') return 'Breaking Changes'
  if (type === 'feat') return 'Features'
  if (type === 'fix') return 'Bug Fixes'
  if (['perf', 'refactor', 'style', 'revert'].includes(type)) return 'Improvements'
  return 'Engineering & Docs'
}

function bullet(change) {
  const { scope, body, commit, commit_url, pull_number, pull_url, author } = change
  if (!body?.trim()) throw new Error(`Empty change description in ${change.file ?? 'release snapshot'}`)
  const label = scope?.trim()
  const refs = []
  if (commit) {
    const short = `\`${commit.slice(0, 7)}\``
    refs.push(commit_url ? `[${short}](${commit_url})` : short)
  }
  if (pull_number && pull_url) {
    refs.push(`[#${pull_number}](${pull_url})` + (author ? ` by @${author}` : ''))
  }
  const [summary, ...details] = body.trim().replaceAll('\r\n', '\n').split('\n\n')
  const prefix = label ? `**${label}**: ` : ''
  const suffix = refs.length ? ` (${refs.join(', ')})` : ''
  // Keep wrapped summaries together and indent any additional Markdown under the bullet.
  return [`- ${prefix}${summary}${suffix}`, ...details].join('\n\n').replace(/\n(?=.)/g, '\n  ')
}

// Use the pinned qegg marker. The generated Markdown drops scopes and can
// contain several records with the same squash commit.
export function formatReleaseNotes(marker, expectedTag) {
  const release = marker.releases?.[0]
  if (marker.schema_version !== 2 || marker.releases?.length !== 1 || !release || release.name ||
      release.version !== marker.version || release.tag !== 'v' + marker.version ||
      !/^v\d[\w.+-]*$/.test(release.tag) || (expectedTag && release.tag !== expectedTag)) {
    throw new Error('Expected one matching shared QuailEgg release in .quailegg/release.json')
  }
  let changes = marker.changes
  if (!changes?.length) throw new Error(`No changes for ${release.tag}`)

  // Match qegg v0.15.0 displayChanges. Stable releases include the entire series.
  if (marker.channel || release.prerelease) {
    const previous = new Set(marker.previous_changes)
    const fresh = changes.filter(change => !previous.has(change.file))
    if (fresh.length) changes = fresh
  }

  const groups = Object.groupBy(changes, sectionFor)
  const sections = []
  for (const title of sectionOrder) {
    const entries = groups[title]
    if (entries) sections.push(`## ${title}\n\n${entries.map(bullet).join('\n')}`)
  }
  if (release.previous_tag && marker.repo?.url) {
    const range = `${release.previous_tag}...${release.tag}`
    sections.push(`**Full Changelog**: [${range}](${marker.repo.url}/compare/${range})`)
  }
  return sections.join('\n\n') + '\n'
}

if (import.meta.main) {
  const marker = JSON.parse(readFileSync('.quailegg/release.json', 'utf8'))
  process.stdout.write(formatReleaseNotes(marker, process.argv[2]))
}
