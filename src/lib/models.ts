import { reasoningLevels } from './reasoning'

export const protocols = {
  openai: { label: 'OpenAI', url: 'https://api.openai.com/v1' },
  compatible: { label: 'OpenAI 兼容（自定义）', url: '' },
  anthropic: { label: 'Anthropic', url: 'https://api.anthropic.com/v1' },
  gemini: { label: 'Gemini', url: 'https://generativelanguage.googleapis.com/v1beta' },
  ollama: { label: 'Ollama', url: 'http://localhost:11434' },
} as const
export const kinds = {
  chat: '对话',
  tts: '语音合成 TTS',
  embedding: '向量 Embedding',
} as const
export type Protocol = keyof typeof protocols
export type ModelKind = keyof typeof kinds
export interface ProviderPreset {
  id: string
  name: string
  protocol: Protocol
  url: string
  /** Browser sign-in adapter key; non-empty presets use host login instead of an API key. */
  auth?: string
  /** Preset id this entry follows in the sidebar, regardless of configuration. */
  after?: string
  loginLabel?: string
  loginHint?: string
  /** Restrict this preset's models to chat (no TTS or embedding targets). */
  chatOnly?: boolean
}
export interface ModelDetail {
  id: string
  name?: string
  kind?: ModelKind
  tools?: boolean
  vision?: boolean
  reasoning?: boolean
  reasoningLevels?: string[]
  context?: number
  output?: number
  route?: string
}
export const capabilityFields = ['tools', 'vision', 'reasoning', 'reasoningLevels', 'context', 'output'] as const
export type CapabilityField = typeof capabilityFields[number]

export function capabilityOverrides(values: unknown) {
  if (!Array.isArray(values)) return undefined
  const fields = capabilityFields.filter(field => values.includes(field))
  return fields.length ? fields : undefined
}

export interface Model {
  id: string
  overrides?: CapabilityField[]
  route?: string
  request: string
  name: string
  kind: ModelKind
  enabled: boolean
  context: number | null
  output: number | null
  tools: boolean
  vision?: boolean
  reasoning?: boolean
  reasoningLevels?: string[]
  example?: boolean
}
export interface Provider {
  preset?: string
  id: string
  name: string
  protocol: Protocol
  url: string
  enabled: boolean
  example?: boolean
  models: Model[]
}
export interface Catalog {
  toolModel?: string
  approvalModel?: string
  embeddingModel?: string
  providers: Provider[]
  defaultModel: string
}
export interface ModelOption extends Pick<
  Model,
  'id' | 'name' | 'request' | 'kind' | 'context' | 'tools' | 'vision' | 'reasoning' | 'reasoningLevels'
> {
  provider: string
  protocol?: Protocol
}

function sample(id: string, name: string, request: string): Model {
  return {
    id,
    name,
    request,
    kind: 'chat',
    example: true,
    enabled: true,
    tools: true,
    vision: id !== 'qwen3',
    reasoning: true,
    reasoningLevels: id === 'qwen3' ? ['none', 'low', 'medium', 'high'] : ['minimal', 'low', 'medium', 'high'],
    context: id === 'qwen3' ? 32000 : 400000,
    output: null,
  }
}
const builtIn: Protocol[] = ['openai', 'ollama', 'anthropic', 'gemini']
export const initialCatalog: Catalog = {
  defaultModel: 'gpt5',
  providers: builtIn.map((protocol) => {
    const models =
      protocol === 'openai'
        ? [sample('gpt5', 'GPT-5', 'gpt-5'), sample('gpt5mini', 'GPT-5 mini', 'gpt-5-mini')]
        : protocol === 'ollama'
          ? [sample('qwen3', 'Qwen3 本地', 'qwen3')]
          : []
    return {
      id: protocol,
      protocol,
      name: protocols[protocol].label,
      url: protocols[protocol].url,
      enabled: models.length > 0,
      example: models.length > 0,
      models,
    }
  }),
}

