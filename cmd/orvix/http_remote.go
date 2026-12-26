package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxAssetBytes       = 8 << 20
	maxPairBodyBytes    = 1024
	maxCommandBodyBytes = 256 << 10
	sseWriteTimeout     = 10 * time.Second
)

type assetSpec struct {
	file string
	mime string
}

// Strict static file allowlist for mobile web assets only (pointing at workbench/assets).
var mobileAssetsAllowlist = map[string]assetSpec{
	"/":                     {file: "mobile.html", mime: "text/html; charset=utf-8"},
	"/mobile.html":          {file: "mobile.html", mime: "text/html; charset=utf-8"},
	"/mobile.js":            {file: "mobile.js", mime: "text/javascript; charset=utf-8"},
	"/mobile.css":           {file: "mobile.css", mime: "text/css; charset=utf-8"},
	"/manifest.webmanifest": {file: "manifest.webmanifest", mime: "application/manifest+json; charset=utf-8"},
	"/mobile-icon.png":      {file: "mobile-icon.png", mime: "image/png"},
	"/mobile-sw.js":         {file: "mobile-sw.js", mime: "text/javascript; charset=utf-8"},
}

type remoteHTTPServer struct {
	cfg        serverConfig
	engine     *workspaceEngine
	auth       *authManager
	audit      *auditLogger
	assetsRoot *os.Root

	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc

	streamsMu sync.Mutex
	streams   int
}

func newRemoteHTTPServer(cfg serverConfig, engine *workspaceEngine, auth *authManager, audit *auditLogger) (*remoteHTTPServer, error) {
	root, err := os.OpenRoot(cfg.AssetsDir)
	if err != nil {
		return nil, fmt.Errorf("打开静态资源目录失败：%w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &remoteHTTPServer{
		cfg:            cfg,
		engine:         engine,
		auth:           auth,
		audit:          audit,
		assetsRoot:     root,
		shutdownCtx:    ctx,
		shutdownCancel: cancel,
	}, nil
}

func (s *remoteHTTPServer) Close() {
	s.shutdownCancel()
	if s.assetsRoot != nil {
		_ = s.assetsRoot.Close()
	}
}

func (s *remoteHTTPServer) listenLoopback() (net.Listener, error) {
	addr := "127.0.0.1:" + strconv.Itoa(s.cfg.Port)
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return nil, fmt.Errorf("远程服务仅绑定回环地址 %s，监听失败：%w", addr, err)
	}
	return ln, nil
}

