import { cleanCatalog, initialCatalog, kinds, modelOptions, protocols, type ModelOption } from './models'
import { load } from './storage'
import { modelEffort, reasoningLevels } from './reasoning'

export const permissions = {
  工作区只读: '仅查看文件、搜索内容和比对差异，不执行命令。',
  工作区读写: '可修改工作区文件，在沙箱内执行命令。越界需你确认。',
  自动审批: '常规读取和查询直接执行，其他操作由模型审核，必要时请你确认。命令可访问工作区外。',
  完全权限: '工具调用无需逐次确认，命令可访问工作区外。',
}
// Keep persisted mode keys independent of the wording shown in the UI.
export const modes = {
  从零会话: {
    label: '本次对话',
    description: '仅使用本次对话中的消息和附件。',
  },
  独立会话: {
    label: '项目文件',
    description: '可读取当前工作区的文件，不引用历史对话。',
  },
  项目连续: {
    label: '历史对话',
    description: '可引用项目文件和已共享的对话。',
  },
}
export type Mode = keyof typeof modes
export type Permission = keyof typeof permissions

export const windowsShells = { 'git-bash': 'Git Bash', wsl: 'WSL', powershell: 'PowerShell' }
export type WindowsShell = keyof typeof windowsShells
export function readWindowsShell(value: unknown): WindowsShell | undefined {
  return typeof value === 'string' && Object.hasOwn(windowsShells, value) ? value as WindowsShell : undefined
}

// Earlier v2 snapshots stored the display labels as permission values.
function readPermission(value: unknown, fallback: Permission): Permission {
  if (value === '只读') return '工作区只读'
  if (value === '编码') return '工作区读写'
  if (value === 'AI 审批') return '自动审批'
  if (value === '完全访问') return '完全权限'
  return typeof value === 'string' && Object.hasOwn(permissions, value) ? (value as Permission) : fallback
}

export interface Agent {
  id: string
  name: string
  job: string
  model: string
  // Omitted inherits from the parent. An explicit empty string uses the model default.
  reasoningEffort?: string
  prompt: string
  skills: string
  limit: Permission | ''
  delegate: boolean
}
export type Section = 'general' | 'context' | 'voice' | 'model' | 'agent' | 'environment' | 'platform'
export interface EnvironmentSettings {
  autoDiscover: boolean
  extraPath: string[]
  variables: Record<string, string>
  trusted: { path: string; access: 'read' | 'write'; identity: string }[]
  parallel: boolean
  workspaceLimit: number
  globalLimit: number
  snapshots: boolean
  ignoreGit: boolean
  maxFileMiB: number
}

export function readEnvironment(raw?: Partial<EnvironmentSettings>): EnvironmentSettings {
  const limit = (n: number | undefined, max: number, fallback: number) =>
    n && Number.isInteger(n) && n >= 1 && n <= max ? n : fallback
  return {
    autoDiscover: raw?.autoDiscover !== false,
    extraPath: Array.isArray(raw?.extraPath) ? raw.extraPath.filter(path => typeof path === 'string' && path) : [],
    variables: Object.fromEntries(Object.entries(raw?.variables ?? {}).filter(([, value]) => typeof value === 'string')),
    trusted: Array.isArray(raw?.trusted) ? raw.trusted.filter(d => typeof d?.path === 'string' && (d.access === 'read' || d.access === 'write') && typeof d.identity === 'string') : [],
    parallel: raw?.parallel !== false,
    workspaceLimit: limit(raw?.workspaceLimit, 32, 4),
    globalLimit: limit(raw?.globalLimit, 64, 8),
    snapshots: raw?.snapshots !== false,
    ignoreGit: raw?.ignoreGit !== false,
    maxFileMiB: limit(raw?.maxFileMiB, 64, 64),
  }
}
export interface Options {
  reasoningEffort?: string
  fontSize: number
  sendKey: 'Enter' | 'Ctrl + Enter'
  permission: Permission
  mode: Mode
  tts: string
}
export interface Preferences extends Options {
  windowsShell?: WindowsShell
  environment?: EnvironmentSettings
  roles: Agent[]
  memory: boolean
  asrAdapter: string
  rate: string
  voiceId: string
}
export interface PublicConfig extends Options {
  models: ModelOption[]
  defaultModel: string
}
export type ChangePreferences = (value: Partial<Preferences>) => void

// Older preferences can still contain the former main role.
export const isSubAgent = (agent: Agent) => agent.id !== 'main'

