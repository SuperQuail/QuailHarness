import { useEffect, useRef, useState } from 'react'
import { Button } from '@quail/ui'
import { ProviderLogo } from '../components/ProviderLogo'
import { signInHostProvider, signOutHostProvider } from '../lib/hostSettings'
import type { ProviderPreset } from '../lib/models'

type Props = {
  active: boolean
  preset: ProviderPreset
  providerID: string
  signedIn: boolean
  authorized: boolean
  demo: boolean
  hosted: boolean
}

const detail = (err: unknown, fallback: string) =>
  err instanceof Error && err.message ? err.message : fallback

const isAbort = (err: unknown) =>
  (err instanceof DOMException && err.name === 'AbortError') ||
  (err instanceof Error && err.name === 'AbortError')

/**
 * Browser sign-in panel driven purely by preset auth metadata. Tokens stay in
 * the host; this component only tracks the in-flight request and its snapshot.
 */
export function ProviderAuth({ active, preset, providerID, signedIn, authorized, demo, hosted }: Props) {
  const [pending, setPending] = useState<'signin' | 'signout' | null>(null)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [guide, setGuide] = useState(false)
  const controller = useRef<AbortController | null>(null)
  const runSeq = useRef(0)

  // Switching away from this provider or hiding the section invalidates any
  // late answer and aborts the HTTP wait so the host can stop its flow.
  useEffect(() => {
    const invalidate = () => {
      runSeq.current++
      controller.current?.abort()
      controller.current = null
      setPending(null)
    }
    if (!active) {
      invalidate()
      return
    }
    const onHide = () => invalidate()
    window.addEventListener('qh:settings-hide', onHide)
    return () => {
      window.removeEventListener('qh:settings-hide', onHide)
      invalidate()
    }
  }, [active, providerID])

  useEffect(() => {
    setError('')
    setNotice('')
    setGuide(false)
  }, [providerID])

  async function signIn() {
    if (pending || demo || !hosted) return
    const run = ++runSeq.current
    controller.current?.abort()
    const ctrl = new AbortController()
    controller.current = ctrl
    setPending('signin')
    setError('')
    setNotice('')
    setGuide(false)
    try {
      const result = await signInHostProvider(preset.id, providerID, ctrl.signal)
      if (runSeq.current !== run || ctrl.signal.aborted || result.aborted) return
      setNotice(result.notice)
      setGuide(!result.notice)
    } catch (err) {
      if (runSeq.current !== run || ctrl.signal.aborted || isAbort(err)) return
      setNotice('')
      setGuide(false)
      setError(detail(err, '登录失败，请稍后重试。'))
    } finally {
      if (runSeq.current === run) {
        setPending(null)
        if (controller.current === ctrl) controller.current = null
      }
    }
  }

  function cancel() {
    runSeq.current++
    controller.current?.abort()
    controller.current = null
    setPending(null)
    setNotice('已取消登录。')
  }

  async function signOut() {
    if (pending) return
    const run = ++runSeq.current
    setPending('signout')
    setError('')
    setNotice('')
    setGuide(false)
    try {
      const result = await signOutHostProvider(preset.id, providerID)
      if (runSeq.current !== run) return
      setNotice(result.notice || '已退出登录。')
    } catch (err) {
      if (runSeq.current !== run) return
      setNotice('')
      setGuide(false)
      setError(detail(err, '退出登录失败，请稍后重试。'))
    } finally {
      if (runSeq.current === run) setPending(null)
    }
  }

  const label = preset.loginLabel || 'Continue'
  const disabled = demo || !hosted || pending !== null

  return (
    <div id="qm-auth" data-auth={preset.auth} className="mt-4 flex flex-col items-start gap-2">
      {signedIn ? (
        <>
          <div className="flex flex-wrap items-center gap-3">
            <span data-auth-state="connected" className="text-sm font-medium">
              已连接
            </span>
            <Button
              data-act="auth-signout"
              loading={pending === 'signout'}
              disabled={pending !== null}
              onClick={() => void signOut()}
            >
              退出登录
            </Button>
            {!authorized && (
              <Button
                variant="primary"
                data-act="auth-signin"
                startIcon={<ProviderLogo name={preset.name} protocol={preset.protocol} preset={preset.id} />}
                loading={pending === 'signin'}
                disabled={disabled}
                onClick={() => void signIn()}
              >
                {label}
              </Button>
            )}
          </div>
          {!authorized && (
            <p role="status" className="text-xs text-muted">
              已登录但缺少订阅权限，请重新同意授权，或退出登录后更换账号。
            </p>
          )}
          {pending === 'signin' && (
            <Button variant="ghost" size="sm" data-act="auth-cancel" onClick={cancel}>
              取消
            </Button>
          )}
          {pending === 'signin' && (
            <p role="status" className="text-xs text-muted">
              正在等待浏览器授权…
            </p>
          )}
        </>
      ) : (
        <>
          <div className="flex flex-wrap items-center gap-2">
            <Button
              variant="primary"
              data-act="auth-signin"
              startIcon={<ProviderLogo name={preset.name} protocol={preset.protocol} preset={preset.id} />}
              loading={pending === 'signin'}
              disabled={disabled}
              onClick={() => void signIn()}
            >
              {label}
            </Button>
            {pending === 'signin' && (
              <Button variant="ghost" data-act="auth-cancel" onClick={cancel}>
                取消
              </Button>
            )}
          </div>
          {preset.loginHint && <p className="text-xs text-muted">{preset.loginHint}</p>}
          {pending === 'signin' && (
            <p role="status" className="text-xs text-muted">
              正在等待浏览器授权…
            </p>
          )}
          {demo && <p className="text-xs text-muted">演示模式不支持登录。</p>}
          {!hosted && <p className="text-xs text-muted">请在桌面应用中登录。</p>}
        </>
      )}
      {guide && authorized && (
        <p role="status" data-auth-guide className="text-xs text-muted">
          登录成功，可点击下方「获取模型」添加对话模型。
        </p>
      )}
      {notice && (
        <p role="status" data-auth-notice className="text-xs text-muted wrap-anywhere">
          {notice}
        </p>
      )}
      {error && (
        <p role="alert" className="text-xs text-[var(--q-danger)] wrap-anywhere">
          {error}
        </p>
      )}
    </div>
  )
}
