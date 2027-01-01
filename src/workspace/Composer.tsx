import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react'
import { ArrowUp, File, Folder, Mic, Plus, SlidersHorizontal, Square, X } from 'lucide-react'
import { permissionCeiling } from '../lib/hostSettings'
import { effortOptions, modelEffort } from '../lib/reasoning'
import {
  Button,
  cn,
  IconButton,
  Input,
  Menu,
  Popover,
  ScrollArea,
  Textarea,
  type MenuEntry,
} from '@quail/ui'
import {
  permissions,
  type Mode,
  type Permission,
  type PublicConfig,
  type Section,
} from '../lib/preferences'
import type { OpenSettings } from '../lib/windows'
import { ModelSelect } from './ModelList'
import { ContextRing } from './ContextRing'
import { PermissionIcon } from './PermissionIcon'
import { AddMenu } from './AddMenu'
import { useFileMentions } from './FileMentions'
import type { Space } from './host'
import type { useVoiceInput } from './VoiceInput'
import { clipboardImages, imageFormats } from './hostMedia'
import { globalId } from './sessions'
import type { Session, WorkspaceSession } from './types'

type HostedControls = {
  voice: ReturnType<typeof useVoiceInput>
  modelLabel?: string
  allowAttachments: boolean
  fileWorkspace?: Pick<Space, 'id' | 'sshEpoch'>
  maxPermission: Permission
  approvalIssue: string
  editable: boolean
  modelEditable?: boolean
  savingOptions?: boolean
  openChild?: () => void
  attach: (files: File[], vision: boolean) => void
  running?: {
    disabled: boolean
    stopping?: boolean
    stop?: () => void
  }
}

type Props = {
  session: WorkspaceSession
  config: PublicConfig
  entry: RefObject<HTMLTextAreaElement | null>
  patch: (patch: Partial<Session>) => void
  send: () => void
} & ({
  agent: {
    name: string; side: boolean; model?: string; placeholder?: string
    running?: HostedControls['running']
  }
  hosted?: never
  openSettings?: never
  sketch?: never
  changeMode?: never
  compress?: never
} | {
  agent?: never
  hosted?: HostedControls
  openSettings: OpenSettings
  sketch: () => void
  compress?: () => void
  changeMode: (mode: Mode) => void
})
type MenuId = 'add' | 'usage' | 'model' | 'rights' | 'effort'

const permissionDescriptions = {
  ...permissions,
  工作区读写: '可修改工作区文件，在沙箱内执行命令。',
}

