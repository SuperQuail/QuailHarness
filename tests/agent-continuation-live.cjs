// Driven by TestAgentContinuationLive. The real host controls both the
// current session version and the new task identifier after an explicit send.
const assert = require('node:assert/strict')
const { chromium } = require('playwright-core')
let stage = 'startup'

async function run() {
  assert.equal(process.env.QH_WORKBENCH_LIVE, '1')
  let raw = ''
  for await (const chunk of process.stdin) raw += chunk
  const { link, sessionID, workspaceID, childID } = JSON.parse(raw)
  const url = new URL(link)
  assert.equal(url.protocol, 'http:')
  assert.equal(url.hostname, '127.0.0.1')
  const browser = await chromium.launch({ channel: 'chrome', args: [
    '--no-proxy-server', '--disable-background-networking',
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
  ] })
  try {
    const context = await browser.newContext({ viewport: { width: 1440, height: 915 }, serviceWorkers: 'block' })
    await context.route('**/*', route => new URL(route.request().url()).origin === url.origin
      ? route.continue() : route.abort())
    const page = await context.newPage()
    page.setDefaultTimeout(15000)
    const errors = [], controls = []
    const request = res => res.url() === url.origin + '/api/workbench' && res.request().postDataJSON()
    page.on('pageerror', () => errors.push('page error'))
    page.on('response', res => {
      const body = request(res)
      if (body.op === 'agentControl') controls.push([body.action, res.status()])
      if (body && !res.ok()) errors.push(body.op)
    })
    await page.addInitScript(target => sessionStorage.setItem('quail.workspace.target.v1', JSON.stringify(target)),
      { sessionID, workspaceID })
    await page.goto(link)
    const inspector = page.locator('#inspect')
    if (await inspector.getAttribute('aria-expanded') === 'false') await inspector.click()
    stage = 'inspector'
    const detail = page.locator('#detail')
    await detail.getByRole('tab', { name: /^TODO/ }).click()
    assert.equal(await detail.getByRole('tabpanel', { name: 'AGENTS' }).count(), 0)
    await detail.getByRole('tab', { name: /^AGENTS/ }).click()
    await detail.getByText('核对本次工具调用的错误回执', { exact: true }).click()
    const row = page.locator('[data-agent="' + childID + '"]')
    const stop = row.locator('#agent-composer').getByRole('button', { name: '停止', exact: true })
    await stop.waitFor()
    assert.equal(await row.getByRole('button', { name: '停止', exact: true }).count(), 1)
    stage = 'live-reasoning'
    await row.getByText('核对执行回执与退出状态。', { exact: true }).waitFor()
    assert.equal(await row.getByRole('button', { name: '思考摘要' }).getAttribute('aria-expanded'), 'true')
    assert.equal(await page.locator('#conversation [data-action=summary]').count(), 0)
    stage = 'stop'
    await stop.click()
    const dialog = page.getByRole('dialog', { name: '停止子 Agent' })
    await Promise.all([
      page.waitForResponse(async res => request(res).op === 'messages' && res.ok() &&
        ['Succeeded', 'Partial'].includes((await res.json()).state)),
      dialog.getByRole('button', { name: '停止子 Agent' }).click(),
    ])
    stage = 'continue'
    const entry = row.getByPlaceholder('发送消息继续…')
    await entry.fill('继续检查标准错误和退出码。')
    const [ack] = await Promise.all([
      page.waitForResponse(res => request(res).op === 'agentControl' && request(res).action === 'send'),
      entry.press('Enter'),
    ])
    assert.equal(ack.status(), 200)
    const target = await ack.json()
    assert.ok(target.taskID && target.taskID !== childID)
    stage = 'private-reply'
    const task = page.locator('[data-agent="' + target.taskID + '"]')
    await task.getByText('继续检查标准错误和退出码。', { exact: true }).waitFor()
    await task.getByText('已核对标准错误和退出码，完整回执可以回读。', { exact: true }).waitFor()
    assert.equal(await task.locator('textarea').count(), 0)
    stage = 'saved-reasoning'
    const summary = task.getByRole('button', { name: '思考', exact: true })
    assert.equal(await summary.count(), 1)
    assert.equal(await summary.getAttribute('aria-expanded'), 'false')
    await summary.click()
    await task.getByText('检查续聊后的错误输出。', { exact: true }).waitFor()
    assert.equal(await task.getByText('核对执行回执与退出状态。').count(), 0)
    stage = 'main-isolation'
    await page.getByRole('button', { name: '返回主对话', exact: true }).click()
    const main = page.locator('#conversation')
    await main.getByText('主任务已完成。', { exact: true }).waitFor()
    assert.equal(await main.getByText('继续检查标准错误和退出码。', { exact: true }).count(), 0)
    assert.equal(await main.getByText('已核对标准错误和退出码，完整回执可以回读。', { exact: true }).count(), 0)
    assert.equal(await main.locator('[data-action=summary]').count(), 0)
    assert.deepEqual(controls, [['stop', 200], ['send', 200]])
    assert.deepEqual(errors, [])
    stage = 'ok'
  } finally {
    await browser.close()
  }
}

run().catch(() => { process.exitCode = 1 }).finally(() => console.log(stage))
