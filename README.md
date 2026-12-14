# DevDeck

Windows 本地项目工作台 · V0.1 / V0.2

- 添加本地目录，识别 Maven、Gradle 和 npm 脚本。启动前检查项目命令，只运行可信项目。
- 服务参与组合启动，构建任务单独执行。命令使用 cmd.exe，工作目录为项目根目录。环境变量每行 KEY=value。
- Ctrl+Alt+D 呼出悬浮窗，关闭窗口收进托盘，右键托盘可退出。退出会终止本工具启动的进程树。
- CPU 按整机逻辑核归一，内存为进程树工作集之和，端口为本地 TCP 监听。运行中仅表示进程存在。
- 配置保存于 %APPDATA%/DevDeck/projects.json，环境变量明文保存。日志只在内存中保留最近 256 KiB。
- 仅管理本工具启动的进程。未包含远程部署、Git 客户端、MCP。

## 构建

Windows x64，Go、Node.js/npm、WebView2。运行 build.ps1。优先使用 .tools/go 内的便携 Go。

