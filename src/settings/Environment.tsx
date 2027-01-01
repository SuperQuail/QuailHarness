import { useEffect, useState } from 'react'
import { FolderOpen, RefreshCw, X } from 'lucide-react'
import { Button, IconButton, Input, PageHeader, SettingRow, Switch } from '@quail/ui'
import { TrustedDirectories } from './TrustedDirectories'
import { hostedSettings, saveHostSettings } from '../lib/hostSettings'
import { readEnvironment, type ChangePreferences, type EnvironmentSettings, type Preferences } from '../lib/preferences'
import { nativeWindow } from '../lib/windows'
import { call } from '../workspace/host'
import { pickDirectory } from '../workspace/ProjectDialogs'

type Report = {
  tools: { name: string; path: string }[]
  paths: string[]
}
type Props = { active: boolean; prefs: Preferences; update: ChangePreferences }
const heading = 'mt-6 mb-2 text-sm font-semibold'
const hint = 'text-xs leading-relaxed text-muted'
const errorClass = 'mt-1 text-xs text-negative'
const itemClass = 'flex min-w-0 items-center justify-between gap-2 py-1'
const detail = (error: unknown, fallback: string) => error instanceof Error ? error.message : fallback

function Locations({ items }: { items: { name: string; path: string }[] }) {
  return <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-5 gap-y-2 rounded-md bg-neutral-50 p-3 text-xs">
    {items.map(({ name, path }) => <div key={name} className="contents">
      <dt className="font-medium">{name}</dt>
      <dd className="min-w-0 text-muted">{path ? <code dir="ltr" className="wrap-anywhere">{path}</code> : '未找到'}</dd>
    </div>)}
  </dl>
}

function LimitRow({ id, label, limit, value, disabled, save, unit }: {
  id: string; label: string; limit: number; value: number; disabled: boolean
  save: (value: number) => Promise<boolean>; unit?: string
}) {
  const [draft, setDraft] = useState<string>()
  const n = Number(draft)
  const invalid = draft !== undefined && (!Number.isInteger(n) || n < 1 || n > limit)
  return <>
    <SettingRow htmlFor={id} label={label}>
      <div className="flex items-center gap-2">
        <Input type="number" id={id} min={1} max={limit} className="w-20" value={draft ?? value}
          disabled={disabled} aria-invalid={invalid} aria-describedby={invalid ? id + 'Error' : undefined}
          onChange={e => setDraft(e.target.value)}
          onKeyDown={e => {
            if (e.key === 'Enter' && !e.nativeEvent.isComposing) e.currentTarget.blur()
            if (e.key === 'Escape') setDraft(undefined)
          }}
          onBlur={async () => {
            if (draft !== undefined && !invalid && (n === value || await save(n))) setDraft(undefined)
          }} />
        {unit && <span className="text-xs">{unit}</span>}
      </div>
    </SettingRow>
    {invalid && <p id={id + 'Error'} role="alert" className={errorClass}>请输入 1 到 {limit} 之间的整数。</p>}
  </>
}

function Tools({ report }: { report: Report }) {
  return <>
    <Locations items={report.tools} />
    <details className="mt-2 text-xs text-muted">
      <summary className="w-fit cursor-pointer py-1">命令搜索路径（{report.paths.length}）</summary>
      <ol dir="ltr" className="mt-1 max-h-48 list-decimal space-y-1 overflow-auto pl-6 font-mono wrap-anywhere">
        {report.paths.map(path => <li key={path}>{path}</li>)}
      </ol>
    </details>
  </>
}

// Keep potentially sensitive inputs out of the settings document until the user submits a valid entry.
function variableError(name: string, value: string, variables: Record<string, string>) {
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) return '变量名只能包含英文字母、数字和下划线，不能以数字开头。'
  if (/^(?:PATH|TEMP|TMP|TMPDIR|HOME|USERPROFILE|APPDATA|LOCALAPPDATA|COMSPEC|PATHEXT|SYSTEMROOT|BASH_ENV|LD_PRELOAD)$|^(?:QH|QUAIL)_/i.test(name)
    || /(?:^|_)(?:TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIALS?|AUTH|PRIVATE_KEY|API_?KEY|ACCESS_KEY|KEY|COOKIE|BEARER)(?:$|_)/i.test(name)) {
    return '不能添加系统保留变量或密钥。'
  }
  if (Object.keys(variables).some(key => key.toUpperCase() === name.toUpperCase())) return '该变量已添加。'
  if (Object.keys(variables).length >= 64) return '最多添加 64 个变量。'
  if (/(?:\w+:\/\/[^/\s]+:[^/\s]+@|-----BEGIN [\w ]*PRIVATE KEY-----|^(?:sk-|Bearer\s+))/i.test(value)) return '变量值不能包含凭据。'
  return ''
}

