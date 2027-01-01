import type { Mode, Permission } from '../lib/preferences'
import type { FileReference } from './fileReferences'

export type DiffLine = ['+' | '-' | ' ', string]
type SearchResult = { path: string; matches: [line: number, source: string][] }
export type Step = { label: string; meta: string } & (
  | { icon: 'search'; query: string; results: SearchResult[] }
  | { icon: 'directory'; paths: string[] }
  | { icon: 'file'; path: string; start: number; lines: string[] }
  | { icon: 'edit'; path: string; start: number; lines: DiffLine[] }
  | { icon: 'terminal'; command: string; output: string; exitCode: number }
)
export type ImageAttachment = import('./host').ImageFile & { preview: string }
export type Part =
  | { t: 'activity'; items: import('./host').Activity[]; live?: boolean; git?: boolean; target?: import('./host').Target; failureReason?: string }
  | { t: 'p'; text: string; fileReferences?: FileReference[] }
  | { t: 'sketch'; text: string; preview: string }
  | { t: 'images'; target: import('./host').Target; images: import('./host').MessageImage[] }
  | { t: 'ul'; items: string[] }
  | { t: 'steps'; total: string; items: Step[] }
  | { t: 'dispatch'; id: string; name: string; disabled?: boolean }
export interface Message {
  role: 'user' | 'bot'
  sender?: string
  senderTask?: string
  time: string
  parts: Part[]
  key?: string
}
export interface ExampleSession {
  id: string
  title: string
  tokens: number
  messages: Message[]
  tasks: { name: string; summary: string }[]
}
export interface Session extends ExampleSession {
  project: string
  model: string
  reasoningEffort?: string
  permission: Permission
  mode: Mode
  attachments: { name: string; directory?: boolean; preview?: string; data?: string; mime?: string }[]
  draft: string
  fileReferences?: FileReference[]
  pending?: boolean
  compression?: 'running' | 'done'
}
// The host may omit a measurement or a policy for the current session.
export type WorkspaceSession = Omit<Session, 'tokens' | 'mode' | 'permission'> & {
  tokens?: number
  contextUsage?: import('./host').ContextUsage | null
  mode?: Mode
  permission?: Permission
  followRequest?: string
}
export type Project = { id: string; name: string; sessions: ExampleSession[] }
export type Modal = 'search' | 'sketch'
