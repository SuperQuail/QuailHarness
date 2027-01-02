// npm run build && node tests/ssh-workbench.cjs
// Independent loopback host. Never use an installed client, agent, or SSH config.
const assert = require('node:assert/strict')
const { createServer } = require('node:http')
const { readFileSync } = require('node:fs')
const { chromium } = require('playwright-core')

async function sshWorkbench(browser) {
  const errors = [], calls = []
  let enabled = false, configurable = true, revision = 1, watch, remote, diagnostic, approval = false
  let allowed = [], staleAccess = false, unavailableSend = false, resolvePending = false
  let configVersion = 0, grantRevision = 0, omitAccessField = ''
  let emptyTarget = false, accessOffline = false, delayedList
  let hosts = [], installation, delayedReconnect, stallInstall
  const direct = 'Dev@server.example:2222', fingerprint = 'SHA256:' + 'A'.repeat(43)
  let verified = false, keyAuth = false
  const count = op => calls.filter(c => c.op === op).length
  const last = op => calls.findLast(c => c.op === op)
  const row = { id: 's', workspaceID: 'w', title: '远端会话', model: 'offline', modelID: 'm', verified: true,
    version: 1, sessionVersion: 1, permission: '工作区读写', state: 'Idle', runID: '' }
  const settings = { version: 1, configured: ['p'], maxPermission: '工作区读写', model: 'offline', projects: [], document: {
    preferences: { fontSize: 14, sendKey: 'Enter', permission: '工作区读写', mode: '独立会话', roles: [], memory: false },
    catalog: { providers: [{ id: 'p', name: 'test', protocol: 'compatible', enabled: true, url: '', models: [
      { id: 'm', request: 'offline', name: 'offline', kind: 'chat', enabled: true, context: 32000, tools: true },
    ] }], defaultModel: 'm' }, appearance: { mode: 'light', density: 'standard', accent: '#3756b9', radius: 6 }, memories: [], channels: {},
  } }
  const workspaceChange = { kind: 'workspace.updated', projectID: 'p1', workspaceID: 'w' }
  const sessionReads = () => ['workspaceSessions', 'messages', 'approvalInfo'].map(count)
  function update(patch, changes = [workspaceChange]) {
    Object.assign(remote, patch)
    assert.ok(watch && !watch.destroyed)
    watch.write(changes.map(change => JSON.stringify({ ...change, revision: ++revision }) + '\n').join(''))
  }
  const access = () => ({ sshEpoch: remote.sshEpoch, configVersion, grantRevision,
    routes: ['a', 'b'].map(id => ({ id, label: `模型目标 ${id}`, allowed: allowed.includes(id) })) })
  async function handle(q, res) {
    calls.push(q.login ? { op: q.op } : q)
    switch (q.op) {
      case 'settingsGet': return settings
      case 'bootstrap': return { revision, model: 'offline', sshEnabled: enabled, sshConfigurable: configurable, sshBundled: true,
        projects: remote ? [{ id: 'p1', defaultWorkspaceID: 'w', name: '项目一', version: 1 }] : [], workspaces: remote ? [remote] : [] }
      case 'watchState':
        watch = res
        res.setHeader('Content-Type', 'application/x-ndjson')
        res.write(JSON.stringify({ kind: 'ready', revision }) + '\n')
        return
      case 'botSnapshot': return remote ? {
        items: [{ id: 'i', workspaceID: 'w', sessionID: 'bot-session', owner: 'user', title: '远端派发', state: 'Idle', version: 1, runID: 'bot-task' }],
        botMessages: [{ role: 'assistant', text: '已有工作', itemIDs: ['i'] }],
      } : { items: [], botMessages: [] }
      case 'workspaceSessions':
        assert.equal(remote.sshState, 'ready', 'session list read while unavailable')
        if (delayedList) {
          const gate = delayedList
          delayedList = undefined
          await gate
          return { sessions: [{ ...row, title: '旧连接的迟到响应' }] }
        }
        return emptyTarget ? { sessions: [], total: 0 } : { sessions: [row], total: 1 }
      case 'messages':
        assert.equal(remote.sshState, 'ready', 'history probe while unavailable')
        return { ...row, latest: true, cursor: 0, session: row, messages: [{lineID: 'line-1', role:'user', text:'已有内容'}], activity: [], ...(approval ? { approvalID: 'approval-1' } : {}) }
      case 'approvalInfo': return { purpose: '允许远端写入', version: 1 }
      case 'searchSessions': return { sessions: [] }
      case 'sshEnable':
        assert.ok(configurable)
        assert.ok(['confirm','disable'].includes(q.decision))
        enabled = q.decision === 'confirm'
        if (remote && !enabled) Object.assign(remote, { sshState: 'unconnected', sshStop: 'unknown' })
        return { sshEnabled: enabled, sshStop: enabled ? 'none' : 'unknown' }
      case 'sshHosts': assert.ok(enabled); return { hosts: await hosts }
      case 'sshLogin': {
        assert.equal(q.decision, 'confirm')
        assert.ok(enabled)
        const { password: secret, fingerprint: pin, ...address } = q.login
        if (q.workspaceID) {
          assert.equal(q.workspaceID, 'w')
          assert.deepEqual(address, {})
        } else assert.deepEqual(address, { host: 'server.example', port: 2222, username: 'Dev' })
        if (!verified && !pin) {
          assert.equal(secret, undefined)
          return { host: direct, algorithm: 'ssh-ed25519', fingerprint }
        }
        if (!verified) assert.equal(pin, fingerprint)
        if (keyAuth) assert.equal(secret, undefined)
        else if (secret === undefined) { res.statusCode = 428; return { error: 'SSH 需要密码' } }
        else if (secret !== ' test value ') { res.statusCode = 403; return { error: 'SSH 登录失败 internal-ref' } }
        verified = true
        return { host: direct, sshLoginID: q.workspaceID ? 'retry' : 'once', expiresIn: 300 }
      }
      case 'sshLogout': assert.equal(q.sshLoginID, 'once'); return {}
      case 'sshInstall': {
        assert.deepEqual(q, { op:'sshInstall', token: 'once-only', decision: q.decision })
        assert.ok(installation)
        const { host, root, permission } = installation
        installation = undefined
        if (q.decision === 'cancel') return {}
        assert.equal(q.decision, 'confirm')
        if (stallInstall) {
          res.once('close', stallInstall.closed)
          stallInstall.started()
          return
        }
        remote = { id: 'w', projectID: 'p1', version: 1, name: 'alpha', host, root, nodeID: 'ssh:trusted',
          sshState: 'ready', sshEpoch: 1, sshAccess: permission, sshInFlight: 0, sshStop: 'none', sshSandbox: true }
        return { id: 'w', workspaceID: 'w', projectID: 'p1' }
      }
      case 'open':
        if (q.host === direct) assert.deepEqual(q, { op: 'open', root: '/srv/alpha', host: direct, sshLoginID: 'once', permission: 'read', decision: 'confirm' })
        else {
          const { login, ...fields } = q
          assert.deepEqual(fields, { op: 'open', root: '/srv/alpha', host: 'trusted', permission: emptyTarget ? 'read' : 'write', decision: 'confirm',
            ...(!emptyTarget && !diagnostic ? {manualRunner:true} : {}) })
          if (emptyTarget && !login) { res.statusCode = 428; return { error: 'SSH 需要密码' } }
          if (emptyTarget) assert.equal(login.password, ' test value ')
          else assert.equal(login, undefined)
        }
        if (diagnostic) { res.statusCode = 400; return { error: diagnostic } }
        if (emptyTarget) {
          assert.equal(installation, undefined)
          installation = { host: q.host, root: q.root, permission: q.permission }
          return { runnerInstall: { token:'once-only', host:q.host, root:q.root, arch:q.host === direct ? 'amd64' : 'arm64' } }
        }
        remote = { id: 'w', projectID: 'p1', version: 1, name: 'alpha', host: q.host, root: q.root, nodeID: 'ssh:trusted',
          sshState: 'ready', sshEpoch: 1, sshAccess: q.permission, sshInFlight: 0, sshStop: 'none', sshSandbox: true }
        return { id: 'w', workspaceID: 'w', projectID: 'p1' }
      case 'sshAccess': {
        assert.deepEqual(q, { op: 'sshAccess', workspaceID: 'w' })
        if (accessOffline) { res.statusCode=503; return { error:'SSH 连接中断' } }
        const current = access()
        if (staleAccess) current.sshEpoch--
        if (omitAccessField) delete current[omitAccessField]
        return current
      }
      case 'sshReconcile':
        assert.deepEqual(q, { op: 'sshReconcile', workspaceID: 'w', version: remote.sshEpoch })
        assert.equal(remote.sshInFlight, 0, 'reconcile refused during an active RPC')
        if (resolvePending) Object.assign(remote, { sshState: 'ready' })
        return { sshState: remote.sshState }
      case 'compact':
      case 'send':
      case 'create':
        assert.equal(q.workspaceID, 'w')
        assert.deepEqual(allowed, [])
        if (q.op === 'send' && unavailableSend) {
          Object.assign(remote, {sshState:'pending',sshInFlight:0})
          res.statusCode = 409
          return { error: '操作结果待核对，请先检查原操作，勿重复发送' }
        }
        res.statusCode = 403
        return { error: '请为该 SSH 工作区授权当前模型目标' }
      case 'inspect':
        assert.equal(q.action, 'snapshots')
        return { items: [], writable: true }
      case 'sshAuthorize':
        if (q.version !== remote.sshEpoch || q.configVersion !== configVersion || q.grantRevision !== grantRevision) {
          res.statusCode = 409
          return { error: '授权版本冲突' }
        }
        assert.deepEqual(q, { op: 'sshAuthorize', workspaceID: 'w', version: remote.sshEpoch, configVersion, grantRevision, routeIDs: q.routeIDs, decision: 'confirm' })
        allowed = q.routeIDs
        grantRevision += 3 // The UI must use the reply, never guess the next revision.
        return access()
      case 'sshOperations':
        assert.deepEqual(q, { op: 'sshOperations', workspaceID: 'w' })
        assert.ok(['ready','pending'].includes(remote.sshState))
        if (count('sshOperations') <= 2) return { operations: [
          { id:'other-start', kind:'start', jobID:'other', state:'Exited', exitCode: 28 + count('sshOperations') },
          { id:'j-stop', kind:'stop', jobID:'j', state:'StopRequested' },
          { id:'j-start', kind:'start', jobID:'j', state:count('sshOperations') === 1 ? 'StopRequested' : 'Unknown' },
        ] }
        return { operations: [{ id:'a2', kind:'start', jobID:'other', state:'Running' }, { kind: 'input', id: 'a0', state: 'Unknown', jobID: 'j', process_ref: 'internal-ref' },
          { id: 'a1', kind: 'start', jobID: 'j', state: 'Exited', exitCode: 7 }] }
      case 'disconnect':
        assert.deepEqual(q, { op: 'disconnect', workspaceID: 'w' })
        Object.assign(remote, { sshState: 'disconnected', sshStop: count('disconnect') === 1 ? 'unknown' : 'confirmed', sshInFlight: 0 })
        return { sshStop: remote.sshStop }
      case 'reconnect': {
        const pending = count('reconnect') === 2
        assert.deepEqual(q, { op: 'reconnect', workspaceID: 'w', decision: 'confirm', permission: pending ? 'write' : 'read',
          ...(remote.host === direct ? { sshLoginID: 'retry', manualRunner: true } : {}) })
        if (delayedReconnect) {
          const mode = delayedReconnect
          update({ sshState:'connecting', sshEpoch:remote.sshEpoch+1, sshStop:'none' })
          if (mode === 'cancel') {
            await new Promise(resolve => res.once('close', resolve))
            update({ sshState:'disconnected' })
            return
          }
          await mode
          update({ sshState:'disconnected' })
          res.statusCode = 502
          return { error:'qh-runner 启动失败，请检查远端架构和执行权限 stderr: internal-ref' }
        }
        allowed = []
        Object.assign(remote, { sshState: pending ? 'pending' : 'ready', sshAccess: q.permission, sshEpoch: remote.sshEpoch+1,
          sshSandbox: pending, sshStop: 'none', sshInFlight: pending ? 1 : 0 })
        return { id: 'w' }
      }
      case 'terminal':
        assert.equal(q.workspaceID,'w')
        assert.equal(remote.sshAccess,'write')
        if(q.action==='output') {
          assert.equal(q.jobID,'j')
          return {jobID:'j',state:'Unknown',text:'pending output'}
        }
        assert.ok(q.key)
        if (q.action==='stop') {
          assert.equal(q.jobID,'j')
          return {jobID:'j',state:'StopRequested',text:''}
        }
        if (q.action === 'start') return { jobID: 'j', state: 'Running', text: 'start ok', shell: 'sh' }
        assert.equal(q.action,'input')
        res.statusCode = 409
        return { error: '结果未知' }
      default: throw Error('Unexpected request ' + q.op)
    }
  }
  const server = createServer(async (req,res) => {
    try {
      if (req.url !== '/api/workbench') {
        const mime = { '/': 'text/html', '/app.js': 'text/javascript', '/app.css': 'text/css' }[req.url]
        if (!mime) { res.statusCode = 404; res.end(); return }
        res.setHeader('Content-Type', mime)
        res.end(readFileSync('dist' + (req.url === '/' ? '/index.html' : req.url)))
        return
      }
      let body = ''
      req.setEncoding('utf8')
      for await (const chunk of req) body += chunk
      res.setHeader('Content-Type','application/json')
      const result = await handle(JSON.parse(body),res)
      if (result !== undefined) res.end(JSON.stringify(result))
    } catch (err) { errors.push(err); res.statusCode = 400; res.end(JSON.stringify({error:'模拟请求失败'})) }
  })
  await new Promise(resolve => server.listen(0,'127.0.0.1',resolve))
  const page = await browser.newPage({viewport:{width:1250,height:800}})
  const base = `http://127.0.0.1:${server.address().port}`
  page.on('pageerror', e => errors.push(e))
  await page.route('**/*',route=>route.request().url().startsWith(base+'/')?route.continue():route.abort())
  page.setDefaultTimeout(5000)
  const button = name => page.getByRole('button',{name,exact:true})
  const click = name => button(name).click()
  const see = text => page.getByText(text,{exact:false}).first().waitFor()
  const menu = async value => {
    await page.locator('[data-action=openProject]').click()
    return page.locator(`[role=menu] [data-value=${value}]`)
  }
  const status = page.locator('[data-action=sshTarget]').first()
  const state = text => status.filter({hasText:text}).waitFor()
  const dialog = page.getByRole('dialog')
  const sshLayout = () => dialog.evaluate(el => ({
    height: el.offsetHeight, top: el.offsetTop, actions: el.querySelector('button[type=submit]').offsetTop,
  }))
  const aliasLayout = () => dialog.evaluate(el => ['#host', '#root', '[name=ssh-permission]', 'button[type=submit]'].map(selector => {
    const { x, y, width, height } = el.querySelector(selector).getBoundingClientRect()
    return [x, y, width, height]
  }))
  async function switchToOpenSSH(aliases) {
    await dialog.evaluate(el => Promise.all(el.getAnimations().map(animation => animation.finished)))
    // Hold the response so the first render cannot be skipped on a fast machine.
    let release
    hosts = new Promise(resolve => { release = resolve })
    await click('OpenSSH')
    const loading = dialog.getByRole('status')
    await loading.waitFor({state:'attached'})
    const pending = await aliasLayout()
    await page.locator('#host').fill('manual')
    release(aliases)
    await loading.waitFor({state:'detached'})
    assert.deepEqual(await aliasLayout(), pending, 'host discovery must not move or resize the form fields')
    assert.equal(await page.locator('#host').inputValue(), 'manual')
  }
  const openTools = async()=>{
    await click('更多页面')
    await page.getByRole('menuitem',{name:'打开工作区',exact:true}).click()
  }
  try {
    await page.goto(base+'/#workbench/test')
    await page.locator('#composer[aria-busy=false]').waitFor()
    const source = await menu('ssh')
    assert.equal(await source.isEnabled(),true,'first use must allow explicit consent')
    assert.deepEqual(await page.getByRole('menuitem').evaluateAll(items => items.map(item => item.dataset.value)), ['local', 'ssh'])
    await source.click()
    await button('确认启用').waitFor()
    assert.equal(count('sshHosts')+count('open')+count('sshEnable'),0)
    await click('取消')
    await (await menu('ssh')).click()
    await click('确认启用')
    await button('登录').waitFor()
    const directLayout = await sshLayout()
    const address = page.locator('#sshAddress'), port = page.locator('#sshPort'), secret = page.locator('#sshPassword')
    assert.equal(await port.inputValue(), '22')
    const prompt = page.getByRole('dialog',{name:'输入 SSH 密码'})
    assert.equal(await secret.count(), 0)
    assert.equal(await page.locator('#root').count(), 0)
    assert.ok(await button('登录').isDisabled())
    assert.equal(count('sshHosts') + count('sshLogin'), 0)
    await page.locator('#sshUsername').fill('Dev')
    for (const bad of ['user@host', '-option', 'ssh://host', 'host:22', '192.168.0.999', '::bad::ip']) {
      await address.fill(bad); assert.ok(await button('登录').isDisabled(), bad)
    }
    await address.fill('2001:db8::1'); assert.ok(await button('登录').isEnabled())
    await address.fill('server.example')
    for (const bad of ['0', '65536', '-1', '2.2']) {
      await port.fill(bad); assert.ok(await button('登录').isDisabled(), bad)
    }
    await port.fill('2222')
    await click('登录'); await see(fingerprint); await see('ssh-ed25519')
    assert.equal(count('open'), 0)
    assert.equal(await secret.count(), 0)
    await click('信任并登录'); await prompt.getByText(direct).waitFor()
    assert.equal(await secret.getAttribute('type'), 'pass' + 'word')
    assert.ok(await secret.evaluate(el => el === document.activeElement))
    assert.ok(await button('确认登录').isDisabled())
    await secret.fill(' test value '); await secret.press('Enter'); await see('已登录 ' + direct)
    assert.equal(await secret.count(), 0)
    assert.ok(await page.getByLabel('只读',{exact:true}).isChecked())
    await click('切换账号'); await address.waitFor()
    assert.equal(await address.inputValue(), 'server.example')
    await click('登录'); await secret.fill('cancelled'); await page.keyboard.press('Escape')
    await prompt.waitFor({state:'hidden'})
    assert.equal(count('sshLogin'),4, 'cancel must not resend')
    await click('登录'); assert.equal(await secret.inputValue(), '')
    await secret.fill('wrong'); await click('确认登录'); await see('SSH 登录失败')
    assert.equal(await secret.count(), 0)
    assert.doesNotMatch(await dialog.innerText(), /internal-ref/)
    assert.equal(count('sshLogout'), 1)
    assert.equal(count('open'), 0)
    await switchToOpenSSH(['trusted', 'other', '-oBad'])
    await page.locator('#sshHosts').waitFor()
    assert.deepEqual(await sshLayout(), directLayout, 'OpenSSH with configured hosts')
    assert.equal(count('sshEnable'),1)
    assert.equal(last('sshEnable').decision,'confirm')
    assert.equal(count('sshHosts'),1)
    const alias=page.locator('#host'), root=page.locator('#root')
    await root.fill('/srv/alpha')
    for(const text of ['-bad','user@host','a b','a'.repeat(253)]){
      await alias.fill(text);assert.ok(await button('连接').isDisabled(),text)
    }
    await alias.fill('a'.repeat(252));assert.ok(await button('连接').isEnabled())
    await page.locator('#sshHosts').click()
    assert.equal(await page.locator('[role=menu] [data-value="-oBad"]').count(),0)
    await page.getByRole('menu').getByRole('searchbox').fill('trust')
    assert.equal(await page.locator('[role=menu] [data-value=other]').count(),0)
    await page.locator('[role=menu] [data-value=trusted]').click()
    assert.equal(await alias.inputValue(), 'trusted')
    assert.deepEqual(await sshLayout(), directLayout, 'OpenSSH with a selected host')
    for(const text of ['/','relative','C:\\path','/a\\b','/a//b','/a/./b','/a/../b','/a/.git/config','/a/.agents/worktrees/b','/a/.GiT','/a/.Agents/WorkTrees/name','/a/','/a\u007fb','/'+ '远'.repeat(1366)]){
      await root.fill(text);assert.ok(await button('连接').isDisabled(),text.slice(0,30))
    }
    await root.fill('/'+'远'.repeat(1365))
    assert.ok(await button('连接').isEnabled(), '4096 bytes must be valid')
    await root.fill('/srv/alpha')
    assert.ok(await page.getByLabel('只读',{exact:true}).isChecked())
    await page.getByLabel('读写',{exact:true}).check()
    diagnostic='qh-runner 服务不可用 stderr: internal-ref /secret/path'
    await click('连接')
    await page.getByRole('link',{name:'部署指引'}).click()
    await see('serve --root')
    assert.doesNotMatch(await dialog.innerText(),/internal-ref|secret\/path/)
    assert.equal(count('open'),1)
    diagnostic='SSH 主机密钥校验失败 internal-ref'
    await click('连接');await dialog.locator('[role=alert]').filter({hasText:'主机密钥校验失败'}).waitFor()
    assert.doesNotMatch(await dialog.innerText(),/internal-ref/)
    assert.equal(count('open'),2)
    const stages = [
      ['无法启动 OpenSSH','无法启动 OpenSSH'], ['SSH 主机解析失败','无法解析主机'], ['SSH 连接被拒绝','连接被拒绝'],
      ['SSH 连接超时','连接超时'], ['SSH 认证失败','认证失败'], ['请按部署说明检查 qh-runner bridge、服务状态和协议版本','qh-runner bridge'],
      ['请检查远端目录授权和 qh-runner 允许的根目录','允许的根目录'], ['SSH 目标身份、仓库或协议不一致','目标身份冲突'],
      ['远端命令需要沙箱，请安装并启用 bwrap 后重新连接','沙箱不可用'], ['操作结果待核对','请核对原操作'],
      ['qh-runner 校验失败，未替换远端程序','校验失败'], ['内置 qh-runner 仅支持 Linux x64 和 ARM64','仅支持 Linux x64 和 ARM64'],
    ]
    for (const [message,expected] of stages) {
      diagnostic=message+' stderr: internal-ref /secret/path'
      const before=count('open')
      await click('连接')
      await dialog.locator('[role=alert]').filter({hasText:expected}).waitFor()
      assert.doesNotMatch(await dialog.innerText(),/internal-ref|secret\/path/)
      assert.equal(count('open'),before+1)
    }
    const attempts=stages.length+3
    diagnostic=undefined
    const manual = page.getByLabel('使用手动部署的 Runner',{exact:true})
    assert.ok(!await manual.isChecked())
    await manual.check()
    await click('连接')
    await state('可用')
    await page.locator('#title').filter({hasText:'远端会话'}).waitFor()
    assert.equal(count('open'),attempts)
    assert.equal(count('sshAuthorize'),0)
    assert.equal(count('reconnect'),0)
    await page.locator('#composer[aria-busy=false]').waitFor()
    assert.ok(await page.locator('#model').isDisabled())
    assert.ok(await page.locator('#rights').isDisabled())
    const entry = page.locator('#entry')
    await entry.fill('未授权时保留此草稿')
    await entry.press('Control+Enter')
    await see('请为该 SSH 工作区授权当前模型目标')
    await see('SSH trusted · /srv/alpha')
    assert.equal(count('send'),1)
    await page.keyboard.press('Escape')
    assert.equal(await entry.inputValue(),'未授权时保留此草稿')
    await page.locator('#usage').click()
    await page.locator('#compress').click()
    await dialog.filter({hasText:'请为该 SSH 工作区授权当前模型目标'}).waitFor()
    assert.equal(count('compact'),1)
    await page.keyboard.press('Escape')
    await page.locator('[data-action=project]').first().hover()
    await page.locator('[data-action=newSession]').click()
    await see('请为该 SSH 工作区授权当前模型目标')
    await page.keyboard.press('Escape')
    assert.equal(count('create'),1)
    await status.click();await see('SSH trusted · /srv/alpha')
    staleAccess=true
    await click('模型授权')
    await dialog.locator('[role=alert]').waitFor()
    assert.equal(await button('保存授权').count(),0)
    staleAccess=false
    await click('模型授权')
    const route = id => page.getByLabel('模型目标 ' + id)
    const decide = async (name, routeIDs, versions, status = 200) => {
      const reads = count('sshAccess'), writes = count('sshAuthorize')
      const [response] = await Promise.all([
        page.waitForResponse(r => r.request().postDataJSON()?.op === 'sshAuthorize'), click(name),
      ])
      assert.deepEqual(last('sshAuthorize'), { op:'sshAuthorize', workspaceID:'w', decision:'confirm',
        version:versions[0], configVersion:versions[1], grantRevision:versions[2], routeIDs })
      assert.equal(response.status(), status)
      await dialog.getByRole('status').filter({hasText:status === 409 ? '已重新读取' : '已更新授权'}).waitFor()
      assert.equal(count('sshAccess'), reads + (status === 409 ? 1 : 0))
      assert.equal(count('sshAuthorize'), writes + 1)
      for (const id of ['a','b']) assert.equal(await route(id).isChecked(), allowed.includes(id))
    }
    await route('b').check();await decide('保存授权',['b'],[1,0,0])
    await decide('撤销全部',[],[1,0,3])
    await route('b').check();await decide('保存授权',['b'],[1,0,6])
    // A different page revoked this grant without changing SSH epochs.
    allowed=[];grantRevision++;update({})
    await decide('保存授权',['b'],[1,0,9],409)
    assert.deepEqual(allowed,[])
    // Changing only the settings version also invalidates the open form.
    await route('a').check();configVersion=17
    await decide('保存授权',['a'],[1,0,10],409)
    assert.deepEqual(allowed,[])
    await route('a').check();await decide('保存授权',['a'],[1,17,10])
    await decide('撤销全部',[],[1,17,13])
    assert.deepEqual(allowed,[])
    for (const field of ['grantRevision','configVersion','sshEpoch']) {
      omitAccessField=field
      const [reply] = await Promise.all([page.waitForResponse(r=>r.request().postDataJSON()?.op==='sshAccess'),click('模型授权')])
      await reply.finished()
      await dialog.getByRole('alert').waitFor()
      assert.equal(await button('保存授权').count(),0)
      assert.equal(await button('撤销全部').count(),0)
    }
    omitAccessField=''
    assert.equal(count('sshAuthorize'),7)
    // Never leave the old selection actionable when a conflict read fails.
    await click('模型授权');await route('b').check()
    accessOffline=true;grantRevision++
    await click('保存授权');await dialog.getByRole('alert').waitFor()
    assert.equal(await button('保存授权').count(),0)
    assert.equal(await button('撤销全部').count(),0)
    assert.equal(count('sshAuthorize'),8)
    assert.deepEqual(allowed,[])
    accessOffline=false
    await click('模型授权');await route('a').check()
    const beforeEpochReads = count('sshAccess')
    // Simulate a new handshake just before an old page submits its form.
    remote.sshEpoch++
    const [refreshAccess] = await Promise.all([
      page.waitForResponse(r=>r.request().postDataJSON()?.op==='sshAccess'),click('保存授权'),
    ])
    await refreshAccess.finished()
    await button('保存授权').waitFor({state:'hidden'})
    assert.equal(last('sshAuthorize').version,remote.sshEpoch-1)
    assert.equal(count('sshAccess'),beforeEpochReads+1)
    assert.equal(count('sshAuthorize'),9)
    assert.deepEqual(allowed,[])
    await click('模型授权');await route('a').waitFor()
    assert.equal(await route('a').isChecked(),false)
    await page.keyboard.press('Escape')
    await page.locator('#composer[aria-busy=false]').waitFor()
    await openTools();await page.getByLabel('终端输入').fill('pwd');await click('执行');await see('start ok')
    await page.getByLabel('终端输入').fill('x');await click('输入');await see('结果未知')
    update({sshState:'pending',sshInFlight:2,sshStop:'none'})
    await state('待核对');await see('在途 2')
    assert.equal(await dialog.locator('button:enabled').filter({hasText:/^(执行|输入)$/}).count(),0)
    assert.equal(await dialog.getByLabel('终端输入').count(),0)
    assert.equal(await button('输出').count(),1)
    assert.equal(await button('停止终端').count(),1)
    assert.equal(await button('核对结果').isEnabled(),false,'in-flight calls must drain before reconciliation')
    assert.equal(count('sshReconcile'),0)
    update({sshInFlight:0})
    await dialog.getByText('在途 2').waitFor({state:'hidden'})
    await click('输出');await see('pending output')
    assert.match(await dialog.locator('strong').innerText(),/结果未知/)
    await click('停止终端');await see('停止未确认')
    for (const exit of [29,30]) {
      await click('查看操作');await see('退出码 '+exit)
      assert.match(await dialog.locator('strong').innerText(),/停止未确认|结果未知/)
      assert.doesNotMatch(await dialog.locator('strong').innerText(),/已退出/)
    }
    await click('查看操作');await see('退出码 7')
    assert.match(await dialog.locator('strong').innerText(),/已退出/, 'exit receipt must replace the pending stop of this job')
    assert.equal(await dialog.getByText('已确认停止').count(),0)
    await click('核对结果')
    await dialog.getByRole('status').filter({hasText:'仍有待核对的操作'}).waitFor()
    assert.equal(count('sshReconcile'),1)
    assert.equal(count('reconnect'),0)
    assert.equal(count('open'),attempts)
    assert.equal(count('send'),1)
    assert.equal(count('create'),1)
    assert.doesNotMatch(await dialog.innerText(),/internal-ref/)
    assert.equal(count('terminal'),4)
    await page.keyboard.press('Escape')
    await page.locator('#composer[aria-busy=true]').waitFor()
    assert.ok(await page.locator('[data-action=newSession]').isDisabled())
    approval=true
    update({sshState:'ready',sshInFlight:0,sshStop:'none'})
    await state('可用');await see('允许远端写入')
    assert.ok(await button('允许一次').isEnabled())
    assert.equal(count('approvalInfo'),1)
    // The run monitor and the connection can notify the same window in one batch.
    const beforeStop = sessionReads()
    update({sshState:'pending',sshStop:'requested',unavailable:true}, [
      workspaceChange, {kind:'run.changed',workspaceID:'w',sessionID:'s'},
    ])
    await state('待核对');await see('停止未确认')
    await page.locator('section[aria-label=待审批]').waitFor({state:'hidden'})
    assert.deepEqual(sessionReads(),beforeStop,'revoked session read before status refresh')
    assert.equal(count('approval'),0)
    await status.click()
    await dialog.getByText('已请求停止，停止未确认').waitFor()
    assert.equal(await dialog.locator('button:enabled').filter({hasText:/^(核对结果|重连 SSH|查看操作|断开 SSH|输出|停止终端)$/}).count(),0)
    await page.keyboard.press('Escape')
    approval=false
    update({sshState:'ready',sshStop:'none',unavailable:undefined})
    await state('可用'); await page.locator('#composer[aria-busy=false]').waitFor()
    unavailableSend=true
    await entry.fill('待核对时保留此草稿')
    await entry.press('Control+Enter')
    await state('待核对')
    assert.equal(count('send'),2)
    assert.equal(await entry.inputValue(),'待核对时保留此草稿')
    await status.click()
    resolvePending=true
    await click('核对结果');await state('可用')
    assert.equal(await dialog.getByText('已确认停止').count(),0)
    await page.keyboard.press('Escape')
    await page.locator('#composer[aria-busy=false]').waitFor()
    assert.equal(count('sshReconcile'),2)
    assert.equal(count('reconnect'),0)
    assert.equal(await entry.inputValue(),'待核对时保留此草稿')
    assert.equal(count('send'),2)
    // When the target stays ready, the coalesced session change must still arrive.
    const refreshed = page.waitForResponse(r => r.request().postDataJSON()?.op === 'messages')
    update({sshStop:'unknown',unavailable:undefined}, [{kind:'session.updated',workspaceID:'w',sessionID:'s'},workspaceChange])
    await (await refreshed).finished()
    const beforeOffline = sessionReads()
    for(const [sshState,label] of [['disconnected','已断开'],['conflict','身份冲突'],['unconnected','未连接'],['connecting','连接中']]){
      update({sshState}, [{kind:'session.updated',workspaceID:'w',sessionID:'s'},{kind:'workspace.updated'}]);await state(label)
      assert.deepEqual(sessionReads(),beforeOffline,'global invalidation read an offline session')
      assert.equal(count('reconnect'),0)
      assert.equal(count('terminal'),4)
    }
    update({sshState:'disconnected'});await state('已断开')
    // Reconnect via the unavailable session banner. The rail path is below,
    // the workspace tools path is covered independently by hosted-workbench.
    await click('SSH 连接');await click('重连 SSH')
    await page.getByLabel('只读',{exact:true}).check();await click('确认重连')
    await state('可用')
    assert.equal(await dialog.getByText('已确认停止').count(),0)
    assert.equal(count('reconnect'),1)
    await page.keyboard.press('Escape')
    await page.locator('#composer[aria-busy=false]').waitFor()
    await openTools();await see('沙箱不可用')
    await click('快照');await dialog.getByText('只读',{exact:true}).waitFor()
    assert.equal(await button('保存快照').count(),0)
    await click('查看操作');await see('退出码 7')
    assert.equal(await button('停止终端').count(),0)
    assert.equal(await button('输出').count(),0)
    assert.equal(await page.getByLabel('终端输入').count(),0)
    await page.setViewportSize({width:420,height:680})
    assert.ok(await dialog.evaluate(node=>node.scrollWidth<=node.clientWidth && node.getBoundingClientRect().right<=window.innerWidth))
    await page.setViewportSize({width:1250,height:800})
    await click('断开 SSH');await click('取消')
    assert.equal(count('disconnect'),0)
    await click('断开 SSH');await click('确认断开');await state('已断开');await see('停止未确认')
    await page.keyboard.press('Escape')
    await page.locator('#titlebar [data-action=bot]').click()
    await page.reload();await state('已断开')
    await page.locator('.dispatchLink').waitFor()
    assert.ok(await page.locator('.dispatchLink').isDisabled())
    assert.equal(count('reconnect'),1);assert.equal(count('sshHosts'),1);assert.equal(count('open'),attempts)
    assert.equal(count('terminal'),4);assert.equal(count('sshAuthorize'),9)
    // A reconnect can restore the transport without settling original receipts.
    const historyReads = count('messages')
    const listReads = count('workspaceSessions')
    await status.click();await click('重连 SSH');await click('取消')
    assert.equal(count('reconnect'),1)
    await click('重连 SSH');await page.getByLabel('读写',{exact:true}).check();await click('确认重连')
    await state('待核对');await see('在途 1');await see('结果未知')
    assert.equal(await button('核对结果').isEnabled(),false)
    remote.sshInFlight=0 // A read can finish without another workspace.updated.
    await dialog.getByRole('button',{name:'刷新状态',exact:true}).click()
    await dialog.getByText('在途 1').waitFor({state:'hidden'})
    assert.equal(count('reconnect'),2)
    assert.equal(count('sshReconcile'),2)
    assert.ok(await page.locator('[data-action=newSession]').isDisabled())
    assert.ok(await page.locator('.dispatchLink').isDisabled())
    assert.equal(await page.getByLabel('终端输入').count(),0)
    await click('查看操作');await see('退出码 7')
    assert.equal(count('messages'),historyReads)
    assert.equal(count('workspaceSessions'),listReads)
    assert.equal(count('terminal'),4)
    await click('核对结果');await state('可用')
    assert.equal(count('sshReconcile'),3)
    assert.equal(count('reconnect'),2)
    assert.equal(last('sshReconcile').version,remote.sshEpoch)
    assert.equal(await dialog.getByText('已确认停止').count(),0)
    // The new connection must load without waiting for an old read to drain.
    const session = page.locator('#rail [data-action=session][data-id=s]')
    await session.getByText(row.title).waitFor()
    let releaseList
    delayedList = new Promise(resolve => { releaseList = resolve })
    const oldList = page.waitForRequest(r => r.url() === base + '/api/workbench' && r.postDataJSON().op === 'workspaceSessions')
    update({}, [{ kind: 'session.updated', workspaceID: 'w', sessionID: 's' }])
    const oldRequest = await oldList
    try {
      row.title = '新连接的会话'
      update({ sshEpoch: remote.sshEpoch + 1 })
      await session.getByText(row.title).waitFor()
    } finally { releaseList() }
    await (await oldRequest.response()).finished()
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
    assert.equal(await session.getAttribute('title'), row.title)
    await click('断开 SSH');await click('确认断开');await state('已断开')
    await dialog.getByText('已确认停止',{exact:true}).first().waitFor()
    assert.equal(count('disconnect'),2)
    // The real catalog changes the epoch before reconnect finishes. Keep
    // progress and errors visible across both remounts, even after reopening.
    let finishReconnect
    delayedReconnect = new Promise(resolve => { finishReconnect = resolve })
    await click('重连 SSH'); await click('确认重连'); await state('连接中')
    await dialog.getByText('正在连接 SSH…').waitFor()
    assert.equal(await button('重连 SSH').count(), 0)
    finishReconnect()
    await state('已断开')
    await see('qh-runner 启动失败')
    await page.keyboard.press('Escape')
    await status.click()
    await see('qh-runner 启动失败')
    assert.doesNotMatch(await dialog.innerText(), /internal-ref/)
    delayedReconnect = 'cancel'
    await click('重连 SSH'); await click('确认重连'); await state('连接中')
    await click('取消连接'); await state('已断开')
    assert.doesNotMatch(await dialog.innerText(), /启动失败|AbortError/)
    delayedReconnect = undefined
    await click('重连 SSH');await click('确认重连');await state('可用')
    assert.equal(await dialog.getByText('已确认停止').count(),0)
    await page.keyboard.press('Escape')
    update({sshInFlight:1,sshStop:'none'})
    await status.filter({hasText:'在途 1'}).waitFor()
    await (await menu('disableSSH')).click();await click('取消')
    assert.equal(count('sshEnable'),1)
    assert.equal(remote.sshState,'ready')
    await (await menu('disableSSH')).click();await click('确认禁用')
    await state('SSH 未启用');await see('停止未确认')
    assert.ok(await status.isDisabled())
    assert.ok(await page.locator('.dispatchLink').isDisabled())
    assert.equal(count('disconnect'),2)
    assert.equal(count('reconnect'),5)
    assert.equal(count('sessionOptions'),0)
    assert.equal(count('sshAuthorize'),9)
    assert.equal(count('sshReconcile'),3)
    assert.equal(last('sshEnable').decision,'disable')
    assert.equal(count('send'),2)
    assert.equal(count('compact'),1)
    assert.equal(count('create'),1)
    assert.deepEqual(calls.filter(c => c.op==='terminal').map(c=>c.action),['start','input','output','stop'])
    // An empty target can be opened without a configured model. No implicit create.
    remote=undefined
    emptyTarget=true
    settings.maxPermission='工作区只读'
    settings.model='未配置模型'
    settings.document.catalog.providers=[]
    settings.document.catalog.defaultModel=''
    await page.reload()
    await page.locator('#composer[aria-busy=false]').waitFor()
    await (await menu('ssh')).click();await click('确认启用')
    await switchToOpenSSH([])
    assert.deepEqual(await sshLayout(), directLayout, 'OpenSSH without configured hosts')
    await click('直接登录')
    await address.waitFor()
    assert.deepEqual(await sshLayout(), directLayout, 'switching back to direct login')
    const originalSize = page.viewportSize()
    await page.setViewportSize({width:650,height:365})
    const shortLayout = await sshLayout()
    await click('OpenSSH')
    await alias.waitFor()
    assert.deepEqual(await sshLayout(), shortLayout, 'OpenSSH in a short window')
    await page.setViewportSize(originalSize)
    assert.ok(await page.getByLabel('读写',{exact:true}).isDisabled())
    await alias.fill('trusted');await root.fill('/srv/alpha');await click('连接')
    await prompt.getByText('trusted',{exact:true}).waitFor()
    await secret.fill(' test value '); await click('确认登录')
    const install = page.getByRole('dialog',{name:'安装远端 Runner'})
    await install.getByText('trusted · Linux ARM64').waitFor()
    await install.getByText('/srv/alpha').waitFor()
    assert.equal(count('sshInstall'),0)
    assert.equal(await secret.count(),0)
    await click('安装并连接')
    await dialog.getByText('SSH trusted · /srv/alpha',{exact:true}).waitFor()
    assert.equal(count('create'),1)
    assert.equal(count('open'),attempts+2)
    await page.keyboard.press('Escape')
    await (await menu('ssh')).click()
    await address.fill('server.example'); await port.fill('2222'); await page.locator('#sshUsername').fill('Dev')
    keyAuth = true
    await click('登录'); await see('已登录 ' + direct)
    assert.equal(await secret.count(), 0, 'key auth should skip password prompt')
    keyAuth = false
    assert.ok(await page.getByLabel('读写',{exact:true}).isDisabled())
    await root.fill('/srv/../alpha'); assert.ok(await button('打开目录').isDisabled())
    await root.fill('/srv/alpha'); await click('打开目录')
    await install.getByText(direct + ' · Linux x64').waitFor()
    await install.getByRole('button',{name:'取消'}).click()
    await button('打开目录').click()
    assert.equal(last('sshInstall').decision,'cancel')
    await click('安装并连接')
    await dialog.getByText('SSH ' + direct + ' · /srv/alpha',{exact:true}).waitFor()
    assert.equal(count('sshInstall'),3)
    await click('重连 SSH'); await manual.check(); await click('确认重连'); await secret.waitFor()
    assert.equal(await address.count(),0); assert.equal(await secret.inputValue(),'')
    await secret.fill(' test value '); await click('确认登录')
    await button('确认重连').waitFor({state:'hidden'})
    assert.equal(last('reconnect').sshLoginID,'retry')
    assert.equal(count('sshLogin'),9)
    assert.equal(count('create'),1)
    assert.ok(!JSON.stringify(calls).includes(' test value '))
    assert.ok(await page.evaluate(() => !JSON.stringify([localStorage, sessionStorage]).includes(' test value ')))
    await page.keyboard.press('Escape')
    // Cancel after approval: the pending upload request must actually close.
    await (await menu('ssh')).click()
    await address.fill('server.example'); await port.fill('2222'); await page.locator('#sshUsername').fill('Dev')
    keyAuth = true
    await click('登录'); await see('已登录 ' + direct)
    await root.fill('/srv/alpha'); await click('打开目录')
    stallInstall = {}
    const started = new Promise(resolve => { stallInstall.started = resolve })
    const closed = new Promise(resolve => { stallInstall.closed = resolve })
    const withinTimeout = promise => Promise.race([promise, new Promise((_,reject) => {
      setTimeout(() => reject(Error('install request did not start or close')), 5000).unref()
    })])
    await click('安装并连接'); await withinTimeout(started)
    await click('取消连接'); await withinTimeout(closed)
    await dialog.waitFor({state:'hidden'})
    assert.equal(count('sshInstall'),4)
    await (await menu('disableSSH')).click();await click('确认禁用')
    await dialog.waitFor({state:'hidden'})
    configurable=false
    await page.reload();await page.locator('#composer[aria-busy=false]').waitFor()
    assert.ok(await (await menu('ssh')).isDisabled())
    assert.deepEqual(errors,[])
    console.log('SSH workbench OK',Object.fromEntries(['sshLogin','sshHosts','open','sshEnable','reconnect','disconnect','sshAccess','sshAuthorize','terminal','sshOperations','sshReconcile','approvalInfo','create','send','compact'].map(op=>[op,count(op)])))
  } catch(e){console.error('SSH fixture',errors.map(x=>x.message),calls.slice(-8).map(x=>x.op),await page.locator('body').innerText());throw e}
  finally {await page.close();server.close();server.closeAllConnections()}
}
module.exports=sshWorkbench
if(require.main===module)(async()=>{
  const browser=await chromium.launch({channel:'chrome'})
  try {await sshWorkbench(browser)} finally {await browser.close()}
})().catch(err=>{console.error(err);process.exitCode=1})
