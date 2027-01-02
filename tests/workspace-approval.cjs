// Run from the repository root after the desktop build. No listening socket or screenshots.
const assert = require('node:assert/strict')
const { resolve } = require('node:path')
const { pathToFileURL } = require('node:url')
const { chromium } = require('playwright-core')

const warning = '这条命令将以本机用户权限在沙箱外运行，可访问工作区外的文件，仅限这一次，不改变会话模式'
const toolWarning = '仅允许该工具按下列参数执行一次。'
const commandWarning = '这条命令默认无沙箱运行，可访问工作区外的文件。批准仅对本次执行有效。'
const inputWarning = '仅向正在运行的进程发送本次输入。输入可能触发后续操作。'
const button = (page, name) => page.getByRole('button', { name, exact: true })

// A host test can navigate its own page using its private pipe, then reuse this interaction.
async function choose(page, choice, expected = warning) {
  assert.ok(['deny', 'escape', 'allow_once'].includes(choice))
  await page.getByText(expected, { exact: false }).waitFor()
  const deny = button(page, '拒绝')
  await deny.waitFor()
  assert.ok(await deny.evaluate((node) => document.activeElement === node))
  if (choice === 'escape') await page.keyboard.press('Escape')
  else await (choice === 'deny' ? deny : button(page, '仅允许这一次')).click()
}
module.exports = { choose }

