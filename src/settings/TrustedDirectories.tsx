import { useState } from 'react'
import { FolderOpen } from 'lucide-react'
import { Button, IconButton, Input, Segmented } from '@quail/ui'
import { useConfirmation } from '../Confirmations'
import { saveTrustedDirectory } from '../lib/hostSettings'
import { readEnvironment, type EnvironmentSettings } from '../lib/preferences'
import { nativeWindow } from '../lib/windows'
import { pickDirectory } from '../workspace/ProjectDialogs'

type Directory = EnvironmentSettings['trusted'][number]

export function TrustedDirectories({ entries }: { entries: Directory[] }) {
  const ask = useConfirmation()
  const [directory, setDirectory] = useState('')
  const [access, setAccess] = useState<Directory['access']>('read')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  async function change(remove?: Directory) {
    const path = remove?.path ?? directory.trim()
    if (!path || busy) return
    const scope = access === 'write' ? '读取和写入' : '读取和执行'
    const question = remove
      ? '撤销所有本机项目对此目录的访问权限？已运行的命令和后台服务保留权限直到退出。'
      : '允许所有本机项目' + scope + '此目录及其子项？Windows 受限命令会临时调整目录内文件的访问权限。'
    if (!await ask(question + '\n' + path, remove ? '撤销目录授权' : '信任此目录')) return
    setBusy(true)
    setError('')
    try {
      await saveTrustedDirectory(doc => {
        const env = readEnvironment(doc.preferences.environment)
        const trusted = remove ? env.trusted.filter(item => item.identity !== remove.identity)
          : [...env.trusted, { path, access, identity: '' }]
        return { ...doc, preferences: { ...doc.preferences, environment: { ...env, trusted } } }
      })
      if (!remove) setDirectory('')
    } catch (err) {
      setError(err instanceof Error ? err.message : '目录授权未保存')
    } finally {
      setBusy(false)
    }
  }

  async function browse() {
    setBusy(true)
    try {
      const path = await pickDirectory()
      if (path) setDirectory(path)
    } catch {
      setError('无法选择文件夹')
    } finally {
      setBusy(false)
    }
  }

  return <>
    <h3 className="mt-6 mb-2 text-sm font-semibold">可信目录</h3>
    <p className="text-xs leading-relaxed text-muted">授权对所有本机项目生效。工具沿用系统缓存，按需授权具体目录。</p>
    <ul>{entries.map(item => <li key={item.identity} className="flex min-w-0 items-center gap-2 py-1">
      <code dir="ltr" className="min-w-0 flex-1 text-xs wrap-anywhere">{item.path}</code>
      <span className="shrink-0 text-xs text-muted">{item.access === 'write' ? '读写' : '读取和执行'}</span>
      <Button size="sm" disabled={busy} onClick={() => void change(item)}>撤销</Button>
    </li>)}</ul>
    <form className="mt-2 space-y-2" onSubmit={e => { e.preventDefault(); void change() }}>
      <div className="flex gap-2">
        <Input aria-label="可信目录" dir="ltr" placeholder="输入目录的绝对路径" autoComplete="off"
          disabled={busy} value={directory} onChange={e => { setDirectory(e.target.value); setError('') }} />
        {nativeWindow && <IconButton label="选择可信目录" disabled={busy} onClick={browse}><FolderOpen size={16} /></IconButton>}
      </div>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Segmented<Directory['access']> id="trustedAccess" label="目录权限" value={access}
          options={[{ value: 'read', label: '读取和执行' }, { value: 'write', label: '读写' }]} onValueChange={setAccess} />
        <Button type="submit" disabled={busy || !directory.trim()}>添加可信目录</Button>
      </div>
    </form>
    {error && <p className="mt-1 text-xs text-negative" role="alert">{error}</p>}
  </>
}
