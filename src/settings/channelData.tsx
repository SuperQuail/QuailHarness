const paths = {
  qq: (
    <>
      <path d="M6 10c0-10 12-10 12 0l1 3q4 7-1 4l-1 2q5 4-5 2-10 2-5-2l-1-2q-5 3-1-4l1-3Zm0 1q6 3 12 0M10 7v1m4-1v1" />
    </>
  ),
  telegram: (
    <>
      <path d="m2 11 20-8-4 18-7-6-4 3-1-5-4-2Zm4 2 11-6-6 8" />
    </>
  ),
  discord: (
    <>
      <path d="M5 6q7-4 14 0 3 5 3 11l-5 3-2-3a12 12 0 0 1-6 0l-2 3-5-3Q2 11 5 6Zm2 10 2 1m6 0 2-1" />
      <circle cx="8.5" cy="12" r="1.2" />
      <circle cx="15.5" cy="12" r="1.2" />
    </>
  ),
  feishu: (
    <>
      <path d="M3 6q3-2 7 0l5 4 6-5-6 12q-3 4-6 1l-6-8 7 3 5-3M3 6l7 7" />
    </>
  ),
  dingtalk: (
    <>
      <path d="M4 3 21 8l-7 8 3-1-7 7 1-6-5-1-1-3 7 1-7-4-1-2 10 3L4 3Z" />
    </>
  ),
}
export type ChannelId = keyof typeof paths
export type ChannelField = [
  key: string,
  label: string,
  kind?: 'secret' | 'url' | 'scope' | 'number',
  mode?: string,
  optional?: boolean,
]
export type Channel = { id: ChannelId; name: string; modes: Record<string, string>; fields: ChannelField[] }
export const channels: Channel[] = [
  {
    id: 'qq',
    name: 'QQ',
    modes: { socket: 'WebSocket', webhook: 'Webhook' },
    fields: [
      ['appId', 'App ID', 'number'],
      ['appSecret', 'App Secret', 'secret'],
      ['callback', 'HTTPS 回调地址', 'url', 'webhook'],
    ],
  },
  {
    id: 'telegram',
    name: 'Telegram',
    modes: { polling: '长轮询', webhook: 'Webhook' },
    fields: [
      ['botToken', 'Bot Token', 'secret'],
      ['callback', 'HTTPS 回调地址', 'url', 'webhook'],
      ['secretToken', 'Secret Token', 'secret', 'webhook', true],
    ],
  },
  {
    id: 'discord',
    name: 'Discord',
    modes: { gateway: 'Gateway' },
    fields: [
      ['appId', 'Application ID', 'number'],
      ['botToken', 'Bot Token', 'secret'],
      ['guildId', '服务器 ID', 'number', '', true],
      ['channelId', '频道 ID', 'number', '', true],
    ],
  },
  {
    id: 'feishu',
    name: '飞书',
    modes: { long: '长连接', callback: '事件回调' },
    fields: [
      ['appId', 'App ID'],
      ['appSecret', 'App Secret', 'secret'],
      ['callback', 'HTTPS 回调地址', 'url', 'callback'],
      ['verificationToken', 'Verification Token', 'secret', 'callback'],
      ['encryptKey', 'Encrypt Key', 'secret', 'callback', true],
    ],
  },
  {
    id: 'dingtalk',
    name: '钉钉',
    modes: { stream: 'Stream' },
    fields: [
      ['clientId', 'Client ID (AppKey)'],
      ['clientSecret', 'Client Secret (AppSecret)', 'secret'],
      ['robotCode', 'Robot Code'],
    ],
  },
]

export function ChannelIcon({ id }: { id: ChannelId }) {
  return (
    <svg
      width="17"
      height="17"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.65}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden
    >
      {paths[id]}
    </svg>
  )
}
