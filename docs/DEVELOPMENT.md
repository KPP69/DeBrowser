# DeBrowser 开发指南

本文档说明开发环境、命令、测试、构建与分支流程。工程规则见 [AGENTS.md](../AGENTS.md)，系统架构见 [ARCHITECTURE.md](ARCHITECTURE.md)，数据库见 [DATABASE.md](DATABASE.md)。

## 1. 环境要求

目标平台：**Windows 11 x64**。

| 工具 | 版本 | 说明 |
| --- | --- | --- |
| Go | 1.26.x | Wails v3.0.0 要求 Go 1.26 或更新（CI 使用 1.26.10） |
| Node.js | 22 LTS 或更新 | 含 npm；CI 使用 Node 22 |
| Wails CLI | v3.0.0 | `go install github.com/wailsapp/wails/v3/cmd/wails3@v3.0.0` |
| Git | 近期任意版本 | |
| WebView2 运行时 | — | Windows 11 已预装 |
| Task（可选） | 近期任意版本 | Taskfile 工作流（含 `task verify` 一键验证） |

用 `wails3 doctor` 检查本地环境。

## 2. 获取与安装依赖

```powershell
git clone <仓库地址>
cd DeBrowser
git checkout test          # 日常从 test 开始，或从 test 拉功能分支
cd frontend
npm install
cd ..
```

Go 依赖由 `go.mod`/`go.sum` 锁定；前端依赖由 `package.json`/`package-lock.json` 锁定。

## 3. 开发

```powershell
wails3 dev
```

前端单独运行：

```powershell
cd frontend
npm run dev
```

环境变量：

| 变量 | 作用 |
| --- | --- |
| `DEBROWSER_APP_ROOT` | 覆盖应用根目录（仅开发/测试用；默认是可执行文件所在目录） |
| `DEBROWSER_LOG_LEVEL` | `debug` / `info` / `warn` / `error`（默认 `info`） |

## 4. 前端命令

在 `frontend/` 目录：

```powershell
npm run typecheck    # tsc --noEmit
npm test             # node --test 逻辑测试 + tsx --test 组件测试
npm run build        # tsc + vite build
```

`npm test` 实际包含两组：

1. `node --test`：`tests/instancesLogic.test.ts`、`tests/bookmarksLogic.test.ts`、`tests/bookmarksLogic.prop.test.ts`、`tests/stateMachines.prop.test.ts`、`tests/syncLogic.test.ts`、`tests/proxyLogic.test.ts`、`tests/notifications.test.ts`、`tests/operationResult.test.ts`、`tests/syncCaptureScript.test.mjs`、`tests/ime.test.ts`。
2. `tsx --test tests/ui/*.test.tsx`：弹窗焦点、IME 组合输入、Esc/Enter、表格、删除确认、顶栏反馈槽、工具栏联动、异步竞态与前端不变量等组件测试。

新增前端测试文件时，必须同步加入 `frontend/package.json` 的 `test` 脚本清单，否则不会被执行（并由 `internal/archcheck` 拦截）。

## 5. Bindings

修改导出的 Go 服务方法或类型后，在仓库根目录重新生成并提交：

```powershell
wails3 generate bindings -clean=true -ts -i
```

`frontend/bindings` 是生成物，不手工编辑。生成后不要再改这些方法与类型的注释——注释会进入生成的 TypeScript，改动会导致 CI 的 bindings 校验失败。

## 6. 测试与质量检查

已安装 `task` 时，可直接运行一键本地验证：

```powershell
task verify
```

无 `task` 环境时，提交前手动运行全套校验：

```powershell
gofmt -l .            # 必须无输出
go vet ./...
go test -race -p 2 -timeout 10m ./...
cd frontend
npm test
npm run typecheck
npm run build
cd ..
```

约定：

