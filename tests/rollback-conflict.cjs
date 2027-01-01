// Run from the repository root after the desktop build. No listening socket or screenshots.
// The window is opened at index.html#rollback-conflict/<token> and must offer exactly two
// choices: 取消回退 (POST {"decision":"cancel"}, focused by default) and 自动处理
// (POST {"decision":"auto"}). A recorded decision answers {"ok":true}, which only means
// the host has received the choice — not that the rollback has been executed.
// The page itself is minimal: the title 回退冲突 (no brand suffix), a fixed footer holding
// the only 冲突文件 · N 个 counter in the bottom-left corner with the two buttons on the same
// row to its right, and bare paths (directory and file name tinted differently, each row
// still one whole path) in a height-capped list that scrolls on its own — no explanation,
// warning, per-row reason or repeated total.
const assert = require('node:assert/strict')
const { resolve } = require('node:path')
const { pathToFileURL } = require('node:url')
const { chromium } = require('playwright-core')

const autoLabel = '自动处理'
const cancelLabel = '取消回退'
const titleLabel = '回退冲突'
const button = (page, name) => page.getByRole('button', { name, exact: true })

// A host test can navigate its own page using its private pipe, then reuse this interaction.
async function choose(page, decision) {
  assert.ok(['auto', 'cancel'].includes(decision))
  await button(page, decision === 'auto' ? autoLabel : cancelLabel).click()
}
module.exports = { choose }

async function until(condition, ms = 4000) {
  const end = Date.now() + ms
  while (Date.now() < end) {
    if (condition()) return true
    await new Promise((done) => setTimeout(done, 40))
  }
  return false
}

