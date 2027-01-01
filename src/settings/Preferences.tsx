import { useRef, useState } from 'react'
import { useSettingsCloseGuard } from './useSettingsCloseGuard'
import { useConfirmation } from '../Confirmations'
import { AppearanceFields } from '../Appearance'
import { Mic, Plus, Volume2 } from 'lucide-react'
import { Button, Input, PageHeader, Radio, RadioGroup, SecretInput, Segmented, Select, SettingRow, cn } from '@quail/ui'
import { effortOptions, modelEffort } from '../lib/reasoning'
import { approvalModelIssue, type ModelOption } from '../lib/models'
import {
  modes,
  readWindowsShell,
  windowsShells,
  permissions,
  type ChangePreferences,
  type Mode,
  type Permission,
  type Preferences,
} from '../lib/preferences'
import { permissionCeiling, saveHostSettings, useHostDocument } from '../lib/hostSettings'

type Props = { prefs: Preferences; update: ChangePreferences }
/** A model choice owned by the settings page: the catalog, the current id and the writer. */
type ModelChoice = { models: ModelOption[]; selected: string; onSelect: (id: string) => void }
const sectionHeading = 'mt-7 mb-2 flex items-center gap-2 text-sm font-semibold'
const selectWidth = 'w-[min(52%,280px)]'
const hintClass = 'text-xs text-muted'
const tiers = Object.keys(permissions) as Permission[]
const sendKeys = ['Enter', 'Ctrl + Enter'].map((value) => ({ value, label: value }))
const shellOptions = Object.entries(windowsShells).map(([value, label]) => ({ value, label }))
const rates = ['0.75×', '1×', '1.25×', '1.5×', '2×']

export function ModelPicker({
  id,
  label,
  models,
  value,
  onSelect,
  empty,
  className,
  searchable,
}: {
  id: string
  label: string
  models: ModelOption[]
  value: string
  onSelect: (id: string) => void
  empty: string
  className?: string
  searchable?: boolean
}) {
  return (
    <Select
      id={id}
      label={label}
      className={className}
      value={value}
      placeholder={empty}
      searchable={searchable}
      onValueChange={onSelect}
      options={[
        { value: '', label: empty },
        ...(value && !models.some((m) => m.id === value)
          ? [{ value, label: '模型不可用，请重新选择', disabled: true }]
          : []),
        ...models.map((m) => ({ value: m.id, label: `${m.name} · ${m.provider}` })),
      ]}
    />
  )
}

export function General({ prefs, update, models, selected, onSelect }: Props & ModelChoice) {
  const { shellStatus, hosted } = useHostDocument()
  const shell = prefs.windowsShell ?? shellStatus?.shell ?? 'git-bash'
  return (
    <>
      <PageHeader title="通用" />
      <AppearanceFields />
      <SettingRow label="对话字号">
        <Segmented
          label="对话字号"
          value={String(prefs.fontSize)}
          onValueChange={(v) => update({ fontSize: Number(v) })}
          options={['13', '14', '15', '16'].map((value) => ({ value, label: value }))}
        />
      </SettingRow>
      <div className="mt-1 mb-4 bg-neutral-50 p-4" style={{ fontSize: prefs.fontSize }}>
        已更新会话排序，等待你确认变更。
      </div>
      <SettingRow htmlFor="sendKey" label="发送消息">
        <Select
          className={selectWidth}
          id="sendKey"
          label="发送消息"
          value={prefs.sendKey}
          options={sendKeys}
          onValueChange={(value) => update({ sendKey: value === 'Enter' ? 'Enter' : 'Ctrl + Enter' })}
        />
      </SettingRow>
      {(!hosted || shellStatus) && <SettingRow htmlFor="windowsShell" label="Windows 命令环境">
        <div className="flex min-w-0 flex-1 flex-col items-end gap-1">
          <Select
            className={selectWidth}
            id="windowsShell"
            label="Windows 命令环境"
            value={shell}
            options={shellOptions}
            onValueChange={(value) => update({ windowsShell: readWindowsShell(value) })}
          />
          {shellStatus?.shell === shell && !shellStatus.available
            ? <p role="alert" className="text-xs text-red-700">未找到 {windowsShells[shell]}，请安装或更换命令环境。</p>
            : shell === 'wsl' && <p className={hintClass}>工作区读写模式下需逐条审批，内置终端不支持 WSL。</p>}
        </div>
      </SettingRow>}
      <SettingRow htmlFor="toolModel" label="工具模型">
        <div className="flex min-w-0 flex-1 flex-col items-end gap-1">
          <ModelPicker
            id="toolModel"
            label="工具模型"
            className={selectWidth}
            models={models}
            value={selected}
            onSelect={onSelect}
            empty="不使用"
            searchable
          />
          <p className={`${hintClass} text-right`}>仅用于根据首条消息生成会话标题，主动选择后才会调用。</p>
        </div>
      </SettingRow>
    </>
  )
}

