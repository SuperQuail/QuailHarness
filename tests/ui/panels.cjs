const { chromium } = require('playwright-core')
const { mountHost } = require('./host.cjs')
const assert = require('node:assert/strict')

async function checkResize(browser) {
  const p = await browser.newPage({ viewport: { width: 1400, height: 800 }, reducedMotion: 'reduce' })
  p.setDefaultTimeout(8000)
  const errors = []
  p.on('pageerror', e => errors.push(e.message))
  const { url, settings } = await mountHost(p, { errors })
  await p.goto(url)
  await p.waitForSelector('#composer[aria-busy=false] #entry:enabled')
  const rail = p.locator('#rail')
  const detail = p.locator('#detail')
  const left = rail.getByRole('separator', { name: '调整项目栏宽度' })
  const right = detail.getByRole('separator', { name: '调整右侧面板宽度' })
  async function waitForWidth() {
    const { left, right } = await p.evaluate(() => ({
      left: document.getElementById('rail').offsetWidth,
      right: document.getElementById('detail').offsetWidth,
    }))
    const deadline = Date.now() + 5000
    while ((settings.document.appearance.railWidth !== left ||
      settings.document.appearance.detailWidth !== right) && Date.now() < deadline) {
      await p.waitForTimeout(30)
    }
    assert.equal(settings.document.appearance.railWidth ?? 230, left)
    assert.equal(settings.document.appearance.detailWidth ?? 300, right)
  }
  async function sizes(a, b, c) {
    await p.waitForFunction(expected => ['rail', 'main', 'detail'].every((id, i) =>
      document.getElementById(id)?.offsetWidth === expected[i]), [a, b, c])
    assert.equal(await p.evaluate(() => document.documentElement.scrollWidth), p.viewportSize().width)
  }
  async function drag(handle, distance) {
    await handle.hover()
    const { x, y, width, height } = await handle.boundingBox()
    assert.equal(await handle.evaluate(el => getComputedStyle(el).cursor), 'col-resize')
    const line = () => handle.evaluate(el => {
      const style = getComputedStyle(el, '::after')
      return { color: style.backgroundColor, opacity: Number(style.opacity) }
    })
    const hover = await line()
    assert.ok(hover.opacity > 0 && hover.opacity < 1)
    await p.mouse.down()
    assert.deepEqual(await line(), hover)
    await p.mouse.move(x + width / 2 + distance, y + height / 2, { steps: 5 })
    assert.deepEqual(await line(), hover)
    await p.mouse.up()
  }
  await sizes(230, 870, 300)
  await p.fill('#entry', '拖动时保留草稿')
  await drag(left, -125)
  await drag(right, 130)
  await sizes(180, 980, 240)
  await drag(left, 160)
  await drag(right, -180)
  await sizes(340, 640, 420)
  assert.equal(await p.inputValue('#entry'), '拖动时保留草稿')
  await waitForWidth()
  await p.reload()
  await sizes(340, 640, 420)
  await p.setViewportSize({ width: 1180, height: 800 })
  await sizes(340, 480, 360)
  await p.setViewportSize({ width: 1400, height: 800 })
  await sizes(340, 640, 420)
  await drag(right, -300)
  await sizes(340, 480, 580)
  await right.press('ArrowRight')
  await sizes(340, 490, 570)
  await p.click('#inspect')
  await sizes(340, 1060, 570)
  assert.equal(await right.count(), 0)
  await p.click('#inspect')
  await sizes(340, 490, 570)
  await right.dblclick()
  await left.press('End')
  await sizes(620, 480, 300)
  await p.click('#expand')
  await sizes(620, 1100, 300)
  assert.equal(await left.count(), 0)
  await p.click('#expand')
  await left.dblclick()
  await sizes(230, 870, 300)
  await waitForWidth()
  await p.reload()
  await sizes(230, 870, 300)
  await p.setViewportSize({ width: 980, height: 760 })
  await p.click('#inspect')
  await right.press('End')
  await sizes(230, 750, 740)
  await right.dblclick()
  await sizes(230, 750, 300)
  await p.click('#inspect')
  await p.setViewportSize({ width: 390, height: 760 })
  await p.click('#expand')
  await left.press('End')
  await sizes(358, 390, 300)
  await p.click('#expand')
  await p.click('#inspect')
  await right.press('End')
  await sizes(358, 390, 358)
  assert.deepEqual(errors, [])
  await p.close()
  console.log('Panel drag, bounds, persistence, reset, collapse and narrow overlays OK')
}

async function run() {
  const b = await chromium.launch({ channel: 'chrome' })
  try {
    await checkResize(b)
    for (const [width, reducedMotion] of [
      [1330, 'no-preference'],
      [670, 'no-preference'],
      [1180, 'reduce'],
      [860, 'reduce'],
    ]) {
      const p = await b.newPage({ viewport: { width, height: 760 }, reducedMotion })
      p.setDefaultTimeout(8000)
      const errors = []
      p.on('pageerror', (e) => errors.push(e.message))
      const { url } = await mountHost(p, { errors })
      await p.goto(url)
      await p.waitForSelector('#composer[aria-busy=false] #entry:enabled')
      const sample = async (selector, box, axis) =>
        p.evaluate(
          async ([selector, box, axis]) => {
            const elem = document.querySelector(selector)
            const target = () => box ? document.querySelector(box) : elem.nextElementSibling
            const coord = () => target()?.getBoundingClientRect()[axis] ?? 0
            const values = [coord()]
            elem.click()
            // The first paint can be delayed while the browser is busy.
            await new Promise(requestAnimationFrame)
            values.push(coord())
            const start = performance.now()
            do {
              await new Promise(requestAnimationFrame)
              values.push(coord())
            } while (performance.now() - start < 300 ||
              (performance.now() - start < 1500 && target()?.getAnimations().some(a => a.playState === 'running')))
            return values
          },
          [selector, box, axis],
        )
      for (const [button, panel, edge, breakpoint] of [
        ['#expand', '#rail', 'left', 860],
        ['#inspect', '#detail', 'right', 1180],
      ]) {
        const overlay = width < breakpoint
        const main = await p.locator('#main').boundingBox()
        const a = await sample(button, panel, edge)
        const mid = await p.locator('#main').boundingBox()
        const z = await sample(button, panel, edge)
        assert.equal(main.width === mid.width, overlay)
        for (const row of [a, z]) {
          assert.ok(Math.abs(row[0] - row.at(-1)) > 200, panel + ' at ' + width + ': ' + row.join(', '))
          const between = row.filter((v) => Math.abs(v - row[0]) > 1 && Math.abs(v - row.at(-1)) > 1)
          assert.equal(between.length > 0, reducedMotion !== 'reduce')
        }
        assert.equal(a[0], z.at(-1))
        assert.equal(await p.locator(panel).isVisible(), !overlay)
      }
      await p.evaluate(async () => {
        for (let i = 0; i < 6; i++) {
          document.querySelector('#expand').click()
          await new Promise(requestAnimationFrame)
        }
      })
      await p.waitForTimeout(260)
      assert.equal(await p.locator('#rail').isVisible(), width >= 860)
      assert.deepEqual(errors, [])
      console.log(width, reducedMotion, 'OK')
      await p.close()
    }
  } finally {
    await b.close()
  }
}
run().catch((e) => {
  console.error(e)
  process.exitCode = 1
})
