package main

import (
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
	"sync/atomic"
	"testing"
	"time"
)

// localACPFixture 让真实 agy 只向回环地址发送合成测试数据，登录、配置和项目均使用临时目录。
func localACPFixture(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	if os.Getenv("ORVIX_TEST_AGY_ACP") != "1" {
		t.Skip("仅显式验证本地 Antigravity ACP")
	}
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", home)
	t.Setenv("LOCALAPPDATA", home)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("GEMINI_API_KEY", "orvix-local-test-only")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	base := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "settings.json"), []byte(`{"modelProvider":"gemini"}`), 0600); err != nil {
		t.Fatal(err)
	}
}

// localACPReply 模拟 Gemini 单个流式响应，覆盖工具结果和用量。
func localACPReply(w http.ResponseWriter, part rpcFields) {
	res := rpcFields{"candidates": []rpcFields{{"index": 0, "content": rpcFields{"role": "model", "parts": []rpcFields{part}}, "finishReason": "STOP"}},
		"usageMetadata": rpcFields{"promptTokenCount": 30, "candidatesTokenCount": 14, "totalTokenCount": 44, "thoughtsTokenCount": 4, "cachedContentTokenCount": 8}}
	data, _ := json.Marshal(res)
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: %s\n\n", data)
}

// TestLocalACPSession 在临时项目验证官方 CLI 的握手、配置、关闭和续接，不发送推理请求。
func TestLocalACPSession(t *testing.T) {
	localACPFixture(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "unexpected request", 400) })
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	diagnostic := diagnoseAgent(ctx, dir, "Antigravity", nil)
	if !diagnostic.Compatible || !strings.Contains(diagnostic.Advice, "ACP v1") {
		t.Fatalf("ACP 探测失败：%s %s", diagnostic.Error, diagnostic.Advice)
	}
	catalog, err := agyModels(ctx)
	if err != nil || catalog == nil || len(catalog.Models) == 0 {
		t.Fatalf("读取 ACP 模型失败：%v", err)
	}
	q := agentRequest{ID: 1, Project: "p", Lead: "Antigravity", Plan: true, AgyModel: catalog.Models[0]}
	if levels := catalog.Efforts[q.AgyModel]; len(levels) != 0 {
		q.AgyEffort = levels[0]
	}
	for i := range 2 {
		args, err := sessionArgs(q.Lead, q)
		if err != nil {
			t.Fatal(err)
		}
		args, cleanup, err := agyRestrictedArgs(args, false)
		if err != nil {
			t.Fatal(err)
		}
		current, stop := context.WithCancel(ctx)
		_, err = agyTransport(current, append(args, "--disable-telemetry"), dir, func(r, w *os.File) (string, error) {
			c, err := connectACP(current, r, w)
			if err != nil {
				return "", err
			}
			s, err := c.openSession(dir, q)
			if err != nil {
				return "", err
			}
			if i > 0 && s.SessionID != q.Thread || s.option("mode").current() != agyMode(q) {
				t.Error("原生会话或模式未正确恢复")
			}
			q.Thread = s.SessionID
			return "", c.closeSession(s.SessionID)
		})
		stop()
		cleanup()
		if err != nil {
			t.Fatalf("ACP 会话第 %d 次连接失败：%v", i+1, err)
		}
		q.Plan = false
	}
	t.Logf("agy %s：ACP v1 握手、%d 个模型、切换配置、跨进程恢复会话通过", diagnostic.Version, len(catalog.Models))
}

