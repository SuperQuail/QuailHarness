// Exercise the production bundle with the same wire format as the loopback host.
// Each page owns its state. No provider, workspace or real credential is used.
const assert = require('node:assert/strict')
const { resolve } = require('node:path')

function model(id, name, request) {
  return {
    id, name, request, kind: 'chat', enabled: true, tools: true, vision: true,
    context: 400000, output: null, reasoning: true, reasoningLevels: ['minimal', 'low', 'medium', 'high'],
  }
}

async function mountHost(page, { root = 'dist', dev, errors = [] } = {}) {
  const origin = dev ? new URL(dev).origin : 'http://127.0.0.1:19377'
  const url = origin + '/#workbench/ui-test'
  const settings = {
    version: 1, configured: ['openai'], maxPermission: '完全权限', model: 'gpt-5',
    document: {
      preferences: { fontSize: 14, sendKey: 'Enter', permission: '工作区读写', mode: '独立会话' },
      catalog: {
        defaultModel: 'gpt5',
        providers: [
          { id: 'openai', name: 'OpenAI', protocol: 'openai', url: 'https://provider.invalid/v1', enabled: true,
            models: [model('gpt5', 'GPT-5', 'gpt-5'), model('mini', 'GPT-5 mini', 'gpt-5-mini')] },
          { id: 'ollama', name: 'Ollama', protocol: 'ollama', url: 'http://localhost:11434', enabled: true,
            models: [model('qwen', 'Qwen3 本地', 'qwen3')] },
        ],
      },
      appearance: { mode: 'light', density: 'standard', accent: '#3756b9', radius: 6 },
      memories: [], channels: {},
    },
  }
  const sessions = ['布局检查', '独立草稿'].map((title, i) => ({
    id: 's' + i, workspaceID: 'work', title, verified: true, sessionVersion: 1, version: 1,
    runID: 'r' + i, cursor: 2, state: 'Succeeded', modelID: 'gpt5', model: 'gpt-5',
    mode: '独立会话', permission: '工作区读写', tokens: 4000,
  }))
  const calls = []
  await page.addInitScript(() => {
    if (location.protocol !== 'http:') return
    const key = 'quail.workspace.target.v1'
    if (!sessionStorage.getItem(key)) sessionStorage.setItem(key, JSON.stringify({ workspaceID: 'work', sessionID: 's0' }))
    const request = window.fetch.bind(window)
    window.fetch = (url, init) => {
      const body = url === '/api/workbench' && init?.body ? JSON.parse(init.body) : {}
      if (body.op !== 'watch' && body.op !== 'watchState') return request(url, init)
      return new Response(new ReadableStream({ start(controller) {
        if (body.op === 'watchState') {
          const frame = JSON.stringify({ kind: 'ready', revision: body.after }) + '\n'
          controller.enqueue(new TextEncoder().encode(frame))
        }
        init.signal?.addEventListener('abort', () => controller.close(), { once: true })
      } }), { headers: { 'Content-Type': 'application/x-ndjson' } })
    }
  })
  await page.route('**/*', async route => {
    const request = route.request()
    const { origin: site, pathname } = new URL(request.url())
    const reply = json => route.fulfill({ json })
    try {
      assert.equal(site, origin, 'unexpected outbound request')
      if (pathname !== '/api/workbench') {
        if (dev) return route.continue()
        if (pathname === '/') return route.fulfill({ path: resolve(root, 'index.html') })
        if (['/app.js', '/app.css'].includes(pathname)) return route.fulfill({ path: resolve(root, pathname.slice(1)) })
        return route.fulfill({ status: 204 })
      }
      assert.equal(request.method(), 'POST')
      assert.equal(request.headers().authorization, 'Bearer ui-test')
      const q = request.postDataJSON()
      calls.push(q)
      const session = sessions.find(s => s.id === q.sessionID)
      switch (q.op) {
        case 'bootstrap': return reply({ revision: 1, model: settings.model,
          projects: [{ id: 'p', name: '本机项目', defaultWorkspaceID: 'work', version: 1 }],
          workspaces: [{ id: 'work', projectID: 'p', root: '/work', name: '本机项目', version: 1 }] })
        case 'botSnapshot': return reply({ botMessages: [], items: [] })
        case 'workspaceSessions':
        case 'searchSessions': {
          const matches = sessions.filter(s => (!q.sessionID || s === session) && (!q.text || s.title.includes(q.text)))
          return reply({ sessions: matches, total: matches.length })
        }
        case 'messages': {
          assert.ok(session)
          const messages = Array.from({ length: session.id === 's0' ? 32 : 2 }, (_, i) => ({
            lineID: session.id + '-' + i, runID: session.runID, role: i % 2 ? 'assistant' : 'user',
            text: session.title + ' ' + (i + 1),
          }))
          return reply({ ...session, session, latest: true, taskID: 'root', activity: [], messages })
        }
        case 'sessionOptions':
          assert.equal(q.version, session.sessionVersion)
          for (const field of ['modelID', 'reasoningEffort', 'mode', 'permission']) {
            if (field in q) session[field] = q[field]
          }
          session.sessionVersion++
          return reply(session)
        case 'settingsGet': return reply(settings)
        case 'settingsSave':
          assert.equal(q.version, settings.version)
          settings.version++
          settings.document = q.document
          return reply(settings)
        case 'settingsModelHints': return reply({ detail: { id: q.name } })
        case 'startupMark': return reply({})
        default: throw Error('Unexpected workbench operation ' + q.op)
      }
    } catch (error) {
      errors.push(error.message)
      return route.fulfill({ status: 400, json: { error: error.message } })
    }
  })
  return { url, calls, settings, sessions, errors }
}

module.exports = { mountHost }
