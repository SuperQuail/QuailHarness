// Exercise the built desktop bundle with a private, intercepted loopback origin.
const assert = require('node:assert/strict')
const { chromium } = require('playwright-core')

async function todoWorkbench(browser) {
  const page = await browser.newPage({ viewport: { width: 1380, height: 780 }, serviceWorkers: 'block', reducedMotion: 'reduce' })
  page.setDefaultTimeout(5000)
  const origin = 'http://127.0.0.1:19288'
  const errors = [], inspections = [], rereads = [], widths = []
  const settings = { version: 1, model: '离线', configured: [], maxPermission: '工作区读写',
    document: { preferences: { sendKey: 'Enter' }, catalog: { defaultModel: 'm', providers: [{ id: 'local', enabled: true, protocol: 'compatible', name: '本地',
      models: [{ id: 'm', name: '离线', request: 'offline', kind: 'chat', enabled: true, context: 32000 }] }] } } }
  // The intercepted fetch still goes through the production NDJSON reader.
  await page.addInitScript(() => {
    const request = window.fetch.bind(window)
    window.fetch = async (url, init) => {
      const q = init?.body && JSON.parse(init.body)
      if (q?.op === 'watchAgent') {
        window.agentWatches ??= []
        window.agentWatches.push([q.runID, q.taskID, q.after])
        return new Response(new ReadableStream({ start(controller) {
          init.signal.addEventListener('abort', () => controller.close(), { once: true })
        } }))
      }
      if (q?.op !== 'watch') return request(url, init)
      window.lastWatched = q.runID
      return new Response(new ReadableStream({ start(controller) {
        init.signal.addEventListener('abort', () => controller.close(), { once: true })
        // The continuation subscribes before its first snapshot (cursor 9).
        let seq = Math.max(q.after, 9)
        const emit = (kind, data, taskID) => {
          const event = { kind, seq: ++seq, persistent: true, runID: q.runID, taskID, version: 2, turnID: data.turnID, data }
          controller.enqueue(new TextEncoder().encode(JSON.stringify(event) + '\n'))
        }
        window.updatePlan = (data, taskID = 'main') => emit('todo.updated', data, taskID)
        window.stopMain = () => emit('run.cancel', {}, 'main')
        window.askChild = () => emit('input.requested', {}, 'continued')
        window.updateUsage = (version, usedTokens, taskID = 'main') => emit('context.usage', {
          version, requestID: `request/${version}`, turnID: String(version), modelID: 'm@pin', usedTokens,
          window: 128000, reserve: 32000, soft: 96000, hard: 96000, compacting: false, source: 'measured',
        }, taskID)
      } }), { headers: { 'Content-Type': 'application/x-ndjson' } })
    }
  })
  const long = '复核' + 'x'.repeat(510)
  const plan = { version: 3, items: [
    { id: 'a', text: '已确认输入', status: 'completed' },
    { id: 'b', text: long, status: 'in_progress' },
    { id: 'c', text: '汇总验证结果', status: 'pending' },
  ] }
  const controls = []
  const sessions = ['empty', 'todo', 'agents', 'stopping', 'stopped', 'both'].map(id => ({ id, title: `会话 ${id}`, workspaceID: 'w', modelID: 'm',
    model: '离线', verified: true, runID: 'run-' + id, sessionVersion: 3, version: 2, cursor: 9,
    state: id === 'stopping' ? 'CancelRequested' : id === 'both' || id === 'agents' ? 'Running' : 'Succeeded' }))
  page.on('pageerror', e => errors.push(e.message))
  await page.route('**/*', async route => {
    const req = route.request()
    const url = new URL(req.url())
    if (url.origin !== origin) { errors.push('外部请求'); return route.abort() }
    if (url.pathname === '/') return route.fulfill({ path: 'dist/index.html' })
    if (['/app.js', '/app.css'].includes(url.pathname)) return route.fulfill({ path: 'dist' + url.pathname })
    if (url.pathname !== '/api/workbench') return route.fulfill({ status: 204 })
    const q = req.postDataJSON()
    if (['messages', 'bootstrap', 'inspect'].includes(q.op)) rereads.push(q.op)
    const reply = json => route.fulfill({ json })
    switch (q.op) {
      case 'bootstrap': return reply({ projects: [{ id: 'p', name: '离线项目', defaultWorkspaceID: 'w', version: 1 }],
        workspaces: [{ id: 'w', projectID: 'p', root: '/offline', name: '离线项目', repositoryID: 'repo' }], model: '离线', revision: 9 })
      case 'watchState': return route.fulfill({ contentType: 'application/x-ndjson', body: JSON.stringify({ kind: 'ready', revision: q.after }) + '\n' })
      case 'botSnapshot': return reply({ botMessages: [], items: [] })
      case 'settingsGet': return reply(settings)
      case 'settingsSave': {
        const width = q.document?.appearance?.detailWidth
        if (q.version !== settings.version || width !== [356, 240][widths.length] || !width || q.decision || q.secrets) {
          errors.push('unexpected settingsSave')
          return route.fulfill({ status: 400, json: { error: '意外设置' } })
        }
        widths.push(width)
        settings.document = q.document
        settings.version++
        return reply(settings)
      }
      case 'workspaceSessions': return reply({ sessions: sessions.filter(s => !q.sessionID || q.sessionID === s.id), total: sessions.length })
      case 'agentDetail': {
        const continued = q.taskID === 'continued'
        return reply({
          goal: '检查委派结果', model: '离线', cursor: 9,
          messages: continued ? [
            { id: 'prior', sender: 'user', seq: -1, text: '此前的补充' },
            { id: 'additional', sender: 'user', seq: 2, text: '继续分析' },
          ] : [],
        })
      }
      case 'agentControl': {
        controls.push(q)
        if (q.sessionID === 'agents') return reply({ state: 'Accepted' })
        const session = sessions.find(s => s.id === 'stopped')
        Object.assign(session, { runID: 'private-run', state: 'Running', version: 1, sessionVersion: 4, childConversation: true })
        return reply({ state: 'Accepted', runID: session.runID, taskID: 'continued' })
      }
      case 'runControl': {
        controls.push(q)
        const session = sessions.find(s => s.id === 'stopped')
        Object.assign(session, { version: 3, waitReason: '', cursor: 11 })
        return reply({ state: 'Running' })
      }
      case 'messages': {
        const session = sessions.find(s => s.id === q.sessionID)
        const { runID, id } = session
        const task = (taskID, summary, state) => ({ id: taskID, kind: 'task', state, taskID, runID, summary, agent: { parentID: 'main', version: 2 } })
        if (q.before) return reply({ latest: false, messages: [{ lineID: 'old', role: 'user', runID, text: '较早的正文' }],
          activity: [task('old', '过期委派', 'Running')], todoPlan: { version: 999, items: [{ id: 'wrong', text: '过期清单', status: 'pending' }] } })
        const activity = [{ id: 'manual', kind: 'task', taskID: 'manual', runID, state: 'Running', summary: '普通手工任务' },
          { id: 'edit', kind: 'tool', runID, name: 'edit_file', state: 'Succeeded', args: { path: 'src/main.ts' } }]
        if (['both', 'agents', 'stopping'].includes(id)) {
          activity.push(task('active', '核验输出', id === 'stopping' ? 'CancelRequested' : 'Running'), task('done', '收集资料', 'Succeeded'))
        }
        if (id === 'stopped') {
          if (session.childConversation) {
            activity.push(task('continued', '继续核验', 'Running'))
            if (session.waitReason === 'input') activity.push({ id: 'question', taskID: 'continued', runID,
              kind: 'tool', name: 'ask_user', state: 'Pending', args: { question: '选择核验范围', choices: ['仅前端', '全部'] } })
          } else {
            const stopped = task('previous', '允许续聊', 'Cancelled')
            Object.assign(stopped.agent, { canContinue: true, sessionVersion: session.sessionVersion })
            activity.push(stopped, task('no-grant', '未授权续聊', 'Cancelled'),
              { ...task('stale', '授权已过期', 'Cancelled'), agent: { ...stopped.agent, sessionVersion: 1 } })
          }
        }
        return reply({ ...session, session, latest: true, taskID: 'main', previous: 'older', activity,
          todoPlan: id === 'both' || id === 'todo' ? plan : null,
          messages: [{ lineID: id, role: 'assistant', runID, text: '正文 ' + id }] })
      }
      case 'inspect':
        inspections.push([q.action, q.path])
        return reply({ text: q.action === 'status' ? '{}' : `-${q.action}\n+main` })
      default:
        errors.push('unexpected ' + q.op)
        return route.fulfill({ status: 400, json: { error: '意外请求' } })
    }
  })
  try {
    await page.goto(origin + '/#workbench/mock/native')
    const project = page.locator('[data-action=project][data-id=p]')
    if (await project.getAttribute('aria-expanded') === 'false') await project.click()
    const detail = page.locator('#detail')
    const button = name => page.getByRole('button', { name, exact: true })
    const choose = async id => {
      await page.locator(`#rail [data-action=session][data-id="${id}"]`).click()
      await page.getByText(`正文 ${id}`, { exact: true }).waitFor()
      assert.equal(await detail.getByText('普通手工任务').count(), 0)
    }
    const heading = text => detail.getByRole('heading', { name: text, exact: true }).waitFor()
    const todo = detail.getByRole('list', { name: 'TODO' })
    const completed = detail.locator('ol[aria-label="TODO"] li[aria-label^="已完成，"]')
    const task = detail.getByText('核验输出', { exact: true })
    const overview = button('查看全部子 Agent')
    const tabs = detail.getByRole('tablist', { name: '任务页面' })
    const todoTab = tabs.getByRole('tab', { name: /^TODO/ })
    const agentsTab = tabs.getByRole('tab', { name: /^AGENTS/ })
    const emptyPanel = async () => {
      const panel = detail.getByRole('tabpanel')
      assert.equal(await panel.innerText(), '')
      assert.equal(await panel.locator(':scope > *').count(), 0)
    }
    const selected = async (tab, name) => {
      assert.equal(await tab.getAttribute('aria-selected'), 'true')
      assert.equal(await tab.getAttribute('tabindex'), '0')
      assert.equal(await tabs.innerText(), '')
      assert.equal(await tab.evaluate(el => getComputedStyle(el).borderBottomWidth), '0px')
      assert.equal(await detail.getByRole('tabpanel').count(), 1)
      await detail.getByRole('tabpanel', { name }).waitFor()
    }
    await choose('empty')
    await heading('任务')
    assert.equal(await tabs.getByRole('tab').count(), 2)
    for (const [tab, name] of [[todoTab, 'TODO'], [agentsTab, 'AGENTS']]) {
      assert.ok(await tab.locator(`[title="${name}"] svg`).isVisible())
    }
    await selected(todoTab, 'TODO')
    assert.equal(await detail.locator('header').evaluate(el => el.offsetHeight), 36)
    // The panel divider continues the conversation header, independently of the selected tab.
    const divider = header => header.evaluate(el => ({
      bottom: el.getBoundingClientRect().bottom,
      border: getComputedStyle(el).borderBottom,
    }))
    const mainDivider = await divider(page.locator('#main > header'))
    assert.match(mainDivider.border, /^1px solid /)
    assert.deepEqual(await divider(detail.locator('header')), mainDivider)
    await emptyPanel()
    if (process.env.QH_EMPTY_TASK_SCREEN) await detail.screenshot({ path: process.env.QH_EMPTY_TASK_SCREEN })
    await agentsTab.click()
    await selected(agentsTab, 'AGENTS')
    assert.deepEqual(await divider(detail.locator('header')), mainDivider)
    await emptyPanel()
    await choose('todo')
    await heading('任务')
    await selected(todoTab, 'TODO')
    await detail.getByText('汇总验证结果', { exact: true }).waitFor()
    assert.equal(await overview.count(), 0)
    assert.equal(await todo.getByRole('listitem').count(), 3)
    assert.equal(await todo.locator('input,button').count(), 0)
    assert.deepEqual(await todo.locator('li').evaluateAll(rows => rows.map(row => row.getAttribute('aria-label'))),
      ['已完成，已确认输入', '进行中，' + long, '待办，汇总验证结果'])
    assert.equal(await completed.count(), 1)
    await choose('agents')
    await heading('任务')
    await selected(agentsTab, 'AGENTS')
    await task.waitFor()
    assert.equal(await todo.count(), 0)
    await choose('stopping')
    await heading('任务')
    await selected(agentsTab, 'AGENTS')
    await detail.getByRole('button', { name: /正在停止.*核验输出/ }).waitFor()
    await page.locator('#send[aria-label="正在停止"]:disabled').waitFor()
    await task.click()
    const childEntry = page.locator('#agent-entry')
    const activeChild = page.locator('#agents [data-agent="active"]')
    await activeChild.getByText('正在停止').waitFor()
    await activeChild.locator('#agent-send[aria-label="正在停止"]:disabled').waitFor()
    assert.ok(await childEntry.isDisabled())
    assert.equal(await activeChild.getByRole('button', { name: '停止', exact: true }).count(), 0)
    assert.deepEqual(await page.evaluate(() => window.agentWatches ?? []), [])
    await button('返回主对话').click()
    await choose('agents')
    await task.click()
    const primary = activeChild.locator('#agent-send')
    await primary.waitFor()
    assert.equal(await primary.getAttribute('aria-label'), '停止')
    assert.ok(await primary.isEnabled())
    assert.equal(await activeChild.getByRole('button', { name: '停止', exact: true }).count(), 1)
    if (process.env.QH_AGENT_SCREEN) await page.screenshot({ path: process.env.QH_AGENT_SCREEN + '.running.png' })
    await primary.click()
    await page.getByRole('dialog', { name: '停止子 Agent' }).getByRole('button', { name: '取消' }).click()
    await childEntry.press('Enter')
    assert.deepEqual(controls, [])
    await childEntry.fill('稍后再检查')
    assert.ok(await primary.isEnabled())
    assert.equal(await primary.getAttribute('aria-label'), '发送')
    assert.equal(await activeChild.getByRole('button', { name: '停止', exact: true }).count(), 0)
    await childEntry.press('Enter')
    await activeChild.locator('#agent-send[aria-label="停止"]:enabled').waitFor()
    assert.equal(await childEntry.inputValue(), '')
    assert.deepEqual(controls.map(c => [c.action, c.taskID, c.sessionVersion]), [['send', 'active', undefined]])
    await childEntry.fill('只属于当前会话')
    // A parent stop can reach this pane before the child reports its own status.
    Object.assign(sessions.find(s => s.id === 'agents'), { state: 'CancelRequested', version: 3, cursor: 10 })
    await page.evaluate(() => window.stopMain())
    await activeChild.locator('#agent-send[aria-label="正在停止"]:disabled').waitFor()
    assert.ok(await childEntry.isDisabled())
    assert.equal(await childEntry.inputValue(), '只属于当前会话')
    await activeChild.locator('#agent-composer').evaluate(form => form.requestSubmit())
    assert.equal(controls.length, 1)
    await button('返回主对话').click()
    await choose('stopping')
    await task.click()
    await activeChild.locator('#agent-send[aria-label="正在停止"]:disabled').waitFor()
    assert.equal(await childEntry.inputValue(), '', '不同会话内同名任务不能共用草稿')
    await button('返回主对话').click()
    await choose('stopped')
    const parentDraft = page.locator('#entry')
    await parentDraft.fill('主会话草稿')
    await page.locator('#composer input[type=file]:not([webkitdirectory])').setInputFiles({
      name: 'parent.txt', mimeType: 'text/plain', buffer: Buffer.from('仅供主会话读取'),
    })
    await page.locator('#attachments').getByText('parent.txt').waitFor()
    for (const name of ['未授权续聊', '授权已过期']) {
      await detail.getByText(name, { exact: true }).click()
      await page.locator('#agent-conversation').getByText('检查委派结果', { exact: true }).waitFor()
      assert.equal(await childEntry.count(), 0)
      await button('返回主对话').click()
    }
    await detail.getByText('允许续聊', { exact: true }).click()
    await page.getByPlaceholder('发送消息继续…').waitFor()
    await childEntry.fill('继续分析')
    await childEntry.press('Enter')
    const continued = page.locator('[data-agent="continued"]')
    await continued.getByText('继续分析', { exact: true }).waitFor()
    assert.ok(await continued.getByText('此前的补充', { exact: true }).isVisible())
    await page.waitForFunction(() => window.lastWatched === 'private-run')
    assert.deepEqual(controls.map(c => [c.action, c.taskID, c.version, c.sessionVersion]), [
      ['send', 'active', 2, undefined], ['send', 'previous', 2, 3],
    ])
    await button('返回主对话').click()
    assert.equal(await parentDraft.inputValue(), '主会话草稿')
    assert.equal(await page.locator('#conversation').getByText('继续分析').count(), 0)
    await parentDraft.press('Enter')
    assert.equal(await page.locator('#send').getAttribute('aria-label'), '停止')
    await button('查看子对话').click()
    await continued.getByText('继续分析', { exact: true }).waitFor()
    Object.assign(sessions.find(s => s.id === 'stopped'), { waitReason: 'input', version: 2, cursor: 10 })
    await page.evaluate(() => window.askChild())
    const question = page.getByRole('form', { name: '子 Agent 提问' })
    await question.getByText('选择核验范围').waitFor()
    assert.equal(await childEntry.count(), 0)
    await question.getByRole('button', { name: '仅前端' }).click()
    const answer = question.getByRole('textbox')
    assert.equal(await answer.inputValue(), '仅前端')
    await button('返回主对话').click()
    assert.equal(await parentDraft.count(), 0)
    assert.equal(await answer.inputValue(), '仅前端')
    await answer.press('Enter')
    await question.waitFor({ state: 'detached' })
    assert.equal(controls.length, 3)
    const reply = controls.at(-1)
    assert.deepEqual([reply.op, reply.runID, reply.action, reply.version, reply.text], ['runControl', 'private-run', 'append', 2, '仅前端'])
    assert.ok(!reply.attachments && !reply.fileReferences)
    assert.equal(await page.locator('#conversation').getByText('仅前端').count(), 0)
    await page.locator('#attachments').getByText('parent.txt').waitFor()
    assert.equal(await parentDraft.inputValue(), '主会话草稿')
    console.log('主任务停止中禁用、子任务运行中补充、停止后续聊许可与会话版本校验、独立子对话问答及主草稿与附件隔离通过')
    await choose('both')
    await heading('任务')
    await selected(todoTab, 'TODO')
    await todo.waitFor()
    if (process.env.QH_TODO_SCREEN) await page.screenshot({ path: process.env.QH_TODO_SCREEN })
    assert.equal(await task.isVisible(), false)
    await todoTab.press('ArrowRight')
    await selected(agentsTab, 'AGENTS')
    await overview.waitFor()
    await task.waitFor()
    assert.equal(await todo.isVisible(), false)
    assert.ok(await agentsTab.evaluate(tab => tab === document.activeElement))
    await agentsTab.press('Home')
    await selected(todoTab, 'TODO')
    await todo.waitFor()
    await page.locator('[data-action=earlierMessages]').click()
    await page.getByText('较早的正文', { exact: true }).waitFor()
    assert.equal(await detail.getByText(/过期委派|过期清单/).count(), 0)
    assert.equal(await completed.count(), 1)
    await heading('任务')
    assert.deepEqual(inspections, [])
    await page.locator('[data-tool=edit_file]').click()
    await button('查看变更').click()
    const diff = page.getByRole('dialog', { name: 'src/main.ts' })
    await diff.getByText('已暂存', { exact: true }).waitFor()
    assert.deepEqual(await diff.locator('pre').allTextContents(), ['-diff\n+main', '-staged\n+main'])
    assert.deepEqual(inspections.slice().sort(), [['diff', 'src/main.ts'], ['staged', 'src/main.ts']])
    await page.keyboard.press('Escape')
    await todo.waitFor()
    await button('更多页面').click()
    await page.getByRole('menuitem', { name: '打开工作区' }).click()
    await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.request().postDataJSON()?.action === 'status'), button('Git 状态').click()])
    assert.deepEqual(inspections.slice(2), [['status', undefined]])
    await page.keyboard.press('Escape')
    const resize = detail.getByRole('separator', { name: '调整右侧面板宽度' })
    const rect = await resize.boundingBox()
    await resize.hover()
    await page.mouse.down()
    await page.mouse.move(rect.x + rect.width / 2 - 56, rect.y + rect.height / 2, { steps: 5 })
    // Settle each debounced preference write before measuring stream-only updates.
    const saved = () => page.waitForResponse(r => r.request().method() === 'POST' && r.request().postDataJSON()?.op === 'settingsSave')
    await Promise.all([saved(), page.mouse.up()])
    await page.waitForFunction(() => document.querySelector('#detail').offsetWidth === 356)
    await Promise.all([saved(), resize.press('Home')])
    await page.waitForFunction(() => document.querySelector('#detail').offsetWidth === 240)
    assert.deepEqual(widths, [356, 240])
    const fits = async () => {
      await todo.getByText(long, { exact: true }).waitFor()
      for (const area of [tabs, detail.getByRole('tabpanel')]) {
        assert.ok(await area.evaluate(el => el.scrollWidth <= el.clientWidth && document.documentElement.scrollWidth <= innerWidth))
      }
    }
    await fits()
    await page.setViewportSize({ width: 420, height: 700 })
    await button('打开任务面板').click()
    await fits()
    await button('关闭任务面板').click()
    await button('打开任务面板').click()
    await fits()
    await page.waitForFunction(() => !!window.updatePlan)
    const before = rereads.length
    await agentsTab.click()
    await task.waitFor()
    await page.evaluate(({ items }) => {
      // The two component versions are independent, even within one batch.
      window.updateUsage(6, 15000)
      window.updatePlan({ version: 4, items: [items[2], items[0], { ...items[1], text: '复核完成', status: 'completed' }] })
      window.updateUsage(8, 22000)
      window.updatePlan({ version: 999, items: [] }, 'active')
      window.updateUsage(999, 8000, 'active')
      window.updatePlan({ version: 3, items: [] })
      window.updateUsage(6, 15000)
    }, plan)
    await completed.nth(1).waitFor({ state: 'attached' })
    assert.equal(await completed.count(), 2)
    assert.equal(await todo.isVisible(), false)
    const arc = page.locator('#usage circle[stroke-dasharray]')
    await arc.waitFor({ state: 'attached' })
    const fill = async () => Number((await arc.getAttribute('stroke-dasharray')).split(' ')[0])
    assert.equal(await fill(), 17.1875)
    await selected(agentsTab, 'AGENTS')
    await todoTab.click()
    assert.deepEqual(await todo.locator('li').allTextContents(), ['汇总验证结果', '已确认输入', '复核完成'])
    await page.evaluate(() => window.updatePlan({ version: 5, items: [] }))
    await todo.waitFor({ state: 'detached' })
    await selected(todoTab, 'TODO')
    await emptyPanel()
    await agentsTab.click()
    await task.waitFor()
    await heading('任务')
    assert.equal(await fill(), 17.1875)
    assert.deepEqual(rereads.slice(before), [])
    console.log('切换页签后同批清单 v4、计量 v8，子任务和旧版本均忽略，清空 v5 后主圆环仍为 17.1875%，额外读取 0')
    assert.deepEqual(errors, [])
    console.log('TODO 和 AGENTS 图标页签、空页留白、键盘、停止状态、旧页隔离、增量更新和清空、512 字符、拖宽、窄屏及按需 Git 查询通过')
  } finally { await page.close() }
}

module.exports = todoWorkbench
if (require.main === module) {
  chromium.launch({ channel: 'chrome', args: ['--disable-background-networking', '--no-proxy-server',
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'] }).then(async browser => {
    try { await todoWorkbench(browser) } finally { await browser.close() }
  }).catch(err => { console.error(err); process.exitCode = 1 })
}
