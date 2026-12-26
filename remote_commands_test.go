package main

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func remoteCommandFixture(t *testing.T) (*chatStore, *workspacePacket, *remoteCommand) {
	t.Helper()
	dir := t.TempDir()
	store := &chatStore{jobs: agentSessions{}}
	p := &workspacePacket{Selected: 88, State: workspaceState{dirs: map[string]string{"p": dir}, Projects: []workspaceProject{{ID: "p", Name: "Demo", DefaultModels: map[string]string{"Codex": "model-a"}}}}}
	c := &remoteCommand{ctx: context.Background(), project: "p", dir: dir, request: remoteCommandRequest{RequestID: "request-a", Action: "new", Text: "查看当前项目"}}
	return store, p, c
}

func TestRemoteCommandQueuedRoundSafety(t *testing.T) {
	for _, write := range []bool{false, true} {
		t.Run("write="+strconv.FormatBool(write), func(t *testing.T) {
			store, p, c := remoteCommandFixture(t)
			c.request.AllowWrite = write
			id, err := c.execute(store, p, true)
			if err != nil {
				t.Fatal(err)
			}
			if p.Selected != 88 || len(store.queue) != 1 {
				t.Fatal("远程命令改变了桌面选择或未入队")
			}
			req := store.queue[0]
			if req.Lead != "Codex" || !req.remote || req.Project != "p" || req.Model != "model-a" || req.Write != write || req.Review || req.AllowSwitch || req.Permission == "full" || write && req.Permission != "auto" || req.WorktreeDir != "" || req.browserMCP != nil {
				t.Fatal("主机预设或沙箱权限错误")
			}
			s := store.items[0]
			snapshot := store.sessionSummaries(p.State.dirs, p.Selected, true)[0]
			if remoteVersion(s) != remoteVersion(&snapshot) || !remoteSafeSession(&snapshot) {
				t.Fatal("桌面快照与原会话版本不一致")
			}
			c.request = remoteCommandRequest{RequestID: "next", Action: "send", ID: id, Version: remoteVersion(s), Text: "继续", AllowWrite: write}
			if _, err := c.execute(store, p, true); err == nil {
				t.Fatal("运行时重复追问")
			}
			c.request.Action = "stop"
			old := c.request.Version
			if _, err := c.execute(store, p, false); err != nil || len(store.queue) != 0 {
				t.Fatalf("停止排队轮次失败 %v", err)
			}
			c.request.Action, c.request.Version = "send", remoteVersion(s)
			if write {
				c.request.AllowWrite = false
				if _, err := c.execute(store, p, true); err == nil {
					t.Fatal("未授权继续写入")
				}
			}
			c.request.AllowWrite = true
			if _, err := c.execute(store, p, true); err != nil {
				t.Fatal(err)
			}
			if len(store.queue) != 1 || store.queue[0].Write != write || !store.queue[0].remote || p.Selected != 88 {
				t.Fatal("追问改变原有权限或桌面选择")
			}
			c.request.Action, c.request.Version = "stop", old
			if _, err := c.execute(store, p, true); err == nil || len(store.queue) != 1 {
				t.Fatal("旧停止请求误伤下一轮")
			}
		})
	}
}

