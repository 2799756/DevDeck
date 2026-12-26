package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRestartRecoveryAndPersistence(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	projDir := filepath.Join(root, "proj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	proj, err := resolveProjectDir(projDir, "p1", "Demo")
	if err != nil {
		t.Fatal(err)
	}

	// Instance 1: pair device, leave one pending invite, one completed session, one in-flight session & op.
	auth1, err := newAuthManager(dataDir, proj.ID, proj.Dir, true)
	if err != nil {
		t.Fatal(err)
	}
	inv, _, err := auth1.CreateInvite(true)
	if err != nil {
		t.Fatal(err)
	}
	code, cookieTok, status := auth1.ExchangeInvite(inv)
	if status != 200 {
		t.Fatalf("exchange %d", status)
	}
	dev, err := auth1.Approve(code)
	if err != nil {
		t.Fatal(err)
	}
	// Create a second unconfirmed invite that must NOT survive restart.
	pendingInv, _, err := auth1.CreateInvite(true)
	if err != nil {
		t.Fatal(err)
	}

	store1, err := newStateStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	store1.sessions["1"] = &sessionRecord{
		ID: "1", ProjectID: proj.ID, Title: "已完成任务", Status: "已完成", Version: 2,
		CreatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
		Messages: []storedMessage{{ID: "m1", Role: "user", Text: "hi", At: now.UnixMilli()}},
	}
	store1.sessions["2"] = &sessionRecord{
		ID: "2", ProjectID: proj.ID, Title: "崩溃中任务", Status: "进行中", Version: 1,
		CreatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
	}
	store1.nextID = 3
	store1.ops[opKey(dev.ID, "op-done")] = &operationRecord{
		DeviceID: dev.ID, RequestID: "op-done", Action: "new", Digest: "d1",
		SessionID: "1", Version: "2", Status: "completed", CreatedAt: now, UpdatedAt: now,
	}
	store1.ops[opKey(dev.ID, "op-inflight")] = &operationRecord{
		DeviceID: dev.ID, RequestID: "op-inflight", Action: "new", Digest: "d2",
		SessionID: "2", Version: "1", Status: "running", CreatedAt: now, UpdatedAt: now,
	}
	if err := store1.saveSessions(); err != nil {
		t.Fatal(err)
	}
	if err := store1.saveOperations(); err != nil {
		t.Fatal(err)
	}
	auth1.Close()

	// Instance 2: reload after simulated crash/restart.
	auth2, err := newAuthManager(dataDir, proj.ID, proj.Dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer auth2.Close()

	if _, ok := auth2.Authenticate(cookieTok); !ok {
		t.Fatal("approved device was not restored after restart")
	}
	if _, _, st := auth2.ExchangeInvite(pendingInv); st != http.StatusUnauthorized {
		t.Fatalf("pending invite should not survive restart, got %d", st)
	}

	// Verify devices.json does NOT contain the raw cookie token.
	rawDevFile, err := os.ReadFile(filepath.Join(dataDir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawDevFile), cookieTok) {
		t.Fatal("plaintext cookie token written to disk")
	}

	store2, err := newStateStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if store2.sessions["1"].Status != "已完成" || len(store2.sessions["1"].Messages) != 1 {
		t.Fatalf("completed session corrupted: %+v", store2.sessions["1"])
	}
	if store2.sessions["2"].Status != "失败" || store2.sessions["2"].Summary != "服务重启中断" || store2.sessions["2"].Version != 2 {
		t.Fatalf("in-flight session not recovered cleanly: %+v", store2.sessions["2"])
	}
	opInflight := store2.ops[opKey(dev.ID, "op-inflight")]
	if opInflight == nil || opInflight.Status != "unknown" || !opInflight.view().Pending || !strings.Contains(opInflight.Error, "待核对") {
		t.Fatalf("in-flight op not marked unknown/pending: %+v", opInflight)
	}
}

func TestSingleInstanceLock(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	lock1, err := acquireInstanceLock(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquireInstanceLock(dataDir); err == nil {
		_ = lock1.Release()
		t.Fatal("second instance lock should fail")
	}
	if err := lock1.Release(); err != nil {
		t.Fatal(err)
	}
	lock2, err := acquireInstanceLock(dataDir)
	if err != nil {
		t.Fatalf("re-acquiring lock after release failed: %v", err)
	}
	_ = lock2.Release()
}

func TestWindowsDPAPIFileRejected(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "drafts.dpapi"), []byte("dpapi"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkNoWindowsEncryptedFiles(dir); err == nil {
		t.Fatal("expected drafts.dpapi to be rejected")
	}

	dir2 := t.TempDir()
	blob := []byte{0x01, 0x00, 0x00, 0x00, 0xd0, 0x8c, 0x9d, 0xdf, 0x01, 0x15}
	path := filepath.Join(dir2, "devices.json")
	if err := os.WriteFile(path, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	var out persistedAuthFile
	if _, err := readPrivateJSON(path, &out); err == nil || !strings.Contains(err.Error(), "Windows 加密") {
		t.Fatalf("expected DPAPI blob refusal, got %v", err)
	}
}

func TestRedactionAndAuditLogSanitization(t *testing.T) {
	inputs := []string{
		"token=secret_value_123",
		"Authorization: Bearer super_secret_token",
		"sk-1234567890abcdef1234",
		"https://alice:hunter2@git.example.com/repo.git",
		"查看 /home/alice/private/key.txt 和 C:\\Users\\alice\\secret",
	}
	for _, in := range inputs {
		out := remoteText(in)
		for _, forbidden := range []string{"secret_value_123", "super_secret_token", "sk-1234567890", "hunter2", "/home/alice", `C:\Users\alice`} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("leaked %q in %q (from %q)", forbidden, out, in)
			}
		}
	}
	if got := remoteText("-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----"); !strings.Contains(got, "私钥") || strings.Contains(got, "abc") {
		t.Fatalf("private key not blocked: %q", got)
	}

	// UTF-8 truncation boundary check.
	longUTF8 := strings.Repeat("中", 20000)
	trunc := truncateHeadTailBytes(longUTF8, 1000)
	if !utf8.ValidString(trunc) || len(trunc) > 1000 {
		t.Fatalf("invalid utf8 truncation len=%d", len(trunc))
	}

	// Audit log must never contain prompt/message body or secrets.
	env := newRemoteTestEnv(t, true, &stubTurnRunner{
		fn: func(ctx context.Context, req codexTurnRequest) (codexTurnResult, error) {
			return codexTurnResult{Text: "SUPER_SENSITIVE_REPLY_XYZ", ThreadID: "th_audit"}, nil
		},
	})
	c, csrf, _ := env.pairAndApprove(t, true)
	w := env.call(http.MethodPost, "/remote/v1/commands", `{"requestId":"audit-1","action":"new","id":"","version":"","text":"SUPER_SENSITIVE_PROMPT_ABC"}`, c, csrf)
	if w.Code != http.StatusOK {
		t.Fatalf("command failed: %d", w.Code)
	}
	time.Sleep(50 * time.Millisecond)
	rawAudit, err := os.ReadFile(filepath.Join(env.dataDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"SUPER_SENSITIVE_PROMPT_ABC", "SUPER_SENSITIVE_REPLY_XYZ", c.Value, csrf} {
		if strings.Contains(string(rawAudit), bad) {
			t.Fatalf("audit log leaked sensitive data %q", bad)
		}
	}
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestAdminUnixSocketAndCLIFlow(t *testing.T) {
	// Keep temp path short enough for Unix socket sun_path limit.
	base, err := os.MkdirTemp("", "orvix-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	projDir := filepath.Join(base, "p")
	assetsDir := filepath.Join(base, "a")
	dataDir := filepath.Join(base, "d")
	configDir := filepath.Join(base, "c")
	sockPath := filepath.Join(base, "adm.sock")
	for _, d := range []string{projDir, assetsDir, dataDir, configDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"mobile.html", "mobile.js", "mobile.css"} {
		if err := os.WriteFile(filepath.Join(assetsDir, name), []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. CLI project set & show.
	var out, errBuf bytes.Buffer
	if code := runCLI([]string{"project", "set", "--config-dir", configDir, "--data-dir", dataDir, "--socket", sockPath, "--dir", projDir, "--name", "LinuxDemo"}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("project set failed (%d): %s", code, errBuf.String())
	}
	out.Reset()
	if code := runCLI([]string{"project", "show", "--config-dir", configDir}, nil, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "LinuxDemo") {
		t.Fatalf("project show failed (%d): %s %s", code, out.String(), errBuf.String())
	}

	// 2. CLI doctor (read-only mode doesn't require codex CLI to pass).
	port := freeLoopbackPort(t)
	out.Reset()
	errBuf.Reset()
	if code := runCLI([]string{
		"doctor",
		"--origin", "https://linux.example",
		"--port", fmt.Sprint(port),
		"--config-dir", configDir,
		"--data-dir", dataDir,
		"--assets-dir", assetsDir,
		"--socket", sockPath,
	}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("doctor failed (%d): %s %s", code, out.String(), errBuf.String())
	}

	// 3. Start full headless daemon with loopback HTTP + Unix admin socket.
	cfg := serverConfig{
		Origin:      "https://linux.example",
		Port:        port,
		ConfigDir:   configDir,
		DataDir:     dataDir,
		AssetsDir:   assetsDir,
		SocketPath:  sockPath,
		CanWrite:    true,
		CodexBin:    "codex",
		TurnTimeout: 5 * time.Second,
	}
	rt, err := startDaemon(cfg, &stubTurnRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Shutdown()

	// Refusing project set while daemon is running.
	out.Reset()
	errBuf.Reset()
	if code := runCLI([]string{"project", "set", "--config-dir", configDir, "--socket", sockPath, "--dir", projDir}, nil, &out, &errBuf); code == 0 {
		t.Fatal("project set should fail while daemon is running")
	}

	// 4. CLI status over Unix socket.
	out.Reset()
	errBuf.Reset()
	if code := runCLI([]string{"status", "--socket", sockPath}, nil, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "LinuxDemo") {
		t.Fatalf("status failed (%d): %s %s", code, out.String(), errBuf.String())
	}

	// 5. CLI device invite + simulated phone pair + CLI device approve + list + revoke.
	out.Reset()
	errBuf.Reset()
	if code := runCLI([]string{"device", "invite", "--socket", sockPath}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("invite failed (%d): %s", code, errBuf.String())
	}
	_, inviteTok, ok := strings.Cut(out.String(), "#invite=")
	if !ok {
		t.Fatalf("missing invite url in output: %s", out.String())
	}
	inviteTok = strings.TrimSpace(strings.Split(inviteTok, "\n")[0])

	// Phone posts /remote/v1/pair over real loopback TCP listener.
	req, err := http.NewRequest(http.MethodPost, "http://"+rt.addr+"/remote/v1/pair", strings.NewReader(fmt.Sprintf(`{"invite":%q}`, inviteTok)))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "linux.example"
	req.Header.Set("Origin", "https://linux.example")
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("real loopback pair got %d", resp.StatusCode)
	}
	var pairRes struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pairRes); err != nil || len(pairRes.Code) != 6 {
		t.Fatalf("bad pair response: %v %+v", err, pairRes)
	}

	// Terminal approve via CLI.
	out.Reset()
	errBuf.Reset()
	if code := runCLI([]string{"device", "approve", "--socket", sockPath, pairRes.Code}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("approve failed (%d): %s", code, errBuf.String())
	}

	// CLI device list.
	out.Reset()
	errBuf.Reset()
	if code := runCLI([]string{"device", "list", "--socket", sockPath}, nil, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "dev_") {
		t.Fatalf("device list failed (%d): %s %s", code, out.String(), errBuf.String())
	}

	// CLI device revoke --all.
	out.Reset()
	errBuf.Reset()
	if code := runCLI([]string{"device", "revoke", "--socket", sockPath, "--all"}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("device revoke failed (%d): %s", code, errBuf.String())
	}
	st, err := newAdminClient(sockPath).DeviceStatus(context.Background())
	if err != nil || st.DeviceCount != 0 {
		t.Fatalf("expected 0 devices after revoke, got %+v err=%v", st, err)
	}

	// 6. Interactive terminal pairing (`orvix device pair`) with live phone exchange + terminal confirm.
	pairOutR, pairOutW := newSyncBuffer(), newSyncBuffer()
	pairDone := make(chan int, 1)
	go func() {
		pairDone <- runCLI([]string{"device", "pair", "--socket", sockPath}, strings.NewReader("y\n"), pairOutR, pairOutW)
	}()

	// Wait for invite URL to appear on stdout, then simulate mobile posting /remote/v1/pair.
	var interactiveInvite string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, after, ok := strings.Cut(pairOutR.String(), "#invite="); ok {
			interactiveInvite = strings.TrimSpace(strings.Split(after, "\n")[0])
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if interactiveInvite == "" {
		t.Fatalf("interactive pair did not emit invite url: %s %s", pairOutR.String(), pairOutW.String())
	}
	req2, err := http.NewRequest(http.MethodPost, "http://"+rt.addr+"/remote/v1/pair", strings.NewReader(fmt.Sprintf(`{"invite":%q}`, interactiveInvite)))
	if err != nil {
		t.Fatal(err)
	}
	req2.Host = "linux.example"
	req2.Header.Set("Origin", "https://linux.example")
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := (&http.Client{Timeout: 3 * time.Second}).Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("interactive phone pair got %d", resp2.StatusCode)
	}
	select {
	case code := <-pairDone:
		if code != 0 {
			t.Fatalf("interactive pair exited %d: out=%s err=%s", code, pairOutR.String(), pairOutW.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("interactive pair timed out")
	}
	st2, err := newAdminClient(sockPath).DeviceStatus(context.Background())
	if err != nil || st2.DeviceCount != 1 {
		t.Fatalf("expected 1 device after interactive pair, got %+v err=%v", st2, err)
	}
}

type syncBuffer struct {
	ch chan struct{}
	b  bytes.Buffer
}

func newSyncBuffer() *syncBuffer {
	s := &syncBuffer{ch: make(chan struct{}, 1)}
	s.ch <- struct{}{}
	return s
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	<-s.ch
	defer func() { s.ch <- struct{}{} }()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	<-s.ch
	defer func() { s.ch <- struct{}{} }()
	return s.b.String()
}
