package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubTurnRunner struct {
	mu    sync.Mutex
	calls []codexTurnRequest
	fn    func(ctx context.Context, req codexTurnRequest) (codexTurnResult, error)
}

func (s *stubTurnRunner) RunTurn(ctx context.Context, req codexTurnRequest) (codexTurnResult, error) {
	s.mu.Lock()
	s.calls = append(s.calls, req)
	fn := s.fn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return codexTurnResult{Text: "ok", ThreadID: "th_default"}, nil
}

func (s *stubTurnRunner) CallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

type remoteTestEnv struct {
	root      string
	project   verifiedProject
	assetsDir string
	dataDir   string
	configDir string
	cfg       serverConfig
	auth      *authManager
	store     *stateStore
	audit     *auditLogger
	runner    *stubTurnRunner
	engine    *workspaceEngine
	srv       *remoteHTTPServer
}

func newRemoteTestEnv(t *testing.T, canWrite bool, runner *stubTurnRunner) *remoteTestEnv {
	t.Helper()
	root := t.TempDir()
	projDir := filepath.Join(root, "project")
	assetsDir := filepath.Join(root, "assets")
	dataDir := filepath.Join(root, "data")
	configDir := filepath.Join(root, "config")
	for _, d := range []string{projDir, assetsDir, dataDir, configDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Populate allowed mobile assets + disallowed desktop assets.
	files := map[string]string{
		"mobile.html":          "<!doctype html><html><body>mobile</body></html>",
		"mobile.js":            "console.log('mobile');",
		"mobile.css":           "body{margin:0}",
		"manifest.webmanifest": `{"name":"Orvix"}`,
		"mobile-icon.png":      "\x89PNG\r\n\x1a\nfake",
		"mobile-sw.js":         "self.addEventListener('fetch',()=>{});",
		"index.html":           "desktop-forbidden",
		"ui.js":                "desktop-forbidden",
		"ui.css":               "desktop-forbidden",
		"wallpaper.jpg":        "desktop-forbidden",
		"secret.txt":           "secret-forbidden",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(assetsDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := serverConfig{
		Origin:            "https://demo.example",
		Port:              17836,
		ProjectID:         "proj1",
		ProjectName:       "Demo",
		ProjectDir:        projDir,
		AssetsDir:         assetsDir,
		DataDir:           dataDir,
		ConfigDir:         configDir,
		CanWrite:          canWrite,
		CodexBin:          "codex",
		CodexSandbox:      "workspace-write",
		TurnTimeout:       5 * time.Second,
		ShutdownTimeout:   2 * time.Second,
		MaxStreams:        3,
		MaxConcurrentRuns: 2,
		KeepaliveInterval: 200 * time.Millisecond,
		DebounceInterval:  20 * time.Millisecond,
	}
	proj, err := cfg.normalize()
	if err != nil {
		t.Fatal(err)
	}
	auth, err := newAuthManager(dataDir, proj.ID, proj.Dir, cfg.CanWrite)
	if err != nil {
		t.Fatal(err)
	}
	store, err := newStateStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	audit := newAuditLogger(dataDir)
	if runner == nil {
		runner = &stubTurnRunner{}
	}
	engine := newWorkspaceEngine(cfg, proj, store, auth, audit, runner)
	srv, err := newRemoteHTTPServer(cfg, engine, auth, audit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		srv.Close()
		auth.Close()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = engine.Shutdown(shutCtx)
	})
	return &remoteTestEnv{
		root:      root,
		project:   proj,
		assetsDir: assetsDir,
		dataDir:   dataDir,
		configDir: configDir,
		cfg:       cfg,
		auth:      auth,
		store:     store,
		audit:     audit,
		runner:    runner,
		engine:    engine,
		srv:       srv,
	}
}

func (e *remoteTestEnv) call(method, path, body string, cookie *http.Cookie, csrf string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, e.cfg.Origin+path, strings.NewReader(body))
	r.Host = e.cfg.Host
	r.Header.Set("Origin", e.cfg.Origin)
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, r)
	return w
}

