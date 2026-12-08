# 前端文档

本文档描述 DeBrowser 前端（`frontend/`）的当前架构、目录组织、状态管理、与后端 Wails v3 的通信方式及测试体系。

## 1. 技术栈与构建脚本

依赖定义见 `frontend/package.json`：

- **框架与语言**：React `18.3.1`、TypeScript `5.9.3`
- **构建工具**：Vite `8.3.7`、`@vitejs/plugin-react 6.3.0`
- **样式**：Tailwind CSS `4.3.5`（`@tailwindcss/vite`）+ CSS 变量主题系统（`frontend/src/index.css`）
- **状态管理**：Zustand `5.1.0`
- **桌面运行时**：`@wailsio/runtime 3.0.0`
- **图标**：`lucide-react 0.469.0`
- **测试工具**：Node 原生 `node:test`、`fast-check 4.11.0`（属性测试 `tests/pbt.test.ts`）、`tsx`、`jsdom`

常用命令（在 `frontend/` 目录下执行）：

| 命令 | 作用 |
| --- | --- |
| `npm run typecheck` | 运行 `tsc --noEmit` 类型检查 |
| `npm test` | 运行纯逻辑单元测试（`node --test`）与 UI 组件测试（`tsx --test tests/ui/*.test.tsx`） |
| `npm run build` | 类型检查并构建生产包（`tsc && vite build --mode production`） |
| `npm run dev` | 启动 Vite 开发服务器 |

## 2. 目录结构

```text
frontend/
├── bindings/                                   # wails3 generate bindings 生成的 TS 绑定（禁止手改）
│   ├── events/index.ts
│   └── github.com/KPP69/DeBrowser/internal/...
├── src/
│   ├── main.tsx                                # React 挂载入口
│   ├── App.tsx                                 # 顶层布局、主题初始化、app:status 订阅、7 页面常驻渲染
│   ├── index.css                               # Tailwind 入口与 light/dark/warm 三套主题 Token
│   ├── stores/
│   │   ├── useAppStore.ts                      # 当前页签、全局状态快照、当前主题
│   │   └── useNotificationStore.ts             # 通知中心与 Toast 队列
│   ├── hooks/
│   │   ├── useInstancesData.ts                 # 实例列表、内核/代理/Profile 数据加载与时序防竞态
│   │   ├── usePageRefresh.ts                   # 页面可见态下的定时轮询与切页刷新封装
│   │   └── useProfilePicker.ts                 # 已有 Profile 选择弹窗状态
│   ├── lib/
│   │   ├── operations.ts                       # 统一异步操作执行包装
│   │   ├── operationResult.ts                  # 后端 OperationResult 规范化解析
│   │   ├── notifications.ts                    # 通知构造辅助
│   │   ├── batchNotifications.ts               # 批量操作汇总提示
│   │   └── errors.ts                           # 错误消息提取与本地化兜底
│   ├── components/
│   │   ├── Modal.tsx                           # 通用模态框容器
│   │   ├── ProxyNodePicker.tsx                 # 代理节点选择器
│   │   ├── layout/                             # Sidebar.tsx, TopBar.tsx, navItems.ts
│   │   ├── notifications/                      # NotificationCenter.tsx, NotificationToasts.tsx
│   │   ├── instances/                          # 实例表格、工具栏、表单/批量创建/删除/Profile 选择弹窗
│   │   ├── bookmarks/                          # 书签树、工具栏、删除栏、编辑与同步门控弹窗
│   │   └── proxy/                              # 代理源卡片、绑定卡片、新增/删除源弹窗及样式工具
│   └── pages/
│       ├── InstancesPage.tsx + instancesLogic.ts
│       ├── ProxyConfigPage.tsx
│       ├── KernelsPage.tsx
│       ├── BookmarksPage.tsx + BookmarksPageSync.tsx + bookmarksLogic.ts
│       ├── SyncPage.tsx + syncLogic.ts
│       ├── DataManagementPage.tsx
│       └── SettingsPage.tsx
└── tests/                                      # 纯逻辑测试与 tests/ui/*.test.tsx 组件测试
```

> 说明：不存在 `components/ui/` 目录，公共弹窗和选择器直接放在 `components/` 根目录，领域组件按 `instances/`、`bookmarks/`、`proxy/`、`layout/`、`notifications/` 分目录维护。

## 3. 导航与常驻页面机制

### 固定一级导航（`src/components/layout/navItems.ts`）

侧边栏 7 个一级入口名称与顺序固定，不得随意增减或重排：

