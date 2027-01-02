# @quail/ui

独立的 React 19 组件库，支持 TypeScript。宿主提供 React 和 React DOM，使用组件时无需安装 Tailwind CSS 或启动桌面工作台。

## 查看和使用

1. 在仓库根目录执行 `npm ci`，再用 `npm run playground` 打开[组件展示页](../../apps/playground/)。
2. 从[公开入口](src/index.ts)选择组件。应用只需导入一次 `@quail/ui/styles.css`。
3. 在其他项目验证时，先执行 `npm run build:ui`，再用 `npm pack ./packages/ui` 生成本地安装包。组件包保持私有。

## 组件边界

- 提供通用控件、主题、密度、焦点管理与键盘交互。项目、模型、持久化和网络请求由宿主负责。
- 主题变量统一使用 `--q-` 前缀。局部主题下的浮层沿用触发区域的配色，样式只影响组件自身。
- 新组件要能在展示页独立使用，覆盖禁用、加载、错误和键盘交互等适用状态。

在根目录运行 `npm run build` 和 `npm run test:ui` 检查展示页。用 `node tests/ui/consumer.cjs` 验证独立打包和安装。

[界面与宿主测试](../../docs/development.md#界面与宿主)
