// Built IIFE and an intercepted loopback origin only. Hold each startup boundary independently.
const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { chromium } = require('playwright-core')

function latch() {
  let release
  const wait = new Promise(resolve => { release = resolve })
  return { wait, release }
}
const origin = 'http://127.0.0.1:19286'
const targetKey = 'quail.workspace.target.v1'
const milestones = ['first_paint', 'composer_ready', 'sidebar_ready', 'settings_ready', 'bot_ready', 'interactive']
const projects = Array.from({ length: 20 }, (_, i) => ({ id: 'p' + i, name: `项目 ${i}`, defaultWorkspaceID: 'w' + i, version: 1 }))
const workspaces = projects.map((project, i) => ({ id: 'w' + i, projectID: project.id, name: project.name, repositoryID: 'repo', root: '/offline/' + i }))
const row = (workspaceID, id, title, verified = true) => ({
  workspaceID, id, title, verified, modelID: 'm', model: '离线', sessionVersion: 3, version: 1, state: 'Idle', runID: '',
})
const remote = row('w4', 'older', '远处的会话')
const settings = { version: 7, model: '离线', configured: [], maxPermission: '工作区读写', document: {
  preferences: { sendKey: 'Enter' }, catalog: { providers: [], defaultModel: '' },
} }

async function startup(browser) {
  const page = await browser.newPage({ reducedMotion: 'reduce', viewport: { width: 1366, height: 768 }, serviceWorkers: 'block' })
  page.setDefaultTimeout(5000)
  const errors = [], calls = [], marks = []
  const count = (op, match = () => true) => calls.filter(q => q.op === op && match(q)).length
  const bootstrap = latch(), config = latch(), bot = latch(), delayed = latch(), history = latch()
  const turns = Array.from({ length: 18 }, (_, i) => ({ role: 'user', turnID: 'turn' + i, text: '首屏轮次 ' + i }))
  const entry = page.locator('#entry')
  const send = page.locator('#send')
  const button = name => page.getByRole('button', { name, exact: true })
  const project = id => page.locator(`[data-action=project][data-id=p${id}]`)
  const session = id => page.locator(`#rail [data-action=session][data-id="${id}"]`)
  const response = (op, match = () => true) => page.waitForResponse(r => {
    if (r.url() !== origin + '/api/workbench') return false
    const q = r.request().postDataJSON()
    return q.op === op && match(q)
  })
  let trace = true, failed = true, reconnect, active, race, dispatched
  let idleSSH = false
  page.on('pageerror', e => errors.push(e.message))
  await page.route('**/*', async route => {
    const request = route.request()
    const url = new URL(request.url())
    if (url.origin !== origin) { errors.push('external request'); return route.abort() }
    if (url.pathname === '/') {
      const html = readFileSync('dist/index.html', 'utf8')
      return route.fulfill({ contentType: 'text/html', body: trace ? html.replace('<html ', '<html data-qh-startup-trace="1" ') : html })
    }
    if (['/app.js', '/app.css'].includes(url.pathname)) return route.fulfill({ path: 'dist' + url.pathname })
    if (url.pathname !== '/api/workbench') return route.fulfill({ status: 204 })
    const q = request.postDataJSON()
    calls.push(q)
    const reply = json => route.fulfill({ json })
    try {
      assert.equal(request.method(), 'POST')
      if (race?.last === q.op) await race.gate.wait
      switch (q.op) {
        case 'startupMark':
          assert.deepEqual(Object.keys(q).sort(), ['name', 'op'])
          assert.ok(milestones.includes(q.name))
          marks.push(q.name)
          return reply({})
        case 'window': assert.equal(q.action, 'main.minimize'); return reply({})
        case 'watchState':
          assert.deepEqual(Object.keys(q).sort(), ['after', 'op'])
          assert.equal(q.after, 3)
          return route.fulfill({ contentType: 'application/x-ndjson', body: JSON.stringify({ kind: 'ready', revision: q.after }) + '\n' })
        case 'bootstrap':
          assert.deepEqual(Object.keys(q), ['op'])
          await bootstrap.wait
          if (idleSSH) return reply({ projects, model: '离线', revision: 3, sshEnabled: true,
            workspaces: workspaces.map(w => w.id !== 'w19' ? w : { ...w, host: 'idle', root: '/srv/twins',
              sshState: 'unconnected', sshEpoch: 0, sshAccess: 'read', unavailable: true }) })
          return reply({ projects, workspaces, model: race?.enabled ? '未配置模型' : '离线', revision: 3 })
        case 'settingsGet': {
          await config.wait
          if (race && !race.enabled) return reply({ ...settings, model: '未配置模型' })
          const catalog = { defaultModel: 'm', providers: [{ id: 'local', enabled: true, protocol: 'compatible', name: '测试',
            models: [{ id: 'm', name: '离线', request: 'offline', kind: 'chat', enabled: true, context: 32000 }] }] }
          return reply({ ...settings, document: { ...settings.document, catalog } })
        }
        case 'botSnapshot': {
          await bot.wait
          assert.equal(q.limit, 50)
          if (q.before) {
            assert.equal(q.before, 'bot/opaque+1')
            assert.ok(!q.runID)
            return reply({ botMessages: [
              { role: 'user', text: '同轮输入', turnID: 'prior' }, { role: 'user', text: '同轮输入', turnID: 'prior' },
              { role: 'assistant', text: '更早的内容', turnID: 'prior' }, turns[0],
            ], items: [], botRun: { runID: 'stale', version: 3, state: 'Running', input: '历史快照不可重联' } })
          }
          if (q.runID) {
            assert.equal(q.runID, reconnect)
            if (active) return reply({ botMessages: [], items: [], botRun: active })
            dispatched = row('w4', 'rejoined', '断流确认派发')
            const item = { ...dispatched, id: 'dispatch', owner: 'bot', sessionID: dispatched.id }
            return reply({ botMessages: [], items: [item], completed: true })
          }
          if (trace) return reply({ botMessages: turns, items: [], next: 'bot/opaque+1' })
          return reply({ botMessages: [], items: [] })
        }
        case 'botStream': {
          const stream = body => route.fulfill({ contentType: 'application/x-ndjson', body })
          if (q.text) {
            reconnect = q.key
            if (q.text === '重联') active = { input: q.text, runID: q.key, version: 2, state: 'Running' }
            return stream('')
          }
          assert.ok(active)
          assert.deepEqual(Object.keys(q).sort(), ['key', 'op'])
          assert.equal(q.key, reconnect)
          active = undefined
          return stream('{"kind":"bot.done"}\n')
        }
        case 'searchSessions':
          assert.equal(q.limit, 50)
          if (q.text === '旧查询') { await delayed.wait; return reply({ sessions: [row('w2', 'late', '旧查询')] }) }
          assert.equal(q.text, '远处')
          if (!q.before) return reply({ sessions: [row('w2', 'first', '远处一')], next: 'search/opaque', partial: true })
          assert.equal(q.before, 'search/opaque')
          return reply({ sessions: [remote] })
        case 'workspaceSessions': {
          assert.equal(q.limit, 50)
          if (q.workspaceID === 'w9' && race?.stale) {
            if (++race.reads === 1) {
              await race.gate.wait
              return reply({ sessions: [row('w9', 'obsolete', '已过期的旧记录')], total: 1 })
            }
            return reply({ sessions: [row('w9', 'created', '第一页'), row('w9', 'newer', '校准结果')], total: 2 })
          }
          if (q.workspaceID === 'w9' && failed) return route.fulfill({ status: 503, json: { error: '工作区读取中断' } })
          if (q.sessionID) return reply({ sessions: q.sessionID === remote.id ? [remote] : [] })
          if (q.workspaceID === 'w4') {
            if (q.before) {
              assert.equal(q.before, 'opaque/+!=')
              return reply({ sessions: [remote, row('w4', 'cold', '未核实', false)], total: 3 })
            }
            const sessions = [row('w4', 'front', '第一页')]
            if (dispatched) sessions.unshift(dispatched)
            return reply({ sessions, next: 'opaque/+!=', total: sessions.length + 2 })
          }
          return reply({ sessions: [], total: 0 })
        }
        case 'messages': {
          assert.equal(q.limit, 100)
          assert.ok(!q.before)
          if (q.sessionID === remote.id) await history.wait
          const session = q.sessionID === remote.id ? remote : row(q.workspaceID, q.sessionID, q.sessionID === 'cold' ? '未核实' : '第一页', q.sessionID !== 'cold')
          const activity = q.sessionID === remote.id ? [
            { id: 'child', kind: 'task', runID: 'past', taskID: 'child', summary: '检查启动状态', state: 'Succeeded', agent: { parentID: 'main', version: 2 } },
            { id: 'edit', kind: 'tool', runID: 'past', name: 'edit_file', state: 'Succeeded', args: { path: 'src/示例.ts' } },
          ] : []
          return reply({ session, latest: true, activity, runID: '', version: 1, cursor: 0, state: 'Idle',
            messages: [{ lineID: 'line/' + session.id, role: 'assistant', runID: 'past', text: '内容 ' + session.id }] })
        }
        case 'inspect':
          assert.equal(q.workspaceID, 'w4')
          if (q.path) {
            assert.equal(q.path, 'src/示例.ts')
            assert.ok(['diff', 'staged'].includes(q.action))
            return reply({ text: q.action === 'diff' ? '-index\n+working' : '-base\n+index' })
          }
          assert.equal(q.action, 'status')
          return reply({ text: '{}' })
        case 'open': return reply({ projectID: 'p9', workspaceID: 'w9' })
        case 'create':
          assert.ok(race?.enabled)
          assert.equal(q.workspaceID, 'w9')
          return reply({ id: 'created' })
        default: throw Error('unexpected operation ' + q.op)
      }
    } catch (e) {
      errors.push(e.message)
      await route.fulfill({ status: 400, json: { error: '测试协议错误' } }).catch(() => {})
    }
  })
  try {
    const url = origin + '/#workbench/mock/native'
    const paint = response('startupMark', q => q.name === 'first_paint')
    await page.goto(url)
    await entry.fill('首屏草稿')
    await entry.press('Control+Enter')
    await Promise.all([response('window'), button('最小化窗口').click()])
    await paint
    assert.ok(await send.isDisabled())
    assert.ok(marks.includes('composer_ready'))
    assert.ok(!marks.includes('interactive'))
    assert.equal(count('botStream'), 0)
    bootstrap.release()
    await project(4).waitFor()
    assert.equal(count('workspaceSessions'), 0)
    config.release()
    await page.locator('#model').getByText('离线').waitFor()
    assert.equal(await entry.inputValue(), '首屏草稿')
    assert.ok(await send.isDisabled())
    assert.ok(!marks.includes('interactive'))
    const interactive = response('startupMark', q => q.name === 'interactive')
    bot.release()
    await interactive
    assert.ok(await send.isEnabled())
    assert.deepEqual([...marks].sort(), [...milestones].sort())
    for (const op of ['settingsGet', 'bootstrap', 'botSnapshot']) assert.equal(count(op), 1, op)
    assert.equal(count('workspaceSessions'), 0)
    const anchor = page.getByText('首屏轮次 0', { exact: true })
    await page.locator('#scroll').evaluate(el => { el.scrollTop = 0 })
    const top = await anchor.evaluate(el => el.getBoundingClientRect().top)
    await button('加载更早消息').click()
    await page.getByText('更早的内容', { exact: true }).waitFor()
    assert.equal(await page.getByText('同轮输入', { exact: true }).count(), 2)
    assert.equal(await anchor.count(), 1)
    assert.ok(Math.abs((await anchor.evaluate(el => el.getBoundingClientRect().top)) - top) <= 1, '上翻后旧行移动超过 1px')
    assert.equal(count('botStream'), 0)
    assert.equal(count('botSnapshot', q => !!q.before), 1)
    // An obsolete search must not replace the current results or trigger a catalog sweep.
    await page.keyboard.press('Control+k')
    const field = page.locator('#searchField')
    await Promise.all([page.waitForRequest(r => r.url().endsWith('/api/workbench') && r.postDataJSON().op === 'searchSessions'), field.fill('旧查询')])
    await field.fill('远处')
    await button('更多结果').click()
    await page.getByText('部分工作区暂时无法搜索').waitFor()
    delayed.release()
    await page.locator('[data-action=pickSearch]').filter({ hasText: remote.title }).click()
    await session('front').waitFor()
    assert.equal(count('workspaceSessions'), 1)
    assert.equal(count('workspaceSessions', q => q.workspaceID === 'w4'), 1)
    assert.equal(await entry.inputValue(), '')
    await entry.fill('旧页草稿')
    assert.ok(await send.isDisabled())
    await session('front').click()
    await page.getByText('内容 front').waitFor()
    const emptyTodo = page.locator('#detail').getByRole('tabpanel', { name: 'TODO' })
    await emptyTodo.waitFor()
    assert.equal(await emptyTodo.innerText(), '')
    assert.equal(await page.locator('#inspect').getAttribute('aria-expanded'), 'true')
    await entry.fill('第一页草稿')
    history.release()
    await button('加载更多会话').click()
    await session('older').waitFor()
    assert.equal(await session('older').count(), 1)
    assert.equal(await entry.inputValue(), '第一页草稿')
    assert.equal(await page.getByText('内容 older').count(), 0)
    await session('cold').click()
    await page.getByText('内容 cold').waitFor()
    await entry.fill('只留在这里')
    assert.ok(await send.isDisabled())
    assert.ok(await page.locator('#model').isDisabled())
    await entry.press('Control+Enter')
    assert.equal(count('send'), 0)
    await session('older').click()
    await page.getByText('内容 older').waitFor()
    assert.equal(await entry.inputValue(), '旧页草稿')
    assert.ok(await send.isEnabled())
    await project(4).click()
    await project(4).click()
    assert.equal(count('workspaceSessions'), 2)
    assert.equal(count('inspect'), 0)
    await page.locator('[data-action=openProject]').click()
    await page.getByRole('menuitem', { name: /打开本机文件夹/ }).click()
    await page.fill('#root', '/offline/9')
    await button('打开').click()
    await page.locator('[data-workspace-id=w9]').getByText('工作区读取中断').waitFor()
    assert.equal(count('create'), 0)
    assert.equal(await entry.inputValue(), '旧页草稿')
    failed = false
    await page.locator('[data-workspace-id=w9]').getByRole('button', { name: '重试' }).click()
    await page.locator('[data-workspace-id=w9][aria-busy=false]:empty').waitFor({ state: 'attached' })
    assert.equal(count('create'), 0)
    assert.equal(await page.evaluate(k => JSON.parse(sessionStorage.getItem(k)).sessionID, targetKey), 'older')
    trace = false
    await page.reload()
    await page.getByText('内容 older').waitFor()
    await session('front').waitFor()
    assert.equal(await session('older').getAttribute('aria-current'), 'page')
    const detail = page.locator('#detail')
    await detail.getByText('检查启动状态', { exact: true }).waitFor()
    assert.equal(await detail.getByRole('heading', { name: '任务', exact: true }).count(), 1)
    assert.equal(await detail.getByRole('tab').count(), 2)
    assert.equal(await detail.getByRole('tab', { name: /^AGENTS/ }).getAttribute('aria-selected'), 'true')
    assert.equal(await detail.getByRole('button', { name: '查看全部子 Agent', exact: true }).count(), 1)
    assert.equal(await detail.getByText('后台命令').count(), 0)
    assert.equal(count('inspect'), 0)
    await button('关闭任务面板').click()
    await page.locator('[data-tool=edit_file]').click()
    assert.equal(count('inspect'), 0)
    await button('查看变更').click()
    const diff = page.getByRole('dialog', { name: 'src/示例.ts' })
    await diff.getByText('未暂存', { exact: true }).waitFor()
    await diff.getByText('已暂存', { exact: true }).waitFor()
    assert.deepEqual(await diff.locator('pre').allTextContents(), ['-index\n+working', '-base\n+index'])
    assert.equal(count('inspect'), 2)
    await page.keyboard.press('Escape')
    await button('打开任务面板').click()
    await detail.getByText('检查启动状态', { exact: true }).waitFor()
    await button('更多页面').click()
    await page.getByRole('menuitem', { name: '打开工作区' }).click()
    assert.equal(count('inspect'), 2)
    await Promise.all([response('inspect', q => q.action === 'status'), button('Git 状态').click()])
    assert.equal(count('inspect'), 3)
    await page.keyboard.press('Escape')
    assert.equal(count('create'), 0)
    assert.equal(marks.length, milestones.length)
    await page.locator('#titlebar [data-action=bot]').click()
    for (const text of ['已完成', '重联']) {
      await entry.fill(text)
      await Promise.all([response('botSnapshot', q => !!q.runID), send.click()])
      await page.locator('#composer[aria-busy=false] #send[aria-label="发送"]:disabled').waitFor()
      assert.equal(count('botStream', q => q.text === text), 1)
      if (text === '已完成') await session('rejoined').waitFor()
    }
    assert.equal(count('botStream'), 3)
    assert.equal(count('botStream', q => !Object.hasOwn(q, 'text')), 1)
    // Each response order must honor the settings model in both directions.
    // An explicit new session and automatic creation after opening an empty target
    // must not consult the stale catalog label or refresh unrelated workspaces.
    for (const last of ['settingsGet', 'bootstrap']) for (const enabled of [true, false]) for (const open of [false, true]) {
      race = { last, enabled, gate: latch() }
      const before = calls.length
      const first = last === 'settingsGet' ? 'bootstrap' : 'settingsGet'
      await page.evaluate(k => sessionStorage.removeItem(k), targetKey)
      await Promise.all([response(first), page.reload()])
      await entry.fill('模型竞态草稿')
      if (last === 'settingsGet') {
        await project(9).waitFor()
        assert.ok(await button('新建会话 项目 9').isDisabled())
      } else assert.equal(await project(9).count(), 0)
      assert.equal(calls.slice(before).filter(q => q.op === 'create').length, 0)
      race.gate.release()
      await page.locator('[data-action=openProject]:enabled').waitFor()
      assert.equal(calls.slice(before).filter(q => q.op === 'bootstrap').length, 1)
      assert.equal(calls.slice(before).filter(q => q.op === 'settingsGet').length, 1)
      assert.equal(calls.slice(before).filter(q => q.op === 'workspaceSessions').length, 0)
      if (open) {
        await page.locator('[data-action=openProject]').click()
        await page.getByRole('menuitem', { name: /打开本机文件夹/ }).click()
        await page.fill('#root', '/offline/9')
        await button('打开').click()
      } else {
        await project(9).hover()
        await button('新建会话 项目 9').click()
      }
      if (enabled) await page.getByText('内容 created').waitFor()
      else {
        await page.locator('#rail section[aria-busy=false] [data-workspace-id=w9][aria-busy=false]:empty').waitFor({ state: 'attached' })
        assert.equal(await button('添加模型').count(), 0)
        assert.equal(await page.getByText(/尚未添加对话模型|尚未选择默认模型/).count(), 0)
        assert.equal(await entry.inputValue(), '模型竞态草稿')
      }
      const changes = calls.slice(before)
      assert.equal(changes.filter(q => q.op === 'create').length, Number(enabled))
      assert.equal(changes.filter(q => q.op === 'bootstrap').length, open ? 2 : 1)
      assert.ok(changes.filter(q => q.op === 'workspaceSessions').every(q => q.workspaceID === 'w9'))
    }
    race = { enabled: true, stale: true, reads: 0, gate: latch() }
    await page.evaluate(k => sessionStorage.removeItem(k), targetKey)
    await page.reload()
    await page.locator('[data-action=openProject]:enabled').waitFor()
    await project(9).click()
    await page.locator('[data-workspace-id=w9]').getByText('正在加载会话…').waitFor()
    await project(9).click()
    await project(9).click()
    await project(9).hover()
    await button('新建会话 项目 9').click()
    await page.getByText('内容 created').waitFor()
    assert.equal(race.reads, 1)
    race.gate.release()
    await session('newer').waitFor()
    assert.equal(race.reads, 2)
    assert.equal(await session('obsolete').count(), 0)
    assert.equal(await session('created').getAttribute('aria-current'), 'page')
    // A remembered selection can expand the rail, but it grants neither a
    // connection nor access to the previous remote session's list or body.
    race = undefined
    idleSSH = true
    for (const remembered of [false, true]) {
      await page.evaluate(([key, remember]) => {
        if (remember) sessionStorage.setItem(key, JSON.stringify({ workspaceID: 'w19', sessionID: 'old-ssh' }))
        else sessionStorage.removeItem(key)
      }, [targetKey, remembered])
      const before = calls.length
      await Promise.all([response('bootstrap'), response('settingsGet'), response('botSnapshot'), response('watchState'), page.reload()])
      if (!remembered) await project(19).click()
      const target = page.locator('[data-workspace-id=w19] [data-action=sshTarget]')
      await target.getByText('未连接', { exact: true }).waitFor()
      assert.ok(await target.isEnabled())
      if (remembered) {
        await button('SSH 连接').waitFor()
        assert.ok(await send.isDisabled())
      }
      await project(19).click()
      await project(19).click()
      await target.waitFor()
      // The mocked watch ends at ready and can resubscribe independently.
      const requests = calls.slice(before).filter(q => q.op !== 'watchState')
      assert.deepEqual(requests.map(q => q.op).sort(), ['bootstrap', 'botSnapshot', 'settingsGet'])
      assert.ok(requests.every(q => !q.workspaceID && !q.sessionID && !q.host))
    }
    console.log('SSH 已启用未连接，空选择和恢复旧会话均只发 3 个首屏请求，另有状态订阅，连接和历史读取均 0')
    assert.equal(marks.length, milestones.length)
    assert.deepEqual(errors, [])
    console.log('默认模型与目录先后到达、正反配置、手动和自动新建共八种组合通过')
    console.log('工作台启动分段、输入与窗口、未展开搜索、分页、慢响应、失败重试、权限和 Bot 断流重联通过')
  } finally {
    race?.gate.release()
    for (const gate of [bootstrap, config, bot, delayed, history]) gate.release()
    await page.close()
  }
}
module.exports = startup
if (require.main === module) {
  chromium.launch({ channel: 'chrome', args: ['--disable-background-networking'] })
    .then(async browser => { try { await startup(browser) } finally { await browser.close() } })
    .catch(e => { console.error(e); process.exitCode = 1 })
}
