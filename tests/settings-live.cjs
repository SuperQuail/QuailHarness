// Driven only by TestSettingsLive. Never print Playwright errors, URLs, keys or request bodies.
// Chrome always runs headless: this regression must not open a visible window.
const assert = require('node:assert/strict')
const { chromium } = require('playwright-core')

let phase = 'startup'

// The kinds the provider declares. Every imported model has to land in its own
// kind, so the browser checks the classification the host derived.
const kindLabel = { chat: '对话', embedding: '向量 Embedding', tts: '语音合成 TTS' }

async function payload() {
  let input = ''
  for await (const chunk of process.stdin) input += chunk
  return JSON.parse(input)
}

// The settings window shows a status only while a change is pending or in
// flight, so its absence means the host answered and the change is committed.
async function committed(page) {
  await page.locator('aside header span[role="status"]').waitFor({ state: 'detached' })
}

// Wait until the window has no request in flight for a short while, so the
// next step reads an answer instead of racing a pending one.
async function settle(page) {
  for (let i = 0; i < 40; i++) {
    await page.waitForTimeout(150)
    if (page.__inflight !== 0) continue
    await page.waitForTimeout(250)
    if (page.__inflight === 0) return
  }
  throw Error('unsettled')
}

// A window may be told about a change by the host, a reload or a later read.
async function eventually(check, tries = 80) {
  for (let i = 0; i < tries; i++) {
    if (await check()) return true
    await new Promise((done) => setTimeout(done, 150))
  }
  return false
}

function wire(page, origin) {
  page.__inflight = 0
  page.__snapshots = []
  page.__reading = []
  page.__errors = 0
  page.on('pageerror', () => page.__errors++)
  page.on('dialog', (dialog) => {
    page.__errors++
    dialog.dismiss().catch(() => {})
  })
  const tracked = (request) => request.url().startsWith(origin + '/api/')
  page.on('request', (request) => {
    if (tracked(request)) page.__inflight++
  })
  for (const event of ['requestfinished', 'requestfailed']) {
    page.on(event, (request) => {
      if (tracked(request)) page.__inflight = Math.max(0, page.__inflight - 1)
    })
  }
  page.on('response', (response) => {
    // watchState stays open for the lifetime of the workspace. Awaiting
    // its entire body here would block noLeak until the browser closes.
    // Keep checking finite run and Bot streams as well as JSON snapshots.
    if (!tracked(response.request())) return
    const mime = (response.headers()['content-type'] || '').split(';', 1)[0].trim().toLowerCase()
    if (mime === 'application/x-ndjson' && response.request().postDataJSON()?.op === 'watchState') return
    if (mime !== 'application/json' && mime !== 'application/x-ndjson') return
    if (page.__snapshots.length > 200) return
    page.__reading.push(
      response
        .text()
        .then((text) => {
          page.__snapshots.push(text)
        })
        .catch(() => {}),
    )
  })
}

// A value that must stay inside the request that stored it. Every snapshot the
// window ever received, the DOM and the browser storage are checked.
async function noLeak(page, value) {
  await Promise.all(page.__reading.splice(0))
  for (const snapshot of page.__snapshots) assert.ok(!snapshot.includes(value), 'value in api snapshot')
  assert.ok(!(await page.content()).includes(value), 'value in dom')
  const stored = await page.evaluate(() => {
    const dump = []
    for (const area of [localStorage, sessionStorage]) {
      for (let i = 0; i < area.length; i++) {
        const name = area.key(i)
        dump.push(`${name}=${area.getItem(name)}`)
      }
    }
    return dump.join('\n')
  })
  assert.ok(!stored.includes(value), 'value in web storage')
}

async function contextOf(browser, origin) {
  const created = await browser.newContext({ serviceWorkers: 'block' })
  await created.route('**/*', (route) =>
    new URL(route.request().url()).origin === origin ? route.continue() : route.abort(),
  )
  return created
}

async function open(context, cfg, target) {
  const page = await context.newPage()
  page.setDefaultTimeout(15000)
  wire(page, cfg.origin)
  await page.goto(target)
  return page
}

const button = (page, name) => page.getByRole('button', { name, exact: true })
const heading = (page, name) => page.getByRole('heading', { name, exact: true })
const section = (page, id, title) =>
  Promise.all([page.locator(`button[data-sec="${id}"]`).click(), heading(page, title).waitFor()])

// The settings window renders only its header while the host document loads.
async function ready(page) {
  await page.locator('nav[aria-label="设置分类"] button[data-sec="general"]').waitFor()
}
const font = (page, value) => page.getByRole('group', { name: '对话字号' }).locator(`button[data-v="${value}"]`)
const pressed = (page) =>
  page.getByRole('group', { name: '对话字号' }).locator('button[aria-pressed="true"]').getAttribute('data-v')

// Every choice on these pages is a @quail/ui select: a button that opens a menu
// whose entries are role=menuitemradio carrying data-value. A native <select>
// renders none of them, so it can no longer satisfy this regression.
async function menuItems(page, id) {
  await page.locator('#' + id).click()
  const items = page.getByRole('menuitemradio')
  await items.first().waitFor()
  const listed = []
  for (const item of await items.all()) {
    listed.push({
      value: await item.getAttribute('data-value'),
      text: (await item.innerText()).trim(),
      checked: (await item.getAttribute('aria-checked')) === 'true',
    })
  }
  await page.keyboard.press('Escape')
  await items.first().waitFor({ state: 'detached' })
  return listed
}

// Picks an option the way a user does: open the menu, choose the entry.
async function choose(page, id, value) {
  await page.locator('#' + id).click()
  const entry = page.locator(`[role="menuitemradio"][data-value="${value}"]`)
  await entry.waitFor()
  await entry.click()
  await page.getByRole('menuitemradio').first().waitFor({ state: 'detached' })
}

