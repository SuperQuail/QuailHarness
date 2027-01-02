import { HostError, type Bootstrap, type Space, type SSHState, type SSHStop } from './host'

export const hostAlias = /^[A-Za-z0-9][A-Za-z0-9._-]{0,251}$/

export function validRemoteRoot(path: string) {
  if (!path.startsWith('/') || /[\\\p{Cc}\p{Cs}]/u.test(path) || new TextEncoder().encode(path).length > 4096) return false
  // Match sshtarget.Root for reserved segments. Submit the original Linux path.
  const parts = path.slice(1).toLowerCase().split('/')
  return parts.every((part, i) => part && part !== '.' && part !== '..' && part !== '.git' &&
    !(part === 'worktrees' && parts[i - 1] === '.agents'))
}

const states: Record<SSHState, string> = {
  unconnected: '未连接', connecting: '连接中', ready: '可用', disconnected: '已断开', conflict: '身份冲突', pending: '待核对',
}
export const sshLabel = (space: Space) => states[space.sshState ?? 'unconnected'] ?? '未连接'
const stops: Record<SSHStop, string> = {
  none: '', requested: '已请求停止，停止未确认', confirmed: '已确认停止', unknown: '停止未确认',
}
export const stopLabel = (status?: SSHStop) => stops[status ?? 'none']

// A connection being closed rejects even observation. A pending receipt on
// a live connection still permits querying and stopping the original job.
export function canInspectSSH(space: Space) {
  return space.sshStop !== 'requested' && Number.isSafeInteger(space.sshEpoch) && (space.sshEpoch ?? 0) > 0 &&
    (space.sshState === 'pending' || (space.sshState === 'ready' && !space.unavailable))
}

// Only ready sessions can receive new work. Pending keeps the existing
// connection available to the receipt panel and managed terminal controls.
export function bindSSH(catalog: Bootstrap) {
  for (const w of catalog.workspaces) {
    if (!w.host) continue
    if (!catalog.sshEnabled) w.sshState = 'unconnected'
    if (w.sshState === 'ready' && w.sshStop === 'requested') w.sshState = 'pending'
    if (w.sshState === 'ready' && !canInspectSSH(w)) w.sshState = 'disconnected'
    if (w.sshState !== 'ready') w.unavailable = sshLabel(w)
  }
}

// The host resolves the actual route. An empty set can still be valid for demo.
export function routeWarning(error: unknown) {
  if (!(error instanceof HostError)) return
  if (error.status === 403 && error.message.includes('授权当前模型目标')) return '请为该 SSH 工作区授权当前模型目标'
  if (error.status === 409 && /模型|未配置/.test(error.message)) return '请先在设置中配置可用的主模型。'
}

const deploymentErrors = [
  '内置 qh-runner 仅支持 Linux x64 和 ARM64',
  '缺少内置 qh-runner，请重新安装桌面端',
  '远端缺少 qh-runner 部署工具，请检查 coreutils 和 sha256sum',
  '远端 qh-runner 已变更，请核对安装文件和摘要',
  '无法安装 qh-runner，请检查 ~/.local/bin 权限和符号链接',
  'qh-runner 校验失败，未替换远端程序',
  'qh-runner 传输失败，请检查连接和远端磁盘空间',
  'qh-runner 启动失败，请检查远端架构和执行权限',
  '此 SSH 连接正在处理，请稍后重试',
  'qh-runner 正在使用该目录，请先断开已有连接或检查手动服务',
  '请先完成已有的 qh-runner 安装确认',
]

// Never echo raw host diagnostics, paths or arguments.
export function sshDiagnostic(message: string) {
  const deployment = deploymentErrors.find(text => message.startsWith(text))
  if (deployment) return deployment
  if (/待核对|结果未知/.test(message)) return message.includes('qh-runner')
    ? '结果未知，请检查 qh-runner 服务，手动重连核对原操作。'
    : '结果未知，请核对原操作，避免重复提交。'
  if (/授权已过期/.test(message)) return '连接已变更，请重新查看模型授权。'
  if (/登录已失效/.test(message)) return message.includes('qh-runner')
    ? 'SSH 已断开。请检查远端 qh-runner 的安装和服务状态后重新登录。'
    : 'SSH 登录已失效，请重新登录。'
  if (/SSH 登录失败/.test(message)) return 'SSH 登录失败。请检查用户名和密码。'
  if (/SSH 密钥认证失败/.test(message)) return 'SSH 密钥认证失败。请检查用户名和本机密钥代理。'
  if (/SSH 握手失败/.test(message)) return 'SSH 握手失败。请检查主机地址、端口和 SSH 服务。'
  if (/主机地址、端口和用户名/.test(message)) return '请检查主机地址、端口和用户名。'
  if (/无法保存 SSH 主机密钥/.test(message)) return '无法保存主机密钥，请检查工作台状态目录。'
  if (/待打开目录的 SSH 登录过多/.test(message)) return '请关闭其他 SSH 登录窗口后重试。'
  if (/主机密钥|指纹|host key/i.test(message)) return '主机密钥校验失败。请通过可信渠道核对指纹和 known_hosts。'
  if (/认证|authentication|密钥代理/i.test(message)) return 'SSH 认证失败。请检查别名和非交互密钥认证。'
  if (/连接被拒绝|connection refused/i.test(message)) return '连接被拒绝。请检查远端 SSH 服务和端口。'
  if (/连接超时|connect.*timeout/i.test(message)) return '连接超时。请检查网络和跳板机配置。'
  if (/主机解析|解析主机|resolution/i.test(message)) return '无法解析主机。请检查主机地址或别名和网络。'
  if (/身份|仓库|identity|冲突/i.test(message)) return '目标身份冲突。请核对节点、目录、仓库和 qh-runner 版本。'
  if (/桥接|bridge/i.test(message)) return '请检查 qh-runner bridge 安装位置、执行权限、服务状态和协议版本。'
  if (/安装系统 OpenSSH/.test(message)) return '请核对本机 OpenSSH 安装和远端 qh-runner 的协议版本。'
  if (/协议|protocol/i.test(message)) return 'qh-runner 协议版本不匹配。请核对两端版本。'
  if (/沙箱|bwrap/.test(message)) return '远端沙箱不可用。请检查 bwrap 和用户命名空间。'
  if (/允许的根目录/.test(message)) return '目录不在允许的根目录内。请核对 qh-runner 的 --root。'
  if (/Linux 绝对路径/.test(message)) return '请填写规范的 Linux 绝对路径。'
  if (/qh-runner|服务不可用|服务状态/i.test(message)) return '请检查远端 qh-runner 服务状态。'
  if (/别名/.test(message)) return '请填写有效的 OpenSSH 主机别名。'
  if (/OpenSSH|客户端|可执行文件/.test(message)) return '无法启动 OpenSSH。请检查本机客户端和 PATH。'
  if (/目录|路径/.test(message)) return '远端目录不可用。请核对规范路径和 Runner 授权范围。'
  if (/未知|超时|中断|断开|timeout/i.test(message)) return '结果未知，请核对原操作，避免重复提交。'
  if (/授权|禁止|权限|拒绝/.test(message)) return '操作未获授权。请核对工作区权限与模型目标。'
  return 'SSH 操作未确认。请检查连接状态。'
}
