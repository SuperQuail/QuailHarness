// Real streaming loopback, desktop IIFE and synthetic data only. No external requests.
const assert = require('node:assert/strict')
const { createServer } = require('node:http')
const { readFileSync } = require('node:fs')
const { chromium } = require('playwright-core')
const row = (id, title = id) => ({ id, workspaceID: 'w0', title, model: '离线', verified: true,
  sessionVersion: 1, runID: '', state: 'Idle', version: 1, cursor: 0 })
const line = (n, extra = {}) => ({ lineID: `id/${n}`, role: 'user', text: `记录 ${n}`, ...extra })
const cursor = n => `before/不透明+${n}==`

const usage = (version, turnID = 'turn') => ({ version, requestID: 'request/' + version, turnID,
  modelID: 'offline', usedTokens: version * 100, window: 128000, reserve: 4000, soft: 80000, hard: 124000,
  source: version % 2 ? 'estimate' : 'measured', compacting: false })
const plan = version => ({ version, items: [{ id: 'one', text: '清单 ' + version, status: 'in_progress' }] })

async function incremental(browser) {
  const projects = Array.from({ length: 80 }, (_, n) => ({ id: 'p' + n, name: '测试项目 ' + n, defaultWorkspaceID: 'w' + n, version: 1 }))
  const workspaces = projects.map(({ id, name, defaultWorkspaceID }) => ({ id: defaultWorkspaceID, projectID: id, name, root: '/offline/' + id }))
  workspaces[0].repositoryID = 'offline-git'
  const big = { ...row('large', '一万条消息'), runID: 'failed', state: 'Failed', cursor: 7 }
  const live = { ...row('live', '运行同步'), runID: 'live-1', state: 'Running', cursor: 40, version: 3 }
  const liveTarget = { workspaceID: live.workspaceID, sessionID: live.id }
  let snapshot = { taskID: 'root', contextUsage: usage(1), todoPlan: plan(1) }
  let body = [line('同步输入', { runID: live.runID })]
  let runStream, watchError, headGate, outsideList = false
  const frame = (kind, seq, data, extra = {}) => JSON.stringify({ kind, seq, data, persistent: true,
    runID: live.runID, taskID: snapshot.taskID, version: live.version, turnID: 'turn', ...extra }) + '\n'
  const small = row('other', '另一会话'), limited = row('summary', '仅有摘要'), delayed = row('delayed', '延迟会话')
  const split = { ...row('split', '跨页运行'), runID: 'shared', state: 'Running', version: 3, cursor: 17 }
  const agent = { kind: 'task', runID: split.runID, id: 'kept', taskID: 'kept', summary: '活跃检查任务', state: 'Running',
    agent: { parentID: 'main', version: 4 } }
  const job = { kind: 'tool', runID: split.runID, seq: 12, id: 'job', jobID: 'latest-job', state: 'Running',
    name: 'exec_command', args: { argv: ['npm', 'run', 'current'] } }
  const dense = { ...row('dense', '多轮工具调用'), runID: 'dense-run', state: 'Succeeded' }
  let sessions = [big, small, limited, split, live, dense, delayed, row('secondary', '批选第二条')]
  const lines = Array.from({ length: 10000 }, (_, n) => line(n))
  lines[9900] = line(9900, { runID: 'same', seq: 0, text: '相同输入' })
  lines[9901] = line(9901, { runID: 'same', seq: 4, text: '相同输入' })
  lines[9998] = line(9998, { runID: 'failed', seq: 0, text: '失败输入' })
  lines[9999] = line(9999, { runID: 'failed', role: 'failure', text: '模型曾失败' })
  const shared = [{ id: 'a', kind: 'text', runID: 'same', seq: 2, summary: '分页间的活动' },
    { id: 'b', kind: 'text', runID: 'same', summary: '无序号活动' }]
  const calls = [], errors = [], streams = new Set(), holds = []
  const count = (op, predicate = () => true) => calls.filter(q => q.op === op && predicate(q)).length
  function hold() {
    let release
    const wait = new Promise(resolve => { release = resolve })
    holds.push(release)
    return { wait, release }
  }
  let revision = 20, stateStream, maxStreams = 0, earlierGate, listGate, earlierError, headError, receipt
  let railGate, railDenied = false, railRows = [{ ...row('rail', '首批会话'), workspaceID: 'w1' }]
  let replay = []
  const emit = (kind, fields = {}) => stateStream.write(JSON.stringify({ kind, revision: ++revision, ...fields }) + '\n')
  const target = { workspaceID: 'w0', sessionID: 'large' }
  const server = createServer(async (req, res) => {
    try {
      if (req.url !== '/api/workbench') {
        const type = { '/': 'text/html', '/app.js': 'text/javascript', '/app.css': 'text/css' }[req.url]
        if (!type) return res.writeHead(204).end()
        res.setHeader('Content-Type', type)
        return res.end(readFileSync('dist' + (req.url === '/' ? '/index.html' : req.url)))
      }
      assert.equal(req.method, 'POST')
      let raw = ''
      for await (const chunk of req) raw += chunk
      const q = JSON.parse(raw)
      calls.push(q)
      const reply = (body, status = 200) => {
        if (!res.destroyed) res.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(body))
      }
      switch (q.op) {
        case 'bootstrap': return reply({ projects, workspaces, revision, model: '离线' })
        case 'settingsGet': return reply({ version: 1, model: '离线', maxPermission: '工作区只读',
          document: { preferences: { sendKey: 'Enter' }, catalog: { providers: [] } } })
        case 'watchState':
          assert.deepEqual(Object.keys(q).sort(), ['after', 'op'])
          assert.ok(Number.isSafeInteger(q.after) && q.after >= 0)
          stateStream = res
          streams.add(res)
          maxStreams = Math.max(maxStreams, streams.size)
          res.on('close', () => streams.delete(res))
          res.writeHead(200, { 'Content-Type': 'application/x-ndjson' })
          for (const event of replay) res.write(JSON.stringify(event) + '\n')
          replay = []
          res.write(JSON.stringify({ kind: 'ready', revision }) + '\n')
          return
        case 'botSnapshot': return reply({ botMessages: [], items: [
          { id: 'item', title: '活跃工作区', workspaceID: 'w2', sessionID: 'worker', runID: 'active', state: 'Running', version: 1 },
        ] })
        case 'workspaceSessions': {
          assert.equal(q.limit, 50)
          assert.ok(['w0', 'w1', 'w2'].includes(q.workspaceID), '错误读取闲置工作区')
          if (q.workspaceID === 'w1') {
            if (railDenied) return reply({ error: '无法访问列表' }, 403)
            const index = q.before ? Number(q.before.split('/').at(-1)) : 0
            const rows = q.sessionID ? railRows.filter(s => s.id === q.sessionID) : railRows.slice(index, index + 1)
            const next = !q.sessionID && index + 1 < railRows.length ? `rail/${railRows[0].sessionVersion}/${index + 1}` : undefined
            if (railGate) await railGate.wait
            return reply({ sessions: rows, next })
          }
          if (q.workspaceID !== 'w0') return reply({ sessions: [] })
          if (q.sessionID) return reply({ sessions: sessions.filter(s => s.id === q.sessionID) })
          if (outsideList) return reply({ sessions: [row('new'), ...sessions.filter(s => s !== live)], next: 'more' })
          if (q.before) {
            assert.equal(q.before, 'list +/=')
            const old = [...sessions.slice(-2), row('extra')]
            if (listGate) await listGate.wait
            return reply({ sessions: old })
          }
          return reply({ sessions, next: 'list +/=' })
        }
        case 'messages': {
          assert.equal(q.limit, 100)
          assert.equal(q.workspaceID, 'w0')
          const session = sessions.find(s => s.id === q.sessionID)
          if (!session) return reply({ error: '会话已删除' }, 403)
          if (session === limited) return reply({ latest: true, runID: '', state: 'Idle', version: 1, cursor: 0, messages: [line('摘要')] })
          if (session === small) return reply({ ...small, latest: true, session, messages: [line('其他')] })
          if (session === dense) return reply({ ...dense, session, taskID: 'root', latest: true,
            messages: [line('工具', { runID: dense.runID, seq: 0 })],
            activity: Array.from({ length: 1800 }, (_, n) => ({ kind: 'tool', name: 'read_file', state: 'Succeeded',
              runID: dense.runID, taskID: 'root', turnID: `turn/${Math.floor(n / 3)}`, id: `tool/${n}`, seq: n + 1,
              args: { path: `file-${n}` }, result: { content: `content-${n}` } })),
          })
          if (session === live) {
            if (q.before) return reply({ latest: false, messages: [line('更早')], runID: live.runID, taskID: 'wrong',
              cursor: 999, version: 999, contextUsage: usage(999), todoPlan: plan(999) })
            const head = { ...session, ...snapshot, session: { ...session }, latest: true, previous: 'past', messages: body }
            if (headGate) await headGate.wait
            return reply(head)
          }
          if (session === split) {
            if (!q.before) return reply({ ...split, session, taskID: 'main', latest: true, previous: 'part',
              messages: [line('当前输入', { runID: split.runID, seq: 10 })], activity: [agent, job] })
            assert.equal(q.before, 'part')
            return reply({ ...split, session, latest: false, state: 'Cancelled', approvalID: 'stale',
              messages: [line('早先输入', { runID: split.runID, seq: 0 })], activity: [
                { kind: 'text', id: 'text', seq: 3, runID: split.runID, summary: '仅出现在旧页的活动' },
                { ...agent, summary: '过期副本', state: 'Cancelled' },
                { ...agent, id: 'stale', taskID: 'stale', summary: '过期控制' },
                { ...job, seq: 5, id: 'old', jobID: 'old', args: { argv: ['npm', 'run', 'historic'] } },
              ] })
          }
          if (session === delayed && !q.before) return reply({ ...delayed, latest: true, session, messages: [line('待删除')], previous: 'delayed' })
          if (q.before) {
            const end = q.before === 'delayed' ? 1 : [9900, 9800, 9700, 9901, 9902].find(n => cursor(n) === q.before)
            assert.ok(end)
            const page = { latest: false, runID: 'stale', state: 'Running', approvalID: 'stale-approval', version: 900,
              session: { ...session, title: '旧页绝不接管标题', verified: false },
              activity: [...shared, { id: 'stale', kind: 'task', runID: 'same', jobID: 'old', state: 'Running' }],
              messages: q.before === 'delayed' ? [line('延迟旧页')] : [...lines.slice(end - 100, end), lines[end]],
              previous: end > 100 ? cursor(end - 100) : undefined }
            if (earlierGate) await earlierGate.wait
            if (earlierError) return reply({ error: '窗口已过期' }, earlierError)
            return reply(page)
          }
          if (headError) return reply({ error: '无法核实消息' }, headError)
          return reply({ ...big, session: big, taskID: 'main', latest: true, previous: cursor(lines.length - 100),
            messages: lines.slice(-100), activity: shared, failureReason: big.state === 'Failed' ? '模型曾失败' : undefined })
        }
        case 'send':
          if (q.sessionID === live.id) {
            Object.assign(live, { runID: 'live-2', state: 'Running', version: 1, cursor: 1 })
            snapshot = { taskID: 'second-root', contextUsage: usage(1), todoPlan: plan(1) }
            body = [line('fresh', { runID: live.runID, text: q.text, requestKey: q.key })]
            return reply({ runID: live.runID })
          }
          assert.equal(q.sessionID, 'large')
          assert.match(q.key, /^[a-f0-9-]{36}$/i)
          receipt = q.key
          Object.assign(big, { runID: 'sent', state: 'Failed', version: 2, cursor: 8 })
          lines.push(line('sent', { runID: 'sent', seq: 0, requestKey: receipt, text: q.text }))
          for (let i = 0; i < 100; i++) lines.push(line('append' + i, { runID: 'sent', seq: i + 1 }))
          return reply({ runID: 'sent' })
        case 'watch':
          if (q.runID === live.runID) {
            if (watchError) {
              const status = watchError
              watchError = undefined
              return reply({ error: '无法续订' }, status)
            }
            runStream = res
          } else assert.ok(q.runID === 'sent' || q.runID === split.runID)
          res.writeHead(200, { 'Content-Type': 'application/x-ndjson' })
          res.write('\n')
          return
        default: throw Error('意外操作 ' + q.op)
      }
    } catch (error) {
      errors.push(error.message)
      if (!res.headersSent) res.writeHead(400)
      res.end()
    }
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const origin = `http://127.0.0.1:${server.address().port}`
  const page = await browser.newPage({ viewport: { width: 1366, height: 832 }, reducedMotion: 'reduce', serviceWorkers: 'block' })
  page.setDefaultTimeout(7000)
  page.on('pageerror', error => errors.push(error.message))
  await page.route('**/*', route => new URL(route.request().url()).origin === origin ? route.continue() : route.abort())
  await page.addInitScript(() => {
    // Read the committed run passed to AgentPage in the unmodified desktop
    // bundle. No production test API or dependence on ring/TODO rendering.
    let root
    window.__REACT_DEVTOOLS_GLOBAL_HOOK__ = {
      supportsFiber: true, inject: () => 1, onCommitFiberRoot: (_, next) => { root = next }, onCommitFiberUnmount() {},
    }
    window.runView = () => {
      const pending = [root?.current]
      while (pending.length) {
        const node = pending.pop()
        if (!node) continue
        const props = node.memoizedProps
        if (props?.target?.sessionID && props.run?.messages) return props.run
        pending.push(node.sibling, node.child)
      }
    }
    const interval = window.setInterval
    window.setInterval = function (fn, ms, ...args) {
      if (ms === 30000) { window.reconcile = fn; return -1 }
      return interval(fn, ms, ...args)
    }
  })
  const entry = page.locator('#entry'), send = page.locator('#send'), scroll = page.locator('#scroll')
  const project = n => page.locator(`[data-action=project][data-id=p${n}]`)
  const select = id => page.locator(`#rail [data-action=session][data-id="${id}"]`)
  const text = t => page.locator('#conversation').getByText(t, { exact: true })
  const top = () => scroll.evaluate(el => { el.scrollTop = 0 })
  const response = (name, filter = () => true) => page.waitForResponse(r => {
    if (r.url() !== origin + '/api/workbench') return false
    const q = r.request().postDataJSON()
    return q.op === name && filter(q)
  })
  const olderRequested = () => page.waitForRequest(r => r.url() === origin + '/api/workbench' &&
    r.postDataJSON().op === 'messages' && !!r.postDataJSON().before)
  const settle = () => page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
  async function expandBesideLongSession() {
    await select('dense').click()
    const batches = page.locator('#conversation [data-action=steps]')
    const steps = page.locator('#conversation [data-action=step]')
    await batches.last().waitFor()
    assert.equal(await batches.count(), 600)
    assert.equal(await steps.count(), 0, '未展开的操作组无需挂载工具行')
    await batches.last().click()
    assert.equal(await steps.count(), 3)
    await steps.last().click()
    const detail = text('content-1799')
    await detail.waitFor()
    const reads = count('messages')
    await project(2).click()
    await page.locator('[data-workspace-id=w2][aria-busy=false]:empty').waitFor({ state: 'attached' })
    assert.equal(count('messages'), reads, '展开其他项目不重读当前会话')
    assert.equal(await steps.count(), 3)
    assert.ok(await detail.isVisible())
    await project(2).click()
  }
  async function expandDuringUpdates() {
    const target = { workspaceID: 'w1', sessionID: 'rail' }
    const reads = () => count('workspaceSessions', q => q.workspaceID === 'w1')
    const requested = () => page.waitForRequest(r => r.url() === origin + '/api/workbench' &&
      r.postDataJSON().op === 'workspaceSessions' && r.postDataJSON().workspaceID === 'w1')
    // The Bot response marks the end of a notification batch without a timing assumption.
    async function notify(kind) {
      const flushed = response('botSnapshot')
      emit(kind, target)
      emit('bot.changed')
      await flushed
    }
    const first = railGate = hold()
    await Promise.all([requested(), project(1).click()])
    for (let i = 0; i < 3; i++) await notify('run.changed')
    assert.equal(reads(), 1)
    railRows = [{ ...railRows[0], title: '运行已更新', version: 2 }]
    railGate = hold()
    const refresh = requested()
    first.release()
    assert.equal((await refresh).postDataJSON().sessionID, 'rail', '单会话通知无需重读整页')
    await select('rail').getByText('首批会话').waitFor()
    assert.equal(reads(), 2, '在途通知合并为一次后台刷新')
    railGate.release()
    await select('rail').getByText('运行已更新').waitFor()
    await project(1).click()
    railRows = [{ ...railRows[0], title: '折叠期间更名', sessionVersion: 2 }]
    await notify('session.updated')
    assert.equal(reads(), 2, '折叠时不读取闲置工作区')
    railGate = hold()
    await Promise.all([requested(), project(1).click()])
    await select('rail').getByText('运行已更新').waitFor()
    railGate.release()
    railGate = undefined
    await select('rail').getByText('折叠期间更名').waitFor()
    await project(1).click()
    await project(1).click()
    await select('rail').waitFor()
    assert.equal(reads(), 3, '未发生变化时复用缓存')
    const workspace = page.locator('div[data-workspace-id=w1]')
    railDenied = true
    await notify('run.changed')
    await workspace.getByText('无法访问列表').waitFor()
    assert.equal(count('workspaceSessions', q => q.sessionID === 'rail'), 2, '已加载的会话按 ID 更新')
    assert.equal(await select('rail').count(), 0, '拒绝读取后不能显示缓存行')
    railDenied = false
    railRows.push({ ...row('second'), workspaceID: 'w1' }, { ...row('third'), workspaceID: 'w1' })
    await workspace.getByRole('button', { name: '重试' }).click()
    const more = workspace.locator('[data-action=moreSessions]')
    await more.waitFor()
    // Click during a refresh. Only the new cursor can extend the new head.
    railRows[0] = { ...railRows[0], sessionVersion: 3, title: '新首页' }
    railGate = hold()
    await Promise.all([requested(), notify('session.updated')])
    await more.click()
    railGate.release()
    await select('second').waitFor()
    assert.deepEqual(calls.filter(q => q.workspaceID === 'w1' && q.before).map(q => q.before), ['rail/3/1'])
    // The opposite order must preserve the user's request for the third page.
    railGate = hold()
    await Promise.all([requested(), more.click()])
    railRows[0] = { ...railRows[0], sessionVersion: 4, title: '三页已刷新' }
    await notify('run.changed')
    railGate.release()
    railGate = undefined
    await select('rail').getByText('三页已刷新').waitFor()
    assert.equal(await select('third').count(), 1)
    const loaded = reads()
    await project(1).click()
    railRows = []
    await notify('session.deleted')
    assert.equal(reads(), loaded)
    console.log('首批先显示、三批通知合并刷新、折叠缓存、单行失权、翻页与刷新交错通过')
  }
  async function runEvents() {
    const watch = () => response('watch', q => q.runID === live.runID)
    const view = () => page.evaluate(() => window.runView())
    const check = async (seq, contextUsage, todoPlan) => {
      const run = await view()
      assert.deepEqual([run.runID, run.taskID, run.version, run.cursor, run.contextUsage, run.todoPlan],
        [live.runID, snapshot.taskID, live.version, seq, contextUsage, todoPlan])
    }
    const heads = () => count('messages', q => !q.before && q.sessionID === live.id)
    const [opened] = await Promise.all([watch(), select(live.id).click()])
    await text('记录 同步输入').waitFor()
    await check(40, usage(1), plan(1))
    const start = calls.length
    // Leave the head deliberately behind. A redundant read cannot masquerade
    // as a successful stream update. Include the monitor's run.changed notice.
    const frames = []
    for (let n = 2; n <= 21; n++) {
      frames.push(frame('context.usage', ++live.cursor, usage(n)))
      frames.push(frame('todo.updated', ++live.cursor, plan(n)))
    }
    runStream.write(frames.join(''))
    const listed = response('workspaceSessions', q => q.workspaceID === live.workspaceID)
    emit('run.changed', liveTarget)
    await listed
    await page.waitForTimeout(350)
    const batch = calls.slice(start)
    const extra = { messages: batch.filter(q => q.op === 'messages').length,
      bootstrap: batch.filter(q => q.op === 'bootstrap').length,
      git: batch.filter(q => q.op === 'inspect' || /^git/i.test(q.op)).length,
      model: batch.filter(q => ['send', 'botStream', 'control', 'runControl', 'agentControl', 'compact'].includes(q.op)).length }
    assert.deepEqual(extra, { messages: 0, bootstrap: 0, git: 0, model: 0 }, '仅计量和清单更新的额外请求')
    assert.deepEqual(batch.filter(q => q.op !== 'workspaceSessions'), [])
    assert.deepEqual(opened.request().postDataJSON(), { op: 'watch', ...liveTarget, runID: live.runID, after: 40 })
    await check(80, usage(21), plan(21))
    console.log(`${frames.length} 条增量含 run.changed，额外请求 ${JSON.stringify(extra)}`)
    assert.equal(heads(), 1)
    // Replayed records, another run and children do not replace either
    // revision. The child records still consume this run's durable seq.
    runStream.write(frame('context.usage', 80, usage(123)) + frame('todo.updated', 79, plan(123)) +
      frame('context.usage', 800, usage(999), { runID: 'foreign' }) +
      frame('context.usage', 81, usage(998), { taskID: 'child' }) +
      frame('todo.updated', 82, plan(998), { taskID: 'child' }) +
      frame('todo.updated', 83, plan(2)) + frame('context.usage', 84, usage(20)) +
      frame('todo.updated', 85, null, { taskID: 'child' }) + frame('context.usage', 86, null, { taskID: 'child' }))
    live.cursor = 86
    const next = watch()
    runStream.end()
    assert.equal((await next).request().postDataJSON().after, live.cursor)
    assert.equal(heads(), 1, '断线应先用最后的持久游标续订')
    runStream.write(frame('todo.updated', 86, plan(99)) + frame('context.usage', 87, usage(22)) +
      frame('model.preview', 87, { text: '子任务预览' }, { persistent: false, taskID: 'child' }) +
      frame('model.preview', 87, { text: '主任务' }, { persistent: false }) +
      frame('model.preview', 87, { text: '主任务预览' }, { persistent: false }))
    await text('主任务预览').waitFor()
    assert.equal(await text('主任务').count() + await text('子任务预览').count(), 0)
    await check(87, usage(22), plan(21))
    await page.locator('[data-action=earlierMessages]').click()
    await text('记录 更早').waitFor()
    await check(87, usage(22), plan(21))
    // Reopening must read the verified head, never restore a cached cursor or preview.
    const closed = runStream
    await select('other').click()
    await text('记录 其他').waitFor()
    assert.equal((await view()).contextUsage ?? null, null)
    assert.equal((await view()).todoPlan ?? null, null)
    assert.ok(closed.destroyed)
    Object.assign(snapshot, { contextUsage: usage(22), todoPlan: plan(21) })
    live.cursor = 87
    const [reopened] = await Promise.all([watch(), select(live.id).click()])
    assert.equal(reopened.request().postDataJSON().after, 87)
    await text('记录 同步输入').waitFor()
    await check(87, usage(22), plan(21))
    assert.equal(await text('主任务预览').count(), 0)
    const [reloaded, state] = await Promise.all([watch(), response('watchState'), page.reload()])
    assert.equal(state.request().postDataJSON().after, revision)
    assert.equal(reloaded.request().postDataJSON().after, 87)
    await text('记录 同步输入').waitFor()
    await check(87, usage(22), plan(21))
    // The list can win the race too. A cursor alone never needs a new head.
    const beforeNotice = heads()
    const listing = response('workspaceSessions', q => q.workspaceID === live.workspaceID)
    live.cursor++
    emit('run.changed', liveTarget)
    await listing
    await page.waitForTimeout(160)
    runStream.write(frame('todo.updated', live.cursor, plan(22)))
    await page.waitForFunction(() => window.runView()?.todoPlan?.version === 22)
    await check(88, usage(22), plan(22))
    assert.equal(heads(), beforeNotice)
    outsideList = true
    live.cursor++
    runStream.write(frame('context.usage', live.cursor, usage(23)))
    await page.waitForFunction(() => window.runView()?.contextUsage?.version === 23)
    const outside = response('workspaceSessions', q => q.workspaceID === live.workspaceID && !q.sessionID)
    emit('run.changed', liveTarget)
    await outside
    await page.waitForTimeout(200)
    outsideList = false
    assert.equal(heads(), beforeNotice, '已选会话不在列表首页，纯游标变化也不应重读正文')
    await check(89, usage(23), plan(22))
    // A cursor rejected on reconnect forces a single fresh, potentially
    // lower head. Do not compare independent run seq and watchState revision.
    const prior = heads()
    watchError = 409
    live.cursor = 7
    Object.assign(snapshot, { contextUsage: null, todoPlan: plan(2) })
    const recovered = response('watch', q => q.runID === live.runID && q.after === 7)
    runStream.end()
    await recovered
    await settle()
    assert.equal(heads(), prior + 1)
    await check(7, null, plan(2))
    runStream.write(frame('model.preview', 7, { text: '终态前的预览' }, { persistent: false }))
    await text('终态前的预览').waitFor()
    const beforeDone = count('watch')
    Object.assign(live, { state: 'Succeeded', version: 4, cursor: 8 })
    const terminal = response('messages', q => q.sessionID === live.id)
    emit('run.changed', liveTarget)
    await terminal
    await page.waitForFunction(() => window.runView()?.settling)
    assert.equal(await text('终态前的预览').count(), 1)
    body = [...body, line('final', { role: 'assistant', runID: live.runID, turnID: 'turn', text: '完整终答' })]
    await text('完整终答').waitFor()
    assert.equal(await text('终态前的预览').count(), 0)
    assert.equal(count('watch'), beforeDone)
    assert.ok(runStream.destroyed)
    await check(8, null, plan(2))
    console.log('同号预览替换、子任务与重放过滤、断线续读、翻页、切回、409 重取和终态先于正文通过')

    // A send already owns a new stream but the root ID must come from the
    // verified head. Neither first event nor largest revision implies root.
    headGate = hold()
    await entry.fill('第二次运行')
    const [early] = await Promise.all([response('watch', q => q.runID === 'live-2'), send.click()])
    assert.equal(early.request().postDataJSON().after, 0)
    // Previous-run frames claim the new root ID. They must not advance the
    // stream or occupy a slot while its verified head is still outstanding.
    runStream.write(frame('todo.updated', 700, plan(980), { runID: 'live-1' }) +
      frame('context.usage', 701, usage(981), { runID: 'live-1' }))
    runStream.write(frame('context.usage', 1, usage(900), { taskID: 'child' }) +
      frame('model.preview', 1, { text: '早到的子任务' }, { persistent: false, taskID: 'child' }) +
      frame('context.usage', 2, usage(4)) + frame('todo.updated', 3, plan(3)) +
      frame('todo.updated', 4, plan(901), { taskID: 'child' }) +
      frame('model.preview', 4, { text: '早到的主任务' }, { persistent: false }))
    await page.waitForTimeout(150)
    assert.equal(await text('早到的子任务').count(), 0)
    assert.equal(await send.getAttribute('aria-label'), '发送', '运行头未核验时不能操作新运行')
    assert.ok(await send.isDisabled())
    assert.equal((await view()).contextUsage ?? null, null)
    assert.equal((await view()).todoPlan ?? null, null)
    headGate.release()
    headGate = undefined
    await text('早到的主任务').waitFor()
    await check(4, usage(4), plan(3))
    live.cursor = 4
    Object.assign(snapshot, { contextUsage: usage(4), todoPlan: plan(3) })
    // A concurrent head can already cover the retry. Its empty activity
    // cannot tell which preview to retire, so the active stream still must.
    const refresh = response('messages', q => q.sessionID === live.id)
    live.cursor++
    emit('session.updated', liveTarget)
    await refresh
    await page.waitForFunction(() => window.runView()?.cursor === 5)
    runStream.write(frame('model.retrying', live.cursor, { attempt: 1, limit: 3 }) +
      frame('model.preview', live.cursor, { text: '废弃的预览' }, { persistent: false }) +
      frame('model.preview', live.cursor, { text: '重试的预览' }, { turnID: 'retry', persistent: false }))
    await text('重试的预览').waitFor()
    assert.equal(await text('早到的主任务').count() + await text('废弃的预览').count(), 0, '快照先行也必须处理重试撤回')
    const lost = heads()
    watchError = 403
    runStream.end()
    await page.getByText('此会话加载失败').waitFor()
    await page.waitForTimeout(400)
    assert.equal(heads(), lost)
    assert.equal(await view(), undefined)
    assert.equal(await text('重试的预览').count(), 0)
    const retry = () => page.getByRole('button', { name: '重试', exact: true }).click()
    await Promise.all([watch(), retry()])
    await text('第二次运行').waitFor()
    // Reuse a seq across runs and let TODO jump ahead of usage. Neither
    // its revision nor a child's later seq is the next root usage version.
    const mixed = calls.length
    const previous = { runID: 'live-1' }, child = { taskID: 'child' }
    runStream.write(frame('todo.updated', live.cursor + 1, plan(991), previous) +
      frame('todo.updated', ++live.cursor, plan(12)) + frame('context.usage', ++live.cursor, usage(992), child) +
      frame('context.usage', live.cursor + 1, usage(993), previous) + frame('context.usage', ++live.cursor, usage(5)) +
      frame('todo.updated', ++live.cursor, plan(11)) + frame('todo.updated', ++live.cursor, null, child))
    await page.waitForFunction(seq => window.runView()?.cursor === seq, live.cursor)
    await check(live.cursor, usage(5), plan(12))
    Object.assign(snapshot, { contextUsage: usage(5), todoPlan: plan(12) })
    const reconnected = watch()
    runStream.end()
    assert.deepEqual((await reconnected).request().postDataJSON(), { op: 'watch', ...liveTarget, runID: 'live-2', after: live.cursor })
    await settle()
    await check(live.cursor, usage(5), plan(12))
    assert.deepEqual(calls.slice(mixed).map(q => q.op), ['watch'], '交错事件仅允许断流后的原游标续订')
    console.log(`跨运行同序号、子任务尾帧与独立版本通过，清单 v12、计量 v5，续订 after=${live.cursor}`)
    live.verified = false
    live.cursor++
    emit('run.changed', liveTarget)
    await page.getByText('会话尚未核实', { exact: false }).waitFor()
    const revoked = await view()
    assert.deepEqual([revoked.runID, revoked.cursor, revoked.taskID, revoked.contextUsage, revoked.todoPlan], ['', 0, undefined, null, null])
    assert.ok(runStream.destroyed)
    live.verified = true
    await Promise.all([watch(), retry()])
    await text('第二次运行').waitFor()
    snapshot.loadFailed = true
    emit('session.updated', liveTarget)
    await page.getByText('此会话加载失败').waitFor()
    assert.ok(runStream.destroyed)
    assert.equal(await view(), undefined)
    delete snapshot.loadFailed
    await Promise.all([watch(), retry()])
    await text('第二次运行').waitFor()
    sessions = sessions.filter(row => row !== live)
    emit('session.deleted', liveTarget)
    await page.locator('#titlebar [data-action=bot][aria-current=page]').waitFor()
    await settle()
    assert.ok(runStream.destroyed)
    assert.equal(await view(), undefined)
    assert.equal(count('watchState'), 3, '仅页面重载增加一条工作台订阅')
    assert.deepEqual(errors, [])
    console.log('先订阅后确认根任务、迟到快照、重载、重试、403、失权、载入失败和删除时清空通过')
  }
  try {
    await Promise.all([response('watchState'), page.goto(origin + '/#workbench/offline')])
    await entry.fill('首屏能输入')
    assert.equal(count('watchState', q => q.after === 20), 1)
    assert.equal(count('workspaceSessions'), 0)
    await expandDuringUpdates()
    await project(0).click()
    await expandBesideLongSession()
    await select('summary').click()
    await text('记录 摘要').waitFor()
    await entry.fill('无权限只可输入')
    await entry.press('Enter')
    assert.ok(await send.isDisabled())
    assert.equal(count('send'), 0)
    assert.equal(count('workspaceSessions', q => q.sessionID === 'summary'), 0)
    await select('large').click()
    await text('记录 9902').waitFor()
    await settle()
    assert.equal(await page.locator('#conversation [data-role=user]').count(), 99)
    assert.equal(count('messages', q => q.sessionID === 'large'), 1)
    assert.equal(await text('相同输入').count(), 2)
    const first = text('相同输入').first()
    earlierGate = hold()
    await Promise.all([olderRequested(), top()])
    const y = await first.evaluate(node => node.getBoundingClientRect().top)
    earlierGate.release()
    earlierGate = undefined
    await text('记录 9800').waitFor()
    await settle()
    const delta = Math.abs(await first.evaluate(node => node.getBoundingClientRect().top) - y)
    assert.ok(delta <= 1, '上翻偏移 ' + delta)
    assert.equal(await text('相同输入').count(), 2)
    for (const label of ['分页间的活动', '无序号活动']) assert.equal(await text(label).count(), 1)
    assert.equal(await page.locator('#conversation [role=alert]').count(), 1)
    assert.equal(await page.locator('#title').innerText(), big.title)
    assert.equal(count('watch'), 0)
    assert.equal(count('approvalInfo'), 0)
    assert.equal(await page.locator('#detail').getByText('后台命令').count(), 0, '旧页后台任务不可接管右栏')
    earlierGate = hold()
    await Promise.all([olderRequested(), top()])
    const oldHeads = count('messages', q => !q.before)
    lines.pop()
    lines.push(line('again', { runID: 'new', seq: 0 }), line('reply', { runID: 'new', role: 'assistant', text: '成功回复' }))
    Object.assign(big, { runID: 'new', state: 'Succeeded', cursor: 9 })
    for (let i = 0; i < 12; i++) emit(i % 2 ? 'run.changed' : 'approval.changed', target)
    await text('成功回复').waitFor()
    earlierGate.release()
    earlierGate = undefined
    await text('记录 9700').waitFor()
    assert.equal(count('messages', q => !q.before), oldHeads + 1)
    assert.equal(await text('记录 9800').count(), 1)
    assert.equal(await text('成功回复').count(), 1)
    assert.equal(await text('失败输入').count(), 1)
    assert.equal(await page.locator('#conversation [role=alert]').count(), 0)
    assert.equal(await text('分页间的活动').count(), 1)
    assert.equal(count('bootstrap'), 1)
    console.log(`10000 条消息首屏 100，锚点偏移 ${delta}px，同文输入、跨页活动与失败覆盖通过`)
    // EOF, replay and a duplicate ready high-water mark must not fan out.
    const last = revision
    small.title = '回放已到达'
    replay = [{ kind: 'session.updated', revision: ++revision, workspaceID: 'w0', sessionID: small.id }]
    const since = Date.now()
    stateStream.end()
    await select(small.id).getByText(small.title).waitFor()
    assert.ok(Date.now() - since >= 400)
    assert.equal(count('watchState', q => q.after === last), 1)
    assert.equal(count('watchState'), 2)
    assert.equal(count('bootstrap'), 1)
    assert.equal(count('messages', q => !q.before), oldHeads + 1)
    await project(1).click()
    await page.locator('[data-workspace-id=w1][aria-busy=false]:empty').waitFor({ state: 'attached' })
    for (const action of ['gap', 'reset', 'focus', 'interval']) {
      const before = calls.length
      const reads = [response('bootstrap'), response('messages'), response('botSnapshot'),
        ...['w0', 'w1', 'w2'].map(id => response('workspaceSessions', q => !q.sessionID && q.workspaceID === id))]
      if (action === 'gap') { revision++; emit('workspace.updated', { workspaceID: 'w1' }) }
      if (action === 'reset') { revision = 2; stateStream.write(JSON.stringify({ kind: 'reset', revision }) + '\n') }
      if (action === 'focus') await page.evaluate(() => { for (let i = 0; i < 6; i++) window.dispatchEvent(new Event('focus')) })
      if (action === 'interval') await page.evaluate(() => window.reconcile())
      await Promise.all(reads)
      await settle()
      const batch = calls.slice(before)
      for (const name of ['bootstrap', 'botSnapshot', 'messages']) assert.equal(batch.filter(q => q.op === name).length, 1, action + ' ' + name)
      assert.equal(batch.filter(q => q.op === 'workspaceSessions' && !q.sessionID).length, 3)
      assert.equal(count('watchState'), 2)
      await text('记录 9700').waitFor()
    }
    await project(1).click()
    const idle = count('workspaceSessions', q => q.workspaceID === 'w1')
    emit('session.updated', { workspaceID: 'w1', sessionID: 'closed' })
    const botRefresh = response('botSnapshot')
    emit('bot.changed')
    await botRefresh
    assert.equal(count('workspaceSessions', q => q.workspaceID === 'w1'), idle)
    assert.equal(count('workspaceSessions', q => !['w0', 'w1', 'w2'].includes(q.workspaceID)), 0)
    const heads = count('messages', q => !q.before)
    await page.waitForTimeout(2700)
    assert.equal(count('messages', q => !q.before), heads, '旧页任务不应触发 2500ms 轮询')
    assert.equal(maxStreams, 1)
    assert.deepEqual(errors, [])
    console.log('watchState 单连接、断线回放、同号握手、断档、重置、焦点和 30 秒定向校准通过')
    // Aborting an older request must not inject a page into a different target.
    earlierGate = hold()
    await Promise.all([olderRequested(), top()])
    await select('other').click()
    await text('记录 其他').waitFor()
    await entry.fill('保留草稿')
    earlierGate.release()
    earlierGate = undefined
    await settle()
    assert.equal(await text('记录 9600').count(), 0)
    assert.equal(await entry.inputValue(), '保留草稿')
    // Both pages cover the same live run. Old tools still belong in the
    // transcript, while only the head can populate the panel and controls.
    await select('split').click()
    const detail = page.locator('#detail')
    await detail.getByText('活跃检查任务', { exact: true }).waitFor()
    await page.locator('[data-action=earlierMessages]').click()
    await text('仅出现在旧页的活动').waitFor()
    assert.equal(await page.locator('#conversation [data-tool=exec_command]').count(), 2)
    const refreshed = response('messages', q => q.sessionID === 'split' && !q.before)
    emit('run.changed', { workspaceID: 'w0', sessionID: 'split' })
    await refreshed
    await settle()
    assert.equal(await text('仅出现在旧页的活动').count(), 1)
    const commands = page.locator('#conversation [data-tool=exec_command]')
    assert.equal(await commands.count(), 2)
    for (const name of ['current', 'historic']) {
      const command = commands.filter({ hasText: 'npm run ' + name })
      assert.equal(await command.count(), 1)
      assert.ok(await command.isVisible())
    }
    assert.equal(await detail.getByText(/npm run current|后台命令/).count(), 0)
    assert.equal(await detail.locator('[data-tool=exec_command]').count(), 0)
    assert.equal(await detail.getByText('活跃检查任务', { exact: true }).count(), 1)
    assert.equal(await detail.getByText(/过期副本|过期控制|npm run historic/).count(), 0)
    await page.getByRole('button', { name: '查看全部子 Agent', exact: true }).click()
    const currentAgent = page.locator('[data-agent=kept]')
    await currentAgent.getByRole('button', { name: '停止', exact: true }).waitFor()
    assert.ok(await currentAgent.getByRole('button', { name: '停止', exact: true }).isEnabled())
    assert.equal(await page.locator('[data-agent=stale]').count(), 0)
    assert.equal(count('approvalInfo'), 0)
    assert.equal(count('watch', q => q.runID === split.runID), 1)
    console.log('旧页后台任务投影 0，同运行最新任务和可控子 Agent 各 1，历史活动保留且未启动轮询')
    // A second window stops the run before the child's own snapshot changes.
    // Neither view may retain an actionable stop button during this interval.
    const beforeStop = calls.length
    const changeSplit = state => {
      split.state = state
      split.cursor++
      split.version++
      emit('run.changed', { workspaceID: split.workspaceID, sessionID: split.id })
    }
    changeSplit('CancelRequested')
    await currentAgent.getByRole('button', { name: '停止', exact: true }).waitFor({ state: 'detached' })
    await page.getByRole('button', { name: '返回主对话' }).click()
    await page.locator('#send[aria-label="正在停止"]:disabled').waitFor()
    await entry.fill('保留到停止后')
    await entry.press('Control+Enter')
    assert.ok(await send.isDisabled())
    agent.state = 'Cancelled'
    job.state = 'Stopped'
    changeSplit('Cancelled')
    await page.locator('#send[aria-label="发送"]:enabled').waitFor()
    assert.equal(await entry.inputValue(), '保留到停止后')
    await entry.fill('')
    await entry.press('Control+Enter')
    assert.ok(await send.isDisabled())
    assert.ok(!calls.slice(beforeStop).some(q => ['send', 'agentControl', 'runControl'].includes(q.op)))
    console.log('另一窗口请求停止时主任务与子任务均不可操作，确认停止后保留草稿且空白快捷键不发送')
    await select('large').click()
    await text('成功回复').waitFor()
    // No retry loop even if the replacement head is rejected too.
    earlierError = headError = 409
    const prior = count('messages')
    await page.locator('[data-action=earlierMessages]').click()
    await page.getByText('此会话加载失败').waitFor()
    await page.waitForTimeout(850)
    assert.equal(count('messages'), prior + 2)
    earlierError = headError = undefined
    await page.getByRole('button', { name: '重试', exact: true }).click()
    await text('成功回复').waitFor()
    earlierError = 403
    await page.locator('[data-action=earlierMessages]').click()
    await page.getByText('此会话加载失败').waitFor()
    assert.equal(await text('成功回复').count(), 0)
    assert.equal(await entry.count(), 0)
    earlierError = undefined
    await page.getByRole('button', { name: '重试', exact: true }).click()
    await text('成功回复').waitFor()
    await entry.fill('已记录在更早一页')
    await Promise.all([response('messages', q => !q.before), send.click()])
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    await text('记录 append99').waitFor()
    assert.ok(receipt)
    assert.equal(await entry.inputValue(), '')
    // Both delayed list and selected transcript predate the delete.
    await select('delayed').click()
    await text('记录 待删除').waitFor()
    earlierGate = hold()
    await Promise.all([olderRequested(), page.locator('[data-action=earlierMessages]').click()])
    await select('delayed').click({ button: 'right' })
    await page.getByRole('menuitem', { name: '选择模式' }).click()
    await page.locator('[data-action=selectSession][data-id=secondary]').click()
    await page.locator('[data-action=deleteSelected]').getByText('删除所选 (2)').waitFor()
    listGate = hold()
    await Promise.all([page.waitForRequest(r => r.url().endsWith('/api/workbench') && r.postDataJSON().before === 'list +/='),
      page.locator('[data-action=moreSessions]').click()])
    sessions = sessions.filter(s => s !== delayed && s.id !== 'secondary')
    for (const sessionID of ['delayed', 'secondary']) emit('session.deleted', { workspaceID: 'w0', sessionID })
    await page.locator('#titlebar [data-action=bot][aria-current=page]').waitFor()
    await page.locator('[data-action=deleteSelected]').getByText('删除所选 (0)').waitFor()
    earlierGate.release()
    listGate.release()
    await page.waitForTimeout(250)
    assert.ok(await page.locator('[data-action=deleteSelected]').isDisabled())
    await page.locator('[data-action=cancelSelection]').click()
    for (const id of ['delayed', 'secondary']) assert.equal(await select(id).count(), 0)
    assert.equal(await text('记录 延迟旧页').count(), 0)
    assert.equal(await entry.inputValue(), '首屏能输入')
    assert.equal(count('deleteConfirm'), 0)
    assert.equal(count('watchState'), 2)
    assert.deepEqual(errors, [])
    await runEvents()
    await page.close()
    await new Promise(resolve => setTimeout(resolve, 100))
    assert.equal(streams.size, 0)
    console.log('摘要授权、切换、409 有界重置、403 清空、分页外回执、删除批选和订阅释放通过')
  } finally {
    for (const release of holds) release()
    await page.close()
    server.closeAllConnections()
    await new Promise(resolve => server.close(resolve))
    if (errors.length) console.error(errors)
  }
}
module.exports = incremental
if (require.main === module) {
  chromium.launch({ channel: 'chrome', args: ['--disable-background-networking', '--no-proxy-server',
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'] })
    .then(async browser => { try { await incremental(browser) } finally { await browser.close() } })
    .catch(error => { console.error(error); process.exitCode = 1 })
}
