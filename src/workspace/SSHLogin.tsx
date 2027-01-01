import { createContext, useContext, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { Actions, Button, Dialog, Field, Input, SecretInput } from '@quail/ui'
import { call, HostError } from './host'
import { sshDiagnostic } from './ssh'

export type SSHAddress = { host: string; username: string; port: number }
export type SSHLogin = { host: string; sshLoginID: string; expiresIn: number }
type Challenge = { host: string; fingerprint: string; algorithm: string }
type Prompt = { target: string; resolve: (answer?: string) => void }
const PasswordContext = createContext<(target: string) => Promise<string | undefined>>(async () => undefined)

// The connection panel can be replaced as the SSH epoch changes. Keep the
// prompt above it and keep the answer out of React state and storage.
export function SSHAuthentication({ enabled, children }: { enabled: boolean; children: ReactNode }) {
  const active = useRef(false)
  const pending = useRef<Prompt | null>(null)
  const [prompt, setPrompt] = useState<Prompt>()
  const secret = useRef<HTMLInputElement>(null)
  const [filled, setFilled] = useState(false)
  function ask(target: string) {
    return new Promise<string | undefined>(resolve => {
      if (!active.current || pending.current) return resolve(undefined)
      pending.current = { target, resolve }
      setPrompt(pending.current)
    })
  }
  function settle(answer?: string) {
    if (secret.current) secret.current.value = ''
    pending.current?.resolve(answer)
    pending.current = null
    setFilled(false)
    setPrompt(undefined)
  }
  useLayoutEffect(() => {
    active.current = enabled
    if (!enabled) settle()
    return () => {
      active.current = false
      pending.current?.resolve()
      pending.current = null
    }
  }, [enabled])
  return <PasswordContext value={ask}>
    {children}
    {enabled && prompt && <Dialog title="输入 SSH 密码" className="max-w-[26rem]" onClose={() => settle()}>
      <form className="grid min-w-0 gap-3" autoComplete="off" onSubmit={e => {
        e.preventDefault()
        if (secret.current?.value) settle(secret.current.value)
      }}>
        <p className="text-sm wrap-anywhere">{prompt.target}</p>
        <Field label="密码" htmlFor="sshPassword">
          <SecretInput id="sshPassword" ref={secret} data-autofocus label="密码" required
            placeholder="仅用于本次登录，工作台不会保存" onChange={e => setFilled(!!e.target.value)} />
        </Field>
        <Actions>
          <Button onClick={() => settle()}>取消</Button>
          <Button type="submit" variant="primary" disabled={!filled}>确认登录</Button>
        </Actions>
      </form>
    </Dialog>}
  </PasswordContext>
}

// Only the explicit authentication challenge can prompt. An unknown result,
// rejected secret or other transport failure never resends a request.
export function useSSHRequest() {
  const ask = useContext(PasswordContext)
  return async function request<T>(op: 'sshLogin' | 'open' | 'reconnect', fields: Record<string, unknown> & { login?: object }, target: string, signal?: AbortSignal) {
    try { return await call<T>(op, fields, signal) }
    catch (e) {
      if (!(e instanceof HostError) || e.status !== 428 || !target || signal?.aborted) throw e
      const answer = await ask(target)
      if (!answer || signal?.aborted) return
      return call<T>(op, { ...fields, login: { ...fields.login, password: answer } }, signal)
    }
  }
}

export function logoutSSH(sshLoginID: string) {
  void call('sshLogout', { sshLoginID }).catch(() => {})
}

function validHost(value: string) {
  if (!value || value.length > 253) return false
  if (value.includes(':')) {
    const ip = value.startsWith('[') && value.endsWith(']') ? value.slice(1, -1) : value
    if (!/^[a-f\d:.]+$/i.test(ip)) return false
    try { return !!new URL(`http://[${ip}]/`).hostname } catch { return false }
  }
  const parts = value.split('.')
  if (/^[\d.]+$/.test(value)) return parts.length === 4 && parts.every(n => /^(0|[1-9]\d{0,2})$/.test(n) && Number(n) <= 255)
  return parts.every(part => /^[a-z\d]([a-z\d_-]{0,61}[a-z\d])?$/i.test(part))
}

export function SSHLoginForm({ workspace, initial, cancel, onLogin, children }: {
  workspace?: { id: string; host: string }
  initial?: SSHAddress
  cancel: () => void
  onLogin: (login: SSHLogin, address: SSHAddress) => void
  children?: ReactNode
}) {
  const [host, setHost] = useState(initial?.host ?? '')
  const [username, setUsername] = useState(initial?.username ?? '')
  const [port, setPort] = useState(String(initial?.port ?? 22))
  const request = useSSHRequest()
  const [challenge, setChallenge] = useState<Challenge>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const pending = useRef<AbortController | null>(null)
  const hostOK = validHost(host)
  const userOK = /^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$/.test(username)
  const portOK = /^\d{1,5}$/.test(port) && Number(port) > 0 && Number(port) <= 65535
  const valid = !!workspace || (hostOK && userOK && portOK)
  useEffect(() => () => pending.current?.abort(), [])

  async function login() {
    if (!valid || pending.current) return
    const controller = new AbortController()
    pending.current = controller
    setBusy(true)
    setError('')
    const address = { host, username, port: Number(port) }
    try {
      const hostname = host.includes(':') && !host.startsWith('[') ? `[${host}]` : host
      const target = workspace?.host ?? challenge?.host ?? `${username}@${hostname}:${port}`
      const result = await request<SSHLogin | Challenge>('sshLogin', {
        decision: 'confirm', workspaceID: workspace?.id,
        login: { ...(workspace ? {} : address), fingerprint: challenge?.fingerprint },
      }, target, controller.signal)
      if (!result) { setChallenge(undefined); return }
      if ('fingerprint' in result) {
        if (!controller.signal.aborted) setChallenge(result)
        return
      }
      setChallenge(undefined)
      if (controller.signal.aborted) logoutSSH(result.sshLoginID)
      else onLogin(result, address)
    } catch (e) {
      if (controller.signal.aborted) return
      setChallenge(undefined)
      setError(sshDiagnostic((e as Error).message))
    } finally {
      pending.current = null
      setBusy(false)
    }
  }
  return <form autoComplete="off" onSubmit={e => { e.preventDefault(); void login() }}>
    <fieldset className="grid min-w-0 gap-3" disabled={busy}>
      {challenge ? <div role="status" className="grid min-w-0 gap-2 text-sm wrap-anywhere">
        <strong>确认主机指纹</strong>
        <span>{challenge.host} · {challenge.algorithm}</span>
        <code className="select-text rounded-md bg-neutral-50 p-2">{challenge.fingerprint}</code>
        <p>请通过可信渠道核对指纹。登录成功后，工作台会记住此主机密钥。</p>
      </div> : <>
        {!workspace && <>
          <div className="grid grid-cols-[minmax(0,1fr)_6rem] gap-3">
            <Field label="主机地址" htmlFor="sshAddress" error={host && !hostOK ? '请输入 IP 地址或主机名。' : undefined}>
              <Input id="sshAddress" data-autofocus required spellCheck={false} value={host} placeholder="IP 地址或主机名"
                onChange={e => setHost(e.target.value.trim())} />
            </Field>
            <Field label="端口" htmlFor="sshPort" error={port && !portOK ? '1–65535' : undefined}>
              <Input id="sshPort" inputMode="numeric" required value={port} onChange={e => setPort(e.target.value.trim())} />
            </Field>
          </div>
          <Field label="用户名" htmlFor="sshUsername" error={username && !userOK ? '请检查用户名，最多 64 个字符。' : undefined}>
            <Input id="sshUsername" required spellCheck={false} value={username} placeholder="远端用户名"
              onChange={e => setUsername(e.target.value.trim())} />
          </Field>
        </>}
        {children}
      </>}
      {error && <p role="alert" className="text-sm text-negative">{error}</p>}
      <Actions>
        <Button onClick={cancel}>取消</Button>
        {challenge && <Button onClick={() => setChallenge(undefined)}>返回</Button>}
        <Button type="submit" variant="primary" disabled={!valid} loading={busy}>
          {challenge ? '信任并登录' : workspace ? '确认重连' : '登录'}
        </Button>
      </Actions>
    </fieldset>
  </form>
}
