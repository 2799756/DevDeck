package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestHelperFakeCodex runs as a real subprocess simulating `codex app-server` JSON-RPC over stdio.
// It never calls any real AI model.
func TestHelperFakeCodex(t *testing.T) {
	if os.Getenv("ORVIX_TEST_HELPER_CODEX") != "1" {
		return
	}
	mode := os.Getenv("ORVIX_TEST_CODEX_MODE")
	cwd, _ := os.Getwd()
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	enc := json.NewEncoder(os.Stdout)

	send := func(v any) {
		_ = enc.Encode(v)
	}

	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			send(rpcObject{"id": req.ID, "result": rpcObject{"ok": true}})
		case "initialized":
			// notification
		case "thread/start", "thread/resume":
			var p struct {
				Cwd            string `json:"cwd"`
				Sandbox        string `json:"sandbox"`
				ApprovalPolicy string `json:"approvalPolicy"`
				ThreadID       string `json:"threadId"`
				Model          string `json:"model"`
			}
			_ = json.Unmarshal(req.Params, &p)

			if mode == "missing_thread" && req.Method == "thread/resume" {
				send(rpcObject{"id": req.ID, "error": rpcObject{"message": "no rollout found"}})
				continue
			}

			sandboxType := "workspaceWrite"
			if p.Sandbox == "read-only" {
				sandboxType = "readOnly"
			}
			approval := p.ApprovalPolicy
			respCwd := cwd
			if mode == "bad_sandbox" {
				sandboxType = "dangerFullAccess"
			}
			if mode == "bad_approval" {
				approval = "on-request"
			}
			if mode == "bad_cwd" {
				respCwd = filepath.Dir(cwd)
			}
			tid := p.ThreadID
			if tid == "" {
				tid = "th_fake_1"
			}
			send(rpcObject{
				"id": req.ID,
				"result": rpcObject{
					"thread":         rpcObject{"id": tid, "cwd": respCwd},
					"model":          p.Model,
					"sandbox":        rpcObject{"type": sandboxType},
					"approvalPolicy": approval,
				},
			})

		case "turn/start":
			var p struct {
				ThreadID string `json:"threadId"`
				Input    []struct {
					Text string `json:"text"`
				} `json:"input"`
			}
			_ = json.Unmarshal(req.Params, &p)
			turnID := "turn_1"
			send(rpcObject{"id": req.ID, "result": rpcObject{"turn": rpcObject{"id": turnID}}})

			if mode == "hang" {
				// Stay alive until interrupted or signaled.
				send(rpcObject{
					"method": "item/agentMessage/delta",
					"params": rpcObject{"threadId": p.ThreadID, "turnId": turnID, "delta": "等待停止中"},
				})
				for sc.Scan() {
					var inner struct {
						ID     json.RawMessage `json:"id"`
						Method string          `json:"method"`
					}
					if json.Unmarshal(sc.Bytes(), &inner) == nil && inner.Method == "turn/interrupt" {
						send(rpcObject{"id": inner.ID, "result": rpcObject{"ok": true}})
						send(rpcObject{
							"method": "turn/completed",
							"params": rpcObject{"threadId": p.ThreadID, "turn": rpcObject{"id": turnID, "status": "interrupted"}},
						})
						os.Exit(0)
					}
				}
				os.Exit(0)
			}

			if mode == "approval_probe" {
				// Send a server-initiated approval request and ensure client rejects it with -32601.
				send(rpcObject{
					"id":     777,
					"method": "item/commandExecution/requestApproval",
					"params": rpcObject{"threadId": p.ThreadID, "turnId": turnID, "command": "rm -rf /"},
				})
				if !sc.Scan() {
					os.Exit(2)
				}
				var rej struct {
					ID    json.RawMessage `json:"id"`
					Error *struct {
						Code int `json:"code"`
					} `json:"error"`
				}
				if json.Unmarshal(sc.Bytes(), &rej) != nil || rej.Error == nil || rej.Error.Code != -32601 {
					fmt.Fprintln(os.Stderr, "client did not reject server request")
					os.Exit(3)
				}
			}

			if mode == "check_env" {
				if os.Getenv("ORVIX_SECRET_SHOULD_NOT_LEAK") != "" || os.Getenv("UNRELATED_HOST_SECRET") != "" {
					send(rpcObject{
						"method": "turn/completed",
						"params": rpcObject{"threadId": p.ThreadID, "turn": rpcObject{"id": turnID, "status": "failed", "error": rpcObject{"message": "env leaked"}}},
					})
					os.Exit(0)
				}
			}

			prompt := ""
			if len(p.Input) > 0 {
				prompt = p.Input[0].Text
			}
			send(rpcObject{
				"method": "item/agentMessage/delta",
				"params": rpcObject{"threadId": p.ThreadID, "turnId": turnID, "delta": "收到："},
			})
			reply := "回复:" + prompt + "|thread:" + p.ThreadID
			send(rpcObject{
				"method": "item/completed",
				"params": rpcObject{
					"threadId": p.ThreadID,
					"turnId":   turnID,
					"item":     rpcObject{"type": "agentMessage", "phase": "final_answer", "text": reply},
				},
			})
			send(rpcObject{
				"method": "turn/completed",
				"params": rpcObject{"threadId": p.ThreadID, "turn": rpcObject{"id": turnID, "status": "completed"}},
			})
			os.Exit(0)
		}
	}
	os.Exit(0)
}