export function Conversation({ prefs, update, model }: Props & { model?: ModelOption }) {
  return (
    <>
      <PageHeader title="对话" />
      {!!model?.reasoningLevels?.length && (
        <SettingRow label="默认思考等级" htmlFor="reasoningEffort">
          <Select
            id="reasoningEffort"
            label="默认思考等级"
            className="w-[min(52%,132px)]"
            panelClassName="effort-options"
            value={modelEffort(model, prefs.reasoningEffort)}
            options={effortOptions(model.reasoningLevels)}
            onValueChange={(reasoningEffort) => update({ reasoningEffort })}
          />
        </SettingRow>
      )}
      <h3 className={sectionHeading}>新对话默认参考范围</h3>
      <RadioGroup<Mode>
        label="新对话默认参考范围"
        value={prefs.mode}
        onValueChange={(mode) => update({ mode })}
        options={(Object.keys(modes) as Mode[]).map((value) => ({
          value,
          ...modes[value],
        }))}
      />
    </>
  )
}

export function Permissions({ prefs, update, models, selected, onSelect }: Props & ModelChoice) {
  const ask = useConfirmation()
  const host = useHostDocument()
  const max = host.maxPermission
  const ceiling = host.hosted ? permissionCeiling(max) : tiers
  const stored = prefs.permission
  const issue = approvalModelIssue(selected, models, host.demo)
  async function select(permission: Permission) {
    if (!ceiling.includes(permission) || (permission === '自动审批' && issue)) return
    if ((permission === '自动审批' || permission === '完全权限') &&
      !await ask(`将新会话设为${permission}？\n${permissions[permission]}\n出站和远端操作仍需单独授权。`, '更改默认权限')) return
    update({ permission })
  }
  return (
    <>
      <h3 className={sectionHeading}>新会话默认访问模式</h3>
      <div role="radiogroup" aria-label="新会话默认访问模式" className="space-y-1">
        {tiers.map((value) => {
          const auto = value === '自动审批'
          const limited = !ceiling.includes(value)
          const disabled = limited || (auto && !!issue)
          return (
            <div key={value} className={cn('rounded-lg', stored === value ? 'bg-neutral-100' : !disabled && 'hover:bg-neutral-50')}>
              <label className={cn('flex items-start gap-2.5 px-3 py-3', !disabled && 'cursor-pointer')}>
                <Radio
                  name="defaultPermission"
                  className="mt-0.5"
                  checked={stored === value}
                  disabled={disabled}
                  value={value}
                  onChange={() => select(value)}
                />
                <span className="min-w-0">
                  <span className={cn('font-medium', disabled && 'text-muted')}>{value}</span>
                  {limited && <span className="ml-2 text-xs text-muted">{stored === value ? `当前仅生效「${host.permission}」` : '当前环境不允许'}</span>}
                  {auto && !limited && host.demo && <span className="ml-2 text-xs text-muted">{issue}</span>}
                  <span className="mt-1 block text-xs text-muted">{permissions[value]}</span>
                </span>
              </label>
              {auto && !limited && !host.demo && (
                <div className="flex flex-wrap items-center gap-2 pr-3 pb-3 pl-9">
                  <label htmlFor="approvalModel" className="text-xs text-muted">审批模型</label>
                  <ModelPicker
                    id="approvalModel"
                    label="审批模型"
                    className="w-[min(100%,300px)]"
                    models={models}
                    value={selected}
                    onSelect={onSelect}
                    empty="跟随对话模型"
                    searchable
                  />
                </div>
              )}
            </div>
          )
        })}
      </div>
    </>
  )
}

