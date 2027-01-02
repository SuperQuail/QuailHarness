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
}
export interface Provider {
  preset?: string
  id: string
  name: string
  protocol: Protocol
  url: string
  enabled: boolean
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

export function modelOptions(catalog: Catalog): ModelOption[] {
  return catalog.providers
    .filter((p) => p.enabled)
    .flatMap((p) =>
      p.models
        .filter((m) => m.enabled)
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
