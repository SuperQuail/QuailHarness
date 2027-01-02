import { createServer } from 'vite'
import { chromium } from 'playwright-core'
import assert from 'node:assert/strict'
import { mountHost } from './host.cjs'

const server = await createServer({ server: { port: 0, host: '127.0.0.1', open: false } })
await server.listen()
const browser = await chromium.launch({ channel: 'chrome' })
try {
  const page = await browser.newPage({ viewport: { width: 1340, height: 830 } })
  const errors = []
  page.on('pageerror', error => errors.push(error.message))
  page.on('response', response => {
    if (response.status() >= 400) errors.push([response.status(), new URL(response.url()).pathname])
  })
  const { url } = await mountHost(page, { dev: server.resolvedUrls.local[0], errors })
  await page.goto(url)
  await page.locator('#composer[aria-busy=false] #entry:enabled').waitFor()
  assert.equal(await page.locator('script[src="/src/main.tsx"]').count(), 1)
  assert.equal(await page.locator('[src*="dist/"]').count(), 0)
  await page.click('#settingsButton')
  await page.click('[data-sec=agent]')
  await page.click('#newRole')
  await page.fill('#roleName', '文档助手')
  await page.fill('#prompt', '核对文档中的文件路径。')
  await page.click('#editor button[type=submit]')
  await page.click('[data-sec=voice]')
  assert.ok(await page.isDisabled('#asrAdapter'))
  await page.click('[data-sec=general]')
  await page.click('[data-v="15"]')
  await page.getByRole('button', { name: '返回工作台' }).click()
  await page.waitForFunction(() => getComputedStyle(document.querySelector('#conversation')).fontSize === '15px')
  assert.deepEqual(errors, [])
  console.log('Vite 源码入口、Agent 设置、语音和字号同步通过')
} finally {
  await browser.close()
  await server.close()
}