func (s *remoteHTTPServer) newHTTPServer() *http.Server {
	return &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16384,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func setRemoteCookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{
		Name:     remoteCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   age,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func isJSONContentType(r *http.Request) bool {
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && typ == "application/json"
}

func decodeStrictJSON(w http.ResponseWriter, body io.ReadCloser, limit int64, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

func (s *remoteHTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; manifest-src 'self'; worker-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")

	// Validate Host, Origin, and optional X-Forwarded-Proto against configured HTTPS reverse proxy origin.
	origins := r.Header.Values("Origin")
	invalidOrigin := r.Host != s.cfg.Host || len(origins) > 1 || (len(origins) == 1 && origins[0] != s.cfg.Origin) || (r.Method == http.MethodPost && len(origins) != 1)
	protos := r.Header.Values("X-Forwarded-Proto")
	invalidProto := len(protos) > 1 || (len(protos) == 1 && !strings.EqualFold(strings.TrimSpace(protos[0]), "https"))
	if invalidOrigin || invalidProto {
		if r.URL.Path == "/remote/v1/commands" || strings.HasPrefix(r.URL.Path, "/remote/v1/operations/") {
			writeJSONError(w, http.StatusForbidden, "请求来源或协议校验失败")
		} else {
			w.WriteHeader(http.StatusForbidden)
		}
		return
	}

	path := r.URL.Path
	if r.Method == http.MethodGet {
		if spec, ok := mobileAssetsAllowlist[path]; ok {
			s.serveMobileAsset(w, spec)
			return
		}
	}

	switch {
	case r.Method == http.MethodPost && path == "/remote/v1/pair":
		if !isJSONContentType(r) {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		s.handlePair(w, r)
		return

	case r.Method == http.MethodGet && path == "/remote/v1/bootstrap":
		dev, ok := s.authenticate(w, r, false)
		if !ok {
			return
		}
		var catalog any
		if dev.CanWrite {
			catalog = s.cfg.modelCatalog()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"catalog":    catalog,
			"host":       s.cfg.Host,
			"project":    truncateRunes(remoteText(s.cfg.ProjectName), 64),
			"csrf":       dev.CSRF,
			"canWrite":   dev.CanWrite,
			"allowWrite": dev.CanWrite && s.cfg.CodexSandbox == "workspace-write",
		})
		return

	case r.Method == http.MethodPost && path == "/remote/v1/logout":
		if !isJSONContentType(r) {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		dev, ok := s.authenticate(w, r, false)
		if !ok {
			return
		}
		if !s.auth.VerifyCSRF(dev.CSRF, r.Header.Get("X-CSRF-Token")) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var empty struct{}
		if err := decodeStrictJSON(w, r.Body, maxPairBodyBytes, &empty); err != nil && !errors.Is(err, io.EOF) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = s.auth.Revoke(dev.ID)
		s.audit.Log(dev.ID, s.cfg.ProjectName, "logout", dev.ID, "ok", "")
		setRemoteCookie(w, "", -1)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return

	case r.Method == http.MethodGet && path == "/remote/v1/events":
		dev, ok := s.authenticate(w, r, false)
		if !ok {
			return
		}
		s.handleEvents(w, r, dev)
		return

	case r.Method == http.MethodGet && path == "/remote/v1/history":
		dev, ok := s.authenticate(w, r, true)
		if !ok {
			return
		}
		q := r.URL.Query()
		before, _ := strconv.Atoi(q.Get("before"))
		page, ok := s.engine.history(q.Get("id"), q.Get("key"), before)
		if !ok || dev.Ctx.Err() != nil {
			writeJSONError(w, 409, "会话已变化或不可访问")
			return
		}
		writeJSON(w, 200, page)
	case r.Method == http.MethodPost && path == "/remote/v1/commands":
		if !isJSONContentType(r) {
			writeJSONError(w, http.StatusUnsupportedMediaType, "仅支持 application/json")
			return
		}
		dev, ok := s.authenticate(w, r, true)
		if !ok {
			return
		}
		if !s.auth.VerifyCSRF(dev.CSRF, r.Header.Get("X-CSRF-Token")) {
			writeJSONError(w, http.StatusForbidden, "CSRF 校验失败")
			return
		}
		var req commandRequest
		if decodeStrictJSON(w, r.Body, maxCommandBodyBytes, &req) != nil {
			writeJSONError(w, http.StatusBadRequest, "命令请求格式无效")
			return
		}
		sid, status, errMsg := s.engine.ExecuteCommand(dev, req)
		if status != http.StatusOK {
			writeJSONError(w, status, errMsg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"id": sid})
		return

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/remote/v1/operations/"):
		reqID := strings.TrimPrefix(path, "/remote/v1/operations/")
		if reqID == "" || strings.Contains(reqID, "/") {
			writeJSONError(w, http.StatusNotFound, "路径不存在")
			return
		}
		dev, ok := s.authenticate(w, r, true)
		if !ok {
			return
		}
		if !validRequestID(reqID) {
			writeJSONError(w, http.StatusBadRequest, "无效的 requestId")
			return
		}
		op, found := s.engine.GetOperation(dev.ID, reqID)
		if !found {
			writeJSONError(w, http.StatusNotFound, "操作不存在或已过期")
			return
		}
		writeJSON(w, http.StatusOK, op)
		return

	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
}

func (s *remoteHTTPServer) serveMobileAsset(w http.ResponseWriter, spec assetSpec) {
	if s.assetsRoot == nil {
		http.NotFound(w, nil)
		return
	}
	f, err := s.assetsRoot.Open(spec.file)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxAssetBytes {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", spec.mime)
	_, _ = io.Copy(w, io.LimitReader(f, maxAssetBytes))
}

func (s *remoteHTTPServer) authenticate(w http.ResponseWriter, r *http.Request, jsonErr bool) (authenticatedDevice, bool) {
	if err := s.engine.VerifyProject(); err != nil {
		if jsonErr {
			writeJSONError(w, http.StatusUnauthorized, "授权项目目录已失效")
		} else {
			w.WriteHeader(http.StatusUnauthorized)
		}
		return authenticatedDevice{}, false
	}
	cookie, err := r.Cookie(remoteCookieName)
	if err != nil || cookie == nil {
		if jsonErr {
			writeJSONError(w, http.StatusUnauthorized, "未认证")
		} else {
			w.WriteHeader(http.StatusUnauthorized)
		}
		return authenticatedDevice{}, false
	}
	dev, ok := s.auth.Authenticate(cookie.Value)
	if !ok {
		if jsonErr {
			writeJSONError(w, http.StatusUnauthorized, "授权已失效，请重新配对")
		} else {
			w.WriteHeader(http.StatusUnauthorized)
		}
		return authenticatedDevice{}, false
	}
	return dev, true
}

func (s *remoteHTTPServer) handlePair(w http.ResponseWriter, r *http.Request) {
	if err := s.engine.VerifyProject(); err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var q struct {
		Invite string `json:"invite"`
	}
	if decodeStrictJSON(w, r.Body, maxPairBodyBytes, &q) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	code, token, status := s.auth.ExchangeInvite(q.Invite)
	if status != http.StatusOK {
		s.audit.Log("", s.cfg.ProjectName, "pair", "", "rejected_"+strconv.Itoa(status), "")
		w.WriteHeader(status)
		return
	}
	s.audit.Log("", s.cfg.ProjectName, "pair", "", "pending_confirm", "")
	setRemoteCookie(w, token, int(remoteSessionMaxTTL/time.Second))
	writeJSON(w, http.StatusOK, map[string]string{"code": code})
}

func sseEventBytes(name string, v any) []byte {
	var buf bytes.Buffer
	buf.WriteString("event: " + name + "\ndata: ")
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		buf.WriteByte('\n')
	}
	buf.WriteByte('\n')
	return buf.Bytes()
}

func sseSender(w http.ResponseWriter) func([]byte) bool {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	ctrl := http.NewResponseController(w)
	return func(b []byte) bool {
		_ = ctrl.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
		_, err := w.Write(b)
		return err == nil && ctrl.Flush() == nil
	}
}

func (s *remoteHTTPServer) handleEvents(w http.ResponseWriter, r *http.Request, dev authenticatedDevice) {
	selected := r.URL.Query().Get("session")
	if selected != "" && !isPositiveIntID(selected) {
		http.Error(w, "invalid session", http.StatusBadRequest)
		return
	}

	s.streamsMu.Lock()
	if s.streams >= s.cfg.MaxStreams {
		s.streamsMu.Unlock()
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	s.streams++
	s.streamsMu.Unlock()
	defer func() {
		s.streamsMu.Lock()
		s.streams--
		s.streamsMu.Unlock()
	}()

	// Cancel SSE stream immediately on device revocation, server shutdown, or client disconnect.
	ctx, cancel := context.WithCancel(dev.Ctx)
	defer cancel()
	offReq := context.AfterFunc(r.Context(), cancel)
	defer offReq()
	offShut := context.AfterFunc(s.shutdownCtx, cancel)
	defer offShut()

	changes, unsub := s.engine.Subscribe()
	defer unsub()

	send := sseSender(w)
	var last []byte
	snapshot := func() bool {
		if ctx.Err() != nil || s.engine.VerifyProject() != nil {
			return false
		}
		frame := sseEventBytes("snapshot", s.engine.SessionViews(selected))
		if ctx.Err() != nil || s.engine.VerifyProject() != nil {
			return false
		}
		if bytes.Equal(last, frame) {
			return true
		}
		last = frame
		return send(frame)
	}

	if !snapshot() {
		return
	}

	heartbeat := time.NewTicker(s.cfg.KeepaliveInterval)
	defer heartbeat.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if ctx.Err() != nil || s.engine.VerifyProject() != nil {
				return
			}
			if !send([]byte(": keepalive\n\n")) {
				return
			}
		case <-changes:
			timer := time.NewTimer(s.cfg.DebounceInterval)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return
			}
			if !snapshot() {
				return
			}
		}
	}
}
