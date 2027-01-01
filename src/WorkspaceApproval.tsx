import { useEffect, useRef, useState } from 'react'
import { Button, Dialog } from '@quail/ui'
import { ShieldAlert } from 'lucide-react'

type Choice = 'allow_once' | 'deny' | 'allow_session_read'
type RequestInfo = {
  external_read?: string
  id: string
  version: number
  root: string
  command: string
  risk: string
  applicant: string
  expires_at: string
  review_id: string
  arguments: string
  purpose: string
}
type Command = { cwd?: string; justification?: string; sandbox_permissions?: string } & (
  | { argv: string[]; command?: never; shell?: 'none' }
  | { argv?: never; command: string; shell: string }
)
// A workspace escalation is limited to sandbox-escaping commands. The reviewer can
// request human confirmation for any tool.
type Escalation = RequestInfo & { kind: 'workspace'; args: Command; deadline: number }
type ReviewRequest = RequestInfo & { kind: 'review'; deadline: number }
type Approval = Escalation | ReviewRequest | (RequestInfo & { kind: 'file'; deadline: number })

const expired = '请求已过期或已处理，不能重复审批。请关闭窗口，如有需要请重新申请。'
const invalid = '审批请求无效。请关闭窗口并重新申请。'
const titles = {
  file: '允许读取工作区外的文件？',
  workspace: '沙箱外命令审批 · QuailHarness',
  review: '确认工具调用 · QuailHarness',
}

function text(value: unknown): value is string {
  return typeof value === 'string' && value.trim().length > 0
}

// Preserve line breaks and tabs, but make hidden direction changes and controls visible.
function visible(value: string) {
  return value.replace(/(?![\n\t])[\p{Cc}\p{Cf}\u2028\u2029]/gu, (char) => {
    const hex = char.codePointAt(0)!.toString(16)
    return hex.length > 4 ? `\\u{${hex}}` : `\\u${hex.padStart(4, '0')}`
  })
}

// Tool arguments are always a JSON object, and the whole object must be shown.
function objectJSON(value: string): boolean {
  try {
    const parsed: unknown = JSON.parse(value)
    return typeof parsed === 'object' && parsed !== null && !Array.isArray(parsed)
  } catch {
    return false
  }
}

function parseRequest(data: RequestInfo): Approval {
  if (
    !data || ![data.id, data.risk, data.expires_at].every(text) ||
    ![data.applicant, data.root, data.command, data.review_id, data.arguments, data.purpose].every(
      (value) => typeof value === 'string',
    ) ||
    !Number.isSafeInteger(data.version) || data.version <= 0
  ) throw new Error()
  const deadline = data.expires_at === '0001-01-01T00:00:00Z' ? Number.POSITIVE_INFINITY : Date.parse(data.expires_at)
  if (Number.isNaN(deadline)) throw new Error()
  if (data.external_read !== undefined) {
    if (!text(data.external_read) || !['read_file', 'read_image'].includes(data.purpose) || data.review_id || !objectJSON(data.arguments)) throw new Error()
    return { ...data, kind: 'file', deadline }
  }
  if (data.review_id !== '') {
    // The reviewer refused this call, so the human needs the tool and the exact
    // arguments that were refused. Root and command may both be empty here.
    if (!text(data.purpose) || !objectJSON(data.arguments)) throw new Error()
    return { ...data, kind: 'review', deadline }
  }
  if (!text(data.root) || !text(data.command)) throw new Error()
  const args: Command = JSON.parse(data.command)
  if (
    !args ||
    (args.sandbox_permissions !== undefined && args.sandbox_permissions !== 'require_escalated') ||
    (args.sandbox_permissions === 'require_escalated' && !text(args.justification)) ||
    (args.justification !== undefined && typeof args.justification !== 'string') ||
    (args.cwd !== undefined && typeof args.cwd !== 'string')
  ) throw new Error()
  if (args.argv !== undefined) {
    if (
      !Array.isArray(args.argv) || !text(args.argv[0]) || !args.argv.every((a) => typeof a === 'string') ||
      'command' in args || (args.shell !== undefined && args.shell !== 'none')
    ) throw new Error()
  } else if (!text(args.command) || !['bash', 'sh', 'powershell', 'pwsh', 'git-bash', 'wsl'].includes(args.shell)) {
    throw new Error()
  }
  return { ...data, kind: 'workspace', args, deadline }
}