func (e *remoteTestEnv) pairAndApprove(t *testing.T, canWrite bool) (cookie *http.Cookie, csrf string, devID string) {
	t.Helper()
	invite, _, err := e.auth.CreateInvite(canWrite)
	if err != nil {
		t.Fatal(err)
	}
	pair := e.call(http.MethodPost, "/remote/v1/pair", fmt.Sprintf(`{"invite":%q}`, invite), nil, "")
	if pair.Code != http.StatusOK {
		t.Fatalf("pair failed: %d", pair.Code)
	}
	cookies := pair.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	var pr struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(pair.Body.Bytes(), &pr); err != nil || len(pr.Code) != 6 {
		t.Fatalf("bad pair code: %s", pair.Body.String())
	}
	dev, err := e.auth.Approve(pr.Code)
	if err != nil {
		t.Fatal(err)
	}
	boot := e.call(http.MethodGet, "/remote/v1/bootstrap", "", cookies[0], "")
	if boot.Code != http.StatusOK {
		t.Fatalf("bootstrap failed: %d", boot.Code)
	}
	var br struct {
		CSRF string `json:"csrf"`
	}
	if err := json.Unmarshal(boot.Body.Bytes(), &br); err != nil || br.CSRF == "" {
		t.Fatalf("bad bootstrap: %s", boot.Body.String())
	}
	return cookies[0], br.CSRF, dev.ID
}

