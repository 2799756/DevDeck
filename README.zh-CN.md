# Orvix

[English](README.md) | **简体中文**

Orvix 是一款使用 Go、Win32 和 WebView2 构建的 Windows 本地开发工作台。你可以在同一个窗口里运行项目、查看日志、与多个 AI Agent 协作，并在提交前审查 Git 差异。

例如，服务启动失败时，你可以把报错日志交给 Agent 分析，在独立的 Git 工作树中尝试修复，再检查差异并将改动应用到主目录。

## 快速上手

1. **启动工作台**。确认已安装 [Microsoft Edge WebView2 Runtime](https://developer.microsoft.com/microsoft-edge/webview2/)，然后运行 `Orvix.exe`。如果你克隆了仓库，请先[从源码构建](#从源码构建)。
2. **运行项目**。打开「服务总览」，导入项目目录，核对识别出的启动命令和运行环境，再启动服务。支持 Maven、Gradle、Node.js 和 Go 项目。
3. **使用 Agent**。在「Agent 管理」检查提供商、实例和模型。使用 Codex 或 Claude Code 时，请先准备对应的 CLI 和账号。选择项目内的会话可以结合项目文件提问，也可以按 `Ctrl+N` 新建独立对话。
4. **查看结果**。在会话中检查 Agent 的回复和改动。多个项目同时运行时，按 `Ctrl+Shift+J` 打开任务中心，按状态筛选并跳回对应会话。

## 推荐开发服务

Orvix 在本地运行，无需 Neon 账号。如果你用 Orvix 开发或自行部署应用，推荐按需选用以下两项 Neon 服务。

- **[Neon Postgres](https://neon.com/docs/get-started/connect-neon)** — 如果后端需要托管 PostgreSQL，可以为每个 Git 工作树分别创建数据库分支。通过应用读取的环境变量（如 `DATABASE_URL`）为各个本地服务配置对应分支的连接串，这样测试数据库迁移时就不会改动其他任务的数据。
- **[Neon AI Gateway](https://neon.com/ai-gateway)** — 如果应用需要调用 AI 模型，可以通过同一个兼容 OpenAI 的接口，用相同的测试用例比较不同提供商的模型。密钥只保存在服务端，避免提交到代码仓库。

## 工作台导航

侧边栏右上角的图标从左到右排列如下。悬停可查看名称，服务和归档入口还会显示数量。

| 入口 | 用途 |
| --- | --- |
| Agent 管理 | 管理提供商、实例和模型 |
| 服务总览 | 启动、停止或重启服务，查看资源占用、运行时长和监听端口 |
| 任务中心 | 跨项目查看待审批、运行中、排队和已结束的任务，以及本地服务 |
| 已归档 | 查看或恢复归档会话 |
| 搜索 | 查找历史对话 |
| 收起侧边栏 | 为对话和代码审查腾出空间 |

### 审批与通知

- 会话行显示「待审批」或「待回答」。打开对应会话，核对命令、工作目录和权限范围，再决定是否允许操作或提交回答。
- 连续处理的权限请求默认折叠为一行，例如「权限审批 · 3 条」。展开后可查看和复制每条记录。搜索定位到其中一条时会自动展开。
- 会话状态变化只在对应会话上提示。复制结果、输入限制等短时反馈会在输入框上方显示，随后自动消失。
- 在全局设置的「通知」中可以分别配置审批、完成和失败提示音。Windows 托盘气泡仅用于本地服务异常退出。

### 服务与代码检查

- **运行环境**。可按项目选择 JDK 或 Node.js 版本，检查 Maven 多模块启动入口，或同步 `package.json` 中的脚本。
- **进程管理**。Orvix 通过 Windows Job Object 管理自己启动的进程树。需要释放端口时，先在服务总览停止对应任务。
- **排查问题**。在项目底部面板查看日志或打开终端。使用「交给 Agent」分析日志前，请检查草稿中是否含有凭证或其他敏感信息。
- **Git 审查**。查看文件差异、添加评注，或使用独立工作树隔离不同任务的改动。

### 并行处理任务

同一项目有多个任务时，可以为每个任务创建独立的 Git 工作树。新工作树会带入主目录中尚未提交的改动。Orvix 会记录此时的文件状态，用来区分原有改动和任务产生的改动。

手动模式下，你可以先审查差异，再决定何时应用。自动模式会逐个应用已完成的任务。如果任务改动与主目录的最新内容冲突，Orvix 会暂停应用并保留工作树，方便你检查冲突。

## 默认快捷键

| 快捷键 | 操作 |
| --- | --- |
| `Ctrl+Alt+D` | 全局唤出或置前 Orvix |
| `Ctrl+N` | 新建独立对话 |
| `Ctrl+K` | 搜索历史对话 |
| `Ctrl+Shift+J` | 打开任务中心 |
| `Ctrl+L` | 展开或收起当前项目的底部面板 |
| `Ctrl+B` | 展开或收起当前项目的文件栏 |
| `Ctrl+,` | 打开全局设置 |

## 从源码构建

在 Windows 10 或 11 上准备与 [go.mod](go.mod) 匹配的 Go 工具链，以及 Node.js 和 npm。构建脚本优先使用仓库内的 `.tools/go/bin`。首次构建可能需要联网下载 Go 模块和 npm 依赖。

在仓库根目录打开 PowerShell 并运行以下命令。

```powershell
.\build.ps1
```

脚本运行前端测试、TypeScript 检查与资源打包，再执行 Go 模块校验、单元测试和 `go vet`，最后生成 `build/Orvix.exe`。

如果提示文件正在使用，请从系统托盘完全退出旧版 Orvix，再重新运行脚本。关闭窗口可能只会将应用收进托盘。

## 主要源码

| 路径 | 内容 |
| --- | --- |
| [main.go](main.go) 和 [ui_shell_windows.go](ui_shell_windows.go) | Windows 托盘、全局热键和 WebView2 窗口 |
| [workbench/](workbench/) | Vue 与 TypeScript 工作台、样式和前端测试 |
| [workbench.go](workbench.go) 和 [dashboard.go](dashboard.go) | 工作台命令、状态同步和本地接口 |
| [agent_history.go](agent_history.go) | 会话历史与审批处理 |
| [project.go](project.go) 和 [process.go](process.go) | 项目配置与进程管理 |
| [git_review.go](git_review.go) 和 [git_worktree.go](git_worktree.go) | Git 审查与工作树 |
| [build.ps1](build.ps1) | 测试与 Windows 打包 |

## 本地数据与安全

Orvix 将项目配置、界面偏好和全局设置保存在当前用户的 `%APPDATA%\Orvix` 目录中，对应文件为 `projects.json`、`ui.json` 和 `settings.json`。

项目自定义环境变量可能包含明文凭证。请妥善保管配置文件，只运行可信项目的命令。向外部模型发送代码、日志或附件前，请检查内容和所选提供商。

## 许可证

[MIT](LICENSE)
