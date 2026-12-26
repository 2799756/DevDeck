package main

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkflowApply 验证合并结果写回项目，清除会话后仍可查询。
func TestWorkflowApply(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "projects.json")
	d := dashboard{app: &App{file: file, projects: []Project{{ID: "p"}}}}
	root := worktreeFixture(t)
	tree, err := newParallelTree(root, 12)
	if err != nil {
		t.Fatal(err)
	}
	s := &chatSession{ID: 12, Project: "p", Dir: tree.Path, WorktreeDir: tree.Path, ProjectRoot: root, Parallel: tree, Status: "已完成"}
	store := &chatStore{file: filepath.Join(filepath.Dir(file), "agent-sessions.json"), items: []*chatSession{s}}
	body := `{"Items":[{"ID":"a","Text":"需求","Session":12,"State":"待执行"},{"ID":"b","Text":"其他","Session":13,"State":"待执行"}]}`
	if _, err = d.api(httptest.NewRequest("POST", "/api/plan?project=p", strings.NewReader(body))); err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree.Path, "task.txt", "first")
	cmd := chatCommand{Action: "applyTree", ID: s.ID, Request: agentRequest{Project: "p", WorktreeDir: tree.Path}}
	if result := store.applyTreeNow(cmd, map[string]string{"p": root}); result.err != nil {
		t.Fatal(result.err)
	}
	plan, err := readPlan(file, "p")
	if err != nil || plan.Items[0].State != "已合并" || plan.Items[1].State != "待处理" {
		t.Fatal(plan, err)
	}
}

// TestWorkflowPlan 验证跨项目隔离、冲突保护以及偏好更新。
func TestWorkflowPlan(t *testing.T) {
	file := filepath.Join(t.TempDir(), "projects.json")
	d := dashboard{app: &App{file: file, projects: []Project{{ID: "a"}, {ID: "b"}}}}
	// 通过工作台实际路由提交需求，验证持久化内容。
	save := func(key string, p projectPlan) error {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.api(httptest.NewRequest("POST", "/api/plan?project="+key, strings.NewReader(string(raw))))
		return err
	}
	p := projectPlan{Items: []planItem{{ID: "one", Text: "不要带入上下文", State: "待处理", Session: 42}}, Preferences: []string{"保留快捷键"}}
	if err := save("a", p); err != nil {
		t.Fatal(err)
	}
	if save("a", p) == nil || save("unknown", p) == nil {
		t.Fatal("未拒绝旧版本或未知项目")
	}
	got, err := d.api(httptest.NewRequest("GET", "/api/plan?project=a", nil))
	if err != nil || got.(projectPlan).Items[0].Session != 42 {
		t.Fatal(got, err)
	}
	ctx := preferenceContext(filepath.Join(filepath.Dir(file), "agent-sessions.json"), "a")
	if !strings.Contains(ctx, "保留快捷键") || strings.Contains(ctx, p.Items[0].Text) || preferenceContext(file, "b") != "" {
		t.Fatal("项目上下文串用")
	}
	p.Version = 1
	p.Preferences = []string{strings.Repeat("字", 1201)}
	if save("a", p) == nil {
		t.Fatal("未限制偏好长度")
	}
	p.Preferences = nil
	if err = save("a", p); err != nil || preferenceContext(file, "a") != "" {
		t.Fatal("清空偏好失败", err)
	}
}

func TestWorkflowTaskAcceptance(t *testing.T) {
	file := filepath.Join(t.TempDir(), "projects.json")
	item := planItem{ID: "a", Text: "登录", State: "待处理", Priority: "P0", Solution: "分步交付", Checks: []planCheck{{Text: "重新登录"}}, Tasks: []planTask{{Text: "前端", Session: 1}, {Text: "联调", After: 1, Session: 2}}}
	plan := projectPlan{Items: []planItem{item}}
	if err := plan.validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := writePlan(file, "p", plan); err != nil {
		t.Fatal(err)
	}
	store := &chatStore{file: file}
	apply := func(id int) planItem {
		store.archiveAppliedPlan(&chatSession{ID: id, Project: "p", TreeApplied: true})
		p, err := readPlan(file, "p")
		if err != nil {
			t.Fatal(err)
		}
		return p.Items[0]
	}
	if x := apply(1); !x.Tasks[0].Applied || x.Tasks[1].Applied || x.State == "已合并" {
		t.Fatal("部分完成后误归档", x)
	}
	if x := apply(2); !x.Tasks[1].Applied || x.State == "已合并" || x.Priority != "P0" || x.Solution != "分步交付" {
		t.Fatal("人工验收未保留", x)
	}
	plan.Items[0].Tasks[1].After = 2
	if plan.validate() == nil {
		t.Fatal("未拒绝自依赖")
	}
	plan.Items[0].Tasks[1].After = 1
	plan.Items[0].Tasks[1].Session = 1
	if plan.validate() == nil {
		t.Fatal("未拒绝重用同一开发会话")
	}
	plan.Items[0].Tasks[1].Session = 2
	plan.Items[0].Checks[0].Done = true
	if _, err := writePlan(file, "p", plan); err != nil {
		t.Fatal(err)
	}
	apply(1)
	if apply(2).State != "已合并" {
		t.Fatal("已验收的全部子任务应归档")
	}
}

func TestWorkflowUsageSummary(t *testing.T) {
	dir := t.TempDir()
	item := &chatSession{ID: 8, Project: "p", Dir: dir, Stats: []callStat{
		{Agent: "Codex", Millis: 123, Tokens: &tokenCount{Total: 17}},
		{Agent: "Codex", Millis: 100, Tokens: &tokenCount{Total: 12}},
	}}
	store := &chatStore{items: []*chatSession{item}}
	rows := store.sessionSummaries(map[string]string{"p": dir}, 0, true)
	if len(rows) != 1 || rows[0].CallMillis != 223 || rows[0].InstanceTokens["Codex"] != 29 || len(rows[0].Stats) != 1 || len(item.Stats) != 2 {
		t.Fatal(rows)
	}
}