// TestLocalACPTools 在临时项目验证只读、拒绝、单次批准和自动编辑的文件来源。
func TestLocalACPTools(t *testing.T) {
	for _, mode := range []string{"read", "decline", "accept", "accept-edits"} {
		t.Run(mode, func(t *testing.T) {
			var requested atomic.Bool
			dir := t.TempDir()
			path := filepath.Join(dir, "example.txt")
			localACPFixture(t, func(w http.ResponseWriter, r *http.Request) {
				var input struct {
					Tools []struct{ FunctionDeclarations []struct{ Name string } }
				}
				if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&input); err != nil {
					http.Error(w, "invalid fixture", 400)
					return
				}
				part := rpcFields{"text": "ACP local test"}
				for _, tool := range input.Tools {
					for _, f := range tool.FunctionDeclarations {
						if f.Name == "write_file" && requested.CompareAndSwap(false, true) {
							part = rpcFields{"functionCall": rpcFields{"name": "write_file", "args": rpcFields{"Path": path, "Content": "fixture", "Overwrite": true}}}
						}
					}
				}
				localACPReply(w, part)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			q := agentRequest{ID: 1, Project: "p", Lead: "Antigravity", Write: mode != "read", Review: mode != "read", Prompt: "ACP local fixture"}
			policy := "read"
			if mode == "accept-edits" {
				q.Permission, q.Review, policy = mode, false, mode
			} else if q.Review {
				policy = "review"
			}
			if err := q.validate(dir); err != nil {
				t.Fatal(err)
			}
			args, err := sessionArgs(q.Lead, q)
			if err != nil {
				t.Fatal(err)
			}
			root, err := agyRoot()
			if err != nil {
				t.Fatal(err)
			}
			args, cleanup, err := agyPolicyArgs(args, root, policy)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			decisions := make(chan string, 1)
			var stat callStat
			var approvals int
			var completed bool
			before := boundedTree(ctx, dir)
			verify, report := changeReports(dir)
			q.report = report
			body, err := agyTransport(ctx, append(args, "--disable-telemetry"), dir, func(r, w *os.File) (string, error) {
				return agyTurn(ctx, r, w, q, dir, q.Prompt, &stat, decisions, func(e agentEvent) {
					if e.Approval != "" {
						approvals++
						if e.Interaction == nil || e.Interaction.FileChange == nil || len(e.Interaction.FileChange.Files) != 1 {
							t.Error("缺少审批预览")
						}
						decisions <- mode
					}
					if a := e.ActivityItem; a != nil && a.Kind == "edit" && a.Status == "done" && len(a.Files) == 1 && a.Files[0].Path == "example.txt" && strings.Contains(a.Files[0].Patch, "+fixture") {
						completed = true
					}
				})
			})
			want := "ACP local test"
			if mode == "decline" {
				want = "已拒绝本次操作，Antigravity 已结束本轮。"
			}
			if err != nil || body != want || !requested.Load() || stat.Tokens == nil || stat.Tokens.Total <= 0 || stat.ContextSize <= 0 || stat.nativeID == "" {
				t.Fatalf("调用失败：%v，工具调用 %v，用量 %v，上下文 %d", err, requested.Load(), stat.Tokens, stat.ContextSize)
			}
			got, readErr := os.ReadFile(path)
			if mode == "accept" || mode == "accept-edits" {
				if readErr != nil || string(got) != "fixture" || !completed {
					t.Fatal("允许后缺少文件或完成差异", readErr, completed)
				}
				round := compareRound(dir, q, before, boundedTree(ctx, dir))
				pair := round.files["example.txt"]
				if pair == nil || !verify("example.txt", pair) {
					t.Fatal("完成回执与临时文件不一致")
				}
				pair.verified = true
				if err := round.restoreFile("example.txt"); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("真实写入未撤销")
				}
				if err := round.restoreFile("example.txt"); err != nil {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(path); err != nil || string(data) != "fixture" {
					t.Fatal("真实写入未重做")
				}
			} else if !errors.Is(readErr, os.ErrNotExist) || completed {
				t.Fatal("未授权的操作写入了项目")
			}
			if !q.Review && approvals != 0 || q.Review && approvals != 1 {
				t.Fatal("审批次数不符", approvals)
			}
		})
	}
}

// runLocalACPTurn 使用已有的隔离账号执行一轮，返回服务端确定的会话与用量。
func runLocalACPTurn(t *testing.T, dir string, q agentRequest, emit func(agentEvent, chan<- string)) (string, callStat, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	args, err := sessionArgs(q.Lead, q)
	if err != nil {
		t.Fatal(err)
	}
	root, err := agyRoot()
	if err != nil {
		t.Fatal(err)
	}
	args, cleanup, err := agyPolicyArgs(args, root, q.Permission)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	decisions := make(chan string, 1)
	var stat callStat
	body, err := agyTransport(ctx, append(args, "--disable-telemetry"), dir, func(r, w *os.File) (string, error) {
		return agyTurn(ctx, r, w, q, dir, q.Prompt, &stat, decisions, func(e agentEvent) {
			if emit != nil {
				emit(e, decisions)
			}
		})
	})
	return body, stat, err
}

// TestLocalACPCompact 核实跨进程恢复后触发原生摘要，不把压缩请求当成聊天发送。
func TestLocalACPCompact(t *testing.T) {
	var compacted, leaked atomic.Bool
	localACPFixture(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if strings.Contains(string(data), "must-not-send") {
			leaked.Store(true)
		}
		if strings.Contains(string(data), "ON-DEMAND COMPACTION") {
			compacted.Store(true)
			localACPReply(w, rpcFields{"text": "<summary>fixture summary</summary>"})
			return
		}
		localACPReply(w, rpcFields{"text": "fixture answer"})
	})
	dir := t.TempDir()
	q := agentRequest{ID: 1, Project: "p", Lead: "Antigravity", Prompt: "fixture chat"}
	if body, stat, err := runLocalACPTurn(t, dir, q, nil); err != nil || stat.nativeID == "" || body != "fixture answer" {
		t.Fatalf("建立会话失败：%v", err)
	} else {
		q.Thread, q.Compact, q.Prompt = stat.nativeID, true, "must-not-send"
	}
	body, stat, err := runLocalACPTurn(t, dir, q, nil)
	if err != nil || stat.nativeID != q.Thread || stat.ContextSize == 0 || !strings.Contains(body, "已压缩") || !compacted.Load() || leaked.Load() {
		t.Fatalf("压缩失败：%v，摘要 %v，误发 %v，上下文 %d", err, compacted.Load(), leaked.Load(), stat.ContextSize)
	}
}

