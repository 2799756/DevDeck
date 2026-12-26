package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	remoteCookie     = "__Host-orvix-remote"
	remoteInviteTTL  = 2 * time.Minute
	remoteSessionTTL = 30 * 24 * time.Hour
)

// 只有本机管理接口可以创建监听器。每次恢复时复核项目路径并重新分配访问上下文。
type remoteServer struct {
	mu      sync.Mutex
	current *remoteEndpoint
	closed  bool
}

type remoteGrants struct {
	Approve  bool     `json:"approve"`
	Execute  bool     `json:"execute"`
	Write    bool     `json:"write"`
	Respond  bool     `json:"respond"`
	Changes  bool     `json:"changes"`
	Services []string `json:"services"`
	Logs     bool     `json:"logs"`
}

type remoteEndpoint struct {
	projects                          []remoteScope
	mode, fingerprint                 string
	remember, ownsProxy               bool
	tlsPair                           remoteTLS
	syncer                            remoteSync
	stopPush                          context.CancelFunc
	grants                            remoteGrants
	push                              remotePush
	pushEnabled                       bool
	commands                          int
	window                            time.Time
	d                                 *dashboard
	server                            *http.Server
	origin, host, project, dir, name  string
	port                              int
	mu                                sync.Mutex
	closed                            bool
	invitation, device, pendingDevice [32]byte
	pin                               string
	pendingUntil                      time.Time
	code, csrf                        string
	until                             time.Time
	access                            context.Context
	cancel                            context.CancelFunc
	attempts, streams                 int
	reset                             time.Time
}

func remoteToken() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func remoteMatches(value string, digest [32]byte) bool {
	got := sha256.Sum256([]byte(value))
	return value != "" && subtle.ConstantTimeCompare(got[:], digest[:]) == 1
}

// 邀请与现有设备独立计时。新窗口通过桌面核对之前，不中断原设备。
func (e *remoteEndpoint) clearPendingLocked() {
	e.invitation, e.pendingDevice = [32]byte{}, [32]byte{}
	e.code, e.pin, e.pendingUntil = "", "", time.Time{}
}

func (e *remoteEndpoint) revokeLocked() error {
	var failure error
	if e.access != nil && !e.closed {
		if err := e.forgetLocked(); err != nil {
			failure = fmt.Errorf("手机访问已断开，但无法清除重启授权：%w", err)
			warn(failure)
		}
	}
	if e.cancel != nil {
		e.cancel()
	}
	e.stopNotificationsLocked()
	e.pushEnabled = false
	e.access, e.cancel = nil, nil
	e.clearPendingLocked()
	e.device, e.csrf, e.until = [32]byte{}, "", time.Time{}
	return failure
}

func (e *remoteEndpoint) expireLocked() {
	if !e.pendingUntil.IsZero() && !time.Now().Before(e.pendingUntil) {
		e.clearPendingLocked()
	}
	if !e.until.IsZero() && !time.Now().Before(e.until) {
		e.revokeLocked()
	}
}

func (s *remoteServer) stopLocked() {
	if e := s.current; e != nil {
		e.mu.Lock()
		e.closed = true
		e.revokeLocked()
		e.mu.Unlock()
		e.server.Close()
		e.releaseProxy()
		s.current = nil
	}
}

func (s *remoteServer) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.stopLocked()
}

func remoteProject(d *dashboard, project string) (string, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.latest.State.remoteProject(project)
}

func (state *workspaceState) remoteProject(project string) (string, string) {
	for _, p := range state.Projects {
		if p.ID == project && project != "" {
			return state.dirs[project], p.Name
		}
	}
	return "", ""
}

