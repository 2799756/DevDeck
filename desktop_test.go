package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestDesktopIsolation 校验任务归属、日志版本和配置隔离。
func TestDesktopIsolation(t *testing.T) {
	a := &App{projects: []Project{{ID: "a", Env: "private", Tasks: []Task{{ID: "one", Command: "private"}}}, {ID: "b"}}, runs: map[string]*run{"one": {}}}
	a.runs["one"].Write([]byte("line"))
	for _, op := range []string{"start", "restart", "stop", "clear"} {
		if a.desktopAction(desktopRequest{Op: op, Project: "b", Task: "one"}) == nil {
			t.Fatal(op)
		}
	}
	var c desktopCursor
	s := a.desktopState("one", &c)
	raw, err := json.Marshal(s)
	if err != nil || strings.Contains(string(raw), "private") || s.Log == nil || *s.Log != "line" {
		t.Fatal("invalid snapshot", err)
	}
	if a.desktopState("one", &c).Log != nil {
		t.Fatal("unchanged log")
	}
	if err := a.desktopAction(desktopRequest{Op: "clear", Project: "a", Task: "one"}); err != nil {
		t.Fatal(err)
	}
	if log := a.desktopState("one", &c).Log; log == nil || *log != "" {
		t.Fatal("clear not delivered")
	}
}

// TestDesktopShell 验证临时目录终端能保留工作状态，且可独立回收。
func TestDesktopShell(t *testing.T) {
	a := &App{projects: []Project{{ID: "a", Dir: t.TempDir()}}}
	shells := make(terminalSet)
	defer shells.closeAll()
	q := desktopRequest{Op: "input", Project: "a", Console: "a", Line: "set DECK_SAMPLE=sample"}
	if err := shells.command(a, q); err != nil {
		t.Fatal(err)
	}
	q.Line = "echo [%DECK_SAMPLE%]"
	if err := shells.command(a, q); err != nil {
		t.Fatal(err)
	}
	var s desktopSnapshot
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		shells.snapshot(a, "a", &s)
		if strings.Contains(s.Output, "[sample]") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !s.ShellRunning || !strings.Contains(s.Output, "[sample]") {
		t.Fatal("shell did not return output")
	}
	if err := shells.command(a, desktopRequest{Op: "endShell", Project: "a"}); err != nil || shells["a"].running("a") {
		t.Fatal("shell not stopped", err)
	}
}

// TestLocalService 仅使用临时回环监听器测试进程和端口检测。
func TestLocalService(t *testing.T) {
	if checkLocalService(Info{}) != "进程未运行" || !strings.Contains(checkLocalService(Info{PID: 1}), "尚未") {
		t.Fatal("误报运行状态")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	info := Info{PID: 1, Ports: []int{ln.Addr().(*net.TCPAddr).Port}}
	if !strings.Contains(checkLocalService(info), "可连接") {
		t.Fatal("本地端口检测失败")
	}
}

// TestDesktopHealthOrder 验证批量启动先检查依赖，循环时不启动任何任务。
func TestDesktopHealthOrder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer server.Close()
	p := Project{ID: "p", Dir: t.TempDir(), Tasks: []Task{
		{ID: "child", Service: true, DependsOn: []string{"base"}, Command: "exit /b 0"},
		{ID: "base", Name: "基础", Service: true, HealthURL: server.URL, DependsOn: []string{"child"}, Command: "exit /b 0"},
	}}
	a := &App{projects: []Project{p}, runs: map[string]*run{}}
	q := desktopRequest{Op: "startAll", Project: "p"}
	if err := a.desktopAction(q); err == nil || !strings.Contains(err.Error(), "循环") || len(a.runs) != 0 {
		t.Fatal(err)
	}
	p.Tasks[1].DependsOn = nil
	a.runs["base"] = &run{Info: Info{PID: 1}}
	if got := a.snapshot(desktopRequest{Op: "health", Project: "p", Task: "base"}).Health; got != "基础 · HTTP 204 正常" {
		t.Fatal(got)
	}
	server.Close()
	if err := a.desktopAction(q); err == nil || !strings.Contains(err.Error(), "基础") || a.runs["child"] != nil {
		t.Fatal("未阻止下游启动", err)
	}
}

// TestServiceRetry 验证失败重试计数、上限及手动停止的取消效果。
func TestServiceRetry(t *testing.T) {
	p := Project{ID: "p", Dir: t.TempDir(), Tasks: []Task{
		{ID: "retry", Command: "exit /b 1", Service: true, AutoRestart: true, MaxRestarts: 1},
		{ID: "cancel", Command: "exit /b 1", Service: true, AutoRestart: true},
	}}
	a := &App{projects: []Project{p}, runs: map[string]*run{}}
	defer a.desktopAction(desktopRequest{Op: "stopAll"})
	for _, task := range p.Tasks {
		if err := a.Run(p.ID, task.ID); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		r := a.runs[task.ID]
		a.mu.Unlock()
		select {
		case <-r.done:
		case <-time.After(5 * time.Second):
			t.Fatal("任务退出超时")
		}
	}
	if err := a.Stop("cancel"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		runs := a.State()["runs"].(map[string]Info)
		if runs["retry"].RestartCount == 1 && runs["retry"].Status == "failed" {
			if runs["cancel"].RestartCount != 0 || restartLimit(Task{}) != 3 || restartLimit(Task{MaxRestarts: 10}) != 5 {
				t.Fatal(runs)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("未按时重启")
}
