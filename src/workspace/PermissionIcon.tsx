import { Ban, MessageSquare, Shield } from 'lucide-react'
import type { Permission } from '../lib/preferences'

const paths = {
  工作区只读: (
    <>
      <path d="M2 12C2 10.18 6.15 5.25 12 5.25S22 10.18 22 12 17.85 18.75 12 18.75 2 13.82 2 12Z" />
      <circle cx="12" cy="12" r="3.05" />
    </>
  ),
  工作区读写: (
    <>
      <path d="M4.85 14.65 15.65 3.85a3.182 3.182 0 0 1 4.5 4.5L9.35 19.15q-.58.58-1.38.78l-3.54.885c-.805.201-1.446-.44-1.245-1.245l.885-3.54q.2-.8.78-1.38Z" />
      <path d="m13.9 5.6 4.5 4.5M13.45 20.8h7.45" />
    </>
  ),
  自动审批: (
    <>
      <path d="M13.34 3.03C12.8 2.78 12.41 2.6 12 2.6c-1.04 0-2.9 1.4-6.8 2.16-1 .195-1.45.79-1.45 1.79v4.05c0 4.95 3 8.37 7.36 10.51q.89.44 1.78 0c4.17-2.05 7.11-5.22 7.34-9.86" />
      <path d="m8.36 12.04 1.65 1.65q.93.93 1.86 0l3.87-3.87" />
      <path d="M19.1 1.75C19.64 3.81 20.29 4.46 22.35 5 20.29 5.54 19.64 6.19 19.1 8.25 18.56 6.19 17.91 5.54 15.85 5 17.91 4.46 18.56 3.81 19.1 1.75Z" strokeWidth="1.3" />
    </>
  ),
  完全权限: (
    <>
      <path d="M12.88 10.4V6.96a4.36 4.36 0 0 1 8.72 0V8.4" />
      <path d="M6.32 10.4h6.56c2.86 0 3.92 1.06 3.92 3.92v3.16c0 2.86-1.06 3.92-3.92 3.92H6.32c-2.86 0-3.92-1.06-3.92-3.92v-3.16c0-2.86 1.06-3.92 3.92-3.92Z" />
      <path d="M9.6 14.6v2.6" />
    </>
  ),
} satisfies Record<Permission, React.ReactNode>

type ModeLabel = Permission | '本次对话' | '未启用工具' | '访问模式'

export function PermissionIcon({ mode }: { mode: ModeLabel }) {
  if (mode === '本次对话') return <MessageSquare size={16} aria-hidden />
  if (mode === '未启用工具') return <Ban size={16} aria-hidden />
  if (mode === '访问模式') return <Shield size={16} aria-hidden />
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" aria-hidden fill="none" stroke="currentColor"
      strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" shapeRendering="geometricPrecision">
      {paths[mode]}
    </svg>
  )
}
