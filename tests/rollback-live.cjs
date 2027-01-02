// Driven by TestRollbackSessionsHTTP with QH_ROLLBACK_LIVE=1.
const assert = require('node:assert/strict')
const { createInterface } = require('node:readline')
const { chromium } = require('playwright-core')
const { choose } = require('./rollback-conflict.cjs')

async function run() {
  const input = createInterface({ input: process.stdin })
  const lines = input[Symbol.asyncIterator]()
  const url = new URL((await lines.next()).value)
  assert.equal(url.protocol, 'http:')
  assert.equal(url.hostname, '127.0.0.1')
  const endpoint = url.origin + '/' + url.hash.slice(1)
  const browser = await chromium.launch({ channel: 'chrome', args: ['--no-proxy-server', '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'] })
  try {
    const page = await browser.newPage({ serviceWorkers: 'block' })
    page.setDefaultTimeout(7000)
    await page.route('**/*', route => new URL(route.request().url()).origin === url.origin
      ? route.continue() : route.abort())
    await page.goto(url.href)
    await page.getByRole('dialog').getByText('note.txt', { exact: true }).waitFor()
    process.stdout.write('ready\n')
    const decision = (await lines.next()).value
    const [response] = await Promise.all([
      page.waitForResponse(r => r.url() === endpoint && r.request().method() === 'POST'),
      choose(page, decision),
    ])
    assert.deepEqual(response.request().postDataJSON(), { decision })
    assert.equal(response.status(), 200)
    const receipt = await response.json()
    assert.deepEqual(receipt, { ok: true })
    process.stdout.write(JSON.stringify(receipt) + '\n')
  } finally {
    input.close()
    await browser.close()
  }
}

// Playwright exceptions can include the private URL.
run().catch(() => { process.exitCode = 1 })
