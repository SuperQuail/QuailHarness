import { useEffect, useState } from 'react'
import { ChevronDown, FolderOpen, GitFork, Laptop, Plus, Server } from 'lucide-react'
import { Actions, Button, Dialog, Field, Input, Menu, Segmented, Select } from '@quail/ui'
import { address, call, type Space, type State, type SSHAccess } from './host'
import { hostAlias, validRemoteRoot } from './ssh'
import { DirectoryPermission, SSHFailure } from './SSHControls'
import { SSHLoginForm, logoutSSH, type SSHAddress, type SSHLogin } from './SSHLogin'
import { useHostDocument } from '../lib/hostSettings'

export type Project = State['projects'][number]
export type Source = 'local' | 'clone' | 'ssh' | 'disableSSH'
export type OpenFields = { root: string; host?: string; url?: string; permission?: SSHAccess; decision?: 'confirm'; sshLoginID?: string; manualRunner?: boolean }
type SourceProps = {
  state?: State
  project?: Project
  busy: boolean
  start: (source: Source, project?: Project) => void
}

export function ProjectSources({ state, project, busy, start }: SourceProps) {
  const label = project ? `添加目标 ${project.name}` : '打开项目'
  return (
    <Menu
      label={label}
      aria-label={label}
      data-action={project ? 'addTarget' : 'openProject'}
      size={project ? 'sm' : 'icon'}
      className={project ? undefined : 'size-7'}
      disabled={busy || !state}
      items={[
        { value: 'local', label: <><FolderOpen size={15} className="mr-2 inline" />打开本机文件夹</>, onSelect: () => start('local', project) },
        {
          value: 'clone', label: <><GitFork size={15} className="mr-2 inline" />克隆 Git 仓库</>,
          description: state?.cloneEnabled ? '已启用 · 公开 HTTPS 仓库' : '未启用 · 请使用 -write 启动工作台',
          disabled: !state?.cloneEnabled, onSelect: () => start('clone', project),
        },
        {
          value: 'ssh', label: <><Server size={15} className="mr-2 inline" />连接 SSH 主机</>,
          description: state?.sshEnabled ? '直接登录或使用 OpenSSH 别名' : state?.sshConfigurable ? '首次使用需确认' : '宿主未启用 SSH',
          disabled: !state?.sshEnabled && !state?.sshConfigurable, onSelect: () => start('ssh', project),
        },
        ...(!project && state?.sshConfigurable && state.sshEnabled ? [{
          value: 'disableSSH', label: '禁用 SSH', onSelect: () => start('disableSSH'),
        }] : []),
      ]}
    >
      <Plus size={16} />{project && '添加目标'}
    </Menu>
  )
}

export async function pickDirectory() {
  const { root } = await call<{ root: string }>('pickDirectory')
  return root
}

function SSHHost({ value, change }: { value: string; change: (host: string) => void }) {
  const [hosts, setHosts] = useState<string[]>()
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    const controller = new AbortController()
    call<{ hosts: string[] }>('sshHosts', {}, controller.signal)
      .then(({ hosts }) => setHosts((hosts ?? []).filter(alias => hostAlias.test(alias))))
      .catch(() => { if (!controller.signal.aborted) setFailed(true) })
    return () => controller.abort()
  }, [])
  const invalid = value && !hostAlias.test(value)
  return (
    <div className="relative">
      <Field label="SSH 别名" htmlFor="host" error={invalid ? '仅填写受信的 OpenSSH 主机别名。' : undefined}>
        <div className="q-input-wrap">
          <Input id="host" data-autofocus required value={value} spellCheck={false}
            className="pr-[calc(var(--q-height)+4px)]" placeholder="受信的 OpenSSH 别名" onChange={(e) => change(e.target.value)} />
          {!!hosts?.length && (
            <Select.Root id="sshHosts" label="受信 OpenSSH 主机" value={value} onValueChange={change}
              size="icon" variant="ghost" className="justify-center text-muted">
              <Select.Trigger><ChevronDown size={16} /></Select.Trigger>
              <Select.Content>
                <Select.Search />
                {hosts.map(host => <Select.Item key={host} value={host}>{host}</Select.Item>)}
              </Select.Content>
            </Select.Root>
          )}
        </div>
      </Field>
      {!hosts && (
        <span role="status" className={failed ? 'absolute top-0 right-0 text-xs text-muted' : 'sr-only'}>
          {failed ? '主机列表读取失败，可手动输入别名。' : '正在读取 OpenSSH 主机…'}
        </span>
      )}
    </div>
  )
}

