const { chromium } = require('playwright-core')
const assert = require('node:assert/strict')
const { resolve } = require('node:path')
const { pathToFileURL } = require('node:url')
const ts = require('typescript')
const { mountHost } = require('./host.cjs')
async function run() {
  const { preview } = await import('vite')
  const server = await preview({
    root: resolve('apps/playground'),
    configFile: false,
    preview: { host: '127.0.0.1', port: 0 },
  })
  const b = await chromium.launch({ channel: 'chrome' })
  const errors = []
  try {
    const p = await b.newPage({
      viewport: { width: 1320, height: 880 },
      reducedMotion: 'reduce',
      timezoneId: 'America/Los_Angeles',
    })
    p.setDefaultTimeout(8500)
    p.on('response', (r) => {
      if (r.status() >= 400) console.log(r.url(), r.status())
    })
    p.on('pageerror', (e) => errors.push(e.message))
    p.on('console', (e) => {
      if (e.type() === 'error') errors.push(e.text().slice(0, 200))
    })
    const url = server.resolvedUrls.local[0]
    await p.goto(url)
    const names = await p
      .locator('.directory nav a')
      .evaluateAll((nodes) => nodes.map((n) => n.hash.slice(1)))
    assert.equal(names.length, 42)
    const go = async (name) => {
      await p.evaluate((hash) => (location.hash = hash), name)
      await p.waitForFunction((n) => document.querySelector('article h1')?.textContent.startsWith(n), name)
    }
    const screenshot = async (name) => p.screenshot(process.env.QH_UI_TRANSIENT === '1' ? {} : { path: 'build/ui/' + name + '.png' })
    async function chooseSetting(id, value) {
      await p.locator('#' + id).click()
      await p.locator('[role="menu"] [data-value="' + value + '"]').click()
      await p.locator('#' + id + '[aria-expanded="false"]').waitFor()
    }
    const samples = new Map()
    await screenshot('quail-ui')
    for (const width of [1320, 380]) {
      await p.setViewportSize({ width, height: 880 })
      if (width === 380) await p.click('[aria-label="深色"]')
      for (const name of names) {
        await go(name)
        const sample = await p.innerText('.snippet code')
        assert(sample.includes(name) && !sample.includes('{undefined}'), name + ' sample')
        samples.set(resolve('build/ui', name + '.tsx').replaceAll('\\', '/'), sample)
        const compiled = ts.transpileModule(sample, {
          fileName: 'sample.tsx',
          compilerOptions: { jsx: ts.JsxEmit.ReactJSX },
          reportDiagnostics: true,
        })
        assert.equal(compiled.diagnostics.length, 0, name + ' invalid example')
        assert(await p.locator('.example').isVisible(), name + ' empty')
        const bad = await p.locator('main').evaluate((el) => el.scrollWidth - el.clientWidth)
        assert(bad <= 1, name + ' overflow ' + bad + ' at ' + width)
      }
      console.log(names.length, 'examples, snippets and width', width, 'OK')
    }
    await p.setViewportSize({ width: 1320, height: 880 })
    // Resolve the displayed snippets against the actual published types, in memory.
    const options = {
      moduleResolution: ts.ModuleResolutionKind.Bundler,
      jsx: ts.JsxEmit.ReactJSX,
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      skipLibCheck: true,
      strict: true,
      noEmit: true,
    }
    const host = ts.createCompilerHost(options)
    const read = host.readFile.bind(host)
    host.readFile = (file) => samples.get(file.replaceAll('\\', '/')) ?? read(file)
    const program = ts.createProgram([...samples.keys()], options, host)
    const diagnostics = ts.getPreEmitDiagnostics(program)
    assert.equal(diagnostics.length, 0, ts.formatDiagnostics(diagnostics, host))
    console.log(names.length, 'examples typechecked')
    const example = p.locator('.example')
    await go('ResizablePanel')
    const panel = example.getByRole('complementary', { name: '目录' })
    const handle = panel.getByRole('separator', { name: '调整目录宽度' })
    async function checkPanelWidth(width) {
      assert.equal(await handle.getAttribute('aria-valuenow'), String(width))
      assert.equal(await panel.evaluate((el) => el.offsetWidth), width)
    }
    await checkPanelWidth(140)
    for (const [key, width] of [['ArrowRight', 150], ['ArrowLeft', 140], ['Home', 80], ['End', 220], ['Enter', 140]]) {
      await handle.press(key)
      await checkPanelWidth(width)
    }
    const box = await handle.boundingBox()
    const x = box.x + box.width / 2
    const y = box.y + box.height / 2
    await p.mouse.move(x, y)
    await p.mouse.down()
    await p.mouse.move(x + 40, y, { steps: 4 })
    await p.mouse.up()
    await checkPanelWidth(180)
    await handle.dblclick()
    await checkPanelWidth(140)
    console.log('ResizablePanel keyboard, dragging and reset OK')
    await go('DataTable')
    await screenshot('quail-table')
    await example.getByRole('checkbox', { name: '选择 Atlas' }).check()
    await example.getByText('下一页').click()
    await example.getByText('文件', { exact: false }).first().click()
    await example.getByRole('searchbox').fill('at')
    assert(await example.getByRole('checkbox', { name: '选择 Atlas' }).isChecked())
    const grip = example.getByRole('separator').first()
    await grip.press('ArrowRight')
    assert.equal(await grip.getAttribute('aria-valuenow'), '150')
    await go('Tree')
    const first = example.getByRole('treeitem').first()
    assert.equal(await first.getAttribute('aria-checked'), 'mixed')
    await first.press('Space')
    assert.equal(await first.getAttribute('aria-checked'), 'true')
    await first.press('ArrowLeft')
    assert.equal(await example.getByRole('treeitem').count(), 1)
    await first.press('ArrowRight')
    await first.press('ArrowDown')
    assert.equal(await p.evaluate(() => document.activeElement.textContent.includes('main.tsx')), true)
    await go('DatePicker')
    const start = example.locator('input').first()
    await start.fill('2028-02-29')
    assert.equal(await start.inputValue(), '2028-02-29')
    await start.fill('2028-03-01')
    assert.match(await example.innerText(), /不可选/)
    await start.fill('2028-03-06')
    assert.match(await example.innerText(), /不能早于/)
    await go('ColorPicker')
    const hex = example.getByLabel('颜色值')
    await hex.fill('bad')
    assert.equal(await hex.getAttribute('aria-invalid'), 'true')
    await hex.press('Escape')
    assert.equal(await hex.inputValue(), '#3659c7cc')
    await example.getByRole('slider').press('End')
    await p.waitForFunction(() => document.querySelector('[aria-label=颜色值]').value === '#3659c7ff')
    await go('Upload')
    const file = (name) => ({ name, mimeType: 'text/plain', buffer: Buffer.from('test') })
    await example
      .locator('input')
      .setInputFiles([
        file('tiny.txt'),
        file('fail.txt'),
        { ...file('big.txt'), buffer: Buffer.alloc(5242881) },
      ])
    await example.getByText('取消').first().click()
    await example.getByText('已取消').waitFor()
    await example.getByText('文件过大').waitFor()
    await example.getByText('重试').first().click()
    await example.getByText('模拟失败').waitFor()
    await example.getByText('已完成').waitFor()
    console.log('DataTable Tree DatePicker ColorPicker Upload OK')
    await go('Select')
    for (const mode of [0, 1]) {
      if (mode) await p.click('[aria-label="组合模式"]')
      const btn = example.getByRole('button')
      await btn.click()
      const input = p.getByRole('menu').getByRole('searchbox')
      await input.press('ArrowDown')
      await p.keyboard.press('ArrowDown')
      await p.keyboard.press('Enter')
      assert.match(await btn.innerText(), /生产/)
      await btn.click()
      await input.fill('本')
      await input.press('Enter')
      assert.match(await btn.innerText(), /本地/)
      await btn.click()
      await p.keyboard.press('Escape')
      assert(await btn.evaluate((e) => e === document.activeElement))
    }
    await go('Collapse')
    await example.getByRole('textbox').fill('kept')
    await example.getByRole('button').click()
    assert.equal(await example.locator('[inert]').count(), 1)
    await example.getByRole('button').click()
    assert.equal(await example.getByRole('textbox').inputValue(), 'kept')
    await go('Dialog')
    await example.getByRole('button').click()
    await p.waitForSelector('dialog[open]')
    await p.keyboard.press('Escape')
    await p.waitForSelector('dialog', { state: 'hidden' })
    await go('Button')
    for (const [d, h] of [
      ['compact', 30],
      ['standard', 34],
      ['comfortable', 38],
    ]) {
      await p.selectOption('[aria-label="密度"]', d)
      assert.equal(await example.getByRole('button').evaluate((e) => e.offsetHeight), h)
    }
    await p.click('[aria-label="自定义"]')
    await p.click('[aria-label="#116856"]')
    assert.equal(
      await example.getByRole('button').evaluate((e) => getComputedStyle(e).backgroundColor),
      'rgb(17, 104, 86)',
    )
    await p.fill('[aria-label="搜索组件"]', '颜色')
    assert.equal(await p.locator('nav a').count(), 1)
    console.log('Select, Collapse, Dialog, theme controls and search OK')
    const outbound = []
    const recordOutbound = request => {
      if (new URL(request.url()).protocol !== 'file:') outbound.push(request.url())
    }
    p.on('request', recordOutbound)
    for (const file of ['index.html', 'settings.html', 'dist/index.html', 'dist/settings.html']) {
      const fragment = file.includes('settings') ? '#model' : '#workbench/invalid'
      await p.goto(pathToFileURL(resolve(file)).href + fragment)
      await p.getByRole('heading', { name: 'QuailHarness' }).waitFor()
      assert.equal(await p.locator('#composer, #qm-list, dialog').count(), 0)
    }
    p.off('request', recordOutbound)
    assert.deepEqual(outbound, [])
    console.log('Both file entries load offline without workbench or provider requests')
    const mock = await mountHost(p, { errors })
    await p.goto(mock.url)
    await p.locator('#composer[aria-busy=false] #entry:enabled').waitFor()
    await p.fill('#entry', '主题测试')
    await p.click('#settingsButton')
    await chooseSetting('appearance', 'dark')
    await chooseSetting('density', 'comfortable')
    await p.click('[aria-label="返回工作台"]')
    assert.equal(await p.inputValue('#entry'), '主题测试')
    await p.click('#model')
    assert.equal(await p.locator('[role=menu]').evaluate((el) => getComputedStyle(el).colorScheme), 'dark')
    await screenshot('quail-desktop-dark')
    await p.reload()
    assert.equal(await p.getAttribute('.q-theme', 'data-q-density'), 'comfortable')
    await p.click('#settingsButton')
    await chooseSetting('appearance', 'system')
    await p.emulateMedia({ colorScheme: 'dark' })
    const bg = () =>
      p.locator('#settings-general').evaluate((el) => getComputedStyle(el.closest('main')).backgroundColor)
    const dark = await bg()
    await p.emulateMedia({ colorScheme: 'light' })
    assert.notEqual(await bg(), dark)
    await chooseSetting('appearance', 'custom')
    await p.fill('#accent', '#4570cc')
    assert.equal(
      await p.locator('.q-theme').evaluate((e) => getComputedStyle(e).getPropertyValue('--q-accent')),
      '#4570cc',
    )
    assert.deepEqual(errors, [])
    console.log('Hosted appearance settings, persistence, system changes and drafts OK')
    await p.close()
    await require('./windows.cjs')(b)
    await require('./update.cjs')(b)
    await require('../startup-workbench.cjs')(b)
    await require('../incremental-workbench.cjs')(b)
    await require('../context-workbench.cjs')(b)
    await require('../file-references-workbench.cjs')(b)
  } finally {
    await b.close()
    await server.close()
  }
}
run().catch((e) => {
  console.error(e)
  process.exit(1)
})