export function approvalPage() {
  const match = /^http:\/\/127\.0\.0\.1:[1-9]\d*\/index\.html#qh-approval=([A-Za-z0-9._~-]+)$/.exec(location.href)
  if (!match || window.top !== window) return null
  history.replaceState(null, '', location.pathname)
  document.title = '审批请求 · QuailHarness'

  // Keep the capability outside React props and start the single GET outside StrictMode effects.
  async function exchange(decision?: Pick<RequestInfo, 'id' | 'version'> & { choice: Choice }) {
    const headers = new Headers({ 'X-Quail-Approval': match![1] })
    if (decision) headers.set('Content-Type', 'application/json')
    const response = await fetch('/_quail/approval', {
      method: decision ? 'POST' : 'GET',
      headers,
      body: decision && JSON.stringify(decision),
      mode: 'same-origin',
      credentials: 'omit',
      cache: 'no-store',
      redirect: 'error',
      // Resolve may wait for a foreground command with a five-minute execution limit.
      signal: AbortSignal.timeout(decision ? 330_000 : 15_000),
    })
    if ([409, 410].includes(response.status)) throw expired
    if (response.status !== 200) throw new Error()
    if (!/^application\/json\s*(;|$)/i.test(response.headers.get('Content-Type') ?? '')) throw invalid
    return response.json()
  }

  async function decide({ id, version }: Approval, choice: Choice) {
    const result = await exchange({ id, version, choice })
    if (result?.state !== (choice === 'deny' ? 'Denied' : 'Approved')) throw new Error()
    if (choice === 'allow_session_read') return '已允许本会话读取此文件。'
    return choice === 'deny' ? '已拒绝本次请求。' : '已批准本次请求，仅此一次。'
  }

  const request = exchange().then((data) => {
    try {
      const parsed = parseRequest(data)
      document.title = titles[parsed.kind]
      return parsed
    } catch {
      throw invalid
    }
  }).catch((error) => error === expired || error === invalid ? String(error) : '无法加载审批请求。请关闭窗口并检查本地宿主。')
  return <WorkspaceApproval request={request} decide={decide} />
}

function WorkspaceApproval({ request, decide }: {
  request: Promise<Approval | string>
  decide: (data: Approval, choice: Choice) => Promise<string>
}) {
  const [data, setData] = useState<Approval>()
  const [message, setMessage] = useState('正在加载审批请求…')
  const [busy, setBusy] = useState(false)
  const [clock, setClock] = useState(Date.now)
  const locked = useRef(false)

  useEffect(() => {
    let active = true
    request.then((result) => {
      if (!active) return
      if (typeof result === 'string') setMessage(result)
      else if (result.deadline <= Date.now()) setMessage(expired)
      else setData(result)
    })
    return () => { active = false }
  }, [request])

  function finish(status: string) {
    setMessage(status)
    setData(undefined)
  }

  useEffect(() => {
    if (!data || busy || !Number.isFinite(data.deadline)) return
    const timer = window.setInterval(() => {
      setClock(Date.now())
      if (!locked.current && Date.now() >= data.deadline) finish(expired)
    }, 500)
    return () => window.clearInterval(timer)
  }, [data, busy])

  async function submit(choice: Choice) {
    if (!data || locked.current) return
    locked.current = true
    if (Date.now() >= data.deadline) return finish(expired)
    setBusy(true)
    try {
      finish(await decide(data, choice))
    } catch (error) {
      finish(error === expired ? expired : '无法确认审批结果。请关闭窗口并在宿主中核实，切勿重复提交。')
    }
  }

  return (
    <Dialog
      open
      className="workspace-approval"
      title={data ? titles[data.kind] : '审批请求 · QuailHarness'}
      aria-describedby={data ? 'approval-risk' : undefined}
      onKeyDown={(event) => {
        if (event.key !== 'Escape' || event.nativeEvent.isComposing) return
        event.preventDefault()
        void submit('deny')
      }}
      onCancel={(event) => {
        event.preventDefault()
        void submit('deny')
      }}
      footer={data && (
        <div className="flex flex-wrap items-center justify-end gap-2">
          <span role="status" className="mr-auto text-xs text-muted">
            {busy ? '正在提交决定…' : Number.isFinite(data.deadline) ? `剩余 ${Math.max(0, Math.ceil((data.deadline - clock) / 1000))} 秒` : '等待你的决定'}
          </span>
          <Button autoFocus disabled={busy} onClick={() => submit('deny')}>拒绝</Button>
          <Button variant="outline" disabled={busy} onClick={() => submit('allow_once')}>仅允许这一次</Button>
          {data.kind === 'file' && <Button disabled={busy} onClick={() => submit('allow_session_read')}>本会话允许读取此文件</Button>}
        </div>
      )}
    >
      {data
        ? (data.kind === 'file' ? <div className="space-y-3 wrap-anywhere">
          <code dir="ltr">{visible(data.external_read ?? '')}</code>
          <p id="approval-risk">{visible(data.risk)}</p>
          <p className="text-muted">内容将发送给模型。会话授权在重启后仍然有效。</p>
        </div> : data.kind === 'review' ? <ReviewDetails data={data} /> : <CommandDetails data={data} />)
        : <p role="status">{message}</p>}
    </Dialog>
  )
}