const chosen = async (page, id) => (await menuItems(page, id)).find((item) => item.checked)

// The trigger renders the stored choice, so it can be read without a menu.
const shown = async (page, id) => (await page.locator('#' + id).innerText()).trim()

// Only the newest host settings answer counts; a search or a run answer is not
// a settings document and is skipped.
async function settingsSnapshot(page) {
  await Promise.all(page.__reading.splice(0))
  for (let i = page.__snapshots.length - 1; i >= 0; i--) {
    if (!page.__snapshots[i].includes('"configured"')) continue
    const parsed = JSON.parse(page.__snapshots[i])
    if (typeof parsed?.version === 'number' && parsed.document?.catalog) return parsed
  }
  throw Error('no settings snapshot')
}

// A checkbox is a real input, so both its state and its refusal are read from
// the element the browser would let a user reach.
async function boxes(root) {
  const found = root.getByRole('checkbox')
  const count = await found.count()
  const listed = []
  for (let i = 0; i < count; i++) {
    const box = found.nth(i)
    listed.push({ disabled: await box.isDisabled(), checked: await box.isChecked() })
  }
  return listed
}

// The provider answers one chunk every 180ms, so a reply has to be on screen as
// a growing prefix before it is complete. The proper prefixes the DOM showed
// are returned, and nothing else about the text is looked at.
async function streamed(page, reply, send) {
  const partial = []
  const complete = page.locator('#conversation .msg p').filter({ hasText: reply })
  const previous = await complete.count()
  let running = true
  const sampler = (async () => {
    while (running) {
      const lines = await page.evaluate(() =>
        (document.querySelector('#conversation')?.innerText || '')
          .split('\n')
          .map((line) => line.trim())
          .filter(Boolean),
      )
      const seen = lines.filter((line) => line.length < reply.length && reply.startsWith(line)).at(-1)
      if (seen) partial.push(seen.length)
      await page.waitForTimeout(40)
    }
  })()
  try {
    await send()
    await complete.nth(previous).waitFor()
  } finally {
    running = false
    await sampler
  }
  return partial
}

function grew(prefixes, reply) {
  assert.ok(prefixes.length > 0, `the reply was never shown as a prefix (${reply})`)
  assert.ok(new Set(prefixes).size > 1, 'the streamed prefix never grew')
}

// Use the real template metadata in a separate browser context. Mock the
// workbench operations only in this context so no OS browser can be launched
// and the rest of the regression still starts with an empty catalog.
async function providerLogin(browser, cfg, fresh, source) {
  const context = await contextOf(browser, cfg.origin)
  const snap = structuredClone(fresh)
  const preset = snap.presets.find((p) => p.id === source.id)
  // A different ID and auth name must still select the same login UI.
  preset.id = preset.preset = 'offline-plan'
  preset.auth = 'test-browser'
  const providers = snap.document.catalog.providers
  for (const id of [preset.after, 'deepseek']) {
    const template = snap.presets.find((p) => p.id === id)
    providers.push({ ...template, id: `saved-${id}`, enabled: true, models: [] })
  }
  let attempt = 0
  let release
  const hold = new Promise((resolve) => { release = resolve })
  const signRequests = []
  const warning = '已在本机退出，远程撤销未确认。'
  await context.route('**/api/workbench', async (route) => {
    const q = route.request().postDataJSON()
    if (q.op === 'settingsGet') return route.fulfill({ json: snap })
    if (q.op === 'settingsDiscover') {
      assert.equal(q.secret, undefined)
      return route.fulfill({ json: { models: ['offline-chat'], details: [{ id: 'offline-chat', kind: 'chat', tools: true }] } })
    }
    if (q.version !== snap.version) return route.fulfill({ status: 409, json: { error: '设置已变化' } })
    if (q.op === 'settingsSave') {
      snap.document = q.document
    } else if (q.op === 'settingsSignIn' || q.op === 'settingsSignOut') {
      signRequests.push(q)
      if (q.op === 'settingsSignIn' && ++attempt === 1) {
        await hold
        return route.abort().catch(() => {})
      }
      const login = q.op === 'settingsSignIn'
      const catalog = snap.document.catalog.providers
      let provider = catalog.find((p) => p.id === q.providerID)
      if (!provider) {
        provider = { ...preset, id: q.providerID, models: [] }
        catalog.push(provider)
      }
      provider.enabled = login && attempt > 2
      if (!provider.enabled && provider.models.some(m => m.id === snap.document.catalog.defaultModel))
        snap.document.catalog.defaultModel = ''
      snap.signedIn = login ? [provider.id] : []
      snap.configured = provider.enabled ? [provider.id] : []
    } else return route.abort()
    snap.version++
    return route.fulfill({ json: { ...snap, notice: q.op === 'settingsSignOut' ? warning : '' } })
  })
  try {
    const page = await open(context, cfg, cfg.settings)
    await ready(page)
    await section(page, 'model', '提供商')
    const order = () => page.locator('#providerItems [data-act="pick-provider"]').evaluateAll((els) => els.slice(0, 3).map((el) => el.dataset.preset))
    const expected = [preset.after, preset.id, 'deepseek']
    assert.deepEqual(await order(), expected)
    const dotSelector = '[aria-label="已启用"], [aria-label="已停用"]'
    const templateRow = page.locator(`#providerItems [data-act="pick-provider"][data-preset="${preset.id}"]`)
    assert.equal(await page.locator(`#providerItems [data-configured="true"]`).count(), 2)
    assert.equal(await page.locator(`#providerItems [data-configured="true"] ${dotSelector}`).count(), 2)
    assert.equal(await templateRow.getAttribute('data-configured'), 'false')
    assert.equal(await templateRow.locator(dotSelector).count(), 0, 'unsaved template has a status dot')
    assert.ok(!(await page.locator('#providerItems').innerText()).includes('未配置'), 'template list shows 未配置')
    assert.ok(
      await page.locator('#providerItems [data-act="pick-provider"]').evaluateAll((rows) => {
        const height = rows[0].getBoundingClientRect().height
        return rows.every((row) => Math.abs(row.getBoundingClientRect().height - height) < 1)
      }),
      'saved providers and templates do not share one row height',
    )
    await templateRow.click()
    const login = button(page, preset.loginLabel)
    await login.click()
    assert.ok(await eventually(() => attempt === 1))
    await page.locator('[data-act="auth-cancel"]').click()
    release()
    await login.click()
    await page.locator('[data-auth-state="connected"]').waitFor()
    assert.ok(await eventually(async () => (await templateRow.getAttribute('data-configured')) === 'true'))
    assert.equal(await templateRow.locator(dotSelector).count(), 1, 'saved provider lost its status dot')
    assert.ok(await button(page, '获取模型').isDisabled())
    assert.equal(await page.locator('[data-auth-guide]').count(), 0)
    await login.click()
    await page.locator('[data-auth-guide]').waitFor()
    assert.deepEqual(await order(), expected)
    assert.equal(await page.locator('#qm-key, #qm-url, #qm-protocol, #qm-bar [data-act="delete"]').count(), 0)
    await button(page, '获取模型').click()
    const dialog = page.getByRole('dialog')
    await dialog.getByText('offline-chat', { exact: true }).first().waitFor()
    assert.equal(await dialog.locator('[data-act="model-kind"]').count(), 0)
    await dialog.locator('[data-act="select-all"]').click()
    await dialog.locator('[data-act="add-models"]').click()
    await dialog.waitFor({ state: 'detached' })
    assert.equal(snap.document.catalog.defaultModel, snap.document.catalog.providers.find(p => p.preset === preset.id).models[0].id)
    await button(page, '退出登录').click()
    await page.getByText(warning, { exact: true }).waitFor()
    const saved = snap.document.catalog.providers.find((p) => p.preset === preset.id)
    assert.equal(saved.enabled, false)
    assert.equal(saved.models[0].request, 'offline-chat')
    assert.equal(snap.document.catalog.defaultModel, '')
    assert.ok(await button(page, '获取模型').isDisabled())
    assert.equal(signRequests.length, 4)
    for (const req of signRequests) {
      assert.deepEqual(Object.keys(req).sort(), ['op', 'preset', 'providerID', 'version'])
      assert.equal(req.preset, preset.id)
    }
    assert.equal(page.__errors, 0)
  } finally {
    release()
    await context.close()
  }
}