func TestRemoteOriginProxyAndRouteIsolation(t *testing.T) {
	env := newRemoteTestEnv(t, true, nil)

	cases := []struct {
		method, path, host, origin, ctype, xfp string
		want                                   int
	}{
		{"GET", "/api/command", env.cfg.Host, env.cfg.Origin, "", "", 404},
		{"GET", "/events", env.cfg.Host, env.cfg.Origin, "", "", 404},
		{"GET", "/admin/v1/status", env.cfg.Host, env.cfg.Origin, "", "", 404},
		{"GET", "/remote/v1/events", env.cfg.Host, env.cfg.Origin, "", "", 401},
		{"GET", "/remote/v1/bootstrap", "localhost", env.cfg.Origin, "", "", 403},
		{"GET", "/remote/v1/bootstrap", env.cfg.Host, "https://evil.example", "", "", 403},
		{"GET", "/remote/v1/bootstrap", env.cfg.Host, env.cfg.Origin, "", "http", 403},
		{"GET", "/remote/v1/bootstrap", env.cfg.Host, env.cfg.Origin, "", "https", 401},
		{"POST", "/remote/v1/pair", env.cfg.Host, "", "application/json", "", 403},
		{"POST", "/remote/v1/pair", env.cfg.Host, env.cfg.Origin, "text/plain", "", 415},
		{"POST", "/remote/v1/pair", env.cfg.Host, env.cfg.Origin, "application/json", "", 400},
		{"POST", "/remote/v1/commands", env.cfg.Host, env.cfg.Origin, "text/plain", "", 415},
		{"POST", "/remote/v1/commands", env.cfg.Host, env.cfg.Origin, "application/json", "", 401},
		{"DELETE", "/remote/v1/bootstrap", env.cfg.Host, env.cfg.Origin, "", "", 404},
	}

	for _, tc := range cases {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"extra":1}`))
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.ctype != "" {
			r.Header.Set("Content-Type", tc.ctype)
		}
		if tc.xfp != "" {
			r.Header.Set("X-Forwarded-Proto", tc.xfp)
		}
		w := httptest.NewRecorder()
		env.srv.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s host=%q origin=%q xfp=%q got %d want %d", tc.method, tc.path, tc.host, tc.origin, tc.xfp, w.Code, tc.want)
		}
	}

	for _, badOrigin := range []string{
		"http://demo.example",
		"https://demo.example?token=1",
		"https://user@demo.example",
		"https://demo.example:99999",
		"https://demo.example/extra",
		"https://demo.example#frag",
		"https://demo%20.example",
	} {
		if _, _, err := normalizeOrigin(badOrigin); err == nil {
			t.Fatalf("allowed invalid origin: %s", badOrigin)
		}
	}
	if o, h, err := normalizeOrigin("https://Demo.Example:443/"); err != nil || o != "https://demo.example" || h != "demo.example" {
		t.Fatalf("unexpected normalized origin: %q %q %v", o, h, err)
	}
}

func TestRemoteMobileAssetsWhitelist(t *testing.T) {
	env := newRemoteTestEnv(t, false, nil)

	allowed := map[string]string{
		"/":                     "text/html",
		"/mobile.html":          "text/html",
		"/mobile.js":            "text/javascript",
		"/mobile.css":           "text/css",
		"/manifest.webmanifest": "application/manifest+json",
		"/mobile-icon.png":      "image/png",
		"/mobile-sw.js":         "text/javascript",
	}
	for p, wantMIME := range allowed {
		w := env.call(http.MethodGet, p, "", nil, "")
		if w.Code != http.StatusOK {
			t.Errorf("GET %s got %d want 200", p, w.Code)
			continue
		}
		if !strings.Contains(w.Header().Get("Content-Type"), wantMIME) {
			t.Errorf("GET %s Content-Type=%q want %q", p, w.Header().Get("Content-Type"), wantMIME)
		}
		if w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("GET %s missing security headers", p)
		}
	}

	denied := []string{
		"/index.html",
		"/ui.js",
		"/ui.css",
		"/wallpaper.jpg",
		"/secret.txt",
		"/../data/devices.json",
		"/mobile.html/extra",
	}
	for _, p := range denied {
		w := env.call(http.MethodGet, p, "", nil, "")
		if w.Code != http.StatusNotFound {
			t.Errorf("GET %s got %d want 404 (body=%q)", p, w.Code, w.Body.String())
		}
	}

	// Verify real repository workbench/assets mobile files load cleanly if present.
	repoAssets := filepath.Join("..", "..", "workbench", "assets")
	if info, err := os.Stat(filepath.Join(repoAssets, "mobile.html")); err == nil && info.Mode().IsRegular() {
		root, err := os.OpenRoot(repoAssets)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		for _, f := range []string{"mobile.html", "mobile.js", "mobile.css"} {
			file, err := root.Open(f)
			if err != nil {
				t.Fatalf("expected repo asset %s: %v", f, err)
			}
			_ = file.Close()
		}
	}
}

func TestRemoteDevicePairApproveRevokeAndExpiry(t *testing.T) {
	for _, mode := range []string{"logout", "revoke", "expired", "projectRemoved"} {
		t.Run(mode, func(t *testing.T) {
			env := newRemoteTestEnv(t, true, nil)
			invite, _, err := env.auth.CreateInvite(true)
			if err != nil || invite == "" {
				t.Fatal(err)
			}
			raw := fmt.Sprintf(`{"invite":%q}`, invite)
			pair := env.call(http.MethodPost, "/remote/v1/pair", raw, nil, "")
			if pair.Code != http.StatusOK {
				t.Fatalf("pair %d", pair.Code)
			}
			cookies := pair.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("cookies %d", len(cookies))
			}
			c := cookies[0]
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || c.Name != remoteCookieName {
				t.Fatalf("invalid cookie attributes: %+v", c)
			}
			// Invite is single-use.
			if env.call(http.MethodPost, "/remote/v1/pair", raw, nil, "").Code != http.StatusUnauthorized {
				t.Fatal("invite reused")
			}
			// Access denied until local host approves 6-digit code.
			if env.call(http.MethodGet, "/remote/v1/bootstrap", "", c, "").Code != http.StatusUnauthorized {
				t.Fatal("access opened before host approval")
			}
			var reply struct {
				Code string `json:"code"`
			}
			if json.Unmarshal(pair.Body.Bytes(), &reply) != nil || len(reply.Code) != 6 {
				t.Fatalf("bad code: %s", pair.Body.String())
			}
			if env.auth.Status().PendingCode != reply.Code {
				t.Fatal("pending code mismatch")
			}
			if _, err := env.auth.Approve("000000"); err == nil && reply.Code != "000000" {
				t.Fatal("wrong code accepted")
			}
			dev, err := env.auth.Approve(reply.Code)
			if err != nil {
				t.Fatal(err)
			}
			if env.call(http.MethodGet, "/remote/v1/bootstrap", "", nil, "").Code != http.StatusUnauthorized {
				t.Fatal("anonymous bootstrap succeeded")
			}
			boot := env.call(http.MethodGet, "/remote/v1/bootstrap", "", c, "")
			if boot.Code != http.StatusOK {
				t.Fatalf("bootstrap %d", boot.Code)
			}
			var b struct {
				Host     string `json:"host"`
				Project  string `json:"project"`
				CSRF     string `json:"csrf"`
				CanWrite bool   `json:"canWrite"`
			}
			if err := json.Unmarshal(boot.Body.Bytes(), &b); err != nil {
				t.Fatal(err)
			}
			if b.Host != env.cfg.Host || b.Project != "Demo" || b.CSRF == "" || !b.CanWrite {
				t.Fatalf("unexpected bootstrap payload: %+v", b)
			}
			// CSRF check on logout.
			if env.call(http.MethodPost, "/remote/v1/logout", `{}`, c, "wrong").Code != http.StatusForbidden {
				t.Fatal("logout allowed wrong CSRF")
			}

			authDev, ok := env.auth.Authenticate(c.Value)
			if !ok {
				t.Fatal("expected authenticated device")
			}
			ctx := authDev.Ctx

			switch mode {
			case "logout":
				w := env.call(http.MethodPost, "/remote/v1/logout", `{}`, c, b.CSRF)
				if w.Code != http.StatusOK {
					t.Fatalf("logout %d", w.Code)
				}
			case "revoke":
				if _, err := env.auth.Revoke(dev.ID); err != nil {
					t.Fatal(err)
				}
			case "expired":
				env.auth.mu.Lock()
				env.auth.now = func() time.Time { return time.Now().Add(remoteSessionIdleTTL + time.Minute) }
				env.auth.mu.Unlock()
			case "projectRemoved":
				if err := os.RemoveAll(env.project.Dir); err != nil {
					t.Fatal(err)
				}
			}

			if env.call(http.MethodGet, "/remote/v1/bootstrap", "", c, "").Code != http.StatusUnauthorized {
				t.Fatalf("device still authorized after %s", mode)
			}
			if mode != "expired" {
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
					t.Fatalf("device context not canceled after %s", mode)
				}
			}
		})
	}
}

func TestRemotePairRateLimitAndInviteExpiry(t *testing.T) {
	env := newRemoteTestEnv(t, false, nil)
	invite, _, err := env.auth.CreateInvite(false)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(remoteInviteTTL + time.Second)
	env.auth.mu.Lock()
	env.auth.now = func() time.Time { return base }
	env.auth.mu.Unlock()

	for i := 0; i < maxPairAttemptsPerMin+1; i++ {
		w := env.call(http.MethodPost, "/remote/v1/pair", fmt.Sprintf(`{"invite":%q}`, invite), nil, "")
		want := http.StatusUnauthorized
		if i == maxPairAttemptsPerMin {
			want = http.StatusTooManyRequests
		}
		if w.Code != want {
			t.Fatalf("attempt %d got %d want %d", i+1, w.Code, want)
		}
	}
}

func TestRemoteCommandsReadOnlyBlocked(t *testing.T) {
	env := newRemoteTestEnv(t, false, nil)
	c, csrf, _ := env.pairAndApprove(t, true)

	boot := env.call(http.MethodGet, "/remote/v1/bootstrap", "", c, "")
	var b struct {
		CanWrite bool `json:"canWrite"`
	}
	if err := json.Unmarshal(boot.Body.Bytes(), &b); err != nil || b.CanWrite {
		t.Fatalf("expected canWrite=false when server is read-only, got %s", boot.Body.String())
	}

	w := env.call(http.MethodPost, "/remote/v1/commands", `{"requestId":"r1","action":"new","id":"","version":"","text":"hello"}`, c, csrf)
	if w.Code != http.StatusForbidden {
		t.Fatalf("got %d want 403", w.Code)
	}
	var errResp struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(w.Body.Bytes(), &errResp) != nil || errResp.Error == "" {
		t.Fatalf("expected JSON error, got %s", w.Body.String())
	}
}

func TestRemoteCommandsLifecycleIdempotencyAndStop(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var turnCount int
	var mu sync.Mutex
	runner := &stubTurnRunner{
		fn: func(ctx context.Context, req codexTurnRequest) (codexTurnResult, error) {
			mu.Lock()
			turnCount++
			n := turnCount
			mu.Unlock()
			if req.OnThread != nil {
				req.OnThread("th_1")
			}
			if n == 1 {
				if req.OnDelta != nil {
					req.OnDelta("正在处理 /home/user/secret token=abc123")
				}
				return codexTurnResult{Text: "第一轮完成 sk-1234567890abcdef", ThreadID: "th_1"}, nil
			}
			// Turn 2 blocks until stopped or released.
			started <- struct{}{}
			if req.OnDelta != nil {
				req.OnDelta("第二轮流式输出")
			}
			select {
			case <-ctx.Done():
				return codexTurnResult{}, ctx.Err()
			case <-release:
				return codexTurnResult{Text: "done", ThreadID: "th_1"}, nil
			}
		},
	}

	env := newRemoteTestEnv(t, true, runner)
	cA, csrfA, _ := env.pairAndApprove(t, true)
	cB, _, _ := env.pairAndApprove(t, true)

	// Missing CSRF rejected with 403 JSON error.
	w := env.call(http.MethodPost, "/remote/v1/commands", `{"requestId":"req-1","action":"new","id":"","version":"","text":"帮我检查代码"}`, cA, "bad-csrf")
	if w.Code != http.StatusForbidden {
		t.Fatalf("bad csrf got %d want 403", w.Code)
	}

	// Create new session.
	cmdBody := `{"requestId":"req-1","action":"new","id":"","version":"","text":"帮我检查代码"}`
	w = env.call(http.MethodPost, "/remote/v1/commands", cmdBody, cA, csrfA)
	if w.Code != http.StatusOK {
		t.Fatalf("new command got %d: %s", w.Code, w.Body.String())
	}
	var okResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &okResp); err != nil || okResp.ID != "1" {
		t.Fatalf("unexpected new response: %s", w.Body.String())
	}

	// Wait for turn 1 completion via GET /remote/v1/operations/req-1.
	var op operationView
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ow := env.call(http.MethodGet, "/remote/v1/operations/req-1", "", cA, "")
		if ow.Code != http.StatusOK {
			t.Fatalf("op query got %d: %s", ow.Code, ow.Body.String())
		}
		if err := json.Unmarshal(ow.Body.Bytes(), &op); err != nil {
			t.Fatal(err)
		}
		if op.Status == "completed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if op.Status != "completed" || op.ID != "1" || op.Version != "2" {
		t.Fatalf("unexpected completed op: %+v", op)
	}

	// Device B cannot read Device A's operation.
	if env.call(http.MethodGet, "/remote/v1/operations/req-1", "", cB, "").Code != http.StatusNotFound {
		t.Fatal("cross-device operation leak")
	}

	// Idempotent retry returns same id without invoking runner again.
	w = env.call(http.MethodPost, "/remote/v1/commands", cmdBody, cA, csrfA)
	if w.Code != http.StatusOK || runner.CallCount() != 1 {
		t.Fatalf("idempotent retry failed: code=%d calls=%d", w.Code, runner.CallCount())
	}

	// Same requestId with different content -> 409 Conflict.
	w = env.call(http.MethodPost, "/remote/v1/commands", `{"requestId":"req-1","action":"new","id":"","version":"","text":"不同内容"}`, cA, csrfA)
	if w.Code != http.StatusConflict {
		t.Fatalf("conflicting requestId got %d want 409", w.Code)
	}

	// Verify redacted history and version in SessionViews.
	views := env.engine.SessionViews("1")
	if len(views) != 1 || views[0].Version != "2" || views[0].Status != "已完成" {
		t.Fatalf("unexpected views: %+v", views)
	}
	if len(views[0].Messages) != 2 || strings.Contains(views[0].Messages[1].Text, "sk-1234567890abcdef") {
		t.Fatalf("messages missing or not redacted: %+v", views[0].Messages)
	}

	// Follow-up with stale version -> 409.
	w = env.call(http.MethodPost, "/remote/v1/commands", `{"requestId":"req-stale","action":"send","id":"1","version":"1","text":"追问"}`, cA, csrfA)
	if w.Code != http.StatusConflict {
		t.Fatalf("stale send got %d want 409", w.Code)
	}

	// Follow-up with current version "2" -> starts turn 2 (version becomes "3").
	w = env.call(http.MethodPost, "/remote/v1/commands", `{"requestId":"req-2","action":"send","id":"1","version":"2","text":"继续排查"}`, cA, csrfA)
	if w.Code != http.StatusOK {
		t.Fatalf("send got %d: %s", w.Code, w.Body.String())
	}
	<-started

	// Second send while running -> 409.
	w = env.call(http.MethodPost, "/remote/v1/commands", `{"requestId":"req-busy","action":"send","id":"1","version":"3","text":"并发追问"}`, cA, csrfA)
	if w.Code != http.StatusConflict {
		t.Fatalf("concurrent send got %d want 409", w.Code)
	}

	// Stale stop with version "2" -> 409.
	w = env.call(http.MethodPost, "/remote/v1/commands", `{"requestId":"req-stop-stale","action":"stop","id":"1","version":"2","text":""}`, cA, csrfA)
	if w.Code != http.StatusConflict {
		t.Fatalf("stale stop got %d want 409", w.Code)
	}

	// Stop with current running version "3" -> 200.
	w = env.call(http.MethodPost, "/remote/v1/commands", `{"requestId":"req-stop","action":"stop","id":"1","version":"3","text":""}`, cA, csrfA)
	if w.Code != http.StatusOK {
		t.Fatalf("stop got %d: %s", w.Code, w.Body.String())
	}

	var stopOp operationView
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ow := env.call(http.MethodGet, "/remote/v1/operations/req-stop", "", cA, "")
		_ = json.Unmarshal(ow.Body.Bytes(), &stopOp)
		if stopOp.Status == "stopped" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if stopOp.Status != "stopped" || stopOp.Version != "4" {
		t.Fatalf("expected stopped op at version 4, got %+v", stopOp)
	}
	views = env.engine.SessionViews("1")
	if views[0].Summary != "已停止" || views[0].Version != "4" {
		t.Fatalf("expected stopped summary & version 4, got %+v", views[0])
	}
	close(release)
}

func TestRemoteSSELiveStreamingAndRevocation(t *testing.T) {
	block := make(chan struct{})
	runner := &stubTurnRunner{
		fn: func(ctx context.Context, req codexTurnRequest) (codexTurnResult, error) {
			if req.OnDelta != nil {
				req.OnDelta("实时输出片段")
			}
			select {
			case <-ctx.Done():
				return codexTurnResult{}, ctx.Err()
			case <-block:
				return codexTurnResult{Text: "最终结果", ThreadID: "th_sse"}, nil
			}
		},
	}

	env := newRemoteTestEnv(t, true, runner)
	cookie, csrf, devID := env.pairAndApprove(t, true)

	// Invalid session query returns 400.
	if env.call(http.MethodGet, "/remote/v1/events?session=abc", "", cookie, "").Code != http.StatusBadRequest {
		t.Fatal("invalid session query not rejected")
	}

	// Start a session first.
	w := env.call(http.MethodPost, "/remote/v1/commands", `{"requestId":"sse-1","action":"new","id":"","version":"","text":"开始"}`, cookie, csrf)
	if w.Code != http.StatusOK {
		t.Fatalf("new failed: %d", w.Code)
	}

	ts := httptest.NewServer(env.srv)
	defer ts.Close()
	client := ts.Client()
	client.Timeout = 5 * time.Second

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/remote/v1/events?session=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = env.cfg.Host
	req.Header.Set("Origin", env.cfg.Origin)
	req.AddCookie(cookie)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	reader := bufio.NewReader(res.Body)
	readEvent := func() ([]remoteSession, error) {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return nil, err
			}
			if strings.HasPrefix(line, "data: ") {
				var sessions []remoteSession
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &sessions); err != nil {
					return nil, err
				}
				return sessions, nil
			}
		}
	}

	first, err := readEvent()
	if err != nil || len(first) != 1 || first[0].ID != "1" || first[0].Version != "1" {
		t.Fatalf("bad initial snapshot: %+v err=%v", first, err)
	}

	// Finish turn and confirm SSE pushes version "2" with completed answer.
	close(block)
	var updated []remoteSession
	for i := 0; i < 5; i++ {
		ev, err := readEvent()
		if err != nil {
			t.Fatalf("read update failed: %v", err)
		}
		if len(ev) == 1 && ev[0].Version == "2" {
			updated = ev
			break
		}
	}
	if len(updated) != 1 || updated[0].Status != "已完成" || len(updated[0].Messages) != 2 || updated[0].Messages[1].Text != "最终结果" {
		t.Fatalf("expected updated completed snapshot, got %+v", updated)
	}

	// Non-selected view omits messages.
	summaryOnly := env.engine.SessionViews("")
	if len(summaryOnly) != 1 || len(summaryOnly[0].Messages) != 0 {
		t.Fatalf("non-selected view leaked messages: %+v", summaryOnly)
	}

	// Revoke device and verify SSE stream closes promptly.
	if _, err := env.auth.Revoke(devID); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, reader); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("revocation did not cleanly close stream: %v", err)
	}
}

func TestRemoteSSEMaxStreamsLimit(t *testing.T) {
	env := newRemoteTestEnv(t, false, nil)
	cookie, _, devID := env.pairAndApprove(t, false)
	ts := httptest.NewServer(env.srv)
	defer ts.Close()

	openStream := func() (*http.Response, error) {
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/remote/v1/events", nil)
		if err != nil {
			return nil, err
		}
		req.Host = env.cfg.Host
		req.Header.Set("Origin", env.cfg.Origin)
		req.AddCookie(cookie)
		return ts.Client().Do(req)
	}

	var opened []*http.Response
	defer func() {
		_, _ = env.auth.Revoke(devID)
		for _, r := range opened {
			_ = r.Body.Close()
		}
	}()

	for i := 0; i < env.cfg.MaxStreams; i++ {
		res, err := openStream()
		if err != nil {
			t.Fatalf("stream %d failed: %v", i+1, err)
		}
		if res.StatusCode != http.StatusOK {
			t.Fatalf("stream %d got %d want 200", i+1, res.StatusCode)
		}
		opened = append(opened, res)
		// Read first line to guarantee handler has registered stream count.
		if _, err := bufio.NewReader(res.Body).ReadString('\n'); err != nil {
			t.Fatalf("stream %d initial frame failed: %v", i+1, err)
		}
	}

	fourth, err := openStream()
	if err != nil {
		t.Fatal(err)
	}
	defer fourth.Body.Close()
	if fourth.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("4th stream got %d want 429", fourth.StatusCode)
	}
}

func TestHistorySessionBinding(t *testing.T) {
	env := newRemoteTestEnv(t, true, nil)
	cookie, csrf, _ := env.pairAndApprove(t, true)
	s := &sessionRecord{ID: "1", ProjectID: env.project.ID, ProjectDir: env.project.Dir, Version: 5}
	for i := 0; i < 65; i++ {
		env.store.appendMessage(s, "assistant", "test", 1)
	}
	env.store.sessions[s.ID] = s
	list := env.engine.SessionViews("1")
	if len(list) != 1 || list[0].Before != 5 {
		t.Fatal("未保留历史游标")
	}
	path := "/remote/v1/history?id=1&key=5&before=5"
	if res := env.call("GET", path, "", cookie, ""); res.Code != 200 || strings.Count(res.Body.String(), "test") != 5 {
		t.Fatal("历史翻页失败")
	}
	s.ProjectDir = t.TempDir()
	if len(env.engine.SessionViews("1")) != 0 || env.call("GET", path, "", cookie, "").Code == 200 {
		t.Fatal("相同项目 ID 的另一目录读取了历史")
	}
	if res := env.call("POST", "/remote/v1/commands", `{"requestId":"req-other","action":"send","id":"1","version":"5","text":"test"}`, cookie, csrf); res.Code != 404 {
		t.Fatal("跨目录继续任务", res.Code)
	}
}
