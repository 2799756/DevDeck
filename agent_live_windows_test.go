package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestLiveAgentCLI 在临时目录中模拟三个协议，拒绝同一进程内的重复握手。
func TestLiveAgentCLI(t *testing.T) {
	if !slices.Contains(os.Args, "fake-agent") {
		return
	}
	scan := bufio.NewScanner(os.Stdin)
	round := 0
	model, level := "one", "low"
	for scan.Scan() {
		var msg struct {
			Method, Type string
			ID           int
			Params       struct{ ConfigID, Value string }
			Message      struct{ Content string }
		}
		if json.Unmarshal(scan.Bytes(), &msg) != nil {
			os.Exit(2)
		}
		if round > 0 && (msg.Method == "initialize" || msg.Method == "thread/resume" || msg.Method == "session/resume") {
			os.Exit(3)
		}
		switch msg.Method {
		case "initialize":
			if slices.Contains(os.Args, "check-handshake") {
				if err := os.WriteFile("initialized", nil, 0600); err != nil {
					os.Exit(7)
				}
			}
			fmt.Println(acpInit)
		case "initialized":
		case "config/read":
			fmt.Println(`{"id":4,"result":{"config":{}}}`)
		case "thread/start":
			fmt.Println(`{"id":2,"result":{"thread":{"id":"thread"},"sandbox":{"type":"readOnly"}}}`)
		case "turn/start":
			round++
			fmt.Printf(`{"id":3,"result":{"turn":{"id":"t%d"}}}
{"method":"item/completed","params":{"threadId":"thread","turnId":"t%d","item":{"type":"agentMessage","text":"round%d","phase":"final_answer"}}}
{"method":"turn/completed","params":{"threadId":"thread","turn":{"id":"t%d","status":"completed"}}}
`, round, round, round, round)
		case "thread/sample":
			fmt.Printf(`{"id":6,"result":{"sourceTurnId":"t%d","text":"验证第%d轮"}}`+"\n", round, round)
		case "session/new":
			if slices.Contains(os.Args, "check-handshake") {
				_ = os.WriteFile("opened", nil, 0600)
			}
			fallthrough
		case "session/set_config_option":
			switch msg.Params.ConfigID {
			case "model":
				model = msg.Params.Value
			case "thought_level":
				level = msg.Params.Value
			}
			fmt.Printf(`{"jsonrpc":"2.0","id":%d,"result":{"sessionId":"session-A","configOptions":[{"id":"model","currentValue":"%s","options":[{"value":"two"}]},{"id":"thought_level","currentValue":"%s","options":[{"value":"high"}]},{"id":"mode","currentValue":"default"}]}}`+"\n", msg.ID, model, level)
		case "session/prompt":
			round++
			fmt.Println(strings.Replace(acpMessage, "完成", fmt.Sprintf("round%d", round), 1))
			fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"stopReason\":\"end_turn\"}}\n", msg.ID)
		case "":
			if msg.Type != "user" {
				os.Exit(4)
			}
			if msg.Message.Content == "block" {
				time.Sleep(time.Minute)
			}
			if msg.Message.Content == "exit" {
				os.Exit(5)
			}
			round++
			fmt.Println(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"round"}}}`)
			fmt.Printf(`{"type":"result","session_id":"12345678-1234-1234-1234-123456789012","result":"round%d"}`+"\n", round)
		default:
			os.Exit(6)
		}
	}
	os.Exit(0)
}

// TestLiveAgentReuse 用真实 Windows 管道和 Job 验证连续两轮只启动一个子进程。
func TestLiveAgentReuse(t *testing.T) {
	for i, name := range []string{"Codex", "Antigravity", "Claude Code"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			q := agentRequest{ID: 7400 + i, Lead: name}
			defer forgetAgent(q.ID)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			for n := 1; n <= 2; n++ {
				baseline := false
				q.beforePrompt = func() error {
					if baseline {
						t.Fatal("重复采集基线")
					}
					baseline = true
					return nil
				}
				args := []string{os.Args[0], "-test.run=^TestLiveAgentCLI$", "--", "fake-agent"}
				if q.Thread != "" && name == "Claude Code" {
					args = append(args, "--resume", q.Thread)
				}
				var delta string
				began := time.Now()
				var ready time.Time
				body, err := liveAgentTurn(ctx, args, dir, q, "hello", &callStat{}, nil, func(e agentEvent) {
					if !e.workStart.IsZero() {
						if !baseline || !ready.IsZero() || e.workStart.Before(began) || delta != "" {
							t.Fatal("轮次计时起点异常")
						}
						ready = e.workStart
					}
					delta += e.Delta
				}, nil)
				if ready.IsZero() {
					t.Fatalf("第%d轮未确认工作起点：%v", n, err)
				}
				if err != nil || body != fmt.Sprintf("round%d", n) {
					t.Fatalf("第%d轮 %q %v", n, body, err)
				}
				if name == "Claude Code" && delta != "round" {
					t.Fatal(delta)
				}
				p := takeAgent(q.ID)
				if p == nil {
					t.Fatal("连接未保留")
				}
				q.Thread = p.thread
				if n == 2 {
					p.cancel()
					select {
					case <-p.done:
					case <-ctx.Done():
						t.Fatal("进程未释放")
					}
				} else {
					p.park(q.ID, time.Minute)
				}
			}
		})
	}
}

// TestLiveAgentBaselineCancel 模拟握手后等待快照时取消，不能发送提示词或保留连接。
func TestLiveAgentBaselineCancel(t *testing.T) {
	for i, name := range []string{"Codex", "Antigravity", "Claude Code"} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		q := agentRequest{ID: 7480 + i, Lead: name, Write: true, Review: true}
		q.beforePrompt = func() error { cancel(); return nil }
		args := []string{os.Args[0], "-test.run=^TestLiveAgentCLI$", "--", "fake-agent"}
		_, err := liveAgentTurn(ctx, args, t.TempDir(), q, "hello", &callStat{}, nil, func(e agentEvent) {
			if !e.workStart.IsZero() || e.Delta != "" {
				t.Errorf("%s 已取消仍发送正文", name)
			}
		}, nil)
		cancel()
		if err != context.Canceled || takeAgent(q.ID) != nil {
			t.Fatalf("%s 取消后状态异常：%v", name, err)
		}
	}
}

// TestLiveAgentAgyHandshake 在登录核验中等待握手信号，串号时不得创建会话。
func TestLiveAgentAgyHandshake(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	q := agentRequest{ID: 7498, Lead: "Antigravity", agyProfile: "A"}
	defer forgetAgent(q.ID)
	q.checkAgyOnStart = func(ctx context.Context, dir string) (string, error) {
		for {
			if _, err := os.Stat(filepath.Join(dir, "initialized")); err == nil {
				return "B", nil
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	args := []string{os.Args[0], "-test.run=^TestLiveAgentCLI$", "--", "fake-agent", "check-handshake"}
	_, err := liveAgentTurn(ctx, args, dir, q, "hello", &callStat{}, nil, func(agentEvent) {}, nil)
	if err == nil || !strings.Contains(err.Error(), "账号已改变") {
		t.Fatalf("未并行握手并拦截串号：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "opened")); !os.IsNotExist(err) {
		t.Fatal("账号核验失败仍创建了会话")
	}
}

// TestLiveAgentAgyFollow 验证首次绑定和切模型续聊复用进程，连接丢失时仍拦截串号。
func TestLiveAgentAgyFollow(t *testing.T) {
	dir := t.TempDir()
	q := agentRequest{ID: 7499, Lead: "Antigravity", AgyModel: "one", AgyEffort: "low"}
	q.checkAgyOnStart = func(context.Context, string) (string, error) { return "A", nil }
	defer forgetAgent(q.ID)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	checks, starts, released := 0, 0, 0
	send := func() (string, error) {
		args, cleanup, err := agyPolicyArgs([]string{os.Args[0], "-test.run=^TestLiveAgentCLI$", "--", "fake-agent"}, dir, "read")
		if err != nil {
			t.Fatal(err)
		}
		stat := &callStat{}
		body, err := liveAgentTurn(ctx, args, dir, q, "hello", stat, nil, func(e agentEvent) {
			if e.agyProfile != "" {
				q.agyProfile = e.agyProfile
			}
			if e.Model != "" && (e.Model != q.AgyModel || e.Effort != q.AgyEffort) {
				t.Errorf("模型配置未生效：%s %s", e.Model, e.Effort)
			}
			if e.Activity == "正在启动" {
				starts++
			}
		}, cleanup)
		if err == nil {
			q.Thread = stat.nativeID
		}
		return body, err
	}
	if q.canReuseAgyLogin() {
		t.Fatal("首轮不能跳过登录确认")
	}
	if body, err := send(); err != nil || body != "round1" || !q.canReuseAgyLogin() {
		t.Fatalf("首轮 %q %v", body, err)
	}
	q.checkAgyOnStart = func(context.Context, string) (string, error) {
		checks++
		return "B", nil
	}
	q.AgyModel, q.AgyEffort = "two", "high"
	if body, err := send(); err != nil || body != "round2" || checks != 0 || starts != 1 {
		t.Fatalf("续聊 %q %v 查询 %d 启动 %d", body, err, checks, starts)
	}
	q.waited = true
	if q.canReuseAgyLogin() {
		t.Fatal("排队后应重新核对账号")
	}
	q.waited = false
	p := takeAgent(q.ID)
	if p == nil {
		t.Fatal("续聊后未保留连接")
	}
	p.cancel()
	<-p.done
	_, err := liveAgentTurn(ctx, []string{os.Args[0], "-test.run=^TestLiveAgentCLI$", "--", "fake-agent"}, dir, q, "hello", &callStat{}, nil, func(agentEvent) {}, func() { released++ })
	if err == nil || !strings.Contains(err.Error(), "账号已改变") || checks != 1 || released != 1 {
		t.Fatalf("重连 %v 查询 %d 清理 %d", err, checks, released)
	}
}

// TestLiveAgentFailure 取消或意外断开后不保留故障连接，也不重发消息。
func TestLiveAgentFailure(t *testing.T) {
	for _, prompt := range []string{"exit", "block"} {
		ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
		args := []string{os.Args[0], "-test.run=^TestLiveAgentCLI$", "--", "fake-agent"}
		q := agentRequest{ID: 7500, Lead: "Claude Code"}
		_, err := liveAgentTurn(ctx, args, t.TempDir(), q, prompt, &callStat{}, nil, func(agentEvent) {}, nil)
		cancel()
		if err == nil || takeAgent(q.ID) != nil {
			t.Fatal("异常轮次未淘汰")
		}
	}
}

// TestLiveAgentIsolation 检查账号、角色、目录、模型及权限变化使连接失效。
func TestLiveAgentIsolation(t *testing.T) {
	dir := t.TempDir()
	q := agentRequest{Lead: "Antigravity", agyProfile: "A"}
	key, _ := liveKey(dir, q, nil)
	for _, change := range []func(*agentRequest){func(v *agentRequest) { v.agyProfile = "B" }, func(v *agentRequest) { v.Permission = "full" }, func(v *agentRequest) { v.AgyModel = "other" }, func(v *agentRequest) { v.Review = true }} {
		v := q
		change(&v)
		if k, _ := liveKey(dir, v, nil); k == key {
			t.Fatal("未隔离配置")
		}
	}
	if k, _ := liveKey(t.TempDir(), q, nil); k == key {
		t.Fatal("未隔离目录")
	}
}

// TestLiveAgentExpiry 借出后旧定时器不得影响下一轮，归还后应自动释放。
func TestLiveAgentExpiry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &liveAgent{ctx: ctx, cancel: cancel}
	const id = 7600
	defer forgetAgent(id)
	p.park(id, time.Second)
	if takeAgent(id) != p || ctx.Err() != nil {
		t.Fatal("未能借出连接")
	}
	p.park(id, 10*time.Millisecond)
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("空闲连接未释放")
	}
	if takeAgent(id) != nil {
		t.Fatal("已释放的连接仍在池中")
	}
}

// TestLiveAgentTreeCleanup 使用临时仓库验证主子连接仅随所属工作树回收。
func TestLiveAgentTreeCleanup(t *testing.T) {
	ctx := t.Context()
	root := worktreeFixture(t)
	tree := filepath.Join(t.TempDir(), "parallel")
	if _, err := createGitWorktree(ctx, root, tree, "session-test", true); err != nil {
		t.Fatal(err)
	}
	for i, dir := range []string{tree, tree, root} {
		q := agentRequest{ID: 7800 + i, Lead: "Claude Code"}
		defer forgetAgent(q.ID)
		args := []string{os.Args[0], "-test.run=^TestLiveAgentCLI$", "--", "fake-agent"}
		if _, err := liveAgentTurn(ctx, args, dir, q, "hello", &callStat{}, nil, func(agentEvent) {}, nil); err != nil {
			t.Fatal(err)
		}
	}
	busy := takeAgent(7801)
	if busy == nil {
		t.Fatal("子线程未保活")
	}
	defer busy.cancel()
	if err := removeGitWorktree(ctx, root, tree); err == nil || !strings.Contains(err.Error(), "运行中") {
		t.Fatal("未保护借出中的连接", err)
	}
	busy.park(7801, time.Minute)
	if err := removeGitWorktree(ctx, root, tree); err != nil {
		t.Fatal(err)
	}
	if takeAgent(7800) != nil || takeAgent(7801) != nil {
		t.Fatal("已删除工作树仍有连接")
	}
	other := takeAgent(7802)
	if other == nil {
		t.Fatal("误关主目录连接")
	}
	other.cancel()
	<-other.done
}

// TestLiveAgentTeamHistory 分派读取本地历史，汇总与下一轮普通回答续接同一主线程。
func TestLiveAgentTeamHistory(t *testing.T) {
	dir := t.TempDir()
	dirs := map[string]string{"p": dir}
	s := &chatSession{ID: 7900, Lead: "Codex", Project: "p", Dir: dir, Thread: "lead", Status: "已完成", Messages: []chatMessage{{Body: "之前的问题", Context: true, User: true}}}
	store := chatStore{items: []*chatSession{s}, fixed: map[string]string{"p": "固定要求"}}
	cmd := chatCommand{Action: "send", ID: s.ID, Request: agentRequest{Project: "p", Lead: s.Lead, Helper: "Claude Code", Prompt: "这次的问题"}}
	if err := store.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	q := store.queue[0]
	if q.Thread != "" || q.summaryThread != "lead" || !strings.Contains(q.Prompt, "之前的问题") {
		t.Fatal("分派上下文或主线程错误")
	}
	var calls []string
	runAgentFlow(t.Context(), q, dir, func(_ context.Context, name, dir, prompt string) (string, error) {
		calls = append(calls, prompt)
		return "任务结果", nil
	}, func(agentEvent) {})
	if len(calls) != 3 || strings.Contains(calls[2], "之前的问题") || !strings.Contains(calls[2], "固定要求") || !strings.Contains(calls[2], "这次的问题") {
		t.Fatal(calls)
	}
	store.queue = nil
	store.update(agentEvent{ID: s.ID, Agent: s.Lead, Thread: "lead"})
	store.update(agentEvent{ID: s.ID, Agent: s.Lead, Stage: "汇总", Body: "已回答", Done: true})
	cmd.Request.Helper = ""
	cmd.Request.Prompt = "继续"
	if err := store.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	if store.queue[0].Thread != "lead" || strings.Contains(store.queue[0].Prompt, "之前的问题") {
		t.Fatal("未续接主线程")
	}
}

// TestLiveAgentChildKey 协作者独立追问时忽略其他实例，保留自身角色与权限校验。
func TestLiveAgentChildKey(t *testing.T) {
	q := agentRequest{Lead: "Codex", Model: "a", Project: "p", parallel: true, claude: agentProfile{Name: "other"}, agyProfile: "other"}
	dir := t.TempDir()
	key, _ := liveKey(dir, q, nil)
	q.parallel = false
	q.claude = agentProfile{}
	q.agyProfile = ""
	if next, _ := liveKey(dir, q, nil); next != key {
		t.Fatal("其他协作者配置导致重启")
	}
	q.codex.Role = "changed"
	if next, _ := liveKey(dir, q, nil); next == key {
		t.Fatal("角色变化仍复用")
	}
}

// TestLiveAgentCapacity 多轮协作超过容量时，最近的汇总连接仍可继续使用。
func TestLiveAgentCapacity(t *testing.T) {
	var oldest *liveAgent
	for id := 8000; id <= 8006; id++ {
		ctx, cancel := context.WithCancel(t.Context())
		p := &liveAgent{id: id, ctx: ctx, cancel: cancel}
		defer forgetAgent(id)
		p.park(id, time.Minute)
		if id == 8000 {
			oldest = p
			p.idleSince = time.Now().Add(-time.Hour)
		}
	}
	if oldest.ctx.Err() == nil {
		t.Fatal("未回收最早空闲的连接")
	}
	p := takeAgent(8006)
	if p == nil {
		t.Fatal("最近的汇总连接未保留")
	}
	p.cancel()
}
