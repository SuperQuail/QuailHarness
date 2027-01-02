import assert from 'node:assert/strict'
import test from 'node:test'
import { formatReleaseNotes } from '../scripts/release-notes.mjs'

const url = 'https://github.com/SuperQuail/QuailHarness'

// Relevant fields from qegg v0.15.0 markers. Tests also run in a shallow clone.
function snapshot(version, previous_tag, changes) {
  return {
    schema_version: 2, version, repo: { url },
    releases: [{ version, tag: 'v' + version, previous_tag }],
    changes,
  }
}

function record(type, scope, body, commit) {
  return { type, scope, body, commit, commit_url: commit && url + '/commit/' + commit }
}

test('v0.3.0 keeps the original text and links without repeating the version or leading with a hash', () => {
  const body = 'Windows 安装版会定期检查 GitHub 上的正式版本。点击标题栏的更新按钮可查看下载进度，安装包通过 SHA-256 校验后会在原目录更新并重启。'
  const sha = '64c6d253af70e9732dbb35cd10fc3ba106964991'
  const marker = snapshot('0.3.0', 'v0.2.0', [record('feat', 'desktop', body, sha)])
  assert.equal(formatReleaseNotes(marker, 'v0.3.0'), [
    '## Features',
    '',
    '- **desktop**: ' + body + ' ([`64c6d25`](' + url + '/commit/' + sha + '))',
    '',
    '**Full Changelog**: [v0.2.0...v0.3.0](' + url + '/compare/v0.2.0...v0.3.0)',
    '',
  ].join('\n'))
})

test('v0.2.0 puts a build fix under Bug Fixes and a workbench refactor under Improvements', () => {
  const marker = snapshot('0.2.0', 'v0.1.0', [
    record('feat', 'approval', 'Carry user instructions and verified progress across failed turns while keeping stopped tasks separate from active permissions.', '5e2b42a7ac501b79e10cbb887d2b3f6bebe4f879'),
    record('fix', 'build', 'Include the shared role prompts in the isolated Windows desktop build so the installer can be built from a clean checkout.', 'cd82fcd3cfdf725f3e2f0b2841c3fe059eaa4f9f'),
    record('refactor', 'workbench', 'Removed built-in Git cloning from the workbench. Open an existing local folder or connect to a project over SSH.', '650c1c703e3a0f121809184c8511ee9cfff2b98b'),
  ])
  const notes = formatReleaseNotes(marker)
  assert.deepEqual(notes.match(/^## .*|^- \*\*.+?\*\*/gm), [
    '## Features', '- **approval**', '## Bug Fixes', '- **build**', '## Improvements', '- **workbench**',
  ])
  for (const change of marker.changes) assert.ok(notes.includes(change.body))
  assert.ok(notes.includes(url + '/compare/v0.1.0...v0.2.0'))
})

test('only individual major records lead a shared release, regardless of type or package count', () => {
  const api = 'go@github.com/superquail/quailharness'
  const app = 'npm@quail-harness-desktop'
  const marker = snapshot('1.0.0', 'v0.3.0', [
    { type: 'ci', bump: 'patch', packages: [app], body: 'Added upgrade tests to CI.' },
    { type: 'fix', scope: 'ssh', bump: 'patch', packages: [api], body: 'Fixed reconnects after sleep.' },
    { type: 'perf', scope: 'bot', bump: 'patch', packages: [api], body: 'Reduced message latency.' },
    { type: 'refactor', scope: 'python-sdk', bump: 'major', packages: [api, app], body: 'Removed `connect()`. Use `open()` instead.' },
    { type: 'feat', scope: 'bot', bump: 'minor', packages: [api], body: 'Added scheduled messages.' },
    { type: 'feat', bump: 'major', packages: [api], body: 'Replaced the legacy event format.' },
  ])
  // qegg assigns the same overall bump to all packages in a shared release.
  marker.packages = [api, app].map(name => ({ name, bump: 'major' }))
  assert.equal(formatReleaseNotes(marker), [
    '## Breaking Changes',
    '',
    '- **python-sdk**: Removed `connect()`. Use `open()` instead.',
    '- Replaced the legacy event format.',
    '',
    '## Features',
    '',
    '- **bot**: Added scheduled messages.',
    '',
    '## Bug Fixes',
    '',
    '- **ssh**: Fixed reconnects after sleep.',
    '',
    '## Improvements',
    '',
    '- **bot**: Reduced message latency.',
    '',
    '## Engineering & Docs',
    '',
    '- Added upgrade tests to CI.',
    '',
    '**Full Changelog**: [v0.3.0...v1.0.0](' + url + '/compare/v0.3.0...v1.0.0)',
    '',
  ].join('\n'))
})

