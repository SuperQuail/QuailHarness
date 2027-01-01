import { useState } from 'react'
import { Actions, Button, Input, PageHeader, Radio, SecretInput, SettingRow, Switch, Tabs, Toast } from '@quail/ui'
import { ChannelIcon, channels, type ChannelField, type ChannelId } from './channelData'

const scope: ChannelField = ['scope', '允许的用户 ID', 'scope', '', true]
const tabs = channels.map(({ id, name }) => ({
  value: id,
  label: <><ChannelIcon id={id} />{name}</>,
}))

export function Channels() {
  const [active, setActive] = useState<ChannelId>('qq')
  const [notice, setNotice] = useState(0)
  const { id, name, modes, fields } = channels.find((channel) => channel.id === active)!
  const mode = Object.keys(modes)[0]
  // A disabled preview never reads or submits stored channel credentials.
  return (
    <>
      <PageHeader title="Bot" />
      <Tabs<ChannelId>
        label="Bot"
        value={active}
        options={tabs}
        onValueChange={setActive}
        className="gap-x-[clamp(12px,3vw,32px)] border-0"
      />
      <section role="tabpanel" aria-label={name} id={`channel-${id}`} className="mt-4">
        <SettingRow label={<strong className="font-semibold">{name} Bot</strong>}>
          <Switch
            id={`${id}-enabled`}
            aria-label={`启用 ${name}`}
            checked={false}
            onCheckedChange={() => setNotice((n) => n + 1)}
          />
        </SettingRow>
        <fieldset disabled className="min-w-0 opacity-55">
          <SettingRow label="接入方式" className="mb-3 flex-wrap">
            {Object.keys(modes).length === 1 ? (
              <span>{modes[mode]}</span>
            ) : (
              <div className="flex flex-wrap gap-4">
                {Object.entries(modes).map(([value, label]) => (
                  <label key={value} className="flex items-center gap-1.5">
                    <Radio name={`mode-${id}`} value={value} checked={mode === value} readOnly />
                    {label}
                  </label>
                ))}
              </div>
            )}
          </SettingRow>
          {[...fields, scope].map(([key, label, kind, requiredMode, optional]) => {
            if (requiredMode && requiredMode !== mode) return null
            const input = {
              id: `${id}-${key}`,
              disabled: true,
              placeholder: kind === 'scope' ? '仅限已绑定身份' : kind === 'url' ? 'https://' : optional ? '可选' : '',
            }
            return (
              <div key={input.id} className="channelField my-3.5 grid min-w-0 grid-cols-1 gap-1.5 min-[680px]:grid-cols-[minmax(154px,32%)_minmax(0,1fr)] min-[680px]:gap-4">
                <label htmlFor={input.id} className="min-[680px]:pt-1.5">{label}</label>
                {kind === 'secret' ? <SecretInput {...input} label={label} /> : <Input {...input} />}
              </div>
            )
          })}
          <Actions className="mt-6">
            <Button className="cancel">取消</Button>
            <Button className="validate">检查配置</Button>
            <Button variant="primary">保存</Button>
          </Actions>
        </fieldset>
      </section>
      {notice > 0 && <Toast key={notice}>功能正在开发，敬请期待。</Toast>}
    </>
  )
}
