package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxCodexLineBytes   = 16 << 20
	maxCodexOutputBytes = 2 << 20
	maxCodexStderrBytes = 8 << 10
	codexStopGrace      = 3 * time.Second
)

type codexTurnRequest struct {
	Project  verifiedProject
	Prompt   string
	Thread   string
	Sandbox  string // "read-only" or "workspace-write"
	Model    string
	Effort   string
	OnDelta  func(partial string)
	OnThread func(threadID string)
}

type codexTurnResult struct {
	Text     string
	ThreadID string
	Model    string
}

type turnRunner interface {
	RunTurn(ctx context.Context, req codexTurnRequest) (codexTurnResult, error)
}

type codexExecRunner struct {
	binPath   string
	args      []string // defaults to ["app-server"]
	extraEnv  []string // internal test hook only
	stopGrace time.Duration
}

func newCodexExecRunner(binPath string) *codexExecRunner {
	return &codexExecRunner{
		binPath:   binPath,
		args:      []string{"app-server"},
		stopGrace: codexStopGrace,
	}
}

// resolveCodexBinary locates the Codex CLI executable without invoking a shell and
// refuses any binary residing inside the untrusted project workspace.
func resolveCodexBinary(configured, projectDir string) (string, error) {
	name := strings.TrimSpace(configured)
	if name == "" {
		name = "codex"
	}
	if strings.ContainsAny(name, "\x00\r\n;|&$`") {
		return "", errors.New("Codex 可执行路径包含非法字符")
	}

	var found string
	var err error
	if filepath.IsAbs(name) {
		found = name
	} else {
		if strings.ContainsAny(name, `/\`) {
			return "", errors.New("Codex 可执行路径必须是命令名或绝对路径")
		}
		found, err = exec.LookPath(name)
		if err != nil {
			if home, hErr := os.UserHomeDir(); hErr == nil && filepath.IsAbs(home) {
				for _, candidate := range []string{
					filepath.Join(home, ".local", "bin", name),
					filepath.Join(home, ".npm-global", "bin", name),
					filepath.Join("/usr/local/bin", name),
				} {
					if info, sErr := os.Stat(candidate); sErr == nil && isExecutableFile(info) {
						found = candidate
						err = nil
						break
					}
				}
			}
		}
		if err != nil {
			return "", fmt.Errorf("未找到 Codex CLI（%s）：%w", name, err)
		}
	}

	resolved, err := filepath.EvalSymlinks(found)
	if err != nil {
		return "", fmt.Errorf("无法解析 Codex 可执行文件：%w", err)
	}
	resolved = filepath.Clean(resolved)
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("无法访问 Codex 可执行文件：%w", err)
	}
	if !isExecutableFile(info) {
		return "", errors.New("指定的 Codex 路径不是可执行文件")
	}
	if projectDir != "" && (isWithinDir(found, projectDir) || isWithinDir(resolved, projectDir)) {
		return "", errors.New("安全策略禁止执行位于项目目录内的 Codex 可执行文件")
	}
	return resolved, nil
}

// buildCodexEnv constructs a minimal allowlisted environment for the Codex child process.
// Daemon configuration (ORVIX_*) and unrelated host secrets are excluded.
func buildCodexEnv(extra []string) []string {
	allow := []string{
		"PATH", "HOME", "USER", "LOGNAME", "SHELL",
		"LANG", "LC_ALL", "LC_CTYPE",
		"TMPDIR", "TEMP", "TMP",
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR",
		"CODEX_HOME",
		"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_ORG_ID", "OPENAI_PROJECT_ID",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
		"SSL_CERT_FILE", "SSL_CERT_DIR",
		"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL",
		"SYSTEMROOT", "COMSPEC", "WINDIR",
	}
	var env []string
	hasPath := false
	for _, key := range allow {
		if val, ok := os.LookupEnv(key); ok && val != "" {
			if key == "PATH" {
				hasPath = true
			}
			env = append(env, key+"="+val)
		}
	}
	if !hasPath {
		defaultPath := "/usr/local/bin:/usr/bin:/bin"
		if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
			defaultPath = filepath.Join(home, ".local", "bin") + ":" + defaultPath
		}
		env = append(env, "PATH="+defaultPath)
	}
	env = append(env, "TERM=dumb", "NO_COLOR=1", "CI=1")
	env = append(env, extra...)
	return env
}

type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		return len(p), nil
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	overflow := len(b.buf) + len(p) - b.max
	if overflow > 0 {
		b.buf = append(b.buf[:0], b.buf[overflow:]...)
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

type rpcObject map[string]any

type codexFrame struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type codexConn struct {
	scan  *bufio.Scanner
	outMu sync.Mutex
	out   *json.Encoder
}

func newCodexConn(r io.Reader, w io.Writer) *codexConn {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxCodexLineBytes)
	return &codexConn{
		scan: sc,
		out:  json.NewEncoder(w),
	}
}

func (c *codexConn) write(v any) error {
	c.outMu.Lock()
	defer c.outMu.Unlock()
	return c.out.Encode(v)
}

func (c *codexConn) read() (codexFrame, error) {
	var frame codexFrame
	if !c.scan.Scan() {
		if err := c.scan.Err(); err != nil {
			return frame, err
		}
		return frame, errors.New("Codex App Server 已断开，请检查 CLI 版本和登录状态")
	}
	err := json.Unmarshal(c.scan.Bytes(), &frame)
	return frame, err
}

func (c *codexConn) reject(id json.RawMessage) error {
	return c.write(rpcObject{
		"id":    id,
		"error": rpcObject{"code": -32601, "message": "Unsupported request"},
	})
}

func (c *codexConn) request(id int, method string, params rpcObject, dest any) error {
	if err := c.write(rpcObject{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	wantID := fmt.Sprint(id)
	for {
		f, err := c.read()
		if err != nil {
			return err
		}
		if f.Method != "" && len(f.ID) > 0 {
			if err := c.reject(f.ID); err != nil {
				return err
			}
			continue
		}
		if strings.TrimSpace(string(f.ID)) != wantID {
			continue
		}
		if f.Error != nil {
			return fmt.Errorf("%s：%s", method, truncateRunes(remoteText(f.Error.Message), 512))
		}
		if dest != nil {
			return json.Unmarshal(f.Result, dest)
		}
		return nil
	}
}

func expectedSandboxType(sandbox string) (string, error) {
	switch sandbox {
	case "read-only":
		return "readOnly", nil
	case "workspace-write":
		return "workspaceWrite", nil
	default:
		return "", fmt.Errorf("拒绝不支持的沙箱策略 %q", sandbox)
	}
}

func canonicalDirMatch(reported, expected string) bool {
	if reported == "" {
		return true
	}
	rResolved, err := filepath.EvalSymlinks(reported)
	if err != nil {
		rResolved = filepath.Clean(reported)
	}
	eResolved, err := filepath.EvalSymlinks(expected)
	if err != nil {
		eResolved = filepath.Clean(expected)
	}
	return filepath.Clean(rResolved) == filepath.Clean(eResolved)
}

func (r *codexExecRunner) RunTurn(ctx context.Context, req codexTurnRequest) (codexTurnResult, error) {
	if err := req.Project.verifyIntact(); err != nil {
		return codexTurnResult{}, err
	}
	sandbox, err := validateSandboxMode(req.Sandbox)
	if err != nil {
		return codexTurnResult{}, err
	}
	expectedSandbox, err := expectedSandboxType(sandbox)
	if err != nil {
		return codexTurnResult{}, err
	}
	if err := validateModelName(req.Model); err != nil {
		return codexTurnResult{}, err
	}
	if err := validateEffort(req.Effort); err != nil {
		return codexTurnResult{}, err
	}
	bin, err := resolveCodexBinary(r.binPath, req.Project.Dir)
	if err != nil {
		return codexTurnResult{}, err
	}

	args := r.args
	if len(args) == 0 {
		args = []string{"app-server"}
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = req.Project.Dir
	cmd.Env = buildCodexEnv(r.extraEnv)
	configureChildProcess(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return codexTurnResult{}, fmt.Errorf("创建 Codex 标准输入失败：%w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return codexTurnResult{}, fmt.Errorf("创建 Codex 标准输出失败：%w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return codexTurnResult{}, fmt.Errorf("创建 Codex 标准错误失败：%w", err)
	}

	if err := cmd.Start(); err != nil {
		return codexTurnResult{}, fmt.Errorf("启动 Codex 进程失败：%w", err)
	}

	stderrBuf := &tailBuffer{max: maxCodexStderrBytes}
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(stderrBuf, stderrPipe)
	}()

	conn := newCodexConn(stdout, stdin)

	var stateMu sync.Mutex
	var activeThreadID, activeTurnID string

	processDone := make(chan struct{})
	runFinished := make(chan struct{})
	var waitOnce sync.Once
	reap := func() {
		waitOnce.Do(func() {
			_ = cmd.Wait()
			close(processDone)
		})
	}

	grace := r.stopGrace
	if grace <= 0 {
		grace = codexStopGrace
	}

	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-runFinished:
			_ = stdin.Close()
			// Wait briefly for graceful exit after closing stdin before signaling process group.
			t := time.NewTimer(500 * time.Millisecond)
			select {
			case <-processDone:
				t.Stop()
				return
			case <-t.C:
			}
			terminateProcessGroup(cmd, processDone, grace)
		case <-ctx.Done():
			stateMu.Lock()
			tid, turnID := activeThreadID, activeTurnID
			stateMu.Unlock()
			if tid != "" && turnID != "" {
				_ = conn.write(rpcObject{
					"id":     99,
					"method": "turn/interrupt",
					"params": rpcObject{"threadId": tid, "turnId": turnID},
				})
				t := time.NewTimer(500 * time.Millisecond)
				select {
				case <-processDone:
					t.Stop()
					return
				case <-t.C:
				}
			}
			_ = stdin.Close()
			terminateProcessGroup(cmd, processDone, grace)
		}
	}()

	defer func() {
		close(runFinished)
		// Drain stdout so process cannot block on pipe write before exiting.
		_, _ = io.Copy(io.Discard, stdout)
		<-stderrDone
		reap()
		<-watcherDone
	}()

	// 1. JSON-RPC Handshake.
	initParams := rpcObject{
		"clientInfo": rpcObject{"name": "orvix-linux", "title": "Orvix Linux", "version": "1.0.0"},
	}
	if err := conn.request(1, "initialize", initParams, nil); err != nil {
		return codexTurnResult{}, wrapCodexErr(ctx, err, stderrBuf)
	}
	if err := conn.write(rpcObject{"method": "initialized"}); err != nil {
		return codexTurnResult{}, wrapCodexErr(ctx, err, stderrBuf)
	}

	// 2. Open or resume thread with strict sandbox & never-approve policy.
	method := "thread/start"
	params := rpcObject{
		"cwd":            req.Project.Dir,
		"sandbox":        sandbox,
		"approvalPolicy": "never",
	}
	if req.Model != "" {
		params["model"] = req.Model
	}
	if req.Thread != "" {
		method = "thread/resume"
		params["threadId"] = req.Thread
		params["excludeTurns"] = true
	}

	var started struct {
		Thread struct {
			ID  string `json:"id"`
			Cwd string `json:"cwd"`
		} `json:"thread"`
		Model   string `json:"model"`
		Sandbox struct {
			Type string `json:"type"`
		} `json:"sandbox"`
		ApprovalPolicy json.RawMessage `json:"approvalPolicy"`
	}

	if err := conn.request(2, method, params, &started); err != nil {
		msg := strings.ToLower(err.Error())
		if method == "thread/resume" && (strings.Contains(msg, "no rollout found") || strings.Contains(msg, "thread not found")) {
			delete(params, "threadId")
			delete(params, "excludeTurns")
			req.Thread = ""
			if err = conn.request(5, "thread/start", params, &started); err != nil {
				return codexTurnResult{}, wrapCodexErr(ctx, err, stderrBuf)
			}
		} else {
			return codexTurnResult{}, wrapCodexErr(ctx, err, stderrBuf)
		}
	}

	// 3. Enforce strict security invariants returned by Codex server.
	if strings.TrimSpace(string(started.ApprovalPolicy)) != `"never"` {
		return codexTurnResult{}, errors.New("Codex 未采用受限免审批策略，已中止执行")
	}
	if started.Sandbox.Type != expectedSandbox {
		return codexTurnResult{}, fmt.Errorf("Codex 实际沙箱 %q 与受限策略 %q 不符，已中止执行", started.Sandbox.Type, expectedSandbox)
	}
	if !canonicalDirMatch(started.Thread.Cwd, req.Project.Dir) {
		return codexTurnResult{}, errors.New("Codex 会话目录与授权项目不符，已中止执行")
	}
	if started.Thread.ID == "" || (req.Thread != "" && req.Thread != started.Thread.ID) {
		return codexTurnResult{}, errors.New("Codex 线程标识不匹配")
	}
	if req.Model != "" && started.Model != "" && started.Model != req.Model {
		return codexTurnResult{}, fmt.Errorf("Codex 返回模型与固定配置不符，已中止执行")
	}

	threadID := started.Thread.ID
	stateMu.Lock()
	activeThreadID = threadID
	stateMu.Unlock()
	if req.OnThread != nil {
		req.OnThread(threadID)
	}

	// 4. Start turn (prompt passes only via JSON stdin, never argv).
	turnParams := rpcObject{
		"threadId": threadID,
		"input": []rpcObject{
			{"type": "text", "text": req.Prompt, "text_elements": []string{}},
		},
		"serviceTierForTurn": "default",
	}
	if req.Effort != "" {
		turnParams["effort"] = req.Effort
	}

	var turnResp struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := conn.request(3, "turn/start", turnParams, &turnResp); err != nil {
		return codexTurnResult{}, wrapCodexErr(ctx, err, stderrBuf)
	}
	if turnResp.Turn.ID == "" {
		return codexTurnResult{}, errors.New("Codex 未返回轮次编号")
	}

	turnID := turnResp.Turn.ID
	stateMu.Lock()
	activeTurnID = turnID
	stateMu.Unlock()

	// 5. Stream frames until turn/completed; reject all server-initiated interactive/permission requests.
	var partialBuf, answerBuf bytes.Buffer
	var lastEmit time.Time

	for {
		f, err := conn.read()
		if err != nil {
			return codexTurnResult{}, wrapCodexErr(ctx, err, stderrBuf)
		}
		// Reject any server-initiated RPC (approval / permission / tool request).
		if len(f.ID) > 0 && f.Method != "" {
			if err := conn.reject(f.ID); err != nil {
				return codexTurnResult{}, wrapCodexErr(ctx, err, stderrBuf)
			}
			continue
		}
		if len(f.ID) > 0 {
			continue
		}

		var p struct {
			ThreadID  string `json:"threadId"`
			TurnID    string `json:"turnId"`
			Delta     string `json:"delta"`
			WillRetry *bool  `json:"willRetry"`
			Error     *struct {
				Message        string `json:"message"`
				CodexErrorInfo string `json:"codexErrorInfo"`
			} `json:"error"`
			Item struct {
				Type  string `json:"type"`
				Text  string `json:"text"`
				Phase string `json:"phase"`
			} `json:"item"`
			Turn struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Items  []struct {
					Type  string `json:"type"`
					Text  string `json:"text"`
					Phase string `json:"phase"`
				} `json:"items"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"turn"`
		}
		if json.Unmarshal(f.Params, &p) != nil {
			continue
		}
		if p.ThreadID != "" && p.ThreadID != threadID {
			continue
		}
		if p.TurnID != "" && p.TurnID != turnID {
			continue
		}

		switch f.Method {
		case "error":
			if p.TurnID != turnID || p.Error == nil {
				continue
			}
			if p.WillRetry == nil || !*p.WillRetry {
				msg := strings.TrimSpace(p.Error.Message + " " + p.Error.CodexErrorInfo)
				return codexTurnResult{}, fmt.Errorf("Codex：%s", truncateRunes(remoteText(msg), 512))
			}

		case "item/agentMessage/delta":
			if p.Delta == "" {
				continue
			}
			if partialBuf.Len()+len(p.Delta) > maxCodexOutputBytes {
				return codexTurnResult{}, errors.New("Codex 回复超出容量限制")
			}
			partialBuf.WriteString(p.Delta)
			if req.OnDelta != nil && (lastEmit.IsZero() || time.Since(lastEmit) >= 80*time.Millisecond) {
				lastEmit = time.Now()
				req.OnDelta(partialBuf.String())
			}

		case "item/completed":
			if p.TurnID != turnID {
				continue
			}
			if p.Item.Type == "agentMessage" && p.Item.Phase != "commentary" {
				if p.Item.Phase == "final_answer" {
					answerBuf.Reset()
				}
				if answerBuf.Len() > 0 {
					answerBuf.WriteString("\n\n")
				}
				if answerBuf.Len()+len(p.Item.Text) > maxCodexOutputBytes {
					return codexTurnResult{}, errors.New("Codex 回复超出容量限制")
				}
				answerBuf.WriteString(p.Item.Text)
			}

		case "turn/completed":
			if p.Turn.ID != turnID {
				continue
			}
			if p.Turn.Error != nil {
				return codexTurnResult{}, fmt.Errorf("Codex：%s", truncateRunes(remoteText(p.Turn.Error.Message), 512))
			}
			if p.Turn.Status == "completed" {
				for i := len(p.Turn.Items) - 1; i >= 0; i-- {
					item := p.Turn.Items[i]
					if item.Type != "agentMessage" || item.Phase == "commentary" || strings.TrimSpace(item.Text) == "" {
						continue
					}
					if item.Phase == "final_answer" || answerBuf.Len() == 0 {
						if len(item.Text) > maxCodexOutputBytes {
							return codexTurnResult{}, errors.New("Codex 回复超出容量限制")
						}
						return codexTurnResult{Text: item.Text, ThreadID: threadID, Model: started.Model}, nil
					}
				}
				finalText := strings.TrimSpace(answerBuf.String())
				if finalText == "" {
					finalText = strings.TrimSpace(partialBuf.String())
				}
				if finalText != "" {
					return codexTurnResult{Text: finalText, ThreadID: threadID, Model: started.Model}, nil
				}
			}
			return codexTurnResult{}, fmt.Errorf("Codex 未返回完整回答（%s）", truncateRunes(remoteText(p.Turn.Status), 64))
		}
	}
}

func wrapCodexErr(ctx context.Context, err error, stderrBuf *tailBuffer) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if stderrBuf != nil {
		if tail := strings.TrimSpace(remoteText(stderrBuf.String())); tail != "" {
			return fmt.Errorf("%v（%s）", err, truncateRunes(tail, 256))
		}
	}
	return err
}
