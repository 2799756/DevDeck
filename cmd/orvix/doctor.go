package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "OK", "WARN", "FAIL"
	Detail string `json:"detail"`
}

func runDoctorChecks(cfg serverConfig) []doctorCheck {
	var checks []doctorCheck
	add := func(name, status, detail string) {
		checks = append(checks, doctorCheck{Name: name, Status: status, Detail: detail})
	}

	// 1. Origin check.
	if cfg.Origin == "" {
		add("HTTPS 来源", "FAIL", "未配置 --origin 或 ORVIX_ORIGIN（需要完整 https://host）")
	} else if origin, _, err := normalizeOrigin(cfg.Origin); err != nil {
		add("HTTPS 来源", "FAIL", err.Error())
	} else {
		add("HTTPS 来源", "OK", origin)
	}

	// 2. Port check (loopback only).
	port := cfg.Port
	if port == 0 {
		port = defaultPort
	}
	if port < 1 || port > 65535 {
		add("回环端口", "FAIL", fmt.Sprintf("无效端口：%d", port))
	} else {
		addr := "127.0.0.1:" + strconv.Itoa(port)
		ln, err := net.Listen("tcp4", addr)
		if err != nil {
			if isAddrInUse(err) {
				add("回环端口", "WARN", addr+" 已被占用（如服务正在运行属正常）")
			} else {
				add("回环端口", "WARN", fmt.Sprintf("%s 检查失败：%v", addr, err))
			}
		} else {
			_ = ln.Close()
			add("回环端口", "OK", addr+" 可绑定（仅回环）")
		}
	}

	// 3. Directories & permissions.
	if cfg.ConfigDir == "" {
		if d, err := defaultConfigDir(); err == nil {
			cfg.ConfigDir = d
		}
	}
	if cfg.DataDir == "" {
		if d, err := defaultDataDir(); err == nil {
			cfg.DataDir = d
		}
	}
	if err := checkNoWindowsEncryptedFiles(cfg.ConfigDir, cfg.DataDir); err != nil {
		add("数据隔离", "FAIL", err.Error())
	} else {
		add("数据隔离", "OK", "未发现 Windows DPAPI 加密文件")
	}

	for _, item := range []struct{ label, path string }{
		{"配置目录", cfg.ConfigDir},
		{"数据目录", cfg.DataDir},
	} {
		if item.path == "" {
			add(item.label, "FAIL", "无法确定目录路径")
			continue
		}
		if _, err := os.Lstat(item.path); os.IsNotExist(err) {
			add(item.label, "OK", "尚未创建，启动时将以 0700 权限创建")
		} else if err := checkPrivateDirPermissions(item.path); err != nil {
			add(item.label, "FAIL", err.Error())
		} else {
			add(item.label, "OK", "权限校验通过（0700）")
		}
	}

	// 4. Single authorized project directory.
	projDir := cfg.ProjectDir
	if projDir == "" && cfg.ConfigDir != "" {
		if b, ok, err := loadProjectBinding(cfg.ConfigDir); err == nil && ok {
			projDir = b.Dir
		}
	}
	var resolvedProjectDir string
	if projDir == "" {
		add("授权项目", "FAIL", "未配置单一授权项目（使用 orvix project set --dir <目录>）")
	} else if proj, err := resolveProjectDir(projDir, cfg.ProjectID, cfg.ProjectName); err != nil {
		add("授权项目", "FAIL", err.Error())
	} else {
		resolvedProjectDir = proj.Dir
		add("授权项目", "OK", fmt.Sprintf("%s（ID=%s）", proj.Name, proj.ID))
	}

	// 5. Static mobile assets directory.
	if cfg.AssetsDir == "" {
		add("手机静态资源", "FAIL", "未指定 --assets-dir 或 ORVIX_ASSETS_DIR（指向 workbench/assets）")
	} else if root, err := os.OpenRoot(cfg.AssetsDir); err != nil {
		add("手机静态资源", "FAIL", fmt.Sprintf("目录不可访问：%v", err))
	} else {
		defer root.Close()
		var missingReq, presentOpt []string
		for _, reqFile := range []string{"mobile.html", "mobile.js", "mobile.css"} {
			f, fErr := root.Open(reqFile)
			if fErr != nil {
				missingReq = append(missingReq, reqFile)
				continue
			}
			info, sErr := f.Stat()
			_ = f.Close()
			if sErr != nil || !info.Mode().IsRegular() {
				missingReq = append(missingReq, reqFile)
			}
		}
		for _, optFile := range []string{"manifest.webmanifest", "mobile-icon.png", "mobile-sw.js"} {
			if f, fErr := root.Open(optFile); fErr == nil {
				if info, sErr := f.Stat(); sErr == nil && info.Mode().IsRegular() {
					presentOpt = append(presentOpt, optFile)
				}
				_ = f.Close()
			}
		}
		if len(missingReq) > 0 {
			add("手机静态资源", "FAIL", "缺少必要文件："+strings.Join(missingReq, ", "))
		} else {
			detail := "核心文件齐全（mobile.html/js/css）"
			if len(presentOpt) > 0 {
				detail += "，可选 PWA 文件：" + strings.Join(presentOpt, ", ")
			}
			add("手机静态资源", "OK", detail)
		}
	}

	// 6. Codex CLI presence (never runs any model or outputs secrets).
	sandbox, sErr := validateSandboxMode(cfg.CodexSandbox)
	if sErr != nil {
		add("Codex 执行策略", "FAIL", sErr.Error())
	} else {
		if !cfg.CanWrite {
			sandbox = "read-only"
		}
		add("Codex 执行策略", "OK", fmt.Sprintf("canWrite=%v sandbox=%s approvalPolicy=never", cfg.CanWrite, sandbox))
	}
	codexBin := cfg.CodexBin
	if codexBin == "" {
		codexBin = "codex"
	}
	if resolvedBin, err := resolveCodexBinary(codexBin, resolvedProjectDir); err != nil {
		status := "WARN"
		if cfg.CanWrite {
			status = "FAIL"
		}
		add("Codex CLI", status, err.Error())
	} else {
		add("Codex CLI", "OK", "已定位可执行文件（"+filepath.Base(resolvedBin)+"，不在项目目录内）")
	}

	// 7. Admin socket / live daemon health.
	sockPath := cfg.SocketPath
	if sockPath == "" && cfg.DataDir != "" {
		sockPath = defaultSocketPath(cfg.DataDir)
	}
	if sockPath != "" {
		client := newAdminClient(sockPath)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := client.Health(ctx)
		cancel()
		if err == nil {
			add("守护进程状态", "OK", "本机管理 Unix 套接字在线")
		} else {
			add("守护进程状态", "OK", "未检测到运行中的实例")
		}
	}

	// 8. Runtime environment info.
	add("运行环境", "OK", fmt.Sprintf("%s/%s systemd=%v", runtime.GOOS, runtime.GOARCH, os.Getenv("INVOCATION_ID") != ""))
	return checks
}

func doctorHasFailures(checks []doctorCheck) bool {
	for _, c := range checks {
		if c.Status == "FAIL" {
			return true
		}
	}
	return false
}
