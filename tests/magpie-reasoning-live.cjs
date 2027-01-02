// Opt-in, driven by TestLiveMagpieReasoning. Do not print the private URL,
// conversation, provider response, or a Playwright error containing any of them.
const { chromium } = require('playwright-core')
const assert = require('node:assert/strict')
const result = { stage: 'setup' }
async function check() {
  assert.equal(process.env.QUAIL_LIVE_MAGPIE, '1')
  let data = ''
  for await (const part of process.stdin) data += part
  const cfg = JSON.parse(data)
  const link = new URL(cfg.link)
  assert.equal(link.hostname, '127.0.0.1')
  const browser = await chromium.launch({ channel: 'chrome', args: ['--no-proxy-server', '--disable-background-networking'] })
  try {
    const page = await browser.newPage({ serviceWorkers: 'block' })
    page.setDefaultTimeout(60000)
    await page.route('**/*', r => new URL(r.request().url()).origin === link.origin ? r.continue() : r.abort())
    await page.goto(link.href)
    await page.locator('#effort:enabled').filter({ hasText: 'high' }).waitFor()
    if (cfg.project) {
      result.stage = 'project'
      await page.getByRole('button', { name: '打开文件夹', exact: true }).click()
      await page.locator('#title').getByText('新会话').waitFor()
      await page.locator('#effort:enabled').filter({ hasText: 'high' }).waitFor()
    }
    await page.evaluate(() => {
      const report = window.probe = { beforeText: false, updates: 0, length: 0 }
      const observer = new MutationObserver(() => {
        const trigger = document.querySelector('#conversation [data-action="summary"][aria-expanded="true"]')
        if (!trigger) return
        const summary = document.getElementById(trigger.getAttribute('aria-controls'))
        const size = summary?.textContent.length
        if (!size || size === report.length) return
        report.length = size
        report.updates++
        const message = trigger.closest('.msg')
        if ([...message.querySelectorAll('p')].every(p => summary.contains(p))) report.beforeText = true
      })
      observer.observe(document.querySelector('#conversation'), { childList: true, subtree: true, characterData: true, attributes: true })
    })
    result.stage = 'stream'
    const trigger = page.locator('#conversation [data-action="summary"]')
    await page.locator('#entry').fill('把 19、23、31、43、59、71 这六个数分成和相等的两组是否可行？请用中文简短回答，并用一句话说明依据。')
    await page.locator('#send').click()
    await page.locator('#conversation [data-action="summary"], #bottom [role="alert"], #conversation [data-role="bot"] p, main [role="alert"]').first().waitFor()
    await page.locator('#composer[aria-busy=false] #send[aria-label="发送"]:disabled').waitFor()
    Object.assign(result, await page.evaluate(() => window.probe))
    result.stage = 'fold'
    assert.equal(await trigger.count(), 1)
    result.folded = await trigger.getAttribute('aria-expanded') === 'false'
    await trigger.click()
    const content = () => trigger.evaluate(button => document.getElementById(button.getAttribute('aria-controls')).textContent)
    const value = await content()
    result.stage = 'reload'
    await page.reload()
    await trigger.waitFor()
    assert.equal(await trigger.getAttribute('aria-expanded'), 'false')
    await trigger.click()
    result.reloaded = !!value && value === await content()
    result.stage = 'done'
  } finally {
    await browser.close()
  }
}
check().then(() => process.stdout.write(JSON.stringify(result))).catch(() => {
  process.stdout.write(JSON.stringify(result))
  process.exitCode = 1
})