| `PageKey` | 界面名称 | 页面组件 |
| --- | --- | --- |
| `instances` | 浏览器实例 | `InstancesPage.tsx` |
| `proxyconfig` | 代理配置 | `ProxyConfigPage.tsx` |
| `kernels` | 浏览器内核 | `KernelsPage.tsx` |
| `bookmarks` | 书签管理 | `BookmarksPage.tsx` |
| `sync` | 多开同步 | `SyncPage.tsx` |
| `datamanagement` | 数据管理 | `DataManagementPage.tsx` |
| `settings` | 系统设置 | `SettingsPage.tsx` |

### Keep-Mounted 切换
`App.tsx` 同时挂载全部 7 个页面，通过 CSS 控制非当前页隐藏，保留表单输入、筛选词和选中状态。各页面通过传入的 `active` 属性决定是否激活页面级轮询与可见时刷新。

## 4. 状态管理与主题系统

### `useAppStore`（`src/stores/useAppStore.ts`）
- `page: PageKey`：当前激活页，默认 `"instances"`。
- `status: Status | null`：后端 `AppService.GetStatus` 与 `app:status` 事件同步的全局运行摘要。
- `theme: "dark" | "light" | "warm"`：首次启动默认 `"light"`，启动后从 `AppService.GetSettings()` 读取用户持久化主题并调用 `applyTheme(theme)` 写入 `document.documentElement.dataset.theme`。

### `useNotificationStore`（`src/stores/useNotificationStore.ts`）
- 维护右上角 Toast 队列与可展开通知中心历史记录，供 `operations.ts`、`batchNotifications.ts` 统一写入成功/警告/失败反馈，并可通过 `DataService.RecordClientEvent` 上报客户端关键事件。

### CSS 主题 Token（`src/index.css`）
- 通过 `[data-theme="light"]`、`[data-theme="dark"]`、`[data-theme="warm"]` 定义语义化颜色变量（背景、表面、文字、边框、主色、状态色）。
- 历史上未被引用的死变量（`--text-disabled`、`--warn-bg`、`--scrollbar`）已清理，新增样式应复用现有 Token。

## 5. 与后端通信、轮询与防竞态

### Wails v3 绑定与事件
- 所有后端调用均导入自 `frontend/bindings/github.com/KPP69/DeBrowser/internal/service`（由 `wails3 generate bindings -clean=true -ts -i` 生成，CI 会校验 `git diff --exit-code -- frontend/bindings`）。
- 全局事件：`App.tsx` 监听后端每 10 秒推送一次的 `app:status` 事件更新顶栏/全局状态。

### Wails 事件驱动与低频兜底
- **实时推送订阅**：`useInstancesData.ts`、`SyncPage.tsx`、`ProxyConfigPage.tsx` 在页面激活时通过 `@wailsio/runtime` 的 `Events.On` 订阅 `instances:changed`、`proxy:changed`、`sync:state` 实时刷新。
- **低频兜底对账**：保留 `30s` 低频兜底定时器（应对外部直接关闭浏览器进程等无 RPC 场景），切离页面自动退订并停止定时器；切回页面由 `usePageRefresh.ts` 即时刷新。
- **批量操作并发**：`InstancesPage.tsx` 对批量启动/停止采用有界并发（concurrency = 4），批量删除保持顺序执行。

### 异步时序防竞态（`useInstancesData.ts`）
- `useInstancesData.ts` 使用递增请求序号 `listSeq.current` 保护并发刷新；不仅在主响应处校验 `seq !== listSeq.current`，在 `catch` 分支与后续连续 `await` 调用后同样检查序号，避免旧请求晚到覆盖新状态或误弹过期错误。

## 6. UI 语言与测试规范

- **简体中文约束**：面向用户的全部界面文案必须使用简体中文。CI 会对 `frontend/src/` 执行英文禁用词扫描（常见误写英文标签/提示会导致构建失败）。
- **列表渲染索引化**：`InstanceTable.tsx` 使用 `useMemo` 构建 `Map<string, BindingView>`，将每行代理绑定查找从 O(N²) 降为 O(1)。
- **纯逻辑、属性测试与组件分离**：复杂筛选、排序、树遍历与状态归并逻辑抽离到 `*Logic.ts`，并配有 `frontend/tests/pbt.test.ts`（`fast-check`）属性测试；组件交互测试放在 `frontend/tests/ui/*.test.tsx`，基于 `jsdom` + `tsx --test` 运行。