func (s *remoteServer) startLocked(d *dashboard, origin, project string, port int) error {
	return s.listenLocked(d, remoteSetup{Origin: origin, Project: project, Port: port}, remoteTLS{})
}
func (s *remoteServer) listenLocked(d *dashboard, q remoteSetup, pair remoteTLS) error {
	origin, project, port := q.Origin, q.Project, q.Port
	if s.closed {
		return errors.New("工作台正在退出")
	}
	if s.current != nil {
		return errors.New("请先关闭正在运行的远程服务")
	}
	origin = strings.TrimSuffix(strings.TrimSpace(origin), "/")
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host || strings.Contains(u.Host, "%") {
		return errors.New("请填写完整的 HTTPS 来源，不含路径或凭据")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return errors.New("HTTPS 端口无效")
		}
		if n == 443 {
			u.Host = strings.TrimSuffix(u.Host, ":"+p)
		}
	}
	if port == 0 {
		port = 17836
	}
	if port < 1 || port > 65535 {
		return errors.New("监听端口无效")
	}
	dir, name := remoteProject(d, project)
	if dir == "" {
		return errors.New("请选择有效项目")
	}
	host := strings.ToLower(u.Host)
	if q.Mode == "" {
		q.Mode = "manual"
	}
	e := &remoteEndpoint{d: d, origin: "https://" + host, host: host, port: port, project: project, dir: dir, name: name, mode: q.Mode, remember: q.Remember, grants: q.Grants, tlsPair: pair}
	seen := map[string]bool{}
	for _, id := range append([]string{project}, q.Projects...) {
		if seen[id] {
			continue
		}
		root, label := remoteProject(d, id)
		if root == "" || id == standaloneChat {
			return errors.New("请选择有效的授权项目")
		}
		e.projects = append(e.projects, remoteScope{id, truncateRunes(remoteText(label), 64), root})
		seen[id] = true
	}
	bind := "127.0.0.1"
	var cfg *tls.Config
	if e.mode != "manual" {
		ok := false
		for _, route := range remoteRoutes(port) {
			if route.Mode == e.mode && route.Origin == e.origin {
				ok = true
				break
			}
		}
		if !ok {
			return errors.New("所选网络已失效，请重新检测")
		}
		if e.mode == "lan" {
			bind = u.Hostname()
			cfg, e.fingerprint, err = e.tlsPair.config(net.ParseIP(bind))
			if err != nil {
				return err
			}
		}
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort(bind, strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("远程服务监听失败：%w", err)
	}
	if cfg != nil {
		ln = tls.NewListener(ln, cfg)
	}
	if e.mode == "tailscale" {
		if err = e.setupProxy(); err != nil {
			ln.Close()
			return err
		}
	}
	e.server = &http.Server{Handler: e, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 45 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	s.current = e
	go func() {
		if err := e.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.mu.Lock()
			if s.current == e {
				s.stopLocked()
			}
			s.mu.Unlock()
			warn(fmt.Errorf("远程服务已停止：%w", err))
		}
	}()
	return nil
}

