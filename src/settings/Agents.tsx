import { useConfirmation } from '../Confirmations'
import { useEffect, useRef, useState } from 'react'
import { useSettingsCloseGuard } from './useSettingsCloseGuard'
import { Bot, Check, Plus, Search, Terminal } from 'lucide-react'
import { Actions, Button, Checkbox, Field, Input, PageHeader, ScrollArea, Select, Textarea, cn } from '@quail/ui'
import {
  builtInRoles,
  isSubAgent,
  permissions,
  type Agent,
  type ChangePreferences,
  type Permission,
  type Preferences,
} from '../lib/preferences'
import type { ModelOption } from '../lib/models'
import { combinedLevels, modelEffort } from '../lib/reasoning'
import { permissionCeiling, useHostDocument } from '../lib/hostSettings'
import { uid } from '../lib/storage'
import { ModelSelect } from '../workspace/ModelList'

const empty: Agent = {
  id: '',
  name: '',
  job: '',
  model: '',
  prompt: '',
  limit: '',
  skills: '',
  delegate: false,
}
const symbols: Record<string, typeof Bot> = { dev: Terminal, review: Check, research: Search }
const tiers = Object.keys(permissions) as Permission[]
const inheritEffort = '@parent'
const inheritModelLabel = '跟随会话'