type DialogProps = { busy: boolean; error: string; close: () => void }

export function OpenProjectDialog({ source, project, directoryPicker, submit, busy, error, clearError, close }: DialogProps & {
  source: Source
  project?: Project
  directoryPicker?: boolean
  clearError: () => void
  submit: (fields: OpenFields) => void
}) {
  const [root, setRoot] = useState('')
  const [url, setURL] = useState('')
  const [host, setHost] = useState('')
  const [method, setMethod] = useState<'direct' | 'alias'>('direct')
  const [login, setLogin] = useState<SSHLogin>()
  const [initial, setInitial] = useState<SSHAddress>()
  const [permission, setPermission] = useState<SSHAccess>('read')
  const [manual, setManual] = useState(false)
  const { maxPermission } = useHostDocument()
  const [picking, setPicking] = useState(false)
  const [pickerError, setPickerError] = useState('')
  const clone = source === 'clone'
  const remote = source === 'ssh'
  const signingIn = remote && method === 'direct' && !login
  useEffect(() => {
    if (!login) return
    const timer = window.setTimeout(() => {
      setLogin(undefined)
      setPickerError('SSH 登录已失效，请重新登录')
    }, login.expiresIn * 1000)
    return () => {
      window.clearTimeout(timer)
      logoutSSH(login.sshLoginID)
    }
  }, [login])
  useEffect(() => {
    if (error.includes('登录已失效')) setLogin(undefined)
  }, [error])
  const invalidURL = !!url && !/^https:\/\/[^\s@%?#\\/]+\/[^\s@%?#\\]+$/.test(url)
  const path = remote ? root : root.trim()
  const invalidRoot = remote && !!path && !validRemoteRoot(path)
  const valid = !!path && !invalidRoot && (!remote || (method === 'direct' ? !!login : hostAlias.test(host))) && (!clone || (!!url && !invalidURL))
  const title = clone ? '克隆 Git 仓库' : remote ? '连接 SSH 主机' : project ? '添加本机目录' : '打开项目'
  async function browse() {
    setPicking(true)
    setPickerError('')
    try {
      const selected = await pickDirectory()
      if (selected) setRoot(selected)
    } catch (e) { setPickerError((e as Error).message) }
    finally { setPicking(false) }
  }
  return (
    <Dialog title={title} className={remote && !login ? 'ssh-connect-dialog' : undefined} open onClose={() => !picking && close()}>
      {project && !remote && <p className="mb-3 text-sm wrap-anywhere">添加到「{project.name}」</p>}
      {remote && !login && <Segmented label="SSH 连接方式" className="mb-3" value={method}
        options={[{ value: 'direct', label: '直接登录', disabled: busy }, { value: 'alias', label: 'OpenSSH', disabled: busy }]}
        onValueChange={next => {
          setMethod(next)
          setPermission('read')
          setManual(false)
          setHost('')
          setRoot('')
          setPickerError('')
          clearError()
        }} />}
      {signingIn ? <SSHLoginForm initial={initial} cancel={close} onLogin={(result, address) => {
        setPermission('read')
        setManual(false)
        setLogin(result)
        setInitial(address)
        setPickerError('')
        clearError()
      }}>
        {(error || pickerError) && <SSHFailure message={error || pickerError} />}
      </SSHLoginForm> : <form autoComplete="off" onSubmit={(e) => {
        e.preventDefault()
        if (!valid || busy || picking) return
        setPickerError('')
        submit({ root: path, ...(clone ? { url } : remote ? {
          host: login?.host ?? host, sshLoginID: login?.sshLoginID, decision: 'confirm',
          manualRunner: manual || undefined,
          permission: maxPermission === '工作区只读' ? 'read' : permission,
        } : {}) })
      }}>
        {remote && busy && <div className="grid content-center gap-3 text-sm">
          <p role="status" className="wrap-anywhere">正在连接 {login?.host ?? host}…</p>
          <Actions><Button onClick={close}>取消连接</Button></Actions>
        </div>}
        <fieldset className="grid min-w-0 gap-3" disabled={busy || picking} style={remote && busy ? { display: 'none' } : undefined}>
          {clone && (
            <Field label="仓库地址" htmlFor="cloneURL" error={invalidURL ? '请使用不含凭据和查询参数的 HTTPS 地址。' : undefined}>
              <Input id="cloneURL" data-autofocus type="url" required value={url} maxLength={4096} spellCheck={false}
                placeholder="公开仓库的 HTTPS 地址" onChange={(e) => setURL(e.target.value.trim())} />
            </Field>
          )}
          {remote && (login ? <div className="flex items-center justify-between gap-2 text-sm">
            <span role="status" className="wrap-anywhere">已登录 {login.host}</span>
            <Button size="sm" onClick={() => { setLogin(undefined); setRoot(''); clearError() }}>切换账号</Button>
          </div> : <SSHHost value={host} change={setHost} />)}
          <Field label={clone ? '本机父目录' : remote ? '远端目录' : '本机目录'} htmlFor="root"
            error={invalidRoot ? '请填写规范 Linux 绝对路径，避开根目录、保留目录和相对路径段。' : undefined}>
            <div className="flex gap-2">
              <Input id="root" data-autofocus={source === 'local' || undefined} autoFocus={!!login} required spellCheck={false}
                value={root} onChange={(e) => setRoot(e.target.value)} placeholder={remote ? '远端绝对路径' : '已存在的文件夹路径'} />
              {clone && directoryPicker && <Button onClick={browse} loading={picking}>选择文件夹</Button>}
            </div>
          </Field>
          {clone && <p className="text-xs text-muted">将在父目录下新建同名仓库文件夹。</p>}
          {remote && <DirectoryPermission hideLegend value={permission} change={setPermission} manual={manual} setManual={setManual} />}
          {remote && error && <SSHFailure message={error} />}
          {!remote && (pickerError || error) && <p role="alert" className="text-negative wrap-anywhere">{pickerError || error}</p>}
          <Actions>
            <Button onClick={close}>取消</Button>
            <Button type="submit" disabled={!valid} loading={busy} variant="primary">
              {clone ? (busy ? '正在克隆' : '克隆并打开') : login ? '打开目录' : remote ? '连接' : '打开'}
            </Button>
          </Actions>
        </fieldset>
      </form>}
    </Dialog>
  )
}

export function ManageProjectDialog({ state, project, rename, update, start, busy, error, close }: DialogProps & SourceProps & {
  project: Project
  rename: boolean
  update: (op: 'renameProject' | 'setDefault', value: string) => void
}) {
  const [name, setName] = useState(project.name)
  return (
    <Dialog title={rename ? '重命名项目' : '管理目标'} open onClose={close}>
      {rename ? (
        <form className="grid gap-3" onSubmit={(e) => {
          e.preventDefault()
          if (name.trim()) update('renameProject', name.trim())
        }}>
          <Field label="项目名称" htmlFor="projectName">
            <Input id="projectName" data-autofocus value={name} required disabled={busy} onChange={(e) => setName(e.target.value)} />
          </Field>
          <Actions>
            <Button disabled={busy} onClick={close}>取消</Button>
            <Button type="submit" variant="primary" loading={busy} disabled={!name.trim() || name.trim() === project.name}>重命名</Button>
          </Actions>
        </form>
      ) : (
        <>
          <div className="mb-2 flex items-center justify-between gap-2">
            <strong className="min-w-0 truncate" title={project.name}>{project.name}</strong>
            <ProjectSources state={state} busy={busy} start={start} project={project} />
          </div>
          {state?.workspaces?.filter((w) => w.projectID === project.id).map((w: Space) => (
            <div key={w.id} className="flex items-center gap-2 py-2 text-sm">
              {w.host ? <Server size={15} /> : <Laptop size={15} />}
              <span className="min-w-0 flex-1 wrap-anywhere">{w.name}
                <span className="block text-xs text-muted">{address(w)}{w.unavailable ? ' · 不可用' : ''}</span>
              </span>
              <Button size="sm" disabled={busy || !!w.unavailable || project.defaultWorkspaceID === w.id}
                onClick={() => update('setDefault', w.id)}>{project.defaultWorkspaceID === w.id ? '默认目标' : '设为默认'}</Button>
            </div>
          ))}
        </>
      )}
      {error && <p role="alert" className="mt-2 text-negative wrap-anywhere">{error}</p>}
    </Dialog>
  )
}
