import { useRef, useState } from 'react'
import { Button, Dialog, Input } from '@quail/ui'
import { useHostDocument } from '../lib/hostSettings'
import { windowsShells, type WindowsShell } from '../lib/preferences'
import { call, key, type Space } from './host'
import { HostFiles } from './HostFiles'
import { SSHControls, SSHFailure } from './SSHControls'
import { canInspectSSH } from './ssh'

type Job = { jobID: string; text: string; state: string; shell?: WindowsShell | 'pwsh' | 'sh' }
type WorkspaceProps = {
  space: Space
  sessionID?: string
  botOwned: boolean
  refresh: () => Promise<void>
  writable: boolean
  ssh: boolean
  warning?: string
  open: boolean
  close: () => void
}
export function WorkspaceTools({ space, sessionID, botOwned, refresh, writable, ssh, open, warning, close }: WorkspaceProps) {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [command, setCommand] = useState('')
  const [job, setJob] = useState<Job>()
  const working = useRef(false)
  const { shellStatus, maxPermission } = useHostDocument()
  const workspaceID = space.id
  const available = !space.unavailable && (!space.host || (ssh && space.sshState === 'ready'))
  const canWrite = available && writable && (!space.host || space.sshAccess === 'write')
  const canStart = canWrite && (!space.host || space.sshSandbox === true)
  const observe = !!job?.jobID && (space.host
    ? ssh && space.sshAccess === 'write' && maxPermission !== '工作区只读' && canInspectSSH(space)
    : canWrite)
  const running = job?.state.toLowerCase() === 'running'
  const stopping = job?.state === 'StopRequested'
  const unknown = job?.state === 'Unknown'
  async function terminal(action: string) {
    const start = action === 'start'
    if (working.current || (start || action === 'input' ? !canStart : !observe)) return
    working.current = true
    setBusy(true)
    setError('')
    const text = start ? command : action === 'input' ? command + '\n' : undefined
    try {
      const result = await call<Job>('terminal', {
        workspaceID, action, jobID: start ? undefined : job?.jobID, text, key: action === 'output' ? undefined : key(),
      })
      setJob({ ...result, shell: start ? result.shell : job?.shell, text: (start ? '' : job?.text ?? '') + result.text })
      if (text) setCommand('')
    } catch (e) {
      if (space.host && action !== 'output') {
        // Never offer the submitted keys as a new command when the reply was lost.
        setCommand('')
        setJob({ jobID: start ? '' : job?.jobID ?? '', state: 'Unknown', text: job?.text ?? '' })
      }
      setError((e as Error).message || '操作失败')
    } finally {
      setBusy(false)
      working.current = false
    }
  }
  const shell = running ? job?.shell : space.host ? 'sh' : shellStatus?.shell
  const environment = shell === 'pwsh' ? 'PowerShell 7' : shell === 'sh' ? 'sh' : shell && windowsShells[shell]
  if (!open && !warning) return null
  return <Dialog title={space.name} onClose={close}><fieldset disabled={busy} className="grid min-w-0 gap-3 text-sm wrap-anywhere">
    {ssh && space.host ? <SSHControls key={JSON.stringify([space.sshState, space.sshStop === 'requested'])} space={space} refresh={refresh} warning={warning} currentJob={job?.jobID}
        onExit={(jobID, state) => setJob(prior => prior?.jobID === jobID ? { ...prior, state } : prior)} /> :
      <div className="grid min-w-0 gap-1 border-b border-line pb-3">
        <span className="truncate text-xs text-muted">{space.host ? `SSH ${space.host}` : '本机'} · {space.repositoryID ? 'Git 仓库' : '普通目录'}</span>
        <span className="truncate text-left text-sm" title={space.root} dir="rtl"><bdi dir="ltr">{space.root}</bdi></span>
      </div>}
    {available && <HostFiles key={JSON.stringify([sessionID, botOwned, space.sshAccess])} workspaceID={workspaceID} sessionID={sessionID} botOwned={botOwned} readOnly={!!space.host && !canWrite} git={!!space.repositoryID} />}
    {(canStart || observe) && <>
      <strong>命令终端{environment && ` · ${environment}`} {job && (unknown ? '结果未知' : stopping ? '停止未确认' : running ? '运行中' : '已退出')}</strong>
      {canStart && <Input aria-label="终端输入" disabled={unknown || stopping} value={command} onChange={e => setCommand(e.target.value)} />}
      <div className="flex flex-wrap gap-1">
        {canStart && <Button size="sm" disabled={!command.trim() || running || stopping || unknown} onClick={() => terminal('start')}>执行</Button>}
        {observe && <>
          {running && canStart && <Button size="sm" disabled={!command} onClick={() => terminal('input')}>输入</Button>}
          <Button size="sm" onClick={() => terminal('output')}>输出</Button>
          {(running || unknown) && <Button size="sm" onClick={() => terminal('stop')}>停止终端</Button>}
        </>}
      </div>
    </>}
    {error && (space.host ? <SSHFailure message={error} /> : <p role="alert" className="text-red-700">{error}</p>)}
    {job && <pre className="max-h-[38vh] overflow-auto text-xs whitespace-pre-wrap">{job.text}</pre>}
  </fieldset></Dialog>
}
