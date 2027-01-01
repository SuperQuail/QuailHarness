import { useEffect, useState } from 'react'
import { Button, Dialog, Input } from '@quail/ui'
import { call } from './host'

type Entry = { path: string; directory: boolean }
type Directory = { path: string; items: Entry[]; next: string }
type Checkpoint = { key: string; label: string; createdAt: string; source: string }
type History = { items: Checkpoint[]; writable: boolean }
type Plan = { token: string; changes: { path: string; kind: 'add' | 'delete' | 'modify' }[] }
const kinds = { add: '新增', delete: '删除', modify: '修改' }
const title = (row: Checkpoint) => `${row.source === 'before_restore' ? '恢复前备份' : row.label || '手动快照'} · ${new Date(row.createdAt).toLocaleString()}`

type FileTarget = { workspaceID: string; path: string }

export function FileChangeButton({ workspaceID, path }: FileTarget) {
  const [open, setOpen] = useState(false)
  return <>
    <Button variant="ghost" size="sm" onClick={() => setOpen(true)}>查看变更</Button>
    {open && <Dialog title={<span className="block max-w-[70vw] truncate" title={path}>{path}</span>}
      style={{ width: 'min(900px, 94vw)' }} onClose={() => setOpen(false)}>
      <FileDiff key={JSON.stringify([workspaceID, path])} workspaceID={workspaceID} path={path} />
    </Dialog>}
  </>
}

function FileDiff({ workspaceID, path }: FileTarget) {
  const [sections, setSections] = useState<{ label: string; text: string }[]>()
  const [error, setError] = useState('')
  useEffect(() => {
    const controller = new AbortController()
    const inspect = async (action: string) => (await call<{ text: string }>('inspect', { workspaceID, path, action }, controller.signal)).text
    async function load() {
      const [working, staged] = await Promise.all([inspect('diff'), inspect('staged')])
      const result = [{ label: '未暂存', text: working }, { label: '已暂存', text: staged }].filter(row => row.text)
      // Git diff omits untracked files. Preview only this file without a repository-wide status scan.
      if (!result.length) result.push({ label: '无 Git 差异 · 当前文件', text: await inspect('read') || '空文件' })
      if (!controller.signal.aborted) setSections(result)
    }
    load().catch(e => { if (!controller.signal.aborted) setError(e.message) })
    return () => controller.abort()
  }, [workspaceID, path])
  if (error) return <p role="alert" className="text-sm text-negative">{error}</p>
  if (!sections) return <p role="status" className="text-sm text-muted">正在读取差异…</p>
  return <div className="grid min-w-0 gap-4">
    {sections.map(({ label, text }) => <section key={label} className="min-w-0">
      <h3 className="mb-2 text-sm font-medium">{label}</h3>
      <pre className="max-h-[52vh] overflow-auto rounded-md bg-neutral-50 p-3 text-xs leading-relaxed">{text}</pre>
    </section>)}
  </div>
}

