// Built desktop bundle, a loopback host and real NDJSON. Check the rendered
// ring and its open popover without inspecting React state or calling a model.
const assert = require('node:assert/strict')
const { createServer } = require('node:http')
const { readFileSync } = require('node:fs')
const { chromium } = require('playwright-core')

async function contextRing(browser) {
  const target = { workspaceID: 'w', sessionID: 's' }
  const session = { id: 's', workspaceID: 'w', model: '离线', modelID: 'm', title: '计量测试', verified: true,
    sessionVersion: 1, tokens: 3200, runID: 'r', state: 'Running', version: 3, cursor: 1 }
  const usage = (version, usedTokens, source, request = version) => ({
    version, requestID: `request/${request}`, turnID: String(request), modelID: 'm@pin', usedTokens,
    window: 128000, reserve: 32000, soft: 96000, hard: 96000, compacting: false, source,
  })
  let current = usage(1, 10000, 'estimate'), stream, changes, revision = 1
  const calls = [], errors = []
  const update = (data, taskID = 'parent') => {
    if (taskID === 'parent') current = data
    stream.write(JSON.stringify({ kind: 'context.usage', seq: ++session.cursor, persistent: true, taskID,
      runID: session.runID, version: session.version, turnID: data.turnID, data }) + '\n')
  }
  const sync = () => changes.write(JSON.stringify({ ...target, kind: 'run.changed', revision: ++revision }) + '\n')
  const server = createServer(async (req, res) => {
    try {
      if (req.url !== '/api/workbench') {
        const type = { '/': 'text/html', '/app.js': 'text/javascript', '/app.css': 'text/css' }[req.url]
        if (!type) return res.writeHead(204).end()
        res.setHeader('Content-Type', type)
        return res.end(readFileSync('dist' + (req.url === '/' ? '/index.html' : req.url)))
      }
      let raw = ''
      for await (const chunk of req) raw += chunk
      const q = JSON.parse(raw)
      calls.push(q.op)
      const reply = body => res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify(body))
      switch (q.op) {
        case 'settingsGet': return reply({ version: 1, model: '离线', maxPermission: '工作区只读', document: {
          preferences: {}, catalog: { providers: [{ id: 'p', name: 'offline', protocol: 'compatible', enabled: true,
            models: [{ id: 'm', name: '离线', request: 'offline', enabled: true, kind: 'chat', context: 32000 }] }], defaultModel: 'm' },
        } })
        case 'bootstrap': return reply({ model: '离线', revision, projects: [{ id: 'p', name: '项目', defaultWorkspaceID: 'w' }],
          workspaces: [{ id: 'w', name: '项目', root: '/offline', projectID: 'p', repositoryID: 'git' }] })
        case 'botSnapshot': return reply({ botMessages: [], items: [] })
        case 'workspaceSessions': return reply({ sessions: [session] })
        case 'messages': return reply({ ...session, session, latest: true, taskID: 'parent', contextUsage: current,
          activity: session.waitReason === 'input' ? [{ id: 'tool', kind: 'tool', runID: 'r', taskID: 'parent', seq: 8,
            name: 'read_file', state: 'Running', args: { path: 'sample.txt' } }] : [],
          messages: [{ role: 'user', lineID: 'message', runID: 'r', text: '计量验证' }] })
        case 'watchState':
          changes = res
          res.writeHead(200, { 'Content-Type': 'application/x-ndjson' })
          return res.write(JSON.stringify({ kind: 'ready', revision }) + '\n')
        case 'watch':
          assert.equal(q.after, session.cursor)
          stream = res
          res.writeHead(200, { 'Content-Type': 'application/x-ndjson' })
          return res.write('\n')
        case 'compact':
          assert.equal(session.state, 'Succeeded')
          assert.deepEqual([q.workspaceID, q.sessionID, q.version], ['w', 's', session.sessionVersion])
          return reply({})
        default: throw Error('unexpected ' + q.op)
      }
    } catch (error) {
      errors.push(error.message)
      res.writeHead(400).end()
    }
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const origin = `http://127.0.0.1:${server.address().port}`
  const page = await browser.newPage({ locale: 'zh-CN', reducedMotion: 'reduce', serviceWorkers: 'block' })
  page.setDefaultTimeout(5000)
  page.on('pageerror', e => errors.push(e.message))
  await page.route('**/*', route => new URL(route.request().url()).origin === origin ? route.continue() : route.abort())
  await page.addInitScript(value => sessionStorage.setItem('quail.workspace.target.v1', JSON.stringify(value)), target)
  const response = op => page.waitForResponse(r => r.url().endsWith('/api/workbench') && r.request().postDataJSON().op === op)
  const ring = page.locator('#usage'), panel = page.locator('[role=dialog]').filter({ hasText: '上下文用量' })
  const check = async (text, fill) => {
    await panel.getByText(text, { exact: true }).waitFor()
    const arc = ring.locator('circle[stroke-dasharray]')
    if (fill == null) assert.equal(await arc.count(), 0)
    else assert.equal(Number((await arc.getAttribute('stroke-dasharray')).split(' ')[0]), fill)
  }
  try {
    await Promise.all([response('watchState'), response('watch'), page.goto(origin + '/#workbench/offline')])
    await page.getByText('计量验证', { exact: true }).waitFor()
    await ring.click()
    await panel.waitFor()
    assert.match(await panel.innerText(), /10,000\s*\/\s*128,000/, '运行读数应覆盖旧会话锚点和目录窗口')
    await check('约 7.8%', 7.8125)
    const start = calls.length
    update(usage(2, 10000, 'measured', 1))
    await check('7.8%', 7.8125)
    update(usage(3, 15000, 'calibrated'))
    await check('约 11.7%', 11.71875)
    update(usage(4, 15000, 'measured', 3))
    await check('11.7%', 11.71875)
    update(usage(5, 25000, 'upper_bound'))
    await check('上限估计 19.5%', 19.53125)
    update(usage(6, 22000, 'measured', 5))
    await check('17.2%', 17.1875)
    update(usage(90, 8000, 'measured'), 'child')
    await page.locator('#compress').click({ force: true })
    await page.waitForTimeout(200)
    await check('17.2%', 17.1875)
    assert.deepEqual(calls.slice(start), [], '独立计量与禁用的压缩按钮不应发出任何请求')
    assert.match(await panel.innerText(), /22,000\s*\/\s*128,000/)
    assert.match(await panel.innerText(), /剩余\s*106,000/)
    assert.match(await panel.innerText(), /压缩阈值\s*96,000/)
    assert.equal(await page.locator('#compress').getAttribute('aria-disabled'), 'true')
    Object.assign(session, { state: 'Running', waitReason: 'input', version: 4, cursor: 8 })
    sync()
    await page.locator('#send[aria-label="停止"]:enabled').waitFor()
    await page.locator('#conversation [data-tool=read_file]').waitFor()
    await check('17.2%', 17.1875)
    assert.equal(await page.locator('#compress').getAttribute('aria-disabled'), 'true')
    Object.assign(session, { state: 'Running', waitReason: '', version: 5, cursor: 9 })
    const restarted = response('watch')
    sync()
    await restarted
    update({ ...current, compacting: true, version: 7 })
    await panel.getByText('压缩中…', { exact: true }).waitFor()
    update({ ...current, compacting: false, version: 8 })
    await panel.getByText('压缩中…', { exact: true }).waitFor({ state: 'hidden' })
    const next = { ...usage(9, 0, 'estimate'), window: 64000, reserve: 16000, soft: 48000, hard: 48000,
      modelID: 'next@pin', requestID: '', turnID: '' }
    update(next)
    await check('用量未知', null)
    assert.match(await panel.innerText(), /64,000/)
    update({ ...next, version: 10, requestID: 'request/b', turnID: 'b', usedTokens: 8000, source: 'measured' })
    await check('12.5%', 12.5)
    update({ ...current, version: 11, window: 0, soft: 0, hard: 0 })
    await check('上限未知', null)
    update({ ...current, version: 12, window: 64000, soft: 48000, hard: 48000 })
    await check('12.5%', 12.5)
    const reconnected = response('watch')
    stream.end()
    await reconnected
    await check('12.5%', 12.5)
    Object.assign(session, { state: 'Cancelled', version: 6, tokens: undefined })
    sync()
    await check('用量未知', null)
    Object.assign(session, { state: 'Failed', runID: 'failed', sessionVersion: 2, version: 2, cursor: 4 })
    const failed = response('messages')
    sync()
    await failed
    await check('用量未知', null)
    Object.assign(session, { state: 'Succeeded', runID: 'done', sessionVersion: 3, version: 2, cursor: 5, tokens: 6400 })
    sync()
    await check('20%', 20)
    await page.locator('#compress[aria-disabled=false]').waitFor()
    await Promise.all([response('compact'), page.locator('#compress').click()])
    assert.equal(calls.filter(op => op === 'compact').length, 1)
    assert.deepEqual(errors, [])
    console.log('上下文圆环 10000 → 15000 → 22000 / 128000 = 17.2%，剩余 106000，阈值 96000，子任务 8000 不影响主任务，计量额外请求 0')
    console.log('估算、校准、上界、实测、压缩、换模、未知态、重连、等待输入、终态和手动压缩通过')
  } finally {
    await page.close()
    server.closeAllConnections()
    await new Promise(resolve => server.close(resolve))
    if (errors.length) console.error(errors)
  }
}
module.exports = contextRing
if (require.main === module) {
  chromium.launch({ channel: 'chrome', args: ['--disable-background-networking', '--no-proxy-server',
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'] })
    .then(async browser => { try { await contextRing(browser) } finally { await browser.close() } })
    .catch(error => { console.error(error); process.exitCode = 1 })
}