export function validUrl(value: string) {
  if (!/^https?:\/\/[^/]+/i.test(value) || /[\s\\?#]/.test(value) || value.split('/')[2].includes('@'))
    return false
  try {
    const url = new URL(value)
    return Boolean(url.hostname && !url.username)
  } catch {
    return false
  }
}

// Untouched examples from older catalogs have no capability metadata.
function withSampleDetails(model: Model) {
  if (!model.example || model.context || model.tools || model.reasoning || model.vision) return model
  const sample = initialCatalog.providers
    .flatMap((p) => p.models)
    .find((m) => m.id === model.id && m.request === model.request)
  return sample
    ? {
        ...model,
        tools: sample.tools,
        vision: sample.vision,
        reasoning: sample.reasoning,
        reasoningLevels: sample.reasoningLevels,
        context: sample.context,
      }
    : model
}

export function modelOptions(catalog: Catalog): ModelOption[] {
  return catalog.providers
    .filter((p) => p.enabled)
    .flatMap((p) =>
      p.models
        .filter((m) => m.enabled)
        .map(withSampleDetails)
        .map((m) => ({
          id: m.id,
          name: m.name || m.request,
          provider: p.name,
          protocol: p.protocol,
          request: m.request,
          tools: m.tools,
          vision: m.vision,
          reasoning: m.reasoning,
          reasoningLevels: m.reasoningLevels,
          kind: m.kind,
          context: m.context,
        })),
    )
}

export function chatDefaultID(providers: Provider[], selected: string) {
  let first = ''
  for (const provider of providers) {
    if (!provider.enabled) continue
    for (const model of provider.models) {
      if (!model.enabled || model.kind !== 'chat') continue
      if (model.id === selected) return selected
      first ||= model.id
    }
  }
  return first
}

export function approvalModelIssue(selected: string | undefined, models: ModelOption[], demo: boolean) {
  if (demo) return '离线演示不支持自动审批'
  if (selected && !models.some((m) => m.kind === 'chat' && m.id === selected)) return '指定的审批模型不可用'
  return ''
}

function positive(n: number | null) {
  return n !== null && Number.isSafeInteger(n) && n > 0 ? n : null
}
export function cleanCatalog(catalog: Catalog): Catalog {
  const ids = new Set<string>()
  function id(value: string) {
    if (typeof value !== 'string' || !/^[\w-]+$/.test(value) || ids.has(value))
      throw Error('无效的模型或提供商标识')
    ids.add(value)
    return value
  }
  const providers = catalog.providers.map((p): Provider => {
    if (!p.name.trim() || !Object.hasOwn(protocols, p.protocol) || !validUrl(p.url)) {
      throw Error('提供商配置无效')
    }
    const requests = new Set<string>()
    const models = p.models.map((m): Model => {
      const request = m.request.trim()
      if (!request || requests.has(request) || !Object.hasOwn(kinds, m.kind)) throw Error('模型配置无效')
      requests.add(request)
      return withSampleDetails({
        id: id(m.id),
        route: m.kind === 'chat' ? m.route : undefined,
        overrides: m.kind === 'chat' ? capabilityOverrides(m.overrides) : undefined,
        request,
        name: m.name?.trim() || '',
        kind: m.kind,
        enabled: m.enabled === true,
        example: m.example === true,
        tools: m.kind === 'chat' && m.tools === true,
        vision: m.kind === 'chat' && m.vision === true,
        reasoning: m.kind === 'chat' && m.reasoning === true,
        reasoningLevels: m.kind === 'chat' && m.reasoning ? reasoningLevels(m.reasoningLevels) : undefined,
        context: ['chat', 'embedding'].includes(m.kind) ? positive(m.context) : null,
        output: m.kind === 'chat' ? positive(m.output) : null,
      })
    })
    return {
      id: id(p.id),
      preset: p.preset,
      name: p.name.trim(),
      protocol: p.protocol,
      url: p.url.trim(),
      enabled: p.enabled === true,
      example: p.example === true,
      models,
    }
  })
  function active(id?: string, kind: ModelKind = 'chat') {
    return id && providers.some((p) => p.enabled && p.models.some((m) => m.enabled && m.kind === kind && m.id === id)) ? id : ''
  }
  return {
    providers,
    defaultModel: chatDefaultID(providers, catalog.defaultModel),
    toolModel: active(catalog.toolModel),
    // A missing manual reviewer must not silently switch to the conversation model.
    approvalModel: catalog.approvalModel ?? '',
    embeddingModel: active(catalog.embeddingModel, 'embedding'),
  }
}
