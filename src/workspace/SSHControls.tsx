import { useRef, useState } from 'react'
import { Actions, Button, Checkbox, Dialog } from '@quail/ui'
import { useHostDocument } from '../lib/hostSettings'
import { address, call, HostError, key, type Space, type SSHAccess, type SSHStop } from './host'
import { canInspectSSH, sshDiagnostic, sshLabel, stopLabel } from './ssh'
import { logoutSSH, SSHLoginForm, useSSHConnections, useSSHRequest } from './SSHLogin'

type Route = { id: string; label: string; allowed: boolean }
type Access = { routes: Route[]; sshEpoch: number; configVersion: number; grantRevision: number }
type Operation = { id: string; kind: string; state: string; jobID?: string; exitCode?: number }
type Props = {
  space: Space
  refresh: () => Promise<unknown>
  warning?: string
  currentJob?: string
  onExit?: (jobID: string, state: string) => void
}
const kinds: Record<string, string> = {
  start: '终端', input: '终端输入', stop: '停止终端', restore: '恢复快照', rollback: '撤销', redo: '重做',
  write_file: '写入文件', edit_file: '编辑文件', apply_patch: '应用补丁', exec_command: '运行命令', job_stop: '停止作业', job_input: '作业输入',
}
const outcomes: Record<string, string> = {
  Unknown: '结果未知', Dispatched: '已派发', Running: '运行中', StopRequested: '停止未确认', Stopped: '已停止', Exited: '已退出',
  Succeeded: '成功', Failed: '失败', Denied: '已拒绝', Cancelled: '已取消',
}

export function SSHFailure({ message }: { message: string }) {
  const [guide, setGuide] = useState(false)
  const text = sshDiagnostic(message)
  return <div role="alert" className="grid gap-1 text-sm wrap-anywhere">
    <p className="text-negative">{text}</p>
    {text.includes('qh-runner') && <>
      <a className="w-fit underline" href="#ssh-deployment" aria-expanded={guide} onClick={e => {
        e.preventDefault()
        setGuide(!guide)
      }}>部署指引</a>
      {guide && <ol id="ssh-deployment" className="grid list-decimal gap-1 pl-5 text-xs">
        <li>Windows 安装版内置 Linux x64 和 ARM64 的 Runner。首次安装请在连接时确认。</li>
        <li>手动部署时，在远端运行 <code>~/.local/bin/qh-runner serve --root /srv/项目目录</code>，安装版连接时勾选「使用手动部署的 Runner」。</li>
      </ol>}
    </>}
  </div>
}

export function DirectoryPermission({ value, change, manual, setManual, hideLegend }: {
  value: SSHAccess; change: (permission: SSHAccess) => void; manual: boolean; setManual: (manual: boolean) => void; hideLegend?: boolean
}) {
  const { maxPermission } = useHostDocument()
  const { bundled } = useSSHConnections()
  return <fieldset className="flex flex-wrap items-center gap-3 text-sm">
    <legend className={hideLegend ? 'sr-only' : 'mb-1 text-xs text-muted'}>本次目录权限</legend>
    {(['read', 'write'] as const).map(permission => <label className="flex items-center gap-1.5" key={permission}>
      <input type="radio" name="ssh-permission" checked={value === permission} onChange={() => change(permission)}
        disabled={permission === 'write' && maxPermission === '工作区只读'} />{permission === 'read' ? '只读' : '读写'}
    </label>)}
    {bundled && <label className="flex items-center gap-1.5">
      <Checkbox checked={manual} onChange={e => setManual(e.target.checked)} />使用手动部署的 Runner
    </label>}
  </fieldset>
}

export function SSHConsent({ disable, busy, error, close, confirm }: {
  disable: boolean; busy: boolean; error: string; close: () => void; confirm: () => void
}) {
  return <Dialog title={disable ? '禁用 SSH' : '启用 SSH'} open onClose={close}>
    <p className="mb-4 text-sm">{disable
      ? '将断开所有 SSH 连接并请求停止在途操作。请核对停止结果。'
      : '允许直接登录或使用本机 OpenSSH 配置。此偏好会保存，仅在你确认时连接远端。'}</p>
    {error && <SSHFailure message={error} />}
    <Actions>
      <Button data-autofocus disabled={busy} onClick={close}>取消</Button>
      <Button variant="primary" loading={busy} onClick={confirm}>{disable ? '确认禁用' : '确认启用'}</Button>
    </Actions>
  </Dialog>
}

