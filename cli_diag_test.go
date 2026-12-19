package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestCLIDiagnoseIndependentTimeout 验证三个 CLI 诊断拥有独立超时，单个慢客户端不会连累其余客户端。
func TestCLIDiagnoseIndependentTimeout(t *testing.T) {
	if cliDiagnoseTimeout != 15*time.Second {
		t.Fatalf("默认单 CLI 诊断超时应为 15s，实际：%v", cliDiagnoseTimeout)
	}
	oldTimeout, oldAgent := cliDiagnoseTimeout, cliDiagnoseAgent
	defer func() {
		cliDiagnoseTimeout = oldTimeout
		cliDiagnoseAgent = oldAgent
	}()
	cliDiagnoseTimeout = 120 * time.Millisecond

	var mu sync.Mutex
	ctxs := make(map[string]context.Context, 3)
	deadlines := make(map[string]time.Time, 3)
	fastDone := make(chan struct{}, 2)

	cliDiagnoseAgent = func(ctx context.Context, dir, agent string, h *codexHelper) cliDiagnostic {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Errorf("%s 缺少独立截止时间", agent)
		}
		mu.Lock()
		ctxs[agent] = ctx
		deadlines[agent] = dl
		mu.Unlock()

		if agent == "Codex" {
			<-ctx.Done()
			d := cliDiagnostic{Agent: agent, Installed: true, Version: "0.179.0", Compatible: true}
			finalizeAgentDiagnostic(&d, ctx.Err(), ctx.Err())
			return d
		}
		fastDone <- struct{}{}
		return cliDiagnostic{Agent: agent, Installed: true, Version: "1.0.0", Compatible: true, LoginStatus: "ready"}
	}

	results := diagnoseCLI(t.Context(), t.TempDir(), nil)
	if len(results) != 3 {
		t.Fatalf("预期返回 3 条诊断结果，实际：%d", len(results))
	}
	wantOrder := []string{"Codex", "Claude Code", "Antigravity"}
	for i, want := range wantOrder {
		if results[i].Agent != want {
			t.Fatalf("诊断结果顺序错误[%d]：期望 %q，实际 %q", i, want, results[i].Agent)
		}
	}
	if ctxs["Codex"] == ctxs["Claude Code"] || ctxs["Codex"] == ctxs["Antigravity"] || ctxs["Claude Code"] == ctxs["Antigravity"] {
		t.Fatal("三个 CLI 不应共享同一个 context")
	}
	if results[0].Error != "" || !results[0].Compatible || results[0].Advice != cliDiagTimeoutAdvice {
		t.Fatalf("Codex 超时降级异常：%+v", results[0])
	}
	for _, idx := range []int{1, 2} {
		if results[idx].Error != "" || !results[idx].Compatible || results[idx].LoginStatus != "ready" {
			t.Fatalf("%s 不应受 Codex 超时影响：%+v", results[idx].Agent, results[idx])
		}
	}
	if len(fastDone) != 2 {
		t.Fatalf("其余 CLI 未并发完成：%d", len(fastDone))
	}
}