async function run() {
  const browser = await chromium.launch({ channel: 'chrome' })
  try {
    const page = await browser.newPage({ viewport: { width: 380, height: 480 } })
    page.setDefaultTimeout(4500)
    const token = 'JBSWY3DPEHPK3PXPJBSWY3DPEB'
    const origin = 'http://127.0.0.1:38211'
    const api = '/rollback-conflict/' + token
    const fragment = '#rollback-conflict/' + token
    const files = [
      { path: 'src/app/main.ts', reason: 'overlapping or binary edits' },
      { path: 'C:\\project\\<img src=x>.txt', reason: 'concurrent addition or deletion' },
    ]
    let payload, postStatus, contentType, calls
    let errors = 0
    page.on('pageerror', () => errors++)
    page.on('console', (message) => {
      if (message.text().includes(token)) errors++
    })
    await page.addInitScript(() => {
      const send = window.fetch
      window.rollbackOptions = []
      window.fetch = (input, options) => {
        const { credentials, cache, redirect } = options ?? {}
        window.rollbackOptions.push([credentials, cache, redirect])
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
      if (url.origin !== origin || url.pathname !== api || url.search) {
        errors++
        return route.abort()
      }
      calls.push(req)
      if (req.method() === 'GET') {
        return route.fulfill({ contentType, body: JSON.stringify(payload) })
      }
      await new Promise((done) => setTimeout(done, 150))
      // The host answers a recorded decision with {"ok":true}, and an empty body otherwise.
      if (postStatus !== 200) return route.fulfill({ status: postStatus, body: '' })
      return route.fulfill({ status: 200, contentType: 'application/json', body: '{"ok":true}' })
    })

    // Every one of these is the ordinary shell or another feature's own window (a valid
    // #qh-approval= route belongs to the approval host, not here). None of them may ask
    // this host for a conflict view, and none of them is required to render one DOM.
    calls = []
    for (const url of [
      pathToFileURL(resolve('dist/index.html')).href + fragment,
      origin + '/settings.html' + fragment,
      origin + '/index.html',
      origin + '/index.html?preview=1' + fragment,
      origin + '/index.html' + fragment + '&other=1',
      origin + '/index.html#rollback-conflict/',
      origin + '/index.html#rollback-conflict/' + token + '/',
    ]) {
      await page.goto('about:blank')
      await page.goto(url)
      await page.waitForFunction(() => !!document.querySelector('#titlebar, dialog'))
      await page.waitForTimeout(250)
      assert.equal(calls.length, 0, url)
      assert.equal(await page.evaluate(() => window.rollbackOptions.length), 0, url)
    }
    await page.evaluate(() => {
      localStorage.clear()
      sessionStorage.clear()
    })

    // Navigates and waits for the window itself: it is a standalone decision window.
    async function load(overrides = {}, status = 200, type = 'application/json') {
      calls = []
      payload = { files, ...overrides }
      postStatus = status
      contentType = type
      await page.goto('about:blank')
      await page.goto(origin + '/index.html' + fragment)
      await page.getByRole('dialog').waitFor()
      assert.ok(await page.evaluate(() => !location.hash && !document.querySelector('#titlebar')))
    }
    // Exactly the two documented choices, nothing else, and no capability on screen.
    async function open(overrides = {}, status = 200, type = 'application/json') {
      await load(overrides, status, type)
      await button(page, autoLabel).waitFor()
      await button(page, cancelLabel).waitFor()
      // 标题只有「回退冲突」，任何一次打开都不带品牌后缀。
      await page.getByRole('heading', { name: titleLabel, exact: true }).waitFor()
      // 控件可见时 q-pop 仍可能在缩放弹窗，等入场动画和字体就绪后再测量。
      await page.getByRole('dialog').evaluate(async (dialog) => {
        await Promise.all(dialog.getAnimations()
          .filter((animation) => animation.animationName === 'q-pop')
          .map((animation) => animation.finished))
        await document.fonts.ready
      })
      const labels = await page.getByRole('button').evaluateAll((nodes) => nodes.map((node) => node.textContent.trim()).sort())
      assert.deepEqual(labels, [autoLabel, cancelLabel].sort())
      assert.equal(calls.length, 1)
      assert.equal(calls[0].method(), 'GET')
      assert.equal(calls[0].url(), origin + api)
      assert.deepEqual(await page.evaluate(() => window.rollbackOptions), [['omit', 'no-store', 'error']])
      const view = await page.locator('body').innerText()
      assert.ok(!view.includes(token) && !view.includes('/rollback-conflict/'))
      assert.equal(await page.locator('dialog img').count(), 0)
    }
    // 取消回退 is the default focus, so Enter or a stray keypress never authorizes a write.
    async function defaultFocus() {
      const focused = await page.evaluate(() => {
        const node = document.activeElement
        return { tag: node?.tagName?.toLowerCase() ?? '', label: node?.textContent?.trim().slice(0, 24) ?? '' }
      })
      assert.equal(focused.label, cancelLabel, `默认焦点必须是「${cancelLabel}」，当前是 <${focused.tag}>「${focused.label}」`)
    }
    // The visible words of the window, with whitespace folded, so repeats are countable.
    async function conflictText() {
      return (await page.getByRole('dialog').innerText()).replace(/\s+/g, ' ')
    }
    // 唯一计数元素的几何位置：取文本恰为「冲突文件 · N 个」的最深元素，不认 class 或标签。
    async function counterBox(count) {
      const handle = await page.evaluateHandle((n) => {
        const pattern = new RegExp(`^冲突文件\\s*·\\s*${n}\\s*个$`)
        const folded = (node) => (node.textContent ?? '').replace(/\s+/g, ' ').trim()
        const hits = [...document.querySelectorAll('body *')].filter((node) => pattern.test(folded(node)))
        return hits.filter((node) => !hits.some((other) => other !== node && node.contains(other))).pop() ?? null
      }, count)
      const element = handle.asElement()
      assert.ok(element, `页面缺少「冲突文件 · ${count} 个」`)
      const box = await element.boundingBox()
      assert.ok(box, `「冲突文件 · ${count} 个」不可见`)
      return box
    }
    // 计数固定在弹窗左下角，两个按钮与它同一行、排在它右侧；只比几何位置，不比样式写法。
    async function footerLayout(count, width = 380) {
      const dialog = await page.getByRole('dialog').boundingBox()
      const countBox = await counterBox(count)
      const boxes = await Promise.all([cancelLabel, autoLabel].map((label) => button(page, label).boundingBox()))
      const [cancel, auto] = boxes
      assert.ok(cancel && auto, '操作按钮不可见')
      const centerY = (box) => box.y + box.height / 2
      for (const [label, box] of [[cancelLabel, cancel], [autoLabel, auto]]) {
        assert.ok(countBox.x + countBox.width <= box.x + 1, `计数没有排在「${label}」左侧`)
        assert.ok(Math.abs(centerY(countBox) - centerY(box)) <= Math.min(box.height, countBox.height) / 2 + 2,
          `计数与「${label}」不在同一行`)
      }
      assert.ok(countBox.x - dialog.x <= 48, '计数不在弹窗左下角：离左缘太远')
      assert.ok(dialog.y + dialog.height - (countBox.y + countBox.height) <= 48, '计数没有落在弹窗底栏')
      assert.ok(countBox.x >= 0 && countBox.x + countBox.width <= width, `计数在 ${width}px 窗口被裁切`)
      return { countBox, buttons: [cancel, auto] }
    }
    // 标题与底栏之间只有文件路径：把已知文案和每条路径剥掉，剩下的必须是空白。
    async function onlyPaths(files, count) {
      let rest = (await page.getByRole('dialog').innerText()).replace(new RegExp(`冲突文件\\s*·\\s*${count}\\s*个`, 'g'), ' ')
      const pieces = [titleLabel, autoLabel, cancelLabel, ...files.map((file) => file.path)]
      for (const piece of pieces.sort((a, b) => b.length - a.length)) rest = rest.split(piece).join(' ')
      assert.equal(rest.replace(/\s+/g, ''), '', `弹窗里出现了路径之外的文案：${rest.trim().slice(0, 80)}`)
    }
    // After a recorded decision no choice is usable any more; the window may also close itself.
    async function lockedOut() {
      const locked = await page.waitForFunction((labels) => labels.every((label) => [...document.querySelectorAll('button')]
        .filter((node) => node.textContent.trim() === label)
        .every((node) => node.disabled)), [autoLabel, cancelLabel]).then(() => true, () => false)
      assert.ok(locked || page.isClosed(), '提交后仍可再次选择')
    }
    async function decided(receipt) {
      assert.ok(await until(() => calls.filter((req) => req.method() === 'POST').length === 1), '没有提交决定')
      // Wait for the receipt state itself before judging anything about it.
      await page.getByText(receipt).waitFor()
      await lockedOut()
      return calls.find((req) => req.method() === 'POST')
    }
    // Nothing may be submitted again, whether by another click or by Escape.
    async function noResubmit() {
      if (!page.isClosed()) {
        await page.evaluate(() => document.querySelectorAll('button').forEach((node) => node.click()))
        await page.keyboard.press('Escape')
      }
      await page.waitForTimeout(300)
      assert.deepEqual(calls.map((req) => req.method()), ['GET', 'POST'])
    }

    // 自动处理：唯一一次 POST，正文固定；回执只代表选择已发送，不代表回退已执行。
    await open()
    await defaultFocus()
    // 极简弹窗：标题、底栏唯一计数、纯路径和两个按钮，没有多余文案。
    await page.getByRole('heading', { name: titleLabel, exact: true }).waitFor()
    assert.ok(!(await page.title()).includes('QuailHarness'), '窗口标题带了品牌后缀')
    const view = await conflictText()
    for (const file of files) assert.ok(view.includes(file.path), file.path)
    assert.match(view, new RegExp(`冲突文件\\s*·\\s*${files.length}\\s*个`), '缺少冲突文件计数')
    assert.equal((view.match(/\d+\s*个/g) ?? []).length, 1, '冲突总数只应出现一次')
    for (const phrase of ['尚未写入', 'AI 合并', '校验通过', '保留所有文件']) {
      assert.ok(!view.includes(phrase), `不应出现的说明或警告：${phrase}`)
    }
    // 逐行原因（中英文都不显示）已从页面上移除。
    for (const reason of ['编辑重叠或含二进制改动', '同时新增或删除', 'overlapping or binary edits', 'concurrent addition or deletion']) {
      assert.ok(!view.includes(reason), `不应显示逐行原因：${reason}`)
    }
    // 计数在固定底栏左下角、与按钮同一行；内容区标题之后只有路径。
    await footerLayout(files.length)
    await onlyPaths(files, files.length)
    await choose(page, 'auto')
    const auto = await decided('已发送「自动处理」请求')
    assert.equal(auto.headers()['content-type'], 'application/json')
    assert.deepEqual(auto.postDataJSON(), { decision: 'auto' })
    const receipt = await page.locator('body').innerText()
    assert.ok(receipt.includes(`这 ${files.length} 个冲突文件`) && receipt.includes('现在可以关闭此窗口'))
    assert.ok(!/已回退|回退完成|已完成|已还原/.test(receipt), 'POST 200 只代表选择已收到，不能声称回退已完成')
    await noResubmit()
    if (!page.isClosed()) {
      assert.deepEqual(await page.evaluate(() => window.rollbackOptions), Array(2).fill(['omit', 'no-store', 'error']))
      assert.ok(await page.evaluate(() => !localStorage.length && !sessionStorage.length))
    }

    // 取消回退：同样只提交一次，且只能是 cancel。
    await open()
    await defaultFocus()
    await choose(page, 'cancel')
    assert.deepEqual((await decided('已取消回退')).postDataJSON(), { decision: 'cancel' })
    assert.ok((await page.locator('body').innerText()).includes('所有文件保持不变'))
    await noResubmit()
    assert.ok(calls.every((req) => req.method() !== 'POST' || req.postDataJSON().decision === 'cancel'))

    // Esc 只能等于「取消回退」：宿主靠这次 POST 立刻收尾，绝不允许变成自动处理。
    await open()
    await page.keyboard.press('Escape')
    assert.deepEqual((await decided('已取消回退')).postDataJSON(), { decision: 'cancel' })
    await noResubmit()

    // 错误：读不到冲突、正文无效或提交被拒时，界面不给任何可点的选择，也不重试。
    async function rejected(overrides, type = 'application/json') {
      await load(overrides, 200, type)
      assert.ok(await until(() => calls.length === 1), '没有请求冲突数据')
      const offered = await page.waitForFunction((labels) => labels.some((label) => [...document.querySelectorAll('button')]
        .some((node) => node.textContent.trim() === label)), [autoLabel, cancelLabel], { timeout: 700 })
        .then(() => true, () => false)
      assert.equal(offered, false, '出错时仍提供了选择')
      assert.ok(await page.getByRole('dialog').isVisible())
      assert.ok((await page.locator('body').innerText()).trim().length > 0)
      assert.equal(calls.length, 1)
    }
    for (const [data, type] of [
      [{ files: undefined }, 'application/json'],
      [{ files: [] }, 'application/json'],
      [{ files: 'src/app/main.ts' }, 'application/json'],
      [{ files: [{ path: '', reason: '空路径' }] }, 'application/json'],
      [{ files: [{ reason: '缺少路径' }] }, 'application/json'],
      [{ files: [{ path: 42, reason: '路径不是字符串' }] }, 'application/json'],
      [{ files }, 'text/html'],
    ]) {
      await rejected(data, type)
    }
    for (const status of [404, 409, 410, 500]) {
      await open({}, status)
      await choose(page, 'auto')
      assert.ok(await until(() => calls.length === 2), '没有提交决定')
      await lockedOut()
      await page.waitForTimeout(300)
      assert.deepEqual(calls.map((req) => req.method()), ['GET', 'POST'])
    }

    // 长清单：列表限高、自己纵向滚动；200 条以上也要逐个列出并滚到最后一个。
    // 唯一计数固定在底栏左下角，与按钮同一行，滚动只发生在清单内部。
    const many = Array.from({ length: 210 }, (_, index) => ({
      path: `src/generated/file-${String(index).padStart(3, '0')}.ts`,
      reason: index % 2 ? 'overlapping or binary edits' : 'concurrent addition or deletion',
    }))
    await open({ files: many })
    const list = page.getByRole('list')
    assert.ok(await list.evaluate((node) => ['auto', 'scroll'].includes(getComputedStyle(node).overflowY)), '冲突列表不可滚动')
    assert.ok(await list.evaluate((node) => node.scrollHeight > node.clientHeight + 2), '长列表没有在内部滚动')
    assert.ok(await list.evaluate((node) => node.scrollWidth <= node.clientWidth), '列表出现横向滚动')
    // 不按条数截断：每一条路径都在清单里，一条都不少。
    assert.ok(await list.evaluate((node) => node.children.length) >= many.length, '长清单被截断')
    const listed = await list.innerText()
    for (const file of many) assert.ok(listed.includes(file.path), `清单缺少路径：${file.path}`)
    const counter = await conflictText()
    assert.match(counter, new RegExp(`冲突文件\\s*·\\s*${many.length}\\s*个`), '缺少冲突文件计数')
    assert.equal((counter.match(/\d+\s*个/g) ?? []).length, 1, '冲突总数只应出现一次')
    assert.ok(!/共\s*\d+\s*个/.test(counter), '页面上不应再重复统计')
    assert.ok(!/仅列出前|已省略|还有 \d+/.test(counter), '页面上不应声明截断')
    // 唯一计数在清单下方、底栏左下角，两个按钮与它同一行并排在右侧。
    const listBox = await list.boundingBox()
    const footer = await footerLayout(many.length)
    assert.ok(footer.countBox.y >= listBox.y + listBox.height - 1, '计数不在清单下方的底栏')
    await onlyPaths(many, many.length)
    // 目录与文件名分色，但每行 textContent 仍是完整路径；不要求特定标签或 class。
    const rows = await list.evaluate((node, paths) => {
      const wanted = new Set(paths)
      const folded = (el) => (el.textContent ?? '').trim()
      const own = [...node.querySelectorAll('*')].filter((el) => wanted.has(folded(el))
        && ![...el.children].some((child) => wanted.has(folded(child))))
      return own.map((el) => {
        const leaves = [...el.querySelectorAll('*')].filter((child) => [...child.childNodes]
          .some((text) => text.nodeType === 3 && text.textContent.trim()))
        const colors = new Set((leaves.length ? leaves : [el]).map((child) => getComputedStyle(child).color))
        return { text: folded(el), colors: colors.size }
      })
    }, many.map((file) => file.path))
    assert.equal(rows.length, many.length, '清单里有的行不是完整路径')
    assert.ok(rows.every((row) => row.colors >= 2), '目录与文件名没有分色')
    // 滚动只发生在清单内部：弹窗、底部计数、按钮和窗口本身都留在原位。
    const geometry = async () => ({
      dialog: await page.getByRole('dialog').boundingBox(),
      count: await counterBox(many.length),
      buttons: await Promise.all([autoLabel, cancelLabel].map((label) => button(page, label).boundingBox())),
      list: await list.boundingBox(),
      pageScrollTop: await page.evaluate(() => document.scrollingElement.scrollTop),
    })
    const resting = await geometry()
    assert.ok(resting.dialog && resting.dialog.y >= 0 && resting.dialog.y + resting.dialog.height <= 480, '长清单把弹窗撑出窗口')
    await list.evaluate((node) => {
      node.scrollTop = node.scrollHeight
    })
    assert.deepEqual(await geometry(), resting, '滚动冲突清单带动了其它元素')
    assert.equal(resting.pageScrollTop, 0, '窗口自己被滚动')
    // 最后一个文件确实滚进了清单的可视区。
    const end = await list.evaluate((node, lastPath) => {
      const box = node.getBoundingClientRect()
      node.scrollTop = node.scrollHeight
      const target = [...node.querySelectorAll('*')].filter((el) => el.textContent.trim() === lastPath).pop()
      const last = target?.getBoundingClientRect()
      return { scrollTop: node.scrollTop, visible: !!last && last.top >= box.top - 1 && last.bottom <= box.bottom + 1 }
    }, many[many.length - 1].path)
    assert.ok(end.scrollTop > 0, '列表滚不到最后一项')
    assert.ok(end.visible, '最后一个文件没有滚进可视区')
    for (const label of [autoLabel, cancelLabel]) {
      const box = await button(page, label).boundingBox()
      assert.ok(box && box.x >= 0 && box.x + box.width <= 380 && box.y >= 0 && box.y + box.height <= 480, `${label} 被列表挤出窗口`)
    }
    await choose(page, 'cancel')
    assert.deepEqual((await decided('已取消回退')).postDataJSON(), { decision: 'cancel' })

    // 等比例显示：窗口越窄，弹窗越窄但始终完整落在窗口里，不能出现裁剪或横向滚动。
    // 窄到 320px 时清单仍然自己滚动，能滚到最后一个文件，底栏计数与按钮不跟着动。
    const widths = []
    for (const width of [380, 320]) {
      await page.setViewportSize({ width, height: 480 })
      const narrowFiles = [{ path: 'packages/' + 'deeply/nested/'.repeat(10) + 'index.ts', reason: 'overlapping or binary edits' }, ...many]
      await open({ files: narrowFiles })
      const box = await page.getByRole('dialog').boundingBox()
      assert.ok(box && box.x >= 0 && box.x + box.width <= width, `${width}px 窗口下弹窗被裁剪`)
      assert.ok(box.width >= width - 48, `${width}px 窗口下弹窗没有随窗口收窄`)
      assert.ok(box.y >= 0 && box.y + box.height <= 480, `${width}px 窗口下弹窗被裁掉上下`)
      widths.push(box.width)
      assert.ok(await page.locator('.q-body').evaluate((node) => node.scrollWidth <= node.clientWidth), '窄屏出现横向滚动')
      // 窄屏下唯一计数仍在左下角、与两个按钮同一行且不被裁切。
      const footer = await footerLayout(narrowFiles.length, width)
      await onlyPaths(narrowFiles, narrowFiles.length)
      const narrow = page.getByRole('list')
      const scrolled = await narrow.evaluate((node, lastPath) => {
        const outer = node.getBoundingClientRect()
        const target = [...node.querySelectorAll('*')].filter((el) => el.textContent.trim() === lastPath).pop()
        node.scrollTop = node.scrollHeight
        const last = target?.getBoundingClientRect()
        return {
          overflows: node.scrollHeight > node.clientHeight + 2,
          noSideways: node.scrollWidth <= node.clientWidth,
          top: node.scrollTop,
          lastVisible: !!last && last.top >= outer.top - 1 && last.bottom <= outer.bottom + 1,
        }
      }, many[many.length - 1].path)
      assert.ok(scrolled.overflows, `${width}px 窗口下列表没有内部滚动`)
      assert.ok(scrolled.noSideways, `${width}px 窗口下列表出现横向滚动`)
      assert.ok(scrolled.top > 0 && scrolled.lastVisible, `${width}px 窗口下滚不到最后一个文件`)
      assert.deepEqual(await page.getByRole('dialog').boundingBox(), box, `${width}px 窗口下滚动列表带动了弹窗`)
      const settled = await footerLayout(narrowFiles.length, width)
      assert.deepEqual({ count: settled.countBox, buttons: settled.buttons }, { count: footer.countBox, buttons: footer.buttons },
        `${width}px 窗口下滚动列表带动了底栏计数或按钮`)
      for (const label of [autoLabel, cancelLabel]) {
        const target = await button(page, label).boundingBox()
        assert.ok(target && target.x >= 0 && target.x + target.width <= width && target.y >= 0 && target.y + target.height <= 480,
          `${label} 在 ${width}px 窗口被裁切`)
      }
      // 切换窗口前完成当前决定，避免 pagehide 的取消请求混入下一轮。
      await choose(page, 'cancel')
      assert.deepEqual((await decided('已取消回退')).postDataJSON(), { decision: 'cancel' })
    }
    assert.ok(widths[0] > widths[1], '窄屏弹窗宽度没有随窗口变化')

    assert.equal(errors, 0)
    console.log('Rollback conflict checks passed')
  } finally {
    await browser.close()
  }
}

if (require.main === module) run().catch((error) => {
  const line = error.stack?.match(/rollback-conflict\.cjs:(\d+)/)?.[1]
  console.error('Rollback conflict check failed at line', line ?? 'unknown')
  process.exitCode = 1
})