// Keyed to the workspace, connection epoch and state so a late reply cannot
// repopulate another connection's authorization or terminal controls.
export function SSHControls({ space, refresh, warning, currentJob, onExit }: Props) {
  const [panel, setPanel] = useState<'reconnect' | 'disconnect' | 'routes' | 'operations'>()
  const [permission, setPermission] = useState<SSHAccess>('read')
  const [manual, setManual] = useState(false)
  const [access, setAccess] = useState<Access>()
  const [operations, setOperations] = useState<Operation[]>([])
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [output, setOutput] = useState('')
  const [busy, setBusy] = useState(false)
  const working = useRef(false)
  const requestSSH = useSSHRequest()
  const workspaceID = space.id
  const connections = useSSHConnections()
  const attempt = connections.attempts.get(workspaceID)
  const closing = space.sshStop === 'requested'
  const connected = canInspectSSH(space)
  const { maxPermission } = useHostDocument()
  const writable = maxPermission !== '工作区只读'
  const terminalAllowed = connected && writable && space.sshAccess === 'write'
  async function perform(task: () => Promise<void>) {
    if (working.current || closing) return
    working.current = true
    setBusy(true); setNotice(''); setError('')
    try { await task() }
    catch (e) { setError((e as Error).message || 'SSH') }
    finally { setBusy(false); working.current = false }
  }
  function showAccess(next: Access) {
    if (!next || next.sshEpoch !== space.sshEpoch || !Array.isArray(next.routes) ||
        ![next.sshEpoch, next.configVersion, next.grantRevision].every(n => Number.isSafeInteger(n) && n >= 0)) {
      setAccess(undefined)
      setPanel(undefined)
      throw Error('模型授权已过期')
    }
    setAccess(next)
    setPanel('routes')
  }
  async function loadAccess() {
    setAccess(undefined)
    setPanel(undefined)
    const next = await call<Access>('sshAccess', { workspaceID })
    if (next?.sshEpoch !== space.sshEpoch) await refresh()
    showAccess(next)
  }
  function authorize(revoke: boolean) {
    if (!access) return
    // Pin the decision to the exact snapshot that supplied the visible routes.
    const { sshEpoch, configVersion, grantRevision, routes } = access
    const routeIDs = revoke ? [] : routes.filter(route => route.allowed).map(route => route.id)
    void perform(async () => {
      try {
        showAccess(await call<Access>('sshAuthorize', {
          workspaceID, version: sshEpoch, configVersion, grantRevision, routeIDs, decision: 'confirm',
        }))
        setNotice('已更新授权')
      } catch (e) {
        if (!(e instanceof HostError) || e.status !== 409) throw e
        // Another window may have revoked this grant. Discard our choices
        // before reading again, even if the read itself fails.
        await loadAccess()
        setNotice('授权或配置已变更，已重新读取。请核对后再确认。')
      }
    })
  }
  async function inspect() {
    const { operations } = await call<{ operations: Operation[] }>('sshOperations', { workspaceID })
    // Only the launch record identifies this terminal's final outcome. An
    // input or stop receipt for the same job cannot establish its exit.
    const job = currentJob && operations?.find(op => op.kind === 'start' && op.jobID === currentJob)
    if (currentJob && job && ['Exited', 'Stopped', 'Cancelled', 'Failed', 'Succeeded'].includes(job.state)) {
      onExit?.(currentJob, job.state)
    }
    setOperations(operations ?? [])
    setPanel('operations')
  }
  async function reconcile() {
    const result = await call<{ sshState: Space['sshState'] }>('sshReconcile', { workspaceID, version: space.sshEpoch })
    await refresh()
    if (result.sshState === 'pending') setNotice('仍有待核对的操作，请勿重发。')
    else if (result.sshState === 'ready') setNotice('已完成核对')
    else throw Error('未能确认结果')
    if ((panel === 'operations' && result.sshState === space.sshState) || (currentJob && result.sshState === 'ready')) await inspect()
  }
  async function terminal(action: 'stop' | 'output', jobID: string) {
    if (!terminalAllowed) return
    const result = await call<{ text: string }>('terminal', { workspaceID, action, jobID, key: action === 'stop' ? key() : undefined })
    if (action === 'stop') setNotice('已请求停止，停止未确认')
    else setOutput(result.text || '暂无新输出')
    await inspect()
  }
  async function disconnect() {
    const result = await call<{ sshStop: SSHStop }>('disconnect', { workspaceID })
    setNotice(stopLabel(result.sshStop))
    setPanel(undefined)
    await refresh()
  }
  function reconnect(sshLoginID?: string) {
    setPanel(undefined)
    setNotice('')
    const started = connections.start(workspaceID, async signal => {
      const fields = { workspaceID, sshLoginID, permission: writable ? permission : 'read', decision: 'confirm', manualRunner: manual || undefined }
      try {
        if (!await requestSSH('reconnect', fields, space.host, signal)) {
          if (sshLoginID) logoutSSH(sshLoginID)
          return
        }
      } catch (e) {
        if (sshLoginID) logoutSSH(sshLoginID)
        throw e
      }
      await refresh()
    })
    if (!started && sshLoginID) logoutSSH(sshLoginID)
  }
  if (attempt?.controller) return <div className="grid min-w-0 gap-2 text-sm wrap-anywhere">
    <div className="font-medium">{address(space)}</div>
    <div className="flex items-center justify-between gap-2">
      <span role="status">正在连接 SSH…</span>
      <Button size="sm" onClick={() => attempt.controller?.abort()}>取消连接</Button>
    </div>
  </div>
  const options = <DirectoryPermission value={permission} change={setPermission} manual={manual} setManual={setManual} />
  return <fieldset disabled={busy || closing} className="grid min-w-0 gap-2 text-sm wrap-anywhere">
    <div className="font-medium">{address(space)}</div>
    {warning && !panel && <p role="alert" className="text-negative">{warning}</p>}
    <div className="flex flex-wrap gap-x-3 gap-y-1 text-xs text-muted" role="status">
      <span>{sshLabel(space)}</span>
      {connected && <span>{space.sshAccess === 'write' ? '目录读写' : '目录只读'}</span>}
      {connected && space.sshSandbox === false && <span>沙箱不可用，无法启动命令。请检查 bwrap 和用户命名空间。</span>}
      {!!space.sshInFlight && <span>在途 {space.sshInFlight}</span>}
      {stopLabel(space.sshStop) && <span>{stopLabel(space.sshStop)}</span>}
    </div>
    {space.sshState === 'conflict' && <p className="text-xs text-negative">请核对节点、目录和仓库身份后再连接。</p>}
    {connected && space.sshState === 'pending' && <p className="text-xs text-negative">结果未知，暂停写入。请先核对原操作，勿重复发送。</p>}
    <div className="flex flex-wrap gap-1">
      {connected && <Button size="sm" onClick={() => perform(loadAccess)}>模型授权</Button>}
      {connected && <Button size="sm" onClick={() => perform(inspect)}>查看操作</Button>}
      {connected && <Button size="sm" disabled={!!space.sshInFlight} onClick={() => perform(reconcile)}>核对结果</Button>}
      {connected && !!space.sshInFlight && <Button size="sm" onClick={() => perform(async () => { await refresh() })}>刷新状态</Button>}
      {!closing && space.sshState !== 'connecting' && <Button size="sm" onClick={() => { connections.clear(workspaceID); setError(''); setPanel('reconnect') }}>重连 SSH</Button>}
      {connected && <Button size="sm" onClick={() => { setError(''); setPanel('disconnect') }}>断开 SSH</Button>}
    </div>
    {!closing && panel === 'reconnect' && space.host.includes('@') ? (
      <SSHLoginForm workspace={space} cancel={() => setPanel(undefined)}
        onLogin={({ sshLoginID }) => reconnect(sshLoginID)}>
        {options}
      </SSHLoginForm>
    ) : !closing && (panel === 'reconnect' || panel === 'disconnect') && <>
      {panel === 'reconnect' ? options :
        <p className="text-xs">将请求停止此工作区的在途操作。断开后请核对停止结果。</p>}
      <Actions><Button onClick={() => setPanel(undefined)}>取消</Button>
        <Button variant="primary" onClick={() => panel === 'reconnect' ? reconnect() : perform(disconnect)}>{panel === 'reconnect' ? '确认重连' : '确认断开'}</Button>
      </Actions>
    </>}
    {panel === 'routes' && connected && access && <>
      <p>允许把此工作区的材料发送到所选模型目标，仅限本次连接。</p>
      {!access.routes.length && <p className="text-xs text-muted">暂无可用模型目标</p>}
      {access.routes.map(route => <label key={route.id} className="flex items-center gap-2">
        <Checkbox checked={route.allowed} onChange={e => {
          setNotice('')
          setAccess({ ...access, routes: access.routes.map(r => r.id === route.id ? { ...r, allowed: e.target.checked } : r) })
        }} />{route.label}
      </label>)}
      <Actions><Button onClick={() => authorize(true)}>撤销全部</Button>
        <Button disabled={!access.routes.length} variant="primary" onClick={() => authorize(false)}>保存授权</Button>
      </Actions>
    </>}
    {panel === 'operations' && connected && <ul className="grid max-h-[30vh] gap-1 overflow-auto text-xs">
      {!operations.length && <li>暂无操作</li>}
      {operations.map(op => <li key={op.id} className="flex flex-wrap items-center gap-2 rounded-md bg-neutral-50 px-2 py-1.5">
        <span className="mr-auto">{kinds[op.kind] ?? '远端操作'}{op.jobID && ` · ${op.jobID}`}</span>
        <span>{outcomes[op.state] ?? '结果未知'}</span>
        {Number.isInteger(op.exitCode) && <span>退出码 {op.exitCode}</span>}
        {terminalAllowed && op.kind === 'start' && op.jobID && op.jobID !== currentJob && ['Running', 'Unknown', 'StopRequested'].includes(op.state) && <>
          <Button size="sm" onClick={() => perform(() => terminal('output', op.jobID!))}>输出</Button>
          {op.state !== 'StopRequested' && <Button size="sm" onClick={() => perform(() => terminal('stop', op.jobID!))}>停止终端</Button>}
        </>}
      </li>)}
    </ul>}
    {panel === 'operations' && output && <pre className="max-h-[24vh] overflow-auto text-xs whitespace-pre-wrap">{output}</pre>}
    {notice && <p role="status" className="text-xs">{notice}</p>}
    {(error || attempt?.error) && <SSHFailure message={error || attempt?.error || ''} />}
  </fieldset>
}
