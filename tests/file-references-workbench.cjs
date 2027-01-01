// Offline Playwright regression for workbench @ file references. Serves the built
// desktop bundle on an intercepted loopback origin with an isolated mock host.
const assert = require('node:assert/strict')
const { chromium } = require('playwright-core')

const origin = 'http://127.0.0.1:19463'

async function poll(page, check, label, timeout = 5000) {
  const start = Date.now()
  let lastError
  while (Date.now() - start < timeout) {
    try {
      const value = await check()
      if (value) return value
    } catch (error) {
      lastError = error
    }
    await page.waitForTimeout(40)
  }
  throw Error(`等待超时：${label}${lastError ? `（${lastError.message}）` : ''}`)
}

// Mounts an isolated host double before page.goto. Returns state handles for assertions.
async function createMockHost(page, target = { workspaceID: 'w', sessionID: 's1' }) {
  const catalogFiles = ['src/widgets/alpha.ts', 'src/widgets/beta.ts', 'src/my file.ts', 'docs/guide.md']
  const sessions = [
    { id: 's1', workspaceID: 'w', title: '文件引用甲', modelID: 'm', model: '离线', verified: true,
      runID: 'run-s1', sessionVersion: 2, version: 2, cursor: 4, state: 'Succeeded' },
    { id: 's2', workspaceID: 'w', title: '文件引用乙', modelID: 'm', model: '离线', verified: true,
      runID: 'run-s2', sessionVersion: 3, version: 5, cursor: 7, state: 'Running' },
    { id: 's3', workspaceID: 'w', title: '独立输入', modelID: 'm', model: '离线', verified: true,
      runID: 'run-s3', sessionVersion: 1, version: 1, cursor: 1, state: 'Succeeded', mode: '从零会话' },
  ]
  const history = {
    s1: [{ lineID: 's1-init', role: 'assistant', runID: 'run-s1', text: '甲会话正文' }],
    s2: [{ lineID: 's2-init', role: 'assistant', runID: 'run-s2', text: '乙会话正文' }],
    s3: [{ lineID: 's3-init', role: 'assistant', runID: 'run-s3', text: '从零会话正文' }],
  }
  const settings = { version: 1, model: '离线', configured: [], maxPermission: '工作区读写',
    document: { preferences: { sendKey: 'Enter' }, catalog: { defaultModel: 'm', providers: [{ id: 'local', enabled: true,
      protocol: 'compatible', name: '本地', models: [{ id: 'm', name: '离线', request: 'offline', kind: 'chat', enabled: true, tools: true, context: 32000 }] }] } } }
  const errors = []
  const searches = []
  const writes = []
  let lineSeq = 0
  let sendSeq = 0
  let releaseOld, oldDoneResolve, releaseHistory
  const oldDone = new Promise(resolve => { oldDoneResolve = resolve })
  const pendingHistory = new Promise(resolve => { releaseHistory = resolve })
  const mock = { errors, searches, writes, failedSends: 0, failNextSend: false, oldDone, oldStarted: false,
    holdHistory: false, historyWaiting: false, releaseHistory() { mock.holdHistory = false; releaseHistory() },
    releaseOldSearch() { releaseOld?.() } }

  await page.addInitScript(value => {
    sessionStorage.setItem('quail.workspace.target.v1', JSON.stringify(value))
    // Keep NDJSON subscriptions open without a real server or reconnect loops.
    const nativeFetch = window.fetch.bind(window)
    window.fetch = (url, init) => {
      let body
      try { body = init?.body ? JSON.parse(init.body) : undefined } catch { body = undefined }
      if (body?.op !== 'watch' && body?.op !== 'watchState') return nativeFetch(url, init)
      return new Response(new ReadableStream({ start(controller) {
        const close = () => { try { controller.close() } catch {} }
        if (init?.signal?.aborted) return close()
        init?.signal?.addEventListener('abort', close, { once: true })
        if (body.op === 'watchState') {
          controller.enqueue(new TextEncoder().encode(JSON.stringify({ kind: 'ready', revision: body.after ?? 0 }) + '\n'))
        }
      } }), { status: 200, headers: { 'Content-Type': 'application/x-ndjson' } })
    }
  }, target)

  page.on('pageerror', error => errors.push('pageerror: ' + error.message))
  await page.route('**/*', async route => {
    const req = route.request()
    const url = new URL(req.url())
    if (url.origin !== origin) return route.abort()
    if (url.pathname === '/') return route.fulfill({ path: 'dist/index.html' })
    if (url.pathname === '/app.js' || url.pathname === '/app.css') return route.fulfill({ path: 'dist' + url.pathname })
    if (url.pathname !== '/api/workbench') return route.fulfill({ status: 204 })

    const reply = json => route.fulfill({ json }).catch(() => {})
    let q
    try {
      q = req.postDataJSON()
      switch (q.op) {
        case 'settingsGet': return reply(settings)
        case 'bootstrap': return reply({ model: '离线', revision: 9,
          projects: [{ id: 'p', name: '离线项目', defaultWorkspaceID: 'w', version: 1 }],
          workspaces: [{ id: 'w', projectID: 'p', root: '/offline', name: '离线项目', repositoryID: 'repo', version: 1 }] })
        case 'botSnapshot': return reply({ botMessages: [], items: [] })
        case 'startupMark': return reply({})
        case 'workspaceSessions': {
          const rows = sessions.filter(s => s.workspaceID === q.workspaceID && (!q.sessionID || s.id === q.sessionID))
          return reply({ sessions: rows.map(s => ({ ...s })), total: rows.length })
        }
        case 'messages': {
          const session = sessions.find(s => s.id === q.sessionID && s.workspaceID === q.workspaceID)
          if (!session) throw Error('未知会话 ' + q.sessionID)
          if (q.before) return reply({ latest: false, messages: [], activity: [] })
          if (mock.holdHistory && session.runID === 'run-sent-2') {
            mock.historyWaiting = true
            await pendingHistory
          }
          return reply({ ...session, session: { ...session }, latest: true, taskID: 'main',
            activity: [], messages: history[session.id].map(line => ({ ...line })) })
        }
        case 'watchState': return route.fulfill({ contentType: 'application/x-ndjson', body: JSON.stringify({ kind: 'ready', revision: q.after || 0 }) + '\n' })
        case 'watch': return route.fulfill({ contentType: 'application/x-ndjson', body: '' })
        case 'inspect': {
          if (q.action !== 'fileSearch') return reply({ text: '' })
          searches.push({ workspaceID: q.workspaceID, text: q.text })
          if (q.workspaceID !== 'w' || typeof q.text !== 'string') throw Error('fileSearch 参数错误')
          if (q.text === 'oldq') {
            mock.oldStarted = true
            await new Promise(resolve => {
              releaseOld = resolve
              setTimeout(resolve, 5000)
            })
            await route.fulfill({ json: { items: ['src/stale-only.ts'], truncated: false } }).catch(() => {})
            oldDoneResolve()
            return
          }
          if (q.text === 'newq') return reply({ items: ['src/fresh-only.ts'], truncated: false })
          if (q.text === 'nomatchxyz') return reply({ items: [], truncated: false })
          return reply({ items: catalogFiles.filter(path => path.includes(q.text)), truncated: q.text === '' })
        }
        case 'send': {
          writes.push(q)
          if (mock.failNextSend) {
            mock.failNextSend = false
            mock.failedSends++
            return route.fulfill({ status: 500, json: { error: '模拟发送失败' } }).catch(() => {})
          }
          const session = sessions.find(s => s.id === q.sessionID && s.workspaceID === q.workspaceID)
          if (!session) throw Error('send 目标错误')
          const runID = 'run-sent-' + (++sendSeq)
          session.runID = runID
          history[session.id].push({ lineID: 'sent-' + (++lineSeq), role: 'user', runID, text: q.text,
            requestKey: q.key, fileReferences: q.fileReferences })
          return reply({ runID, session: { ...session } })
        }
        case 'runControl': {
          writes.push(q)
          const session = sessions.find(s => s.workspaceID === q.workspaceID && s.runID === q.runID)
          if (!session || q.action !== 'append') throw Error('意外 runControl ' + q.action)
          history[session.id].push({ lineID: 'appended-' + (++lineSeq), role: 'user', runID: session.runID,
            text: q.text, requestKey: q.key, fileReferences: q.fileReferences })
          return reply({ ok: true, runID: session.runID })
        }
        case 'botControl': case 'botStream': case 'control': case 'create': {
          throw Error('隔离会话外请求：' + q.op)
        }
        default:
          errors.push('unexpected op: ' + q.op)
          return route.fulfill({ status: 400, json: { error: '意外请求 ' + q.op } })
      }
    } catch (error) {
      if (!req.failure()) errors.push(error.message)
      return route.fulfill({ status: 400, json: { error: error.message } }).catch(() => {})
    }
  })
  return mock
}