export function Composer({
  hosted,
  agent,
  session: s,
  config,
  entry,
  patch,
  openSettings,
  sketch,
  compress,
  send,
  changeMode,
}: Props) {
  const [menu, setMenu] = useState<MenuId | null>(null)
  const files = useRef<HTMLInputElement>(null)
  const folder = useRef<HTMLInputElement>(null)
  const voice = hosted?.voice
  const speaking = !!voice?.toolbar
  const global = s.id === globalId
  const model = config.models.find((m) => m.kind === 'chat' && m.id === s.model)
  const modelName = model?.name || hosted?.modelLabel || (s.model ? '模型不可用' : '选择模型')
  const running = hosted?.running ?? agent?.running
  const modelEditable = hosted?.modelEditable ?? hosted?.editable ?? true
  const effort = modelEffort(model, s.reasoningEffort ?? config.reasoningEffort)
  const levels = model?.reasoningLevels?.length ? effortOptions(model.reasoningLevels).map(({ value, label }) => ({
    value, label: label[0].toUpperCase() + label.slice(1),
  })) : []
  const currentEffort = levels.find(level => level.value === effort)?.label
  const showAttach = !agent && (!hosted || !global)
  const canAttach = showAttach && (!hosted || (hosted.allowAttachments && !s.pending && !hosted.savingOptions))
  const hasInput = !!s.draft.trim() || s.attachments.length > 0
  const tiers = Object.keys(permissions) as Permission[]
  const allowed = hosted ? permissionCeiling(hosted.maxPermission) : tiers
  const isolated = s.mode === '从零会话'
  const noTools = !!model && !model.tools
  const fileWorkspace = !global && !isolated && !noTools ? hosted?.fileWorkspace : undefined
  const referencesBlocked = !!s.fileReferences?.length && !fileWorkspace
  const canSubmit = hasInput && !referencesBlocked && !hosted?.openChild
  // Keep the native lock until the host confirms the change. Only controls
  // that were available before the save should keep their normal contrast.
  const saveLock = hosted?.savingOptions && 'disabled:opacity-100! disabled:cursor-progress!'
  const mentions = useFileMentions({
    space: speaking || menu ? undefined : fileWorkspace,
    entry, draft: s.draft, refs: s.fileReferences, patch,
  })
  const rightsLabel = isolated ? '本次对话' : noTools ? '未启用工具' : s.permission ?? '访问模式'
  useLayoutEffect(() => {
    const box = entry.current
    if (box) {
      box.style.height = 'auto'
      box.style.height = `${Math.min(box.scrollHeight, 200)}px`
    }
  }, [entry, s.id, s.draft, config.fontSize])
  const choose = (next: Partial<Session>) => {
    patch(next)
    entry.current?.focus({ preventScroll: true })
  }
  function chooseModel(id: string) {
    if (hosted) return choose({ model: id })
    const next = config.models.find((item) => item.id === id)
    choose({ model: id, reasoningEffort: modelEffort(next, effort) })
  }
  const permissionsList: MenuEntry[] = isolated ? [{
    value: 'project',
    label: '切换到项目文件',
    description: '当前仅使用对话和附件，无法访问工作区。',
    onSelect: () => changeMode?.('独立会话'),
  }] : noTools ? [{
    value: 'switch',
    label: '更换模型',
    description: '请选择支持工具调用的模型，或在提供商设置中启用工具调用。',
    onSelect: () => setMenu('model'),
  }] : tiers.map((value) => {
    const reason = !allowed.includes(value) ? '当前环境不允许' : value === '自动审批' && hosted?.approvalIssue
    return {
      value,
      label: <span className="flex items-center gap-2"><PermissionIcon mode={value} />{value}</span>,
      description: <span className="block pl-6">{reason || permissionDescriptions[value]}</span>,
      disabled: !!reason,
      selected: s.permission === value,
      onSelect: () => choose({ permission: value }),
    }
  })
  useEffect(() => {
    if (!canAttach || speaking) return
    function pickFiles(e: KeyboardEvent) {
      if (!(e.ctrlKey || e.metaKey) || e.shiftKey || e.altKey || e.key.toLowerCase() !== 'u') return
      if (e.defaultPrevented || e.isComposing || document.querySelector('dialog[open]') || !entry.current?.getClientRects().length) return
      e.preventDefault()
      if (e.repeat) return
      setMenu(null)
      files.current?.click()
    }
    document.addEventListener('keydown', pickFiles)
    return () => document.removeEventListener('keydown', pickFiles)
  }, [canAttach, entry, speaking])
  function pick(input: HTMLInputElement, directory = false) {
    const selected = Array.from(input.files ?? [])
    input.value = ''
    attach(selected, directory)
  }
  function attach(selected: File[], directory = false) {
    if (!selected.length || !canAttach || speaking) return
    if (hosted) {
      hosted.attach(selected, !!model?.vision)
      entry.current?.focus()
      return
    }
    const added = directory ? [{ name: selected[0].webkitRelativePath.split('/')[0] + '/', directory: true }]
      : selected.map(file => ({
          name: file.name,
          preview: imageFormats.includes(file.type) ? URL.createObjectURL(file) : undefined,
        }))
    choose({ attachments: [...s.attachments, ...added] })
  }
  function removeAttachment(index: number) {
    const { preview } = s.attachments[index]
    if (preview?.startsWith('blob:')) URL.revokeObjectURL(preview)
    patch({ attachments: s.attachments.filter((_, i) => i !== index) })
  }
  function insertPrompt(prefix: string) {
    const draft = s.draft.startsWith(prefix) ? s.draft : prefix + s.draft
    choose({ draft })
    requestAnimationFrame(() => entry.current?.setSelectionRange(draft.length, draft.length))
  }
  function add(action: () => void) {
    setMenu(null)
    entry.current?.focus()
    action()
  }
  function options(id: MenuId, label: string, section?: Section, action?: string) {
    return {
      id,
      label,
      open: menu === id,
      onOpenChange: (open: boolean) => setMenu(open ? id : null),
      footer: section && (
        <Button
          role="menuitem"
          variant="nav"
          className="mt-1 h-9 rounded-none border-t-line font-normal"
          onClick={() => {
            setMenu(null)
            openSettings?.(section)
          }}
        >
          <SlidersHorizontal size={15} />
          {action}
        </Button>
      ),
    }
  }
  return (
    <div id={agent ? 'agent-bottom' : 'bottom'} className={agent?.side ? 'shrink-0 px-3 pb-3' : 'shrink-0 px-10 pb-3.5 max-[1180px]:px-7 max-[860px]:px-4'}>
      <div className="mx-auto max-w-[760px]">
        <form
          id={agent ? 'agent-composer' : 'composer'}
          aria-busy={!!s.pending}
          className="@container relative grid grid-cols-1 rounded-[10px] border border-neutral-300 bg-white px-3 pt-3 pb-2.5 max-sm:px-2"
          onSubmit={(e) => {
            e.preventDefault()
            if (speaking || s.pending || running?.disabled || !canSubmit) return
            if (!hosted && !agent && !model) {
              setMenu('model')
              return
            }
            send()
          }}
        >
          {!!s.attachments.length && (
            <ScrollArea className="col-start-1 row-start-1 mb-2" viewportProps={{ className: 'max-h-[88px]' }}>
              <div id="attachments" className="flex flex-wrap gap-1.5 pr-1.5">
                {s.attachments.map(({ name, preview, directory }, i) => (
                  <span
                    key={i}
                    className="flex max-w-full items-center gap-1.5 rounded-sm border border-line pl-2 text-xs"
                  >
                    {preview ? (
                      <img src={preview} alt="" className="h-6 w-9 object-contain" />
                    ) : directory ? (
                      <Folder size={13} />
                    ) : (
                      <File size={13} />
                    )}
                    <span className="truncate">{name}</span>
                    <IconButton
                      className="size-6"
                      label={`移除 ${name}`}
                      onClick={() => removeAttachment(i)}
                    >
                      <X size={13} />
                    </IconButton>
                  </span>
                ))}
              </div>
            </ScrollArea>
          )}
          {mentions.menu}
          <div className="relative col-start-1 row-start-2 min-w-0" style={{ fontSize: config.fontSize }}>
            {mentions.highlights}
            <Textarea
              id={agent ? 'agent-entry' : 'entry'}
              ref={entry}
              aria-label={agent ? '追加指令' : '消息'}
              rows={1}
              value={s.draft}
              placeholder={agent ? agent.placeholder ?? `发送给${agent.name}…` : hosted?.openChild ? '子对话结束后可发送…'
                : fileWorkspace ? '输入消息，@ 引用文件…' : '输入消息…'}
              className={`relative max-h-[200px] resize-none rounded-none border-0 bg-transparent p-0 leading-relaxed focus:outline-none${speaking && !s.draft ? ' invisible' : ''}`}
              style={{ fontSize: config.fontSize }}
              disabled={!!agent && s.pending}
              {...mentions.input}
              onPaste={(e) => {
                if (e.defaultPrevented || !canAttach || speaking) return
                const images = clipboardImages(e.clipboardData)
                if (!images.length) return
                e.preventDefault()
                attach(images)
              }}
              onKeyDown={(e) => {
                if (mentions.onKeyDown(e)) return
                if (e.key === 'Enter' && !e.shiftKey && (config.sendKey === 'Enter' || e.ctrlKey || e.metaKey)) {
                  e.preventDefault()
                  e.currentTarget.form?.requestSubmit()
                }
              }}
            />
          </div>
          {referencesBlocked && (!s.pending || hosted?.savingOptions) && <p role="status" className="row-start-4 mt-1 text-xs text-muted">
            请启用项目文件和模型工具，或移除文件引用
          </p>}
          {voice?.picker}
          {/* Keep the real controls in the grid so wrapped toolbars and drafts retain their height. */}
          <div inert={speaking} className={cn('controls col-start-1 row-start-3 mt-3 flex min-w-0 flex-wrap items-center gap-0.5 gap-y-1 @max-[350px]:gap-x-0', speaking && 'invisible')}>
            {!agent && showAttach && (
              <Popover
                popupRole="menu"
                id="attach"
                disabled={!canAttach}
                label="添加"
                className={`-ml-[5px] size-7 shrink-0 rounded-md p-0 text-neutral-600 ${hosted?.allowAttachments ? 'disabled:opacity-100!' : ''}`}
                panelClassName="flex w-[min(372px,calc(100vw-16px))] flex-col overflow-hidden p-0"
                open={menu === 'add'}
                onOpenChange={(open) => setMenu(open ? 'add' : null)}
                content={
                  <AddMenu
                    mode={global || (hosted && !hosted.editable) ? undefined : s.mode}
                    onMode={(mode) => add(() => changeMode(mode))}
                    onSettings={() => add(() => openSettings('context'))}
                    onFiles={() => add(() => files.current?.click())}
                    onFolder={() => add(() => folder.current?.click())}
                    onSketch={() => add(sketch)}
                    onPrompt={(prefix) => add(() => insertPrompt(prefix))}
                  />
                }
              >
                <Plus size={17} className="stroke-2" />
              </Popover>
            )}
            {agent ? <span className="mr-auto min-w-0 truncate px-1 text-xs text-muted" title={agent.model}>{agent.model}</span> : <>
            {!global && (
              <ContextRing
                session={s}
                hosted={hosted && { running: !!running }}
                onCompress={compress}
                limit={model?.context}
                open={menu === 'usage'}
                onOpenChange={(open) => setMenu(open ? 'usage' : null)}
              />
            )}
            {!global && (
              <Menu
                {...(isolated ? options('rights', '访问模式', 'context', '对话设置')
                  : noTools ? options('rights', '访问模式')
                  : options('rights', '访问模式', 'context', '默认访问模式'))}
                title={rightsLabel}
                aria-label={rightsLabel === '访问模式' ? rightsLabel : `访问模式：${rightsLabel}`}
                items={permissionsList}
                panelClassName="min-w-0 w-[min(336px,calc(100vw-16px))] [&_.q-item]:py-1.5 [&_small]:mt-0.5 [&_small]:max-w-none [&_small]:text-balance"
                disabled={hosted && !hosted.editable}
                className={cn('size-7 shrink-0 rounded-md p-0 text-muted', levels.length ? 'mr-[7px]' : 'mr-[3px]', !running && saveLock)}
              >
                <PermissionIcon mode={rightsLabel} />
              </Menu>
            )}
            <Input
              id="files"
              ref={files}
              hidden
              multiple
              type="file"
              onChange={(e) => pick(e.currentTarget)}
            />
            <Input
              id="folder"
              ref={folder}
              hidden
              type="file"
              {...{ webkitdirectory: '' }}
              onChange={(e) => pick(e.currentTarget, true)}
            />
            <div className="flex min-w-[min(116px,100%)] flex-1 items-center gap-0.5">
              {levels.length > 0 && (
                <Menu
                  id="effort"
                  label="思考等级"
                  title={`思考等级 · ${currentEffort}`}
                  className={cn('group/effort min-w-0 max-w-[min(132px,55%)] shrink-0 border-0 p-0 text-muted', saveLock)}
                  panelClassName="effort-options"
                  open={menu === 'effort'}
                  onOpenChange={(open) => setMenu(open ? 'effort' : null)}
                  disabled={!modelEditable}
                  items={levels.map(({ value, label }) => ({
                    value,
                    label,
                    selected: effort === value,
                    onSelect: () => { if (effort !== value) choose({ reasoningEffort: value }) },
                  }))}
                >
                  <span className="truncate rounded-[4px] bg-neutral-100 px-1.5 py-px transition-colors group-aria-expanded/effort:bg-neutral-200">
                    {currentEffort}
                  </span>
                </Menu>
              )}
              <ModelSelect
                id="model"
                label="选择模型"
                open={menu === 'model'}
                onOpenChange={(open) => setMenu(open ? 'model' : null)}
                variant="ghost"
                size="sm"
                models={config.models}
                selected={s.model}
                disabled={!modelEditable}
                choose={chooseModel}
                title={model ? `${model.provider} · ${model.name}` : modelName}
                className={cn(
                  'min-w-0 max-w-[35cqi] shrink gap-1 border-0 px-1',
                  '[&>svg]:size-3 [&>svg]:opacity-70 [&>svg]:transition-opacity',
                  'focus-visible:[&>svg]:opacity-100 aria-expanded:[&>svg]:opacity-100 forced-colors:[&>svg]:opacity-100',
                  saveLock,
                )}
              >
                {modelName}
              </ModelSelect>
            </div>
            </>}
            <div className="ml-auto flex max-w-full flex-wrap items-center justify-end gap-1.5">
              {hosted?.openChild && <Button size="sm" variant="ghost" onClick={hosted.openChild}
                title="子对话结束后可向主会话发送消息" className="text-xs text-muted">查看子对话</Button>}
              {!agent && (voice?.trigger ?? (
                <IconButton id="voice" label="语音输入" title="设置语音识别" className="size-7" onClick={() => openSettings('voice')}>
                  <Mic size={16} />
                </IconButton>
              ))}
              {running?.stopping || (running?.stop && (!hasInput || hosted?.openChild)) ? (
                <IconButton
                  id={agent ? 'agent-send' : 'send'}
                  label={running.stopping ? '正在停止' : '停止'}
                  loading={running.stopping}
                  className={cn('size-7 shrink-0 rounded-md', running.stop && saveLock)}
                  type="button"
                  variant="primary"
                  disabled={running.disabled || !running.stop}
                  onClick={() => {
                    running.stop?.()
                    entry.current?.focus({ preventScroll: true })
                  }}
                >
                  {!running.stopping && <Square size={13} fill="currentColor" />}
                </IconButton>
              ) : (
                <IconButton
                  id={agent ? 'agent-send' : 'send'}
                  label="发送"
                  className={cn('size-7 shrink-0 rounded-md', canSubmit && saveLock)}
                  type="submit"
                  variant="primary"
                  disabled={s.pending || running?.disabled || !canSubmit}
                >
                  <ArrowUp size={17} />
                </IconButton>
              )}
            </div>
          </div>
          {speaking && (
            <div className="col-start-1 row-start-3 mt-3 self-end">
              {voice?.toolbar}
            </div>
          )}
        </form>
      </div>
    </div>
  )
}