func TestRemoteCommandGuards(t *testing.T) {
	store, p, c := remoteCommandFixture(t)
	var raw remoteCommandRequest
	if err := json.Unmarshal([]byte("{\"action\":\"new\",\"allowWrite\":true,\"AllowWrite\":true}"), &raw); err != nil || raw.AllowWrite {
		t.Fatal("允许客户端授权写入")
	}
	for _, change := range []func(*remoteCommand){
		func(c *remoteCommand) { c.project = "other" },
		func(c *remoteCommand) { c.dir += "other" },
		func(c *remoteCommand) { c.request.Action = "delete" },
		func(c *remoteCommand) { c.request.Text = "/command" },
		func(c *remoteCommand) { c.request.Text = strings.Repeat("A", maxChatPromptBytes+1) },
		func(c *remoteCommand) { c.request.ID = "88" },
		func(c *remoteCommand) { c.request.RequestID = "" },
		func(c *remoteCommand) { ctx, cancel := context.WithCancel(c.ctx); cancel(); c.ctx = ctx },
	} {
		bad := *c
		change(&bad)
		if _, err := bad.execute(store, p, true); err == nil || len(store.queue) != 0 {
			t.Fatal("接受了无效请求")
		}
	}
	if _, err := c.execute(store, p, false); err == nil {
		t.Fatal("只读历史接受了发送请求")
	}
	for _, change := range []func(*chatSession){
		func(s *chatSession) { s.WorktreeDir = s.Dir },
		func(s *chatSession) { s.Parallel = &parallelTree{} },
		func(s *chatSession) { s.ParentID = 2 },
		func(s *chatSession) { s.Status = "已归档" },
		func(s *chatSession) { s.Write = true },
		func(s *chatSession) { s.fullAccess = true },
		func(s *chatSession) { s.Lead = "API" },
		func(s *chatSession) { s.Helper = "Codex" },
		func(s *chatSession) { s.Follows = []followEntry{{ID: 1}} },
		func(s *chatSession) { s.Parked = []parkedThread{{}} },
		func(s *chatSession) { s.Project = "other" },
	} {
		s := &chatSession{ID: 1, Lead: "Codex", Project: "p", Dir: c.dir, Status: "已完成"}
		change(s)
		store.items = []*chatSession{s}
		c.request = remoteCommandRequest{Action: "send", ID: "1", Version: remoteVersion(s), RequestID: "attempt", Text: "继续", AllowWrite: true}
		if _, err := c.execute(store, p, true); err == nil || len(store.queue) > 0 {
			t.Fatal("允许远程操作受限会话")
		}
	}
}

func TestRemoteCommandInput(t *testing.T) {
	for _, action := range []string{"answer", "deny"} {
		store, p, c := remoteCommandFixture(t)
		s := &chatSession{ID: 1, Project: "p", Dir: c.dir, Lead: "Codex", Status: "待确认", Approval: "提问", ApprovalID: "q1", Interaction: &codexInteraction{Agent: "Codex", Questions: []inputQuestion{{ID: "a", Question: "哪个页面？"}}}}
		store.items = []*chatSession{s}
		decisions := make(chan string, 1)
		store.jobs[1] = &agentJob{dir: c.dir, project: "p", decisions: decisions}
		c.request = remoteCommandRequest{ID: "1", Version: remoteVersion(s), Action: action, Answers: []string{"主页"}, ApprovalID: "old", RequestID: "r1"}
		if _, err := c.execute(store, p, true); err == nil {
			t.Fatal("接受旧审批")
		}
		c.request.ApprovalID = "q1"
		s.Interaction.Questions[0].IsSecret = true
		if _, err := c.execute(store, p, true); err == nil {
			t.Fatal("远程处理秘密输入")
		}
		s.Interaction.Questions[0].IsSecret = false
		s.Interaction.TurnPermission = true
		c.request.Action = "approve"
		if _, err := c.execute(store, p, true); err == nil {
			t.Fatal("远程升级权限")
		}
		s.Interaction.TurnPermission = false
		c.request.Action = action
		if _, err := c.execute(store, p, true); err != nil {
			t.Fatal(err)
		}
		if len(decisions) != 1 || s.Status != "进行中" || p.Selected != 88 {
			t.Fatal("未提交有效回答")
		}
		if _, err := c.execute(store, p, true); err == nil {
			t.Fatal("重复答复")
		}
	}
}

func TestRemoteCommandCancelledBeforeDispatch(t *testing.T) {
	store, p, c := remoteCommandFixture(t)
	d := &dashboard{window: &workbenchWindow{commands: make(chan chatCommand, 1), done: make(chan struct{})}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := d.runRemoteCommand(ctx, c.project, c.dir, c.request); done <- err }()
	command := (<-d.window.commands).remoteCommand
	cancel()
	id, err := command.execute(store, p, true)
	command.reply <- remoteCommandResult{id, err}
	if <-done == nil || len(store.items) != 0 {
		t.Fatal("撤权后仍执行排队命令")
	}
}

func TestRemoteCommandNeverReusesDesktopMCP(t *testing.T) {
	store, p, c := remoteCommandFixture(t)
	if _, err := c.execute(store, p, true); err != nil {
		t.Fatal(err)
	}
	q := store.queue[0]
	q.codex.Home = t.TempDir()
	before, err := liveKey(c.dir, q, nil)
	if err != nil {
		t.Fatal(err)
	}
	q.remote = false
	q.browserMCP = &browserMCPConfig{URL: "http://127.0.0.1:1234/test", Token: "test-only"}
	after, err := liveKey(c.dir, q, nil)
	if err != nil || before == after {
		t.Fatal("挂载桌面 MCP 的会话可能被远程复用")
	}
}
