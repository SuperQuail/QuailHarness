const { chromium } = require('playwright-core')
const assert = require('node:assert/strict')
const { pathToFileURL } = require('node:url')
const { resolve } = require('node:path')

async function run() {
  const browser = await chromium.launch({ channel: 'chrome' })
  try {
    const page = await browser.newPage({ viewport: { width: 1160, height: 760 } })
    const errors = []
    page.on('pageerror', (e) => errors.push(e.message))
    page.setDefaultTimeout(4000)
    await page.goto(process.argv[2] || pathToFileURL(resolve('index.html')).href)
    const scroll = page.locator('#scroll')
    const rail = page.locator('#scroll ~ [data-scrollbar=vertical]')
    const thumb = rail.locator('div')
    const pos = () => scroll.evaluate((e) => e.scrollTop)
    const visible = () =>
      page.waitForFunction(() => getComputedStyle(document.querySelector('#scroll ~ [data-scrollbar=vertical]')).opacity === '1')
    const faded = () =>
      page.waitForFunction(() => getComputedStyle(document.querySelector('#scroll ~ [data-scrollbar=vertical]')).opacity === '0')
    await rail.waitFor({ state: 'visible' })
    assert.ok(
      await scroll.evaluate(
        (e) =>
          e.scrollHeight > e.clientHeight &&
          e.clientWidth === e.offsetWidth &&
          getComputedStyle(e).scrollbarWidth === 'none',
      ),
    )
    await faded()
    const r = await rail.boundingBox(),
      x = r.x + r.width / 2
    const t = await thumb.boundingBox()
    await page.mouse.move(x, t.y + 15)
    await visible()
    await page.mouse.down()
    await page.mouse.move(x - 60, r.y + r.height - 1, { steps: 8 })
    await page.mouse.up()
    await page.waitForFunction(() => {
      const e = document.querySelector('#scroll')
      return e.scrollTop >= e.scrollHeight - e.clientHeight - 1
    })
    await faded()
    await page.mouse.move(x, r.y + r.height - 20)
    await page.mouse.wheel(0, -130)
    await page.waitForFunction(() => {
      const e = document.querySelector('#scroll')
      return e.scrollTop < e.scrollHeight - e.clientHeight - 100
    })
    await page.mouse.click(x, r.y + 1)
    assert.equal(await pos(), 0)
    await page.mouse.move(x - 80, r.y + 100)
    await page.mouse.wheel(0, 100)
    await visible()
    await page.waitForFunction(() => document.querySelector('#scroll').scrollTop >= 99)
    await faded()
    await scroll.focus()
    await page.keyboard.press('Home')
    await page.waitForFunction(() => document.querySelector('#scroll').scrollTop === 0)
    await page.locator('[data-action=step][aria-expanded=false]').first().click()
    await page.waitForFunction(
      (h) => document.querySelector('#scroll ~ [data-scrollbar=vertical] div').getBoundingClientRect().height < h,
      t.height,
    )
    await scroll.evaluate((e) => (e.scrollTop = 177))
    await page.waitForFunction(() => document.querySelector('#scroll ~ [data-scrollbar=vertical]').dataset.scrolling)
    const select = id => page.click(`#rail section [data-action=session][data-id="${id}"]`)
    await select('s2')
    assert.equal(await page.innerText('#title'), '设置弹窗字体同步')
    assert.equal(await pos(), 0)
    await select('s1')
    await rail.waitFor({ state: 'visible' })
    assert.equal(await pos(), 177)
    await page.click('#titlebar [data-action=bot]')
    await rail.waitFor({ state: 'hidden' })
    await select('s1')
    await rail.waitFor({ state: 'visible' })
    assert.equal(await pos(), 177)
    await page.setViewportSize({ width: 650, height: 560 })
    await page.waitForFunction(() => {
      const el = document.querySelector('#scroll'),
        rail = document.querySelector('#scroll ~ [data-scrollbar=vertical]')
      return (
        Math.abs(
          rail.firstElementChild.getBoundingClientRect().height -
            (rail.clientHeight * el.clientHeight) / el.scrollHeight,
        ) < 1
      )
    })
    await page.mouse.move(644, 180)
    await visible()
    if (process.env.QH_UI_TRANSIENT !== '1') await page.screenshot({ path: '.react-check/scrollbar.png' })
    const entry = page.locator('#entry')
    await entry.fill('多行输入\n'.repeat(30))
    await entry.hover()
    const floating = page.locator('.window-scrollbars [data-scrollbar=vertical]')
    await floating.waitFor({ state: 'visible' })
    const input = await entry.boundingBox()
    const bar = await floating.boundingBox()
    assert.ok(Math.abs(input.x + input.width - bar.x - bar.width) < 2)
    assert.equal(await entry.evaluate(el => getComputedStyle(el).scrollbarWidth), 'none')
    await page.mouse.click(bar.x + bar.width / 2, bar.y + 1)
    assert.equal(await entry.evaluate(el => el.scrollTop), 0)
    await page.mouse.wheel(0, 130)
    await page.waitForFunction(() => document.querySelector('#entry').scrollTop > 100)
    await page.emulateMedia({ forcedColors: 'active' })
    await floating.waitFor({ state: 'hidden' })
    assert.equal(await entry.evaluate(el => getComputedStyle(el).scrollbarWidth), 'auto')
    assert.deepEqual(errors, [])
    console.log('滑块拖动、轨道点击、滚轮、键盘、自动隐藏、内容折叠、项目会话与 Quail Bot 切换、窗口缩放通过')
  } finally {
    await browser.close()
  }
}
run().catch((e) => {
  console.error(e)
  process.exitCode = 1
})