- Go 测试必须使用 `t.TempDir()`，永不指向真实用户数据；`go test -race ./...` 自动包含 `internal/archcheck` 全部机械守卫（清单以 `internal/archcheck/archcheck_test.go` 为准）及各包属性/状态机测试（`*_prop_test.go`）。
- **性能基准与平台说明**：[benchmarks-baseline.txt](benchmarks-baseline.txt) 采集自 **Linux x86_64（2 vCPU）**，仅覆盖 4 个跨平台包（`chromebookmarks`、`logging`、`mihomo`、`store`，共 7 个基准测试），不包含依赖 Windows API / WebView2 的包（`internal/app`、`internal/runner`、`internal/service`、`internal/singleinstance`、`internal/winmgr` 等）。**严禁将 Windows 实测结果直接与该 Linux 基线做 `benchstat` 对比**；跨改动对比必须在同一操作系统与宿主机上重新采集前后两份数据：
  ```powershell
  go test -run=^$ -bench=. -benchmem -count=5 ./... | Tee-Object -FilePath bench-new.txt
  go install golang.org/x/perf/cmd/benchstat@latest
  benchstat bench-before.txt bench-new.txt
  ```
- 前端测试文件必须加入 `package.json` 的 `test` 脚本。
- 非 Windows 环境无法构建 GUI 包时，用 `GOOS=windows go vet ./...` 和 `GOOS=windows go build ./...` 做交叉校验；Windows 构建需要先生成 `frontend/dist`，完整构建以 CI 为准。

## 7. CI

CI 在 GitHub Actions 的 `windows-latest` 上运行（job `build-windows`），包含 18 个步骤：

1. Check out repository
2. Set up Go 1.26.10
3. Set up Node.js 22
4. `gofmt` 检查
5. 安装 Wails CLI v3.0.0
6. `npm ci`
7. 生成 bindings
8. 校验 bindings 与已提交版本一致
9. 前端类型检查
10. 前端单元测试
11. 前端生产构建
12. `go vet`
13. `go test -race -p 2 -timeout 10m ./...`（含 `internal/archcheck` 架构与前端守卫）
14. Go 短时 Fuzz 检查（6 个 `Fuzz*` 目标，含 `FuzzGuardQuotedSecretsAndLongTokens`，均以 `-fuzztime=3000x -parallel=1` 运行）
15. Go Benchmark 冒烟检查（`-benchtime=50ms`）
16. 从 `build/appicon.png` 生成 `build/windows/icon.ico`
17. `wails3 build`（Windows x64）
18. 上传产物 `DeBrowser-windows-amd64`

触发条件：全部分支推送（`branches: ["**"]`）、所有 Pull Request，以及手动触发（`workflow_dispatch`）；非 `main` 分支按分支自动取消旧排队运行。

任何内容都不会自动发布；发布是人工批准的步骤。CI 全绿只说明自动化检查通过，不等于 Windows 11 实机验收通过。

## 8. Windows 构建与打包

```powershell
task build      # Windows x64 生产构建
task package    # NSIS 安装包（需要 makensis；尚未纳入 CI）
```

构建产物包含应用可执行文件与内嵌前端资源。

**Mihomo 不随应用打包**：首次启动代理核心时，从 Mihomo 官方 GitHub 发布下载 v1.19.34，校验压缩包与可执行文件双重 SHA-256 后安装到 `data/mihomo/`。构建环境不需要预置核心。

**应用图标**：`build/appicon.png` 与 `build/windows/icon.ico` 已提交；CI 用 `wails3 generate icons -input build/appicon.png -macfilename "" -windowsfilename build/windows/icon.ico` 重新生成 `.ico`，不再使用示例占位图。

## 9. 分支与 PR 流程

- `test`：日常测试分支。日常改动直接在 test 上，或从 test 拉 `feature/*`、`fix/*`、`chore/*` 分支。
- `dev`：集成分支。test 合入 dev 需项目负责人批准。
- `main`：稳定/发布分支。dev 合入 main 由项目负责人决定后再合。
- 一个 PR 只做一件事；不得直接向 `main` 或 `dev` 提交；未经批准不得合并、强推、改写历史或删除分支。
- 开工前核对：PR 状态与 base/head、目标分支最新 HEAD、本地工作区是否干净、本地与远程是否同步；基线不一致先报告，不自行调整。

## 10. 已知限制

- Windows 11 x64 only；macOS/Linux 仅支持 `GOOS=windows` 交叉编译与 `go vet` 检查，完整测试与构建需在 Windows 上运行。
- 项目尚未发布正式版本；没有安装包或便携包产物，`task package` 未纳入 CI。
- 开发/测试数据库不保证跨测试版本兼容；更换测试版本时可以直接删除 `data/debrowser.db` 重建。
- 书签树未做虚拟化，数据量很大时滚动性能有限。