func newFakeCodexRunner(t *testing.T, mode string) (*codexExecRunner, verifiedProject) {
	t.Helper()
	projDir := filepath.Join(t.TempDir(), "我的 项目")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	proj, err := resolveProjectDir(projDir, "p1", "我的 项目")
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := &codexExecRunner{
		binPath:   exe,
		args:      []string{"-test.run=^TestHelperFakeCodex$"},
		extraEnv:  []string{"ORVIX_TEST_HELPER_CODEX=1", "ORVIX_TEST_CODEX_MODE=" + mode},
		stopGrace: 500 * time.Millisecond,
	}
	return r, proj
}

func TestCodexRunnerStreamingResumeAndEnvSanitization(t *testing.T) {
	t.Setenv("ORVIX_SECRET_SHOULD_NOT_LEAK", "top-secret")
	t.Setenv("UNRELATED_HOST_SECRET", "also-secret")

	runner, proj := newFakeCodexRunner(t, "check_env")
	var deltas []string
	res1, err := runner.RunTurn(context.Background(), codexTurnRequest{
		Project: proj,
		Prompt:  "第一条消息",
		Sandbox: "workspace-write",
		OnDelta: func(p string) { deltas = append(deltas, p) },
	})
	if err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}
	if res1.ThreadID != "th_fake_1" || res1.Text != "回复:第一条消息|thread:th_fake_1" || len(deltas) == 0 {
		t.Fatalf("unexpected turn 1 result: %+v deltas=%v", res1, deltas)
	}

	res2, err := runner.RunTurn(context.Background(), codexTurnRequest{
		Project: proj,
		Prompt:  "继续追问",
		Thread:  res1.ThreadID,
		Sandbox: "read-only",
	})
	if err != nil {
		t.Fatalf("turn 2 resume failed: %v", err)
	}
	if res2.ThreadID != "th_fake_1" || res2.Text != "回复:继续追问|thread:th_fake_1" {
		t.Fatalf("unexpected turn 2 result: %+v", res2)
	}
}

func TestCodexRunnerMissingThreadFallback(t *testing.T) {
	runner, proj := newFakeCodexRunner(t, "missing_thread")
	res, err := runner.RunTurn(context.Background(), codexTurnRequest{
		Project: proj,
		Prompt:  "恢复失败应新建线程",
		Thread:  "th_stale",
		Sandbox: "workspace-write",
	})
	if err != nil {
		t.Fatalf("fallback failed: %v", err)
	}
	if res.ThreadID != "th_fake_1" {
		t.Fatalf("expected fresh thread id, got %+v", res)
	}
}