type Props = {
  prefs: Preferences
  update: ChangePreferences
  models: ModelOption[]
  requestedId?: string
}
export function Agents({ prefs, update, models, requestedId }: Props) {
  const ask = useConfirmation()
  const host = useHostDocument()
  const { roles } = prefs
  const agents = roles.filter(isSubAgent)
  // A host caps what this window may grant. Tiers above the cap stay listed but
  // cannot be picked, and a limit already stored above the cap is left as it is.
  const ceiling = host.hosted ? permissionCeiling(host.maxPermission) : tiers
  const limits = [
    { value: '', label: '跟随会话' },
    ...tiers.map((value) => ({
      value,
      label: ceiling.includes(value) ? value : `${value}（当前环境不允许）`,
      disabled: !ceiling.includes(value),
    })),
  ]
  const [draft, setDraft] = useState(() => agents.find((r) => r.id === requestedId) ?? agents[0] ?? empty)
  const [dirty, setDirty] = useState(false)
  useSettingsCloseGuard(dirty, '请先在「Agents」保存或取消角色编辑。')
  const [notice, setNotice] = useState('')
  const nameRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const original = builtInRoles.find((r) => r.id === draft.id)
  const selected = models.find((m) => m.id === draft.model)
  const modelLabel = selected
    ? selected.name
    : draft.model ? '模型不可用，请重新选择' : inheritModelLabel
  const levels = draft.model ? selected?.reasoningLevels ?? [] : combinedLevels(models)
  const effort = draft.reasoningEffort
  const effortChoices = [
    { value: inheritEffort, label: '跟随父 Agent' },
    { value: '', label: '模型默认' },
    ...(effort && !levels.includes(effort) ? [{ value: effort, label: `${effort}（不可用）`, disabled: true }] : []),
    ...levels.map((value) => ({ value, label: value })),
  ]
  function change(patch: Partial<Agent>) {
    setDraft((d) => ({ ...d, ...patch }))
    setDirty(true)
    setNotice('未保存')
  }
  function chooseModel(model: string) {
    if (model === draft.model) return
    const next = models.find((m) => m.id === model)
    change({ model, reasoningEffort: next && effort ? modelEffort(next, effort) : effort })
  }
  function reset(agent: Agent, status = '') {
    setDraft(agent)
    setDirty(false)
    setNotice(status)
  }
  async function select(agent: Agent) {
    if (draft.id === agent.id && agent.id) return
    if (dirty && !await ask('放弃当前角色未保存的修改？', '放弃修改')) return
    reset(agent)
    if (!agent.id) nameRef.current?.focus()
  }
  useEffect(() => {
    listRef.current?.querySelector('[aria-pressed=true]')?.scrollIntoView({ block: 'nearest' })
  }, [draft.id])
  async function remove() {
    if (!await ask(original ? '恢复该子 Agent 的内置设置？' : '删除这个子 Agent？', original ? '恢复内置设置' : '删除子 Agent')) return
    const list = original
      ? roles.map((r) => (r.id === draft.id ? original : r))
      : roles.filter((r) => r.id !== draft.id)
    update({ roles: list })
    reset(original ?? list.find(isSubAgent) ?? empty)
  }
  function save() {
    const agent: Agent = {
      ...draft,
      id: draft.id || uid(),
      name: draft.name.trim(),
      job: draft.job.trim(),
      prompt: draft.prompt.trim(),
      skills: draft.skills.trim(),
    }
    if (!agent.name || !agent.prompt) {
      setNotice('请填写名称和提示词')
      return
    }
    if (roles.some((r) => r.id !== agent.id && r.name === agent.name)) {
      setNotice('角色名称已存在')
      return
    }
    if (agent.model && !selected) {
      setNotice('请选择可用的对话模型')
      return
    }
    update({ roles: draft.id ? roles.map((r) => (r.id === draft.id ? agent : r)) : [...roles, agent] })
    reset(agent, '已保存')
  }
  return (
    <>
      <PageHeader title="子 Agent">
        <Button id="newRole" variant="primary" onClick={() => select(empty)}>
          <Plus size={16} />
          新建子 Agent
        </Button>
      </PageHeader>
      <div className="@container">
        <div className="settings-columns">
          <ScrollArea className="settings-list overflow-hidden">
            <div id="members" ref={listRef} className="grid min-w-0 grid-cols-1 gap-0.5 pr-1.5">
              {agents.map((r) => {
                const Symbol = symbols[r.id] || Bot
                const bound = r.model ? models.find((m) => m.id === r.model)?.name || '模型不可用' : inheritModelLabel
                return (
                  <Button
                    key={r.id}
                    variant="nav"
                    aria-pressed={draft.id === r.id}
                    onClick={() => select(r)}
                    title={[r.name, r.job, bound].filter(Boolean).join(' · ')}
                    className="h-10 gap-2 rounded-md px-2 text-left font-normal aria-pressed:bg-neutral-100 aria-pressed:font-semibold"
                  >
                    <Symbol size={16} />
                    <span className="truncate">{r.name}</span>
                  </Button>
                )
              })}
            </div>
          </ScrollArea>
          <form
            id="editor"
            className="@container min-w-0"
            autoComplete="off"
            onSubmit={(e) => {
              e.preventDefault()
              save()
            }}
          >
            <div className="mb-4 flex min-h-7 items-center justify-between gap-2">
              <h3 id="agentTitle" className="truncate text-[15px] font-semibold">
                {agents.find((r) => r.id === draft.id)?.name || '新建子 Agent'}
              </h3>
              {draft.id && (
                <Button variant="ghost" size="sm" id="removeRole" onClick={remove}>
                  {original ? '恢复内置设置' : '删除'}
                </Button>
              )}
            </div>
            <div className="grid grid-cols-1 gap-x-4 gap-y-3 @min-[360px]:grid-cols-2">
              <Field label="名称" htmlFor="roleName">
                <Input
                  ref={nameRef}
                  id="roleName"
                  required
                  maxLength={40}
                  value={draft.name}
                  onChange={(e) => change({ name: e.target.value })}
                />
              </Field>
              <Field label="职责" htmlFor="job">
                <Input
                  id="job"
                  maxLength={100}
                  value={draft.job}
                  onChange={(e) => change({ job: e.target.value })}
                />
              </Field>
              <Field label="对话模型" htmlFor="roleModel">
                <ModelSelect
                  id="roleModel"
                  label="对话模型"
                  title={modelLabel}
                  models={models}
                  selected={draft.model}
                  inheritLabel={inheritModelLabel}
                  choose={chooseModel}
                >
                  {modelLabel}
                </ModelSelect>
              </Field>
              <Field label="思考等级" htmlFor="roleEffort">
                <Select
                  id="roleEffort"
                  label="思考等级"
                  panelClassName="effort-options"
                  value={effort ?? inheritEffort}
                  options={effortChoices}
                  onValueChange={(value) => change({ reasoningEffort: value === inheritEffort ? undefined : value })}
                />
              </Field>
              <Field label="提示词" htmlFor="prompt" className="col-span-full">
                <Textarea
                  id="prompt"
                  rows={4}
                  required
                  value={draft.prompt}
                  onChange={(e) => change({ prompt: e.target.value })}
                />
              </Field>
              <Field label="访问模式上限" htmlFor="limit">
                <Select
                  id="limit"
                  label="访问模式上限"
                  value={draft.limit}
                  options={limits}
                  onValueChange={(limit) => change({ limit: limit as Agent['limit'] })}
                />
              </Field>
              <Field label="Skills" htmlFor="skills">
                <Input
                  id="skills"
                  placeholder="用逗号分隔"
                  value={draft.skills}
                  onChange={(e) => change({ skills: e.target.value })}
                />
              </Field>
              <p className="col-span-full text-xs text-muted">
                默认可使用会话允许的所有工具。子 Agent 权限不能超出会话权限。
              </p>
              <label className="col-span-full flex h-[34px] items-center gap-2 self-end">
                <Checkbox
                  id="delegate"
                  checked={draft.delegate}
                  onChange={(e) => change({ delegate: e.target.checked })}
                />
                允许委派子任务
              </label>
            </div>
            <Actions status={<span className={cn(dirty && 'text-ink')}>{notice}</span>}>
              <Button
                id="cancelRole"
                onClick={() => reset(agents.find((r) => r.id === draft.id) ?? agents[0] ?? empty)}
              >
                取消
              </Button>
              <Button type="submit" variant="primary">
                保存
              </Button>
            </Actions>
          </form>
        </div>
      </div>
    </>
  )
}