// TestLocalACPCommand 在自动编辑模式验证命令仍单独审核，非零测试退出码会留下失败状态。
func TestLocalACPCommand(t *testing.T) {
	var requested atomic.Bool
	localACPFixture(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if strings.Contains(string(data), "run_command") && requested.CompareAndSwap(false, true) {
			localACPReply(w, rpcFields{"functionCall": rpcFields{"name": "run_command", "args": rpcFields{"CommandLine": "node --test ./fail.cjs", "toolSummary": "Unit test execution", "WaitMsBeforeAsync": 5000}}})
			return
		}
		localACPReply(w, rpcFields{"text": "fixture answer"})
	})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fail.cjs"), []byte("process.exitCode = 1;"), 0600); err != nil {
		t.Fatal(err)
	}
	q := agentRequest{ID: 1, Project: "p", Lead: "Antigravity", Permission: "accept-edits", Write: true, Prompt: "fixture chat"}
	approvals := 0
	var result *testVerification
	_, _, err := runLocalACPTurn(t, dir, q, func(e agentEvent, decisions chan<- string) {
		if e.Approval != "" {
			approvals++
			decisions <- "accept"
		}
		if e.verification != nil {
			result = e.verification
		}
	})
	if err != nil || approvals != 1 || result == nil || result.Status != "failed" || result.ExitCode == nil || *result.ExitCode != 1 {
		t.Fatalf("自动编辑命令失败：%v，审批 %d，测试 %+v", err, approvals, result)
	}
}