func TestCodexRunnerSecurityPolicyEnforcement(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    string
		wantErr string
	}{
		{"sandbox_escalation", "bad_sandbox", "沙箱"},
		{"approval_mismatch", "bad_approval", "免审批"},
		{"cwd_mismatch", "bad_cwd", "目录"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, proj := newFakeCodexRunner(t, tc.mode)
			_, err := runner.RunTurn(context.Background(), codexTurnRequest{
				Project: proj,
				Prompt:  "test",
				Sandbox: "workspace-write",
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	// Reject danger-full-access directly in config validation.
	runner, proj := newFakeCodexRunner(t, "normal")
	if _, err := runner.RunTurn(context.Background(), codexTurnRequest{
		Project: proj,
		Prompt:  "test",
		Sandbox: "danger-full-access",
	}); err == nil {
		t.Fatal("danger-full-access should be rejected")
	}

	// Server-initiated approval RPC must be rejected with -32601.
	probeRunner, proj2 := newFakeCodexRunner(t, "approval_probe")
	res, err := probeRunner.RunTurn(context.Background(), codexTurnRequest{
		Project: proj2,
		Prompt:  "probe",
		Sandbox: "workspace-write",
	})
	if err != nil || !strings.Contains(res.Text, "probe") {
		t.Fatalf("approval_probe failed: %v %+v", err, res)
	}
}

func TestCodexRunnerGracefulStop(t *testing.T) {
	runner, proj := newFakeCodexRunner(t, "hang")
	ctx, cancel := context.WithCancel(context.Background())
	gotDelta := make(chan struct{}, 1)
	go func() {
		<-gotDelta
		cancel()
	}()
	start := time.Now()
	_, err := runner.RunTurn(ctx, codexTurnRequest{
		Project: proj,
		Prompt:  "long task",
		Sandbox: "workspace-write",
		OnDelta: func(string) {
			select {
			case gotDelta <- struct{}{}:
			default:
			}
		},
	})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("stop took too long: %v", time.Since(start))
	}
}

func TestCodexBinaryInsideProjectRejected(t *testing.T) {
	projDir := t.TempDir()
	binName := "codex"
	if runtime.GOOS == "windows" {
		binName = "codex.exe"
	}
	fakeBin := filepath.Join(projDir, binName)
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\necho pwn\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveCodexBinary(fakeBin, projDir); err == nil {
		t.Fatal("should refuse executing codex binary inside project workspace")
	}
}

func TestDaemonShutdownCleansActiveCodexSubprocess(t *testing.T) {
	base, err := os.MkdirTemp("", "orvix-shut-")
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

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runner := &codexExecRunner{
		binPath:   exe,
		args:      []string{"-test.run=^TestHelperFakeCodex$"},
		extraEnv:  []string{"ORVIX_TEST_HELPER_CODEX=1", "ORVIX_TEST_CODEX_MODE=hang"},
		stopGrace: 500 * time.Millisecond,
	}

	port := freeLoopbackPort(t)
	cfg := serverConfig{
		Origin:          "https://shut.example",
		Port:            port,
		ProjectID:       "p1",
		ProjectName:     "ShutDemo",
		ProjectDir:      projDir,
		AssetsDir:       assetsDir,
		DataDir:         dataDir,
		ConfigDir:       configDir,
		SocketPath:      sockPath,
		CanWrite:        true,
		CodexBin:        exe,
		CodexSandbox:    "workspace-write",
		TurnTimeout:     30 * time.Second,
		ShutdownTimeout: 5 * time.Second,
	}
	rt, err := startDaemon(cfg, runner)
	if err != nil {
		t.Fatal(err)
	}

	inv, _, err := rt.auth.CreateInvite(true)
	if err != nil {
		t.Fatal(err)
	}
	code, tok, status := rt.auth.ExchangeInvite(inv)
	if status != 200 {
		t.Fatalf("exchange %d", status)
	}
	if _, err := rt.auth.Approve(code); err != nil {
		t.Fatal(err)
	}
	dev, ok := rt.auth.Authenticate(tok)
	if !ok {
		t.Fatal("auth failed")
	}

	sid, st, errMsg := rt.engine.ExecuteCommand(dev, commandRequest{
		RequestID: "shut-run-1",
		Action:    "new",
		Text:      "block until shutdown",
	})
	if st != 200 || sid != "1" {
		t.Fatalf("execute failed: %d %s", st, errMsg)
	}

	// Wait briefly so the fake codex subprocess starts and emits initial delta.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		views := rt.engine.SessionViews("1")
		if len(views) == 1 && len(views[0].Messages) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	start := time.Now()
	rt.Shutdown()
	if time.Since(start) > 4*time.Second {
		t.Fatalf("daemon shutdown took too long: %v", time.Since(start))
	}

	// Instance lock must be released and session persisted as stopped.
	lock, err := acquireInstanceLock(dataDir)
	if err != nil {
		t.Fatalf("lock not released after shutdown: %v", err)
	}
	_ = lock.Release()

	reloaded, err := newStateStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	rec := reloaded.sessions["1"]
	if rec == nil || rec.Status != "已停止" {
		t.Fatalf("expected stopped session after graceful shutdown, got %+v", rec)
	}
	op := reloaded.ops[opKey(dev.ID, "shut-run-1")]
	if op == nil || op.Status != "stopped" {
		t.Fatalf("expected stopped op after graceful shutdown, got %+v", op)
	}
}
