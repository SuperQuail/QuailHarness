import type { Mode, Permission } from '../lib/preferences'
import type { FileReference } from './fileReferences'

export const globalId = 'global'
export const botName = 'Quail Bot'

export type ImageAttachment = import('./host').ImageFile & { preview: string }
export type Part =
  | { t: 'activity'; items: import('./host').Activity[]; live?: boolean; git?: boolean; target?: import('./host').Target; failureReason?: string }
  | { t: 'p'; text: string; fileReferences?: FileReference[] }
  | { t: 'images'; target: import('./host').Target; images: import('./host').MessageImage[] }
  | { t: 'dispatch'; id: string; name: string; disabled?: boolean }
export interface Message {
  role: 'user' | 'bot'
  sender?: string
  senderTask?: string
  time: string
  parts: Part[]
  key?: string
}
export interface Session {
  id: string
  title: string
  tokens?: number
  messages: Message[]
  model: string
  reasoningEffort?: string
  permission?: Permission
  mode?: Mode
  attachments: { name: string; preview?: string; data?: string; mime?: string }[]
  draft: string
  fileReferences?: FileReference[]
  pending?: boolean
  compacting?: boolean
  contextUsage?: import('./host').ContextUsage | null
  followRequest?: string
}