export function HostFiles({ workspaceID, sessionID, botOwned, git, readOnly }: { workspaceID: string; sessionID?: string; botOwned: boolean; git: boolean; readOnly?: boolean }) {
  const [path, setPath] = useState('')
  const [dir, setDir] = useState<Directory>()
  const [output, setOutput] = useState('')
  const [history, setHistory] = useState<History>()
  const [label, setLabel] = useState('')
  const [preview, setPreview] = useState<{ row: Checkpoint; plan: Plan }>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const scope = { workspaceID, sessionID }
  async function request(task: () => Promise<void>) {
    setBusy(true)
    setError('')
    setNotice('')
    setPreview(undefined)
    try { await task() } catch (e) { setError((e as Error).message) }
    finally { setBusy(false) }
  }
  function inspect(action: string, file?: string) {
    return request(async () => {
      setOutput('')
      if (file) setPath(file)
      const result = await call<{ text: string }>('inspect', { workspaceID, action, path: file })
      setOutput(result.text || (file ? '空文件' : '无差异'))
    })
  }
  function browse(folder = '.', more = false) {
    return request(async () => {
      setOutput('')
      const result = await call<Directory>('inspect', { workspaceID, action: 'list', path: folder, token: more ? dir?.next : undefined })
      setDir({ path: folder, items: [...(more && dir ? dir.items : []), ...result.items], next: result.next })
    })
  }
  async function load() {
    setHistory(await call<History>('inspect', { ...scope, action: 'snapshots' }))
  }
  function snapshots() {
    if (!sessionID) return request(async () => {
      setNotice('请选择会话后管理快照')
    })
    return request(load)
  }
  function save() {
    return request(async () => {
      await call('inspect', { ...scope, action: 'snapshot', text: label })
      setNotice('已保存快照')
      setLabel('')
      await load()
    })
  }
  function plan(row: Checkpoint) {
    return request(async () => {
      const result = await call<Plan>('inspect', { ...scope, action: 'previewRestore', key: row.key })
      setPreview({ row, plan: result })
    })
  }
  function restore() {
    if (!preview) return
    return request(async () => {
      setDir(undefined)
      setOutput('')
      try {
        await call('inspect', { ...scope, action: 'restore', key: preview.row.key, token: preview.plan.token })
      } catch {
        throw Error('未确认恢复成功。请检查连接、权限和文件版本，刷新后重新预演。')
      }
      setNotice('已恢复，恢复前版本已备份')
      await load()
    })
  }
  const writable = history?.writable && !botOwned && !readOnly
  return <fieldset disabled={busy} className="grid min-w-0 gap-2">
    <div className="flex flex-wrap gap-1">
      {git && <>
        <Button size="sm" onClick={() => inspect('status')}>Git 状态</Button>
        <Button size="sm" onClick={() => inspect('diff')}>差异</Button>
        <Button size="sm" onClick={() => inspect('staged')}>暂存差异</Button>
      </>}
      <Button size="sm" onClick={() => browse()}>目录</Button>
      <Button size="sm" onClick={snapshots}>快照</Button>
    </div>
    <div className="flex min-w-0 items-center gap-2">
      <Input className="min-w-0 flex-1" aria-label="文件路径" placeholder="相对路径" value={path} onChange={e => { setPath(e.target.value); setOutput('') }} />
      <Button disabled={!path.trim()} onClick={() => inspect('read', path)}>读取</Button>
    </div>
    {dir && <div className="grid max-h-[24vh] min-w-0 gap-1 overflow-auto">
      {dir.path !== '.' && <Button size="sm" onClick={() => browse(dir.path.split('/').slice(0, -1).join('/') || '.')}>上级目录</Button>}
      {!dir.items.length && <span>空目录</span>}
      {dir.items.map((item, i) => <Button variant="nav" key={`${i}/${item.path}`} onClick={() => item.directory ? browse(item.path) : inspect('read', item.path)}>
        <span className="truncate" title={item.path}>{item.path}{item.directory && '/'}</span>
      </Button>)}
      {dir.next && <Button size="sm" onClick={() => browse(dir.path, true)}>更多文件</Button>}
    </div>}
    {output && <pre className="max-h-[38vh] overflow-auto text-xs whitespace-pre-wrap">{output}</pre>}
    {history && <>
      {writable ? <div className="flex gap-1">
        <Input aria-label="快照名称" placeholder="名称（可选）" value={label} onChange={e => setLabel(e.target.value)} />
        <Button size="sm" onClick={save}>保存快照</Button>
      </div> : <span>{botOwned && !readOnly ? '接手后可保存和恢复' : '只读'}</span>}
      <div className="grid max-h-[22vh] gap-1 overflow-auto">
        {!history.items.length && <span>暂无快照</span>}
        {history.items.map(row => <div key={row.key} className="flex items-center justify-between gap-1 text-xs">
          <span>{title(row)}</span>
          {writable && <Button size="sm" onClick={() => plan(row)}>预演恢复</Button>}
        </div>)}
      </div>
      {preview && writable && <>
        <strong>{title(preview.row)}</strong>
        {preview.plan.changes.length ? <>
          <p>将恢复整个工作区，覆盖其他会话和手动编辑的变更。</p>
          <ul className="max-h-[24vh] overflow-auto text-xs">{preview.plan.changes.map(c => <li key={c.path}>{kinds[c.kind]} · {c.path}</li>)}</ul>
          <Button onClick={restore}>确认恢复整个工作区</Button>
        </> : <span>无变更</span>}
        <Button onClick={() => setPreview(undefined)}>取消恢复</Button>
      </>}
    </>}
    {notice && <p role="status">{notice}</p>}
    {error && <p role="alert" className="text-red-700">{error}</p>}
  </fieldset>
}