async function first(browser, context, cfg) {
  phase = 'settings'
  const settings = await open(context, cfg, cfg.settings)
  await ready(settings)

  // A fresh data directory holds no provider, no model and no default, but it
  // offers every provider template the host knows.
  phase = 'templates'
  await section(settings, 'model', '提供商')
  const fresh = await settingsSnapshot(settings)
  assert.equal(fresh.presets.length, 16, 'the host did not offer 16 provider templates')
  assert.ok(
    fresh.presets.some((preset) => preset.id === 'magpie'),
    'the Magpie template is missing',
  )
  assert.deepEqual(fresh.document.catalog.providers, [], 'a provider was stored without being configured')
  assert.equal(fresh.document.catalog.defaultModel, '', 'a default model was stored without being configured')
  assert.equal(await settings.locator('[data-act="pick-provider"]').count(), 16, 'the template list is incomplete')
  assert.ok(
    (await settings.getByRole('button', { name: /Magpie/ }).count()) > 0,
    'the Magpie template is not listed',
  )
  const blank = await settings.content()
  assert.ok(!blank.includes('示例'), 'a sample provider is shown on first launch')
  assert.ok(!blank.includes('GPT-5') && !blank.includes('Qwen3'), 'a sample model is shown on first launch')

  // Browser-login template: sorted via after metadata right after Magpie, and
  // its panel never exposes API key, protocol or URL fields.
  phase = 'templates'
  const loginPreset = fresh.presets.find((preset) => preset.auth)
  assert.ok(loginPreset, 'the browser login preset metadata is missing')
  assert.ok(loginPreset.after, 'the browser login preset has no after anchor')
  assert.ok(loginPreset.loginLabel && loginPreset.loginHint, 'the browser login preset copy is missing')
  const sidebarIds = await settings.locator('#providerItems [data-act="pick-provider"]').evaluateAll(
    (nodes) => nodes.map((node) => node.getAttribute('data-preset')),
  )
  assert.equal(
    sidebarIds.indexOf(loginPreset.id),
    sidebarIds.indexOf(loginPreset.after) + 1,
    'the browser login preset is not placed immediately after its anchor',
  )
  const items = settings.locator('#providerItems')
  const loginItem = settings.locator(`[data-act="pick-provider"][data-preset="${loginPreset.id}"]`)
  const loginLabelSpan = loginItem.locator('span.truncate')
  assert.equal(await items.locator('[aria-label="已启用"], [aria-label="已停用"]').count(), 0)
  assert.ok(!(await items.innerText()).includes('未配置'), 'template list still renders the 未配置 placeholder')
  assert.equal(await loginItem.getAttribute('title'), loginPreset.name)
  assert.equal(await loginItem.getAttribute('aria-label'), loginPreset.name)
  assert.equal(await settings.getByRole('button', { name: loginPreset.name, exact: true }).count(), 1)
  assert.equal(await loginLabelSpan.innerText(), loginPreset.name)

  const singleLineRows = () => items.locator('[data-act="pick-provider"]').evaluateAll((rows) => {
    const firstHeight = rows[0].getBoundingClientRect().height
    return rows.every((row) => {
      const span = row.querySelector('span.truncate')
      if (!span || Math.abs(row.getBoundingClientRect().height - firstHeight) >= 1) return false
      const style = getComputedStyle(span)
      return row.getAttribute('title') === span.textContent &&
        row.getAttribute('aria-label') === span.textContent &&
        style.textAlign === 'left' &&
        style.whiteSpace === 'nowrap' &&
        style.textOverflow === 'ellipsis' &&
        style.overflowX !== 'visible' &&
        span.scrollHeight <= span.clientHeight + 1
    })
  })
  assert.ok(await singleLineRows(), 'provider rows are not uniform single-line rows with ellipsis')
  try {
    await items.evaluate((el) => { el.style.width = '136px' })
    assert.ok(await singleLineRows(), 'narrowed provider rows wrap or change row height')
    assert.ok(
      await loginLabelSpan.evaluate((el) => el.scrollWidth > el.clientWidth + 1),
      'the long login provider name did not actually overflow into ellipsis',
    )
  } finally {
    await items.evaluate((el) => { el.style.width = '' })
  }
  await loginItem.click()
  await settings.locator('#qm-auth').waitFor()
  assert.equal(await settings.locator('#qm-key, #qm-url, #qm-protocol').count(), 0, 'login panel exposes credential or endpoint fields')
  assert.equal(await settings.locator('#qm-config').count(), 0, 'login panel renders the API key form')
  const loginButton = button(settings, loginPreset.loginLabel)
  await loginButton.waitFor()
  assert.equal(await loginButton.isDisabled(), !!fresh.demo, 'login button enabled state does not follow demo mode')
  await settings.getByText(loginPreset.loginHint, { exact: true }).waitFor()
  const afterViewing = await settingsSnapshot(settings)
  assert.equal(afterViewing.version, fresh.version, 'viewing the login panel saved settings')
  assert.deepEqual(afterViewing.document.catalog.providers, [], 'viewing the login panel stored an empty provider')

  await providerLogin(browser, cfg, fresh, loginPreset)

  phase = 'empty-catalog'
  await section(settings, 'context', '对话')
  assert.equal(await settings.locator('#chatModel, [data-sec=perm], [data-sec=memory], #memory').count(), 0)
  await heading(settings, '新会话默认访问模式').waitFor()

  // The workspace window opens on the same host with no model yet.
  phase = 'workspace'
  const work = await open(context, cfg, cfg.workspace)
  await work.locator('#titlebar [data-action=bot][aria-current=page]:enabled').getByText('QuailHarness', { exact: true }).waitFor()
  assert.equal(await work.locator('#rail [data-action=bot], #main > header #title').count(), 0)
  await work.locator('#conversation').getByText('和 Quail Bot 对话', { exact: true }).waitFor()
  assert.equal(await work.locator('#entry').getAttribute('placeholder'), '输入消息…')
  const entry = work.getByLabel('消息', { exact: true })
  await work.locator('#model:enabled').getByText('未配置模型').waitFor()
  assert.equal(await work.getByText(/尚未添加对话模型|尚未选择默认模型/).count(), 0)
  assert.equal(await button(work, '添加模型').count(), 0)
  assert.equal(await work.locator('#effort').count(), 0)
  assert.equal(await entry.evaluate((el) => getComputedStyle(el).fontSize), '14px')
  assert.equal(await work.locator('[data-q-theme="dark"]').count(), 0)

  phase = 'prefs'
  await section(settings, 'general', '通用')
  await font(settings, '16').click()
  await choose(settings, 'sendKey', 'Ctrl + Enter')
  if (process.platform === 'win32') {
    phase = 'windows-shell'
    const list = await menuItems(settings, 'windowsShell')
    assert.deepEqual(list.map((item) => item.value), ['git-bash', 'wsl', 'powershell'])
    assert.equal(list.find((item) => item.checked)?.value, fresh.shellStatus.shell === 'git-bash' ? 'git-bash' : 'powershell')
    await choose(settings, 'windowsShell', 'wsl')
    await committed(settings)
    assert.equal((await settingsSnapshot(settings)).document.preferences.windowsShell, 'wsl')
    await choose(settings, 'windowsShell', 'powershell')
  }
  await choose(settings, 'appearance', 'dark')
  await settings.locator('[data-q-theme="dark"]').waitFor()
  await committed(settings)

  // Inspecting the local host should report paths without changing the document.
  phase = 'prefs'
  const previous = await settingsSnapshot(settings)
  await section(settings, 'environment', '执行环境')
  await settings.locator('#environment dt').filter({ hasText: /^go$/ }).waitFor()
  assert.equal((await settingsSnapshot(settings)).version, previous.version)
  assert.equal(await settings.locator('#autoDiscover').getAttribute('aria-checked'), 'true')
  assert.equal(await settings.locator('#cacheMode').count(), 0)
  await settings.getByLabel('可信目录', { exact: true }).waitFor()
  assert.equal(await settings.locator('#parallel').getAttribute('aria-checked'), 'true')
  await settings.locator('#workspaceLimit').fill('3')
  await settings.locator('#workspaceLimit').press('Enter')
  await committed(settings)
  assert.equal((await settingsSnapshot(settings)).document.preferences.environment.workspaceLimit, 3)
  await settings.getByLabel('变量名', { exact: true }).fill('BUILD_TARGET')
  await settings.getByLabel('变量值', { exact: true }).fill('desktop')
  await button(settings, '添加变量').click()
  await settings.getByText('BUILD_TARGET=desktop', { exact: true }).waitFor()
  await settings.locator('#maxFileMiB').fill('16')
  await settings.locator('#maxFileMiB').press('Enter')
  await committed(settings)
  assert.equal((await settingsSnapshot(settings)).document.preferences.environment.maxFileMiB, 16)

  // The second window shows what this window just committed.
  phase = 'sync'
  assert.ok(
    await eventually(async () => (await entry.evaluate((el) => getComputedStyle(el).fontSize)) === '16px'),
    'font size did not reach the workspace window',
  )
  assert.ok(
    await eventually(async () => (await work.locator('[data-q-theme="dark"]').count()) > 0),
    'appearance did not reach the workspace window',
  )

  // The entry opens an existing project or a local directory. Without a native
  // picker the browser fallback only asks for the directory: the name comes
  // from the folder itself.
  phase = 'open-project'
  await button(work, '打开项目').click()
  await work.getByRole('menuitem', { name: /打开本(地|机)/ }).click()
  const directory = work.getByRole('dialog')
  await directory.getByLabel(/目录/).fill(cfg.root)
  await directory.getByRole('button', { name: '打开', exact: true }).click()
  await button(work, '新建会话 ' + cfg.name).waitFor()

  // A custom provider saves itself once its connection is complete: there is no
  // save button left, and an unfinished form stores nothing.
  phase = 'provider'
  await section(settings, 'model', '提供商')
  await button(settings, '添加提供商').click()
  assert.equal(
    await settings.getByRole('button', { name: '保存', exact: true }).count(),
    0,
    'the provider form still needs a save button',
  )
  await settings.locator('#qm-name').fill('本机模拟')
  await choose(settings, 'qm-protocol', 'compatible')
  await settings.locator('#qm-url').fill(cfg.provider)
  // Pause long enough to save a partial key, then keep typing in the same field.
  const keyInput = settings.locator('#qm-key')
  const prefix = cfg.key.slice(0, -1)
  await keyInput.fill(prefix)
  assert.ok(
    await eventually(async () => {
      const snapshot = await settingsSnapshot(settings)
      return snapshot.document.catalog.providers.length === 1 && snapshot.configured.includes(snapshot.document.catalog.providers[0].id)
    }),
    'the custom provider did not save itself',
  )
  await committed(settings)
  const firstSave = await settingsSnapshot(settings)
  assert.ok(await keyInput.evaluate((el, value) =>
    document.activeElement === el && el.type !== 'text' && el.value === value &&
    el.selectionStart === value.length && el.selectionEnd === value.length, prefix))
  await settings.keyboard.insertText(cfg.key.slice(-1))
  assert.ok(await eventually(async () => (await settingsSnapshot(settings)).version > firstSave.version))
  await committed(settings)
  assert.ok(await keyInput.evaluate((el, value) => document.activeElement === el && el.value === value, cfg.key))
  await settings.locator('#qm-name').focus()
  assert.equal(await keyInput.inputValue(), '')
  assert.equal(await keyInput.getAttribute('placeholder'), '已配置，留空保持不变')
  assert.equal(await settings.locator('#qm-config [data-act=clear-key]').count(), 0)
  const stored = await settingsSnapshot(settings)
  const custom = stored.document.catalog.providers[0]
  await section(settings, 'context', '对话')
  const permissions = settings.getByRole('radiogroup', { name: '新会话默认访问模式' }).getByRole('radio')
  assert.equal(await permissions.count(), 4)
  for (const radio of await permissions.all()) assert.ok(await radio.isEnabled())
  assert.equal(await shown(settings, 'approvalModel'), '跟随对话模型')
  assert.ok(await settings.locator('input[value="工作区读写"]').isChecked())
  assert.doesNotMatch(await settings.locator('main').innerText(), /宿主上限|启动|默认模型/)
  await section(settings, 'model', '提供商')
  const customItem = settings.locator(`#providerItems [data-act="pick-provider"][data-provider="${custom.id}"]`)
  assert.equal(await customItem.getAttribute('data-configured'), 'true')
  assert.equal(await customItem.locator('[aria-label="已启用"], [aria-label="已停用"]').count(), 1, 'saved provider has no status dot')
  assert.equal(await items.getByText('未配置', { exact: true }).count(), 0)
  assert.equal(custom.name, '本机模拟')
  assert.equal(custom.protocol, 'compatible')
  assert.equal(custom.url, cfg.provider)
  assert.deepEqual(custom.models, [], 'models were stored before they were fetched')
  assert.equal(stored.document.catalog.defaultModel, '', 'a default model was stored by the provider save')
  assert.ok(stored.configured.includes(custom.id), 'the credential was not stored with the provider')

  // Fetching and manually adding models share one row.
  phase = 'model-actions'
  const fetchModels = button(settings, '获取模型')
  const addModel = button(settings, '添加模型')
  await fetchModels.waitFor()
  await addModel.waitFor()
  const [left, right] = [await fetchModels.boundingBox(), await addModel.boundingBox()]
  assert.ok(left && right, 'the model actions have no position')
  assert.ok(Math.abs(left.y - right.y) < 12, '获取模型 and 添加模型 are not on one row')
  assert.ok(
    left.x + left.width <= right.x + 2,
    '获取模型 and 添加模型 are stacked instead of side by side',
  )

  phase = 'discover'
  await fetchModels.click()
  const discover = settings.getByRole('dialog')
  await discover.getByText(cfg.model, { exact: true }).waitFor()
  const offered = await discover.innerText()
  assert.ok(!offered.includes(cfg.provider), 'the discovery dialog shows the provider address')
  assert.equal(await discover.getByText('添加为').count(), 0, 'the discovery dialog still asks for a kind')
  for (const model of cfg.models) {
    assert.ok(offered.includes(model.id), `the catalog did not offer ${model.id}`)
  }
  const search = discover.getByRole('searchbox', { name: '搜索可用模型' })
  assert.ok(!offered.includes('whisper-1'), 'recognition leaked into model discovery')
  await search.fill('embedding')
  await discover.getByText('text-embedding-3-small', { exact: true }).waitFor()
  assert.equal(await discover.getByRole('checkbox').count(), 1, 'the search did not narrow the list')
  await search.fill('')
  await discover.getByText('tts-1', { exact: true }).waitFor()
  assert.equal(
    await discover.getByRole('checkbox').count(),
    cfg.models.length,
    'the whole catalog did not come back',
  )

  await discover.getByRole('button', { name: '全选', exact: true }).click()
  let picked = await boxes(discover)
  assert.equal(
    picked.filter((box) => box.checked).length,
    cfg.models.length,
    '全选 did not check every model',
  )
  await discover.getByRole('button', { name: '取消全选', exact: true }).click()
  picked = await boxes(discover)
  assert.equal(
    picked.filter((box) => box.checked).length,
    0,
    '取消全选 did not clear the selection',
  )
  await discover.getByRole('button', { name: '全选', exact: true }).click()
  await discover.getByRole('button', { name: /^添加/ }).click()
  await discover.waitFor({ state: 'detached' })
  await committed(settings)

  const list = settings.locator('#qm-list')
  await list.getByText(cfg.model, { exact: true }).waitFor()
  assert.equal(await list.locator('[data-ref]').count(), cfg.models.length, 'the import dropped a model')
  for (const model of cfg.models) {
    const row = list.locator('[data-ref]').filter({ hasText: model.id })
    assert.ok(
      (await row.innerText()).includes(kindLabel[model.kind]),
      `${model.id} was not imported as ${kindLabel[model.kind]}`,
    )
  }
  assert.equal(await settings.locator('#qm-key').inputValue(), '', 'the stored key is echoed back')

  // A model that is already added cannot be picked again.
  phase = 'discover-known'
  await fetchModels.click()
  const again = settings.getByRole('dialog')
  await again.getByText(cfg.model, { exact: true }).waitFor()
  const known = await boxes(again)
  assert.equal(known.length, cfg.models.length, 'the second discovery lost a model')
  assert.ok(
    known.every((box) => box.checked && box.disabled),
    'a model that is already added can still be picked',
  )
  await button(again, '取消').click()
  await again.waitFor({ state: 'detached' })

  // The declared capabilities survive the import: the chat model arrived with
  // tool_call declared by the provider.
  phase = 'tool-call'
  const chatRow = list.locator('[data-ref]').filter({ hasText: cfg.model })
  await chatRow.getByRole('button', { name: '编辑模型' }).click()
  const editor = settings.getByRole('dialog', { name: '编辑模型' })
  await editor.getByRole('group', { name: '思考等级', exact: true }).waitFor()
  assert.deepEqual(await editor.locator('[data-effort][aria-pressed=true]').allTextContents(), ['none', 'low', 'high'])
  assert.ok(
    await editor.getByRole('button', { name: '工具调用', pressed: true }).isVisible(),
    'the tool_call declaration was dropped by the import',
  )
  await button(settings, '取消').click()

  phase = 'default-model'
  await committed(settings)
  const chatID = await chatRow.getAttribute('data-ref')
  assert.ok(chatID)
  assert.equal((await settingsSnapshot(settings)).document.catalog.defaultModel, chatID)
  assert.equal(await list.locator('[data-act=default]').count(), 0)
  await work.locator('#model:enabled').getByText(cfg.model).waitFor()

  // Every page that picks a model by kind offers the imported one.
  phase = 'kinds'
  await section(settings, 'context', '对话')
  assert.equal(await settings.locator('#chatModel').count(), 0)
  phase = 'reasoning'
  const levels = await menuItems(settings, 'reasoningEffort')
  assert.deepEqual(levels.map((item) => item.value), ['', 'none', 'low', 'high'])
  assert.equal(levels.find((item) => item.checked)?.value, '')
  await choose(settings, 'reasoningEffort', 'high')
  await committed(settings)
  assert.equal((await settingsSnapshot(settings)).document.preferences.reasoningEffort, 'high')
  await work.locator('#effort:enabled').filter({ hasText: 'high' }).waitFor()
  assert.equal((await chosen(work, 'effort'))?.value, 'high')
  phase = 'permissions'
  assert.equal((await chosen(settings, 'approvalModel')).value, '')
  const auto = settings.locator('input[value="自动审批"]')
  await auto.click()
  const approval = settings.getByRole('dialog', { name: '更改默认权限' })
  await approval.waitFor()
  await settings.keyboard.press('Escape')
  assert.equal(await auto.isChecked(), false)
  await auto.click()
  await button(approval, '更改默认权限').click()
  await settings.locator('input[value="自动审批"]:checked').waitFor()
  await committed(settings)
  assert.equal((await settingsSnapshot(settings)).document.preferences.permission, '自动审批')
  await choose(settings, 'approvalModel', chatID)
  await committed(settings)
  assert.equal((await settingsSnapshot(settings)).document.catalog.approvalModel, chatID)
  await choose(settings, 'approvalModel', '')
  await committed(settings)
  assert.ok(!(await settingsSnapshot(settings)).document.catalog.approvalModel)
  assert.ok(await auto.isChecked())
  await settings.locator('input[value="工作区读写"]').check()
  await committed(settings)
  phase = 'kinds'
  assert.equal(await settings.locator('[data-sec=memory], #embeddingModel').count(), 0)
  await section(settings, 'platform', 'Bot')
  const beforeBot = (await settingsSnapshot(settings)).version
  const enable = settings.getByRole('switch', { name: '启用 QQ' })
  await enable.click()
  await settings.getByText('功能正在开发，敬请期待。').waitFor()
  assert.equal(await enable.getAttribute('aria-checked'), 'false')
  assert.equal(await settings.locator('#channel-qq fieldset :enabled').count(), 0)
  assert.equal((await settingsSnapshot(settings)).version, beforeBot)
  await section(settings, 'voice', '语音')
  const speech = await menuItems(settings, 'tts')
  assert.ok(
    speech.some((item) => item.text.includes('tts-1')),
    '语音合成 does not offer the imported speech model',
  )
  const heard = await menuItems(settings, 'asrAdapter')
  assert.ok(heard.some(item => item.text.includes('DeepSeek')), 'missing registered ASR service')
  assert.ok(!heard.some(item => item.text.includes('whisper-1')), 'unexpected ASR model')
  assert.equal(await settings.locator('[data-add=asr], #speechLanguage').count(), 0)

  phase = 'leak'
  assert.ok(
    settings.__snapshots.some((snapshot) => snapshot.includes('configured')),
    'no host settings snapshot observed',
  )
  assert.ok(work.__snapshots.some((snapshot) => snapshot.includes('workspaces')), 'no workspace snapshot observed')
  await noLeak(settings, cfg.key)
  await noLeak(work, cfg.key)

  // The provider saved while the host runs serves the real engine. The Bot
  // answers through the streaming route, so its text has to arrive as a prefix.
  phase = 'bot'
  assert.ok(
    await eventually(async () => (await work.getByText(/尚未添加对话模型|尚未选择默认模型/).count()) === 0),
    'the workspace still reports a missing model',
  )
  await entry.fill('设置完成后提问')
  const greeting = await streamed(work, cfg.reply, () => button(work, '发送').click())
  grew(greeting, cfg.reply)

  phase = 'session'
  await work.locator('[data-action="project"]').filter({ hasText: cfg.name }).hover()
  await button(work, '新建会话 ' + cfg.name).click()
  await work.locator('#main > header #title').waitFor()
  await work.locator('#rights:enabled[title="工作区读写"]').waitFor()
  for (const mode of ['自动审批', '完全权限', '工作区读写']) {
    await choose(work, 'rights', mode)
    assert.equal(await work.locator('dialog[open]').count(), 0)
    await work.locator(`#rights:enabled[title="${mode}"]`).waitFor()
    assert.equal(await shown(work, 'rights'), '')
  }
  assert.equal((await settingsSnapshot(settings)).document.preferences.permission, '工作区读写')
  phase = 'session-reasoning'
  await work.locator('#effort:enabled').waitFor()
  assert.equal((await chosen(work, 'effort'))?.value, 'high')
  await choose(work, 'effort', 'low')
  await work.locator('#effort:enabled').filter({ hasText: 'low' }).waitFor()
  await choose(work, 'effort', '')
  await work.locator('#effort:enabled').filter({ hasText: 'default' }).waitFor()
  await choose(work, 'effort', 'none')
  await work.locator('#effort:enabled').filter({ hasText: 'none' }).waitFor()
  assert.equal((await settingsSnapshot(settings)).document.preferences.reasoningEffort, 'high')
  phase = 'session'
  await entry.fill('新会话也要用本机模型')
  const run = await streamed(work, cfg.reply, () => button(work, '发送').click())
  grew(run, cfg.reply)

  // An unfinished provider must never reach the host.
  phase = 'cancel'
  await section(settings, 'model', '提供商')
  await button(settings, '添加提供商').click()
  await settings.locator('#qm-name').fill('未保存的草稿提供商')
  await button(settings, '取消').click()
  assert.ok(
    await eventually(async () => (await settings.locator('#qm-name').inputValue()) === '本机模拟'),
    'the cancelled draft stayed in the form',
  )
  await settle(settings)
  const afterDraft = await settingsSnapshot(settings)
  assert.equal(afterDraft.document.catalog.providers.length, 1, 'the incomplete draft was stored')
  assert.ok(
    (await settings.locator('[data-act="pick-provider"]').count()) >= 16,
    'the templates or the saved provider are missing',
  )
  assert.ok(
    (await settings.getByRole('button', { name: /本机模拟/ }).count()) > 0,
    'the saved provider is not listed',
  )
  await noLeak(settings, '未保存的草稿提供商')

  // A window that never saw the newer version must not overwrite it. Its own
  // browser context keeps the broadcast channel and shared storage out of the
  // comparison, so the version it holds is the one it really read.
  phase = 'conflict'
  const staleContext = await contextOf(browser, cfg.origin)
  const stale = await open(staleContext, cfg, cfg.settings)
  await ready(stale)
  await section(stale, 'general', '通用')
  await settle(stale)
  assert.equal((await chosen(stale, 'density'))?.value, 'standard')

  await section(settings, 'general', '通用')
  await choose(settings, 'density', 'compact')
  await settings.locator('[data-q-density="compact"]').waitFor()
  await committed(settings)

  phase = 'stale'
  assert.equal((await chosen(stale, 'density'))?.value, 'standard', 'the older window was refreshed')
  await choose(stale, 'density', 'comfortable')
  const alert = stale.locator('main').getByRole('alert')
  await alert.waitFor()
  assert.match(await alert.innerText(), /版本|冲突|更新/)
  const reload = alert.getByRole('button', { name: '重新载入' })
  await reload.waitFor()

  phase = 'stale-reload'
  const check = await open(context, cfg, cfg.settings)
  await ready(check)
  await section(check, 'general', '通用')
  await settle(check)
  assert.equal((await chosen(check, 'density'))?.value, 'compact')
  assert.equal((await chosen(check, 'sendKey'))?.value, 'Ctrl + Enter')
  if (process.platform === 'win32') assert.equal((await chosen(check, 'windowsShell'))?.value, 'powershell')
  assert.equal(await pressed(check), '16')
  assert.ok(await check.locator('[data-q-theme="dark"]').count())
  await noLeak(check, cfg.key)

  // The rejected window can still take the newer version on purpose.
  await reload.click()
  assert.ok(
    await eventually(async () => (await shown(stale, 'density')) === '紧凑'),
    'the reload kept the discarded change',
  )
  assert.equal(await stale.locator('main').getByRole('alert').count(), 0)
  assert.equal(settings.__errors + work.__errors + stale.__errors + check.__errors, 0)
}

