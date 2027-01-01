// Run from the repository root. Build only disposable test binaries. An optional
// source overlay allows testing a reviewed set of Go changes before integration.
const fs = require('node:fs')
const path = require('node:path')
const { execFileSync } = require('node:child_process')
const { createHash } = require('node:crypto')
const assert = require('node:assert/strict')

// This passive observer distinguishes WebView2's UIA round trip from the time
// between the real sidebar click and the first frame showing the expected reply.
// It neither clicks nor fetches anything. Only three durations leave the page.
function observeHistory() {
  if (document.documentElement.getAttribute('data-qh-startup-trace') !== '1') return
  const results = []
  const sequence = ['history-A', 'history-B', 'history-A']
  document.addEventListener('click', event => {
    const row = event.target.closest('#rail [data-action="session"]')
    const id = sequence[results.length]
    if (!id || row?.dataset.id !== id) return
    const start = performance.now()
    const visible = () => {
      if (performance.now() - start > 25000) return
      const body = document.getElementById('conversation')
      if (document.getElementById('title')?.innerText !== id || !body?.innerText.includes(`reply-${id}-5`)) {
        requestAnimationFrame(visible)
        return
      }
      requestAnimationFrame(() => {
        if (!body.isConnected || !body.innerText.includes(`reply-${id}-5`)) return
        results.push(Math.round((performance.now() - start) * 100) / 100)
        if (results.length !== sequence.length) return
        const output = document.createElement('output')
        output.id = 'qhHistoryTimes'
        output.setAttribute('aria-label', JSON.stringify(results))
        output.style.cssText = 'position:fixed;top:0;left:0;width:1px;height:1px;pointer-events:none'
        document.body.append(output)
      })
    }
    requestAnimationFrame(visible)
  }, true)
}

const [, , mode, dist = 'dist', overlay] = process.argv
assert.equal(process.platform, 'win32')
assert.equal(path.resolve('tests/native-live'), __dirname)
assert.match(mode ?? '', /^(git|[1-9]|1[0-9]|20)$/)
const env = { ...process.env, GOPROXY: 'off', GOSUMDB: 'off', GOWORK: 'off', GOTOOLCHAIN: 'local' }
for (const name of ['QH_NATIVE_STARTUP', 'QH_NATIVE_SEED', 'QH_NATIVE_GIT', 'QH_NATIVE_DOM', 'QH_STARTUP_TRACE']) delete env[name]
const dir = fs.mkdtempSync(path.join(__dirname, 'qh-probe-'))
try {
  const replace = overlay ? JSON.parse(fs.readFileSync(overlay, 'utf8')).Replace : {}
  const sources = Object.values(replace).filter(file => file.endsWith('.go') && !file.endsWith('_test.go'))
  const sourceHash = () => {
    const hash = createHash('sha256')
    for (const file of sources) hash.update(fs.readFileSync(file))
    return hash.digest('hex')
  }
  const before = sourceHash()
  const shell = 'internal/native/shell_windows.go'
  const offline = ['--disable-background-networking', '--disable-component-update', '--disable-sync', '--disable-extensions',
    '--disable-breakpad', '--disable-domain-reliability', '--no-first-run', '--proxy-server=127.0.0.1:0',
    '--proxy-bypass-list=127.0.0.1', '--host-resolver-rules="MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"']
  const source = fs.readFileSync(shell, 'utf8')
  const userAgent = '"--user-agent=" + browserUserAgent,'
  const guard = 'w.ExecJS(navigationGuard)'
  assert(source.includes(userAgent) && source.includes(guard))
  const patched = source.replace(userAgent, userAgent + offline.map(s => JSON.stringify(s) + ',').join(''))
    .replace(guard, guard + '\nif w.Name() == mainWindowName && startuptrace.Enabled() { w.ExecJS(' + JSON.stringify(`(${observeHistory})()`) + ') }')
  replace[path.resolve(shell)] = path.join(dir, 'probe_windows.go')
  fs.writeFileSync(replace[path.resolve(shell)], patched, { flag: 'wx' })
  // Never embed from a directory another build might replace in place.
  const assets = ['index.html', 'app.js', 'app.css']
  const hashes = folder => assets.map(file => createHash('sha256').update(fs.readFileSync(path.join(folder, file))).digest('hex'))
  const expected = hashes(dist)
  for (const file of assets) {
    const frozen = path.join(dir, file)
    fs.copyFileSync(path.resolve(dist, file), frozen, fs.constants.COPYFILE_EXCL)
    replace[path.resolve('cmd/qhdesktop/dist-embed', file)] = frozen
  }
  assert.deepEqual(hashes(dist), expected, '复制期间资源改变')
  assert.deepEqual(hashes(dir), expected, '资源副本校验失败')
  assets.forEach((file, i) => console.log(file, 'SHA-256', expected[i]))
  const mapping = path.join(dir, 'overlay.json')
  fs.writeFileSync(mapping, JSON.stringify({ Replace: replace }), { flag: 'wx' })
  const go = (args, cwd = process.cwd()) => execFileSync('go', args, { env, cwd, stdio: 'inherit', windowsHide: true })
  const build = ['build', '-buildvcs=false', '-overlay=' + mapping]
  const exe = path.join(dir, 'QuailHarness.exe')
  go([...build, '-tags=desktop_embed', '-o', exe, './cmd/qhdesktop'])
  if (mode === 'git') env.QH_NATIVE_GIT = '1'
  else {
    env.QH_NATIVE_SEED = path.join(dir, 'seed.exe')
    go([...build, '-o', env.QH_NATIVE_SEED, './tests/native-live/seed_windows.go'])
    env.QH_NATIVE_STARTUP = mode
    env.QH_NATIVE_DOM = '1'
  }
  assert.equal(sourceHash(), before, '构建期间映射源码改变')
  if (sources.length) console.log('Go 映射源码', sources.length, 'SHA-256', before)
  go(['run', '.', '-exe', exe], __dirname)
} catch (error) {
  if (!error.status) throw error
  process.exitCode = error.status
} finally {
  fs.rmSync(dir, { recursive: true, force: true, maxRetries: 60, retryDelay: 50 })
}