export const builtInRoles: Agent[] = [
  {
    id: 'dev',
    name: '开发工程师',
    job: '实现改动，运行验证',
    prompt: '在授权的工作树内实现改动，报告修改范围和实际运行的验证结果。',
    skills: '',
    model: '',
    limit: '工作区读写',
    delegate: false,
  },
  {
    id: 'review',
    name: '代码审阅',
    job: '检查差异与回归风险',
    prompt: '检查当前差异，按严重程度列出问题、文件位置和复现条件。',
    skills: '',
    model: '',
    limit: '工作区只读',
    delegate: false,
  },
  {
    id: 'research',
    name: '研究员',
    job: '查阅资料，核对来源',
    prompt: '定位一手资料，标明出处和未核实的结论。',
    skills: '',
    model: '',
    limit: '工作区只读',
    delegate: false,
  },
]
export const keys = {
  public: 'quail.public.v2',
  preferences: 'quail.preferences.v2',
  models: 'quail.models.v2',
  memory: 'quail.memories.v2',
  font: 'quail.fontSize',
}
export const defaults: Preferences = {
  fontSize: 14,
  sendKey: 'Enter',
  permission: '工作区读写',
  mode: '独立会话',
  roles: builtInRoles,
  memory: false,
  voiceId: '',
  rate: '1×',
  asrAdapter: '',
  tts: '',
}
export function readPreferences(): Preferences {
  const p = {
    ...defaults,
    fontSize: Number(load(keys.font, 14)),
    ...load<Partial<Preferences>>(keys.preferences, {}),
  }
  const roles = Array.isArray(p.roles)
    ? p.roles.filter((r) => r && typeof r.id === 'string' && typeof r.name === 'string')
    : []
  return {
    ...p,
    windowsShell: readWindowsShell(p.windowsShell),
    environment: readEnvironment(p.environment),
    roles: (roles.length ? roles : builtInRoles).map(({ id, name, job, model, reasoningEffort, prompt, skills, limit, delegate }) => ({
      id,
      name,
      job,
      model,
      reasoningEffort: typeof reasoningEffort === 'string' ? reasoningEffort : undefined,
      prompt,
      skills,
      limit: limit === '' ? '' : readPermission(limit, '工作区只读'),
      delegate,
    })),
    permission: readPermission(p.permission, defaults.permission),
    reasoningEffort: typeof p.reasoningEffort === 'string' ? p.reasoningEffort : '',
    mode: Object.hasOwn(modes, p.mode) ? p.mode : defaults.mode,
    fontSize: [13, 14, 15, 16].includes(p.fontSize) ? p.fontSize : 14,
    sendKey: p.sendKey === 'Ctrl + Enter' ? p.sendKey : 'Enter',
  }
}
export const initialConfig: PublicConfig = publicConfig({
  ...defaults,
  defaultModel: initialCatalog.defaultModel,
  models: modelOptions(initialCatalog),
})

export function publicConfig(value: PublicConfig): PublicConfig {
  const models = value.models
    .filter(
      (m) => m && typeof m.id === 'string' && typeof m.name === 'string' && Object.hasOwn(kinds, m.kind),
    )
    .map(({ id, name, provider, kind, context, request, protocol, tools, vision, reasoning, reasoningLevels: levels }) => ({
      id,
      name,
      provider: String(provider ?? ''),
      protocol: protocol && Object.hasOwn(protocols, protocol) ? protocol : undefined,
      request: typeof request === 'string' ? request : name,
      tools: tools === true,
      vision: vision === true,
      reasoning: reasoning === true,
      reasoningLevels: kind === 'chat' && reasoning ? reasoningLevels(levels) : undefined,
      kind,
      context: Number.isSafeInteger(context) ? context : null,
    }))
  const selected = models.find((m) => m.kind === 'chat' && m.id === value.defaultModel)
  return {
    models,
    reasoningEffort: modelEffort(selected, value.reasoningEffort),
    permission: readPermission(value.permission, defaults.permission),
    mode: Object.hasOwn(modes, value.mode) ? value.mode : defaults.mode,
    fontSize: [13, 14, 15, 16].includes(value.fontSize) ? value.fontSize : defaults.fontSize,
    sendKey: value.sendKey === 'Ctrl + Enter' ? value.sendKey : 'Enter',
    defaultModel: selected?.id ?? '',
    tts: models.find((m) => m.kind === 'tts' && m.id === value.tts)?.id ?? '',
  }
}

export function readConfig(data: PublicConfig = load(keys.public, initialConfig)): PublicConfig {
  if (!Array.isArray(data?.models)) return initialConfig
  // Older workspace snapshots only carried the display name. Restore public fields from the catalog.
  if (data.models.some((m) => m && typeof m.request !== 'string')) {
    try {
      const models = modelOptions(cleanCatalog(load(keys.models, initialCatalog)))
      const byId = new Map(models.map((m) => [m.id, m]))
      return publicConfig({ ...data, models: data.models.map((m) => byId.get(m?.id) ?? m) })
    } catch {
      return publicConfig(data)
    }
  }
  return publicConfig(data)
}
