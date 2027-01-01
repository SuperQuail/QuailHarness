import { call } from '../workspace/host'
import { kinds, type ModelDetail, type Protocol, type Provider } from './models'
import { hosted } from './windows'
import { reasoningLevels } from './reasoning'

export type Connection = {
  protocol: Protocol
  url: string
  /** 只有省略时才允许宿主查找原凭据，空串表示明确不使用。 */
  token?: string
  providerID?: string
  preset?: string
  hosted?: boolean
}

function limit(value: unknown) {
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0 ? value : undefined
}

function detailFor(id: string, raw?: ModelDetail): ModelDetail {
  if (!raw) return { id }
  const context = limit(raw.context)
  const output = limit(raw.output)
  const levels = raw.reasoning === false ? undefined : reasoningLevels(raw.reasoningLevels)
  return {
    id,
    name: typeof raw.name === 'string' ? raw.name.trim() : undefined,
    route: typeof raw.route === 'string' ? raw.route.trim() || undefined : undefined,
    kind: typeof raw.kind === 'string' && Object.hasOwn(kinds, raw.kind) ? raw.kind : undefined,
    tools: typeof raw.tools === 'boolean' ? raw.tools : undefined,
    vision: typeof raw.vision === 'boolean' ? raw.vision : undefined,
    reasoning: levels ? true : typeof raw.reasoning === 'boolean' ? raw.reasoning : undefined,
    reasoningLevels: levels,
    context,
    output: context && output && output > context ? undefined : output,
  }
}

// Only the local host receives the requested ID. A missing catalog is never
// a reason to block manual entry or to send a credential to another service.
export async function modelHints(provider: Pick<Provider, 'id' | 'protocol' | 'url' | 'preset'>, name: string, signal: AbortSignal) {
  const { id: providerID, protocol, url, preset } = provider
  const result = await call<{ detail: ModelDetail }>('settingsModelHints', { providerID, protocol, url, preset, name }, signal)
  return detailFor(name, result.detail?.id === name ? result.detail : undefined)
}

function headersFor({ protocol, token }: Connection) {
  const headers = new Headers()
  if (protocol === 'anthropic') headers.set('anthropic-version', '2023-06-01')
  if (token) {
    if (protocol === 'anthropic') headers.set('x-api-key', token)
    else if (protocol === 'gemini') headers.set('x-goog-api-key', token)
    else headers.set('Authorization', `Bearer ${token}`)
  }
  return headers
}

// Only the host talks to the configured endpoint. Details describe IDs in the listing only.
async function hostedModels({ providerID, protocol, url, token, preset }: Connection, signal: AbortSignal) {
  const result = await call<{ models: string[]; details?: ModelDetail[] }>(
    'settingsDiscover',
    { providerID: providerID ?? '', protocol, url, preset, secret: token },
    signal,
  )
  if (!Array.isArray(result?.models)) throw Error('宿主未返回模型列表。')
  const details = new Map<string, ModelDetail>()
  if (Array.isArray(result.details)) {
    for (const item of result.details) {
      if (typeof item?.id === 'string') details.set(item.id.trim(), item)
    }
  }
  const ids = result.models
    .filter((id): id is string => typeof id === 'string')
    .map((id) => id.trim())
    .filter(Boolean)
  return Array.from(new Set(ids), (id) => detailFor(id, details.get(id)))
}

export async function discoverModels(connection: Connection, signal: AbortSignal) {
  if (connection.hosted) return hostedModels(connection, signal)
  if (hosted) throw Error('工作台模式由宿主管理模型。')
  const { protocol, url } = connection
  const base = url.replace(/\/+$/, '')
  const path = protocol === 'ollama' ? (base.endsWith('/api') ? '/tags' : '/api/tags') : '/models'
  const endpoint = new URL(base + path)
  const headers = headersFor(connection)
  const models = new Map<string, ModelDetail>()
  const cursors = new Set<string>()
  while (true) {
    const response = await fetch(endpoint, {
      headers,
      signal,
      credentials: 'omit',
      redirect: 'error',
      cache: 'no-store',
      referrerPolicy: 'no-referrer',
    })
    if ([401, 403].includes(response.status)) throw Error('访问被拒绝，请检查 API Key 和模型列表权限。')
    if (response.status === 404) throw Error('找不到模型列表，请检查接口协议和 Base URL。')
    if (!response.ok) throw Error(`获取失败（HTTP ${response.status}），请稍后重试。`)
    const result = await response.json()
    const named = protocol === 'ollama' || protocol === 'gemini'
    const list = named ? result?.models : result?.data
    if (!Array.isArray(list)) throw Error('返回内容不是模型列表，请检查接口协议。')
    for (const item of list) {
      const raw = named ? (item?.name ?? item?.model) : item?.id
      if (typeof raw !== 'string') continue
      const id = protocol === 'gemini' ? raw.replace(/^models\//, '').trim() : raw.trim()
      if (id && !models.has(id)) {
        const name = named ? item.displayName : item.name
        const reasoningLevels = item.supported_reasoning_levels ?? item.reasoning_levels ?? item.reasoningLevels ??
          item.effort?.supported_levels ?? item.thinking?.values
        const reasoning = item.reasoning ?? item.supports_reasoning ?? item.supportsReasoning
        models.set(id, detailFor(id, { ...item, name, reasoning, reasoningLevels, route: undefined }))
      }
    }
    const cursor = protocol === 'gemini' ? result.nextPageToken : result.has_more && result.last_id
    if (!cursor) break
    if (typeof cursor !== 'string' || cursors.has(cursor)) throw Error('模型列表分页异常，请稍后重试。')
    cursors.add(cursor)
    const param = protocol === 'gemini' ? 'pageToken' : protocol === 'anthropic' ? 'after_id' : 'after'
    endpoint.searchParams.set(param, cursor)
  }
  return Array.from(models.values())
}