// manage 仅挂载于已通过桌面身份验证的本地 POST 路由。
func (s *remoteServer) manage(d *dashboard, r *http.Request) (any, error) {
	var q struct {
		Action, Code string
		remoteSetup
	}
	if r.Method != http.MethodPost || decodeBody(r, &q) != nil {
		return nil, errors.New("远程管理请求无效")
	}
	if q.Action == "discover" {
		if q.Port == 0 {
			q.Port = 17836
		}
		if q.Port < 1 || q.Port > 65535 || q.Port == 443 {
			return nil, errors.New("请选择有效的非 443 端口")
		}
		return object{"routes": remoteRoutes(q.Port)}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch q.Action {
	case "stop":
		s.stopLocked()
		if file := d.deviceFile(); file != "" {
			if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
	case "services":
		dir, _ := remoteProject(d, q.Project)
		if dir == "" {
			return nil, errors.New("请先选择一个项目")
		}
		return d.remoteServices(q.Project, dir, nil)
	case "start":
		if !q.Grants.Execute {
			q.Grants.Write = false
		}
		if len(q.Grants.Services) > 0 {
			dir, _ := remoteProject(d, q.Project)
			list, err := d.remoteServices(q.Project, dir, q.Grants.Services)
			if err != nil || len(list) != len(q.Grants.Services) {
				return nil, errors.New("服务配置已改变，请重新选择")
			}
		}
		if err := s.listenLocked(d, q.remoteSetup, remoteTLS{}); err != nil {
			return nil, err
		}
		if file := d.deviceFile(); file != "" {
			if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
				s.stopLocked()
				return nil, err
			}
		}
		q.Action = "invite"
	case "status", "invite", "transfer", "cancel", "approve", "revoke":
	default:
		return nil, errors.New("未知远程管理操作")
	}
	e := s.current
	if e == nil {
		if q.Action != "status" && q.Action != "stop" {
			return nil, errors.New("远程服务未启动")
		}
		return object{"enabled": false, "paired": false, "origin": "", "project": "", "port": 17836, "code": "", "invite": ""}, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.expireLocked()
	if !e.validProjects() {
		e.revokeLocked()
		if q.Action == "invite" || q.Action == "transfer" || q.Action == "approve" {
			return nil, errors.New("项目已改变，请重新启动远程服务")
		}
	}
	var invite string
	switch q.Action {
	case "invite", "transfer":
		if e.access != nil && q.Action == "invite" {
			return nil, errors.New("请使用主屏幕配对切换授权")
		}
		if e.access == nil && q.Action == "transfer" {
			return nil, errors.New("原授权已失效，请生成新邀请")
		}
		n, err := rand.Int(rand.Reader, big.NewInt(100000000))
		if err != nil {
			return nil, err
		}
		e.clearPendingLocked()
		e.pin = fmt.Sprintf("%08d", n)
		if q.Action == "invite" {
			invite = remoteToken()
			e.invitation = sha256.Sum256([]byte(invite))
		}
		e.pendingUntil = time.Now().Add(remoteInviteTTL)
	case "cancel":
		e.clearPendingLocked()
	case "approve":
		if e.code == "" || e.code != q.Code {
			return nil, errors.New("配对码无效或已过期")
		}
		next := e.pendingDevice
		if err := e.revokeLocked(); err != nil {
			return nil, err
		}
		e.device, e.csrf = next, remoteToken()
		e.until = time.Now().Add(remoteSessionTTL)
		e.access, e.cancel = context.WithDeadline(context.Background(), e.until)
		if err := e.saveLocked(); err != nil {
			e.revokeLocked()
			return nil, fmt.Errorf("无法记住此设备：%w", err)
		}
	case "revoke":
		if err := e.revokeLocked(); err != nil {
			return nil, err
		}
	}
	return object{"mode": e.mode, "projects": e.projectIDs(), "remember": e.remember, "fingerprint": e.fingerprint, "grants": e.grants, "enabled": true, "origin": e.origin, "project": e.project, "port": e.port, "paired": e.access != nil, "invite": invite, "pin": e.pin, "code": e.code}, nil
}

func (e *remoteEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; connect-src 'self'; manifest-src 'self'; worker-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	origins := r.Header.Values("Origin")
	proto := r.Header.Values("X-Forwarded-Proto")
	if len(proto) > 1 || len(proto) == 1 && !strings.EqualFold(proto[0], "https") || r.Host != e.host || len(origins) > 1 || len(origins) == 1 && origins[0] != e.origin || r.Method == http.MethodPost && len(origins) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && (path == "/" || path == "/mobile.js" || path == "/mobile.css" || path == "/mobile-sw.js" || path == "/mobile-icon.png" || path == "/manifest.webmanifest"):
		remoteAssets(w, r)
		return
	case r.Method == http.MethodPost && (path == "/remote/v1/pair" || path == "/remote/v1/logout" || path == "/remote/v1/commands" || path == "/remote/v1/push" || path == "/remote/v1/unsubscribe"):
		typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || typ != "application/json" {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
	case r.Method == http.MethodGet && (path == "/remote/v1/bootstrap" || path == "/remote/v1/events" || path == "/remote/v1/changes" || path == "/remote/v1/services" || path == "/remote/v1/service-log" || path == "/remote/v1/history" || strings.HasPrefix(path, "/remote/v1/operations/")):
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	h.Set("Content-Type", "application/json; charset=utf-8")
	if path == "/remote/v1/pair" {
		e.pair(w, r)
		return
	}
	cookie, err := r.Cookie(remoteCookie)
	e.mu.Lock()
	e.expireLocked()
	if !e.validProjects() {
		e.revokeLocked()
	}
	if err != nil || e.access == nil || !remoteMatches(cookie.Value, e.device) {
		if path == "/remote/v1/bootstrap" {
			w.Header().Set("X-Orvix-Pairing", "pin")
			if err == nil && e.code != "" && remoteMatches(cookie.Value, e.pendingDevice) {
				w.Header().Set("X-Orvix-Verify", e.code)
			}
		}
		e.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method == "POST" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(e.csrf)) != 1 {
		e.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	scope := e.scopes()[0]
	if id := r.URL.Query().Get("project"); id != "" {
		for _, p := range e.scopes() {
			if p.ID == id {
				scope = p
				break
			}
		}
		if scope.ID != id {
			e.mu.Unlock()
			w.WriteHeader(403)
			return
		}
	}
	grants := e.grants
	if scope.ID != e.project {
		grants.Services = nil
		grants.Logs = false
	}
	switch path {
	case "/remote/v1/bootstrap":
		key, _ := e.push.publicKey()
		e.push.mu.Lock()
		subscribed := e.push.sub != nil
		e.push.mu.Unlock()
		if !subscribed && e.pushEnabled {
			e.stopNotificationsLocked()
			e.pushEnabled = false
		}
		data := object{
			"projects": e.scopes(), "projectId": scope.ID, "project": scope.Name,
			"approve": grants.Approve, "canWrite": grants.Execute, "images": grants.Execute, "allowWrite": grants.Write,
			"respond": grants.Respond, "changes": grants.Changes, "services": len(grants.Services) > 0,
			"logs": grants.Logs && len(grants.Services) > 0, "pushKey": key, "subscribed": e.pushEnabled,
			"host": e.host, "csrf": e.csrf,
		}
		e.mu.Unlock()
		if grants.Execute {
			e.d.mu.Lock()
			packet := e.d.latest
			e.d.mu.Unlock()
			data["catalog"] = packet.remoteModels(scope.ID)
		}
		_ = json.NewEncoder(w).Encode(data)
	case "/remote/v1/logout":
		err := e.revokeLocked()
		e.mu.Unlock()
		if err != nil {
			remoteFailure(w, 500, "请在电脑上清除配对授权")
			return
		}
		setRemoteCookie(w, "", -1)
		_ = json.NewEncoder(w).Encode(object{"ok": true})
	case "/remote/v1/events":
		if e.streams >= 3 {
			e.mu.Unlock()
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		e.streams++
		// 撤权同步取消全部关联事件流，客户端自行断开时也释放观察资源。
		ctx, cancel := context.WithCancel(e.access)
		off := context.AfterFunc(r.Context(), cancel)
		e.mu.Unlock()
		defer func() {
			off()
			cancel()
			e.mu.Lock()
			e.streams--
			e.mu.Unlock()
		}()
		e.d.remoteEvents(w, r.WithContext(ctx), scope.ID, scope.Dir, grants, &e.syncer)
	default:
		if time.Now().After(e.window) {
			e.window = time.Now().Add(time.Minute)
			e.commands = 0
		}
		e.commands++
		if e.commands > 90 {
			e.mu.Unlock()
			w.WriteHeader(429)
			return
		}
		ctx, device := e.access, e.device
		e.mu.Unlock()
		e.handleRemote(w, r, ctx, device, scope, grants)
	}
}

func setRemoteCookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: remoteCookie, Value: value, Path: "/", MaxAge: age, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (e *remoteEndpoint) pair(w http.ResponseWriter, r *http.Request) {
	var q struct{ Invite string }
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	e.expireLocked()
	if !now.Before(e.reset) {
		e.reset, e.attempts = now.Add(time.Minute), 0
	}
	e.attempts++
	if e.attempts > 10 {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	validPIN := e.pin != "" && subtle.ConstantTimeCompare([]byte(q.Invite), []byte(e.pin)) == 1
	if e.closed || (!validPIN && !remoteMatches(q.Invite, e.invitation)) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if cookie, err := r.Cookie(remoteCookie); err == nil && remoteMatches(cookie.Value, e.device) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	token := remoteToken()
	e.invitation = [32]byte{}
	e.pin = ""
	e.pendingDevice = sha256.Sum256([]byte(token))
	e.code = fmt.Sprintf("%06d", n)
	setRemoteCookie(w, token, int(remoteSessionTTL/time.Second))
	_ = json.NewEncoder(w).Encode(object{"code": e.code})
}
