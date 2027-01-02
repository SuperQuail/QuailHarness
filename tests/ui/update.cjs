const assert = require('node:assert/strict')
const { mountHost } = require('./host.cjs')

module.exports = async function update(browser) {
  const page = await browser.newPage({ viewport: { width: 1280, height: 750 } })
  try {
    page.setDefaultTimeout(8500)
    const errors = []
    page.on('pageerror', e => errors.push(e.message))
    const { url, calls } = await mountHost(page, { errors })
    const downloads = []
    const replies = []
    let reject = false
    await page.route('**/api/workbench', route => {
      const q = route.request().postDataJSON()
      if (q.op === 'windowDecision') {
        replies.push(q)
        return route.fulfill({ json: { ok: true } })
      }
      if (q.op !== 'desktopUpdate') return route.fallback()
      downloads.push(q)
      return reject ? route.fulfill({ status: 409, json: { error: 'private error' } }) : route.fulfill({ json: { ok: true } })
    })
    const pill = page.locator('#titlebar button[data-action=update]')
    const status = (phase, percent = 0) => page.evaluate(({ phase, percent }) => {
      window.qhUpdateKey = () => navigator.userActivation.isActive ? 'test-click' : ''
      document.documentElement.dataset.qhUpdate = JSON.stringify({ phase, version: 'v1.2.3', percent })
      window.dispatchEvent(new Event('qh:update'))
    }, { phase, percent })
    const label = text => page.waitForFunction(text => document.querySelector('[data-action=update]')?.textContent === text, text)
    await page.goto(url)
    await page.locator('#entry:enabled').waitFor()
    await status('available')
    assert.equal(await pill.count(), 0)
    await page.goto('about:blank')
    await page.goto(url + '/native')
    await page.locator('#entry:enabled').waitFor()
    assert.equal(await pill.count(), 0)
    assert.deepEqual(downloads, [])
    await status('available')
    await label('更新')
    const layout = await pill.evaluate(el => {
      const next = el.nextElementSibling?.querySelector('button')
      const box = el.getBoundingClientRect()
      const minimize = next.getBoundingClientRect()
      const style = getComputedStyle(el)
      return {
        name: next.getAttribute('aria-label'),
        gap: minimize.left - box.right,
        centered: Math.abs(box.top + box.height / 2 - minimize.top - minimize.height / 2) < 1,
        drag: style.getPropertyValue('-webkit-app-region'),
        wails: style.getPropertyValue('--wails-draggable').trim(),
        rounded: parseFloat(style.borderRadius) >= box.height / 2,
      }
    })
    assert.equal(layout.name, '最小化窗口')
    assert.ok(layout.gap >= 0 && layout.gap <= 8 && layout.centered && layout.rounded)
    assert.equal(layout.drag, 'no-drag')
    assert.equal(layout.wails, 'no-drag')
    await status('')
    await pill.waitFor({ state: 'detached' })
    await status('available')
    await pill.click()
    await label('0%')
    assert.equal(await pill.isDisabled(), true)
    await pill.evaluate(el => el.click())
    for (const p of [0, 42, 100]) {
      await status('downloading', p)
      await label(p + '%')
      assert.equal(await pill.getAttribute('aria-label'), '正在下载更新 ' + p + '%')
      assert.equal(await pill.locator('[aria-hidden]').evaluate(el => el.style.width), p + '%')
    }
    assert.deepEqual(downloads, [{ op: 'desktopUpdate', key: 'test-click' }])
    await status('retry')
    await label('重试')
    reject = true
    await pill.click()
    await label('重试')
    assert.equal((await page.innerText('body')).includes('private error'), false)
    reject = false
    await pill.press('Enter')
    await label('0%')
    await status('downloading', 100)
    await label('100%')
    await status('installing', 100)
    await label('安装中')
    assert.equal(await pill.isDisabled(), true)
    const saved = page.waitForResponse(r => r.url().endsWith('/api/workbench') && r.request().postDataJSON().op === 'windowDecision')
    await page.evaluate(() => {
      document.documentElement.dataset.qhClose = 'update-ticket'
      window.dispatchEvent(new Event('qh:close'))
    })
    await saved
    assert.deepEqual(replies, [{ op: 'windowDecision', key: 'update-ticket', decision: 'saved' }])
    assert.equal(await page.locator('#exitDialog').count(), 0)
    assert.equal(downloads.length, 3)
    assert.deepEqual(calls.filter(q => q.op === 'window'), [])
    assert.deepEqual(errors, [])
    console.log('桌面更新胶囊位置、非拖拽点击、百分比、失败重试和退出前保存通过')
  } finally {
    await page.close()
  }
}
