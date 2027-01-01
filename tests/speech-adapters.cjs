// npm run build && node tests/speech-adapters.cjs
// Intercept the entire workbench origin. No real account, microphone or network.
const assert = require('node:assert/strict')
const { randomUUID } = require('node:crypto')
const { chromium } = require('playwright-core')

function wav(seconds) {
  const data = Buffer.alloc(44 + seconds * 8000 * 2)
  data.write('RIFF')
  data.writeUInt32LE(data.length - 8, 4)
  data.write('WAVEfmt ', 8)
  data.writeUInt32LE(16, 16)
  data.writeUInt16LE(1, 20)
  data.writeUInt16LE(1, 22)
  data.writeUInt32LE(8000, 24)
  data.writeUInt32LE(16000, 28)
  data.writeUInt16LE(2, 32)
  data.writeUInt16LE(16, 34)
  data.write('data', 36)
  data.writeUInt32LE(data.length - 44, 40)
  for (let i = 0; i < seconds; i++) data.writeInt16LE(128 + i, 64 + i * 16000)
  return { name: 'test.wav', mimeType: 'audio/wav', buffer: data }
}

async function run() {
  const browser = await chromium.launch({ channel: 'chrome', args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream'] })
  try {
    const page = await browser.newPage({ reducedMotion: 'reduce' })
    page.setDefaultTimeout(5000)
    const errors = []
    page.on('pageerror', e => errors.push(e.message))
    await page.addInitScript(() => {
      const devices = navigator.mediaDevices
      const capture = devices.getUserMedia.bind(devices)
      window.micTracks = []
      devices.getUserMedia = async constraints => {
        const stream = await capture(constraints)
        window.micTracks.push(...stream.getAudioTracks())
        window.micStarted = performance.now()
        return stream
      }
    })
    const settings = {
      version: 0, configured: [], maxPermission: '工作区读写',
      document: { preferences: { asrAdapter: '' }, catalog: { providers: [], defaultModel: '' } },
      speechAdapters: [
        { id: 'test-a', kind: 'asr', name: '测试甲', description: '自动检测语言', maxSeconds: 2, captureSeconds: 3, secretKey: 'probe:one' },
        { id: 'test-b', kind: 'asr', name: '测试乙', description: '本地识别', maxSeconds: 7, captureSeconds: 30 },
        { id: 'test-c', kind: 'tts', name: '只读出', maxSeconds: 10, captureSeconds: 30 },
      ],
    }
    const session = { id: 's', workspaceID: 'w', title: '其他会话', sessionVersion: 1, state: 'Idle', runID: '', version: 1, verified: true }
    const marker = randomUUID()
    const site = 'http://127.0.0.1:19287'
    const uploads = []
    const answers = []
    await page.route('**/*', async route => {
      const request = route.request()
      const { origin, pathname } = new URL(request.url())
      if (origin !== site) return route.abort()
      if (['/', '/app.js', '/app.css'].includes(pathname)) {
        return route.fulfill({ path: 'dist' + (pathname === '/' ? '/index.html' : pathname) })
      }
      if (pathname !== '/api/workbench') return route.fulfill({ status: 204 })
      const q = request.postDataJSON()
      switch (q.op) {
        case 'watchState':
          assert.deepEqual(Object.keys(q).sort(), ['after', 'op'])
          assert.equal(q.after, 1)
          return route.fulfill({ contentType: 'application/x-ndjson', body: JSON.stringify({ kind: 'ready', revision: q.after }) + '\n' })
        case 'bootstrap': return route.fulfill({ json: {
          revision: 1, model: '',
          projects: [{ id: 'p', name: '测试项目', defaultWorkspaceID: 'w', version: 1 }],
          workspaces: [{ id: 'w', projectID: 'p', name: '本机', root: '/test' }],
        } })
        case 'workspaceSessions': return route.fulfill({ json: { sessions: [session] } })
        case 'botSnapshot': return route.fulfill({ json: { botMessages: [], items: [] } })
        case 'messages':
          assert.equal(q.limit, 100)
          return route.fulfill({ json: { latest: true, runID: '', state: 'Idle', version: 1, cursor: 0, session, messages: [] } })
        case 'settingsGet': return route.fulfill({ json: settings })
        case 'settingsSave':
          assert.equal(q.version, settings.version)
          assert.equal(q.document.catalog.providers.length, 0)
          assert.ok(!JSON.stringify(q.document).includes(marker))
          assert.ok(!('speechLanguage' in q.document.preferences))
          if (q.secrets) {
            assert.deepEqual(Object.keys(q.secrets), ['probe:one'])
            assert.ok(q.secrets['probe:one'] === marker || q.secrets['probe:one'] === '')
            settings.configured = q.secrets['probe:one'] ? ['probe:one'] : []
          }
          settings.version++
          settings.document = q.document
          return route.fulfill({ json: settings })
        case 'transcribe': {
          assert.deepEqual(Object.keys(q).sort(), ['action', 'adapterID', 'op', 'text'])
          assert.equal(q.adapterID, 'test-a')
          assert.equal(q.action, 'audio/wav')
          const bytes = Buffer.from(q.text, 'base64')
          assert.equal(bytes.toString('ascii', 0, 4), 'RIFF')
          assert.equal(bytes.readUInt16LE(22), 1)
          assert.equal(bytes.readUInt32LE(24), 16000)
          assert.equal(bytes.readUInt16LE(34), 16)
          assert.equal(bytes.readUInt32LE(40), bytes.length - 44)
          assert.ok(bytes.length <= 44 + 2 * 32000)
          assert.equal(bytes.readUInt32LE(4), bytes.length - 8)
          assert.equal(bytes.toString('ascii', 8, 16), 'WAVEfmt ')
          assert.ok(bytes.length > 44)
          uploads.push(bytes.subarray(44))
          const answer = answers.shift()
          if (answer === null) return route.fulfill({ status: 503, json: { error: '服务暂不可用' } })
          return route.fulfill({ json: { text: answer ?? '测试听写' } })
        }
        default: errors.push(q.op); return route.fulfill({ status: 400 })
      }
    })
    const button = name => page.getByRole('button', { name, exact: true })
    const composerBox = () => page.locator('#composer').boundingBox()
    const choose = async id => {
      await page.click('#asrAdapter')
      assert.deepEqual(await page.locator('[role=menu] [data-value]').evaluateAll(els => els.map(el => el.dataset.value)), ['', 'test-a', 'test-b'])
      await page.click(`[role=menu] [data-value="${id}"]`)
    }
    await page.goto(site + '/#workbench/probe/settings/voice')
    await choose('test-b')
    assert.equal(await page.innerText('#asrAdapter'), '测试乙')
    assert.doesNotMatch(await page.innerText('#settings-voice'), /本地识别|最长 7 秒/)
    assert.equal(await page.locator('#asrKey, [data-add=asr], #speechLanguage').count(), 0)
    await choose('test-a')
    await page.fill('#asrKey', marker)
    await button('保存密钥').click()
    await button('清除密钥').waitFor()
    assert.equal(await page.inputValue('#asrKey'), '')
    assert.equal(settings.document.preferences.asrAdapter, 'test-a')
    await page.reload()
    await button('清除密钥').waitFor()
    assert.equal(await page.innerText('#asrAdapter'), '测试甲')
    assert.doesNotMatch(await page.innerText('#settings-voice'), /自动检测语言|最长 2 秒/)
    assert.ok(await page.evaluate(key => !JSON.stringify(localStorage).includes(key) && !document.body.innerText.includes(key), marker))
    await button('返回工作台').click()
    await page.fill('#entry', '已有草稿')
    const recording = page.locator('#composer [data-voice=recording]')
    const checkVoicePosition = async () => {
      const layout = await recording.evaluate(row => {
        const form = row.closest('form')
        const style = getComputedStyle(form)
        const bottom = form.getBoundingClientRect().bottom - parseFloat(style.paddingBottom) - parseFloat(style.borderBottomWidth)
        const bounds = row.getBoundingClientRect()
        const centres = [...row.querySelectorAll('button, [data-waveform]')].map(node => {
          const rect = node.getBoundingClientRect()
          return rect.top + rect.height / 2
        })
        return { bottom, rowBottom: bounds.bottom, centres, centre: bounds.top + bounds.height / 2 }
      })
      assert.ok(Math.abs(layout.rowBottom - layout.bottom) < 1, '录音条应紧贴输入框底部内边距')
      assert.equal(layout.centres.length, 3)
      assert.ok(layout.centres.every(y => Math.abs(y - layout.centre) < 1), '取消、波形、确认应在同一行')
    }
    const start = async () => {
      const before = await composerBox()
      await page.click('#voice')
      await recording.locator('svg[data-waveform]').waitFor()
      assert.deepEqual(await composerBox(), before)
      await checkVoicePosition()
      assert.equal(await recording.innerText(), '')
      assert.equal(await recording.getByRole('button').count(), 2)
      assert.equal(await page.locator('dialog[open]').count(), 0)
      assert.equal(await page.evaluate(() => window.micTracks.filter(t => t.readyState === 'live').length), 1)
    }
    const released = () => page.waitForFunction(() => window.micTracks.every(t => t.readyState === 'ended'))
    const idle = async draft => {
      await page.locator('#voice').waitFor()
      await released()
      assert.equal(await page.inputValue('#entry'), draft)
    }
    const importAudio = async seconds => {
      const chooser = page.waitForEvent('filechooser')
      await page.click('#voice', { button: 'right' })
      const picker = await chooser
      assert.equal(await picker.element().getAttribute('id'), 'voice-file')
      await picker.setFiles(wav(seconds))
    }

    await start()
    await button('取消录音').click()
    await idle('已有草稿')
    await start()
    await page.keyboard.press('Escape')
    await idle('已有草稿')
    assert.equal(uploads.length, 0)

    // Dismissing the recorder before the system prompt resolves must release
    // any late stream without starting recording or changing the draft.
    await page.evaluate(() => {
      const devices = navigator.mediaDevices
      const capture = devices.getUserMedia
      devices.getUserMedia = async constraints => {
        devices.getUserMedia = capture
        await new Promise(resolve => { window.allowMic = resolve })
        return capture(constraints)
      }
    })
    await page.click('#voice')
    await page.waitForFunction(() => !!window.allowMic)
    await page.keyboard.press('Escape')
    await page.evaluate(() => window.allowMic())
    await page.waitForFunction(() => window.micTracks.length === 3)
    await idle('已有草稿')

    await page.locator('#entry').evaluate(input => input.setSelectionRange(1, 3))
    await start()
    // Chrome's fake microphone emits short pulses. Verify the meter responds.
    await page.waitForFunction(() => /v[1-9]/.test(document.querySelector('[data-waveform] path')?.getAttribute('d')))
    await button('停止并转写').click()
    await idle('已测试听写稿')
    assert.equal(uploads.length, 1)
    await page.waitForFunction(() => {
      const input = document.querySelector('#entry')
      return input === document.activeElement && input.selectionStart === 5 && input.selectionEnd === 5
    })

    // Crossing the adapter's request limit keeps the same live microphone.
    // Only the longer local safety deadline stops it, without uploading.
    await start()
    await page.waitForFunction(() => performance.now() - window.micStarted > 2200)
    assert.ok(await recording.isVisible())
    assert.equal(await page.evaluate(() => window.micTracks.at(-1).readyState), 'live')
    await button('转写').waitFor()
    await released()
    assert.equal(uploads.length, 1)
    answers.push('第一段', '第二段')
    await button('转写').click()
    await idle('已测试听写第一段第二段稿')
    assert.equal(uploads.length, 3)
    assert.equal(uploads[1].length, 64000)
    assert.ok(uploads[2].length > 0 && uploads[2].length < 64000)

    await page.fill('#entry', '已有草稿')
    await importAudio(3)
    await button('转写').waitFor()
    assert.equal(uploads.length, 3)
    answers.push('甲', '乙')
    await button('转写').click()
    await idle('已有草稿甲乙')
    assert.deepEqual(uploads.slice(3).map(b => b.length), [64000, 32000])
    await page.fill('#entry', '已有草稿')
    await importAudio(1)
    await button('转写').click()
    await idle('已有草稿测试听写')
    assert.equal(uploads.length, 6)

    const holdTranscript = () => page.evaluate(() => {
      delete window.returnTranscript
      const read = Response.prototype.json
      Response.prototype.json = async function () {
        const body = await read.call(this)
        if (body.text === '测试听写') {
          Response.prototype.json = read
          await new Promise(resolve => { window.returnTranscript = resolve })
        }
        return body
      }
    })
    // Even an already received response must not write into the draft after cancellation.
    await holdTranscript()
    await importAudio(1)
    await button('转写').click()
    await page.waitForFunction(() => !!window.returnTranscript)
    await page.keyboard.press('Escape')
    await idle('已有草稿测试听写')
    await page.evaluate(() => window.returnTranscript())
    await start()
    assert.equal(await page.inputValue('#entry'), '已有草稿测试听写')
    await page.evaluate(() => { window.originalTrack = window.micTracks.at(-1) })
    await page.click('#settingsButton')
    await button('返回工作台').waitFor()
    await page.keyboard.press('Escape')
    assert.equal(await page.evaluate(() => window.originalTrack.readyState), 'live')
    if (await button('返回工作台').isVisible()) await button('返回工作台').click()
    await recording.waitFor()
    assert.ok(await page.evaluate(() => window.micTracks.at(-1) === window.originalTrack && window.originalTrack.readyState === 'live'))
    await button('最小化窗口').click()
    await button('还原 QuailHarness').click()
    await recording.waitFor()
    assert.equal(await page.evaluate(() => window.originalTrack.readyState), 'live')
    await button('关闭窗口').click()
    await page.click('#confirmExit')
    await released()
    await button('重新打开 QuailHarness').click()
    await idle('已有草稿测试听写')
    assert.equal(uploads.length, 7)
    await page.click('#settingsButton')
    await page.click('[data-sec=voice]')
    await button('清除密钥').click()
    await page.getByPlaceholder('输入 API 密钥').waitFor()
    assert.deepEqual(settings.configured, [])
    // A credential offered by the host works even with no local provider in
    // the catalog. The UI never infers account eligibility from names or URLs.
    settings.speechAdapters[0].sharedProvider = '工作账号'
    settings.version++
    await page.reload()
    const source = page.getByText('使用「工作账号」的密钥', { exact: true })
    await source.waitFor()
    assert.equal(await page.locator('#asrKey').count(), 0)
    await button('返回工作台').click()
    await start()
    assert.equal(await page.locator('#entry').isVisible(), false)
    await page.keyboard.press('Escape')
    await idle('')
    await page.waitForFunction(() => document.activeElement.id === 'entry')
    const tracks = await page.evaluate(() => window.micTracks.length)
    await importAudio(1)
    assert.equal(await page.evaluate(() => window.micTracks.length), tracks)
    await button('转写').click()
    await idle('测试听写')
    assert.equal(uploads.length, 8)
    await importAudio(1)
    await page.fill('#entry', '手动修改')
    await page.press('#entry', 'Enter')
    await button('转写').click()
    await idle('手动修改测试听写')
    assert.equal(uploads.length, 9)
    await page.click('#settingsButton')
    await page.click('[data-sec=voice]')
    await button('单独设置').click()
    await page.fill('#asrKey', marker)
    await button('保存密钥').click()
    await button('清除并复用提供商密钥').click()
    await source.waitFor()
    assert.deepEqual(settings.configured, [])
    await choose('')
    await button('返回工作台').click()
    assert.equal(settings.document.preferences.asrAdapter, '')
    await page.click('#voice')
    await page.waitForSelector('#settings-voice')
    assert.equal(await page.evaluate(() => window.micTracks.length), tracks)

    // The desktop route has no browser microphone. Simulate only the local
    // host's PCM stream, including a packet split across response chunks.
    await choose('test-a')
    await page.waitForFunction(() => document.querySelector('#asrAdapter').innerText === '测试甲')
    await button('返回工作台').click()
    await page.addInitScript(() => {
      if (!location.hash.endsWith('/native')) return
      window.qhMicrophoneKey = () => document.hasFocus() && navigator.userActivation.isActive ? 'main-key' : ''
      window.captureCount = 0
      window.releaseCount = 0
      const fetch = window.fetch
      window.fetch = (url, opts) => {
        const request = JSON.parse(opts.body)
        if (request.op !== 'captureAudio') return fetch(url, opts)
        if (request.key !== 'main-key' || request.adapterID !== 'test-a') throw Error('Unexpected capture request')
        window.captureCount++
        if (window.denyMic) return Promise.resolve(Response.json({ error: 'Windows 麦克风已禁用' }, { status: 403 }))
        const packets = window.packets ?? [btoa('\u0000\u0040\u0000\u00c0'.repeat(400))]
        const frame = packets.map(pcm => JSON.stringify({ pcm }) + '\n').join('')
        const encoder = new TextEncoder()
        const body = new ReadableStream({
          start(controller) {
            controller.enqueue(encoder.encode(frame.slice(0, 12)))
            controller.enqueue(encoder.encode(frame.slice(12)))
            opts.signal.addEventListener('abort', () => {
              window.releaseCount++
              controller.error(opts.signal.reason)
            })
          },
        })
        return Promise.resolve(new Response(body, { headers: { 'Content-Type': 'application/x-ndjson' } }))
      }
    })
    settings.speechAdapters[0].captureSeconds = 30
    // hostRoute is captured when the bundle loads. Finish settings' history.back()
    // and load a new document instead of racing a same-page hash navigation.
    await page.waitForURL(url => !url.hash.includes('/settings/'))
    await page.goto(site + '/?desktop#workbench/probe/native')
    await page.waitForSelector('#voice-file', { state: 'attached' })
    assert.equal(await page.evaluate(() => window.captureCount), 0)
    for (const [width, text] of [[1098, ''], [360, '长草稿\n'.repeat(12)]]) {
      await page.setViewportSize({ width, height: 680 })
      await page.fill('#entry', text)
      const before = await composerBox()
      await page.click('#voice')
      await recording.waitFor()
      await checkVoicePosition()
      assert.deepEqual(await composerBox(), before)
      assert.equal(await page.inputValue('#entry'), text)
      assert.equal(await page.evaluate(() => window.micTracks.length), 0)
      await page.waitForFunction(() => /v[1-9]/.test(document.querySelector('[data-waveform] path')?.getAttribute('d')))
      await page.keyboard.press('Escape')
      await idle(text)
      assert.deepEqual(await composerBox(), before)
    }
    assert.equal(uploads.length, 9)
    await page.fill('#entry', '前后')
    await page.locator('#entry').evaluate(input => input.setSelectionRange(1, 1))
    await page.setViewportSize({ width: 1280, height: 720 })
    await page.click('#voice')
    await recording.waitFor()
    const otherSession = page.locator('[data-action=session][data-id=s]')
    await otherSession.click()
    await page.fill('#entry', '另一个会话的草稿')
    await page.keyboard.press('Escape')
    assert.equal(await recording.count(), 0)
    assert.deepEqual(await page.evaluate(() => [window.captureCount, window.releaseCount]), [3, 2])
    await button('录音中，返回原会话').click()
    await recording.waitFor()
    await checkVoicePosition()
    assert.equal(await page.inputValue('#entry'), '前后')
    assert.deepEqual(await page.evaluate(() => [window.captureCount, window.releaseCount]), [3, 2])
    assert.equal(uploads.length, 9)

    // Confirm in the original conversation, then switch before the response arrives.
    await holdTranscript()
    await button('停止并转写').click()
    await page.waitForFunction(() => !!window.returnTranscript)
    await otherSession.click()
    assert.equal(await page.inputValue('#entry'), '另一个会话的草稿')
    await page.fill('#entry', '保留其他会话的修改')
    await page.evaluate(() => window.returnTranscript())
    await button('语音输入').waitFor()
    assert.equal(await page.inputValue('#entry'), '保留其他会话的修改')
    assert.equal(await page.evaluate(() => document.activeElement.id), 'entry')
    await page.click('[data-action=bot]')
    await idle('前测试听写后')
    assert.equal(uploads.length, 10)
    await page.click('#voice')
    await recording.waitFor()
    await page.evaluate(() => {
      window.dispatchEvent(new Event('blur'))
      Object.defineProperty(document, 'hidden', { configurable: true, value: true })
      document.dispatchEvent(new Event('visibilitychange'))
      delete document.hidden
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await recording.waitFor()
    assert.deepEqual(await page.evaluate(() => [window.captureCount, window.releaseCount]), [4, 3])
    await button('取消录音').click()
    await idle('前测试听写后')
    assert.deepEqual(await page.evaluate(() => [window.captureCount, window.releaseCount]), [4, 4])
    // Leaving the document still releases the stream, unlike changing pages in the workbench.
    await page.click('#voice')
    await recording.waitFor()
    await page.evaluate(() => window.dispatchEvent(new PageTransitionEvent('pagehide')))
    await idle('前测试听写后')
    assert.deepEqual(await page.evaluate(() => [window.captureCount, window.releaseCount]), [5, 5])

    // PCM packets straddle both boundaries. No lost or repeated samples on a
    // retry, no partial draft, and no second capture when changing threads.
    const pcm = Buffer.alloc(5 * 32000)
    for (let i = 0; i < pcm.length; i += 2) pcm.writeUInt16LE((i / 2 + 1) % 65536, i)
    const packets = [pcm.subarray(0, 63986), pcm.subarray(63986, 128020), pcm.subarray(128020)]
    await page.evaluate(parts => { window.packets = parts }, packets.map(b => b.toString('base64')))
    await page.fill('#entry', '原草稿')
    const beforeRetry = uploads.length
    answers.push('甲', null, '乙', '丙')
    await page.click('#voice')
    await recording.waitFor()
    assert.equal(uploads.length, beforeRetry)
    await button('停止并转写').click()
    await button('重试转写').waitFor()
    assert.match(await page.innerText('[data-voice=error]'), /2\/3/)
    assert.equal(await page.inputValue('#entry'), '原草稿')
    assert.equal(uploads.length, beforeRetry + 2)
    await otherSession.click()
    await button('返回语音输入所在会话').click()
    await button('重试转写').click()
    await idle('原草稿甲乙丙')
    const sent = uploads.slice(beforeRetry)
    assert.deepEqual(sent.map(b => b.length), [64000, 64000, 64000, 32000])
    assert.ok(sent[1].equals(sent[2]))
    assert.ok(Buffer.concat([sent[0], sent[2], sent[3]]).equals(pcm))
    assert.deepEqual(await page.evaluate(() => [window.captureCount, window.releaseCount]), [6, 6])

    // An exact multiple has no extra tail. Cancel while the second segment
    // is pending and ensure the third is never submitted.
    await page.fill('#entry', '')
    await importAudio(4)
    answers.push('甲', '乙')
    await button('转写').click()
    await idle('甲乙')
    assert.deepEqual(uploads.slice(beforeRetry + 4).map(b => b.length), [64000, 64000])
    const beforeCancel = uploads.length
    await holdTranscript()
    answers.push('首段', '测试听写')
    await page.click('#voice')
    await button('停止并转写').click()
    await page.waitForFunction(() => !!window.returnTranscript)
    assert.match(await page.innerText('[data-voice=transcribing]'), /2\/3/)
    assert.equal(await page.inputValue('#entry'), '甲乙')
    await button('取消转写').click()
    await page.evaluate(() => window.returnTranscript())
    await idle('甲乙')
    await page.evaluate(() => { window.denyMic = true })
    await page.click('#voice')
    await page.getByText('Windows 麦克风已禁用').waitFor()
    await page.keyboard.press('Escape')
    await page.evaluate(() => { delete window.qhMicrophoneKey })
    await page.click('#voice')
    await page.getByText('请在主窗口点击麦克风重试').waitFor()
    assert.equal(await page.evaluate(() => window.micTracks.length), 0)
    assert.equal(uploads.length, beforeCancel + 2)
    assert.deepEqual(answers, [])
    assert.deepEqual(errors, [])
    console.log('语音输入通过，覆盖底部对齐、切换会话和设置、持续录音、分段边界、逐段重试、取消与草稿回填')
  } finally {
    await browser.close()
  }
}
run().catch(e => { console.error(e); process.exitCode = 1 })
