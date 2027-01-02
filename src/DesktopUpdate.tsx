import { useEffect, useState } from 'react'
import { call } from './workspace/host'

declare global {
  interface Window {
    qhUpdateKey?: () => string
  }
}

type Status = {
  phase: 'available' | 'downloading' | 'installing' | 'retry'
  version: string
  percent: number
}

// WebView2 can deliver the first snapshot before React mounts. There is no
// updater poll or capability probe on the browser or offline startup path.
function snapshot(): Status | null {
  const data = document.documentElement.dataset.qhUpdate
  if (!data || !window.qhUpdateKey) return null
  try {
    const status = JSON.parse(data)
    if (!['available', 'downloading', 'installing', 'retry'].includes(status?.phase)) return null
    if (!Number.isInteger(status.percent) || status.percent < 0 || status.percent > 100) return null
    return status
  } catch {
    return null
  }
}

export function DesktopUpdate() {
  const [status, setStatus] = useState(snapshot)
  useEffect(() => {
    const receive = () => setStatus(snapshot())
    window.addEventListener('qh:update', receive)
    receive()
    return () => window.removeEventListener('qh:update', receive)
  }, [])
  if (!status) return null
  const { phase, version, percent } = status
  const downloading = phase === 'downloading'
  const busy = downloading || phase === 'installing'
  const label = downloading ? `${percent}%` : phase === 'installing' ? '安装中' : phase === 'retry' ? '重试' : '更新'
  const title = busy ? (downloading ? `正在下载更新 ${label}` : '正在安装更新')
    : phase === 'retry' ? '更新失败，点击重试' : `下载并重启更新至 ${version}`

  function download() {
    const key = window.qhUpdateKey?.()
    if (!key || busy) return
    const pending: Status = { phase: 'downloading', version, percent: 0 }
    setStatus(pending)
    void call('desktopUpdate', { key }).catch(() => {
      // A native progress event may have overtaken a lost response.
      setStatus(current => current === pending ? { ...pending, phase: 'retry' } : current)
    })
  }

  return (
    <button
      type="button"
      data-action="update"
      className="relative h-6 w-16 shrink-0 overflow-hidden rounded-full bg-neutral-200 text-xs font-medium tabular-nums enabled:hover:bg-neutral-300"
      disabled={busy}
      aria-label={title}
      title={title}
      onClick={download}
    >
      {downloading && <span aria-hidden className="pointer-events-none absolute inset-y-0 left-0 bg-neutral-300" style={{ width: `${percent}%` }} />}
      <span className="pointer-events-none relative">{label}</span>
    </button>
  )
}
