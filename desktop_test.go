package main

import (
	"encoding/json"
	"net"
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
