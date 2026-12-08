# DeBrowser 前端设计文档

## 1. 技术栈与目录结构

- **框架与工具链**：React 18、TypeScript 5（`tsc --noEmit`）、Vite 5、Tailwind CSS 4、Zustand 5。
- **IPC 通信**：完全通过 Wails v3 生成的强类型绑定 `frontend/bindings/` 调用后端 7 个服务，并经 `@wailsio/runtime` 的 `Events.On` 订阅 4 路实时事件。
- **主题系统**：支持浅色 `light`（首启默认，与 `index.html`、`app.go` 窗口底色、`useAppStore` 一致）、深色 `dark` 与暖色 `warm`，通过 `document.documentElement.dataset.theme` 即时切换设计令牌。

## 2. 页面路由与 Keep-Mounted 状态保持（`frontend/src/App.tsx`）

- 导航页签由 `useAppStore((state) => state.page)` 驱动（7 个页面：`instances`、`proxyconfig`、`kernels`、`bookmarks`、`sync`、`datamanagement`、`settings`），页面组件通过 `useAppStore((s) => s.page)` 感知自身当前是否可见（**不通过 `active` prop 传递**）。
- **Keep-Mounted 与滚动位置持久化**：已访问页面保持挂载（非当前页通过 `hidden` 类保留筛选、勾选与表单状态）；`<main onScroll>` 实时将 `scrollTop` 记录到 `scrollPositions.current[activePageRef.current]`，切页后由 `useLayoutEffect` 同步恢复，避免切换短页面时滚动位置归零。

## 3. 核心状态与交互基础设施

### 3.1 状态管理（`frontend/src/stores/`）
- `useAppStore.ts`：维护当前页面 `page`、实时状态快照 `status`（由 `AppService.GetStatus()` 初始化并由 `app:status` 事件持续刷新）与主题 `theme`（默认 `"light"`）。
- `useNotificationStore.ts`：统一管理通知中心队列（上限 `MAX_NOTIFICATIONS`）与右上角 Toast 队列（上限 `MAX_VISIBLE_TOASTS`）。

### 3.2 弹窗与键盘交互（`frontend/src/components/Modal.tsx`）
- 统一弹窗栈与键盘导航，Enter 提交与搜索框回车均增加中文输入法保护（`!e.isComposing && e.keyCode !== 229`），防止拼音选词确认误触提交或搜索。
- 代理节点选择器 `ProxyNodePicker.tsx` 供实例表单与代理配置页复用。

### 3.3 实时事件与页面数据刷新
- `InstancesPage` 订阅 `instances:changed`（以及 `proxy:changed`），配合 `InstanceTable` 的 O(1) `Map` 绑定查找实现无轮询实时刷新。
- `ProxyConfigPage` 订阅 `proxy:changed`，收到推送后触发完整 `reload()` 同时刷新核心状态、代理源、节点与实例绑定。
- `SyncPage` 订阅 `sync:state`，实时更新同步阶段（`stopped` / `starting` / `running` / `paused` / `stopping`）与各参与者状态。

### 3.4 纯逻辑模块与安全边界
- `instancesLogic.ts`：实例稳定排序（`sortInstancesByName`）、勾选裁剪（`pruneSelection`）、批量启停计划（`planBatch`）。
- `bookmarksLogic.ts`：树构建（`buildTree`）、展开行计算（`visibleRows`）与搜索可见祖先集（`searchVisibleIds`，内置 `seen` 集合防父链成环死循环）。
- `syncLogic.ts`：同步阶段互斥按钮控制（`phaseControls`）与主从选择一致性裁剪（`refreshSelection`）。
- `operationResult.ts`：统一操作结果计数分类（`classifyCounts`）。

## 4. 测试与质量门禁

- **类型检查**：`npm run typecheck`（`tsc --noEmit`）。
- **属性测试（`frontend/tests/pbt.test.ts`）**：基于 `fast-check` 验证实例排序幂等性、勾选裁剪子集性、批量计划基数守恒、书签树遍历与环图终止性、同步按钮互斥性（真实 5 态 `stopped | starting | running | paused | stopping`）、通知队列上限及乱序异步请求序列守卫。
- **逻辑与组件测试**：`npm test` 通过 Node test runner + `tsx` + `jsdom` 运行全部单元测试、UI 测试与 PBT 测试。
- **全中文 UI 门禁**：CI 使用 PowerShell 递归扫描 `frontend/src` 下全部 `*.ts`/`*.tsx` 文件，禁止遗留英文占位文案。
