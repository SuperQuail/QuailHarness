# @quail/ui

`@quail/ui` 是一个可独立使用的 React 19 组件包，支持 ES 模块和 TypeScript。要在本地查看组件示例，请在仓库根目录依次执行以下命令。

1. 运行 `npm install` 安装依赖。
2. 运行 `npm run build:ui` 构建组件包。
3. 运行 `npm run playground` 启动展示页。

组件包保持私有。如需在其他项目中安装，请在仓库根目录运行 `npm pack ./packages/ui` 生成本地安装包。

在应用中使用组件时，只需导入一次样式文件。下面的示例展示了如何在同一主题下使用选择器和按钮。

```tsx
import { ThemeProvider, Select, Button } from '@quail/ui'
import '@quail/ui/styles.css'

export function Example() {
  return <ThemeProvider mode="light" density="standard">
    <Select label="位置" defaultValue="home"
      options={[{ value: 'home', label: '首页' }]} />
    <Button variant="primary">继续</Button>
  </ThemeProvider>
}
```

## 集成约定

- React 与 React DOM 由宿主提供。包声明自己的运行依赖。应用无须引入 Tailwind 或启动 QuailHarness。使用 ESM 打包器移除未使用的 JavaScript，样式文件包含完整组件样式并声明在 `@layer components` 中；若宿主自行编写全局样式重置（如 `* { margin: 0; padding: 0 }`），请将其放在 `@layer base` 内以免覆盖组件样式。
- 支持受控值、默认值以及原生表单事件。原子组件使用 children、图标和 HTML 属性组合。包含多块内容的组件提供子组件、内容插槽或渲染函数。Select 的组合用法见展示页。使用 `ComponentProps<typeof Button>` 可从任意具体组件提取参数类型。除下表 42 项核心组件外，包入口还导出 `ThemeProvider`、`IconButton`、`Textarea`、`SearchInput`、`SecretInput`、`Field`、`SelectOptionLabel`、`Segmented`、`RadioGroup`、`SettingRow`、`PageHeader`、`Actions`、`OverlayScrollbar`、`Reveal` 与 `AnimatePresence`。
- ThemeProvider 支持 mode、density、tokens。tokens 使用带 `--q-` 前缀的 CSS 变量，可与任意 mode（包括 `dark`、`system` 或省略以继承外层）搭配使用。主题可嵌套，浮层默认挂载到最近的主题容器或 dialog。自定义强调色时同时设置前景色，检查对比度。避免在主题容器设置 transform 影响固定定位。
- Upload 的 request 接收 File 和包含 signal、onProgress 的对象。调用方负责具体传输、授权和响应，进度范围为 0 到 100，失败时抛出异常。未提供回调时只列出待上传文件。日期一律使用本地表单字符串，不隐式转 UTC。
- 与桌面产品的分工见 [UI 规范](../../docs/07-ui/ui-design.md)。在仓库根目录运行 `npm run test:ui` 验证组件，`node .react-check/consumer.cjs` 检查本地打包与独立安装。浏览器检查需要 Playwright Core 和 Chrome。

## 组件验收清单

| 类别 | 组件 | 核对内容 |
| --- | --- | --- |
| 基础 | Button 按钮 | 检查点击、加载和禁用 |
| 基础 | Icon 图标 | 检查名称和尺寸 |
| 基础 | Typography 文字 | 核对标题和辅助文本 |
| 基础 | Divider 分隔线 | 切换水平和垂直 |
| 布局 | Flex 弹性布局 | 检查子项间距 |
| 布局 | Grid 网格 | 核对窄屏列宽 |
| 布局 | Stack 纵向堆叠 | 切换密度 |
| 布局 | Splitter 分栏 | 验证拖动和 Home、End |
| 布局 | ResizablePanel 可调宽度面板 | 拖动和方向键调宽，Home、End 到达边界，双击或 Enter 复位 |
| 布局 | ScrollArea 滚动区 | 拖动、内容变化与自动隐藏 |
| 表单 | Input 输入框 | 输入、失焦和表单提交 |
| 表单 | Select 选择器 | 两种用法核对禁用跳过、搜索和焦点 |
| 表单 | Checkbox 复选框 | 空格切换 |
| 表单 | Radio 单选框 | 方向键互斥选择 |
| 表单 | Switch 开关 | 验证受控和默认开启 |
| 表单 | Slider 滑块 | 验证步长和边界 |
| 导航 | Tabs 标签页 | 方向键、Home 和 End |
| 导航 | Menu 菜单 | 确认回调与 Esc |
| 导航 | Sidebar 侧边栏 | 收起后不进入焦点顺序 |
| 导航 | Breadcrumb 面包屑 | 标识当前页 |
| 导航 | Pagination 分页 | 首尾禁用 |
| 浮层 | Dialog 对话框 | Tab 限制与焦点恢复 |
| 浮层 | Drawer 抽屉 | 检查左右停靠和关闭 |
| 浮层 | Popover 弹出面板 | 外部点击和局部主题。`triggerMode="contextmenu"` 保留按钮的点击操作，右键或 `Shift+F10` 打开浮层，`Esc` 关闭并返回按钮 |
| 浮层 | Tooltip 提示文字 | 聚焦、悬停和 Esc |
| 浮层 | Dropdown 下拉菜单 | 方向键与选择 |
| 反馈 | Toast 轻提示 | 自动消失与手动关闭 |
| 反馈 | Alert 提醒 | 朗读与文本说明 |
| 反馈 | Progress 进度条 | 确定与不定进度 |
| 反馈 | Spinner 加载指示 | 无动画时保留文字 |
| 反馈 | Skeleton 骨架屏 | 核对减少动效 |
| 展示 | Badge 标记 | 检查暗色对比 |
| 展示 | Avatar 头像 | 检查文字替代 |
| 展示 | Card 卡片 | 长内容与密度 |
| 展示 | Collapse 折叠面板 | 保留输入、隐藏时不可聚焦 |
| 展示 | Table 表格 | 保留原生表格语义 |
| 展示 | Empty 空状态 | 自定义空状态 |
| 进阶 | DatePicker 日期选择 | 闰日、禁用日期与起止顺序 |
| 进阶 | Tree 树形选择 | 半选、禁用与方向键 |
| 进阶 | Upload 文件上传 | 类型、超限、失败、取消和重试 |
| 进阶 | DataTable 数据表格 | 翻页、排序、筛选后保持选择与列宽 |
| 进阶 | ColorPicker 颜色选择 | 无效文本、透明度和键盘操作 |