// TestCLIDiagnoseAgentTimeoutAfterVersion 验证已识别版本后后续账号/模型探测超时不报整体错误，而真正异常仍返回错误。
func TestCLIDiagnoseAgentTimeoutAfterVersion(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"PATH", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, dir)
	}
	codexExe := filepath.Join(dir, "codex.exe")
	claudeExe := filepath.Join(dir, "claude.exe")
	agyExe := filepath.Join(dir, "agy.exe")
	for _, exe := range []string{codexExe, claudeExe, agyExe} {
		if err := os.WriteFile(exe, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	original := currentSettings()
	defer storeSettings(original)
	settings := original
	settings.Agent.CLIPaths = map[string]string{
		"Codex":       codexExe,
		"Claude Code": claudeExe,
		"Antigravity": agyExe,
	}
	storeSettings(settings)

	oldRun, oldClaude := cliRun, cliProbeClaude
	defer func() {
		cliRun = oldRun
		cliProbeClaude = oldClaude
	}()

	versions := map[string]string{
		codexExe:  "codex-cli 0.179.0",
		claudeExe: "2.1.81 (Claude Code)",
		agyExe:    "agy 1.2.3",
	}
	cliRun = func(ctx context.Context, args []string, dir, prompt string) (string, error) {
		if v, ok := versions[args[0]]; ok {
			return v, nil
		}
		return "", errors.New("unexpected cli")
	}

	t.Run("CodexModelsTimeout", func(t *testing.T) {
		parent, cancelParent := context.WithCancel(t.Context())
		defer cancelParent()
		h := newCodexHelper(parent, time.Minute, func(server context.Context, serve func(*codexRPC) error) error {
			<-server.Done()
			return server.Err()
		})
		defer func() { cancelParent(); <-h.done }()

		ctx, cancel := context.WithTimeout(withInstances(t.Context(), filepath.Join(dir, "codex-home"), ""), 50*time.Millisecond)
		defer cancel()
		d := diagnoseAgent(ctx, dir, "Codex", h)
		if !d.Installed || d.Version != "0.179.0" || !d.Compatible || d.Error != "" || d.Advice != cliDiagTimeoutAdvice {
			t.Fatalf("Codex 模型探测超时结果异常：%+v", d)
		}
	})

	t.Run("CodexAccountReadTimeout", func(t *testing.T) {
		parent, cancelParent := context.WithCancel(t.Context())
		defer cancelParent()
		h := newCodexHelper(parent, time.Minute, func(server context.Context, serve func(*codexRPC) error) error {
			pr, pw := io.Pipe()
			defer pr.Close()
			go func() {
				defer pw.Close()
				_, _ = io.WriteString(pw, `{"id":2,"result":{"data":[]}}`+"\n")
				<-server.Done()
			}()
			c := &codexRPC{scan: bufio.NewScanner(pr), out: json.NewEncoder(io.Discard)}
			return serve(c)
		})
		defer func() { cancelParent(); <-h.done }()

		ctx, cancel := context.WithTimeout(withInstances(t.Context(), filepath.Join(dir, "codex-home"), ""), 60*time.Millisecond)
		defer cancel()
		d := diagnoseAgent(ctx, dir, "Codex", h)
		if !d.Installed || d.Version != "0.179.0" || !d.Compatible || d.Error != "" || d.Advice != cliDiagTimeoutAdvice {
			t.Fatalf("Codex 账户探测超时结果异常：%+v", d)
		}
	})

	t.Run("ClaudeProbeTimeout", func(t *testing.T) {
		cliProbeClaude = func(ctx context.Context, dir, home string) (agentHealth, error) {
			<-ctx.Done()
			return agentHealth{}, ctx.Err()
		}
		ctx, cancel := context.WithTimeout(withInstances(t.Context(), "", filepath.Join(dir, "claude-home")), 50*time.Millisecond)
		defer cancel()
		d := diagnoseAgent(ctx, dir, "Claude Code", nil)
		if !d.Installed || d.Version != "2.1.81" || !d.Compatible || d.Error != "" || d.Advice != cliDiagTimeoutAdvice {
			t.Fatalf("Claude 登录探测超时结果异常：%+v", d)
		}
	})

	t.Run("VersionFailureStillSetsError", func(t *testing.T) {
		prev := cliRun
		defer func() { cliRun = prev }()
		cliRun = func(ctx context.Context, args []string, dir, prompt string) (string, error) {
			return "", errors.New("exit status 1")
		}
		d := diagnoseAgent(t.Context(), dir, "Codex", nil)
		if !d.Installed || d.Version != "" || d.Compatible || d.Error == "" {
			t.Fatalf("--version 失败应报告错误：%+v", d)
		}
	})

	t.Run("AntigravityACPHandshakeFailureStillSetsError", func(t *testing.T) {
		d := diagnoseAgent(t.Context(), dir, "Antigravity", nil)
		if !d.Installed || d.Version != "1.2.3" || d.Compatible || d.Error != "Antigravity ACP 握手失败" {
			t.Fatalf("ACP 握手失败应报告不兼容错误：%+v", d)
		}
	})

	t.Run("MissingCLIStillSetsError", func(t *testing.T) {
		empty := t.TempDir()
		s := settings
		s.Agent.CLIPaths = nil
		storeSettings(s)
		t.Setenv("PATH", empty)
		d := diagnoseAgent(t.Context(), empty, "Codex", nil)
		if d.Installed || d.Compatible || d.Error != "未找到客户端" {
			t.Fatalf("未安装 CLI 应报告缺失错误：%+v", d)
		}
	})
}

// TestCLIFinalizeDiagnosticTimeoutAndErrors 验证超时降级与非超时兼容错误的边界处理。
func TestCLIFinalizeDiagnosticTimeoutAndErrors(t *testing.T) {
	ready := cliDiagnostic{Agent: "Codex", Installed: true, Version: "0.179.0", Compatible: true}
	finalizeAgentDiagnostic(&ready, context.DeadlineExceeded, context.DeadlineExceeded)
	if ready.Error != "" || !ready.Compatible || ready.Advice != cliDiagTimeoutAdvice {
		t.Fatalf("已读出版本时超时应保持兼容并更新提示：%+v", ready)
	}

	noVersion := cliDiagnostic{Agent: "Codex", Installed: true}
	finalizeAgentDiagnostic(&noVersion, context.DeadlineExceeded, context.DeadlineExceeded)
	if noVersion.Error != "诊断超时或已取消" || noVersion.Compatible {
		t.Fatalf("未读出版本时超时应保留错误：%+v", noVersion)
	}

	incompatible := cliDiagnostic{Agent: "Codex", Installed: true, Version: "0.179.0", Compatible: true}
	finalizeAgentDiagnostic(&incompatible, errors.New("rpc unsupported"), nil)
	if incompatible.Error != "无法验证 CLI 兼容性" || incompatible.Compatible || strings.Contains(incompatible.Error, "rpc") {
		t.Fatalf("非超时协议异常应报告不兼容且脱敏：%+v", incompatible)
	}
}