export function Environment({ active, prefs, update }: Props) {
  const settings = prefs.environment ?? readEnvironment()
  const { extraPath, variables, autoDiscover, snapshots, ignoreGit, maxFileMiB, trusted, parallel, workspaceLimit, globalLimit } = settings
  const [folder, setFolder] = useState('')
  const [folderError, setFolderError] = useState('')
  const [name, setName] = useState('')
  const [value, setValue] = useState('')
  const [varError, setVarError] = useState('')
  const [busy, setBusy] = useState('')
  const [report, setReport] = useState<Report>()
  const [attempt, setAttempt] = useState(0)
  const [inspectError, setInspectError] = useState('')
  const inspecting = hostedSettings && !report && !inspectError
  const pathsKey = JSON.stringify(extraPath)
  useEffect(() => {
    if (!active || !hostedSettings) return
    const controller = new AbortController()
    setReport(undefined)
    setInspectError('')
    void call<Report>('inspectEnvironment', {}, controller.signal).then(result => {
      if (controller.signal.aborted) return
      setReport({ ...result, tools: result.tools ?? [], paths: result.paths ?? [] })
    }).catch(error => {
      if (!controller.signal.aborted) setInspectError(detail(error, '检测本机工具失败'))
    })
    return () => controller.abort()
  }, [active, autoDiscover, pathsKey, attempt])

  async function save(patch: Partial<EnvironmentSettings>) {
    if (!hostedSettings) {
      update({ environment: { ...settings, ...patch } })
      return true
    }
    setBusy('save')
    try {
      await saveHostSettings(doc => ({
        ...doc, preferences: { ...doc.preferences, environment: { ...readEnvironment(doc.preferences.environment), ...patch } },
      }))
      return true
    } catch {
      // The host notice reports the error. Leave the input intact for correction.
      return false
    } finally {
      setBusy('')
    }
  }

  async function browse() {
    setBusy('pick')
    setFolderError('')
    try {
      const path = await pickDirectory()
      if (path) setFolder(path)
    } catch (error) {
      setFolderError(detail(error, '无法选择文件夹'))
    } finally {
      setBusy('')
    }
  }

  async function addFolder() {
    const path = folder.trim()
    if (!/^(?:[A-Za-z]:[\\/]|\/)/.test(path)) return setFolderError('请输入本机目录的绝对路径。')
    if (extraPath.includes(path)) return setFolderError('该目录已添加。')
    if (extraPath.length >= 64) return setFolderError('最多添加 64 个目录。')
    if (await save({ extraPath: [...extraPath, path] })) setFolder('')
  }

  async function addVariable() {
    const key = name.trim()
    const issue = variableError(key, value, variables)
    setVarError(issue)
    if (!issue && await save({ variables: { ...variables, [key]: value } })) {
      setName('')
      setValue('')
    }
  }

  return <>
    <PageHeader title="执行环境">
      {hostedSettings && <Button size="sm" loading={inspecting} disabled={!!busy} startIcon={<RefreshCw size={14} />}
        onClick={() => setAttempt(n => n + 1)}>重新检测</Button>}
    </PageHeader>
    {!hostedSettings && <p className={hint}>离线预览仅保存设置。请在工作台检测工具和管理目录授权。</p>}
    <SettingRow label="自动发现本机工具" htmlFor="autoDiscover">
      <Switch id="autoDiscover" checked={autoDiscover} disabled={!!busy} onCheckedChange={next => void save({ autoDiscover: next })} />
    </SettingRow>
    {inspectError && <p role="alert" className={errorClass}>{inspectError}</p>}
    {report && <Tools report={report} />}
    <h3 className={heading}>额外搜索路径</h3>
    <p className={hint}>仅用于查找程序，不授予工作区外的文件访问权限。</p>
    <ul>{extraPath.map(path => <li key={path} className={itemClass}>
      <code dir="ltr" className="text-xs wrap-anywhere">{path}</code>
      <IconButton label={'移除目录 ' + path} disabled={!!busy} onClick={() => void save({ extraPath: extraPath.filter(p => p !== path) })}>
        <X size={15} />
      </IconButton>
    </li>)}</ul>
    <form className="mt-2 flex items-center gap-2" onSubmit={e => { e.preventDefault(); void addFolder() }}>
      <Input aria-label="额外搜索路径" dir="ltr" placeholder="输入目录的绝对路径" autoComplete="off" spellCheck={false}
        aria-invalid={!!folderError} aria-describedby={folderError ? 'folderError' : undefined} disabled={!!busy}
        value={folder} onChange={e => { setFolder(e.target.value); setFolderError('') }} />
      {nativeWindow && <IconButton label="选择文件夹" loading={busy === 'pick'} disabled={!!busy} onClick={browse}><FolderOpen size={16} /></IconButton>}
      <Button type="submit" disabled={!!busy || !folder.trim()}>添加目录</Button>
    </form>
    {folderError && <p id="folderError" role="alert" className={errorClass}>{folderError}</p>}
    <h3 className={heading}>环境变量</h3>
    <p className={hint}>变量以明文保存，命令可读取。请勿填写密码、令牌或密钥。</p>
    <ul>{Object.entries(variables).map(([key, val]) => <li key={key} className={itemClass}>
      <code dir="ltr" className="text-xs whitespace-pre-wrap wrap-anywhere">{key}={val}</code>
      <IconButton label={'移除变量 ' + key} disabled={!!busy} onClick={() => {
        const next = { ...variables }
        delete next[key]
        void save({ variables: next })
      }}><X size={15} /></IconButton>
    </li>)}</ul>
    <form className="mt-2 grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)_auto] items-center gap-2 max-[740px]:grid-cols-[minmax(0,1fr)_auto]"
      autoComplete="off" onSubmit={e => { e.preventDefault(); void addVariable() }}>
      <Input aria-label="变量名" placeholder="变量名" spellCheck={false} className="max-[740px]:col-span-2"
        aria-invalid={!!varError} aria-describedby={varError ? 'variableError' : undefined} disabled={!!busy}
        value={name} onChange={e => { setName(e.target.value); setVarError('') }} />
      <Input aria-label="变量值" placeholder="变量值" spellCheck={false} disabled={!!busy} aria-describedby={varError ? 'variableError' : undefined}
        value={value} onChange={e => { setValue(e.target.value); setVarError('') }} />
      <Button type="submit" disabled={!!busy || !name.trim()}>添加变量</Button>
    </form>
    {varError && <p id="variableError" role="alert" className={errorClass}>{varError}</p>}
    {hostedSettings && <TrustedDirectories entries={trusted} />}
    <h3 className={heading}>命令并行</h3>
    <SettingRow label="允许并行执行命令" htmlFor="parallel">
      <Switch id="parallel" disabled={!!busy} checked={parallel} onCheckedChange={next => void save({ parallel: next })} />
    </SettingRow>
    <LimitRow id="workspaceLimit" label="每个工作区的并发上限" value={workspaceLimit} limit={32}
      disabled={!!busy || !parallel} save={next => save({ workspaceLimit: next })} />
    <LimitRow id="globalLimit" label="全局并发上限" value={globalLimit} limit={64}
      disabled={!!busy || !parallel} save={next => save({ globalLimit: next })} />
    <h3 className={heading}>文件快照</h3>
    <SettingRow htmlFor="autoSnapshot" label="自动记录文件改动">
      <Switch id="autoSnapshot" disabled={!!busy} checked={snapshots} onCheckedChange={next => void save({ snapshots: next })} />
    </SettingRow>
    {!snapshots && <p className={hint}>后续改动不会自动备份。仍可手动创建快照。</p>}
    <SettingRow htmlFor="ignoreGit" label="跳过 Git 忽略的未跟踪文件">
      <Switch id="ignoreGit" disabled={!!busy} checked={ignoreGit} onCheckedChange={next => void save({ ignoreGit: next })} />
    </SettingRow>
    <LimitRow id="maxFileMiB" label="自动快照单文件上限" value={maxFileMiB} limit={64} unit="MiB"
      disabled={!!busy || !snapshots} save={next => save({ maxFileMiB: next })} />
  </>
}