async function fileReferencesWorkbench(browser) {
  const page = await browser.newPage({ viewport: { width: 1380, height: 780 }, locale: 'zh-CN',
    serviceWorkers: 'block', reducedMotion: 'reduce' })
  page.setDefaultTimeout(5000)
  const mock = await createMockHost(page)
  const entry = page.locator('#entry')
  const listbox = page.locator('#composer [role=listbox][aria-label="引用工作区文件"]')
  const options = page.locator('#composer [role=listbox][aria-label="引用工作区文件"] [role=option]')
  const listOpen = async () => (await listbox.count()) > 0 && await listbox.isVisible()
  const listClosed = async () => !(await listOpen())
  const composerChips = () => page.locator('#composer [data-file-reference]').evaluateAll(els => els.map(el => el.getAttribute('data-file-reference')))
  const conversationChips = () => page.locator('#conversation [data-file-reference]').evaluateAll(els => els.map(el => el.getAttribute('data-file-reference')))

  const waitList = async () => {
    await listbox.waitFor({ state: 'visible' })
    await poll(page, () => options.count(), '列表出现候选')
  }
  const clearDraft = async () => {
    await entry.focus()
    await page.keyboard.press('Control+A')
    await page.keyboard.press('Backspace')
    await poll(page, async () => (await entry.inputValue()) === '', '清空草稿')
    await poll(page, async () => (await composerChips()).length === 0, '清空已选标签')
    await poll(page, listClosed, '清空后关闭列表')
  }
  const clickOption = async name => {
    const option = options.filter({ hasText: name }).first()
    await option.waitFor({ state: 'visible' })
    await option.click()
    await poll(page, listClosed, '点击选择后关闭列表')
  }
  const chooseRailSession = async id => {
    const row = page.locator(`#rail [data-action=session][data-id="${id}"]`)
    await row.waitFor({ state: 'visible' })
    await row.click()
  }

  try {
    await page.goto(origin + '/#workbench/mock/native')
    await entry.waitFor({ state: 'visible' })
    assert.equal(await entry.evaluate(el => el instanceof HTMLTextAreaElement), true, '#entry 必须是原生 textarea')
    await page.locator('#conversation').getByText('甲会话正文', { exact: true }).waitFor()
    const project = page.locator('[data-action=project][data-id=p]')
    if (await project.getAttribute('aria-expanded') === 'false') await project.click()
    await page.locator('#rail [data-action=session][data-id=s2]').waitFor({ state: 'visible' })

    // 1. Email-like text is not a standalone @ trigger.
    const searchBase = mock.searches.length
    await entry.click()
    await page.keyboard.type('name@example.com')
    await page.waitForTimeout(180)
    assert.deepEqual(mock.searches.slice(searchBase), [], '邮箱地址不应触发文件搜索')
    assert.equal(await listOpen(), false, '邮箱地址不应打开引用列表')
    await clearDraft()

    // 2. IME composition: @ typed inside composition and Enter confirming IME neither search nor select/send.
    await entry.focus()
    const imeSearches = mock.searches.length
    await entry.evaluate(el => {
      el.dispatchEvent(new CompositionEvent('compositionstart', { data: '', bubbles: true }))
      el.dispatchEvent(new KeyboardEvent('keydown', { key: '@', keyCode: 229, isComposing: true, bubbles: true, cancelable: true }))
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(el, '@')
      el.dispatchEvent(new InputEvent('input', { data: '@', inputType: 'insertCompositionText', isComposing: true, bubbles: true }))
    })
    await page.waitForTimeout(180)
    assert.equal(mock.searches.length, imeSearches, '输入法合成中的 @ 不应触发搜索')
    assert.equal(await listOpen(), false, '输入法合成中不应打开列表')
    await entry.evaluate(el => el.dispatchEvent(new CompositionEvent('compositionend', { data: '@', bubbles: true })))
    await clearDraft()

    await page.keyboard.type('@')
    await waitList()
    await entry.evaluate(el => {
      el.dispatchEvent(new CompositionEvent('compositionstart', { data: '', bubbles: true }))
      el.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', code: 'Enter', keyCode: 229, isComposing: true, bubbles: true, cancelable: true }))
      el.dispatchEvent(new CompositionEvent('compositionend', { data: '', bubbles: true }))
    })
    assert.equal(mock.writes.length, 0, '合成中 Enter 不应发送')
    assert.deepEqual(await composerChips(), [], '合成中 Enter 不应选中引用')
    assert.equal(await entry.inputValue(), '@', '合成中 Enter 不应改写草稿')
    await page.keyboard.press('Escape')
    await poll(page, listClosed, 'Esc 关闭列表')
    assert.equal(await entry.inputValue(), '@', 'Esc 保留草稿原文')
    await clearDraft()

    // 3. Keyboard selection (arrows + Tab / Enter) inserts @path with trailing space and never sends.
    for (const keys of [['ArrowDown', 'Tab'], ['ArrowDown', 'ArrowDown', 'ArrowUp', 'Enter']]) {
      await entry.focus()
      await page.keyboard.type('@')
      await waitList()
      assert.ok(mock.searches.some(s => s.text === '' && s.workspaceID === 'w'), '独立 @ 应以空 query 搜索')
      const bareTexts = await options.allTextContents()
      assert.ok(bareTexts.some(t => t.includes('alpha.ts') && t.includes('src')), '选项应包含文件名和目录：' + JSON.stringify(bareTexts))
      for (const key of keys) await page.keyboard.press(key)
      await poll(page, listClosed, keys.at(-1) + ' 选择后关闭列表')
      const draft = await entry.inputValue()
      assert.equal(draft, '@src/widgets/beta.ts ', '方向键应定位到第二个文件')
      assert.deepEqual(await composerChips(), ['src/widgets/beta.ts'])
      assert.equal(mock.writes.length, 0, '键盘选择不发送')
      await entry.press('Backspace')
      assert.equal(await entry.inputValue(), '')
      assert.deepEqual(await composerChips(), [])
    }

    // 4. No-match results render no options and keep draft text.
    await entry.focus()
    await page.keyboard.type('@nomatchxyz')
    await poll(page, async () => (await listbox.getAttribute('aria-busy')) === 'false', '无匹配结果返回')
    assert.equal(await options.count(), 0, '无匹配时不应有 option')
    assert.equal(await entry.inputValue(), '@nomatchxyz')
    assert.equal(mock.writes.length, 0, '无匹配时不发送')
    await page.keyboard.press('Escape')
    await poll(page, listClosed, '无匹配 Esc 关闭')
    await clearDraft()

    // 5. Late stale search response must not overwrite newer query options.
    await entry.focus()
    await page.keyboard.type('@oldq')
    await poll(page, () => mock.oldStarted, '旧查询请求已发出')
    for (let i = 0; i < 4; i++) await page.keyboard.press('Backspace')
    await page.keyboard.type('newq')
    await poll(page, async () => (await options.allTextContents()).some(t => t.includes('fresh-only.ts')), '新查询结果展示')
    mock.releaseOldSearch()
    await mock.oldDone
    const afterStale = await options.allTextContents()
    assert.ok(afterStale.some(t => t.includes('fresh-only.ts')) && !afterStale.some(t => t.includes('stale-only.ts')),
      '旧搜索结果不得覆盖新结果：' + JSON.stringify(afterStale))
    await clickOption('fresh-only.ts')
    assert.equal(await entry.inputValue(), '@src/fresh-only.ts ')
    assert.deepEqual(await composerChips(), ['src/fresh-only.ts'])
    await clearDraft()

    // 6. Click insertion at cursor, quoted space path, existing space, multi refs, UTF-16 positions after edits, echo.
    await entry.fill('前置 后置')
    await entry.evaluate(el => el.setSelectionRange(2, 2))
    await page.keyboard.type('@alpha')
    await waitList()
    assert.ok(mock.searches.some(s => s.text === 'alpha'), '@关键字 应以关键字查询')
    await clickOption('alpha.ts')
    assert.equal(await entry.inputValue(), '前置@src/widgets/alpha.ts 后置', '原位置替换查询且原有空白不重复')
    assert.deepEqual(await composerChips(), ['src/widgets/alpha.ts'])

    await entry.focus()
    await entry.evaluate(el => el.setSelectionRange(el.value.length, el.value.length))
    await page.keyboard.type(' @my')
    await waitList()
    await clickOption('my file.ts')
    assert.equal(await entry.inputValue(), '前置@src/widgets/alpha.ts 后置 @"src/my file.ts" ', '带空格路径保留 @"..." 引号')
    assert.deepEqual((await composerChips()).slice().sort(), ['src/my file.ts', 'src/widgets/alpha.ts'].sort())
    assert.equal(mock.writes.length, 0, '点击选择不发送')

    await entry.focus()
    await entry.evaluate(el => el.setSelectionRange(0, 0))
    await page.keyboard.insertText('😀头 ')
    const beforeSecond = (await entry.inputValue()).indexOf('@"src/my file.ts"')
    await entry.evaluate((el, pos) => el.setSelectionRange(pos, pos), beforeSecond)
    await page.keyboard.insertText('中间😀 ')
    const draftNow = await entry.inputValue()
    const start1 = draftNow.indexOf('@src/widgets/alpha.ts')
    const start2 = draftNow.indexOf('@"src/my file.ts"', start1 + 1)
    assert.ok(start1 >= 0 && start2 > start1)
    const expectedRefs = [{ start: start1, path: 'src/widgets/alpha.ts' }, { start: start2, path: 'src/my file.ts' }]
    const sendsBefore = mock.writes.length
    await page.locator('#send').click()
    await poll(page, () => mock.writes.length > sendsBefore, 'send 请求发出')
    const sent = mock.writes.at(-1)
    assert.equal(sent.op, 'send')
    assert.equal(sent.sessionID, 's1')
    assert.equal(sent.workspaceID, 'w')
    assert.equal(sent.text, draftNow, 'send 携带原始 text')
    assert.deepEqual((sent.fileReferences || []).slice().sort((a, b) => a.start - b.start), expectedRefs)
    assert.ok(!sent.attachments || sent.attachments.length === 0, '文件引用不能变成附件')
    await poll(page, async () => (await page.locator('#attachments').count()) === 0, '无附件标签')
    await poll(page, async () => {
      const refs = await conversationChips()
      return expectedRefs.every(r => refs.includes(r.path))
    }, '会话回显文件引用标签')
    assert.deepEqual(await composerChips(), [])

    // 7. Failed send restores draft and selected references; Enter retry succeeds with same refs.
    await entry.focus()
    await page.keyboard.type('@alpha')
    await waitList()
    await clickOption('alpha.ts')
    await page.keyboard.insertText('尾')
    const restoredDraft = '@src/widgets/alpha.ts 尾'
    assert.equal(await entry.inputValue(), restoredDraft)
    mock.failNextSend = true
    const failedBefore = mock.failedSends
    const writesBeforeFail = mock.writes.length
    await page.locator('#send').click()
    await poll(page, () => mock.failedSends > failedBefore, '模拟发送失败已返回')
    await poll(page, async () => (await entry.inputValue()) === restoredDraft, '失败后恢复草稿')
    await poll(page, async () => (await composerChips()).includes('src/widgets/alpha.ts'), '失败后恢复引用标签')
    mock.holdHistory = true
    await entry.focus()
    await page.keyboard.press('Enter')
    await poll(page, () => mock.writes.length > writesBeforeFail + 1, '重试 send 发出')
    const retried = mock.writes.at(-1)
    assert.equal(retried.op, 'send')
    assert.equal(retried.text, restoredDraft)
    assert.equal(retried.key, mock.writes[writesBeforeFail].key, '原样重试复用请求键')
    assert.deepEqual(retried.fileReferences, [{ start: 0, path: 'src/widgets/alpha.ts' }])
    assert.ok(!retried.attachments || retried.attachments.length === 0)
    await poll(page, () => mock.historyWaiting, '新运行的历史请求已发出')
    await poll(page, async () => (await conversationChips()).filter(p => p === 'src/widgets/alpha.ts').length === 2, '重试回显')

    // The next draft must stay editable while the server is confirming the new run.
    await entry.fill('暂存 @beta')
    await waitList()
    await clickOption('beta.ts')
    assert.equal(await page.locator('#send').isDisabled(), true, '未核验新运行时禁止追加')
    mock.releaseHistory()
    await poll(page, () => page.locator('#send').isEnabled(), '新运行历史已确认')

    // 8. Session switch isolates drafts. Running sessions use versioned append.
    const heldDraft = await entry.inputValue()
    assert.ok(heldDraft.includes('@src/widgets/beta.ts'))

    await chooseRailSession('s2')
    await page.locator('#conversation').getByText('乙会话正文', { exact: true }).waitFor()
    await poll(page, async () => (await entry.inputValue()) === '', '切会话后草稿隔离')
    assert.deepEqual(await composerChips(), [], '切会话不带入上一会话标签')
    await entry.focus()
    await page.keyboard.insertText('追加😀 ')
    await page.keyboard.type('@guide')
    await waitList()
    await clickOption('guide.md')
    const appendText = await entry.inputValue()
    const appendRefs = [{ start: appendText.indexOf('@docs/guide.md'), path: 'docs/guide.md' }]
    assert.ok(appendRefs[0].start > 0)
    const appendWritesBefore = mock.writes.length
    await page.locator('#send').click()
    await poll(page, () => mock.writes.length > appendWritesBefore, 'append 请求发出')
    const appended = mock.writes.at(-1)
    assert.equal(appended.op, 'runControl')
    assert.equal(appended.action, 'append')
    assert.equal(appended.workspaceID, 'w')
    assert.equal(appended.runID, 'run-s2')
    assert.equal(appended.text, appendText)
    assert.deepEqual(appended.fileReferences, appendRefs)
    assert.ok(!appended.attachments || appended.attachments.length === 0, '追加时文件引用不变附件')
    await poll(page, async () => (await conversationChips()).includes('docs/guide.md'), '追加消息回显引用标签')

    await chooseRailSession('s1')
    await poll(page, async () => (await entry.inputValue()) === heldDraft, '切回原会话恢复草稿')
    assert.deepEqual(await composerChips(), ['src/widgets/beta.ts'])
    // The draft can be restored before the new composer has attached its shortcuts.
    await page.locator('#conversation').getByText('甲会话正文', { exact: true }).waitFor()
    await page.locator('#attach:enabled').waitFor()
    await entry.focus()
    const [chooser] = await Promise.all([page.waitForEvent('filechooser'), entry.press('Control+u')])
    await chooser.setFiles([])
    assert.equal(await entry.inputValue(), heldDraft, '取消附件选择保留引用')
    await entry.evaluate(el => el.setSelectionRange(el.value.indexOf('beta'), el.value.indexOf('beta') + 1))
    await page.keyboard.insertText('B')
    assert.deepEqual(await composerChips(), [], '编辑标签内部应保留文字并取消引用')
    assert.equal(await entry.inputValue(), heldDraft.replace('beta', 'Beta'))
    await clearDraft()

    // Neither a conversation-only session nor the global bot may look up local names.
    const beforeExcluded = mock.searches.length
    await chooseRailSession('s3')
    await page.locator('#conversation').getByText('从零会话正文', { exact: true }).waitFor()
    await entry.fill('@alpha')
    await page.waitForTimeout(180)
    assert.equal(await listbox.count(), 0)
    assert.equal(mock.searches.length, beforeExcluded)
    await page.locator('#titlebar [data-action=bot]').click()
    await page.locator('#titlebar [data-action=bot][aria-current=page]').waitFor()
    await entry.fill('@离线项目')
    assert.equal(await listOpen(), false)
    await page.waitForTimeout(180)
    assert.equal(mock.searches.length, beforeExcluded)
    assert.deepEqual(mock.errors, [])
    console.log('@ 文件引用通过：独立 @ / 关键字搜索、方向键 / Enter / Tab / 点击选择不发送、Esc、邮箱与中文输入法合成隔离、空格引号与尾空格、多引用 UTF-16 编辑位置、send / runControl(append) 携带 text+fileReferences 与回显、失败恢复、旧结果丢弃、无匹配、切会话草稿隔离')
  } finally {
    mock.releaseHistory()
    mock.releaseOldSearch()
    await page.close()
  }
}

module.exports = fileReferencesWorkbench
if (require.main === module) {
  chromium.launch({ channel: 'chrome', args: ['--disable-background-networking', '--no-proxy-server',
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'] }).then(async browser => {
    try { await fileReferencesWorkbench(browser) } finally { await browser.close() }
  }).catch(error => { console.error(error); process.exitCode = 1 })
}
