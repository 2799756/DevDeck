package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type adminServer struct {
	socketPath string
	cfg        serverConfig
	project    verifiedProject
	auth       *authManager
	engine     *workspaceEngine
	audit      *auditLogger
	startedAt  time.Time
	listener   net.Listener
	httpSrv    *http.Server
}

type adminStatusResponse struct {
	OK           bool        `json:"ok"`
	PID          int         `json:"pid"`
	StartedAt    time.Time   `json:"startedAt"`
	Origin       string      `json:"origin"`
	Host         string      `json:"host"`
	Port         int         `json:"port"`
	ProjectID    string      `json:"projectId"`
	ProjectName  string      `json:"projectName"`
	ProjectDir   string      `json:"projectDir"`
	CanWrite     bool        `json:"canWrite"`
	CodexSandbox string      `json:"codexSandbox"`
	Auth         authStatus  `json:"auth"`
	Stats        engineStats `json:"stats"`
}

type adminInviteResponse struct {
	Invite    string    `json:"invite"`
	URL       string    `json:"url"`
	CanWrite  bool      `json:"canWrite"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func startAdminServer(socketPath string, cfg serverConfig, project verifiedProject, auth *authManager, engine *workspaceEngine, audit *auditLogger) (*adminServer, error) {
	if strings.TrimSpace(socketPath) == "" || !filepath.IsAbs(socketPath) {
		return nil, errors.New("管理套接字路径必须为绝对路径")
	}
	dir := filepath.Dir(socketPath)
	if err := ensurePrivateDir(dir); err != nil {
		return nil, fmt.Errorf("准备管理套接字目录失败：%w", err)
	}
	if info, err := os.Lstat(socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("管理套接字路径已存在且不是套接字文件：%s", socketPath)
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, fmt.Errorf("清理旧管理套接字失败：%w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("监听本机管理 Unix 套接字失败：%w", err)
	}
	if err := chmodPrivateSocket(socketPath); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("设置管理套接字权限 0600 失败：%w", err)
	}

	a := &adminServer{
		socketPath: socketPath,
		cfg:        cfg,
		project:    project,
		auth:       auth,
		engine:     engine,
		audit:      audit,
		startedAt:  time.Now().UTC(),
		listener:   ln,
	}
	a.httpSrv = &http.Server{
		Handler:           a,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		MaxHeaderBytes:    8192,
	}
	go func() {
		_ = a.httpSrv.Serve(ln)
	}()
	return a, nil
}

func (a *adminServer) Close(ctx context.Context) {
	if a == nil {
		return
	}
	if a.httpSrv != nil {
		_ = a.httpSrv.Shutdown(ctx)
	}
	if a.listener != nil {
		_ = a.listener.Close()
	}
	if a.socketPath != "" {
		_ = os.Remove(a.socketPath)
	}
}

func (a *adminServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/health":
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pid": os.Getpid()})

	case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/status":
		writeJSON(w, http.StatusOK, adminStatusResponse{
			OK:           true,
			PID:          os.Getpid(),
			StartedAt:    a.startedAt,
			Origin:       a.cfg.Origin,
			Host:         a.cfg.Host,
			Port:         a.cfg.Port,
			ProjectID:    a.project.ID,
			ProjectName:  a.project.Name,
			ProjectDir:   a.project.Dir,
			CanWrite:     a.cfg.CanWrite,
			CodexSandbox: a.cfg.CodexSandbox,
			Auth:         a.auth.Status(),
			Stats:        a.engine.Stats(),
		})

	case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/device/status":
		writeJSON(w, http.StatusOK, a.auth.Status())

	case r.Method == http.MethodPost && r.URL.Path == "/admin/v1/device/invite":
		var req struct {
			CanWrite *bool `json:"canWrite"`
		}
		if err := decodeStrictJSON(w, r.Body, 1024, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "请求格式无效")
			return
		}
		if err := a.engine.VerifyProject(); err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		allowWrite := a.cfg.CanWrite
		if req.CanWrite != nil {
			allowWrite = *req.CanWrite && a.cfg.CanWrite
		}
		token, exp, err := a.auth.CreateInvite(allowWrite)
		if err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		a.audit.Log("", a.project.Name, "invite", "", "created", "")
		writeJSON(w, http.StatusOK, adminInviteResponse{
			Invite:    token,
			URL:       a.cfg.Origin + "/#invite=" + token,
			CanWrite:  allowWrite,
			ExpiresAt: exp.UTC(),
		})

	case r.Method == http.MethodPost && r.URL.Path == "/admin/v1/device/approve":
		var req struct {
			Code string `json:"code"`
		}
		if err := decodeStrictJSON(w, r.Body, 1024, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "请求格式无效")
			return
		}
		if err := a.engine.VerifyProject(); err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		dev, err := a.auth.Approve(strings.TrimSpace(req.Code))
		if err != nil {
			a.audit.Log("", a.project.Name, "approve", "", "rejected", "")
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		a.audit.Log(dev.ID, a.project.Name, "approve", dev.ID, "ok", "")
		writeJSON(w, http.StatusOK, dev)

	case r.Method == http.MethodPost && r.URL.Path == "/admin/v1/device/revoke":
		var req struct {
			ID string `json:"id"`
		}
		if err := decodeStrictJSON(w, r.Body, 1024, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "请求格式无效")
			return
		}
		count, err := a.auth.Revoke(strings.TrimSpace(req.ID))
		if err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		a.audit.Log("", a.project.Name, "revoke", req.ID, "ok", "")
		writeJSON(w, http.StatusOK, map[string]int{"revoked": count})

	default:
		writeJSONError(w, http.StatusNotFound, "未知管理路径")
	}
}

type adminClient struct {
	socketPath string
	httpClient *http.Client
}

func newAdminClient(socketPath string) *adminClient {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}
	return &adminClient{
		socketPath: socketPath,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   10 * time.Second,
		},
	}
}

func (c *adminClient) do(ctx context.Context, method, path string, body any, dst any) error {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://orvix.local"+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("连接本机管理套接字失败（请确认 orvix serve 正在运行）：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errResp struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errResp) == nil && errResp.Error != "" {
			return errors.New(errResp.Error)
		}
		return fmt.Errorf("管理接口返回错误（HTTP %d）", resp.StatusCode)
	}
	if dst != nil {
		return json.Unmarshal(raw, dst)
	}
	return nil
}

func (c *adminClient) Health(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/admin/v1/health", nil, nil)
}

func (c *adminClient) Status(ctx context.Context) (adminStatusResponse, error) {
	var out adminStatusResponse
	err := c.do(ctx, http.MethodGet, "/admin/v1/status", nil, &out)
	return out, err
}

func (c *adminClient) DeviceStatus(ctx context.Context) (authStatus, error) {
	var out authStatus
	err := c.do(ctx, http.MethodGet, "/admin/v1/device/status", nil, &out)
	return out, err
}

func (c *adminClient) Invite(ctx context.Context, canWrite *bool) (adminInviteResponse, error) {
	var out adminInviteResponse
	err := c.do(ctx, http.MethodPost, "/admin/v1/device/invite", map[string]any{"canWrite": canWrite}, &out)
	return out, err
}

func (c *adminClient) Approve(ctx context.Context, code string) (deviceSummary, error) {
	var out deviceSummary
	err := c.do(ctx, http.MethodPost, "/admin/v1/device/approve", map[string]string{"code": code}, &out)
	return out, err
}

func (c *adminClient) Revoke(ctx context.Context, id string) (int, error) {
	var out struct {
		Revoked int `json:"revoked"`
	}
	err := c.do(ctx, http.MethodPost, "/admin/v1/device/revoke", map[string]string{"id": id}, &out)
	return out.Revoked, err
}
