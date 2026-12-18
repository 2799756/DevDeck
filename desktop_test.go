package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// TestOutputSnapshot 验证完整行、超长中文行、版本复用及清空标志。
func TestOutputSnapshot(t *testing.T) {
	r := &run{}
	a := &App{runs: map[string]*run{"t": r}}
	for _, tc := range []struct {
		raw, want string
		limit     int
	}{
		{"旧行\n新行\n结尾", "新行\n结尾", 13},
		{"旧行\n新行\n结尾", "结尾", 10},
		{strings.Repeat("中", 30000), strings.Repeat("中", (64<<10)/3), 64 << 10},
		{strings.Repeat("中", 100000), strings.Repeat("中", maxLogBytes/3), 0},
	} {
		r.Write([]byte(tc.raw))
		seq, text, truncated := a.logSnapshot("t", 0, tc.limit)
		if seq == 0 || text == nil || *text != tc.want || !utf8.ValidString(*text) || !truncated {
			t.Fatalf("截取输出不符，输入 %d 字节，上限 %d", len(tc.raw), tc.limit)
		}
		if same, unchanged, _ := a.logSnapshot("t", seq, tc.limit); same != seq || unchanged != nil {
			t.Fatal("未变化时重复发送正文")
		}
		a.Clear("t")
		if next, empty, cut := a.logSnapshot("t", seq, tc.limit); next <= seq || empty == nil || *empty != "" || cut {
			t.Fatal("清空应更新版本并移除截断提示")
		}
	}
}

// TestTerminalShellOutput 在临时项目验证已安装 Shell 的中文输入、工作目录和版本更新。
func TestTerminalShellOutput(t *testing.T) {
	for _, opt := range shellOptions() {
		if !opt.Available {
			continue
		}
		t.Run(opt.Key, func(t *testing.T) {
			dir := t.TempDir()
			a := &App{projects: []Project{{ID: "p", Dir: dir}}}
			shells := terminalSet{}
			defer shells.closeAll()
			line := map[string]string{
				"cmd":        "echo [中文:%CD%]",
				"powershell": `Write-Output "[中文:$($PWD.Path)]"`,
				"gitbash":    `echo "[中文:$(pwd -W)]"`,
			}[opt.Key]
			q := desktopRequest{Op: "input", Project: "p", Console: "p", Line: line, Shell: opt.Key}
			marker := "中文"
			if opt.Key == "cmd" {
				// 非中文系统若无法无损转换，必须在创建进程之前拒绝输入。
				if _, err := cmdInput(marker); err != nil {
					if err := shells.command(a, q); err == nil || len(shells) != 0 {
						t.Fatal("不支持的字符不应被替换后执行")
					}
					marker = "cwd"
					q.Line = "echo [cwd:%CD%]"
				}
			}
			if err := shells.command(a, q); err != nil {
				t.Fatal(err)
			}
			var s desktopSnapshot
			want := strings.ToLower("[" + marker + ":" + filepath.ToSlash(dir) + "]")
			deadline := time.Now().Add(10 * time.Second)
			for {
				shells.snapshot(a, "p", &s)
				if strings.Contains(strings.ToLower(filepath.ToSlash(s.Output)), want) {
					break
				}
				if !s.ShellRunning || time.Now().After(deadline) {
					t.Fatalf("工作目录或中文输出异常，包含中文=%t，包含临时目录=%t", strings.Contains(s.Output, "中文"), strings.Contains(strings.ToLower(filepath.ToSlash(s.Output)), strings.ToLower(filepath.ToSlash(dir))))
				}
				time.Sleep(50 * time.Millisecond)
			}
			if s.ShellSeq == 0 || s.ShellKind != opt.Key {
				t.Fatal("缺少终端版本或类型")
			}
			q.Op = "stopShell"
			if err := shells.command(a, q); err != nil {
				t.Fatal(err)
			}
			shells.snapshot(a, "p", &s)
			if s.ShellRunning || !strings.Contains(strings.ToLower(filepath.ToSlash(s.Output)), want) || !strings.Contains(s.Output, "已结束") {
				t.Fatal("结束进程后应保留输出和结束提示")
			}
			stopped := s.ShellSeq
			shells.snapshot(a, "p", &s)
			if s.ShellSeq != stopped || s.Output != "" {
				t.Fatal("停止后不应重复传输同一版本的输出")
			}
			q.Op = "clearShell"
			if err := shells.command(a, q); err != nil {
				t.Fatal(err)
			}
			shells.snapshot(a, "p", &s)
			if s.ShellRunning || s.ShellSeq <= stopped || s.Output != "" {
				t.Fatal("清屏应更新版本且不重新启动进程")
			}
			q.Op = "endShell"
			if err := shells.command(a, q); err != nil {
				t.Fatal(err)
			}
			shells.snapshot(a, "p", &s)
			if s.ShellRunning || s.ShellSeq != 0 || s.Output != "" {
				t.Fatal("关闭后仍残留终端状态")
			}
		})
	}
}

// TestDesktopIsolation 校验任务归属、日志版本和配置隔离。
func TestDesktopIsolation(t *testing.T) {
	a := &App{projects: []Project{{ID: "a", Env: "private", Tasks: []Task{{ID: "one", Command: "private"}}}, {ID: "b"}}, runs: map[string]*run{"one": {}}}
	a.runs["one"].Write([]byte("line"))
	for _, op := range []string{"start", "restart", "stop", "clear"} {
		if a.desktopAction(desktopRequest{Op: op, Project: "b", Task: "one"}) == nil {
			t.Fatal(op)
		}
	}
	q := desktopRequest{Watch: "one"}
	s := a.snapshot(q)
	q.LogSeq = s.LogSeq
	raw, err := json.Marshal(s)
	if err != nil || strings.Contains(string(raw), "private") || s.Log == nil || *s.Log != "line" {
		t.Fatal("invalid snapshot", err)
	}
	if a.snapshot(q).Log != nil {
		t.Fatal("unchanged log")
	}
	if err := a.desktopAction(desktopRequest{Op: "clear", Project: "a", Task: "one"}); err != nil {
		t.Fatal(err)
	}
	if log := a.snapshot(q).Log; log == nil || *log != "" {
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
