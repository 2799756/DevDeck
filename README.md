# DevDeck

> 超轻量 Windows 原生本地开发控制台 —— 纯 Go + Win32 / GDI+ 实现，无 WebView2 / Electron 运行时开销，单文件约 4 MB，常驻托盘随叫随到。

> A lightweight native Windows dev console built with pure Go + Win32/GDI+ — no WebView2 or Electron, a single ~4 MB executable that lives in your system tray. DevDeck auto-detects Maven, Gradle, Node.js and Go projects, starts them in one click, manages whole process trees with Windows Job Objects, and shows live CPU/memory/port telemetry with a real-time log console.

![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20x64-0078D6?style=flat-square)
![Language](https://img.shields.io/badge/Go-Native%20Win32%20%2F%20GDI%2B-00ADD8?style=flat-square)
![Runtime](https://img.shields.io/badge/WebView2%20%2F%20Electron-Zero-16A34A?style=flat-square)

---

## 核心特性

### 极简悬浮窗与 Windows 11 原生质感
- **极致轻量**：纯 Go 编译为单个无控制台原生可执行文件，不内置浏览器内核；收进系统托盘后自动停止状态采样与日志轮询。
- **Fluent 视觉体验**：基于系统内置 `gdiplus.dll` 抗锯齿圆角与状态灯光晕、`Segoe Fluent Icons` 矢量图标、Win11 DWM 原生圆角描边与自研 Fluent 浮层菜单，支持浅色 / 深色主题及窗口尺寸持久化。
- **全局热键与单实例**：按 `Ctrl+Alt+D` 随时唤出或置前，关闭窗口收进托盘，托盘悬停实时显示运行中任务数。

### 项目自动识别与一键启动
- **现代导入方式**：支持 Windows 现代多选目录对话框（`IFileOpenDialog`），也支持直接把项目文件夹或 `pom.xml` / `package.json` 拖入窗口。
- **多技术栈识别**：
  - **Maven**：自动扫描多模块聚合 `<modules>`，定位真正包含 `spring-boot-maven-plugin` 或 `@SpringBootApplication` 的启动子模块，并生成安全的多模块编译启动命令。
  - **Gradle**：自动识别 `gradlew.bat` / `gradle` 启动与构建任务。
  - **Node.js**：自动区分 `npm` / `pnpm` / `yarn`，识别启动脚本、多环境构建变体及自定义 `package.json` 脚本并支持自动同步。
  - **Go**：自动识别 `go.mod` 与入口启动 / 测试任务。
- **环境与工具联动**：自动探测本机多版本 **JDK / Node.js** 并按项目独立绑定运行环境；支持通过右键快速配置目录、终端、VS Code、IntelliJ IDEA、T3 Code 打开方式；支持通过 `★` 收藏灵活控制常用命令显示。

### 进程树托管与实时遥测
- **安全回收进程树**：使用 Windows Job Object（`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`）托管启动的全部子进程，停止或退出时干净释放端口，绝不误杀本工具之外的进程。
- **实时资源监控**：面板可见时展示每个运行中服务的 **CPU（按整机逻辑核归一）**、**进程树内存（RSS 合计）**、**运行时长** 与 **本地 TCP 监听端口**，端口胶囊单击直达浏览器。

### 专业级实时日志控制台
- **原生彩色流式渲染**：基于 Windows 系统内置 `RichEdit50W`（`msftedit.dll`）与深色滚动条，250ms 轻量版本号增量追加，不闪烁、不丢选区。
- **零乱码与终端细节**：自动兼容 UTF-8 与本地 GBK/CP936 输出；规范化 `\r` 进度条覆盖；支持 ANSI 16 色 / 256 色 / 真彩色与错误/警告/成功/堆栈语义高亮；自动识别 `http://` / `https://` 单击直达；日志内直接按 `Enter` 插入空行分隔。
- **跨项目标签 + 双栏对照**：
  - **单栏模式**：顶栏直接展示跨项目「运行中 / 异常 / 有日志」快捷标签，后台项目报错亮红点提醒，切换标签自动保留各自滚动位置。
  - **双栏模式**：一键拆分上下双栏（宽屏可切左右）并支持中间分隔条自由拖动与布局记忆；两栏各自独立切换任务、搜索过滤、仅异常筛选、暂停/恢复跟随、启停与清空；仅刷新当前可见分栏以控制内存占用。

---

## 快捷键一览

| 作用域 | 快捷键 | 功能 |
| :--- | :--- | :--- |
| 全局 | `Ctrl+Alt+D` | 唤出 / 置前 DevDeck 悬浮窗 |
| 主列表 | `Ctrl+K` | 聚焦顶部搜索框（支持项目名、命令与端口） |
| 主列表 | `↑` / `↓` | 上下选择项目 |
| 主列表 | `Enter` / `Shift+Enter` | 启动或重启选中服务 / 强制停止选中服务 |
| 主列表 | `Ctrl+L` | 打开当前选中项目的日志 |
| 日志页 | `Ctrl+F` | 聚焦当前活动日志栏的搜索过滤框 |
| 日志页 | `Ctrl+Tab` / `Ctrl+Shift+Tab` | 单栏模式下循环切换跨项目活跃标签 |
| 日志页 | `Enter` | 在当前日志末尾插入空行分隔并滚到底部 |
| 日志页 | `Ctrl+A` / `Ctrl+C` | 全选 / 复制日志内容 |
| 设置/编辑页 | `Ctrl+S` | 保存当前配置 |
| 通用 | `Esc` | 逐层清空搜索/筛选 → 返回列表 → 隐藏到托盘 |

---

## 从源码构建

### 环境要求
- **操作系统**：Windows 10 / 11（x64）
- **Go 工具链**：建议使用与 [go.mod](go.mod) 匹配的 Go 版本（`build.ps1` 会优先使用仓库下被忽略的 `.tools/go`，未放置时自动使用系统 `PATH` 中的 `go`）

### 编译与测试
在仓库根目录运行 PowerShell：

```powershell
# 一键运行全部测试并打包到 build/DevDeck-Lite.exe
.\build.ps1

# 指定自定义输出路径（例如旧版本正在运行时）
.\build.ps1 -OutputPath build/DevDeck-Lite-custom.exe
```

也可以直接使用 Go 命令：

```powershell
go test ./...
go build -trimpath -ldflags "-s -w -H windowsgui" -o build/DevDeck-Lite.exe .
```

---

## 目录结构

```text
.
├── main.go                 # Win32 主窗口消息循环、热键、托盘、配置持久化
├── project.go              # 项目模型、配置原子读写、收藏偏好与目录/终端打开
├── process.go              # Windows Job Object 进程树托管、编码解码、端口与资源采样
├── maven.go                # Maven 多模块聚合工程与 Spring Boot 启动子模块识别
├── scripts.go              # package.json 脚本解析、包管理器探测与增量同步
├── runtime_env.go          # 本机多版本 JDK / Node.js 扫描与项目运行环境匹配
├── lite_gfx.go             # GDI+ 抗锯齿圆角/光晕渲染引擎与 Fluent 图标字体加载
├── lite_view.go            # 双缓冲主列表、顶栏、底栏与顶层无焦点悬浮提示窗
├── lite_forms.go           # 单栏/双栏日志布局、项目设置、命令与环境变量表单
├── lite_log.go             # RichEdit50W 彩色流式日志引擎、跨项目会话与滚动位置记忆
├── lite_menu.go            # 自研 Win11 Fluent 风格浮层右键/下拉菜单
├── lite_dialog.go          # COM IFileOpenDialog 多选目录选择器与文件拖拽解析
├── lite_open.go            # 本机 IDE / 编辑器自动探测与快速打开
├── lite_runtime.go         # 设置页运行环境选择器交互
├── build.ps1               # 测试与 Windows 生产打包脚本
└── *_test.go               # 进程生命周期、多模块识别、脚本同步、日志与 GDI+ 单元测试
```

---

## 数据存储与安全说明

- **配置与代码完全分离**：你的个人项目列表、自定义命令、环境变量和界面偏好仅保存在本机 `%APPDATA%\DevDeck\projects.json` 与 `%APPDATA%\DevDeck\ui.json`，**不会写入仓库目录，也不会随代码提交**。
- **纯内存日志缓冲**：每个任务的日志仅在内存中保留最近 **256 KiB**（按行边界截断），退出后即释放，不写磁盘。
- **使用提示**：
  - 项目命令通过 `cmd.exe` 在项目目录执行，请仅导入并运行你信任的本地项目。
  - 项目自定义环境变量以明文保存在本地 `%APPDATA%\DevDeck\projects.json` 中，请妥善保护本机用户目录。
  - DevDeck 专注本地开发运行与日志排查，不包含远程部署、Git 客户端或 MCP 功能。

## License

[MIT](LICENSE)
