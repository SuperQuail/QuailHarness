const { chromium } = require('playwright-core')
const { resolve } = require('node:path')
const { pathToFileURL } = require('node:url')
const assert = require('node:assert/strict')

async function run() {
  const browser = await chromium.launch({ channel: 'chrome' })
  try {
    const p = await browser.newPage({ viewport: { width: 1264, height: 760 } })
    p.setDefaultTimeout(3500)
    const errors = []
    p.on('pageerror', (e) => errors.push(e.message))
    const url = process.argv[2] || pathToFileURL(resolve('index.html')).href
    const click = (name) => p.getByRole('button', { name, exact: true }).click()
    await p.goto(url)
    const previewControls = p.locator('#titlebar [role=group] button')
    await previewControls.first().waitFor()
    assert.deepEqual(await previewControls.evaluateAll(nodes => nodes.map(el => el.getAttribute('aria-label'))),
      ['最小化窗口', '最大化窗口', '关闭窗口'])
    await click('最大化窗口')
    await click('还原窗口')
    await p.waitForFunction(() => !document.fullscreenElement)
    await p.fill('#entry', '保留草稿')
    await p.locator('#detail').getByRole('heading', { name: '任务', exact: true }).waitFor()
    await p.locator('#scroll').evaluate((e) => {
      e.scrollTop = 75
    })
    const y = await p.locator('#scroll').evaluate((e) => e.scrollTop)
    await p.click('#settingsButton')
    await p.waitForSelector('#settings-general')
    assert.ok(!(await p.isVisible('#entry')))
    await p.click('[data-v="13"]')
    await click('最小化窗口')
    await click('还原设置窗口')
    await click('返回工作台')
    await p.waitForSelector('#entry')
    assert.equal(await p.inputValue('#entry'), '保留草稿')
    assert.equal(await p.locator('#scroll').evaluate((e) => e.scrollTop), y)
    assert.equal(await p.getAttribute('#inspect', 'aria-expanded'), 'true')
    await p.click('#inspect')
    await p.click('#model')
    await p.getByRole('menu').waitFor()
    assert.equal(await p.getByText('管理提供商与模型').count(), 0)
    await p.keyboard.press('Escape')
    await p.click('#settingsButton')
    await p.click('[data-sec=model]')
    await p.waitForSelector('#settings-model')
    // 独立原型仍只有四个示例提供商，且不会把密钥写回输入框。
    assert.equal(await p.locator('#providerItems [data-provider]').count(), 4)
    assert.equal(await p.locator('dialog').count(), 0)
    assert.equal(await p.inputValue('#qm-key'), '')
    await click('关闭窗口')
    await p.waitForSelector('#entry')
    await click('最小化窗口')
    await click('还原 QuailHarness')
    await click('关闭窗口')
    const exitDialog = p.getByRole('dialog', { name: '退出 QuailHarness？' })
    await exitDialog.waitFor()
    assert.equal(await exitDialog.getByRole('button').count(), 2)
    assert.equal(await exitDialog.locator('header').evaluate(el => getComputedStyle(el).borderBottomWidth), '0px')
    assert.equal(await p.evaluate(() => document.activeElement.id), 'cancelExit')
    await p.keyboard.press('Escape')
    await exitDialog.waitFor({ state: 'hidden' })
    assert.equal(await p.inputValue('#entry'), '保留草稿')
    await click('关闭窗口')
    await click('取消')
    await exitDialog.waitFor({ state: 'hidden' })
    await click('关闭窗口')
    await click('退出')
    await click('重新打开 QuailHarness')
    const home = p.locator('#titlebar [data-action=bot]')
    await p.click('#expand')
    await p.locator('#rail').waitFor({ state: 'hidden' })
    const resting = await home.evaluate(el => getComputedStyle(el).backgroundColor)
    await home.click()
    await p.mouse.move(360, 160)
    await p.locator('#titlebar [data-action=bot][aria-current=page]').waitFor()
    assert.equal(await p.locator('#rail').isVisible(), false)
    assert.equal(await p.locator('#main > header #title').count(), 0)
    await p.waitForFunction(bg => {
      const el = document.querySelector('#titlebar [data-action=bot][aria-current=page]')
      return el && !el.matches(':hover') && !el.getAnimations().length && getComputedStyle(el).backgroundColor !== bg
    }, resting)
    await p.click('#expand')
    await p.fill('#entry', '返回后继续派发')
    const workspaceHash = new URL(p.url()).hash
    await p.click('#settingsButton')
    await p.click('[data-sec="voice"]')
    await p.goBack()
    await p.waitForSelector('#entry')
    assert.equal(await p.getAttribute('#titlebar [data-action=bot]', 'aria-current'), 'page')
    assert.equal(await p.inputValue('#entry'), '返回后继续派发')
    await p.goForward()
    await p.waitForSelector('#settings-voice')
    await click('关闭窗口')
    await p.waitForSelector('#entry')
    await p.waitForFunction(hash => location.hash === hash, workspaceHash)
    assert.equal(await p.innerText('#titlebar [data-action=bot][aria-current=page]'), 'QuailHarness')
    assert.equal(await p.inputValue('#entry'), '返回后继续派发')
    await p.click('#settingsButton')
    await p.setViewportSize({ width: 876, height: 600 })
    await p.waitForSelector('#settings-general')
    await p.screenshot(process.env.QH_UI_TRANSIENT === '1' ? {} : { path: '.react-check/settings-clean.png' })
    assert.equal(p.context().pages().length, 1)
    await p.goto(new URL('settings.html#model', url).href)
    await p.waitForSelector('#model h2')
    assert.equal(await home.count(), 0)
    assert.equal(await p.locator('#providerItems [data-provider]').count(), 4)
    assert.equal(await p.inputValue('#qm-key'), '')
    await click('关闭窗口')
    await p.waitForSelector('#entry')
    // Mock a denied action and a subsequent OS-initiated maximize/restore.
    await p.addInitScript(() => {
      window.replies = []
      window.fetch = async (_, request) => {
        const body = JSON.parse(request?.body || '{}')
        if (body.op === 'windowDecision') {
          window.replies.push([body.key, body.decision])
          return new Response('{"ok":true}')
        }
        return new Response('{}', { status: 403 })
      }
    })
    for (const route of ['native', 'native-settings/context']) {
      await p.goto('about:blank')
      await p.goto(new URL('#workbench/test/' + route, url).href)
      const buttons = p.locator('#titlebar [role=group] button')
      await buttons.first().waitFor()
      const labels = () => buttons.evaluateAll(nodes => nodes.map(node => node.getAttribute('aria-label')))
      assert.deepEqual(await labels(), ['最小化窗口', '最大化窗口', '关闭窗口'])
      await buttons.nth(1).click()
      assert.equal((await labels())[1], '最大化窗口')
      for (const maximized of [true, false]) {
        await p.evaluate(value => {
          document.documentElement.toggleAttribute('data-qh-maximized', value)
          window.dispatchEvent(new Event('qh:maximized'))
        }, maximized)
        await p.getByRole('button', { name: maximized ? '还原窗口' : '最大化窗口' }).waitFor()
      }
      await p.evaluate(() => {
        window.addEventListener('qh:before-settings-close', e => e.preventDefault())
        for (let i = 0; i < 2; i++) {
          document.documentElement.setAttribute('data-qh-close', 'challenge')
          window.dispatchEvent(new Event('qh:close'))
        }
      })
      if (route === 'native') {
        await exitDialog.waitFor()
        assert.equal(await exitDialog.count(), 1)
        await p.keyboard.press('Escape')
        await exitDialog.waitFor({ state: 'hidden' })
        assert.deepEqual(await p.evaluate(() => window.replies), [['challenge', 'cancel']])
      } else {
        await p.waitForFunction(() => window.replies.length > 0)
        assert.equal(await exitDialog.count(), 0)
        assert.deepEqual(await p.evaluate(() => window.replies), [['challenge', 'blocked']])
      }
    }
    assert.deepEqual(errors, [])
    console.log('窗口按钮、设置返回、草稿、滚动、任务页、模型管理、Quail Bot 与设置页之间前进后退及独立设置页通过')
  } finally {
    await browser.close()
  }
}
run().catch((e) => {
  console.error(e)
  process.exitCode = 1
})