async function reopen(context, cfg) {
  phase = 'reopen'
  const settings = await open(context, cfg, cfg.settings)
  await ready(settings)
  await section(settings, 'general', '通用')
  assert.equal(await pressed(settings), '16')
  assert.equal((await chosen(settings, 'sendKey'))?.value, 'Ctrl + Enter')
  if (process.platform === 'win32') assert.equal((await chosen(settings, 'windowsShell'))?.value, 'powershell')
  assert.equal((await chosen(settings, 'density'))?.value, 'compact')
  assert.ok(await settings.locator('[data-q-theme="dark"]').count())
  await section(settings, 'environment', '执行环境')
  await settings.getByText('BUILD_TARGET=desktop', { exact: true }).waitFor()
  assert.equal(await settings.locator('#maxFileMiB').inputValue(), '16')
  assert.equal(await settings.locator('#cacheMode').count(), 0)
  await settings.getByLabel('可信目录', { exact: true }).waitFor()
  assert.equal(await settings.locator('#workspaceLimit').inputValue(), '3')

  // Only the real provider was stored: the templates are still templates, and
  // the imported models and the default came back with it.
  phase = 'reopen-model'
  await section(settings, 'model', '提供商')
  const saved = await settingsSnapshot(settings)
  assert.equal(saved.presets.length, 16, 'the host stopped offering its templates')
  assert.equal(saved.document.catalog.providers.length, 1, 'a template was stored as a provider')
  const provider = saved.document.catalog.providers[0]
  assert.equal(provider.name, '本机模拟')
  assert.equal(provider.protocol, 'compatible')
  assert.equal(provider.url, cfg.provider)
  assert.equal(provider.models.length, cfg.models.length, 'the imported models were not kept')
  assert.ok(saved.document.catalog.defaultModel, 'the default model was not kept')
  assert.equal(saved.document.preferences.reasoningEffort, 'high')
  assert.deepEqual(provider.models.find(m => m.request === cfg.model).reasoningLevels, ['none', 'low', 'high'])
  assert.equal(await settings.locator('#qm-name').inputValue(), '本机模拟')
  const list = settings.locator('#qm-list')
  assert.equal(saved.document.catalog.defaultModel, provider.models.find(m => m.kind === 'chat').id)
  for (const model of cfg.models) {
    const row = list.locator('[data-ref]').filter({ hasText: model.id })
    assert.ok(
      (await row.innerText()).includes(kindLabel[model.kind]),
      `${model.id} lost its kind after the restart`,
    )
  }
  assert.equal(await settings.locator('#qm-key').inputValue(), '', 'the stored key is echoed back')

  phase = 'reopen-leak'
  assert.ok(
    settings.__snapshots.some((snapshot) => snapshot.includes('configured')),
    'no host settings snapshot observed',
  )
  await noLeak(settings, cfg.key)

  // The reopened host serves the Bot from the saved provider with no UI change,
  // and the project opened earlier is offered again.
  phase = 'reopen-bot'
  const work = await open(context, cfg, cfg.workspace)
  await work.locator('#titlebar [data-action=bot][aria-current=page]:enabled').getByText('QuailHarness', { exact: true }).waitFor()
  assert.ok(
    await eventually(async () => (await work.getByText(/尚未添加对话模型|尚未选择默认模型/).count()) === 0),
    'the reopened host still reports a missing model',
  )
  await button(work, '新建会话 ' + cfg.name).waitFor()
  await work.locator('#effort:enabled').filter({ hasText: 'high' }).waitFor()
  await work.locator('#conversation').getByText(cfg.reply, { exact: true }).first().waitFor()
  await work.getByLabel('消息', { exact: true }).fill('重开后仍使用已保存的模型')
  const reopened = await streamed(work, cfg.reply, () => button(work, '发送').click())
  grew(reopened, cfg.reply)
  await noLeak(work, cfg.key)
  assert.equal(settings.__errors + work.__errors, 0)
}

