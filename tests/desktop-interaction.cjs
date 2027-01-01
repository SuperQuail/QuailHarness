// Driven by TestDesktopInteractionLive. The link exists only in the stdin pipe.
// Never print browser errors, URLs, payloads or any window storage.
const { chromium } = require('playwright-core')
const assert = require('node:assert/strict')
let phase = 0
async function run() {
  assert.equal(process.env.QH_INTERACTION_LIVE, '1')
  let raw = ''
  for await (const chunk of process.stdin) raw += chunk
  const link = new URL(JSON.parse(raw).link)
  assert.equal(link.hostname, '127.0.0.1')
  assert.equal(link.protocol, 'http:')
  const browser = await chromium.launch({ channel: 'chrome', args: [
    '--no-proxy-server', '--disable-background-networking',
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
  ] })
  try {
    const page = await browser.newPage({ viewport: { width: 1366, height: 800 }, serviceWorkers: 'block' })
    await page.route('**/*', r => new URL(r.request().url()).origin === link.origin ? r.continue() : r.abort())
    page.setDefaultTimeout(10000)
    let errors = 0
    page.on('pageerror', () => errors++)
    const button = name => page.getByRole('button', { name, exact: true })
    const entry = page.locator('#entry')
    const conversation = page.locator('#conversation')
    const composer = page.locator('#composer')
    const stop = composer.getByRole('button', { name: '停止', exact: true })
    async function stopTurn(op) {
      const [stopped] = await Promise.all([response(op), stop.click()])
      const control = stopped.request().postDataJSON()
      assert.equal(control.action, 'cancel')
      await page.locator('#composer[aria-busy=false] #send[aria-label="发送"]:disabled').waitFor()
      return control.runID
    }
    const send = composer.getByRole('button', { name: '发送', exact: true })
    const response = async (op) => {
      const r = await page.waitForResponse(r => r.url() === link.origin + '/api/workbench' && r.request().postDataJSON().op === op)
      if (r.status() !== 200) phase = phase * 1000 + r.status()
      assert.equal(r.status(), 200)
      return r
    }
    async function checkStream(input, text) {
      if (await entry.inputValue() !== input) await entry.fill(input)
      await send.click()
      phase++
      await conversation.getByText(input, { exact: true }).waitFor()
      await stop.waitFor()
      phase++
      await conversation.getByText(text, { exact: false }).waitFor()
      await conversation.getByText(text + '，这条消息仍未完成', { exact: true }).waitFor()
      assert.equal(await conversation.getByText(text, { exact: false }).count(), 1)
      assert.ok(!(await conversation.innerText()).includes('"action"'))
      phase++
    }
    phase = 1
    await page.goto(link.href)
    await page.locator('#titlebar [data-action=bot][aria-current=page]:enabled').getByText('QuailHarness', { exact: true }).waitFor()
    await checkStream('介绍三种排序方法', '全局正在输出')
    await entry.fill('只说时间复杂度')
    const [steered] = await Promise.all([response('botControl'), send.click()])
    assert.equal(steered.request().postDataJSON().action, 'append')
    await conversation.getByText('收到第一条新指令', { exact: false }).waitFor()
    const botRun = await stopTurn('botControl')
    await page.reload()
    await conversation.getByText('只说时间复杂度', { exact: true }).waitFor()
    assert.equal(await conversation.getByText('收到第一条新指令', { exact: false }).count(), 0)
    await entry.fill('再加一句适用场景')
    const [nextBot] = await Promise.all([response('botStream'), entry.press('Enter')])
    assert.notEqual(nextBot.request().postDataJSON().key, botRun)
    await conversation.getByText('收到第二条新指令', { exact: false }).waitFor()
    assert.equal(await conversation.getByText('收到第一条新指令', {exact:false}).count(), 0)
    assert.deepEqual(await conversation.locator('[data-role=user] p').allInnerTexts(),
      ['介绍三种排序方法', '只说时间复杂度', '再加一句适用场景'])
    assert.equal(await stopTurn('botControl'), nextBot.request().postDataJSON().key)
    await conversation.getByText('全局正在输出', { exact: false }).waitFor({ state: 'hidden' })
    phase = 5
    const [opened, created] = await Promise.all([response('open'), response('create'), button('打开文件夹').click()])
    assert.equal((await opened.json()).workspaceID, created.request().postDataJSON().workspaceID)
    assert.equal(await page.locator('#projectName').count(), 0)
    await page.locator('#title').getByText('新会话').waitFor()
    await page.locator('#rail').getByText('LocalProject', { exact: true }).waitFor()
    phase = 6
    await composer.locator('#model').click()
    phase = 61
    await page.getByRole('searchbox', { name: '搜索模型' }).fill('workspace-chat')
    phase = 62
    const [changed, newDefault] = await Promise.all([response('sessionOptions'), response('settingsSave'), page.locator('[data-model-row][data-value="workspace-chat"]:visible').click()])
    phase = 63
    assert.equal((await changed.json()).modelID, 'workspace-chat')
    assert.equal((await newDefault.json()).document.catalog.defaultModel, 'workspace-chat')
    phase = 64
    await composer.locator('#model').getByText('项目模型').waitFor()
    phase = 7
    await composer.locator('#rights').click()
    phase = 71
    const [policy] = await Promise.all([response('sessionOptions'), page.locator('[role="menuitemradio"][data-value="工作区只读"]').click()])
    phase = 72
    assert.equal((await policy.json()).permission, '工作区只读')
    await composer.locator('#rights[title="工作区只读"] svg').waitFor()
    phase = 8
    const prompt = '只阅读当前仓库 @"Reference Sample.ts" 的类型'
    await entry.fill('只阅读当前仓库 @rfsmp')
    await composer.getByRole('option', { name: 'Reference Sample.ts' }).waitFor()
    await entry.press('Enter')
    await page.keyboard.insertText('的类型')
    assert.equal(await entry.inputValue(), prompt)
    const [sent] = await Promise.all([response('send'), checkStream(prompt, '项目正在输出')])
    assert.deepEqual(sent.request().postDataJSON().fileReferences, [{ start: '只阅读当前仓库 '.length, path: 'Reference Sample.ts' }])
    await conversation.locator('[data-file-reference="Reference Sample.ts"]').waitFor()
    await stop.waitFor()
    await button('更多页面').click()
    assert.equal(await page.getByRole('menuitem', { name: /终止本次运行|停止本次会话/ }).count(), 0)
    await page.keyboard.press('Escape')
    phase = 111
    const runID = await stopTurn('runControl')
    phase = 112
    await composer.locator('#model').click()
    const [switched, lastDefault] = await Promise.all([response('sessionOptions'), response('settingsSave'), page.locator('[data-model-row][data-value="workspace-next"]:visible').click()])
    assert.equal((await lastDefault.json()).document.catalog.defaultModel, 'workspace-next')
    assert.equal(switched.request().postDataJSON().runID, undefined)
    assert.equal((await switched.json()).modelID, 'workspace-next')
    await composer.locator('#model').getByText('接续模型').waitFor()
    phase = 113
    await entry.fill('继续看类型')
    const [restart] = await Promise.all([response('send'), send.click()])
    const nextRunID = (await restart.json()).runID
    assert.ok(nextRunID && nextRunID !== runID)
    phase = 114
    await conversation.getByText('新模型输出', { exact: false }).waitFor()
    assert.deepEqual(await conversation.locator('[data-role=user] p').allInnerTexts(), [prompt, '继续看类型'])
    assert.equal(await stopTurn('runControl'), nextRunID)
    phase = 12
    await send.waitFor()
    await page.locator('#title').getByText('本地流式验收').waitFor()
    await page.reload()
    await page.locator('#title').getByText('本地流式验收').waitFor()
    await composer.locator('#model').getByText('接续模型').waitFor()
    await composer.locator('#rights[title="工作区只读"] svg').waitFor()
    await conversation.locator('[data-file-reference="Reference Sample.ts"]').waitFor()
    assert.equal(await conversation.getByText('项目正在输出', { exact: false }).count(), 0)
    phase = 13
    await page.keyboard.press('Control+k')
    const search = page.getByRole('dialog')
    await search.getByRole('searchbox').fill('本地流式')
    await search.getByText('本地流式验收', { exact: true }).waitFor()
    await page.keyboard.press('Escape')
    await search.waitFor({state:'hidden'})
    await page.keyboard.press('Control+n')
    await page.locator('#title').getByText('新会话').waitFor()
    await composer.locator('#model:enabled').getByText('接续模型').waitFor()
    phase = 14
    await page.locator('#titlebar [data-action=bot]').click()
    await page.locator('#titlebar [data-action=bot][aria-current=page]').waitFor()
    await composer.locator('#model:enabled').click()
    const [botDefault] = await Promise.all([response('settingsSave'), page.locator('[data-model-row][data-value="workspace-chat"]').click()])
    assert.equal((await botDefault.json()).document.catalog.defaultModel, 'workspace-chat')
    await composer.locator('#model:enabled').getByText('项目模型').waitFor()
    await page.locator('#rail [data-action=session]').filter({hasText:'本地流式验收'}).click()
    await page.locator('#title').getByText('本地流式验收').waitFor()
    await composer.locator('#model:enabled').getByText('接续模型').waitFor()
    await page.keyboard.press('Control+n')
    await page.locator('#title').getByText('新会话').waitFor()
    await composer.locator('#model:enabled').getByText('项目模型').waitFor()
    assert.equal(errors, 0)
  } finally {
    await browser.close()
  }
}
run().then(() => process.stdout.write('ok')).catch(() => { process.stdout.write('stage ' + phase); process.exitCode = 1 })
