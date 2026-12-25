# Orvix

**English** | [简体中文](README.zh-CN.md)

Orvix is a local development workbench for Windows built with Go, Win32, and WebView2. Run projects, read logs, work with multiple AI agents, and review Git diffs in one window.

For example, when a service fails to start, you can send the relevant logs to an agent, try a fix in a separate Git worktree, and review the diff before applying it to your main working directory.

## Quick start

1. **Launch Orvix.** Make sure the [Microsoft Edge WebView2 Runtime](https://developer.microsoft.com/microsoft-edge/webview2/) is installed, then run `Orvix.exe`. If you cloned the repository, [build from source](#build-from-source) first.
2. **Run a project.** Open Services (服务总览), import a project directory, and check the detected command and runtime before starting the service. Orvix supports Maven, Gradle, Node.js, and Go projects.
3. **Start a conversation.** Check your provider, instance, and model in Agent Management (Agent 管理). For Codex or Claude Code, set up the corresponding CLI and account first. Open a project session to ask about its files, or press `Ctrl+N` for a standalone chat.
4. **Review the results.** Check the agent’s response and changes in the session. When several projects are active, press `Ctrl+Shift+J` to filter tasks by status and jump back to a conversation.

## Recommended services for your projects

Orvix runs locally without a Neon account. For applications you develop or self-host with Orvix, we recommend two optional Neon services.

- **[Neon Postgres](https://neon.com/docs/get-started/connect-neon)** — If your backend needs managed PostgreSQL, create a separate database branch for each Git worktree. For each service, set the database environment variable (for example, `DATABASE_URL`) to the connection string for its branch. This lets you test migrations without changing another task’s data.
- **[Neon AI Gateway](https://neon.com/ai-gateway)** — If your application calls AI models, use one OpenAI-compatible endpoint to compare providers on the same test cases. Keep the API key on the server and out of version control.

## Workbench navigation

The icons at the top right of the sidebar appear in the order below. Hover over an icon to see its name. Services and archived sessions also show counts.

| Sidebar item | What you can do |
| --- | --- |
| Agent Management (Agent 管理) | Configure providers, instances, and models |
| Services (服务总览) | Start, stop, or restart services and check resource usage, uptime, and listening ports |
| Task Center (任务中心) | Find tasks awaiting approval, running, queued, or finished across projects, and check local services |
| Archive (已归档) | Browse or restore archived sessions |
| Search (搜索) | Find past conversations |
| Collapse Sidebar (收起侧边栏) | Make room for chat and code review |

### Approvals and notifications

- Sessions marked 待审批 need approval. Those marked 待回答 need an answer. Open the session and check the command, working directory, and requested permissions before responding.
- Orvix groups consecutive permission requests into a single row, such as 权限审批 · 3 条. Expand it to read or copy individual records. Search expands the group automatically when it finds a match.
- Status updates appear in the relevant session. Brief messages about clipboard actions or input limits appear above the composer and disappear automatically.
- In Global Settings (全局设置), open Notifications (通知) to choose separate sounds for approval requests, completed tasks, and failures. Windows tray alerts are reserved for local services that exit unexpectedly.

### Services and code review

- **Runtimes.** Select a JDK or Node.js version per project, check which module starts a Maven application, or sync scripts from `package.json`.
- **Processes.** Orvix uses Windows Job Objects to manage the process trees it starts. To free a port, stop the corresponding service in Services.
- **Troubleshooting.** Read logs or open a terminal in the project’s bottom panel. When using Send to Agent (交给 Agent), check the draft for credentials or other sensitive data before sending it.
- **Git review.** Inspect file diffs, add review comments, and isolate changes in separate worktrees.

### Parallel tasks

Give each task in a project its own Git worktree. A new worktree starts with your uncommitted changes. Orvix records that initial state so it can distinguish your existing edits from the changes made by the task.

In manual mode, review the diff and choose when to apply it. In automatic mode, Orvix applies completed tasks one at a time. If a change conflicts with newer edits in your main working directory, Orvix pauses that operation and keeps the worktree for inspection.

## Default shortcuts

| Shortcut | Action |
| --- | --- |
| `Ctrl+Alt+D` | Show Orvix or bring it to the foreground from anywhere in Windows |
| `Ctrl+N` | Start a standalone chat |
| `Ctrl+K` | Search conversation history |
| `Ctrl+Shift+J` | Open Task Center |
| `Ctrl+L` | Toggle the current project’s bottom panel |
| `Ctrl+B` | Toggle the current project’s file sidebar |
| `Ctrl+,` | Open Global Settings |

## Build from source

On Windows 10 or 11, install the Go toolchain specified in [go.mod](go.mod), along with Node.js and npm. The build script prefers the toolchain in `.tools/go/bin` when present. The first build may need internet access to download Go modules and npm dependencies.

Open PowerShell in the repository root and run the following command.

```powershell
.\build.ps1
```

The script runs frontend tests, checks TypeScript, and bundles the UI. It then verifies Go modules, runs Go tests and `go vet`, and builds `build/Orvix.exe`.

If Windows reports that the executable is in use, exit the running copy of Orvix from the system tray and run the script again. Closing the window may leave Orvix running in the tray.

## Source guide

| Path | Responsibility |
| --- | --- |
| [main.go](main.go) and [ui_shell_windows.go](ui_shell_windows.go) | Windows tray, global hotkeys, and WebView2 window |
| [workbench/](workbench/) | Vue and TypeScript UI, styles, and frontend tests |
| [workbench.go](workbench.go) and [dashboard.go](dashboard.go) | Workbench commands, state synchronization, and local API |
| [agent_history.go](agent_history.go) | Session history and approvals |
| [project.go](project.go) and [process.go](process.go) | Project configuration and process management |
| [git_review.go](git_review.go) and [git_worktree.go](git_worktree.go) | Git review and worktrees |
| [build.ps1](build.ps1) | Tests and Windows packaging |

## Local data and security

Orvix stores project configuration, UI preferences, and global settings in `projects.json`, `ui.json`, and `settings.json` under `%APPDATA%\Orvix` for the current Windows user.

Custom project environment variables may contain plaintext credentials. Protect your configuration files and run commands only in projects you trust. Before sending code, logs, or attachments to an external model, review the content and check which provider is selected.

## License

[MIT](LICENSE)
