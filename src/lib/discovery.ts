import { call } from '../workspace/host'
import { kinds, type ModelDetail, type Protocol, type Provider } from './models'
import { reasoningLevels } from './reasoning'

export type Connection = {
  protocol: Protocol
  url: string
  /** 只有省略时才允许宿主查找原凭据，空串表示明确不使用。 */
  token?: string
  providerID?: string
  preset?: string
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

// Only the host talks to the configured endpoint. Details describe IDs in the listing only.
export async function discoverModels({ providerID, protocol, url, token, preset }: Connection, signal: AbortSignal) {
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