test('groups every remaining type in input order and keeps unknown types under Engineering & Docs', () => {
  const improvements = ['perf', 'refactor', 'style', 'revert']
  const engineering = ['build', 'ci', 'docs', 'test', 'chore', 'future-type']
  const changes = [...engineering, ...improvements].map(type => ({ type, body: type }))
  assert.equal(formatReleaseNotes(snapshot('1.0.0', undefined, changes)), [
    '## Improvements',
    '',
    ...improvements.map(type => '- ' + type),
    '',
    '## Engineering & Docs',
    '',
    ...engineering.map(type => '- ' + type),
    '',
  ].join('\n'))
})

test('keeps multiline Markdown inside one bullet and distinct scopes for a shared squash commit', () => {
  const pull = { commit: 'abcdef1234', pull_number: 12, pull_url: url + '/pull/12', author: 'contributor' }
  const marker = snapshot('1.0.0', undefined, [
    { ...pull, type: 'feat', scope: 'cli', body: 'Added `--json`.\r\n\r\nUse it in scripts.\r\n- See [examples](https://example.org).' },
    { ...pull, type: 'fix', scope: 'core', body: 'Fixed parsing of\nempty responses.' },
  ])
  const refs = ' (`abcdef1`, [#12](' + url + '/pull/12) by @contributor)'
  assert.equal(formatReleaseNotes(marker), [
    '## Features',
    '',
    '- **cli**: Added `--json`.' + refs,
    '',
    '  Use it in scripts.',
    '  - See [examples](https://example.org).',
    '',
    '## Bug Fixes',
    '',
    '- **core**: Fixed parsing of',
    '  empty responses.' + refs,
    '',
  ].join('\n'))
})

test('keeps free-form scope spelling and trailing references even when the label is omitted', () => {
  const marker = snapshot('1.0.0', undefined, [
    record('fix', 'iOS SDK / sync', 'Fixed stale results.'),
    { type: 'fix', body: 'Fixed a crash.', commit: '123456789', commit_url: url + '/commit/123456789' },
    { type: 'fix', scope: '  ', body: 'Fixed refresh.', pull_number: 7, pull_url: url + '/pull/7' },
  ])
  assert.equal(formatReleaseNotes(marker), [
    '## Bug Fixes',
    '',
    '- **iOS SDK / sync**: Fixed stale results.',
    '- Fixed a crash. ([`1234567`](' + url + '/commit/123456789))',
    '- Fixed refresh. ([#7](' + url + '/pull/7))',
    '',
  ].join('\n'))
})

test('prereleases respect previous_changes, stable releases aggregate and an empty delta falls back like qegg', () => {
  const changes = [
    { file: '.changes/first.md', scope: 'installer', type: 'feat', bump: 'major', body: 'First change.' },
    { file: '.changes/second.md', scope: 'ci', type: 'ci', body: 'Second change.' },
  ]
  const marker = snapshot('1.0.0-beta.2', 'v1.0.0-beta.1', changes)
  marker.channel = 'beta'
  marker.previous_changes = [changes[0].file]
  const notes = formatReleaseNotes(marker)
  assert.doesNotMatch(notes, /First change|Breaking Changes/)
  assert.match(notes, /\*\*ci\*\*: Second change/)
  const stable = snapshot('1.0.0', 'v0.9.0', changes)
  assert.match(formatReleaseNotes({ ...stable, previous_changes: marker.previous_changes }), /First change/)
  marker.previous_changes.push(changes[1].file)
  assert.match(formatReleaseNotes(marker), /First change/)
})

test('rejects empty changes, malformed shared releases and a mismatched publish tag', () => {
  const marker = snapshot('0.4.0', 'v0.3.0', [record('feat', 'desktop', 'Added updates.')])
  for (const changes of [[], null, undefined]) {
    assert.throws(() => formatReleaseNotes({ ...marker, changes }), /No changes/)
  }
  assert.throws(() => formatReleaseNotes({ ...marker, changes: [{ body: ' \r\n' }] }), /Empty change/)
  assert.throws(() => formatReleaseNotes(marker, 'v0.3.0'), /matching shared/)
  assert.throws(() => formatReleaseNotes({ ...marker, schema_version: 1 }), /matching shared/)
  assert.throws(() => formatReleaseNotes({ ...marker, version: '0.3.0' }), /matching shared/)
  const [release] = marker.releases
  for (const releases of [undefined, [], [null], [release, release], [{ ...release, name: 'package' }], [{ ...release, tag: 'v0.3.0' }]]) {
    assert.throws(() => formatReleaseNotes({ ...marker, releases }), /matching shared/)
  }
  assert.throws(() => formatReleaseNotes(snapshot('1.0.0\nother=value', undefined, marker.changes)), /matching shared/)
})