async function run() {
  assert.equal(process.env.QH_SETTINGS_LIVE, '1')
  const input = await payload()
  const url = new URL(input.link)
  assert.equal(url.protocol, 'http:')
  assert.equal(url.hostname, '127.0.0.1')
  assert.ok(url.port && input.link === url.origin + '/' + url.hash)
  assert.match(url.hash, /^#workbench\/[A-Za-z0-9_-]+$/)
  assert.match(input.provider, /^http:\/\/127\.0\.0\.1:\d+\/v1$/)
  assert.deepEqual([...new Set(input.models.map(m => m.kind))].sort(), Object.keys(kindLabel).sort(), 'the stand-in catalog is incomplete')
  const origin = url.origin
  const token = url.hash.slice('#workbench/'.length)
  const cfg = {
    ...input,
    origin,
    settings: `${origin}/#workbench/${token}/native-settings/general`,
    workspace: `${origin}/#workbench/${token}/native`,
  }
  const browser = await chromium.launch({
    headless: true,
    channel: 'chrome',
    args: [
      '--no-proxy-server',
      '--disable-background-networking',
      '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
    ],
  })
  try {
    const context = await contextOf(browser, origin)
    if (cfg.scenario === 'first') await first(browser, context, cfg)
    else if (cfg.scenario === 'reopen') await reopen(context, cfg)
    else throw Error('unknown scenario')
  } finally {
    await browser.close()
  }
}

run().then(
  () => process.stdout.write('ok'),
  (error) => {
    const line = String(error.stack).match(/settings-live\.cjs:(\d+):\d+/)?.[1] ?? '0'
    process.stdout.write(phase + ' ' + line)
    process.exitCode = 1
  },
)
