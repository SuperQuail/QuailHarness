import { useState } from 'react'
import {
  Button,
  Icon,
  Typography,
  Divider,
  Flex,
  Grid,
  Stack,
  Splitter,
  ResizablePanel,
  ScrollArea,
  Input,
  Select,
  Checkbox,
  Radio,
  Switch,
  Slider,
  Tabs,
  Menu,
  Sidebar,
  Breadcrumb,
  Pagination,
  Dialog,
  Drawer,
  Popover,
  Tooltip,
  Dropdown,
  Toast,
  Alert,
  Progress,
  Spinner,
  Skeleton,
  Badge,
  Avatar,
  Card,
  Collapse,
  Table,
  Empty,
  DatePicker,
  Tree,
  Upload,
  DataTable,
  ColorPicker,
} from '@quail/ui'
export function simulateUpload(
  file: File,
  { signal, onProgress }: { signal: AbortSignal; onProgress: (n: number) => void },
) {
  return new Promise<void>((resolve, reject) => {
    let progress = 0
    const timer = setInterval(() => {
      progress += 10
      onProgress(progress)
      if (progress === 100) {
        clearInterval(timer)
        if (file.name.startsWith('fail')) reject(new Error('模拟失败'))
        else resolve()
      }
    }, 180)
    signal.addEventListener(
      'abort',
      () => {
        clearInterval(timer)
        reject(new Error('已取消'))
      },
      { once: true },
    )
  })
}
export function DemoButton() {
  return (
    <Flex>
      <Button variant="primary">保存更改</Button>
      <Button>取消</Button>
      <Button variant="ghost">重置</Button>
    </Flex>
  )
}
export function DemoIcon() {
  return (
    <Flex gap={24}>
      {[16, 24, 32].map((size) => (
        <Icon key={size} size={size} label="收藏">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6">
            <path d="m12 2 3 6 7 1-5 5 1 7-6-3-6 3 1-7-5-5 7-1Z" />
          </svg>
        </Icon>
      ))}
    </Flex>
  )
}
export function DemoTypography({
  setting = 'title',
}: {
  setting?: 'title' | 'heading' | 'body' | 'caption' | 'code'
}) {
  return (
    <Stack>
      <Typography variant={setting}>项目概览</Typography>
      <Typography>所有更改已保存。</Typography>
      <Typography variant="caption">上次更新于 10:24</Typography>
    </Stack>
  )
}
export function DemoDivider() {
  return (
    <Stack>
      <span>个人设置</span>
      <Divider />
      <span>团队设置</span>
    </Stack>
  )
}
export function DemoFlex({ setting = 12 }: { setting?: number }) {
  return (
    <Flex gap={setting}>
      <Badge>设计</Badge>
      <Badge>开发</Badge>
      <Badge>测试</Badge>
    </Flex>
  )
}
export function DemoGrid({ setting = 3 }: { setting?: number }) {
  return (
    <Grid columns={setting}>
      {['收件箱', '任务', '变更'].map((x) => (
        <Card key={x}>{x}</Card>
      ))}
    </Grid>
  )
}
export function DemoStack({ setting = 8 }: { setting?: number }) {
  const [name, edit] = useState('')
  return (
    <Stack gap={setting}>
      <Input value={name} onChange={(e) => edit(e.target.value)} aria-label="名称" placeholder="项目名称" />
      <Button disabled={!name} onClick={() => edit('')}>
        清空
      </Button>
    </Stack>
  )
}
export function DemoSplitter({ setting = 15 }: { setting?: number }) {
  return (
    <Splitter min={setting} style={{ height: 96 }}>
      <Card style={{ height: '100%' }}>项目</Card>
      <Card style={{ height: '100%' }}>文件预览</Card>
    </Splitter>
  )
}
export function DemoResizablePanel() {
  const [width, setWidth] = useState(140)
  return (
    <Card style={{ padding: 0, overflow: 'hidden' }}>
      <Flex align="stretch" gap={0} style={{ height: 120 }}>
        <ResizablePanel
          side="left"
          minWidth={80}
          maxWidth={220}
          defaultWidth={140}
          width={width}
          onWidthChange={setWidth}
          aria-label="目录"
          resizeLabel="调整目录宽度"
          style={{ background: 'var(--q-subtle)' }}
        >
          <Stack align="center" justify="center" style={{ height: '100%' }}>
            目录
            <Typography variant="caption">{width} px</Typography>
          </Stack>
        </ResizablePanel>
        <Flex justify="center" style={{ flex: 1 }}>正文</Flex>
      </Flex>
    </Card>
  )
}
export function DemoScrollArea() {
  return (
    <ScrollArea style={{ height: 126 }} viewportProps={{ 'aria-label': '文件列表' }}>
      {Array.from({ length: 20 }, (_, i) => (
        <div key={i} style={{ padding: 8 }}>
          文档 {i + 1}
        </div>
      ))}
    </ScrollArea>
  )
}
export function DemoInput({ setting = false }: { setting?: boolean }) {
  return <Input disabled={setting} placeholder="输入项目名称" aria-label="项目名称" />
}
export function DemoSelect({ setting = true }: { setting?: boolean }) {
  return (
    <Select
      searchable={setting}
      label="运行环境"
      defaultValue="local"
      options={[
        { label: '本地', value: 'local' },
        { label: '测试', value: 'test', disabled: true },
        { label: '生产', value: 'prod' },
      ]}
    />
  )
}
export function DemoCheckbox({ setting = false }: { setting?: boolean }) {
  return (
    <label>
      <Checkbox disabled={setting} defaultChecked /> 同步设置
    </label>
  )
}
export function DemoRadio({ setting = false }: { setting?: boolean }) {
  return (
    <Flex>
      <label>
        <Radio disabled={setting} name="area" defaultChecked /> 本地
      </label>
      <label>
        <Radio disabled={setting} name="area" /> 云端
      </label>
    </Flex>
  )
}
export function DemoSwitch({ setting = false }: { setting?: boolean }) {
  return (
    <Flex>
      桌面通知 <Switch disabled={setting} aria-label="桌面通知" defaultChecked />
    </Flex>
  )
}
export function DemoSlider({ setting = 5 }: { setting?: number }) {
  return <Slider step={setting} aria-label="音量" defaultValue={65} />
}
export function DemoTabs() {
  return (
    <Tabs
      label="工作区"
      options={[
        { label: '对话', value: 'chat' },
        { label: '变更', value: 'files' },
        { label: '任务', value: 'tasks' },
      ]}
    />
  )
}
export function DemoMenu({ setting = false }: { setting?: boolean }) {
  const [action, setAction] = useState('最近更新')
  return (
    <Menu
      disabled={setting}
      label="排序方式"
      items={[
        {
          label: '最近更新',
          value: 'recent',
          selected: action === '最近更新',
          onSelect: () => setAction('最近更新'),
        },
        {
          label: '名称排序',
          value: 'name',
          selected: action === '名称排序',
          onSelect: () => setAction('名称排序'),
        },
      ]}
    >
      {action}
    </Menu>
  )
}
export function DemoSidebar() {
  const [page, setPage] = useState('工作台')
  return (
    <Sidebar>
      {['工作台', '收件箱'].map((x) => (
        <Button
          key={x}
          variant="nav"
          aria-current={page === x ? 'page' : undefined}
          onClick={() => setPage(x)}
        >
          {x}
        </Button>
      ))}
    </Sidebar>
  )
}
export function DemoBreadcrumb() {
  return <Breadcrumb items={['工作区', '设置', '提供商']} />
}
export function DemoPagination({ setting = 8 }: { setting?: number }) {
  return <Pagination total={setting} defaultPage={2} />
}
export function DemoDialog() {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button variant="primary" onClick={() => setOpen(true)}>
        打开对话框
      </Button>
      <Dialog open={open} onOpenChange={setOpen} title="新建项目">
        <Input aria-label="名称" placeholder="项目名称" />
      </Dialog>
    </>
  )
}
export function DemoDrawer({ setting = 'right' }: { setting?: 'left' | 'right' }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button variant="primary" onClick={() => setOpen(true)}>
        打开抽屉
      </Button>
      <Drawer side={setting} open={open} onOpenChange={setOpen} title="项目详情">
        当前项目有 3 个待处理任务。
      </Drawer>
    </>
  )
}
export function DemoPopover({ setting = 'auto' }: { setting?: 'auto' | 'top' | 'bottom' }) {
  return (
    <Popover
      placement={setting}
      label="用量"
      content={<div style={{ padding: 12 }}>已用 3,200 / 400,000 tokens</div>}
    >
      查看用量
    </Popover>
  )
}
export function DemoTooltip() {
  return (
    <Tooltip label="打开项目文件夹">
      <span>项目目录</span>
    </Tooltip>
  )
}
export function DemoDropdown({ setting = false }: { setting?: boolean }) {
  const [format, setFormat] = useState('PDF')
  return (
    <Dropdown
      disabled={setting}
      label={format}
      items={['PDF', 'Markdown'].map((value) => ({
        value,
        label: value,
        selected: value === format,
        onSelect: () => setFormat(value),
      }))}
    />
  )
}
export function DemoToast({ setting = 3200 }: { setting?: number }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button variant="primary" onClick={() => setOpen(true)}>
        显示通知
      </Button>
      <Toast duration={setting} open={open} onOpenChange={setOpen} tone="success">
        更改已保存
      </Toast>
    </>
  )
}
export function DemoAlert({
  setting = 'success',
}: {
  setting?: 'neutral' | 'success' | 'danger' | 'accent'
}) {
  return <Alert tone={setting}>工作区已同步。</Alert>
}
export function DemoProgress({ setting = 64 }: { setting?: number }) {
  return <Progress value={setting} aria-label="下载进度" />
}
export function DemoSpinner() {
  return <Spinner>正在读取文件…</Spinner>
}
export function DemoSkeleton() {
  return (
    <Stack align="stretch">
      <Skeleton />
      <Skeleton style={{ width: '75%' }} />
    </Stack>
  )
}
export function DemoBadge() {
  return (
    <Flex>
      <Badge>草稿</Badge>
      <Badge tone="success">已完成</Badge>
      <Badge tone="danger">失败</Badge>
    </Flex>
  )
}
export function DemoAvatar() {
  return (
    <Flex>
      <Avatar>林</Avatar>
      <Avatar>Q</Avatar>
      <Avatar>AA</Avatar>
    </Flex>
  )
}
export function DemoCard() {
  return (
    <Card>
      <Stack align="start">
        <strong>工作区</strong>
        <span>共 12 个项目</span>
      </Stack>
    </Card>
  )
}
export function DemoCollapse({ setting = true }: { setting?: boolean }) {
  return (
    <Collapse keepMounted={setting} label="操作过程" defaultOpen>
      <Input placeholder="输入后折叠再展开" aria-label="备注" />
    </Collapse>
  )
}
export function DemoTable() {
  return (
    <Table>
      <thead>
        <tr>
          <th>名称</th>
          <th>状态</th>
        </tr>
      </thead>
      <tbody>
        <tr>
          <td>设计规范</td>
          <td>已更新</td>
        </tr>
      </tbody>
    </Table>
  )
}
export function DemoEmpty() {
  return <Empty>暂无匹配的文件</Empty>
}
export function DemoDatePicker({ setting = false }: { setting?: boolean }) {
  return (
    <DatePicker
      disabled={setting}
      range
      defaultValue={['2028-02-28', '2028-03-04']}
      disabledDate={(d) => d === '2028-03-01'}
    />
  )
}
export function DemoTree() {
  return (
    <Tree
      aria-label="项目文件"
      defaultExpanded={['src']}
      defaultValue={['a']}
      nodes={[
        {
          id: 'src',
          label: 'src',
          children: [
            { id: 'a', label: 'main.tsx' },
            { id: 'b', label: 'styles.css' },
            { id: 'c', label: 'lock', disabled: true },
          ],
        },
      ]}
    />
  )
}
export function DemoUpload({ setting = true }: { setting?: boolean }) {
  return (
    <Upload multiple={setting} maxBytes={5242880} request={simulateUpload}>
      选择或拖入文件 · 最大 5 MB
    </Upload>
  )
}
export function DemoDataTable({ setting = 2 }: { setting?: number }) {
  return (
    <DataTable
      pageSize={setting}
      selectable
      columns={[
        { key: 'name', label: '项目', sortable: true },
        { key: 'files', label: '文件', sortable: true },
      ]}
      data={[
        { name: 'Atlas', files: 16 },
        { name: 'Quail', files: 8 },
        { name: 'Orbit', files: 31 },
      ]}
      rowKey={(row) => row.name}
    />
  )
}
export function DemoColorPicker({ setting = true }: { setting?: boolean }) {
  return <ColorPicker alpha={setting} defaultValue="#3659c7cc" />
}
export function DemoCompound() {
  return (
    <Select.Root label="运行环境" defaultValue="local">
      <Select.Trigger />
      <Select.Content>
        <Select.Search />
        <Select.Group label="环境">
          <Select.Item value="local">本地</Select.Item>
          <Select.Item value="test" disabled>
            测试
          </Select.Item>
          <Select.Item value="prod">生产</Select.Item>
        </Select.Group>
      </Select.Content>
    </Select.Root>
  )
}