function CommandDetails({ data }: { data: Escalation }) {
  const { args } = data
  return (
    <div className="space-y-4 wrap-anywhere">
      <p className="flex gap-2 font-medium" id="approval-risk">
        <ShieldAlert size={18} className="mt-0.5 text-negative" aria-hidden />
        这条命令将以本机用户权限在沙箱外运行，可访问工作区外的文件，仅限这一次，不改变会话模式。
      </p>
      <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-2 whitespace-pre-wrap">
        <dt>申请方</dt><dd>{text(data.applicant) ? visible(data.applicant) : '未知'}</dd>
        <dt>风险</dt><dd>{visible(data.risk)}</dd>
        <dt>工作区</dt><dd className="font-mono">{visible(data.root)}</dd>
        <dt>工作目录</dt><dd className="font-mono">{visible(args.cwd || data.root)}</dd>
        <dt>申请理由</dt>
        <dd>{text(args.justification) ? visible(args.justification) : '检测到命令可能访问工作区外的路径'}</dd>
      </dl>
      <div className="space-y-2 rounded-md bg-sidebar p-3">
        {args.argv ? args.argv.map((arg, index) => (
          <div className="flex gap-3" key={index}>
            <span className="w-16 shrink-0 text-muted">{index ? `参数 ${index}` : '程序'}</span>
            <code className="min-w-0 whitespace-pre-wrap">{visible(JSON.stringify(arg))}</code>
          </div>
        )) : (
          <>
            <p>Shell · <code>{args.shell === 'git-bash' ? 'Git Bash' : args.shell === 'wsl' ? 'WSL' : args.shell}</code></p>
            <pre className="whitespace-pre-wrap">{visible(args.command)}</pre>
          </>
        )}
      </div>
      <details>
        <summary>完整工具参数 JSON</summary>
        <pre className="mt-2 whitespace-pre-wrap text-xs">{visible(data.command)}</pre>
      </details>
    </div>
  )
}

function reviewAction(purpose: string) {
  switch (purpose) {
    case 'exec_command':
      return { kind: '命令', warning: '这条命令默认无沙箱运行，可访问工作区外的文件。批准仅对本次执行有效。' }
    case 'job_input':
      return { kind: '终端输入', warning: '仅向正在运行的进程发送本次输入。输入可能触发后续操作。' }
    default:
      return { kind: '工具', warning: '仅允许该工具按下列参数执行一次。' }
  }
}

function ReviewDetails({ data }: { data: ReviewRequest }) {
  const { kind, warning } = reviewAction(data.purpose)
  return (
    <div className="space-y-4 wrap-anywhere">
      <p className="flex gap-2 font-medium" id="approval-risk">
        <ShieldAlert size={18} className="mt-0.5 text-negative" aria-hidden />
        {warning}
      </p>
      <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-2 whitespace-pre-wrap">
        <dt>工具</dt><dd className="font-mono">{visible(data.purpose)}</dd>
        <dt>调用类型</dt><dd>{kind}</dd>
        <dt>申请方</dt><dd>{text(data.applicant) ? visible(data.applicant) : '未知'}</dd>
        <dt>风险与原因</dt><dd>{visible(data.risk)}</dd>
        <dt>工作区</dt><dd className="font-mono">{text(data.root) ? visible(data.root) : '未限定工作区'}</dd>
      </dl>
      <div className="space-y-2 rounded-md bg-sidebar p-3">
        <p>完整工具参数 JSON</p>
        <pre className="whitespace-pre-wrap">{visible(data.arguments)}</pre>
      </div>
    </div>
  )
}