// TestLocalACPParallel 从工作台队列并行启动两个真实 ACP 进程，取消其一，另一会话继续接收引导。
func TestLocalACPParallel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	started := make(chan int, 4)
	release := make(chan struct{})
	localACPFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Tools    []json.RawMessage
			Contents json.RawMessage
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&input); err != nil {
			http.Error(w, "invalid fixture", 400)
			return
		}
		body := string(input.Contents)
		switch {
		case len(input.Tools) == 0:
			localACPReply(w, rpcFields{"text": "title"})
		case strings.Contains(body, "orvix-steer"):
			localACPReply(w, rpcFields{"text": "after steer"})
		default:
			id := 1
			if strings.Contains(body, "orvix-keep") {
				id = 2
			}
			select {
			case started <- id:
			case <-ctx.Done():
				return
			}
			select {
			case <-ctx.Done():
			case <-r.Context().Done():
			case <-release:
				localACPReply(w, rpcFields{"text": fmt.Sprintf("reply %d", id)})
			}
		}
	})
	dirs := map[string]string{"p": t.TempDir()}
	st := chatStore{jobs: agentSessions{}}
	for i, text := range []string{"orvix-cancel", "orvix-keep"} {
		q := agentRequest{Project: "p", Lead: "Antigravity", Prompt: text}
		if err := st.handle(chatCommand{ID: i + 1, Action: "send", SendID: 1, Request: q}, dirs); err != nil {
			t.Fatal(err)
		}
	}
	calls := make(chan func(), 128)
	st.schedule(dirs, func(q agentRequest, dir string) error {
		return st.jobs.start(q, dir, func(f func()) { calls <- f }, st.update)
	})
	defer func() {
		for _, job := range st.jobs {
			job.cancel()
		}
	}()
	first, second := st.find(1), st.find(2)
	running := map[int]bool{}
	sent, released := false, false
	for len(st.jobs) > 0 {
		select {
		case <-ctx.Done():
			t.Fatalf("并行会话超时：%s / %s，引导 %v / %v", first.Status, second.Status, sent, released)
		case id := <-started:
			running[id] = true
		case f := <-calls:
			f()
		}
		if !sent && len(running) == 2 && second.CanSteer {
			st.stop(first)
			q := agentRequest{Project: "p", Prompt: "orvix-steer"}
			if err := st.handle(chatCommand{ID: 2, Action: "steer", SendID: 1, FollowID: 2, Request: q}, dirs); err != nil {
				t.Fatal(err)
			}
			sent = true
		}
		if !released && second.SteerID == 2 && first.Status == "已停止" {
			close(release)
			released = true
		}
	}
	if !released || first.Thread != "" || second.Status != "已完成" || second.SteerError != "" || second.Thread == "" ||
		len(second.Stats) != 1 || second.Stats[0].Tokens == nil || second.Stats[0].Tokens.Total <= 44 {
		t.Fatalf("调度或用量错误：%s / %s，引导 %v / %v", first.Status, second.Status, sent, released)
	}
	messages := second.Messages
	if len(messages) != 3 || messages[1].Body != "orvix-steer" || messages[2].Body != "reply 2\n\nafter steer" {
		t.Fatalf("原请求和引导的回复未连续到达：%+v", messages)
	}
}

// 使用本地模拟模型驱动真实 CLI 派发，再从独立 ACP 连接恢复同一个子会话。
func TestLocalACPChildFollowup(t *testing.T) {
	var calls atomic.Int32
	localACPFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		count := calls.Add(1)
		if count == 1 {
			if !strings.Contains(string(body), "invoke_subagent") {
				t.Error("缺少原生子代理工具")
			}
			localACPReply(w, rpcFields{"functionCall": rpcFields{"name": "invoke_subagent", "args": rpcFields{"Role": "Worker", "TypeName": "research", "Prompt": "Reply worker pong"}}})
		} else if strings.Contains(string(body), "direct followup") {
			localACPReply(w, rpcFields{"text": "direct reply"})
		} else {
			localACPReply(w, rpcFields{"text": "worker pong"})
		}
	})
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	run := func(thread, prompt string) string {
		q := agentRequest{ID: 1, Project: "p", Lead: "Antigravity", Thread: thread, Prompt: prompt, requireOriginal: true}
		args, err := sessionArgs(q.Lead, q)
		if err != nil {
			t.Fatal(err)
		}
		args, cleanup, err := agyRestrictedArgs(args, false)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		var stat callStat
		body, err := agyTransport(ctx, append(args, "--disable-telemetry"), dir, func(r, w *os.File) (string, error) {
			return agyTurn(ctx, r, w, q, dir, prompt, &stat, nil, func(e agentEvent) {})
		})
		if err != nil {
			t.Fatal(err)
		}
		if thread != "" && (thread != stat.nativeID || body != "direct reply") {
			t.Fatal("追问未恢复原子会话")
		}
		return stat.nativeID
	}
	parent := run("", "delegate")
	rows := agyChildren(os.Getenv("USERPROFILE"), parent, "")
	if len(rows) != 1 {
		t.Fatal("派发后的子会话数量异常", len(rows))
	}
	run(rows[0].ID, "direct followup")
}
