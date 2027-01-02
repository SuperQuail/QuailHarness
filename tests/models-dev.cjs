// npm run build && node tests/models-dev.cjs
// Fully offline: serve only local dist files and mock /api/workbench.
const assert = require('node:assert/strict')
const { chromium } = require('playwright-core')

const providerID = 'provider-models'
const knownID = 'known-model'
const unknownID = 'unknown-model'

async function run() {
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
    const page = await browser.newPage({ reducedMotion: 'reduce' })
    page.setDefaultTimeout(10000)
    const errors = []
    const foreign = []
    const saves = []
    const hints = []
    const discoveries = []
    page.on('pageerror', e => errors.push(e.message))
    page.on('dialog', d => {
      errors.push(d.type())
      void d.dismiss()
    })

    const settings = {
      version: 1,
      configured: [providerID],
      maxPermission: '工作区读写',
      presets: [],
      speechAdapters: [],
      projects: [],
      model: '',
      document: {
        preferences: {
          fontSize: 14, sendKey: 'Enter', permission: '工作区读写', mode: '独立会话',
          roles: [], memory: false, asrAdapter: '', tts: '', voiceId: '', rate: '1×',
        },
        catalog: {
          providers: [{
            id: providerID,
            name: '离线兼容提供商',
            protocol: 'compatible',
            url: 'https://provider.invalid/v1',
            enabled: true,
            models: [],
          }],
          defaultModel: '',
        },
        appearance: { mode: 'light', density: 'standard', accent: '#3756b9', radius: 6 },
        memories: [],
        channels: {},
      },
    }
    const site = 'http://127.0.0.1:19288'
    const api = site + '/api/workbench'

    await page.route('**/*', async route => {
      const request = route.request()
      const url = new URL(request.url())
      if (url.origin !== site) {
        foreign.push(request.url())
        return route.abort()
      }
      if (url.pathname === '/') return route.fulfill({ path: 'dist/index.html' })
      if (url.pathname === '/app.js' || url.pathname === '/app.css') {
        return route.fulfill({ path: 'dist' + url.pathname })
      }
      if (url.pathname !== '/api/workbench') return route.fulfill({ status: 204 })
      assert.equal(request.method(), 'POST')
      const q = request.postDataJSON()
      switch (q.op) {
        case 'watchState':
          assert.deepEqual(Object.keys(q).sort(), ['after', 'op'])
          assert.equal(q.after, 1)
          return route.fulfill({ contentType: 'application/x-ndjson', body: JSON.stringify({ kind: 'ready', revision: q.after }) + '\n' })
        case 'bootstrap': return route.fulfill({ json: { revision: 1, workspaces: [], projects: [], model: '' } })
        case 'botSnapshot': return route.fulfill({ json: { botMessages: [], items: [] } })
        case 'settingsGet':
          return route.fulfill({ json: settings })
        case 'settingsSave': {
          assert.equal(q.version, settings.version)
          assert.ok(q.document && Array.isArray(q.document.catalog?.providers))
          settings.version++
          saves.push(q.document)
          settings.document = q.document
          return route.fulfill({ json: settings })
        }
        case 'settingsModelHints': {
          assert.equal(q.providerID, providerID)
          assert.equal(typeof q.name, 'string')
          hints.push(q)
          const detail = q.name === knownID
            ? { id: q.name, tools: true, vision: true, reasoning: true, context: 128000, output: 8192 }
            : { id: q.name }
          return route.fulfill({ json: { detail } })
        }
        case 'settingsDiscover':
          assert.equal(q.providerID, providerID)
          discoveries.push(q)
          return route.fulfill({
            json: {
              models: [knownID, 'second-model', 'plain'],
              details: [
                { id: knownID, kind: 'chat', tools: true, context: 128000 },
                { id: 'second-model', kind: 'chat', tools: true, context: 128000, vision: true },
                { id: 'plain', kind: 'chat', tools: discoveries.length > 1 },
              ],
            },
          })
        default:
          errors.push('unexpected op: ' + q.op)
          return route.fulfill({ status: 400, json: { error: 'unexpected op' } })
      }
    })

    const button = name => page.getByRole('button', { name, exact: true })
    const committed = () => page.locator('aside header span[role="status"]').waitFor({ state: 'detached' })
    const savedModels = () => {
      const item = saves.at(-1)?.catalog.providers.find(p => p.id === providerID)
      assert.ok(item, 'provider missing from saved catalog')
      return item.models
    }
    const modelFor = (models, request) => models.find(m => m.request === request)
    const row = request => page.locator('#qm-list [data-ref]').filter({ hasText: request })

    await page.goto(site + '/#workbench/probe/settings/model')
    await button('添加模型').waitFor()
    await button('获取模型').waitFor()
    assert.equal(await page.locator('#qm-name').inputValue(), '离线兼容提供商')
    assert.equal(await page.locator('#qm-list [data-ref]').count(), 0)

    // An unknown ID returns only {detail:{id}}; a known ID fills chat capabilities.
    await button('添加模型').click()
    const form = page.getByRole('dialog', { name: '添加模型' })
    await form.locator('#qm-request').waitFor()
    const unknownAnswer = page.waitForResponse(response =>
      response.url() === api &&
      response.request().postDataJSON()?.op === 'settingsModelHints' &&
      response.request().postDataJSON()?.name === unknownID)
    await form.locator('#qm-request').fill(unknownID)
    await unknownAnswer
    await form.locator('#qm-request').fill(knownID)
    await page.waitForFunction(() => {
      const value = id => document.getElementById(id)?.value
      const pressed = id => document.getElementById(id)?.getAttribute('aria-pressed') === 'true'
      return value('qm-context') === '128000' && value('qm-output') === '8192' &&
        pressed('qm-tools') && pressed('qm-vision') && pressed('qm-reasoning')
    })

    // A manual capability change must win over the hint and survive saving.
    await form.locator('#qm-tools').click()
    assert.equal(await form.locator('#qm-tools').getAttribute('aria-pressed'), 'false')
    assert.equal(await form.locator('#qm-vision').getAttribute('aria-pressed'), 'true')
    assert.equal(await form.locator('#qm-reasoning').getAttribute('aria-pressed'), 'true')
    const beforeManualSave = saves.length
    await form.getByRole('button', { name: '保存模型', exact: true }).click()
    await form.waitFor({ state: 'detached' })
    await committed()
    assert.ok(saves.length > beforeManualSave)
    const manual = modelFor(savedModels(), knownID)
    assert.ok(manual, 'manual model was not saved')
    assert.equal(manual.kind, 'chat')
    assert.equal(manual.tools, false)
    assert.equal(manual.vision, true)
    assert.equal(manual.reasoning, true)
    assert.equal(manual.context, 128000)
    assert.equal(manual.output, 8192)
    await row(knownID).waitFor()

    // Discovery runs through the host and keeps declared true and false flags.
    const beforeDiscover = discoveries.length
    await button('获取模型').click()
    const discover = page.getByRole('dialog', { name: '获取模型' })
    await discover.getByText('second-model', { exact: true }).waitFor()
    await discover.getByText('plain', { exact: true }).waitFor()
    await discover.locator('[data-act=select-all]').click()
    await discover.locator('[data-act=add-models]').click()
    await discover.waitFor({ state: 'detached' })
    await committed()
    assert.ok(discoveries.length > beforeDiscover)

    const models = savedModels()
    assert.equal(models.length, 3)
    const savedManual = modelFor(models, knownID)
    const second = modelFor(models, 'second-model')
    const plain = modelFor(models, 'plain')
    assert.equal(savedManual?.tools, false)
    assert.equal(savedManual?.context, 128000)
    assert.equal(savedManual?.output, 8192)
    assert.equal(second?.kind, 'chat')
    assert.equal(second?.tools, true)
    assert.equal(second?.vision, true)
    assert.equal(second?.context, 128000)
    assert.equal(plain?.kind, 'chat')
    assert.equal(plain?.tools, false)

    await row('second-model').waitFor()
    await row('plain').waitFor()
    assert.match(await row('second-model').innerText(), /工具调用/)
    assert.doesNotMatch(await row('plain').innerText(), /工具调用/)
    assert.doesNotMatch(await row(knownID).innerText(), /工具调用/)

    assert.deepEqual(savedManual.overrides, ['tools'])
    // Reload, then apply only the recognized changes for an existing model.
    // A model with an explicit off switch must not offer to change that switch.
    await page.reload()
    await button('获取模型').click()
    const update = discover.locator('[data-request="plain"] [data-act=update-capabilities]')
    await update.waitFor()
    assert.equal(await discover.locator(`[data-request="${knownID}"] [data-act=update-capabilities]`).count(), 0)
    assert.equal(modelFor(savedModels(), 'plain').tools, false)
    await update.click()
    await update.waitFor({ state: 'detached' })
    await committed()
    assert.equal(modelFor(savedModels(), 'plain').tools, true)
    assert.equal(modelFor(savedModels(), 'plain').id, plain.id)
    assert.equal(modelFor(savedModels(), knownID).tools, false)
    assert.ok(hints.some(q => q.providerID === providerID && q.name === knownID))
    assert.deepEqual(foreign, [], 'settings page requested a non-workbench origin')
    assert.deepEqual(errors, [])
    console.log('模型能力提示回填、手动覆盖保存、批量导入能力与纯宿主请求通过')
  } finally {
    await browser.close()
  }
}

run().catch(e => { console.error(e); process.exitCode = 1 })
