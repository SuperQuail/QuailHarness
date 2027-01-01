const { chromium } = require('playwright-core')
const { pathToFileURL } = require('node:url')
const { resolve } = require('node:path')
const assert = require('node:assert/strict')

async function run() {
  const b = await chromium.launch({ channel: 'chrome' })
  try {
    for (const reducedMotion of ['no-preference', 'reduce']) {
      const p = await b.newPage({ viewport: { width: 1150, height: 760 }, reducedMotion })
      p.setDefaultTimeout(4500)
      const errors = []
      p.on('pageerror', (e) => errors.push(e.message))
      await p.goto(process.argv[2] || pathToFileURL(resolve('index.html')).href)
      await p.waitForSelector('#model')
      const frames = await p.evaluate(async () => {
        const records = []
        const sample = async (label, selector) => {
          document.querySelector(selector).click()
          const start = performance.now()
          do {
            await new Promise(requestAnimationFrame)
            const menu = document.querySelector('[role=menu]')
            const group = menu.querySelector('[role=menuitem][aria-expanded]')
            const list = group.nextElementSibling
            const row = list?.getBoundingClientRect()
            const box = menu.getBoundingClientRect()
            records.push({
              label,
              time: Math.round(performance.now() - start),
              opacity: Number(getComputedStyle(menu).opacity),
              width: box.width,
              height: box.height,
              bottom: box.bottom,
              group: row?.height ?? 0,
              top: group.getBoundingClientRect().top,
            })
          } while (performance.now() - start < 360)
        }
        await sample('menu', '#model')
        await sample('expand', '[role=menuitem][aria-expanded]')
        await sample('collapse', '[role=menuitem][aria-expanded]')
        return records
      })
      const steps = (label) => frames.filter((f) => f.label === label)
      const animated = steps('menu').some((f) => f.opacity < 1 && f.opacity > 0)
      console.log(
        reducedMotion,
        'fade',
        animated,
        'expand',
        steps('expand').map((f) => Math.round(f.group)),
        'collapse',
        steps('collapse').map((f) => Math.round(f.group)),
        'menu heights',
        steps('expand').map((f) => Math.round(f.height)),
      )
      assert.equal(animated, reducedMotion !== 'reduce')
      const expanded = steps('expand').at(-1).group
      assert.ok(expanded > 0)
      for (const action of ['expand', 'collapse'])
        assert.equal(
          steps(action).some((f) => f.group > 0 && f.group < expanded - 1),
          reducedMotion !== 'reduce',
        )
      assert.equal(steps('collapse').at(-1).group, 0)
      assert.ok(Math.max(...frames.map((f) => f.bottom)) - Math.min(...frames.map((f) => f.bottom)) < 2)
      await p.evaluate(async () => {
        const buttons = document.querySelectorAll('[role=menuitem][aria-expanded]')
        for (let i = 0; i < 7; i++) {
          buttons[i % 2].click()
          await new Promise(requestAnimationFrame)
        }
      })
      await p.waitForSelector('[role=menu] [inert]', { state: 'detached' })
      assert.equal(await p.locator('[role=menuitemradio]').count(), 3)
      assert.deepEqual(errors, [])
      await p.close()
    }
  } finally {
    await b.close()
  }
}
run().catch((err) => {
  console.error(err)
  process.exitCode = 1
})