function SpeechCredential({ secretKey, configured, sharedProvider }: { secretKey: string; configured: boolean; sharedProvider: string }) {
  const input = useRef<HTMLInputElement>(null)
  const [separate, setSeparate] = useState(false)
  const [changed, setChanged] = useState(false)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  useSettingsCloseGuard(changed || saving, '请先在「语音」保存或取消密钥修改。')
  function reset() {
    if (input.current) input.current.value = ''
    setSeparate(false)
    setError('')
    setChanged(false)
  }
  async function save(clear = false) {
    if (saving) return
    const value = clear ? '' : input.current?.value
    if (!clear && (!value || /[^!-~]/.test(value))) return setError('请输入不含空格的有效密钥')
    setSaving(true)
    try {
      await saveHostSettings(undefined, { [secretKey]: value ?? '' })
      reset()
    } catch {
      setError('密钥未保存，请重试')
    } finally {
      setSaving(false)
    }
  }
  if (sharedProvider && !configured && !separate) {
    return (
      <SettingRow label="API 密钥">
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate" title={sharedProvider}>使用「{sharedProvider}」的密钥</span>
          <Button variant="ghost" size="sm" onClick={() => setSeparate(true)}>单独设置</Button>
        </div>
      </SettingRow>
    )
  }
  return (
    <SettingRow label="API 密钥" htmlFor="asrKey">
      <form className="flex min-w-0 flex-wrap items-center justify-end gap-2" autoComplete="off"
        onSubmit={e => { e.preventDefault(); void save() }}>
        <SecretInput ref={input} id="asrKey" className="w-[min(100%,245px)]" label="API 密钥" disabled={saving}
          placeholder={configured ? '已配置，留空保持不变' : '输入 API 密钥'}
          onChange={e => { setChanged(!!e.target.value); setError('') }} />
        {changed || separate ? <>
          <Button size="sm" variant="ghost" disabled={saving} onClick={reset}>取消</Button>
          <Button size="sm" type="submit" variant="primary" disabled={!changed || saving}>保存密钥</Button>
        </> : configured && (
          <Button size="sm" variant="ghost" disabled={saving} onClick={() => save(true)}>
            {sharedProvider ? '清除并复用提供商密钥' : '清除密钥'}
          </Button>
        )}
        {error && <span role="alert" className="text-xs text-negative">{error}</span>}
      </form>
    </SettingRow>
  )
}

export function Voice({ prefs, update, models, add }: Props & { models: ModelOption[]; add: () => void }) {
  const host = useHostDocument()
  const adapters = host.speechAdapters.filter(a => a.kind === 'asr')
  const selected = adapters.find(a => a.id === prefs.asrAdapter)
  const voices = models.filter(m => m.kind === 'tts')
  const selectable = voices.length > 0 || !!prefs.tts
  return (
    <>
      <PageHeader title="语音" />
      <h3 className="mb-2 flex items-center gap-2 text-sm font-semibold">
        <Mic size={17} />
        语音输入
      </h3>
      <SettingRow label="识别服务" htmlFor="asrAdapter">
        <Select id="asrAdapter" label="识别服务" className={selectWidth} value={prefs.asrAdapter}
          disabled={!adapters.length} placeholder={host.hosted ? '暂无可用服务' : '请连接工作台'}
          options={adapters.length ? [{ value: '', label: '未启用' }, ...adapters.map(a => ({ value: a.id, label: a.name }))] : []}
          onValueChange={asrAdapter => update({ asrAdapter })} />
      </SettingRow>
      {selected?.secretKey && <SpeechCredential key={selected.secretKey} secretKey={selected.secretKey}
        configured={host.configured.includes(selected.secretKey)} sharedProvider={selected.sharedProvider} />}
      <h3 className={sectionHeading}>
        <Volume2 size={17} />
        语音朗读
      </h3>
      <SettingRow htmlFor={selectable ? 'tts' : undefined} label="合成模型">
        <div className="flex min-w-0 flex-1 flex-wrap items-center justify-end gap-2">
          {selectable && <ModelPicker id="tts" label="合成模型" className="w-[min(100%,245px)]" value={prefs.tts}
            onSelect={tts => update({ tts })} models={voices} empty="未启用" />}
          <Button variant="ghost" size="sm" data-add="tts" onClick={add}>
            <Plus size={15} />添加{selectable ? '模型' : '合成模型'}
          </Button>
        </div>
      </SettingRow>
      {voices.some(m => m.id === prefs.tts) && (
        <div id="voiceOptions">
          <SettingRow htmlFor="voiceId" label="音色 ID">
            <Input
              id="voiceId"
              className={selectWidth}
              placeholder="使用模型默认音色"
              value={prefs.voiceId}
              onChange={(e) => update({ voiceId: e.target.value })}
            />
          </SettingRow>
          <SettingRow htmlFor="rate" label="语速">
            <Select
              id="rate"
              label="语速"
              className={selectWidth}
              value={prefs.rate}
              options={rates.map((value) => ({ value, label: value }))}
              onValueChange={(rate) => update({ rate })}
            />
          </SettingRow>
        </div>
      )}
    </>
  )
}
