package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"
)

const serviceVersion = "orvix-linux-m4/0.1.0"

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	switch args[0] {
	case "serve":
		return cmdServe(args[1:], stdout, stderr)
	case "project":
		return cmdProject(args[1:], stdout, stderr)
	case "device":
		return cmdDevice(args[1:], stdin, stdout, stderr)
	case "status":
		return cmdStatus(args[1:], stdout, stderr)
	case "doctor":
		return cmdDoctor(args[1:], stdout, stderr)
	case "version", "-v", "--version":
		fmt.Fprintln(stdout, serviceVersion)
		return 0
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "未知子命令：%s\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `Orvix Linux 无界面远程服务 (M4)

用法:
  orvix serve [选项]                启动回环远程服务与本机管理 Unix 套接字
  orvix project set --dir <目录>    设置单一授权项目（别名: project add）
  orvix project show                查看已配置的授权项目（别名: project list）
  orvix device pair [--read-only]   生成一次性邀请并在终端核对确认 6 位配对码
  orvix device invite [--read-only] 仅生成 2 分钟一次性配对邀请链接
  orvix device approve <6位校验码>  在终端确认待配对设备
  orvix device list                 查看已授权设备及待确认配对（别名: device status）
  orvix device revoke [设备ID|all]  撤销指定设备或全部设备授权
  orvix status                      查看运行中服务的健康与状态
  orvix doctor [选项]               执行启动前与运行环境诊断（不调用模型）
  orvix version                     输出版本信息
`)
}

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return fallback
}

func bindServerFlags(fs *flag.FlagSet, cfg *serverConfig) {
	fs.StringVar(&cfg.Origin, "origin", envString("ORVIX_ORIGIN", ""), "HTTPS 外部访问来源，例如 https://host.tailnet.ts.net")
	fs.IntVar(&cfg.Port, "port", envInt("ORVIX_PORT", defaultPort), "回环监听端口（仅绑定 127.0.0.1）")
	fs.StringVar(&cfg.ProjectDir, "project-dir", envString("ORVIX_PROJECT_DIR", ""), "单一授权项目绝对路径")
	fs.StringVar(&cfg.ProjectName, "project-name", envString("ORVIX_PROJECT_NAME", ""), "授权项目展示名称")
	fs.StringVar(&cfg.ProjectID, "project-id", envString("ORVIX_PROJECT_ID", ""), "授权项目标识")
	fs.StringVar(&cfg.AssetsDir, "assets-dir", envString("ORVIX_ASSETS_DIR", ""), "手机静态资源目录（指向 workbench/assets）")
	fs.StringVar(&cfg.DataDir, "data-dir", envString("ORVIX_DATA_DIR", ""), "私有数据目录（默认 XDG 数据目录，0700）")
	fs.StringVar(&cfg.ConfigDir, "config-dir", envString("ORVIX_CONFIG_DIR", ""), "私有配置目录（默认 XDG 配置目录，0700）")
	fs.StringVar(&cfg.SocketPath, "socket", envString("ORVIX_SOCKET", ""), "本机管理 Unix 套接字路径（0600）")
	fs.BoolVar(&cfg.CanWrite, "can-write", envBool("ORVIX_CAN_WRITE", false), "允许手机端发起、继续和停止受限 Codex 任务（默认关闭）")
	fs.StringVar(&cfg.CodexBin, "codex-bin", envString("ORVIX_CODEX_BIN", "codex"), "Codex CLI 路径或命令名")
	fs.StringVar(&cfg.CodexSandbox, "codex-sandbox", envString("ORVIX_CODEX_SANDBOX", defaultSandboxMode), "Codex 沙箱策略：read-only 或 workspace-write")
	fs.StringVar(&cfg.CodexModels, "codex-models", envString("ORVIX_CODEX_MODELS", ""), "可选 Codex 模型列表，逗号分隔，首项默认")
	fs.StringVar(&cfg.CodexModel, "codex-model", envString("ORVIX_CODEX_MODEL", ""), "可选固定 Codex 模型")
	fs.StringVar(&cfg.CodexEffort, "codex-effort", envString("ORVIX_CODEX_EFFORT", ""), "可选固定推理强度（low/medium/high/xhigh）")
	fs.DurationVar(&cfg.TurnTimeout, "turn-timeout", envDuration("ORVIX_TURN_TIMEOUT", defaultTurnTimeout), "单轮 Codex 执行超时")
	fs.DurationVar(&cfg.ShutdownTimeout, "shutdown-timeout", envDuration("ORVIX_SHUTDOWN_TIMEOUT", defaultShutdownTimeout), "退出清理超时")
	fs.IntVar(&cfg.MaxStreams, "max-streams", envInt("ORVIX_MAX_STREAMS", defaultMaxStreams), "最大并发 SSE 连接数")
	fs.IntVar(&cfg.MaxConcurrentRuns, "max-runs", envInt("ORVIX_MAX_RUNS", defaultMaxConcurrentRuns), "最大并发 Codex 执行数")
}

func cmdServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg serverConfig
	bindServerFlags(fs, &cfg)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "serve 不接受额外位置参数")
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), systemdSignals()...)
	defer stop()

	if err := runDaemon(ctx, cfg, nil, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "启动失败：%v\n", err)
		return 1
	}
	return 0
}

type daemonRuntime struct {
	cfg      serverConfig
	project  verifiedProject
	lock     *instanceLock
	auth     *authManager
	store    *stateStore
	audit    *auditLogger
	engine   *workspaceEngine
	remote   *remoteHTTPServer
	httpSrv  *http.Server
	adminSrv *adminServer
	addr     string
}

func startDaemon(cfg serverConfig, runner turnRunner) (*daemonRuntime, error) {
	project, err := cfg.normalize()
	if err != nil {
		return nil, err
	}
	if err := checkNoWindowsEncryptedFiles(cfg.ConfigDir, cfg.DataDir); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(cfg.ConfigDir); err != nil {
		return nil, fmt.Errorf("配置目录检查失败：%w", err)
	}
	lock, err := acquireInstanceLock(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	releaseOnErr := true
	defer func() {
		if releaseOnErr {
			_ = lock.Release()
		}
	}()

	auth, err := newAuthManager(cfg.DataDir, project.ID, project.Dir, cfg.CanWrite)
	if err != nil {
		return nil, fmt.Errorf("初始化设备授权失败：%w", err)
	}
	store, err := newStateStore(cfg.DataDir)
	if err != nil {
		auth.Close()
		return nil, fmt.Errorf("初始化会话历史失败：%w", err)
	}
	audit := newAuditLogger(cfg.DataDir)
	if runner == nil {
		runner = newCodexExecRunner(cfg.CodexBin)
		if cfg.CanWrite && cfg.CodexModel == "" && cfg.CodexModels == "" {
			cfg.cachedModels = cachedCodexModels(project.Dir)
		}
	}
	engine := newWorkspaceEngine(cfg, project, store, auth, audit, runner)

	remote, err := newRemoteHTTPServer(cfg, engine, auth, audit)
	if err != nil {
		auth.Close()
		return nil, err
	}
	ln, err := remote.listenLoopback()
	if err != nil {
		remote.Close()
		auth.Close()
		return nil, err
	}
	httpSrv := remote.newHTTPServer()

	adminSrv, err := startAdminServer(cfg.SocketPath, cfg, project, auth, engine, audit)
	if err != nil {
		_ = ln.Close()
		remote.Close()
		auth.Close()
		return nil, err
	}

	rt := &daemonRuntime{
		cfg:      cfg,
		project:  project,
		lock:     lock,
		auth:     auth,
		store:    store,
		audit:    audit,
		engine:   engine,
		remote:   remote,
		httpSrv:  httpSrv,
		adminSrv: adminSrv,
		addr:     ln.Addr().String(),
	}

	go func() {
		_ = httpSrv.Serve(ln)
	}()

	releaseOnErr = false
	audit.Log("", project.Name, "serve_start", project.ID, "ok", "")
	return rt, nil
}

func (rt *daemonRuntime) Shutdown() {
	if rt == nil {
		return
	}
	sdNotify("STOPPING=1")
	shutCtx, cancel := context.WithTimeout(context.Background(), rt.cfg.ShutdownTimeout)
	defer cancel()

	// 1. Cancel all SSE streams and close auth contexts so long-lived responses exit promptly.
	rt.remote.Close()
	rt.auth.Close()

	// 2. Stop accepting new requests on both remote and admin endpoints.
	_ = rt.httpSrv.Shutdown(shutCtx)
	rt.adminSrv.Close(shutCtx)

	// 3. Stop active Codex process groups cleanly and persist final state.
	_ = rt.engine.Shutdown(shutCtx)
	rt.audit.Log("", rt.project.Name, "serve_stop", rt.project.ID, "ok", "")

	// 4. Release exclusive data-directory lock last.
	_ = rt.lock.Release()
}

func runDaemon(ctx context.Context, cfg serverConfig, runner turnRunner, stdout, stderr io.Writer) error {
	rt, err := startDaemon(cfg, runner)
	if err != nil {
		return err
	}
	defer rt.Shutdown()

	sdNotify("READY=1")
	fmt.Fprintf(stdout, "Orvix Linux 远程服务已启动：监听 http://%s（代理来源 %s），项目=%s，canWrite=%v，管理套接字=%s\n",
		rt.addr, rt.cfg.Origin, rt.project.Name, rt.cfg.CanWrite, rt.cfg.SocketPath)

	<-ctx.Done()
	fmt.Fprintln(stderr, "收到退出信号，正在停止远程服务并清理子进程组…")
	return nil
}

func cmdProject(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "用法：orvix project <set|add|show|list> [选项]")
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("project "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configDir := fs.String("config-dir", envString("ORVIX_CONFIG_DIR", ""), "配置目录")
	dataDir := fs.String("data-dir", envString("ORVIX_DATA_DIR", ""), "数据目录")
	socketPath := fs.String("socket", envString("ORVIX_SOCKET", ""), "管理套接字路径")

	switch sub {
	case "set", "add":
		dir := fs.String("dir", "", "单一授权项目绝对路径")
		name := fs.String("name", "", "项目展示名（默认目录名）")
		id := fs.String("id", "default", "项目 ID")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *dir == "" && fs.NArg() == 1 {
			*dir = fs.Arg(0)
		}
		cDir := *configDir
		if cDir == "" {
			var err error
			cDir, err = defaultConfigDir()
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
		dDir := *dataDir
		if dDir == "" {
			dDir, _ = defaultDataDir()
		}
		sock := *socketPath
		if sock == "" && dDir != "" {
			sock = defaultSocketPath(dDir)
		}
		if sock != "" {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			running := newAdminClient(sock).Health(ctx) == nil
			cancel()
			if running {
				fmt.Fprintln(stderr, "错误：orvix serve 正在运行；请先停止服务再修改单一授权项目绑定")
				return 1
			}
		}
		proj, err := resolveProjectDir(*dir, *id, *name)
		if err != nil {
			fmt.Fprintf(stderr, "项目校验失败：%v\n", err)
			return 1
		}
		if err := saveProjectBinding(cDir, projectBinding{
			ID:        proj.ID,
			Name:      proj.Name,
			Dir:       proj.Dir,
			UpdatedAt: time.Now().UTC(),
		}); err != nil {
			fmt.Fprintf(stderr, "保存项目配置失败：%v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "已设置单一授权项目：%s（ID=%s，目录=%s）\n", proj.Name, proj.ID, proj.Dir)
		return 0

	case "show", "list":
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		cDir := *configDir
		if cDir == "" {
			var err error
			cDir, err = defaultConfigDir()
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
		b, ok, err := loadProjectBinding(cDir)
		if err != nil {
			fmt.Fprintf(stderr, "读取项目配置失败：%v\n", err)
			return 1
		}
		if !ok || b.Dir == "" {
			fmt.Fprintln(stdout, "尚未配置授权项目。")
			return 0
		}
		fmt.Fprintf(stdout, "ID: %s\n名称: %s\n目录: %s\n更新时间: %s\n", b.ID, b.Name, b.Dir, b.UpdatedAt.Format(time.RFC3339))
		return 0

	default:
		fmt.Fprintf(stderr, "未知 project 子命令：%s\n", sub)
		return 2
	}
}

func resolveAdminSocketFlag(socketFlag, dataDirFlag string) (string, error) {
	if s := strings.TrimSpace(socketFlag); s != "" {
		return s, nil
	}
	dDir := strings.TrimSpace(dataDirFlag)
	if dDir == "" {
		var err error
		dDir, err = defaultDataDir()
		if err != nil {
			return "", err
		}
	}
	return defaultSocketPath(dDir), nil
}

func cmdDevice(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "用法：orvix device <pair|invite|approve|list|status|revoke> [选项]")
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("device "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	socketFlag := fs.String("socket", envString("ORVIX_SOCKET", ""), "管理套接字路径")
	dataDirFlag := fs.String("data-dir", envString("ORVIX_DATA_DIR", ""), "数据目录")

	switch sub {
	case "invite":
		readOnly := fs.Bool("read-only", false, "将此设备限制为只读权限")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		sock, err := resolveAdminSocketFlag(*socketFlag, *dataDirFlag)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		var cw *bool
		if *readOnly {
			v := false
			cw = &v
		}
		inv, err := newAdminClient(sock).Invite(context.Background(), cw)
		if err != nil {
			fmt.Fprintf(stderr, "生成邀请失败：%v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "一次性配对链接（有效期至 %s，仅可使用一次）：\n%s\n", inv.ExpiresAt.Local().Format(time.TimeOnly), inv.URL)
		fmt.Fprintf(stdout, "权限：canWrite=%v\n手机提交邀请后，请执行：orvix device list 查看 6 位校验码，再执行 orvix device approve <校验码>\n", inv.CanWrite)
		return 0

	case "pair":
		readOnly := fs.Bool("read-only", false, "将此设备限制为只读权限")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		sock, err := resolveAdminSocketFlag(*socketFlag, *dataDirFlag)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		client := newAdminClient(sock)
		var cw *bool
		if *readOnly {
			v := false
			cw = &v
		}
		ctx, stop := signal.NotifyContext(context.Background(), systemdSignals()...)
		defer stop()

		inv, err := client.Invite(ctx, cw)
		if err != nil {
			fmt.Fprintf(stderr, "生成配对邀请失败：%v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "一次性配对链接（2 分钟内有效，仅限当前受控 HTTPS 访问）：\n%s\n", inv.URL)
		fmt.Fprintf(stdout, "权限：canWrite=%v\n正在等待手机提交邀请…\n", inv.CanWrite)

		var code string
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()
		for code == "" {
			if !time.Now().Before(inv.ExpiresAt) {
				fmt.Fprintln(stderr, "邀请已过期，配对取消。")
				return 1
			}
			select {
			case <-ctx.Done():
				_, _ = client.Revoke(context.Background(), "pending")
				fmt.Fprintln(stderr, "\n已取消配对。")
				return 1
			case <-ticker.C:
				st, err := client.DeviceStatus(ctx)
				if err != nil {
					fmt.Fprintf(stderr, "查询配对状态失败：%v\n", err)
					return 1
				}
				if st.PendingCode != "" {
					code = st.PendingCode
				}
			}
		}

		fmt.Fprintf(stdout, "\n手机已提交配对请求，请核对手机屏幕显示的 6 位校验码：%s\n", code)
		fmt.Fprint(stdout, "输入 y 或该 6 位校验码确认授权（其他输入取消）：")
		reader := bufio.NewReader(stdin)
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			_, _ = client.Revoke(context.Background(), "pending")
			fmt.Fprintf(stderr, "读取终端确认失败：%v\n", err)
			return 1
		}
		ans := strings.TrimSpace(line)
		if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") && ans != code {
			_, _ = client.Revoke(context.Background(), "pending")
			fmt.Fprintln(stdout, "已拒绝本次配对请求。")
			return 1
		}
		dev, err := client.Approve(context.Background(), code)
		if err != nil {
			fmt.Fprintf(stderr, "确认配对失败：%v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "设备配对成功：ID=%s，canWrite=%v，有效期至 %s\n", dev.ID, dev.CanWrite, dev.ExpiresAt.Local().Format(time.RFC3339))
		return 0

	case "approve":
		codeFlag := fs.String("code", "", "6 位配对校验码")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		code := strings.TrimSpace(*codeFlag)
		if code == "" && fs.NArg() == 1 {
			code = strings.TrimSpace(fs.Arg(0))
		}
		if len(code) != 6 {
			fmt.Fprintln(stderr, "请提供 6 位校验码：orvix device approve <6位校验码>")
			return 2
		}
		sock, err := resolveAdminSocketFlag(*socketFlag, *dataDirFlag)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		dev, err := newAdminClient(sock).Approve(context.Background(), code)
		if err != nil {
			fmt.Fprintf(stderr, "确认失败：%v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "已批准设备：%s（canWrite=%v，有效期至 %s）\n", dev.ID, dev.CanWrite, dev.ExpiresAt.Local().Format(time.RFC3339))
		return 0

	case "list", "status":
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		sock, err := resolveAdminSocketFlag(*socketFlag, *dataDirFlag)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		st, err := newAdminClient(sock).DeviceStatus(context.Background())
		if err != nil {
			fmt.Fprintf(stderr, "获取设备列表失败：%v\n", err)
			return 1
		}
		if st.PendingCode != "" {
			fmt.Fprintf(stdout, "待确认配对码：%s\n", st.PendingCode)
		}
		if len(st.Devices) == 0 {
			fmt.Fprintln(stdout, "当前无已授权设备。")
			return 0
		}
		for _, d := range st.Devices {
			fmt.Fprintf(stdout, "- %s  canWrite=%v  paired=%s  expires=%s\n",
				d.ID, d.CanWrite, d.PairedAt.Local().Format(time.RFC3339), d.ExpiresAt.Local().Format(time.RFC3339))
		}
		return 0

	case "revoke":
		all := fs.Bool("all", false, "撤销全部设备与待配对请求")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		target := ""
		if *all || fs.NArg() == 0 {
			target = "all"
		} else {
			target = strings.TrimSpace(fs.Arg(0))
		}
		sock, err := resolveAdminSocketFlag(*socketFlag, *dataDirFlag)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		n, err := newAdminClient(sock).Revoke(context.Background(), target)
		if err != nil {
			fmt.Fprintf(stderr, "撤销失败：%v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "已撤销 %d 台设备授权（关联事件流已立即断开）。\n", n)
		return 0

	default:
		fmt.Fprintf(stderr, "未知 device 子命令：%s\n", sub)
		return 2
	}
}

func cmdStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socketFlag := fs.String("socket", envString("ORVIX_SOCKET", ""), "管理套接字路径")
	dataDirFlag := fs.String("data-dir", envString("ORVIX_DATA_DIR", ""), "数据目录")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	sock, err := resolveAdminSocketFlag(*socketFlag, *dataDirFlag)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	st, err := newAdminClient(sock).Status(context.Background())
	if err != nil {
		fmt.Fprintf(stderr, "服务未运行或不可达：%v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "状态: 运行中 (PID=%d)\n来源: %s -> 127.0.0.1:%d\n项目: %s (%s)\n写入权限: %v (sandbox=%s)\n已授权设备: %d\n会话数: %d（运行中 %d）\n",
		st.PID, st.Origin, st.Port, st.ProjectName, st.ProjectID, st.CanWrite, st.CodexSandbox, st.Auth.DeviceCount, st.Stats.SessionCount, st.Stats.RunningCount)
	return 0
}

func cmdDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg serverConfig
	bindServerFlags(fs, &cfg)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	checks := runDoctorChecks(cfg)
	for _, c := range checks {
		fmt.Fprintf(stdout, "[%-4s] %s: %s\n", c.Status, c.Name, c.Detail)
	}
	if doctorHasFailures(checks) {
		return 1
	}
	return 0
}
