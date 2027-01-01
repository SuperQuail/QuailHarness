// npm run build && node tests/hosted-workbench.cjs
const assert = require('node:assert/strict')
const { once } = require('node:events')
const { createServer } = require('node:http')
const { readFileSync } = require('node:fs')
const { chromium } = require('playwright-core')

const calls = []
const errors = []
const state = { model: 'offline', sshEnabled: true, botStreaming: true, projects: [], workspaces: [], sessions: [], items: [], botMessages: [] }
const fields = {
  renameSession: 'workspaceID sessionID name version',
  renameProject: 'projectID name version', setDefault: 'projectID workspaceID version',
  bootstrap: '', watchState: 'after', workspaceSessions: 'workspaceID sessionID limit before', botSnapshot: 'runID limit before',
  searchSessions: 'text limit before', open: 'name root host projectID permission decision', create: 'workspaceID title', reconnect: 'workspaceID permission decision',
  sshHosts: '', botStream: 'text key workspaceID', messages: 'workspaceID sessionID limit before', send: 'workspaceID sessionID text key attachments',
  botControl: 'runID version action text key',
  watch: 'workspaceID sessionID runID after', watchAgent: 'workspaceID sessionID runID taskID after', control: 'itemID version action text key',
  agentDetail: 'workspaceID sessionID runID taskID after', agentControl: 'workspaceID sessionID runID taskID version sessionVersion action text key',
  reasoningDetail: 'workspaceID sessionID runID turnID', sessionOptions: 'workspaceID sessionID version runID modelID reasoningEffort',
  messageImage: 'workspaceID sessionID messageID partIndex',
  runControl: 'workspaceID runID version action text key attachments', approvalInfo: 'workspaceID approvalID',
  approval: 'workspaceID approvalID decision key version', deletePreview: 'targets', deleteConfirm: 'targets token decision',
  inspect: 'workspaceID action path sessionID key token text', terminal: 'workspaceID action jobID text key',
  settingsGet: '', settingsSave: 'version document secrets decision', window: 'action section',
  inspectEnvironment: '', fileReadGrants: 'workspaceID sessionID', revokeFileRead: 'workspaceID sessionID itemID decision',
}
// The host owns settings, so the workbench reads one versioned snapshot instead of demo data.
const settings = {
  version: 1,
  document: {
    preferences: {
      fontSize: 14, sendKey: 'Enter', permission: '工作区读写', mode: '独立会话', roles: [],
      memory: false, asrAdapter: '', tts: '', voiceId: '', rate: '1×',
    },
    catalog: {
      providers: [{
        id: 'p0', name: 'local', protocol: 'compatible', url: '', enabled: true,
        models: [{ id: 'm0', request: 'offline', name: 'DeepSeek', kind: 'chat', enabled: true, context: 32000, output: null, tools: true, vision: true, reasoning: true, reasoningLevels: ['low', 'high', 'persistent'] }],
      }],
      defaultModel: 'm0',
    },
    appearance: { mode: 'light', density: 'standard', accent: '#3756b9', radius: 6 },
    memories: [],
    channels: {},
  },
  configured: ['p0'],
  temporarySecrets: false,
  maxPermission: '工作区读写',
  demo: false,
  model: 'offline',
  projects: [],
}
const count = op => calls.filter(c => c.op === op).length
const last = op => calls.findLast(c => c.op === op)
const target = s => ({ workspaceID: s.workspaceID, sessionID: s.id })
function watchFrame(runID, kind, seq, data = null, turnID = '', taskID = 'root') {
  const { version } = state.sessions.find(s => s.runID === runID)
  return JSON.stringify({ runID, taskID, turnID, version, kind, seq, data, persistent: !kind.endsWith('.preview') }) + '\n'
}
// A deferred reply keeps one request open so the workbench can be inspected mid-flight.
function deferred() {
  let resolve
  const promise = new Promise(done => { resolve = done })
  return { promise, resolve }
}
let hold = null, historyHold = null, failureHold = null
let deleteMode = 'default', expectedConfirm = null
let botStream, controlHold
let parallelStream, agentStream, commandState = 'Queued'
let timelineStream, appendHold, rejectModel = false
const timeline = {
  messages: [{ role: 'user', runID: 'timeline-run', seq: 0, text: '起始问题' }],
  activity: [
    { kind: 'text', id: 'lead', turnID: 't0', seq: 1, summary: '第一段操作' },
    { kind: 'tool', id: 'list', turnID: 't0', seq: 2, name: 'list_dir', state: 'Running', args: { path: '.' } },
  ],
}
const child = {
  kind: 'task', seq: 1, id: 'child', taskID: 'child', name: 'reviewer', state: 'Running', summary: '核对状态同步',
  agent: { version: 2, parentID: 'root', started: '2026-01-02T13:45:25Z', calls: 2, note: '检查中', lastSeq: 4,
    messages: [{ id: 'm2', seq: 2, sender: 'parent', text: '再核对事件顺序' }, { id: 'm3', seq: 4, sender: 'child', text: '进度已同步' }] },
}
const childMessages = [...child.agent.messages]
const childStreams = new Map()
const childWatchErrors = []
let agentCursor = 4, childReset = 0
const laterAgents = []
function botPreview(turn) {
  state.botRun = turn
  botStream.write(JSON.stringify({ kind: 'bot.preview', turn }) + '\n')
}
function create(workspaceID, title) {
  const s = { workspaceID, sessionVersion: 1, modelID: 'm0', permission: '工作区读写', id: `s${state.sessions.length}`, title, version: 1, state: 'Idle', runID: '' }
  state.sessions.push(s)
  return s
}
async function respond(b, res) {
  const { op, workspaceID, text, action } = b
  assert.ok(Object.hasOwn(fields, op), op)
  for (const k of Object.keys(b)) assert.ok(k === 'op' || fields[op].split(' ').includes(k), `${op}.${k}`)
  if (['botStream', 'send', 'control', 'runControl', 'approval'].includes(op)) assert.ok(b.key)
  calls.push(b)
  const item = state.items.find(entry => entry.id === b.itemID)
  const s = state.sessions.find(s => s.id === b.sessionID || (s.runID && s.runID === b.runID))
  switch (op) {
    case 'watchState':
      assert.ok(Number.isSafeInteger(b.after) && b.after >= 0)
      res.setHeader('Content-Type', 'application/x-ndjson')
      res.write(JSON.stringify({ kind: 'ready', revision: b.after }) + '\n')
      return
    case 'bootstrap': {
      const { projects, workspaces, model, sshEnabled } = state
      return { projects, workspaces, model, sshEnabled, revision: calls.length }
    }
    case 'botSnapshot': {
      assert.equal(b.limit, 50)
      const { items, botMessages, botRun } = state
      return { items, botMessages, botRun, completed: !!b.runID && botMessages.some(row => row.turnID === b.runID) }
    }
    case 'workspaceSessions':
    case 'searchSessions': {
      assert.equal(b.limit, 50)
      const sessions = state.sessions.filter(row => op === 'workspaceSessions'
        ? row.workspaceID === workspaceID && (!b.sessionID || row.id === b.sessionID)
        : row.title.toLowerCase().includes(text)).map(row => ({ verified: true, ...row }))
      const start = b.before ? Number(b.before.slice(5)) : 0
      return { sessions: sessions.slice(start, start + b.limit), total: sessions.length,
        next: sessions.length > start + b.limit ? 'page/' + (start + b.limit) : undefined }
    }
    case 'renameSession': {
      assert.ok(s && s.workspaceID === workspaceID && b.name.trim())
      if (b.version !== s.sessionVersion) {
        res.statusCode = 409
        return { error: '会话已更改' }
      }
      s.title = b.name
      return { id: s.id, title: s.title, sessionVersion: ++s.sessionVersion }
    }
    case 'sessionOptions': {
      const active = s.state === 'Running'
      assert.equal(b.runID, active ? s.runID : undefined)
      assert.equal(b.version, s.sessionVersion)
      assert.ok(['', 'high'].includes(b.reasoningEffort), `思考等级 ${b.reasoningEffort}`)
      if (hold) await hold.promise
      if (rejectModel) {
        res.statusCode = 409
        return { error: '无法接续当前工具调用' }
      }
      s.sessionVersion++
      if (active) s.version++
      if (b.modelID) s.modelID = b.modelID
      // Choosing "default" lets the host omit the field; the workbench follows the model.
      if (b.reasoningEffort) s.reasoningEffort = b.reasoningEffort
      else delete s.reasoningEffort
      return active ? { ...s, runVersion: s.version } : s
    }
    case 'settingsGet': return settings
    case 'inspectEnvironment': {
      const env = settings.document.preferences.environment
      const paths = [...(env?.extraPath ?? []), ...(env?.autoDiscover === false ? [] : ['/opt/go/bin']), '/bin']
      const go = paths.find(path => path.endsWith('/go/bin'))
      return {
        tools: [{ name: 'go', path: go ? go + '/go' : '' }, { name: 'git', path: '/bin/git' }],
        paths,
      }
    }
    case 'fileReadGrants': return { grants: [{ id:'g1',path:'/other/notes.txt' }] }
    case 'revokeFileRead': assert.equal(b.itemID, 'g1'); return { grants: [] }
    case 'settingsSave': {
      if (hold) await hold.promise
      for (const grant of b.document.preferences.environment?.trusted ?? []) {
        if (!grant.identity) {
          assert.equal(b.decision, 'trusted_directory')
          grant.identity = 'directory-version'
        }
      }
      settings.version++
      Object.assign(settings.document, b.document)
      return settings
    }
    case 'window': assert.fail('浏览器里的工作台不控制原生窗口')
    case 'renameProject':
    case 'setDefault': {
      const project = state.projects.find(p => p.id === b.projectID)
      assert.equal(b.version, project.version)
      project.version++
      if (op === 'renameProject') project.name = b.name
      else project.defaultWorkspaceID = workspaceID
      return {}
    }
    case 'sshHosts': return { hosts: ['trusted'] }
    case 'open': {
      const id = `w${state.workspaces.length}`
      const projectID = b.projectID || `p${state.projects.length}`
      const name = b.root.split('/').at(-1)
      if (!b.projectID) state.projects.push({ id: projectID, name, defaultWorkspaceID: id, version: 3 })
      assert.equal(b.decision, b.host ? 'confirm' : undefined)
      assert.equal(b.permission, b.host ? 'read' : undefined)
      state.workspaces.push({ id, projectID, name, host: b.host, unavailable: !!b.host, nodeID: 'node', root: b.root,
        ...(b.host ? {sshState: 'disconnected', sshEpoch: 1, sshAccess: b.permission, sshSandbox: true} : {}),
        repositoryID: b.root.startsWith('/git/') ? 'repo' : '' })
      return { workspaceID: id, projectID }
    }
    case 'create': return { id: create(workspaceID, '独立会话').id }
    case 'botStream': {
      if (['并发追加验证', '首页停止验证', '首页停止后继续'].includes(text)) {
        botStream = res
        res.setHeader('Content-Type', 'application/x-ndjson')
        botPreview({ runID: b.key, state: 'Running', version: 1, input: text, text: '原回复' })
        return
      }
      const done = payload => {
        res.setHeader('Content-Type', 'application/x-ndjson')
        res.end(JSON.stringify({ kind: 'bot.done', ...payload }) + '\n')
      }
      if (text === '删掉') return done({ deleteIDs: state.items.map(i => ({workspaceID:i.workspaceID, sessionID:i.sessionID})), items: [], text: '' })
      const mention = /^@(\S+)\s+([\s\S]+)$/.exec(text)
      const session = create(mention ? mention[1] : workspaceID || 'w0', mention ? mention[2] : text)
      session.state = 'Running'
      session.runID = `r${session.id}`
      const task = { ...session, ...target(session), owner: 'bot', id: `i${session.id}`, version: 7 }
      state.items.push(task)
      state.botMessages.push({ role: 'user', text }, { role: 'assistant', text: '已派发', itemIDs: [task.id] })
      return done({ text: '已派发', items: [task] })
    }
    case 'botControl': {
      assert.ok(['append', 'cancel'].includes(action))
      const current = state.botRun
      assert.equal(b.runID, current.runID)
      assert.equal(b.version, current.version)
      if (action === 'cancel') {
        assert.equal(text, undefined)
        state.botMessages.push({ role: 'user', text: current.input, turnID: b.runID })
        delete state.botRun
        botStream.end(JSON.stringify({ kind: 'bot.cancelled' }) + '\n')
        return { turn: { ...current, version: current.version + 1, state: 'Cancelled', text: '' } }
      }
      if (b.version === 1) {
        // A different window changed the same turn first.
        botPreview({ ...current, version: 2, text: '其他窗口已更新' })
        await controlHold.promise
        res.statusCode = 409
        return { error: '本轮已变化，请重试' }
      }
      if (b.version === 2) {
        const turn = { runID: b.runID, input: current.input + '\n' + text, inputs: [current.input, text], version: 3, state: 'Running' }
        botPreview({ ...turn, text: '补充后新回答', reasoningSummary: '补充后新思考' })
        await controlHold.promise
        return { turn }
      }
      // The original reply landed just before the edit. The stream
      // finishes before the rejected control call receives its response.
      state.botMessages.push(...current.inputs.map(text => ({ role: 'user', text, turnID: b.runID })),
        { role: 'assistant', text: '回复已完成', turnID: b.runID })
      delete state.botRun
      botStream.end(JSON.stringify({ kind: 'bot.done', text: '回复已完成', items: [] }) + '\n')
      await controlHold.promise
      res.statusCode = 409
      return { error: '本轮已结束，请重新发送' }
    }
    case 'reasoningDetail':
      assert.equal(s.id, b.sessionID)
      assert.equal(b.runID, 'stream')
      assert.equal(b.turnID, 't1')
      return { reasoningKind: '', text: '先确认会话边界' + '内容'.repeat(3400) + '长记录末尾' }
    case 'messageImage':
      assert.equal(b.workspaceID, s.workspaceID)
      assert.equal(b.sessionID, s.id)
      assert.equal(b.messageID, 'user-stream')
      assert.equal(b.partIndex, 2)
      return calls.find(c => c.op === 'send' && c.attachments).attachments[0]
    case 'watchAgent':
      assert.equal(workspaceID, s.workspaceID)
      assert.equal(b.sessionID, s.id)
      assert.equal(b.runID, 'agents-run')
      assert.ok(['child', 'other', 'continued'].includes(b.taskID))
      assert.ok(Number.isSafeInteger(b.after) && b.after >= 4 && b.after <= agentCursor)
      if (childWatchErrors.length) {
        res.statusCode = childWatchErrors.shift()
        return { error: res.statusCode === 409 ? '子任务游标失效' : '子任务不可读' }
      }
      childStreams.set(b.taskID, res)
      res.once('close', () => { if (childStreams.get(b.taskID) === res) childStreams.delete(b.taskID) })
      res.setHeader('Content-Type', 'application/x-ndjson')
      res.write('\n')
      return
    case 'agentDetail':
    case 'agentControl': {
      assert.equal(workspaceID, s.workspaceID)
      assert.equal(b.sessionID, s.id)
      assert.equal(b.runID, 'agents-run')
      assert.equal(s.runID, b.runID)
      if (op === 'agentDetail' && b.taskID === 'failed-agent') return {
        goal: '复核接口', model: '测试模型', messages: [], cursor: agentCursor,
      }
      if (op === 'agentDetail' && b.taskID === 'other') return {
        goal: '核对文档', model: 'DeepSeek', criteria: ['确认文档与实现一致'], cursor: agentCursor,
      }
      if (op === 'agentDetail' && b.taskID === 'continued') {
        const { seq } = laterAgents.find(a => a.taskID === b.taskID)
        return {
          goal: child.summary, model: 'DeepSeek', cursor: agentCursor,
          messages: [
            { id: 'm9', seq, sender: 'user', text: '停止后继续核查' },
            { id: 'm10', seq: seq + 1, turnID: 'saved', sender: 'summary', text: '已经核对状态更新' },
          ].filter(m => m.seq > b.after),
        }
      }
      assert.equal(b.taskID, child.taskID)
      if (op === 'agentDetail') {
        const reset = b.after > 0 && b.after < childReset
        return {
          goal: child.summary, model: 'DeepSeek', criteria: ['确认跨窗口同步'], cursor: agentCursor, reset,
          messages: childMessages.filter(m => reset || m.seq > b.after),
          report: child.state === 'Cancelled' ? { blockers: ['检查被用户停止'] } : undefined,
        }
      }
      assert.ok(b.key)
      assert.equal(b.version, child.agent.version)
      if (action === 'send' && child.state === 'Cancelled') {
        assert.equal(text, '停止后继续核查')
        assert.ok(b.sessionVersion)
        assert.equal(b.sessionVersion, s.sessionVersion)
        child.agent.canContinue = false
        laterAgents.push({ ...child, id: 'continued', taskID: 'continued', state: 'Running', seq: ++agentCursor,
          agent: { ...child.agent, lastSeq: ++agentCursor, note: '', version: 1, messages: [] } })
        return { state: 'Accepted', runID: b.runID, taskID: 'continued' }
      }
      assert.equal(b.sessionVersion, undefined)
      assert.equal(child.state, 'Running')
      if (action === 'send') {
        assert.equal(text, '优先检查停止流程')
        if (count('agentControl') === 1) {
          child.agent.version++
          res.statusCode = 409
          return { error: '任务状态已变化，请核对后重试。' }
        }
        child.agent.lastSeq = ++agentCursor
        childMessages.push({ id: 'm4', seq: agentCursor, sender: 'user', text })
        return { state: 'Accepted' }
      }
      assert.equal(action, 'stop')
      child.state = 'CancelRequested'
      child.agent.sessionVersion = s.sessionVersion
      child.agent.version++
      return { state: child.state }
    }
    case 'messages':
      assert.equal(b.limit, 100)
      assert.ok(!b.before)
      if (historyHold) await historyHold.promise
      assert.equal(s.workspaceID, workspaceID)
      if (s.runID === 'dispatch-continued') return {
        ...s, messages: [{ role: 'user', runID: s.runID, seq: 0, text: '接手后继续检查' }],
      }
      if (s.runID === 'timeline-continued') return {
        ...s, messages: timeline.messages, activity: timeline.activity.map(a => ({ ...a, runID: 'timeline-run' })),
      }
      if (s.runID === 'timeline-run') return {
        ...s, messages: timeline.messages,
        activity: timeline.activity.map(a => ({ ...a, runID: s.runID })),
      }
      if (s.runID === 'agents-run') return {
      ...s, messages: [{ role: 'user', runID: s.runID, text: '子任务验证' }], cursor: agentCursor,
        activity: [
          { ...child, id: 'other', taskID: 'other', summary: '核对文档', state: 'Running', agent: { ...child.agent, version: 1, messages: [] } },
          child,
          ...laterAgents,
          { kind: 'task', id: 'manual', taskID: 'manual', summary: '手工任务', state: 'Running' },
          { kind: 'tool', id: 'read', taskID: 'child', name: 'read_file', seq: 3, state: 'Succeeded' },
          { kind: 'tool', id: 'send-internal', taskID: 'root', name: 'agent_send', state: 'Succeeded', args: { text: '再核对事件顺序' } },
        ].map(row => ({ ...row, runID: s.runID })),
      }
      if (s.runID === 'parallel-run') {
        const tool = { runID: s.runID, kind: 'tool', name: 'exec_command' }
        return { ...s, messages: [], cursor: 3, activity: [
          { ...tool, id: 'build', args: { argv: ['go', 'build', './...'] }, state: 'Exited', exitCode: 0, parallelGroup: 'internal-group-key' },
          { ...tool, id: 'vet', args: { argv: ['go', 'vet', './...'] }, state: commandState, parallelGroup: 'internal-group-key' },
          { ...tool, id: 'server', args: { argv: ['npm', 'run', 'dev'] }, state: 'Exited', jobID: 'server-job', untrackedService: true },
          { ...tool, id: 'timeout', args: { argv: ['slow'] }, state: 'Succeeded', result: { state: 'Stopped', timed_out: true } },
          { ...tool, id: 'interrupted', args: { argv: ['interrupted'] }, state: 'Stopped' },
          { ...tool, id: 'truncated', args: { argv: ['truncated'] }, state: 'Succeeded', error: '命令执行失败', truncated: true },
          { ...tool, id: 'background', name: 'job_output', state: 'Succeeded', result: { state: 'Exited', exit_code: 7 } },
          { ...tool, id: 'stderr', args: { argv: ['compiler'] }, state: 'Succeeded', result: {
            state: 'Exited', exit_code: 2, stderr: '编译失败，第 123 行', stdout: '日志'.repeat(2000), output: '合并输出'.repeat(1000),
          } },
        ] }
      }
      if (['failed-run', 'retry-run'].includes(s.runID)) {
        const failureReason = '模型服务限制了请求（HTTP 429），请检查额度或稍后重试'
        const messages = [
          { role: 'user', runID: 'unknown-run', seq: 0, text: '检查中断的操作' },
          { role: 'failure', runID: 'unknown-run', text: '结果未知，请先核实已执行的操作。' },
          { role: 'user', runID: 'idle-run', text: '推理超时验证' },
          { role: 'failure', runID: 'idle-run', text: '超时（QH-T02）' },
          { role: 'user', runID: 'earlier', text: '原来的问题' },
          { role: 'assistant', runID: 'earlier', text: '原来的回复' },
        ]
        const activity = []
        if (s.state === 'Failed' || s.runID === 'retry-run') {
          messages.push({ role: 'user', runID: 'failed-run', seq: 0, text: '运行失败验证' })
          if (s.state !== 'Succeeded') messages.push({ role: 'failure', runID: 'failed-run', text: failureReason })
          activity.push({ id: 'work', kind: 'text', runID: 'failed-run', turnID: 'work', summary: '失败之前已检查文件' })
        }
        if (s.state === 'Succeeded') messages.push({ role: 'user', runID: s.runID, text: '失败后重试' },
          { role: 'assistant', runID: s.runID, text: '真实终答' })
        return { ...s, messages, activity, cursor: s.state === 'Running' ? 1 : 3, failureReason: s.state === 'Failed' ? failureReason : undefined }
      }
      if (s.runID === 'grep-run' && s.state === 'Failed') return {
        ...s, messages: [], cursor: 3, activity: [
          { id: 'grep-ok', runID: s.runID, kind: 'tool', name: 'grep', state: 'Succeeded', args: { root: 'src', pattern: 'onPaste' } },
          { id: 'grep-bad', runID: s.runID, kind: 'tool', name: 'grep', state: 'Failed', error: 'grep 不支持参数 path' },
        ],
      }
      if (s.id === 'broken-history') return { ...s, loadFailed: true, messages: [] }
      if (s.id === 'history-readonly') return {
        ...s, historyOnly: true, messages: [
          { role: 'user', text: '历史问题' },
          { role: 'assistant', text: '可回看的历史回答', runID: 'past' },
        ], activity: [{ id: 'past-summary', runID: 'past', kind: 'summary', summary: '历史思考' }],
      }
      if (s.runID === 'stream' && s.state === 'Succeeded') {
        const activity = [
          { id: 'summary', kind: 'summary', turnID: 't1', summaryTruncated: true, summary: '先确认会话边界…' },
          { id: 'lead', kind: 'text', turnID: 't1', summary: '开始核查项目' },
          { id: 'list', kind: 'tool', turnID: 't1', name: 'list_dir', state: 'Succeeded', args: { path: 'src' }, result: { items: [{ path: 'src/main.tsx' }] } },
          { id: 'summary-2', kind: 'summary', turnID: 't2', summary: '再核对测试' },
          { id: 'blank', kind: 'text', turnID: 't2', summary: ' \r\n\t\n' },
          { id: 'read', kind: 'tool', turnID: 't2', name: 'read_file', state: 'Succeeded', args: { path: 'src/main.tsx' }, result: { start: 10, end: 11, content: 'const a = 42\nconst b = true' } },
          { id: 'task', kind: 'task', name: 'reviewer', state: 'Succeeded', summary: '检查类型定义和边界条件' },
          { id: 'test', kind: 'tool', turnID: 't2', name: 'exec_command', state: 'Exited', jobID: 'j2', exitCode: 1, args: { argv: ['npm', 'run', 'test'] }, result: { output: '1 test failed', checkpoint_skipped: 2, sandbox_hint: 'Check for prior effects.' } },
          { id: 'go', kind: 'tool', turnID: 't3', name: 'exec_command', state: 'Exited', exitCode: 0, args: { argv: ['go', 'version'] }, sandbox_hint: true, checkpoint_error: 'capture_failed', truncated: true, result: 'go version…' },
          { id: 'git', kind: 'tool', turnID: 't3', name: 'exec_command', state: 'Exited', exitCode: 0, args: { argv: ['git', 'status'] }, result: { checkpoint_disabled: true } },
        ].map(row => ({ ...row, runID: s.runID }))
        return { ...s, activity, messages: [
          { role: 'user', runID: s.runID, text: '检查 src/main.tsx 的类型定义，并运行测试。',
            images: [{ messageID: 'user-stream', partIndex: 2, name: '粘贴图片.png' }] },
          { role: 'assistant', runID: s.runID, text: '已检查 **类型定义**，建议给函数补上返回类型。测试还有 1 项失败。\n\n```ts\nconst answer = (): number => 42\n```\n\n<img src=x onerror="alert(1)">' },
        ], cursor: 6 }
      }
      return { ...s, messages: s.state === 'Succeeded' ? [{ role: 'assistant', text: '真实终答' }] : [], cursor: 2 }
    case 'control':
      assert.equal(item.id, b.itemID)
      assert.equal(item.version, b.version)
      if (action === 'append' && count('control') === 1) {
        item.version++
        res.statusCode = 409
        return { error: '派发项版本已变化' }
      }
      if (action === 'takeover') item.owner = 'user'
      if (action === 'cancel') {
        assert.equal(item.owner, 'bot')
        const session = state.sessions.find(row => row.runID === item.runID)
        assert.equal(session.state, 'Running')
        session.state = item.state = 'Cancelled'
        session.version++
      }
      item.version++
      return {}
    case 'runControl':
      assert.equal(b.version, s.version)
      if (action !== 'append') assert.ok(!Object.hasOwn(b, 'attachments'))
      if (b.runID === 'timeline-run') {
        if (action === 'append') {
          if (appendHold) await appendHold.promise
          if (b.attachments && calls.filter(c => c.op === 'runControl' && c.attachments).length === 1) {
            s.version++
            res.statusCode = 409
            return { error: '运行版本已变化' }
          }
          const names = b.attachments?.map(file => file.name).join('、')
          const message = [text, names && `附件 · ${names}`].filter(Boolean).join('\n')
          timeline.messages.push({ role: 'user', runID: b.runID, seq: ++s.cursor, text: message, requestKey: b.key })
          timeline.activity[1].state = 'Succeeded'
          const part = timeline.messages.filter(m => m.runID === b.runID && m.role === 'user').length
          timeline.activity.push({ kind: 'text', seq: ++s.cursor, id: b.key, turnID: b.key, summary: '操作段 ' + part })
        } else {
          assert.equal(action, 'cancel')
          assert.ok(!Object.hasOwn(b, 'text'))
          s.state = 'CancelRequested'
        }
        s.version++
        return { state: s.state }
      }
      s.pendingApproval = true
      return {}
    case 'approvalInfo':
      if (b.approvalID === 'a2') return { version: 1, purpose: 'read_file', externalRead: true, risk:'核对外部文档', paths:['/outside/report.md'] }
      if (b.approvalID === 'a3') return { version: 1, purpose: 'exec_command', command:'check timeout', expiresAt: new Date(Date.now() + 1600).toISOString() }
      return { version: 1, purpose: 'read_file', args: '审批实际参数 /git/readme', root: '/git' }
    case 'approval':
      assert.equal(b.decision, b.approvalID === 'a2' ? 'allow_session_read' : 'allow_once')
      const waiting = state.sessions.find(row => row.approvalID === b.approvalID)
      if (b.approvalID === 'a1') { waiting.approvalID='a2'; return {} }
      if (b.approvalID === 'a2') {
        waiting.approvalID='a3'
        setTimeout(() => { delete waiting.approvalID; Object.assign(waiting, {state:'Succeeded',waitReason:''}) }, 2300)
        return {}
      }
      delete waiting.approvalID
      Object.assign(waiting, { state: 'Succeeded', waitReason: '' })
      return {}
    case 'send': {
      if (s.id === 'dispatch-stop') {
        assert.equal(s.state, 'Cancelled')
        assert.equal(state.items.find(item => item.sessionID === s.id).owner, 'user')
        assert.equal(text, '接手后继续检查')
        Object.assign(s, { runID: 'dispatch-continued', version: 1, sessionVersion: s.sessionVersion + 1, state: 'Running', cursor: 2 })
        return { runID: s.runID }
      }
      if (s.runID === 'timeline-run') {
        assert.equal(s.state, 'Cancelled')
        assert.deepEqual(b.attachments.map(file => file.name), ['停止后.png'])
        assert.equal(text, '')
        Object.assign(s, { runID: 'timeline-continued', version: 1, sessionVersion: s.sessionVersion + 1, state: 'Running', cursor: 1 })
        timeline.messages.push({ role: 'user', runID: s.runID, seq: 0, text: '附件 · 停止后.png', requestKey: b.key })
        return { runID: s.runID }
      }
      const runID = { '运行失败验证': 'failed-run', '失败后重试': 'retry-run', '工具参数验证': 'grep-run', '并行验证': 'parallel-run', '子任务验证': 'agents-run' }[text]
      if (runID) {
        Object.assign(s, { runID, state: 'Running' })
        return { runID: s.runID }
      }
      if (count('send') === 1) return { error: '发送失败' }
      assert.equal(b.key, calls.find(c => c.op === 'send').key)
      Object.assign(s, { runID: 'stream', state: 'Running' })
      return { runID: s.runID }
    }
    case 'watch': {
      assert.equal(b.workspaceID, s.workspaceID)
      assert.equal(b.sessionID, s.id)
      assert.equal(b.runID, s.runID)
      assert.ok(Number.isSafeInteger(b.after) && b.after >= 0)
      res.setHeader('Content-Type', 'application/x-ndjson')
      if (b.runID === 'timeline-run' || b.runID === 'timeline-continued') {
        timelineStream = res
        res.write('\n')
        return
      }
      if (b.runID === 'agents-run') {
        agentStream = res
        res.write('\n')
        return
      }
      if (b.runID === 'parallel-run') {
        parallelStream = res
        res.write(watchFrame(b.runID, 'tool.queued', 3))
        return
      }
      if (['failed-run', 'retry-run', 'grep-run'].includes(b.runID)) {
        if (b.runID === 'failed-run' && failureHold) {
          assert.equal(b.after, 0)
          res.write(watchFrame(b.runID, 'model.preview', 1, { text: '未完成的半截回复' }, 'bad-stream'))
          res.write(watchFrame(b.runID, 'model.retrying', 2, { attempt: 1, limit: 5 }, 'bad-stream'))
          await failureHold.promise
        }
        if (b.runID === 'retry-run' && failureHold) {
          res.write(watchFrame(b.runID, 'model.preview', 2, { text: '恢复中的预览' }, 'recovery'))
          await failureHold.promise
        }
        s.state = b.runID === 'retry-run' ? 'Succeeded' : 'Failed'
        res.end(watchFrame(b.runID, 'run.finished', 3))
        return
      }
      if (s.pendingApproval) {
        delete s.pendingApproval
        s.approvalID = 'a1'
        res.write(watchFrame(b.runID, 'run.wait', 3))
        return
      }
      if (b.runID !== 'stream') { res.write('\n'); return }
      if (b.after === 0 || b.after === 2) {
        const bytes = Buffer.from(watchFrame(b.runID, 'model.preview', 2, { text: '片' }, 't0') +
          watchFrame(b.runID, 'model.preview', 2, { text: '片段预览' }, 't0') +
          watchFrame(b.runID, 'tool.start', 5, { name: '读取文件' }))
        res.write(bytes.subarray(0, bytes.indexOf('片') + 1))
        setTimeout(() => res.end(bytes.subarray(bytes.indexOf('片') + 1)), 50)
      } else {
        assert.equal(b.after, 5)
        if (s.state === 'Succeeded') { res.end(watchFrame(b.runID, 'run.finished', 6)); return }
        res.write(watchFrame(b.runID, 'model.reasoning.preview', 5, { text: '正在核对执行范围' }, 't1'))
        setTimeout(() => { s.state = 'Succeeded'; res.end('\n') }, 1600)
      }
      return
    }
    case 'inspect': {
      if (action === 'status') return {text:JSON.stringify({staged:[],unstaged:[],untracked:[]})}
      if (['diff','staged'].includes(action)) return {text:''}
      if (action === 'list') {
        assert.ok(['.', 'src'].includes(b.path))
        return { items: b.path === '.' ? [{ path: 'src', directory: true }] : [{ path: 'src/demo.txt', directory: false }] }
      }
      if (action === 'read') {
        assert.equal(b.path, 'src/demo.txt')
        assert.equal(workspaceID, 'w2')
        return { text: '目录内容' }
      }
      assert.equal(s.workspaceID, workspaceID)
      assert.equal(s.title, '独立会话')
      if (action === 'snapshots') return { writable: true, items: calls.some(c => c.action === 'snapshot') ? [{ key: 'cp', label: '保存点', createdAt: '2026-01-01T00:00:00Z' }] : [] }
      if (action === 'snapshot') {
        assert.equal(text, '保存点')
        return { key: 'cp' }
      }
      assert.equal(b.key, 'cp')
      if (action === 'previewRestore') return { token: 'preview', changes: [{ kind: 'delete', path: 'new.txt' }] }
      assert.equal(action, 'restore')
      assert.equal(b.token, 'preview')
      return { key: 'backup' }
    }
    case 'reconnect': {
      assert.equal(b.decision, 'confirm')
      assert.equal(b.permission, 'write')
      const w = state.workspaces.find(w => w.id === workspaceID)
      Object.assign(w, { unavailable: false, sshState: 'ready', sshEpoch: w.sshEpoch + 1, sshAccess: b.permission })
      return { id: workspaceID }
    }
    case 'terminal': return { jobID: 'j1', state: 'exited', text: '命令输出' }
    case 'deletePreview':
      if (b.targets.every(t => t.sessionID.startsWith('history-'))) {
        return { token: 'history', items: b.targets.map(t => ({ ...t,
          title: state.sessions.find(s => s.id === t.sessionID && s.workspaceID === t.workspaceID).title,
          eligible: true, running: false, reason: '',
        })) }
      }
      if (deleteMode === 'stop') {
        const spec = {
          'single-stopped': { eligible: true, reason: '' },
          'single-unknown': { canDiscard: true, reason: 'unknown-outcome' },
          'wait-input': { canStop: true, reason: 'pending-input' },
          'wait-approval': { canStop: true, reason: 'pending-approval' },
          'stop-run': { running: true, canStop: true, reason: 'running' },
          'stopped-mix': { eligible: true, reason: '' },
          'stopped-job': { running: true, canStop: true, reason: 'background-job' },
          'keep-running': { running: true, reason: 'running' },
          'discard-mix': { canDiscard: true, reason: 'unknown-outcome' },
          'plain-mix': { eligible: true, reason: '' },
          'blocked-stop': { reason: 'cancel-unconfirmed' },
        }
        return { token: 'stop-mixed', items: b.targets.map(t => ({
          ...t, title: state.sessions.find(s => s.id === t.sessionID).title, eligible: false, running: false, ...spec[t.sessionID],
        })) }
      }
      if (b.targets.length === 1 && b.targets[0].sessionID === 'direct-idle') {
        return { token: 'direct-idle', items: [{ ...b.targets[0], title: '直接删除会话', eligible: true, running: false, reason: '' }] }
      }
      if (b.targets.length === 1) return { token: 'uncertain', items: b.targets.map(t => ({
        ...t, title: state.sessions.find(s => s.id === t.sessionID).title, eligible: false, running: false, canDiscard: true, reason: 'unknown-outcome',
      })) }
      return { token: 'confirm', items: b.targets.map((t, i) => ({ ...t, title: state.sessions.find(s => s.id === t.sessionID).title, eligible: i === 0, running: i !== 0, reason: i ? 'running' : '' })) }
    case 'deleteConfirm':
      if (b.token === 'history') {
        assert.deepEqual(b.targets, last('deletePreview').targets)
        assert.ok(!b.decision)
        state.sessions = state.sessions.filter(row => !b.targets.some(t => t.workspaceID === row.workspaceID && t.sessionID === row.id))
        return { deleted: b.targets.length, skipped: 0, removed: b.targets, skippedItems: [] }
      }
      if (b.token === 'stop-mixed') {
        assert.ok(expectedConfirm, 'unexpected stop-mixed deleteConfirm')
        assert.equal(b.decision, expectedConfirm.decision)
        assert.deepEqual(b.targets.map(t => t.sessionID).sort(), [...expectedConfirm.sessionIDs].sort())
        if (!expectedConfirm.decision) assert.ok(!Object.hasOwn(b, 'decision'))
        expectedConfirm = null
        return { deleted: b.targets.length, skipped: 0, removed: b.targets, skippedItems: [] }
      }
      if (b.token === 'direct-idle') {
        assert.ok(!Object.hasOwn(b, 'decision'))
        assert.deepEqual(b.targets, [{ workspaceID: 'w1', sessionID: 'direct-idle' }])
        state.sessions = state.sessions.filter(s => s.id !== 'direct-idle')
        return { deleted: 1, skipped: 0, removed: b.targets, skippedItems: [] }
      }
      if (b.token === 'uncertain') {
        assert.equal(b.decision, 'delete_selected')
        assert.deepEqual(b.targets, last('deletePreview').targets)
        // The job changed after the preview. Reload without losing the active session.
        return { deleted: 0, skipped: 1, removed: [], skippedItems: [{ ...b.targets[0], reason: 'changed' }] }
      }
      assert.equal(b.decision, undefined)
      assert.ok(!Object.hasOwn(b, 'decision'))
      assert.equal(b.token, 'confirm')
      const chosen = state.sessions.find(row => row.id === state.items[0].sessionID)
      assert.deepEqual(b.targets, [target(chosen)])
      state.sessions = state.sessions.filter(row => row !== chosen)
      return { deleted: 1, skipped: 0, removed: b.targets, skippedItems: [] }
  }
}
const receipts = new Map()
const server = createServer(async (req, res) => {
  try {
    if (req.url !== '/api/workbench') {
      const type = { '/': 'text/html', '/app.js': 'text/javascript', '/app.css': 'text/css' }[req.url]
      assert.ok(type, req.url)
      res.setHeader('Content-Type', type)
      return res.end(readFileSync('dist' + (req.url === '/' ? '/index.html' : req.url)))
    }
    assert.equal(req.method, 'POST')
    assert.equal(req.headers.authorization, 'Bearer mock-token')
    assert.equal(req.headers['content-type'], 'application/json')
    let data = ''
    req.setEncoding('utf8')
    for await (const chunk of req) data += chunk
    res.setHeader('Content-Type', 'application/json')
    const request = JSON.parse(data)
    const result = await respond(request, res)
    if (request.op === 'send' && result.runID) receipts.set(result.runID, request.key)
    if (request.op === 'messages' && !result.loadFailed) {
      result.latest = true
      result.messages = result.messages.map((line, i) => ({
        lineID: JSON.stringify([line.runID || 'history', line.role, line.seq ?? line.turnID ?? (line.runID ? 0 : i)]),
        requestKey: line.role === 'user' && !line.seq ? receipts.get(line.runID) : undefined,
        ...line,
      }))
      const row = state.sessions.find(s => s.workspaceID === request.workspaceID && s.id === request.sessionID)
      assert.ok(row)
      if (result.runID && !result.historyOnly) {
        result.taskID = 'root'
        result.contextUsage = result.todoPlan = null
      }
      result.session = { ...row, cursor: result.cursor, verified: true }
    }
    if (result !== undefined) res.end(JSON.stringify(result))
  } catch (error) {
    errors.push(error)
    res.statusCode = 400
    res.end(JSON.stringify({ error: error.message }))
  }
})
async function run() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const browser = await chromium.launch({ channel: 'chrome', args: ['--disable-background-networking', '--no-proxy-server',
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'] })
  const page = await browser.newPage({ viewport: { width: 1366, height: 820 } })
  page.setDefaultTimeout(5000)
  page.on('pageerror', e => errors.push(e))
  page.on('dialog', async d => { errors.push(new Error('原生弹窗 ' + d.type())); await d.dismiss() })
  const button = name => page.getByRole('button', { name, exact: true }).click()
  const openWorkspace = async () => {
    assert.equal(await page.locator('#main > header #project').count(), 0)
    const title = page.locator('#title')
    if (await page.locator('#titlebar [data-action=bot][aria-current=page]').count()) assert.equal(await title.count(), 0)
    else {
      // The selected session can finish loading between separate browser reads.
      const [tooltip, caption] = await title.evaluate(el => [el.getAttribute('title'), el.innerText])
      assert.equal(tooltip, caption)
    }
    await button('更多页面')
    await page.getByRole('menuitem', { name: '打开工作区', exact: true }).click()
  }
  const see = text => page.getByText(text, { exact: false }).first().waitFor()
  const entry = page.locator('#entry')
  const progress = page.locator('#main > [role=status], #main .run-dots')
  const fixedFeedback = page.locator('#main > [role=status], #main > [role=alert]')
  async function assertNoFeedback() {
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    assert.equal(await fixedFeedback.count(), 0)
  }
  const sessionRow = id => page.locator('#rail [data-action=session][data-id="' + id + '"]')
  const sessionMenu = page.getByRole('menu', { name: /^会话菜单 / })
  const contextAction = async (row, name) => {
    await row.click({ button: 'right' })
    await sessionMenu.waitFor()
    assert.deepEqual(await sessionMenu.getByRole('menuitem').allInnerTexts(), ['选择模式', '重命名', '删除'])
    await sessionMenu.getByRole('menuitem', { name, exact: true }).click()
  }
  async function send(text) { await entry.fill(text); await entry.press('Control+Enter') }
  const paste = (...names) => entry.evaluate((input, names) => {
    const clipboardData = new DataTransfer()
    clipboardData.setData('text/plain', '剪贴板文字')
    const data = document.createElement('canvas').toDataURL().split(',')[1]
    const bytes = Uint8Array.from(atob(data), c => c.charCodeAt(0))
    for (const name of names) clipboardData.items.add(new File([bytes], name, { type: 'image/png' }))
    const event = new ClipboardEvent('paste', { clipboardData, bubbles: true, cancelable: true })
    input.dispatchEvent(event)
    return { handled: event.defaultPrevented, data }
  }, names)
  const choose = async (selector, value) => {
    await page.locator(selector).click()
    await page.locator('[role=menu] [data-value="' + value + '"]').click()
  }
  const assertNoBotDispatchControls = async () => {
    assert.equal(await page.locator('#dispatchTarget').count(), 0)
    assert.equal(await page.getByRole('button', { name: '派发到项目', exact: true }).count(), 0)
    assert.equal(await page.getByText('Bot 决定', { exact: true }).count(), 0)
  }
  const checkModelControls = async () => {
    const controls = await page.locator('#composer #effort, #composer #model').evaluateAll(buttons =>
      buttons.map(button => {
        const label = button.querySelector('span')
        const range = document.createRange()
        range.selectNodeContents(label)
        return { id: button.id, rect: button.getBoundingClientRect().toJSON(), textWidth: range.getBoundingClientRect().width,
          label: label.getBoundingClientRect().toJSON(), radius: getComputedStyle(label).borderRadius }
      }))
    assert.deepEqual(controls.map(c => c.id), ['effort', 'model'])
    assert.equal(await page.locator('#effort svg').count(), 0)
    const arrow = await page.locator('#model .lucide-chevron-down').boundingBox()
    assert.ok(arrow && arrow.width === 12 && arrow.height === 12)
    assert.equal(controls[0].radius, '4px')
    assert.ok(Math.abs(controls[0].label.width - controls[0].textWidth - 12) < 1,
      '思考等级标签应按当前文字宽度左右各留 6px')
    const gap = controls[1].label.left - controls[0].label.right
    assert.ok(Math.abs(gap - 6) < 0.5, `思考等级标签与模型名应相隔 6px，实测 ${gap}px`)
    const [effort, model] = controls.map(c => c.rect)
    assert.ok(controls[1].label.right <= arrow.x)
    assert.equal(controls[1].label.left - model.left, model.right - arrow.x - arrow.width)
    assert.ok(effort.right <= model.left && Math.abs(effort.top - model.top) < 1)
    assert.ok(effort.width > 0 && model.width > 0)
    assert.ok(await page.locator('#composer').evaluate(el => el.scrollWidth <= el.clientWidth + 1))
  }
  const composerLayout = () => page.locator('#composer, #entry, #composer .controls button').evaluateAll(nodes =>
    nodes.map(node => {
      const { x, y, width, height } = node.getBoundingClientRect()
      return [node.id, getComputedStyle(node).opacity, x, y, width, height]
    }))
  const effortIs = text => page.waitForFunction(value => document.getElementById('effort')?.innerText.trim() === value, text)
  async function switchEffort(value, op = 'sessionOptions') {
    await page.locator('#effort:enabled').waitFor()
    const input = await entry.elementHandle()
    const resting = await composerLayout()
    hold = deferred()
    try {
      await Promise.all([page.waitForRequest(r => r.postDataJSON()?.op === op), choose('#effort', value)])
      await page.locator('#effort:disabled').waitFor()
      assert.ok(await page.locator('#model').isDisabled())
      assert.ok(await page.locator('#send').isDisabled())
      assert.deepEqual(await composerLayout(), resting, '等待思考等级保存时工具栏不应闪烁或跳动')
      assert.ok(await input.evaluate(node => node === document.activeElement))
    } finally {
      hold.resolve()
      hold = null
    }
    await effortIs(value ? value[0].toUpperCase() + value.slice(1) : 'Default')
    await page.locator('#effort:enabled').waitFor()
    // Text width moves only the adjoining model label. The permission,
    // effort start, entry, voice and send/stop controls must stay anchored.
    const anchors = layout => layout.map(([id, opacity, x, y, width, height]) =>
      [id, opacity, id === 'model' ? null : x, y, id === 'effort' || id === 'model' ? null : width, height])
    assert.deepEqual(anchors(await composerLayout()), anchors(resting), '切换思考等级不应移动其余按钮或输入框')
    assert.ok(await input.evaluate(node => node === document.activeElement))
    await checkModelControls()
  }
  // The access-mode popup stays within 360 px on desktop and inside the viewport when narrow.
  const rightsPopup = async () => {
    await page.locator('#rights').click()
    await page.locator('#rights[aria-expanded=true]').waitFor()
    const box = await page.evaluate(() => {
      const trigger = document.getElementById('rights')
      const panel = document.getElementById(trigger?.getAttribute('aria-controls') ?? '') ?? document.querySelector('[role=menu]')
      if (!panel) return null
      const rect = panel.getBoundingClientRect()
      return { left: rect.left, right: rect.right, width: rect.width, view: document.documentElement.clientWidth }
    })
    assert.ok(box, '#rights 没有打开弹层')
    await page.locator('#rights').click()
    await page.locator('#rights[aria-expanded=false]').waitFor()
    return box
  }
  const projectMenu = async (name, action) => {
    await page.locator('[data-action=project]').filter({hasText:name}).click({button:'right'})
    await page.locator('[role=menu] [data-value="' + action + '"]').click()
  }
  async function open(name, root, host = '') {
    if (host) await projectMenu('工程','manage')
    await choose(host ? '[data-action=addTarget]' : '[data-action=openProject]',host ? 'ssh' : 'local')
    if (host) await button('OpenSSH')
    await page.fill('#root', root + '/' + name)
    assert.equal(await page.locator('#projectName').count(), 0)
    if (host) await choose('#sshHosts', host)
    await button(host ? '连接' : '打开')
    if (!host) {
      await page.locator('#title').getByText('独立会话').waitFor()
      await page.locator('#titlebar [data-action=bot]').click()
    }
    await page.getByLabel('新建会话 ' + name, {exact:true}).waitFor()
  }
  try {
    const url = `http://127.0.0.1:${server.address().port}/`
    await page.goto(url + '#workbench')
    await see('缺少工作台令牌')
    assert.equal(count('bootstrap'), 0)
    assert.equal(count('botSnapshot'), 0)
    await page.goto(url + '#workbench/mock-token')
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    await page.locator('#effort:enabled').waitFor()
    for (const op of ['bootstrap', 'botSnapshot', 'settingsGet']) assert.equal(count(op), 1, op)
    assert.equal(count('workspaceSessions'), 0)
    assert.ok(await page.locator('#send[aria-label="发送"]').isDisabled())
    assert.deepEqual(await page.locator('#titlebar [data-action=bot][aria-current=page]').allInnerTexts(), ['QuailHarness'])
    assert.equal(await page.locator('#rail nav button, #rail [data-action=bot], #main > header #title').count(), 0)
    assert.equal(await page.locator('#rail :is([data-action=new], [data-action=inbox], #count)').count(), 0)
    assert.equal(await page.locator('#conversation').innerText(), '和 Quail Bot 对话')
    assert.equal(await page.locator('#conversation :is(h1, svg, button)').count(), 0)
    assert.equal(await entry.getAttribute('placeholder'), '输入消息…')
    await assertNoBotDispatchControls()
    assert.equal(await page.getByRole('button', { name: '收件箱' }).count(), 0)
    await page.keyboard.press('Control+i')
    assert.equal(await page.getByRole('dialog').count(), 0)
    await checkModelControls()
    assert.equal((await page.locator('#effort').innerText()).trim(), 'Default')
    await switchEffort('persistent', 'settingsSave')
    assert.equal(await page.getByRole('dialog').count(),0)
    await choose('#effort','')
    await effortIs('Default')
    await open('工程', '/git')
    await page.locator('#rail [data-workspace-id=w0] [data-action=session]').first().click()
    async function openInspector(view) {
      const toggle = view.locator('#inspect')
      await toggle.waitFor()
      if (await toggle.getAttribute('aria-expanded') === 'false') await toggle.click()
      await view.getByRole('separator', { name: '调整右侧面板宽度' }).waitFor()
    }
    await openInspector(page)
    const savedWidths = page.waitForResponse(response => {
      if (response.request().method() !== 'POST') return false
      const payload = response.request().postDataJSON()
      return payload.op === 'settingsSave' && payload.document.appearance.detailWidth === 310
    })
    await page.getByRole('separator', { name: '调整项目栏宽度' }).press('ArrowRight')
    await page.getByRole('separator', { name: '调整右侧面板宽度' }).press('ArrowLeft')
    await savedWidths
    assert.equal(settings.document.appearance.railWidth, 240)
    assert.equal(settings.document.appearance.detailWidth, 310)
    // A new host session cannot rely on the previous loopback origin's local storage.
    const reopened = await browser.newPage({ viewport: { width: 1366, height: 820 } })
    try {
      await reopened.goto(url + '#workbench/mock-token')
      await reopened.locator('#rail [data-workspace-id=w0] [data-action=session]').first().click()
      await openInspector(reopened)
      await reopened.waitForFunction(() => document.getElementById('rail')?.offsetWidth === 240 &&
        document.getElementById('detail')?.offsetWidth === 310, undefined, { timeout: 5000 })
    } finally {
      await reopened.close()
    }
    await page.locator('#titlebar [data-action=bot]').click()
    await open('资料', '/plain')
    // A catalog conflict must not look like a missing directory or empty history.
    state.workspaces[1].unavailable = '工具版本冲突'
    await page.reload()
    const unavailable = page.locator('[data-action=project][data-id="p1"]')
    if (await unavailable.getAttribute('aria-expanded') !== 'true') await unavailable.click()
    await page.getByRole('button', { name: '工具版本冲突，重试' }).waitFor()
    assert.equal(await unavailable.innerText(), '资料')
    assert.equal(await page.locator('[data-action=multiSelect]').count(), 0)
    delete state.workspaces[1].unavailable
    await button('工具版本冲突，重试')
    await page.locator('[data-workspace-id="w1"] [data-action=session]').first().waitFor()
    const projectRow = page.locator('#rail [data-project-id=p1] > div:has([data-action=project])')
    const rowColor = () => projectRow.evaluate(el => getComputedStyle(el).backgroundColor)
    await page.locator('#titlebar').hover()
    assert.equal(await unavailable.innerText(), '资料')
    const restingColor = await rowColor()
    assert.equal(await projectRow.evaluate(el => el.offsetWidth === el.parentElement.clientWidth), true)
    await unavailable.hover()
    const hoverColor = await rowColor()
    assert.notEqual(hoverColor, restingColor)
    for (const action of ['projectMenu', 'newSession']) {
      await projectRow.locator('[data-action=' + action + ']').hover()
      assert.equal(await rowColor(), hoverColor, '移入操作按钮时整行应保持高亮')
    }
    await page.locator('#titlebar').hover()
    assert.equal(await unavailable.innerText(), '资料')
    assert.equal(await rowColor(), restingColor)
    await page.locator('[data-workspace-id="w1"] [data-action=session]').first().waitFor()
    await open('远端', '/srv', 'trusted')
    const remote = page.locator('[data-workspace-id="w2"]').first()
    await remote.getByRole('img', {name:'SSH', exact:true}).waitFor()
    assert.ok(!(await remote.innerText()).includes('/srv/'))
    assert.equal(last('open').projectID, 'p0')
    const sshStatus = remote.locator('[data-action=sshTarget]')
    await sshStatus.filter({hasText:'已断开'}).click()
    await button('重连 SSH')
    await page.getByLabel('读写',{exact:true}).check()
    await button('确认重连')
    await sshStatus.filter({hasText:'可用'}).waitFor()
    await page.keyboard.press('Escape')
    await projectMenu('工程','rename')
    await page.getByLabel('项目名称').fill('工程新版')
    await button('重命名')
    await projectMenu('工程新版','manage')
    await button('设为默认')
    await page.getByRole('dialog').waitFor({ state: 'hidden' })
    assert.equal(state.projects[0].defaultWorkspaceID, 'w2')
    await page.locator('[data-workspace-id="w1"] [data-action=session]').first().click()
    await openWorkspace()
    await see('普通目录')
    await page.keyboard.press('Escape')
    const mainProject = page.locator('[data-action=project]').filter({ hasText: '工程新版' })
    if (await mainProject.getAttribute('aria-expanded') !== 'true') await mainProject.click()
    await page.locator('[data-workspace-id="w2"]').hover()
    await button('新建会话 远端')
    await page.locator('#title').getByText('独立会话').waitFor()
    await openWorkspace()
    await button('重连 SSH')
    await page.getByLabel('读写',{exact:true}).check()
    await button('确认重连')
    await page.getByText('确认重连',{exact:true}).waitFor({state:'hidden'})
    await button('快照')
    await page.getByLabel('快照名称').waitFor()
    assert.equal(await page.getByText('请选择会话后管理快照').count(), 0)
    assert.equal(calls.filter(c => c.action === 'snapshots').length, 1)
    await button('目录')
    await button('src/')
    await button('src/demo.txt')
    await see('目录内容')
    assert.equal(count('terminal'), 0)
    await page.getByLabel('终端输入').fill('pwd')
    await button('执行')
    await see('命令输出')
    await page.keyboard.press('Escape')
    assert.equal(last('terminal').workspaceID, 'w2')
    await page.locator('#titlebar [data-action=bot]').click()
    await page.locator('#titlebar [data-action=bot][aria-current=page]').waitFor()
    await assertNoBotDispatchControls()
    await send('检查工程')
    await page.locator('.dispatchLink').waitFor()
    await page.locator('#conversation [data-role=bot]').getByText('Quail Bot', { exact: true }).waitFor()
    assert.equal(last('botStream').text, '检查工程')
    assert.ok(!Object.hasOwn(last('botStream'), 'workspaceID'))
    await send('@w2 检查远端')
    await page.locator('.dispatchLink').nth(1).waitFor()
    assert.equal(last('botStream').text, '@w2 检查远端')
    assert.ok(!Object.hasOwn(last('botStream'), 'workspaceID'))
    assert.equal(await page.evaluate(() => document.activeElement.id), 'entry')
    assert.equal(await page.innerText('#detailContent'), '', '派发项不应列为子 Agent')
    await entry.fill('保留草稿')
    const priorInspections = count('inspect')
    await page.locator('.dispatchLink').first().click()
    await page.locator('#send[aria-label="停止"]:enabled').waitFor()
    assert.equal(await page.locator('#inspect').getAttribute('aria-expanded'), 'true')
    assert.equal(count('inspect'), priorInspections, '打开派发会话不能预查 Git')
    assert.equal(await page.innerText('#detailContent'), '')
    assert.equal(await page.locator('#detail').getByRole('tab').count(), 2)
    await entry.fill('追加范围')
    await page.locator('#send[aria-label="发送"] svg.lucide-arrow-up').waitFor()
    assert.equal(await page.locator('#append').count(), 0)
    await page.locator('#send').click()
    await assertNoFeedback()
    assert.equal(await entry.inputValue(), '追加范围')
    const rejected = last('control')
    await Promise.all([
      page.waitForResponse(r => r.request().postDataJSON()?.op === 'botSnapshot' && count('control') > 1),
      page.locator('#send').click(),
    ])
    assert.equal(last('control').text, '追加范围')
    assert.equal(last('control').version, rejected.version + 1)
    assert.notEqual(last('control').key, rejected.key)
    await button('接手')
    await see('交还 Bot')
    await send('直接输入')
    await see('审批实际参数')
    assert.equal(last('runControl').text, '直接输入')
    assert.equal(count('approval'), 0)
    await button('允许一次')
    const external = page.getByRole('dialog', {name:'允许读取工作区外的文件？'})
    await external.getByText('/outside/report.md', {exact:true}).waitFor()
    await external.getByRole('button', {name:'本会话允许读取此文件'}).click()
    await see('check timeout')
    await page.getByRole('button', { name: /拒绝（[0-9]+ 秒）/ }).waitFor()
    await see('审批已超时，操作未执行')
    assert.equal(count('approval'), 2)
    await see('真实终答')
    await page.locator('#titlebar [data-action=bot]').click()
    assert.equal(await entry.inputValue(), '保留草稿')
    await page.locator('[data-action=project]').filter({hasText:'资料'}).hover()
    historyHold = deferred()
    const toolbar = () => page.locator('#composer #attach, #composer #usage, #composer #rights').evaluateAll(elements =>
      elements.map(el => [el.id, el.getBoundingClientRect().x, el.getBoundingClientRect().y,
        el.id === 'attach' ? getComputedStyle(el).opacity : '']))
    let loading
    try {
      await button('新建会话 资料')
      await page.locator('#title').getByText('独立会话').waitFor()
      await page.locator('#attach:disabled').waitFor()
      assert.equal((await paste('禁止添加.png')).handled, false)
      loading = await toolbar()
      assert.deepEqual(loading.map(row => row[0]), ['attach', 'usage', 'rights'])
    } finally {
      historyHold.resolve()
      historyHold = null
    }
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    assert.deepEqual(await toolbar(), loading, '历史加载时加号的透明度和工具栏坐标要保持稳定')
    // A session created from a project row belongs to that project's own workspace.
    const current = page.locator('#rail [data-action=session][aria-current=page]')
    assert.equal(last('create').workspaceID, 'w1')
    assert.equal(await current.getAttribute('data-workspace-id'), 'w1')
    const rights = await rightsPopup()
    assert.ok(rights.width <= 360, `访问模式弹层宽 ${rights.width}`)
    assert.ok(rights.left >= 0 && rights.right <= rights.view, `访问模式弹层越界 ${rights.left}–${rights.right}/${rights.view}`)
    // A narrow composer with a draft must stay put, without a transcript read.
    await page.setViewportSize({ width: 390, height: 760 })
    await page.waitForFunction(() => document.getElementById('rail').inert)
    await entry.fill('思考等级切换前的草稿')
    const article = await page.locator('#conversation').elementHandle()
    assert.ok(await page.locator('#attach').isVisible())
    for (const label of ['解释当前差异', '为改动补充测试', '整理合并前检查项']) {
      assert.equal(await page.getByRole('button', { name: label }).count(), 0)
    }
    const messages = count('messages')
    await switchEffort('high')
    const idle = state.sessions.find(row => row.id === last('sessionOptions').sessionID)
    assert.equal(idle.workspaceID, 'w1')
    assert.equal(idle.reasoningEffort, 'high')
    assert.equal(idle.sessionVersion, 2)
    const writes = count('sessionOptions')
    await choose('#effort', 'high')
    await choose('#effort', '')
    await effortIs('Default')
    assert.equal(count('sessionOptions'), writes + 1)
    assert.equal(last('sessionOptions').version, 2)
    assert.equal(last('sessionOptions').reasoningEffort, '')
    assert.ok(!Object.hasOwn(idle, 'reasoningEffort'))
    assert.equal(count('messages'), messages, '切换思考等级不应重拉消息')
    assert.ok(await article.evaluate(node => node === document.getElementById('conversation')))
    assert.equal(await entry.inputValue(), '思考等级切换前的草稿')
    await page.setViewportSize({ width: 1366, height: 820 })
    await button('更多页面')
    await page.getByText('本会话的文件授权', {exact:true}).click()
    await see('/other/notes.txt')
    await page.getByRole('dialog').getByRole('button', {name:'撤销',exact:true}).click()
    await see('没有已授权的区外文件')
    assert.equal(count('revokeFileRead'), 1)
    await page.keyboard.press('Escape')
    await openWorkspace()
    await button('快照')
    await page.getByLabel('快照名称').fill('保存点')
    await button('保存快照')
    await button('预演恢复')
    await see('删除 · new.txt')
    await button('取消恢复')
    assert.equal(calls.filter(c => c.action === 'restore').length, 0)
    await button('预演恢复')
    await button('确认恢复整个工作区')
    await see('恢复前版本已备份')
    await page.keyboard.press('Escape')
    assert.equal(calls.filter(c => c.action === 'restore').length, 1)
    await entry.fill('开始流式')
    const pasteHistory = page.getByRole('button', { name: '粘贴历史', exact: true })
    assert.equal((await paste()).handled, false, '文字粘贴应由输入框原生处理')
    assert.equal(await pasteHistory.count(), 0)
    const { handled, data } = await paste('截图.png', '')
    assert.ok(handled)
    const previews = page.locator('#attachments img')
    await previews.nth(1).waitFor()
    assert.equal(await previews.count(), 2)
    assert.equal(await pasteHistory.count(), 0)
    await button('移除 截图.png')
    assert.equal(await previews.count(), 1)
    await previews.evaluate(img => img.decode())
    assert.equal(await entry.inputValue(), '开始流式')
    assert.equal(count('send'), 0)
    await entry.press('Control+Enter')
    await assertNoFeedback()
    assert.equal(await entry.inputValue(), '开始流式')
    assert.equal(await previews.count(), 1)
    assert.deepEqual(last('send').attachments, [{ name: '粘贴图片.png', mime: 'image/png', data }])
    assert.equal(count('send'), 1)
    await entry.press('Control+Enter')
    await see('片段预览')
    assert.equal(await fixedFeedback.count(), 0)
    assert.deepEqual(last('send').attachments, calls.find(c => c.op === 'send').attachments)
    assert.equal(await previews.count(), 0)
    assert.equal(await page.locator('#conversation p').last().innerText(), '片段预览')
    await see('正在核对执行范围')
    const options = count('sessionOptions')
    await switchEffort('high')
    assert.equal(await page.getByText('下轮生效').count(), 0)
    assert.ok(!(await page.locator('#effort').getAttribute('title')).includes('下轮生效'))
    assert.equal(count('sessionOptions'), options + 1)
    assert.equal(last('sessionOptions').runID, 'stream')
    assert.equal(last('sessionOptions').reasoningEffort, 'high')
    await see('建议给函数补上返回类型')
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    assert.equal(count('sessionOptions'), options + 1)
    assert.equal((await page.locator('#effort').innerText()).trim(), 'High')
    assert.equal(count('send'), 2)
    assert.equal(last('watch').after, 5)
    const conversation = page.locator('#conversation')
    const thinking = conversation.locator('[data-action=summary]')
    const batches = conversation.locator('[data-action=steps]')
    assert.equal(await thinking.count(), 2)
    assert.equal(await thinking.first().getAttribute('aria-expanded'), 'false')
    assert.equal(await batches.count(), 2)
    assert.deepEqual(await batches.evaluateAll(nodes => nodes.map(n => n.getAttribute('aria-expanded'))), ['false', 'false'])
    assert.deepEqual(await conversation.locator('button[data-action=summary], button[data-action=steps], button[data-action=step]:visible:not([aria-hidden=true] *), p').evaluateAll(nodes => nodes.filter(n => n.textContent === '开始核查项目' || n.dataset.action).map(n => n.dataset.action || n.textContent)),
      ['summary', '开始核查项目', 'step', 'summary', 'steps', 'steps'])
    const gaps = await conversation.locator('button[data-action=summary], button[data-action=steps]').evaluateAll(nodes => {
      const [, summary, first, second] = nodes.map(n => n.getBoundingClientRect())
      return [first.top - summary.bottom, second.top - first.bottom]
    })
    assert.equal(gaps[0], gaps[1], '纯空白文本不应增加思考与操作过程的间距')
    assert.equal(count('reasoningDetail'), 0)
    await thinking.first().click()
    await see('先确认会话边界')
    await see('长记录末尾')
    assert.equal(count('reasoningDetail'), 1)
    const starts = await conversation.locator('button:is([data-action="steps"],[data-action="summary"])').evaluateAll(nodes =>
      nodes.map(button => [button, button.querySelector('svg'), button.querySelector('span')].map(el => el.getBoundingClientRect().left)))
    assert.equal(starts.length, 4)
    for (const start of starts.slice(1)) assert.deepEqual(start, starts[0])
    await batches.first().click()
    assert.equal(await batches.last().getAttribute('aria-expanded'), 'false')
    await batches.last().click()
    await conversation.locator('[data-action="step"]').nth(2).click()
    await see('1 test failed')
    await conversation.locator('pre code .hljs-keyword').first().waitFor()
    assert.equal(await conversation.locator('.qh-markdown img, img[src=x]').count(), 0)
    assert.equal(await conversation.locator('[data-action="step"]').count(), 5)
    await see('快照跳过了 2 个文件')
    assert.equal(await conversation.getByText(/若因沙箱限制失败/).count(), 1)
    await see('快照未完成')
    await see('自动快照已关闭')
    await conversation.locator('[data-action=steps]').filter({ hasText: '1 项异常' }).waitFor()
    assert.equal(await page.innerText('#detailContent'), '', '后台命令和普通子任务不应进入任务栏')
    if (process.env.QH_ACTIVITY_SCREEN) {
      await page.setViewportSize({ width: 1366, height: 940 })
      await page.mouse.move(200, 15)
      await page.waitForTimeout(420)
      await page.screenshot({ path: process.env.QH_ACTIVITY_SCREEN })
    }
    await page.setViewportSize({ width: 390, height: 760 })
    await page.locator('#send').waitFor()
    await page.waitForFunction(() => document.getElementById('rail').inert)
    await checkModelControls()
    const narrow = await rightsPopup()
    assert.ok(narrow.left >= 0 && narrow.right <= narrow.view + 0.5, `窄屏访问模式弹层越界 ${narrow.left}–${narrow.right}/${narrow.view}`)
    if (process.env.QH_ACTIVITY_SCREEN) {
      await page.waitForTimeout(400)
      await page.screenshot({ path: process.env.QH_ACTIVITY_SCREEN + '.narrow.png' })
    }
    assert.ok(await page.locator('#conversation').evaluate(el => el.scrollWidth <= el.clientWidth + 1))
    await page.setViewportSize({ width: 335, height: 760 })
    await checkModelControls()
    const tight = await rightsPopup()
    assert.ok(tight.left >= 0 && tight.right <= tight.view + 0.5, `窄屏访问模式弹层越界 ${tight.left}–${tight.right}/${tight.view}`)
    await page.setViewportSize({ width: 1366, height: 820 })
    await page.reload()
    const image = conversation.getByRole('button', { name: '预览 粘贴图片.png' })
    await image.scrollIntoViewIfNeeded()
    await image.click()
    await page.getByRole('dialog').locator('img').evaluate(img => img.decode())
    await button('添加到草稿')
    await previews.waitFor()
    assert.equal(await previews.getAttribute('src'), `data:image/png;base64,${data}`)
    assert.equal(count('send'), 2)
    await button('移除 粘贴图片.png')
    await page.locator('#rail section [data-action=search]').click()
    await page.fill('#searchField', '检查远端')
    await page.locator('[data-action=pickSearch]').filter({ hasText: '检查远端' }).click()
    await page.locator('#title').getByText('检查远端', { exact: true }).waitFor()
    await page.locator(`#rail [data-action=session][data-id="${idle.id}"]`).click()
    await image.waitFor()
    const activeSession = page.locator('#rail [data-action=session][aria-current=page]')
    await activeSession.hover()
    await Promise.all([page.waitForResponse(r => r.request().postDataJSON()?.op === 'deleteConfirm'),
      activeSession.locator('..').getByRole('button', {name:'删除 独立会话'}).click()])
    const deletions = page.getByRole('dialog', {name:'删除会话'})
    // A terminal uncertain result is directly removable. A change after preview
    // skips the target and keeps the active conversation, without a modal.
    await assertNoFeedback()
    await page.getByRole('dialog').waitFor({ state: 'hidden' })
    assert.equal(count('deleteConfirm'), 1)
    // Both projects need to be visible for the cross-project selection.
    const otherProject = page.locator('#rail [data-action=project]').filter({ hasText: '工程新版' })
    if (await otherProject.getAttribute('aria-expanded') !== 'true') await otherProject.click()
    await see('会话已更改，请重新预览')
    await button('关闭删除提示')
    await contextAction(page.locator('[data-action=session][title="检查工程"]'), '选择模式')
    assert.ok(await page.getByLabel('选择 检查工程').isChecked())
    await page.getByLabel('选择 检查远端').check()
    await button('删除所选 (2)')
    await see('仍在运行')
    assert.ok(await deletions.getByRole('checkbox').last().isDisabled())
    assert.ok(!(await deletions.innerText()).includes('running'))
    assert.equal(await page.evaluate(() => document.activeElement.textContent), '取消')
    await button('取消')
    await page.locator('#titlebar [data-action=bot]').click()
    await send('删掉')
    await see('仍在运行')
    assert.equal(count('deleteConfirm'), 1)
    await button('确认删除 (1)')
    await deletions.waitFor({ state: 'hidden' })
    await assertNoFeedback()
    assert.equal(count('deleteConfirm'), 2)

    // Running is independent from the engine's need to retire a checkpoint.
    const baseSession = { version: 1, sessionVersion: 1, modelID: 'm0', permission: '工作区读写', runID: '' }
    state.sessions.push(
      { ...baseSession, id: 'single-stopped', workspaceID: 'w1', title: '单独停止会话', state: 'Cancelled', runID: 'stopped' },
      { ...baseSession, id: 'single-unknown', workspaceID: 'w1', title: '结果未确认会话', state: 'Unknown' },
      { ...baseSession, id: 'wait-approval', workspaceID: 'w1', title: '等待审批会话', state: 'Running', waitReason: 'approval', runID: 'approval' },
      { ...baseSession, id: 'wait-input', workspaceID: 'w2', title: '等待输入会话', state: 'Running', waitReason: 'input', runID: 'input' },
      { ...baseSession, id: 'stopped-job', workspaceID: 'w1', title: '停止后后台作业仍在运行', state: 'Cancelled' },
      { ...baseSession, id: 'blocked-stop', workspaceID: 'w1', title: '停止未确认记录', state: 'CancelRequested' },
      { ...baseSession, id: 'stop-run', workspaceID: 'w1', title: '运行中待删会话', state: 'Running', runID: 'active' },
      { ...baseSession, id: 'keep-running', workspaceID: 'w1', title: '不可停运行会话', state: 'Running' },
      { ...baseSession, id: 'plain-mix', workspaceID: 'w1', title: '普通待删会话', state: 'Idle' },
      { ...baseSession, id: 'direct-idle', workspaceID: 'w1', title: '直接删除会话', state: 'Idle' },
      { ...baseSession, id: 'stopped-mix', workspaceID: 'w2', title: '跨区已停止待删', state: 'Cancelled' },
      { ...baseSession, id: 'discard-mix', workspaceID: 'w2', title: '跨区未知结果', state: 'Idle' },
      { ...baseSession, id: 'partial', workspaceID: 'w1', title: '部分结果', state: 'Partial', runID: 'partial' },
    )
    deleteMode = 'stop'
    // Independent stop decisions below reuse the same simulated workspace snapshot.
    const loadStopFixture = async () => {
      await page.reload()
      await page.locator('#composer[aria-busy=false] #send').waitFor()
      for (const name of ['资料', '工程新版']) {
        const projectButton = page.locator('#rail [data-action=project]').filter({ hasText: name })
        if (await projectButton.getAttribute('aria-expanded') !== 'true') await projectButton.click()
      }
    }
    await loadStopFixture()
    // Even when the thumb fades, its track must not intercept row actions or resizing.
    await page.setViewportSize({ width: 1366, height: 480 })
    const longRow = sessionRow('stop-run')
    await longRow.evaluate(el => el.scrollIntoView({ block: 'center' }))
    await longRow.hover()
    const trash = longRow.locator('..').locator('[data-action=deleteSession]')
    const track = page.locator('.window-scrollbars [data-scrollbar=vertical]')
    await track.waitFor({ state: 'visible' })
    const trackBox = await track.boundingBox()
    const trashBox = await trash.boundingBox()
    const divider = await page.locator('#rail [role=separator]').boundingBox()
    const railEdge = await page.locator('#rail').evaluate(el => el.getBoundingClientRect().right)
    const rowBox = await longRow.boundingBox()
    assert.equal(railEdge - rowBox.x - rowBox.width, 8)
    assert.equal(trackBox.width, 8)
    assert.ok(trashBox.x + trashBox.width < trackBox.x, '滚动条不能覆盖会话删除按钮')
    assert.ok(trackBox.x + trackBox.width <= divider.x, '滚动条和调宽手柄应分开')
    await page.mouse.move(trashBox.x + trashBox.width - 2, trashBox.y + trashBox.height / 2)
    assert.ok(await trash.evaluate(el => el.matches(':hover')), '删除按钮的右边缘应可直接操作')
    const thumb = track.locator('.q-thumb')
    const thumbBox = await thumb.boundingBox()
    const thumbColor = () => thumb.evaluate(el => getComputedStyle(el).backgroundColor)
    const originalColor = await thumbColor()
    assert.equal(thumbBox.x + thumbBox.width, railEdge, '滑块贴齐侧栏右边缘')
    await thumb.hover()
    assert.equal((await thumb.boundingBox()).width, thumbBox.width)
    assert.equal(await thumbColor(), originalColor)
    await page.mouse.down()
    await page.mouse.move(railEdge - 2, thumbBox.y + thumbBox.height / 2 - 12, { steps: 3 })
    assert.equal((await thumb.boundingBox()).width, thumbBox.width)
    assert.equal(await thumbColor(), originalColor)
    await page.mouse.up()
    await page.locator('#rail [role=separator]').hover()
    await page.setViewportSize({ width: 1366, height: 1600 })
    await page.waitForFunction(() => {
      const list = document.querySelector('#rail .project-list')
      return list.scrollHeight === list.clientHeight
    })
    assert.equal((await longRow.boundingBox()).width, rowBox.width, '滚动条消失时会话行宽度保持不变')
    assert.equal((await trash.boundingBox()).x, trashBox.x, '滚动条消失时删除按钮位置保持不变')
    await page.setViewportSize({ width: 1366, height: 820 })
    await page.locator('#titlebar').hover()
    for (const id of ['single-stopped', 'wait-approval', 'wait-input', idle.id]) {
      const row = sessionRow(id)
      await row.waitFor()
      assert.equal(await row.getByRole('img').count(), 0)
    }
    for (const [id, name] of [['stop-run', '运行中'], ['partial', '部分完成']]) {
      const row = sessionRow(id)
      const icon = row.getByRole('img', { name })
      await icon.waitFor()
      await row.hover()
      assert.equal(await row.getByRole('img').count(), 0)
      await row.locator('..').locator('[data-action=deleteSession]').hover()
      assert.equal(await row.getByRole('img').count(), 0)
      await page.locator('#titlebar').hover()
      await icon.waitFor()
    }
    await sessionRow('partial').click()
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    assert.equal(await progress.count(), 0)
    await page.locator('#titlebar [data-action=bot]').click()
    const stopDialog = page.getByRole('dialog', { name: '删除会话' })
    const stopOnlyButton = stopDialog.getByRole('button', { name: '停止并删除 (1)', exact: true })
    const clickTrash = async id => {
      const row = sessionRow(id)
      await row.hover()
      await row.locator('..').locator('[data-action=deleteSession]').click()
    }
    const clickBatch = async titles => {
      await contextAction(page.locator(`[data-action=session][title="${titles[0]}"]`), '选择模式')
      assert.ok(await page.getByLabel('选择 ' + titles[0], { exact: true }).isChecked())
      for (const title of titles.slice(1)) await page.getByLabel('选择 ' + title, { exact: true }).check()
      await page.locator('#rail [data-action="deleteSelected"]').click()
    }
    const itemBox = title => stopDialog.locator('label').filter({ hasText: title }).getByRole('checkbox')
    let confirmed = count('deleteConfirm')
    const confirmOnce = async (decision, sessionIDs, perform) => {
      expectedConfirm = { decision, sessionIDs }
      await Promise.all([page.waitForResponse(r => r.request().postDataJSON()?.op === 'deleteConfirm'), perform()])
      assert.equal(expectedConfirm, null)
      assert.equal(count('deleteConfirm'), ++confirmed)
      await stopDialog.waitFor({ state: 'hidden' })
    }
    const beforeDirect = calls.length
    await confirmOnce(undefined, ['single-stopped'], () => clickTrash('single-stopped'))
    await confirmOnce('delete_selected', ['single-unknown'], () => clickTrash('single-unknown'))
    await confirmOnce('delete_selected', ['plain-mix', 'stopped-mix', 'wait-approval', 'wait-input', 'discard-mix'], () =>
      clickBatch(['普通待删会话', '跨区已停止待删', '等待审批会话', '等待输入会话', '跨区未知结果']))
    await assertNoFeedback()
    assert.ok(!calls.slice(beforeDirect).some(c => ['runControl', 'control', 'send', 'approval'].includes(c.op)))
    await Promise.all([page.waitForResponse(r => r.request().postDataJSON()?.op === 'deletePreview'), clickTrash('blocked-stop')])
    await see('正在停止，请稍后再试')
    await assertNoFeedback()
    assert.equal(await stopDialog.count(), 0)
    assert.equal(count('deleteConfirm'), confirmed)

    for (const close of ['取消', '关闭', 'Escape']) {
      await clickTrash(close === 'Escape' ? 'stopped-job' : 'stop-run')
      await stopOnlyButton.waitFor()
      assert.ok(await stopOnlyButton.isEnabled())
      await stopDialog.getByText(/先停止 1 个会话中的任务/).waitFor()
      if (close === 'Escape') await page.keyboard.press('Escape')
      else await stopDialog.getByRole('button', { name: close, exact: true }).click()
      await stopDialog.waitFor({ state: 'hidden' })
      assert.equal(count('deleteConfirm'), confirmed)
    }
    await clickTrash('stop-run')
    await stopOnlyButton.waitFor()
    await confirmOnce('stop_and_delete', ['stop-run'], () => stopOnlyButton.click())

    const mixedTitles = ['运行中待删会话', '不可停运行会话', '普通待删会话', '跨区已停止待删', '跨区未知结果']
    const openMixedDelete = async titles => {
      await loadStopFixture()
      await clickBatch(titles)
      await stopDialog.getByRole('button', { name: /删除 \(/ }).first().waitFor()
    }
    // One dialog for the batch. Only the active item counts towards the warning.
    await openMixedDelete(mixedTitles)
    const mixedSubmit = stopDialog.getByRole('button', { name: '停止并删除 (4)', exact: true })
    assert.ok(await mixedSubmit.isEnabled())
    await stopDialog.getByText(/先停止 1 个会话中的任务/).waitFor()
    assert.ok(await itemBox('不可停运行会话').isDisabled() && !await itemBox('不可停运行会话').isChecked())
    assert.ok((await itemBox('不可停运行会话').locator('..').innerText()).includes('任务仍在运行，请等它完成'))
    assert.ok(await itemBox('跨区未知结果').isChecked() && await itemBox('跨区已停止待删').isChecked())
    await stopDialog.getByRole('button', { name: '取消', exact: true }).click()
    await stopDialog.waitFor({ state: 'hidden' })
    assert.equal(count('deleteConfirm'), confirmed)
    await openMixedDelete(mixedTitles)
    await itemBox('运行中待删会话').uncheck()
    const ordinary = stopDialog.getByRole('button', { name: '确认删除 (3)', exact: true })
    await ordinary.waitFor()
    assert.equal(await stopDialog.getByText(/先停止/).count(), 0)
    await confirmOnce('delete_selected', ['plain-mix', 'stopped-mix', 'discard-mix'], () => ordinary.click())
    await openMixedDelete(mixedTitles)
    await confirmOnce('stop_and_delete', ['stop-run', 'plain-mix', 'stopped-mix', 'discard-mix'], () => mixedSubmit.click())
    await openMixedDelete(['运行中待删会话', '跨区已停止待删'])
    const crossStop = stopDialog.getByRole('button', { name: '停止并删除 (2)', exact: true })
    await confirmOnce('stop_and_delete', ['stop-run', 'stopped-mix'], () => crossStop.click())
    deleteMode = 'default'

    // Idle single-session trash clicks delete immediately without opening the dialog.
    const directRow = page.locator('#rail [data-action=session][data-id="direct-idle"]')
    await directRow.waitFor()
    await directRow.hover()
    const directConfirms = count('deleteConfirm')
    await directRow.locator('..').getByRole('button', { name: '删除 直接删除会话' }).click()
    await directRow.waitFor({ state: 'detached' })
    assert.equal(count('deleteConfirm'), directConfirms + 1)
    assert.equal(await page.getByRole('dialog', { name: '删除会话' }).count(), 0)
    assert.equal(state.sessions.some(s => s.id === 'direct-idle'), false)

    await send('并发追加验证')
    await see('原回复')
    await assertNoBotDispatchControls()
    const editWhile = async (text, marker) => {
      controlHold = deferred()
      try {
        await send(text)
        await marker.waitFor()
        assert.equal(await entry.inputValue(), text)
      } finally {
        controlHold.resolve()
      }
      await page.locator('#composer[aria-busy=false] #send').waitFor()
    }
    await editWhile('保留补充', conversation.getByText('其他窗口已更新'))
    await assertNoFeedback()
    assert.equal(await progress.count(), 0)
    assert.equal(await entry.inputValue(), '保留补充')
    await editWhile('保留补充', conversation.getByText('补充后新回答'))
    await page.waitForFunction(() => document.getElementById('entry').value === '')
    await see('补充后新思考')
    await see('补充后新回答')
    await editWhile('最后一条草稿', conversation.getByText('回复已完成'))
    await assertNoFeedback()
    assert.equal(await entry.inputValue(), '最后一条草稿')

    const botInputs = conversation.locator('[data-role=user] p')
    assert.deepEqual((await botInputs.allInnerTexts()).slice(-2), ['并发追加验证', '保留补充'])
    await assertNoBotDispatchControls()
    assert.equal(await entry.inputValue(), '最后一条草稿')

    // Stopping the home turn drops unfinished output. A new input starts a fresh stream.
    let previousBotKey
    for (const text of ['首页停止验证', '首页停止后继续']) {
      await send(text)
      await see('原回复')
      const { key } = last('botStream')
      assert.ok(key && key !== previousBotKey)
      previousBotKey = key
      await page.locator('#send[aria-label="停止"]:enabled').click()
      await page.locator('#composer[aria-busy=false] #send[aria-label="发送"]:disabled').waitFor()
      assert.equal(last('botControl').action, 'cancel')
      assert.equal(last('botControl').runID, key)
      await conversation.getByText(text, { exact: true }).waitFor()
      assert.equal(await conversation.getByText('原回复', { exact: true }).count(), 0)
    }
    assert.deepEqual((await botInputs.allInnerTexts()).slice(-2), ['首页停止验证', '首页停止后继续'])

    // Reload the fixture without a default model, then try to create from an existing session.
    state.model = settings.model = '未配置模型'
    settings.document.catalog.defaultModel = ''
    settings.document.catalog.providers[0].models[0].vision = false
    await page.reload()
    const project = page.locator('[data-action=project]').filter({ hasText: '资料' })
    if (await project.getAttribute('aria-expanded') !== 'true') await project.click()
    await page.locator('#rail [data-action=session][data-workspace-id=w1]').first().click()
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    await entry.fill('未发送草稿')
    await paste('截图.png')
    await assertNoFeedback()
    assert.equal(await previews.count(), 0)
    const creates = count('create')
    const selected = await current.getAttribute('data-id')
    await project.hover()
    await button('新建会话 资料')
    await assertNoFeedback()
    assert.equal(count('create'), creates)
    assert.equal(await page.locator('#titlebar [data-action=bot]').getAttribute('aria-current'), null)
    assert.equal(await current.getAttribute('data-id'), selected)
    assert.equal(await current.getAttribute('data-workspace-id'), 'w1')
    assert.equal(await page.locator('#title').innerText(), '独立会话')
    assert.equal(await entry.inputValue(), '未发送草稿')

    // Independently degradable sessions must remain selectable in one project.
    const openRow = id => sessionRow(id).click()
    const regular = await current.getAttribute('data-id')
    const base = { workspaceID: 'w1', version: 1, sessionVersion: 1, runID: '', state: 'Idle' }
    state.sessions.push({ ...base, id: 'history-readonly', title: '只读记录', historyOnly: true },
      { ...base, id: 'history-local', title: '历史待清理', historyOnly: true },
      { ...base, id: 'history-cold', workspaceID: 'w0', title: '另一项目冷启动会话', verified: false },
      { ...base, id: 'broken-history', title: '无法读取的记录' })
    await page.reload()
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    await entry.fill('留在正常会话里的草稿')
    const before = calls.length
    await openRow('history-readonly')
    await see('可回看的历史回答')
    await see('此会话仅供查看')
    assert.equal(await page.locator('#composer').count(), 0)
    await page.locator('#conversation [data-action=summary]').click()
    await see('历史思考')
    await page.keyboard.press('Control+Enter')
    await openRow('broken-history')
    await see('此会话加载失败')
    assert.equal(await entry.count(), 0)
    assert.equal(await page.getByText('可回看的历史回答').count(), 0)
    const reads = count('messages')
    await Promise.all([page.waitForResponse(r => r.request().postDataJSON()?.op === 'messages'), button('重试')])
    assert.equal(count('messages'), reads + 1)
    await openRow(regular)
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    assert.equal(await entry.inputValue(), '留在正常会话里的草稿')
    assert.ok(!calls.slice(before).some(c => ['send', 'runControl', 'approval', 'watch', 'sessionOptions'].includes(c.op)))

    const readonlyRow = sessionRow('history-readonly')
    await readonlyRow.press('Shift+F10')
    await sessionMenu.waitFor()
    assert.equal(await page.evaluate(() => document.activeElement.innerText), '选择模式')
    await page.keyboard.press('ArrowDown')
    assert.equal(await page.evaluate(() => document.activeElement.innerText), '重命名')
    if (process.env.QH_SESSION_SCREEN) await page.screenshot({ path: process.env.QH_SESSION_SCREEN })
    await page.keyboard.press('Escape')
    assert.ok(await readonlyRow.evaluate(el => el === document.activeElement))
    assert.equal(await current.getAttribute('data-id'), regular)
    const editTitle = page.getByRole('textbox', { name: '会话名称', exact: true })
    await contextAction(readonlyRow, '重命名')
    await editTitle.fill('   ')
    await editTitle.press('Enter')
    await see('会话名称不能为空')
    await editTitle.press('Escape')
    assert.equal(count('renameSession'), 0)
    await contextAction(readonlyRow, '重命名')
    state.sessions.find(s => s.id === 'history-readonly').sessionVersion++
    await editTitle.fill('冲突后保留输入')
    await editTitle.press('Enter')
    await see('会话已更改，请按 Esc')
    assert.equal(await editTitle.inputValue(), '冲突后保留输入')
    await editTitle.press('Escape')
    await contextAction(readonlyRow, '重命名')
    await editTitle.fill('  历史文档归档  ')
    await editTitle.press('Enter')
    await readonlyRow.getByText('历史文档归档').waitFor()
    assert.equal(await current.getAttribute('data-id'), regular)
    await page.keyboard.press('Control+k')
    await page.fill('#searchField', '历史文档归档')
    await page.locator('[data-action=pickSearch]').filter({ hasText: '历史文档归档' }).waitFor()
    await page.keyboard.press('Escape')
    await contextAction(sessionRow(regular), '重命名')
    await editTitle.fill('当前会话标题')
    await editTitle.press('Enter')
    await page.locator('#title').getByText('当前会话标题').waitFor()
    await page.waitForFunction(() => document.title.startsWith('当前会话标题'))
    if (await otherProject.getAttribute('aria-expanded') !== 'true') await otherProject.click()
    await contextAction(sessionRow('history-cold'), '选择模式')
    assert.ok(await page.getByLabel('选择 另一项目冷启动会话').isChecked())
    await page.keyboard.press('Escape')
    await page.locator('[data-action=deleteSelected]').waitFor({ state: 'detached' })
    await clickBatch(['历史待清理', '另一项目冷启动会话'])
    await sessionRow('history-local').waitFor({ state: 'detached' })
    await sessionRow('history-cold').waitFor({ state: 'detached' })
    assert.deepEqual(last('deleteConfirm').targets.map(t => `${t.workspaceID}/${t.sessionID}`).sort(), ['w0/history-cold', 'w1/history-local'])
    assert.equal(await entry.inputValue(), '留在正常会话里的草稿')
    assert.equal(await current.getAttribute('data-id'), regular)
    await readonlyRow.click()
    await see('此会话仅供查看')
    await contextAction(readonlyRow, '删除')
    await readonlyRow.waitFor({ state: 'detached' })
    await page.locator('#titlebar [data-action=bot][aria-current=page]').waitFor()
    assert.deepEqual(last('deleteConfirm').targets, [{ workspaceID: 'w1', sessionID: 'history-readonly' }])
    await openRow(regular)
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    assert.equal(await entry.inputValue(), '留在正常会话里的草稿')

    // A failure is part of run history, not an HTTP error that blocks resending.
    failureHold = deferred()
    try {
      await Promise.all([page.waitForResponse(r => r.request().postDataJSON()?.op === 'watch'), send('运行失败验证')])
      await conversation.locator('.run-dots').waitFor()
      await assertNoFeedback()
      assert.equal(await conversation.getByText('未完成的半截回复').count(), 0)
      assert.equal(await conversation.getByText(/HTTP 429/).count(), 0)
      await page.locator('#send[aria-label="停止"]:enabled').waitFor()
      assert.equal(await entry.getAttribute('placeholder'), '输入消息，@ 引用文件…')
      await entry.fill('失败时保留这条草稿')
    } finally {
      failureHold.resolve()
      failureHold = null
    }
    const failure = conversation.getByRole('alert').filter({ hasText: '运行失败 · 模型服务限制了请求（HTTP 429）' })
    const fixedFailure = page.locator(':is([role=alert],[role=status]):not(#conversation *)')
      .filter({ hasText: /运行失败|HTTP 429|grep 不支持参数/ })
    await failure.waitFor()
    assert.equal(await fixedFailure.count(), 0)
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    assert.equal(await entry.inputValue(), '失败时保留这条草稿')
    await page.reload()
    await failure.waitFor()
    assert.equal(await fixedFailure.count(), 0)
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    failureHold = deferred()
    try {
      await send('失败后重试')
      await see('恢复中的预览')
      assert.equal(await failure.count(), 1)
    } finally {
      failureHold.resolve()
      failureHold = null
    }
    await see('真实终答')
    for (const reload of [false, true]) {
      if (reload) await page.reload()
      await see('真实终答')
      assert.equal(await failure.count(), 0)
      assert.equal(await conversation.getByText(/HTTP 429/).count(), 0)
      assert.equal(await page.getByText(/正在重试模型请求/).count(), 0)
      const unknown = conversation.getByRole('alert').filter({ hasText: '结果未知' })
      assert.deepEqual(await unknown.allTextContents(), ['结果未知，请先核实已执行的操作。'])
      assert.match(await conversation.innerText(), /检查中断的操作.*结果未知.*推理超时验证/s)
      const idle = conversation.getByRole('alert').filter({ hasText: 'QH-T02' })
      assert.deepEqual(await idle.allTextContents(), ['超时（QH-T02）'])
      assert.equal(await fixedFailure.count(), 0)
      assert.equal(await conversation.getByText('运行失败验证', { exact: true }).count(), 1)
      assert.match(await conversation.innerText(), /原来的问题.*原来的回复.*运行失败验证.*失败之前已检查文件.*失败后重试.*真实终答/s)
    }

    // The same tool can appear twice. Only its failed call owns the error.
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    await send('工具参数验证')
    const searches = conversation.locator('[data-action=step][data-tool=grep]')
    const detail = conversation.getByText('grep 不支持参数 path', { exact: true })
    const verifySearchFailure = async () => {
      await conversation.locator('[data-action=steps]').filter({ hasText: '1 项异常' }).waitFor()
      await conversation.locator('[data-action=steps]').click()
      await searches.nth(1).waitFor()
      assert.deepEqual(await searches.evaluateAll(nodes => nodes.map(el => el.getAttribute('aria-expanded'))), ['false', 'false'])
      assert.equal(await detail.isVisible(), false)
      assert.equal(await fixedFailure.count(), 0)
      await searches.first().click()
      assert.equal(await detail.isVisible(), false)
      await searches.nth(1).click()
      await detail.waitFor()
      assert.equal(await fixedFailure.count(), 0)
      await searches.nth(1).click()
      await detail.waitFor({ state: 'hidden' })
    }
    await verifySearchFailure()
    await page.reload()
    await verifySearchFailure()
    // A queued command can start without a stream event. Its group label must survive the refresh.
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    await send('并行验证')
    await conversation.locator('[data-action=steps]').filter({ hasText: '8 步' }).filter({ hasText: '5 项异常' }).click()
    await conversation.locator('[data-action=step]').filter({ hasText: 'slow' }).getByText('已超时').waitFor()
    await conversation.locator('[data-action=step]').filter({ hasText: 'interrupted' }).getByText('已停止').waitFor()
    await conversation.locator('[data-action=step]').filter({ hasText: 'truncated' }).getByText('失败').waitFor()
    await conversation.locator('[data-tool=job_output]').getByText('退出码 7').waitFor()
    const compiler = conversation.locator('[data-action=step]').filter({ hasText: 'compiler' })
    await compiler.getByText('退出码 2').click()
    const stderr = conversation.locator('pre[aria-label=标准错误]')
    await stderr.waitFor()
    assert.equal(await stderr.textContent(), '编译失败，第 123 行')
    assert.ok(await stderr.evaluate(el => el.parentElement.querySelector('pre[aria-label] ~ pre').textContent.startsWith('日志')))
    await compiler.click()
    const vet = conversation.locator('[data-action=step]').filter({ hasText: 'go vet' })
    await vet.getByText('排队中').waitFor()
    await assertNoFeedback()
    assert.equal(await conversation.getByText('并行组 1', { exact: true }).count(), 2)
    assert.equal(await conversation.getByText('internal-group-key').count(), 0)
    await conversation.getByText(/长期后台服务的文件改动归属不确定/).waitFor()
    commandState = 'Running'
    await vet.getByText('运行中').waitFor()
    const tailStatus = conversation.locator(':scope > [role=status]:last-child')
    const toolStatus = tailStatus.filter({ hasText: '正在调用工具' })
    const dots = toolStatus.locator('.run-dots > span')
    await dots.nth(2).waitFor()
    assert.equal(await dots.count(), 3)
    assert.equal(await toolStatus.locator('svg').count(), 0)
    assert.equal(await toolStatus.locator('.sr-only').innerText(), '正在调用工具')
    await page.emulateMedia({ reducedMotion: 'no-preference' })
    const delays = await dots.evaluateAll(nodes => nodes.map(dot => dot.getAnimations()[0].effect.getTiming().delay))
    assert.ok(delays[0] < delays[1] && delays[1] < delays[2])
    await page.emulateMedia({ reducedMotion: 'reduce' })
    assert.ok(await dots.evaluateAll(nodes => nodes.every(dot => !dot.getAnimations().length && dot.offsetWidth > 0)))
    await page.emulateMedia({ reducedMotion: null })
    commandState = 'Exited'
    state.sessions.find(s => s.runID === 'parallel-run').state = 'Succeeded'
    parallelStream.end(watchFrame('parallel-run', 'run.finished', 4))
    await vet.getByText('运行中').waitFor({ state: 'hidden' })
    await page.locator('#main .run-dots').waitFor({ state: 'detached' })
    assert.equal(await conversation.getByText('并行组 1', { exact: true }).count(), 2)

    // Child controls must address one instance without touching the parent draft or its run.
    await page.locator('#composer[aria-busy=false] #send').waitFor()
    await send('子任务验证')
    const header = page.locator('#main > header')
    const sidebar = page.locator('#detail')
    const showTasks = async () => {
      if (await page.locator('#inspect').getAttribute('aria-expanded') === 'false') await page.click('#inspect')
      await sidebar.getByRole('heading', { name: /^任务/ }).waitFor()
    }
    const returnToChat = async () => {
      await header.getByRole('button', { name: '返回主对话' }).click()
      assert.equal(await entry.inputValue(), '保留在主会话的草稿')
      await showTasks()
    }
    const overview = sidebar.getByRole('button', { name: '查看全部子 Agent' })
    const agents = page.locator('#agents')
    const row = agents.locator('[data-agent="child"]')
    const other = agents.locator('[data-agent="other"]')
    const openDetail = row.locator('[data-action=agent-detail]')
    const switchAgent = async title => {
      await header.getByRole('button', { name: '切换子 Agent' }).click()
      await page.getByRole('menuitemradio', { name: title }).click()
    }
    const childButton = name => row.getByRole('button', { name, exact: true })
    const watchingChild = taskID => page.waitForResponse(r => {
      const body = r.request().postDataJSON()
      return body?.op === 'watchAgent' && body.taskID === taskID
    })
    await conversation.getByText('子任务验证').waitFor()
    await conversation.getByText('进度已同步', { exact: true }).waitFor()
    assert.equal(await conversation.getByText('再核对事件顺序', { exact: true }).count(), 1)
    assert.equal(await conversation.locator('[data-tool=agent_send]').count(), 0)
    assert.deepEqual(await header.evaluate(el => [el.offsetHeight, getComputedStyle(el.querySelector('#title')).fontWeight]), [36, '400'])
    assert.equal(await page.locator('nav[aria-label="会话页面"]').count(), 0)
    assert.ok(await header.evaluate(el => {
      const { top, height } = el.getBoundingClientRect()
      const middle = top + height / 2
      return [...el.querySelectorAll('#title, button')].every(control => {
        const rect = control.getBoundingClientRect()
        return !rect.height || (rect.top <= middle && rect.bottom >= middle)
      })
    }), '会话标题和操作应在同一行')
    assert.equal(await conversation.locator('[data-tool=read_file]').count(), 0)
    await entry.fill('保留在主会话的草稿')
    const parentControls = count('runControl')
    await showTasks()
    const runningAgents = sidebar.getByRole('button', { name: /^运行中/ })
    await runningAgents.nth(1).waitFor()
    assert.equal(await runningAgents.count(), 2)
    assert.equal(await sidebar.getByText(/手工任务|后台命令|子任务|派发任务/).count(), 0)
    assert.equal(await sidebar.getByRole('tab', { name: /^AGENTS/ }).getAttribute('aria-selected'), 'true')
    await overview.click()
    await openDetail.waitFor()
    assert.equal(await page.locator('#inspect').getAttribute('aria-expanded'), 'false')
    assert.equal(await agents.locator('[data-agent]').count(), 2)
    assert.equal(count('watchAgent'), 0)
    await Promise.all([watchingChild('child'), openDetail.click()])
    await row.getByText('确认跨窗口同步').waitFor()
    await row.locator('[data-tool=read_file]').waitFor()
    await row.locator('#agent-conversation').getByText('进度已同步', { exact: true }).waitFor()
    assert.equal(await row.locator('#agent-composer').getByRole('button', { name: '选择模型' }).count(), 0)
    assert.equal(await childButton('停止').count(), 1)
    assert.equal(await row.locator('#agent-composer #agent-send').getAttribute('aria-label'), '停止')
    await row.locator('textarea').press('Control+Enter')
    assert.equal(count('agentControl'), 0)
    assert.equal(await row.getByText('再核对事件顺序').count(), 1)
    assert.equal(await row.getByText('检查中', { exact: true }).count(), 0)
    assert.equal(last('watchAgent').after, 4)
    const workerProgress = (turn, text, reasoningKind = 'thinking', task = 'child') => {
      childStreams.get('child').write(watchFrame('agents-run', 'model.reasoning.preview', agentCursor, { text, reasoningKind }, turn, task))
    }
    const workerRecord = (kind, turn) => {
      const frame = watchFrame('agents-run', kind, ++agentCursor, null, turn, 'child')
      childStreams.get('child').write(frame)
      agentStream.write(frame)
    }
    const reasoning = row.locator('[data-action=summary]')
    const readsBeforeThinking = [count('messages'), count('agentDetail')]
    workerProgress('attempt', '未完成的推理')
    await row.getByText('未完成的推理').waitFor()
    workerRecord('model.retrying', 'attempt')
    await reasoning.waitFor({ state: 'detached' })
    workerProgress('attempt', '迟到的预览')
    workerProgress('t-review', '核实版本')
    await row.getByText('核实版本', { exact: true }).waitFor()
    assert.equal(await reasoning.innerText(), '思考')
    assert.equal(await reasoning.getAttribute('aria-expanded'), 'true')
    workerProgress('t-review', '核实版本和行号')
    workerProgress('t-review', '核实')
    workerProgress('t-review', '其他任务的内容', 'thinking', 'other')
    await row.getByText('核实版本和行号', { exact: true }).waitFor()
    assert.deepEqual([count('messages'), count('agentDetail')], readsBeforeThinking)
    assert.equal(await conversation.locator('[data-action=summary]').count(), 0)
    await reasoning.click()
    workerProgress('t-review', '核实版本和行号，检查差异')
    child.agent.lastSeq = agentCursor + 1
    childMessages.push({ id: 'review-summary', seq: child.agent.lastSeq, turnID: 't-review', sender: 'summary',
      reasoningKind: 'thinking', text: '核实版本和行号，检查差异完成。' })
    const savedReasoning = page.waitForResponse(r => r.request().postDataJSON()?.op === 'agentDetail')
    workerRecord('model.reasoning', 't-review')
    workerRecord('model.completed', 't-review')
    await savedReasoning
    const reconnected = watchingChild('child')
    childStreams.get('child').end()
    await reconnected
    assert.equal(last('watchAgent').after, agentCursor)
    assert.equal(await reasoning.getAttribute('aria-expanded'), 'false')
    await reasoning.click()
    await row.getByText('核实版本和行号，检查差异完成。', { exact: true }).waitFor()
    assert.equal(await reasoning.count(), 1)
    assert.equal(count('messages'), readsBeforeThinking[0])
    workerProgress('other-turn', '仅本次可见的摘要', '')
    await row.getByText('仅本次可见的摘要').waitFor()
    assert.equal(await reasoning.last().innerText(), '思考摘要')
    assert.equal(await reasoning.count(), 2)
    assert.equal(await row.getByText(/迟到的预览|其他任务的内容/).count(), 0)
    if (process.env.QH_AGENT_SCREEN) await page.screenshot({ path: process.env.QH_AGENT_SCREEN })
    await page.setViewportSize({ width: 380, height: 760 })
    assert.ok(await agents.evaluate(el => el.scrollWidth <= el.clientWidth))
    await page.setViewportSize({ width: 1366, height: 820 })
    await row.locator('textarea').fill('优先检查停止流程')
    await Promise.all([watchingChild('other'), switchAgent('核对文档')])
    await other.getByText('确认文档与实现一致').waitFor()
    assert.equal(await other.getByText('进度已同步').count(), 0)
    assert.equal(await other.locator('[data-action=summary]').count(), 0)
    assert.equal(await conversation.locator('[data-action=summary]').count(), 0)
    assert.equal(await other.locator('textarea').inputValue(), '')
    await Promise.all([watchingChild('child'), switchAgent(child.summary)])
    await row.getByText('确认跨窗口同步').waitFor()
    assert.equal(await reasoning.count(), 1)
    assert.equal(await reasoning.getAttribute('aria-expanded'), 'false')
    assert.equal(await row.getByText('仅本次可见的摘要').count(), 0)
    assert.equal(await row.locator('textarea').inputValue(), '优先检查停止流程')
    // A superseded turn is removed from the saved history, without removing earlier turns.
    workerProgress('retiring', '即将替换的思考')
    await row.getByText('即将替换的思考').waitFor()
    child.agent.lastSeq = agentCursor + 1
    childMessages.push({ id: 'retiring-summary', seq: child.agent.lastSeq, turnID: 'retiring', sender: 'summary',
      reasoningKind: 'thinking', text: '已提交待替换的思考' })
    workerRecord('model.reasoning', 'retiring')
    await row.locator('[data-action=summary][aria-expanded=false]').nth(1).waitFor()
    await reasoning.nth(1).click()
    await row.getByText('已提交待替换的思考').waitFor()
    childMessages.pop()
    childReset = child.agent.lastSeq = agentCursor + 1
    workerRecord('model.superseded', 'retiring')
    await reasoning.nth(1).waitFor({ state: 'detached' })
    assert.equal(await reasoning.count(), 1)
    assert.equal(await row.getByText('已提交待替换的思考').count(), 0)
    // Recover an expired cursor once. Repeated conflicts require explicit retry.
    const watchesBeforeExpiry = count('watchAgent'), readsBeforeExpiry = count('agentDetail')
    childWatchErrors.push(409, 409)
    childStreams.get('child').end()
    await row.getByRole('alert').filter({ hasText: '子任务游标失效' }).waitFor()
    assert.equal(count('watchAgent'), watchesBeforeExpiry + 2)
    assert.equal(count('agentDetail'), readsBeforeExpiry + 1)
    assert.equal(last('agentDetail').after, 0)
    assert.equal(await reasoning.count(), 0)
    const retryDetail = row.getByRole('button', { name: '重试', exact: true })
    await Promise.all([watchingChild('child'), retryDetail.click()])
    workerProgress('revoked', '失权前的预览')
    await row.getByText('失权前的预览').waitFor()
    childWatchErrors.push(403)
    childStreams.get('child').end()
    await row.getByRole('alert').filter({ hasText: '子任务不可读' }).waitFor()
    assert.equal(await reasoning.count(), 0)
    assert.equal(await row.getByText('确认跨窗口同步').count(), 0)
    await Promise.all([watchingChild('child'), retryDetail.click()])
    assert.equal(await reasoning.count(), 1)
    assert.equal(await row.locator('textarea').inputValue(), '优先检查停止流程')
    const beforeSend = agentCursor
    await row.locator('textarea').click()
    await row.locator('textarea').press('Control+Enter')
    await row.getByRole('alert').filter({ hasText: '任务状态已变化' }).waitFor()
    assert.equal(await row.locator('textarea').inputValue(), '优先检查停止流程')
    await childButton('发送').click()
    await row.getByText('来自用户', { exact: true }).waitFor()
    assert.equal(last('agentDetail').after, beforeSend)
    assert.equal(await row.getByText('优先检查停止流程', { exact: true }).count(), 1)
    await row.locator('#agent-send[aria-label="停止"]:enabled').waitFor()
    const stopAgent = page.getByRole('dialog', { name: '停止子 Agent' })
    await childButton('停止').click()
    await stopAgent.getByRole('button', { name: '取消' }).click()
    await stopAgent.waitFor({ state: 'hidden' })
    assert.equal(count('agentControl'), 2)
    await row.locator('textarea').fill('停止后继续核查')
    assert.equal(await childButton('停止').count(), 0)
    assert.equal(await row.locator('#agent-composer button').count(), 1)
    await header.getByRole('button', { name: '子 Agent', exact: true }).click()
    await childButton('停止').click()
    await stopAgent.getByRole('button', { name: '停止子 Agent' }).click()
    await row.getByText(/正在停止/).first().waitFor()
    assert.equal(await childButton('停止').count(), 0)
    await openDetail.click()
    await row.getByText('正在停止').waitFor()
    await row.locator('#agent-send[aria-label="正在停止"]:disabled').waitFor()
    assert.ok(await row.locator('textarea').isDisabled())
    assert.equal(await row.locator('textarea').inputValue(), '停止后继续核查')
    await row.locator('#agent-composer').evaluate(form => form.requestSubmit())
    assert.equal(count('agentControl'), 3)
    child.state = 'Cancelled'
    child.agent.canContinue = true
    child.agent.messages.push({ id: 'done', sender: 'failure', text: '检查被用户停止', seq: ++agentCursor })
    agentStream.write(watchFrame('agents-run', 'agent.finished', agentCursor, null, '', child.taskID))
    await row.getByText('检查被用户停止').waitFor()
    assert.equal(await childButton('停止').count(), 0)
    assert.equal(await row.locator('textarea').inputValue(), '停止后继续核查')
    assert.ok(await childButton('发送').isEnabled())
    await returnToChat()
    await sidebar.getByRole('button', { name: /^已停止.*核对状态同步/ }).waitFor()
    assert.equal(await runningAgents.count(), 1)
    assert.equal(await overview.innerText(), '全部委派')
    await overview.click()
    await openDetail.waitFor()
    assert.ok(await other.getByRole('button', { name: '停止' }).isEnabled())
    assert.deepEqual(calls.filter(c => c.op === 'agentControl').map(c => c.action), ['send', 'send', 'stop'])
    assert.equal(count('runControl'), parentControls)
    await returnToChat()
    await sidebar.getByText(child.summary).click()
    await row.getByText('检查被用户停止').waitFor()
    await returnToChat()
    await sidebar.getByRole('button', { name: '在侧栏打开 ' + child.summary }).click()
    await sidebar.locator('[data-agent="child"]').getByText('检查被用户停止').waitFor()
    await entry.waitFor()
    assert.equal(await entry.inputValue(), '保留在主会话的草稿')
    await sidebar.getByRole('button', { name: '在主区域打开' }).click()
    await row.getByText('检查被用户停止').waitFor()
    await returnToChat()
    await Promise.all([watchingChild('other'), sidebar.getByRole('button', { name: '在侧栏打开 核对文档' }).click()])
    const dockedAgent = sidebar.locator('[data-agent="other"]')
    await dockedAgent.locator('textarea').fill('仅给文档任务')
    const dockProgress = text => childStreams.get('other').write(
      watchFrame('agents-run', 'model.reasoning.preview', agentCursor, { text }, 'doc-review', 'other'))
    dockProgress('正在核对文档')
    await dockedAgent.getByText('正在核对文档', { exact: true }).waitFor()
    await Promise.all([once(childStreams.get('other'), 'close', { signal: AbortSignal.timeout(5000) }), page.click('#inspect')])
    assert.equal(childStreams.has('other'), false)
    await Promise.all([watchingChild('other'), page.click('#inspect')])
    assert.equal(await dockedAgent.locator('textarea').inputValue(), '仅给文档任务')
    assert.equal(await dockedAgent.locator('[data-action=summary]').count(), 0)
    dockProgress('正在核对文档与实现')
    await dockedAgent.getByText('正在核对文档与实现', { exact: true }).waitFor()
    const dockWatches = count('watchAgent')
    await sidebar.getByRole('button', { name: '在主区域打开' }).click()
    assert.equal(await other.locator('textarea').inputValue(), '仅给文档任务')
    await other.getByText('正在核对文档与实现', { exact: true }).waitFor()
    assert.equal(count('watchAgent'), dockWatches)
    await returnToChat()
    laterAgents.push({ ...child, id: 'failed-agent', taskID: 'failed-agent', seq: ++agentCursor, summary: '复核接口', state: 'Failed',
      agent: { ...child.agent, note: '', lastSeq: agentCursor, messages: [{ id: 'failure-8', sender: 'failure', text: '模型认证失败', seq: agentCursor }] } })
    agentStream.write(watchFrame('agents-run', 'agent.finished', agentCursor, null, '', 'failed-agent'))
    const failedAgent = sidebar.getByRole('button', { name: /复核接口.*模型认证失败/ })
    await failedAgent.waitFor()
    assert.match(await failedAgent.getAttribute('title'), /模型认证失败/)
    await conversation.getByText('模型认证失败', { exact: true }).waitFor()
    await failedAgent.click()
    await agents.locator('[data-agent="failed-agent"]').getByText('模型认证失败', { exact: true }).waitFor()
    assert.equal(await agents.locator('textarea').count(), 0)
    if (process.env.QH_AGENT_SCREEN) await page.screenshot({ path: process.env.QH_AGENT_SCREEN + '.failed.png' })
    await switchAgent('核对文档')
    assert.ok(await other.getByRole('button', { name: '发送', exact: true }).isEnabled())
    assert.equal(await other.locator('textarea').inputValue(), '仅给文档任务')
    await returnToChat()
    assert.equal(count('runControl'), parentControls)
    await sidebar.getByRole('button', { name: '在侧栏打开 ' + child.summary }).click()
    const stopped = sidebar.locator('[data-agent="child"]')
    assert.equal(await stopped.locator('textarea').inputValue(), '停止后继续核查')
    await Promise.all([watchingChild('continued'), stopped.getByRole('button', { name: '发送', exact: true }).click()])
    const continued = sidebar.locator('[data-agent="continued"]')
    await continued.getByText('停止后继续核查', { exact: true }).waitFor()
    assert.equal(await continued.locator('textarea').inputValue(), '')
    assert.equal(await entry.inputValue(), '保留在主会话的草稿')
    assert.equal(count('runControl'), parentControls)
    // The private stream can receive a stop before the main view catches up.
    // Keep the persisted reasoning and ignore any later preview for this task.
    const privateStream = childStreams.get('continued')
    privateStream.write(watchFrame('agents-run', 'model.reasoning.preview', agentCursor, { text: '待核验的预览' }, 'pending', 'continued'))
    await continued.getByText('待核验的预览', { exact: true }).waitFor()
    const interrupt = watchFrame('agents-run', 'agent.interrupt', ++agentCursor, null, '', 'continued')
    const closed = once(privateStream, 'close', { signal: AbortSignal.timeout(5000) })
    privateStream.write(interrupt +
      watchFrame('agents-run', 'model.reasoning.preview', agentCursor, { text: '迟到的工作预览' }, 'pending', 'continued'))
    await closed
    await continued.getByText('待核验的预览', { exact: true }).waitFor({ state: 'detached' })
    assert.equal(await continued.getByText('迟到的工作预览').count(), 0)
    const saved = continued.locator('[data-action=summary]')
    assert.equal(await saved.count(), 1)
    if (await saved.getAttribute('aria-expanded') !== 'true') await saved.click()
    await continued.getByText('已经核对状态更新', { exact: true }).waitFor()
    laterAgents.find(a => a.taskID === 'continued').state = 'CancelRequested'
    agentStream.write(interrupt)
    await continued.getByText('正在停止').waitFor()
    await continued.locator('#agent-send[aria-label="正在停止"]:disabled').waitFor()
    assert.ok(await continued.locator('textarea').isDisabled())
    await sidebar.getByRole('button', { name: '返回任务' }).click()

    // Replay an active run with history tall enough to scroll. Hold the server
    // receipt to test the optimistic insertion independently of persistence.
    const live = Object.assign(create('w1', '时间线验证'), { runID: 'timeline-run', state: 'Running', cursor: 2 })
    timeline.messages.unshift(...Array.from({ length: 20 }, (_, i) => ({ role: 'assistant', text: '上文 ' + i })))
    settings.document.catalog.providers[0].models.push({ ...settings.document.catalog.providers[0].models[0],
      id: 'm1', request: 'offline-next', name: '接续模型', vision: true })
    await page.reload()
    await openRow(live.id)
    const stop = page.locator('#send[aria-label="停止"]:enabled')
    const idleSend = page.locator('#composer[aria-busy=false] #send[aria-label="发送"]:disabled')
    const scroll = page.locator('#scroll')
    const order = () => conversation.locator('[data-role=user] p, [data-role=bot] p, [data-action=step][data-tool=list_dir]')
      .evaluateAll(nodes => nodes.map(el => el.dataset.tool || el.innerText).filter(text => !text.startsWith('上文 ')))
    const older = async () => {
      await scroll.evaluate(el => { el.scrollTop = 64 })
      await page.waitForFunction(() => document.getElementById('scroll').scrollTop === 64)
    }
    const expectBottom = () => page.waitForFunction(() => {
      const el = document.getElementById('scroll')
      return el.scrollHeight - el.clientHeight - el.scrollTop <= 2
    })
    const expected = ['起始问题', '第一段操作', 'list_dir']
    await stop.locator('svg.lucide-square').waitFor()
    const tailDots = tailStatus.locator('.run-dots')
    await tailDots.waitFor()
    await expectBottom()
    assert.equal(await page.locator('#main .run-dots').count(), 1)
    const dotsInView = () => tailDots.evaluate(el => {
      const viewport = el.closest('#scroll').getBoundingClientRect()
      const dots = el.getBoundingClientRect()
      return dots.top < viewport.bottom && dots.bottom > viewport.top
    })
    assert.ok(await dotsInView())
    await older()
    assert.equal(await dotsInView(), false)
    await scroll.evaluate(el => { el.scrollTop = el.scrollHeight })
    await expectBottom()
    assert.ok(await dotsInView())
    await button('更多页面')
    assert.equal(await page.getByRole('menuitem', { name: /终止本次运行|停止本次会话/ }).count(), 0)
    await page.keyboard.press('Escape')
    await older()
    appendHold = deferred()
    try {
      await send('同一句补充')
      await see('同一句补充')
      await expectBottom()
      assert.ok(await dotsInView())
      assert.equal(await tailStatus.evaluate(el => el.previousElementSibling.dataset.role), 'user')
      expected.push('同一句补充')
      assert.deepEqual(await order(), expected)
    } finally {
      appendHold.resolve()
      appendHold = null
    }
    await see('操作段 2')
    await stop.waitFor()
    expected.push('操作段 2')
    assert.deepEqual(await order(), expected)
    const controlsBeforeEnter = count('runControl')
    await entry.press('Control+Enter')
    await stop.waitFor()
    assert.equal(count('runControl'), controlsBeforeEnter)
    const defaultBeforeSwitch = settings.document.catalog.defaultModel
    rejectModel = true
    await choose('#model', 'm1')
    await assertNoFeedback()
    await stop.waitFor()
    assert.equal(live.modelID, 'm0')
    assert.equal(settings.document.catalog.defaultModel, defaultBeforeSwitch)
    assert.ok((await page.locator('#model').innerText()).includes('DeepSeek'))
    rejectModel = false
    hold = deferred()
    try {
      await Promise.all([page.waitForRequest(r => r.postDataJSON()?.op === 'sessionOptions'), choose('#model', 'm1')])
      await page.locator('#send[aria-label="停止"]:disabled').waitFor()
      assert.equal(live.state, 'Running')
    } finally {
      hold.resolve()
      hold = null
    }
    await stop.waitFor()
    assert.equal(live.modelID, 'm1')
    assert.equal(settings.document.catalog.defaultModel, 'm1')
    assert.equal(last('sessionOptions').runID, live.runID)
    assert.deepEqual(await order(), expected)
    appendHold = deferred()
    try {
      await entry.fill('同一句补充')
      await page.locator('#send[aria-label="发送"] svg.lucide-arrow-up').click()
      await conversation.getByText('同一句补充', { exact: true }).nth(1).waitFor()
      expected.push('同一句补充')
      assert.deepEqual(await order(), expected)
    } finally {
      appendHold.resolve()
      appendHold = null
    }
    await see('操作段 3')
    await stop.waitFor()
    expected.push('操作段 3')
    assert.deepEqual(await order(), expected)
    assert.equal(last('runControl').action, 'append')
    await Promise.all([page.waitForResponse(r => r.request().postDataJSON()?.op === 'watch'), page.reload()])
    await stop.waitFor()
    assert.deepEqual(await order(), expected)
    await older()
    timeline.messages.push({ role: 'assistant', runID: live.runID, text: '任务完成' })
    live.state = 'Succeeded'
    timelineStream.end(watchFrame(live.runID, 'run.finished', ++live.cursor))
    await see('任务完成')
    expected.push('任务完成')
    assert.deepEqual(await order(), expected)
    assert.equal(await scroll.evaluate(el => el.scrollTop), 64)
    await page.reload()
    await see('任务完成')
    assert.deepEqual(await order(), expected)
    assert.ok(await page.locator('#send[aria-label="发送"]').isDisabled())

    // Replay the ordinary session as active again, keeping the text-only timeline checks independent.
    live.state = 'Running'
    live.version++
    await page.reload()
    await stop.waitFor()
    const sendsBeforeImages = count('send')
    const imageSend = page.locator('#send[aria-label="发送"]:enabled')
    const pasteImage = async name => {
      const image = await paste(name)
      assert.ok(image.handled)
      await previews.waitFor()
      await imageSend.waitFor()
      return { name, mime: 'image/png', data: image.data }
    }
    const appendImage = async (name, text, receipt) => {
      const { workspaceID, runID } = live
      const attachment = await pasteImage(name)
      assert.equal(await entry.inputValue(), '')
      let rejected
      if (text) {
        await entry.fill(text)
        await entry.press('Control+Enter')
        await assertNoFeedback()
        rejected = last('runControl')
        assert.equal(await entry.inputValue(), text)
        assert.equal(await previews.count(), 1)
        assert.deepEqual(rejected.attachments, [attachment])
      }
      const controls = count('runControl')
      const version = live.version
      await imageSend.click()
      await see(receipt)
      await stop.waitFor()
      assert.equal(count('runControl'), controls + 1)
      const request = last('runControl')
      assert.ok(request.key)
      if (rejected) {
        assert.notEqual(request.key, rejected.key)
        assert.equal(version, rejected.version + 1)
      }
      assert.deepEqual({ ...request, text: request.text ?? '' }, {
        op: 'runControl', workspaceID, runID, version, action: 'append', text,
        key: request.key, attachments: [attachment],
      })
      assert.equal(count('send'), sendsBeforeImages)
      assert.equal(await previews.count(), 0)
      return request.key
    }
    const runningKey = await appendImage('运行中.png', '请看截图', '操作段 4')
    const controlsBeforeStop = count('runControl')
    await stop.click()
    await page.locator('#send[aria-label="正在停止"]:disabled').waitFor()
    assert.equal(live.state, 'CancelRequested')
    assert.equal(last('runControl').action, 'cancel')
    assert.equal(await page.evaluate(() => document.activeElement.id), 'entry')
    await entry.fill('等停止后发送')
    await page.locator('#send[aria-label="正在停止"]:disabled').waitFor()
    await entry.press('Control+Enter')
    assert.equal(count('send'), sendsBeforeImages)
    assert.equal(count('runControl'), controlsBeforeStop + 1)
    live.state = 'Cancelled'
    live.version++
    await imageSend.waitFor()
    assert.equal(await entry.inputValue(), '等停止后发送')
    await entry.fill('')
    await idleSend.waitFor()
    assert.equal(await progress.count(), 0)
    await entry.press('Control+Enter')
    await idleSend.waitFor()
    await pasteImage('待移除.png')
    await button('移除 待移除.png')
    await idleSend.waitFor()
    assert.equal(await previews.count(), 0)
    const freshAttachment = await pasteImage('停止后.png')
    await imageSend.click()
    await stop.waitFor()
    assert.equal(live.runID, 'timeline-continued')
    assert.equal(count('send'), sendsBeforeImages + 1)
    assert.equal(count('runControl'), controlsBeforeStop + 1)
    const sentImage = last('send')
    assert.notEqual(sentImage.key, runningKey)
    assert.deepEqual(sentImage.attachments, [freshAttachment])
    assert.equal(sentImage.sessionID, live.id)
    assert.equal(await previews.count(), 0)
    await conversation.getByText('附件 · 停止后.png', { exact: true }).waitFor()
    await conversation.getByText('起始问题', { exact: true }).waitFor()

    // Bot dispatches use the item version for cancellation. A stopped task
    // stays under Bot ownership until the user takes it over explicitly.
    const dispatch = Object.assign(create('w1', '停止派发验证'), { id: 'dispatch-stop', runID: 'dispatch-active', state: 'Running' })
    state.items.push({ ...dispatch, ...target(dispatch), owner: 'bot', id: 'dispatch-item', version: 7 })
    await page.reload()
    await openRow(dispatch.id)
    await page.locator('#title').getByText(dispatch.title, { exact: true }).waitFor()
    const dispatchStart = calls.length
    await stop.click()
    await page.locator('#send[aria-label="发送"]:disabled').waitFor()
    assert.equal(dispatch.state, 'Cancelled')
    assert.deepEqual([last('control').action, last('control').version, last('control').itemID], ['cancel', 7, 'dispatch-item'])
    await entry.fill('接手后继续检查')
    await entry.press('Control+Enter')
    assert.ok(await page.locator('#send').isDisabled())
    await button('接手')
    await page.locator('#send[aria-label="发送"]:enabled').waitFor()
    assert.equal(await entry.inputValue(), '接手后继续检查')
    await entry.press('Control+Enter')
    await stop.waitFor()
    assert.equal(dispatch.runID, 'dispatch-continued')
    assert.deepEqual(calls.slice(dispatchStart).filter(q => ['control', 'runControl', 'send'].includes(q.op))
      .map(q => [q.op, q.action]), [['control', 'cancel'], ['control', 'takeover'], ['send', undefined]])
    await conversation.getByText('接手后继续检查', { exact: true }).waitFor()

    // Only the active page probes the host. Commands and probe data must not leak into local settings.
    assert.equal(count('inspectEnvironment'), 0)
    await page.goto(url + '#workbench/mock-token/settings/environment')
    const environment = page.locator('#settings-environment')
    const check = text => environment.getByText(text, { exact: true }).waitFor()
    await check('/opt/go/bin/go')
    assert.equal(await environment.locator('#cacheMode').count(), 0)
    await environment.getByLabel('可信目录', { exact: true }).fill('/dev/sdk')
    await button('添加可信目录')
    await page.getByRole('dialog').getByRole('button', { name: '信任此目录' }).click()
    await check('/dev/sdk')
    assert.equal(settings.document.preferences.environment.trusted[0].access, 'read')
    await button('撤销')
    await page.getByRole('dialog').getByRole('button', { name: '撤销目录授权' }).click()
    await environment.getByText('/dev/sdk', { exact: true }).waitFor({state:'hidden'})
    assert.equal(await environment.locator('#parallel').getAttribute('aria-checked'), 'true')
    assert.equal(await page.inputValue('#workspaceLimit'), '4')
    assert.equal(await page.inputValue('#globalLimit'), '8')
    await page.click('#parallel')
    await environment.locator('#workspaceLimit:disabled').waitFor()
    assert.ok(await page.isDisabled('#globalLimit'))
    await page.click('#parallel')
    for (const [field, max, target] of [['workspaceLimit', 32, 2], ['globalLimit', 64, 6]]) {
      const input = environment.locator('#' + field)
      await input.fill(String(max + 1))
      await environment.locator('#' + field + 'Error').waitFor()
      assert.equal(await input.getAttribute('aria-invalid'), 'true')
      await input.fill(String(target))
      await input.press('Enter')
      await environment.locator('#' + field + ':enabled').waitFor()
    }
    await environment.locator('summary').click()
    await check('/opt/go/bin')
    await page.click('#autoDiscover')
    await check('未找到')
    const folder = page.getByLabel('额外搜索路径', { exact: true })
    await folder.fill('relative/bin')
    await button('添加目录')
    await see('请输入本机目录的绝对路径')
    const path = '/tools/' + 'long'.repeat(28) + '/go/bin'
    await folder.fill(path)
    await button('添加目录')
    await check(path + '/go')
    await page.setViewportSize({ width: 390, height: 760 })
    assert.ok(await environment.evaluate(el => el.scrollWidth <= el.clientWidth + 1))
    await page.setViewportSize({ width: 1024, height: 760 })
    const name = environment.getByLabel('变量名')
    const value = environment.getByLabel('变量值')
    const beforeInvalid = count('settingsSave')
    await name.fill('API_KEY')
    await value.fill('do-not-save')
    await button('添加变量')
    await see('不能添加系统保留变量或密钥')
    assert.equal(count('settingsSave'), beforeInvalid)
    await name.fill('BUILD_TARGET')
    await value.fill('dev')
    await button('添加变量')
    await check('BUILD_TARGET=dev')
    await page.click('#autoSnapshot')
    await environment.locator('#maxFileMiB:disabled').waitFor()
    await page.click('#autoSnapshot')
    await page.click('#ignoreGit')
    await page.fill('#maxFileMiB', '65')
    await see('请输入 1 到 64 之间的整数')
    await page.fill('#maxFileMiB', '32')
    await page.press('#maxFileMiB', 'Enter')
    await environment.locator('#maxFileMiB:enabled').waitFor()
    assert.deepEqual(settings.document.preferences.environment, {
      autoDiscover: false, extraPath: [path], variables: { BUILD_TARGET: 'dev' },
      trusted: [], parallel: true, workspaceLimit: 2, globalLimit: 6,
      snapshots: true, ignoreGit: false, maxFileMiB: 32,
    })
    assert.ok(!(await page.evaluate(() => JSON.stringify(localStorage))).includes('BUILD_TARGET'))
    await page.reload()
    await check(path + '/go')
    assert.equal(await page.inputValue('#maxFileMiB'), '32')
    assert.equal(await page.inputValue('#workspaceLimit'), '2')
    assert.equal(await page.inputValue('#globalLimit'), '6')
    await button('移除变量 BUILD_TARGET')
    await button('移除目录 ' + path)
    await check('未找到')
    assert.deepEqual(settings.document.preferences.environment.variables, {})
    await button('重新检测')
    await check('未找到')
    assert.equal(await environment.getByRole('button', { name: '清理应用缓存' }).count(), 0)
    assert.deepEqual(errors, [])
    await require('./todo-workbench.cjs')(browser)
    await require('./ssh-workbench.cjs')(browser)
    console.log('hosted workbench OK', [...new Set(calls.map(c => c.op))])
  } catch (e) {
    console.error('host assertions', errors.map(issue=>issue.name), 'recent actions', calls.slice(-5).map(c=>c.op))
    throw e
  } finally { await browser.close() }
}
run().catch(e => { console.error(e); process.exitCode = 1 }).finally(() => { server.close(); server.closeAllConnections() })