async function run() {
  const browser = await chromium.launch({ channel: 'chrome' })
  try {
    const page = await browser.newPage({ viewport: { width: 380, height: 480 } })
    page.setDefaultTimeout(4500)
    const token = 'offline-test-only_73'
    const origin = 'http://127.0.0.1:38211'
    const fragment = '#qh-approval=' + token
    const fixture = {
      id: 'private-request-id', version: 7, root: 'C:\\project', applicant: '测试申请方', risk: '越界访问',
      review_id: '', arguments: '', purpose: 'exec_command',
      command: JSON.stringify({
        argv: ['tool', 'a b', '', '<img src=x>', 'z'.repeat(1024)], cwd: 'sub dir',
        sandbox_permissions: 'require_escalated', justification: '需要访问外部目录',
      }),
    }
    // A reviewer request may carry any tool, an empty root and no command.
    const confirmation = {
      review_id: 'review-7', purpose: 'read_file', root: '', command: '',
      risk: '高风险 · 读取私钥',
      arguments: JSON.stringify({ path: 'secret.txt', start: 1, end: 40 }),
    }
    const commandRequest = {
      review_id: 'review-8', purpose: 'exec_command', root: 'C:\\project', command: '',
      risk: '中风险 · 删除备份',
      arguments: JSON.stringify({ argv: ['rm', '-rf', '../backup'], cwd: 'sub dir' }),
    }
    let payload, postStatus, calls, contentType
    let errors = 0
    page.on('pageerror', () => errors++)
    page.on('console', (message) => {
      if (message.text().includes(token) || message.text().includes(fixture.id)) errors++
    })
    await page.addInitScript(() => {
      const send = window.fetch
      window.approvalOptions = []
      window.fetch = (input, options) => {
        const { credentials, cache, redirect } = options ?? {}
        window.approvalOptions.push([credentials, cache, redirect])
        return send(input, options)
      }
    })
    await page.route('**/*', async (route) => {
      const req = route.request()
      const url = new URL(req.url())
      if (url.protocol === 'file:') return route.continue()
      if (['/index.html', '/settings.html', '/app.js', '/app.css'].includes(url.pathname)) {
        return route.fulfill({ path: resolve('dist', url.pathname.slice(1)) })
      }
      if (url.origin !== origin || url.pathname !== '/_quail/approval' || url.search) {
        errors++
        return route.abort()
      }
      calls.push(req)
      if (req.method() === 'GET') {
        return route.fulfill({ contentType, body: JSON.stringify(payload) })
      }
      await new Promise((done) => setTimeout(done, 150))
      const state = req.postDataJSON().choice === 'deny' ? 'Denied' : 'Approved'
      return route.fulfill({ status: postStatus, json: { state } })
    })
    calls = []
    for (const url of [
      pathToFileURL(resolve('dist/index.html')).href + fragment,
      'http://localhost:38211/index.html' + fragment,
      origin + '/settings.html' + fragment,
      origin + '/index.html',
      origin + '/index.html?preview=1' + fragment,
      origin + '/index.html' + fragment + '&other=1',
    ]) {
      await page.goto('about:blank')
      await page.goto(url)
      await page.getByRole('heading', { name: 'QuailHarness' }).waitFor()
      assert.equal(await page.locator('dialog, #titlebar, #composer').count(), 0)
      assert.ok(await page.evaluate(() => !localStorage.length && !sessionStorage.length))
      assert.equal(calls.length, 0)
      assert.equal(await page.evaluate(() => window.approvalOptions.length), 0)
    }
    async function open(overrides = {}, status = 200, type = 'application/json') {
      calls = []
      payload = { ...fixture, expires_at: new Date(Date.now() + 60000).toISOString(), ...overrides }
      postStatus = status
      contentType = type
      await page.goto('about:blank')
      await page.goto(origin + '/index.html' + fragment)
      await page.getByRole('dialog').waitFor()
      assert.ok(await page.evaluate(() => !location.hash && !document.querySelector('#titlebar')))
    }
    for (const choice of ['deny', 'escape', 'allow_once']) {
      const shell = choice === 'escape'
      const script = 'echo "a b"\n  echo two'
      await open(shell ? { command: JSON.stringify({ shell: 'sh', command: script, justification: '读取文件' }) } : {})
      await button(page, '拒绝').waitFor()
      assert.equal(calls.length, 1)
      const body = await page.locator('body').innerText()
      for (const value of [fixture.applicant, fixture.root, fixture.risk, ...(shell ? ['sh', script] : ['"a b"', '""', '<img src=x>', 'sub dir', '需要访问外部目录'])]) {
        assert.ok(body.includes(value))
      }
      assert.ok(!body.includes(token) && !body.includes(fixture.id))
      assert.equal(await page.locator('dialog img').count(), 0)
      await page.locator('details').evaluate((element) => { element.open = true })
      assert.equal(await page.locator('details pre').textContent(), payload.command)
      assert.ok(await page.locator('.q-body').evaluate((node) => node.scrollWidth <= node.clientWidth && node.scrollHeight > node.clientHeight))
      await choose(page, choice)
      await page.evaluate(() => document.querySelectorAll('footer button').forEach((node) => node.click()))
      await page.keyboard.press('Escape')
      await page.getByText(choice === 'allow_once' ? '已批准本次请求' : '已拒绝本次请求').waitFor()
      assert.deepEqual(calls.map((req) => req.method()), ['GET', 'POST'])
      for (const req of calls) assert.ok(req.headers()['x-quail-approval'] === token)
      assert.equal(calls[1].headers()['content-type'], 'application/json')
      assert.deepEqual(calls[1].postDataJSON(), { id: fixture.id, version: 7, choice: choice === 'escape' ? 'deny' : choice })
      assert.deepEqual(await page.evaluate(() => window.approvalOptions), Array(2).fill(['omit', 'no-store', 'error']))
      assert.ok(await page.evaluate(() => !localStorage.length && !sessionStorage.length))
    }
    // A reviewer request shows a different card: tool, complete arguments,
    // the risk and the consequence of allowing it once.
    for (const [case_, expected, kind] of [
      [confirmation, toolWarning, '工具'],
      [commandRequest, commandWarning, '命令'],
      [{ ...confirmation, purpose: 'job_input', arguments: JSON.stringify({ job_id: 'interactive', chars: 'y\n' }) }, inputWarning, '终端输入'],
    ]) {
      for (const choice of ['deny', 'allow_once']) {
        await open(case_)
        await button(page, '拒绝').waitFor()
        assert.equal(calls.length, 1)
        const body = await page.locator('body').innerText()
        for (const value of [case_.purpose, '风险与原因', case_.risk, case_.arguments, expected, kind, fixture.applicant]) {
          assert.ok(body.includes(value), value)
        }
        // The request is never presented as a workspace boundary violation.
        for (const value of ['工作区越界', '沙箱外运行', '检测到命令可能访问工作区外的路径']) {
          assert.ok(!body.includes(value), value)
        }
        if (kind !== '命令') {
          // A non-command tool is never called a command.
          assert.ok(!body.includes('命令'))
          assert.ok(body.includes('未限定工作区'))
        } else {
          assert.ok(body.includes('默认无沙箱') && body.includes('可访问工作区外'))
        }
        assert.ok(!body.includes(token) && !body.includes(fixture.id))
        assert.equal(await page.locator('dialog img').count(), 0)
        assert.equal(await page.locator('details').count(), 0)
        assert.equal(await page.locator('dialog pre').textContent(), case_.arguments)
        assert.ok(await page.locator('.q-body').evaluate((node) => node.scrollWidth <= node.clientWidth))
        await choose(page, choice, expected)
        await page.keyboard.press('Escape')
        await page.getByText(choice === 'allow_once' ? '已批准本次请求，仅此一次。' : '已拒绝本次请求。').waitFor()
        assert.deepEqual(calls.map((req) => req.method()), ['GET', 'POST'])
        assert.deepEqual(calls[1].postDataJSON(), { id: fixture.id, version: 7, choice })
      }
    }
    // Hidden direction changes inside the proposed arguments stay visible.
    await open({ ...confirmation, arguments: JSON.stringify({ path: 'secret\u202e.txt' }) })
    await page.getByText(toolWarning).waitFor()
    assert.ok((await page.locator('dialog pre').textContent()).includes('\\u202e'))
    await choose(page, 'deny', toolWarning)
    await page.getByText('已拒绝本次请求。').waitFor()
    await open({ applicant: '', command: JSON.stringify({ argv: ['cat', '../file\u202e.txt'] }) })
    await page.getByText('检测到命令可能访问工作区外的路径').waitFor()
    await page.getByText('未知', { exact: true }).waitFor()
    assert.ok((await page.locator('code').last().textContent()).includes('\\u202e'))
    await choose(page, 'allow_once')
    await page.getByText('已批准本次请求').waitFor()
    assert.equal(calls.length, 2)
    await open({ expires_at: new Date(Date.now() + 2000).toISOString() })
    await button(page, '仅允许这一次').waitFor()
    await page.getByText('已过期').waitFor()
    assert.equal(await button(page, '仅允许这一次').count(), 0)
    await page.keyboard.press('Escape')
    assert.equal(calls.length, 1)
    await open({}, 409)
    await choose(page, 'allow_once')
    await page.getByText('不能重复审批').waitFor()
    await page.keyboard.press('Escape')
    assert.equal(calls.length, 2)
    for (const [data, type, message] of [
      [{ expires_at: new Date(0).toISOString() }, 'application/json', '已过期'],
      [{ command: '{}' }, 'application/json', '请求无效'],
      [{ version: 0 }, 'application/json', '请求无效'],
      [{ command: JSON.stringify({ argv: ['tool'], sandbox_permissions: 'require_escalated' }) }, 'application/json', '请求无效'],
      // A request without a tool name or without complete object arguments is refused.
      [{ ...confirmation, purpose: '' }, 'application/json', '请求无效'],
      [{ ...confirmation, arguments: '' }, 'application/json', '请求无效'],
      [{ ...confirmation, arguments: '{not json' }, 'application/json', '请求无效'],
      [{ ...confirmation, arguments: '["secret.txt"]' }, 'application/json', '请求无效'],
      [{ ...confirmation, arguments: 'null' }, 'application/json', '请求无效'],
      [{ review_id: 'review-9', arguments: undefined }, 'application/json', '请求无效'],
      [{}, 'text/html', '请求无效'],
    ]) {
      await open(data, 200, type)
      await page.getByText(message).waitFor()
      assert.equal(await button(page, '仅允许这一次').count(), 0)
      assert.equal(calls.length, 1)
    }
    assert.equal(errors, 0)
    console.log('Workspace approval checks passed')
  } finally {
    await browser.close()
  }
}

if (require.main === module) run().catch((error) => {
  const line = error.stack?.match(/workspace-approval\.cjs:(\d+)/)?.[1]
  console.error('Workspace approval check failed at line', line ?? 'unknown')
  process.exitCode = 1
})
