import type { ModelOption, Provider } from './models'

// An absent value leaves the choice to the provider. Only "none" disables thinking.
const chatLevels = ['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra', 'persistent']

export function effortLabel(level?: string) {
  return level || 'default'
}

export function reasoningLevels(raw: unknown) {
  if (!Array.isArray(raw)) return undefined
  const levels = new Set<string>()
  for (const item of raw) {
    const value = typeof item === 'string' ? item : item?.effort
    if (typeof value !== 'string') continue
    const level = value.trim()
    if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(level)) continue
    const lower = level.toLowerCase()
    if (['default', 'unknown', 'invalid'].includes(lower)) continue
    levels.add(chatLevels.includes(lower) ? lower : level)
  }
  return levels.size ? [...levels] : undefined
}

// These are the choices for declaring a model by hand, never inferred capabilities.
export function supportedLevels(provider: Pick<Provider, 'protocol' | 'preset'>, request: string, declared: string[] = []) {
  const { protocol, preset } = provider
  const openCode = protocol === 'compatible' && preset === 'opencode-go'
  const id = request.trim().toLowerCase()
  if (protocol === 'anthropic' || preset === 'kimi-coding-plan' || (openCode && /^(claude-|minimax-|qwen)/.test(id)))
    return ['none', 'low', 'medium', 'high', 'xhigh', 'max']
  if (protocol === 'gemini' || (openCode && id.startsWith('gemini-')))
    return ['minimal', 'low', 'medium', 'high', 'xhigh']
  if (protocol === 'ollama') return ['none', 'low', 'medium', 'high']
  return [...new Set([...chatLevels, ...declared])]
}

export function modelEffort(model: Pick<ModelOption, 'reasoningLevels'> | undefined, effort?: string) {
  return effort && model?.reasoningLevels?.includes(effort) ? effort : ''
}

// A role following its parent can run on any enabled chat model.
export function combinedLevels(models: ModelOption[]) {
  const levels = new Set(models.flatMap((m) => m.reasoningLevels ?? []))
  const standard = chatLevels.filter((level) => levels.has(level))
  return [...new Set([...standard, ...levels])]
}

export function effortOptions(levels: string[]) {
  return ['', ...levels].map((value) => ({ value, label: effortLabel(value) }))
}
