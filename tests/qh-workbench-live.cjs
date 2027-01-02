// Driven only by TestWorkbenchLive. Never print Playwright errors, URLs or request bodies.
const assert = require('node:assert/strict')
const { chromium } = require('playwright-core')
let phase = 'startup'

async function run() {
  assert.equal(process.env.QH_WORKBENCH_LIVE, '1')
  let input = ''
  for await (const chunk of process.stdin) input += chunk
  const { link, roots } = JSON.parse(input)
  const url = new URL(link)
  assert.equal(url.protocol, 'http:')
  assert.equal(url.hostname, '127.0.0.1')
  assert.ok(url.port && link === url.origin + '/' + url.hash)
  assert.match(url.hash, /^#workbench\/[A-Za-z0-9_-]+$/)
  const browser = await chromium.launch({ channel: 'chrome', args: [
    '--no-proxy-server', '--disable-background-networking',
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
  ] })
  try {
    const context = await browser.newContext({ serviceWorkers: 'block' })
    await context.route('**/*', route => new URL(route.request().url()).origin === url.origin
      ? route.continue() : route.abort())
    const page = await context.newPage()
    page.setDefaultTimeout(12000)
    let errors = 0
    const operations = []
    let operationsReceipt
    page.on('pageerror', () => errors++)
    const op = req => req.url() === url.origin + '/api/workbench' && req.postDataJSON().op
    page.on('request', req => {
      const name = op(req)
      if (name === 'send') operationsReceipt = req.postDataJSON().key
      if (name === 'messages' && ![1, 100].includes(req.postDataJSON().limit)) errors++
      if (['deletePreview', 'deleteConfirm', 'send', 'runControl', 'agentControl', 'bot', 'botStream', 'botControl'].includes(name)) {
        operations.push(name)
      }
    })
    async function action(name, perform) {
      const [response] = await Promise.all([
        page.waitForResponse(r => op(r.request()) === name), perform(),
      ])
      assert.equal(response.status(), 200)
      const result = name === 'botStream'
        ? (await response.text()).trim().split('\n').map(line => JSON.parse(line)).find(row => row.kind === 'bot.done')
        : await response.json()
      assert.ok(!result.error)
      return result
    }
    const button = name => page.getByRole('button', { name, exact: true })
    const entry = page.getByLabel('消息', { exact: true })
    const content = page.locator('#scroll')
    const dialog = page.getByRole('dialog')
    // Read the catalog and every cursor explicitly. The UI no longer polls all projects.
    const readCatalog = () => page.evaluate(async () => {
      async function read(fields) {
        const response = await fetch('/api/workbench', { method: 'POST', mode: 'same-origin', redirect: 'error',
          headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + location.hash.split('/')[1] },
          body: JSON.stringify(fields) })
        if (!response.ok) throw Error('catalog read failed')
        return response.json()
      }
      const catalog = await read({ op: 'bootstrap' })
      const sessions = []
      for (const { id } of catalog.workspaces) {
        let before
        do {
          const list = await read({ op: 'workspaceSessions', workspaceID: id, limit: 50, before })
          sessions.push(...list.sessions)
          before = list.next
        } while (before)
      }
      return { ...catalog, sessions }
    })
    phase = 'desktop'
    await page.goto(url.origin + '/index.html')
    await page.getByRole('heading', { name: 'QuailHarness' }).waitFor()
    assert.equal(await page.locator('#titlebar, #entry').count(), 0)
    phase = 'host'
    const [initial, subscription] = await Promise.all([
      page.waitForResponse(r => op(r.request()) === 'bootstrap'),
      page.waitForResponse(r => op(r.request()) === 'watchState'),
      page.goto(url.href),
    ])
    const { revision } = await initial.json()
    for (const id of ['titlebar', 'rail', 'settingsButton', 'entry', 'inspect']) await page.locator('#' + id).waitFor()
    assert.ok(Number.isSafeInteger(revision) && revision >= 0)
    assert.equal(subscription.status(), 200)
    assert.match(subscription.headers()['content-type'], /ndjson/)
    assert.deepEqual(subscription.request().postDataJSON(), { op: 'watchState', after: revision })
    await page.locator('#titlebar [data-action=bot][aria-current=page]:enabled').getByText('QuailHarness', { exact: true }).waitFor()
    const names = ['GitLive', 'PlainLive']
    const ids = [], sessions = []
    for (const i of [0, 1]) {
      phase = i ? 'open-plain' : 'open-git'
      await button('打开项目').click()
      await page.getByRole('menuitem', { name: /打开本机文件夹/ }).click()
      assert.equal(await dialog.getByLabel('名称').count(), 0)
      await dialog.getByLabel('本机目录').fill(roots[i])
      const result = await action('open', () => button('打开').click())
      ids.push(result.workspaceID)
      await button('新建会话 ' + names[i]).waitFor()
      await page.locator('#title').getByText('新会话').waitFor()
      await page.locator('#titlebar [data-action=bot]').click()
    }
    phase = 'catalog'
    assert.notEqual(ids[0], ids[1])
    const catalog = await readCatalog()
    assert.equal(catalog.workspaces.length, 2)
    for (const i of [0, 1]) {
      const w = catalog.workspaces.find(w => w.id === ids[i])
      assert.equal(w.name, names[i])
      assert.equal(!!w.repositoryID, i === 0)
      assert.ok(!w.host)
    }
    assert.equal(catalog.sessions.length, 2)
    const initialIDs = catalog.sessions.map(s => s.id)
    const card = i => content.locator('[data-action="session"]').filter({ hasText: names[i] })
    const focused = async () => assert.ok(await entry.evaluate(el => document.activeElement === el))
    for (const i of [0, 1]) {
      phase = i ? 'bot-plain' : 'bot-git'
      await entry.fill(`@${names[i]} 列出文件 ${names[i]}`)
      const result = await action('botStream', () => button('发送').click())
      assert.equal(result.items.length, 1)
      const [item] = result.items
      assert.equal(item.workspaceID, ids[i])
      assert.ok(item.sessionID && item.runID)
      sessions.push(item)
      await card(i).waitFor()
      await focused()
      assert.equal(await page.locator('#titlebar [data-action=bot][aria-current=page]').innerText(), 'QuailHarness')
    }
    assert.notEqual(sessions[0].sessionID, sessions[1].sessionID)
    assert.notEqual(sessions[0].runID, sessions[1].runID)
    const marker = i => names[i] + '.txt'
    for (const i of [1, 0]) {
      phase = i ? 'history-plain' : 'history-git'
      const { sessionID, runID, workspaceID } = sessions[i]
      const selected = page.locator(`#rail [data-action=session][aria-current=page][data-id="${sessionID}"][data-workspace-id="${workspaceID}"]`)
      const answer = content.locator('.msg[data-role=bot]').filter({ has: button('复制回复') })
        .locator('.qh-markdown').filter({ hasText: marker(i) })
      // The first dispatch can still be running. Require a verified live head
      // on every read, then match the committed assistant text to the DOM.
      const [terminal] = await Promise.all([
        page.waitForResponse(async response => {
          if (op(response.request()) !== 'messages') return false
          const q = response.request().postDataJSON()
          if (q.before || q.sessionID !== sessionID || q.workspaceID !== workspaceID) return false
          assert.equal(response.status(), 200)
          const v = await response.json()
          assert.ok(v.latest && !v.historyOnly && !v.loadFailed && v.session?.verified)
          assert.ok(v.session.id === sessionID && v.session.workspaceID === workspaceID && v.runID === runID)
          assert.ok(v.messages.every(m => typeof m.lineID === 'string' && m.lineID))
          assert.equal(new Set(v.messages.map(m => m.lineID)).size, v.messages.length)
          return v.state === 'Succeeded'
        }),
        (async () => {
          await card(i).click()
          await selected.waitFor()
          await answer.waitFor()
          await button('停止').waitFor({ state: 'hidden' })
        })(),
      ])
      const result = await terminal.json()
      const last = result.messages.findLast(m => m.role === 'assistant' && m.runID === runID)
      assert.ok(last?.lineID && last.text.includes(marker(i)) && !last.text.includes(marker(1 - i)))
      assert.ok((await answer.textContent()).replace(/\s/g, '') === last.text.replace(/\s/g, ''))
      assert.equal(await selected.count(), 1)
      assert.ok(!(await content.innerText()).includes(marker(1 - i)))
      if (i) await page.locator('#titlebar [data-action=bot]').click()
    }
    phase = 'takeover'
    const owned = await action('control', () => button('接手').click())
    assert.equal(owned.owner, 'user')
    assert.equal(owned.sessionID, sessions[0].sessionID)
    await button('交还 Bot').waitFor()
    phase = 'followup'
    await entry.fill('再列一次目录')
    const answers = content.locator('.msg p').filter({ hasText: /^【离线/ })
    const next = answers.nth(await answers.count())
    const [watch, sent] = await Promise.all([
      page.waitForResponse(r => op(r.request()) === 'watch' && r.status() === 200),
      action('send', () => button('发送').click()),
    ])
    assert.equal(watch.request().postDataJSON().runID, sent.runID)
    assert.match(watch.headers()['content-type'], /ndjson/)
    phase = 'preview'
    await next.waitFor()
    const prefix = await next.textContent()
    assert.ok(prefix && !prefix.includes(marker(0)))
    await focused()
    process.stdout.write('partial\n')
    phase = 'result'
    await content.getByText(marker(0), { exact: false }).nth(1).waitFor()
    await button('停止').waitFor({ state: 'hidden' })
    const final = await next.textContent()
    assert.ok(final.startsWith(prefix) && final.includes(marker(0)))
    await focused()
    // Re-read the same small completed transcript through the real host with
    // one unit per page. No text, cursors or auth information leave the page.
    const verified = await page.evaluate(async ({ workspaceID, sessionID, receipt }) => {
      async function read(limit, before) {
        const response = await fetch('/api/workbench', { method: 'POST', mode: 'same-origin', redirect: 'error',
          headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + location.hash.split('/')[1] },
          body: JSON.stringify({ op: 'messages', workspaceID, sessionID, before, limit }) })
        if (!response.ok) throw Error('history read failed')
        return response.json()
      }
      const tail = await read(100)
      if (!tail.latest || !tail.session?.verified || tail.session.id !== sessionID || tail.previous) return false
      if (!tail.messages.some(line => line.role === 'user' && line.requestKey === receipt)) return false
      const seen = new Set(), lines = []
      let before
      do {
        const result = await read(1, before)
        if (result.latest !== !before || !Array.isArray(result.messages)) return false
        lines.unshift(...result.messages.map(line => line.lineID))
        before = result.previous
        if (before && (typeof before !== 'string' || seen.has(before) || seen.size > 32)) return false
        if (before) seen.add(before)
      } while (before)
      return seen.size > 0 && new Set(lines).size === lines.length && lines.every(id => typeof id === 'string' && id) &&
        JSON.stringify(lines) === JSON.stringify(tail.messages.map(line => line.lineID))
    }, { workspaceID: ids[0], sessionID: sessions[0].sessionID, receipt: operationsReceipt })
    assert.ok(verified)
    const step = content.locator('[data-action="step"]').last()
    await step.waitFor()
    assert.ok((await step.innerText()).includes('浏览目录'))
    await step.click()
    await content.locator('pre:visible').filter({ hasText: marker(0) }).last().waitFor()
    phase = 'focus'
    assert.ok(!(await content.innerText()).includes(marker(1)))
    const expected = ['botStream', 'botStream', 'send']
    const row = id => page.locator(`#rail [data-action="session"][data-id="${id}"]`)
    const survivor = sessions[1].sessionID
    async function checkSessions(ids) {
      assert.deepEqual((await readCatalog()).sessions.map(s => s.id).sort(), [...ids].sort())
      assert.deepEqual(operations, expected)
    }
    async function preview(id, reason, remove = row(id).locator('..').locator('[data-action="deleteSession"]')) {
      // On reload the selected project's rows mount before its expansion
      // finishes. Hover the settled row so the pointer stays over the action.
      await row(id).waitFor()
      await page.waitForFunction(id => {
        const item = document.querySelector('#rail [data-action="session"][data-id="' + CSS.escape(id) + '"]')
        const panel = item?.closest('.q-clip')
        return !!item && (!panel || getComputedStyle(panel).opacity === '1')
      }, id)
      await row(id).hover()
      const list = await action('deletePreview', () => remove.click())
      assert.equal(list.items.length, 1)
      const [item] = list.items
      assert.equal(item.sessionID, id)
      assert.equal(item.running, reason === 'running')
      assert.equal(item.canStop, reason === 'running')
      if (reason) assert.equal(item.reason, reason)
    }
    async function confirm(id, perform) {
      const result = await action('deleteConfirm', perform)
      assert.equal(result.deleted, 1)
      assert.equal(result.skipped, 0)
      await row(id).waitFor({ state: 'detached' })
      await dialog.waitFor({ state: 'hidden' })
      expected.push('deletePreview', 'deleteConfirm')
      assert.deepEqual(operations, expected)
    }
    async function directDelete(id, reason, remove) {
      // Inspect added nodes even if React unmounts the dialog before the next frame.
      const guard = await page.evaluateHandle(() => {
        const selector = 'dialog, [role="dialog"], [role="alertdialog"]'
        let seen = !!document.querySelector(selector)
        const observer = new MutationObserver(records => {
          for (const record of records) {
            for (const node of record.addedNodes) {
              if (node instanceof Element && (node.matches(selector) || node.querySelector(selector))) seen = true
            }
          }
        })
        observer.observe(document.body, { childList: true, subtree: true })
        return () => { observer.disconnect(); return seen }
      })
      // Arm both response listeners before the click. A direct confirm can arrive immediately.
      await confirm(id, () => preview(id, reason, remove))
      assert.equal(await guard.evaluate(finish => finish()), false)
      await guard.dispose()
      assert.equal(await dialog.count(), 0)
    }
    phase = 'direct-delete'
    const remove = button('删除 ' + sessions[0].title)
    await directDelete(sessions[0].sessionID, undefined, remove)
    await remove.waitFor({ state: 'detached' })
    await checkSessions([...initialIDs, survivor])
    await page.locator('#rail [data-action="project"]').filter({ hasText: names[0] }).hover()
    const idle = await action('create', () => button('新建会话 ' + names[0]).click())
    assert.ok(idle.id)
    await directDelete(idle.id)
    await checkSessions([...initialIDs, survivor])

    async function start(id) {
      await row(id).click()
      await entry.fill('等待删除确认')
      await action('send', () => button('发送').click())
      await button('停止').waitFor()
      expected.push('send')
    }
    const [running, stopped] = initialIDs
    phase = 'delete-running'
    await start(running)
    const stopDelete = dialog.getByRole('button', { name: '停止并删除 (1)', exact: true })
    async function show() {
      await preview(running, 'running')
      await stopDelete.waitFor()
      assert.ok(await dialog.getByRole('checkbox').isChecked())
    }
    await show()
    await page.keyboard.press('Escape')
    await dialog.waitFor({ state: 'hidden' })
    expected.push('deletePreview')
    await checkSessions([...initialIDs, survivor])
    await show()
    await confirm(running, () => stopDelete.click())
    await checkSessions([stopped, survivor])

    // A failed tool round has no final assistant message. Keep it between the
    // committed answer and the next input, even after stopping and reloading.
    phase = 'history-first'
    await row(stopped).click()
    const conversation = page.locator('#conversation')
    async function sendTurn(text) {
      await page.locator('#composer[aria-busy=false] #entry').waitFor()
      await entry.fill(text)
      await action('send', () => button('发送').click())
      expected.push('send')
    }
    async function checkHistory(continued) {
      await conversation.getByRole('alert').filter({ hasText: 'HTTP 429' }).waitFor()
      const user = ['前文验证', '查目录后报错']
      if (continued) user.push('继续')
      assert.deepEqual(await conversation.locator('[data-role=user] p').allInnerTexts(), user)
      const text = await conversation.innerText()
      assert.match(text, /前文验证.*首轮答复.*查目录后报错.*浏览目录.*HTTP 429/s)
      assert.equal((text.match(/HTTP 429/g) ?? []).length, 1)
      assert.ok(!text.includes('private failure detail'))
      if (continued) assert.ok(text.lastIndexOf('继续') > text.indexOf('HTTP 429'))
    }
    await sendTurn('前文验证')
    await conversation.getByText('首轮答复', { exact: true }).waitFor()
    phase = 'history-failure'
    await sendTurn('查目录后报错')
    await conversation.locator('.run-dots').waitFor()
    assert.equal(await page.locator('#main > [role=status], #main > [role=alert]').count(), 0)
    assert.equal(await conversation.getByRole('alert').filter({ hasText: 'HTTP 429' }).count(), 0)
    await checkHistory(false)
    assert.equal(await page.getByText(/正在重试模型请求/).count(), 0)
    phase = 'history-continue'
    await sendTurn('继续')
    await conversation.getByText('已收到之前的对话', { exact: true }).waitFor()
    await checkHistory(true)
    phase = 'history-stopped'
    await action('runControl', () => button('停止').click())
    await page.locator('#composer[aria-busy=false] #send[aria-label="发送"]:disabled').waitFor()
    expected.push('runControl')
    await checkHistory(true)
    phase = 'history-reload'
    await page.reload()
    await page.locator('#composer[aria-busy=false] #send[aria-label="发送"]:disabled').waitFor()
    await checkHistory(true)
    phase = 'delete-stopped'
    await directDelete(stopped)
    phase = 'delete-check'
    await checkSessions([survivor])
    phase = 'delete-reload'
    await action('bootstrap', () => page.reload())
    const reloaded = await readCatalog()
    assert.deepEqual(reloaded.sessions.map(s => s.id), [survivor])
    // With no selected session a fresh page can start with both projects collapsed.
    for (const name of names) {
      const project = page.locator('#rail [data-action="project"]').filter({ hasText: name })
      await project.waitFor()
      if (await project.getAttribute('aria-expanded') !== 'true') await project.click()
    }
    await row(survivor).waitFor()
    assert.deepEqual(operations, expected)
    assert.equal(await row(stopped).count(), 0)
    assert.equal(errors, 0)
  } finally {
    await browser.close()
  }
}
run().then(() => process.stdout.write('ok')).catch(() => {
  process.stdout.write(phase)
  process.exitCode = 1
})
