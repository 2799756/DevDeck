package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDesktopStopExactGroup(t *testing.T) {
	for _, target := range []string{"api", "API", "未分组", ""} {
		t.Run("group_"+target, func(t *testing.T) {
			a := &App{runs: map[string]*run{}}
			for i, group := range []string{"api", "API", "未分组", ""} {
				id := fmt.Sprint(i)
				a.projects = append(a.projects, Project{ID: id, Group: group, Tasks: []Task{{ID: id, Service: true}}})
				a.runs[id] = &run{Info: Info{Phase: "restarting"}}
			}
			if err := a.desktopAction(desktopRequest{Op: "stopGroup", Group: target}); err != nil {
				t.Fatal(err)
			}
			for _, p := range a.projects {
				if a.runs[p.ID].stop != (p.Group == target) {
					t.Errorf("目标分组 %q，分组 %q 停止状态错误", target, p.Group)
				}
			}
		})
	}
}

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

// TestDesktopIsolation 校验任务归属、日志版本、命令脱敏和环境变量隔离。
func TestDesktopIsolation(t *testing.T) {
	a := &App{projects: []Project{{ID: "a", Env: "SECRET_TOKEN=private-env", Tasks: []Task{{ID: "one", Command: "npm run dev --token=private-cmd", Env: "TASK_SECRET=private-task-env"}}}, {ID: "b"}}, runs: map[string]*run{"one": {}}}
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
	if err != nil || strings.Contains(string(raw), "private-env") || strings.Contains(string(raw), "private-task-env") || strings.Contains(string(raw), "private-cmd") || s.Log == nil || *s.Log != "line" {
		t.Fatal("invalid snapshot", err, string(raw))
	}
	if len(s.Tasks["a"]) != 1 || !strings.Contains(s.Tasks["a"][0].Command, "npm run dev") {
		t.Fatal("缺少脱敏后的命令预览", s.Tasks["a"])
	}
	next := a.snapshot(q)
	if s.Revision == 0 || next.Revision <= s.Revision {
		t.Fatal("桌面快照版本未递增")
	}
	if next.Log != nil {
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
			if runs["cancel"].RestartCount != 0 || restartLimit(Task{}) != 3 || restartLimit(Task{MaxRestarts: 10}) != 10 || restartLimit(Task{MaxRestarts: 99}) != 10 {
				t.Fatal(runs)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("未按时重启")
}

// TestStructuredRunLog 验证结构化行缓冲、误报过滤、堆栈续行继承、错误计数与历史快照留存。
func TestStructuredRunLog(t *testing.T) {
	a := &App{runs: map[string]*run{}}
	r := &run{taskID: "t1", projectID: "p1", taskName: "api", onLog: a.notifyLogAppend}
	a.runs["t1"] = r

	_, _ = r.writeStream("stdout", []byte("INFO compiled with 0 errors, 0 warnings\n"))
	_, _ = r.writeStream("stdout", []byte("INFO loaded ErrorBoundary.tsx (error_count=0)\n"))
	_, _ = r.writeStream("stderr", []byte("java.lang.NullPointerException: boom\n    at com.demo.App.main(App.java:42)\nCaused by: java.io.IOException: disk full\n"))
	_, _ = r.writeStream("stdout", []byte("INFO recovered\n"))

	if a.LogErrorCount("t1") != 1 || !a.HasLogError("t1") {
		t.Fatalf("错误计数异常: count=%d hasErr=%v", a.LogErrorCount("t1"), a.HasLogError("t1"))
	}
	if !strings.Contains(a.LastErrorLine("t1"), "NullPointerException") {
		t.Fatalf("最近错误摘要不符: %q", a.LastErrorLine("t1"))
	}
	entries, hasPrev, truncated, lastID := a.LogEntriesSnapshot([]string{"t1"}, false, 0, false)
	if hasPrev || truncated || lastID == 0 || len(entries) != 6 {
		t.Fatalf("快照条目异常: len=%d hasPrev=%v lastID=%d", len(entries), hasPrev, lastID)
	}
	if entries[0].Level != "info" || entries[1].Level != "info" {
		t.Fatalf("良性日志被误判为错误: %+v %+v", entries[0], entries[1])
	}
	if entries[2].Stream != "stderr" || entries[2].Level != "error" || entries[2].Continuation {
		t.Fatalf("根错误条目异常: %+v", entries[2])
	}
	if !entries[3].Continuation || entries[3].Level != "error" || !entries[4].Continuation || entries[4].Level != "error" {
		t.Fatalf("堆栈续行未继承错误级别: %+v %+v", entries[3], entries[4])
	}

	// 归档后仍可通过 prev=true 回看上次运行的崩溃日志。
	a.archiveRun("t1", r)
	a.Clear("t1")
	if !a.HasPrevLog("t1") || a.LogErrorCount("t1") != 0 {
		t.Fatalf("归档或清空状态异常: hasPrev=%v errCount=%d", a.HasPrevLog("t1"), a.LogErrorCount("t1"))
	}
	prevEntries, prevFlag, _, _ := a.LogEntriesSnapshot([]string{"t1"}, false, 0, true)
	if !prevFlag || len(prevEntries) != 6 {
		t.Fatalf("上次运行快照异常: flag=%v len=%d", prevFlag, len(prevEntries))
	}

	// 系统退出行不得覆盖真实进程错误摘要，也不应重复增加错误计数；无进程错误时可兜底。
	r2 := &run{taskID: "t2", projectID: "p1", taskName: "web", onLog: a.notifyLogAppend}
	a.runs["t2"] = r2
	_, _ = r2.writeStream("stderr", []byte("Error: listen EADDRINUSE: address already in use :::3000\n"))
	r2.writeSystem("\n[Orvix] 运行失败 (exit status 1) · 耗时 1s\n")
	if a.LogErrorCount("t2") != 1 || !strings.Contains(a.LastErrorLine("t2"), "EADDRINUSE") {
		t.Fatalf("系统退出行覆写了真实根因或重复计数: count=%d line=%q", a.LogErrorCount("t2"), a.LastErrorLine("t2"))
	}
	r3 := &run{taskID: "t3", projectID: "p1", taskName: "silent", onLog: a.notifyLogAppend}
	a.runs["t3"] = r3
	r3.writeSystem("\n[Orvix] 运行失败 (exit status 1) · 耗时 0s\n")
	if a.LogErrorCount("t3") != 0 || !strings.Contains(a.LastErrorLine("t3"), "运行失败") {
		t.Fatalf("静默退出兜底摘要异常: count=%d line=%q", a.LogErrorCount("t3"), a.LastErrorLine("t3"))
	}

	// 验证 stopGroup 空分组严格仅作用于未分组项目，不越权影响已分组项目。
	groupedRun := &run{Info: Info{Status: "running", Phase: "restarting", RestartAt: 999}}
	ungroupedRun := &run{Info: Info{Status: "running", Phase: "restarting", RestartAt: 999}}
	a.projects = []Project{
		{ID: "p-grp", Name: "已分组", Group: "后端", Tasks: []Task{{ID: "t-grp", Name: "api", Service: true}}},
		{ID: "p-raw", Name: "未分组", Group: "", Tasks: []Task{{ID: "t-raw", Name: "web", Service: true}}},
	}
	a.runs["t-grp"] = groupedRun
	a.runs["t-raw"] = ungroupedRun
	if err := a.desktopAction(desktopRequest{Op: "stopGroup", Group: ""}); err != nil {
		t.Fatal(err)
	}
	if groupedRun.stop || groupedRun.Phase != "restarting" || !ungroupedRun.stop || ungroupedRun.Phase != "stopped" {
		t.Fatalf("空分组 stopGroup 越权影响了其他分组: grouped=%+v ungrouped=%+v", groupedRun.Info, ungroupedRun.Info)
	}
}

// TestPersistProjectsRaceAndCancelTimer 验证异步防抖写盘串行持久化且在显式保存后取消定时器。
func TestPersistProjectsRaceAndCancelTimer(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "projects.json")
	a := &App{file: file, runs: map[string]*run{}}
	defer releaseAppExtras(a)
	p := Project{ID: "p1", Name: "初始名", Dir: dir, Tasks: []Task{{ID: "t1", Name: "dev", Command: "echo ok", Service: true}}}
	if err := a.SaveProject(p); err != nil {
		t.Fatal(err)
	}
	if err := a.desktopAction(desktopRequest{Op: "touchProject", Project: "p1"}); err != nil {
		t.Fatal(err)
	}
	ex := lookupAppExtras(a)
	if ex == nil {
		t.Fatal("touchProject 应初始化扩展状态")
	}
	ex.mu.Lock()
	armed := ex.touchTimer != nil
	ex.mu.Unlock()
	if !armed {
		t.Fatal("touchProject 应挂起防抖写盘定时器")
	}

	p.Name = "更新后名"
	if err := a.SaveProject(p); err != nil {
		t.Fatal(err)
	}
	ex.mu.Lock()
	stillArmed := ex.touchTimer != nil
	ex.mu.Unlock()
	if stillArmed {
		t.Fatal("SaveProject 成功后应停止并清空 touchTimer")
	}

	// 并发执行 PersistProjectsSnapshot 与 SaveProject，确认最终落盘与内存一致且无写冲突。
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 10 {
			_ = a.PersistProjectsSnapshot()
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 10 {
			next := p
			next.Name = fmt.Sprintf("并发名-%d", i)
			_ = a.SaveProject(next)
		}
	}()
	wg.Wait()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var saved []Project
	if err := decodeProjects(raw, &saved); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	wantName := a.projects[0].Name
	a.mu.Unlock()
	if len(saved) != 1 || saved[0].Name != wantName {
		t.Fatalf("并发写盘覆盖了最新配置：disk=%+v mem=%q", saved, wantName)
	}
}

// TestAppExtrasNoResurrectionAndTaskPrune 验证只读查询不死灰复燃且删任务清理残留快照与任务锁。
func TestAppExtrasNoResurrectionAndTaskPrune(t *testing.T) {
	tmp := &App{runs: map[string]*run{}}
	tmp.notifyDirty()
	tmp.notifyLogAppend("t1")
	tmp.notifyLogReset("t1")
	if tmp.HasPrevLog("t1") {
		t.Fatal("空 App 不应存在历史日志")
	}
	_, _, _, _ = tmp.LogEntriesSnapshot([]string{"t1"}, false, 0, true)
	if lookupAppExtras(tmp) != nil {
		t.Fatal("只读和通知不应创建日志状态")
	}

	dir := t.TempDir()
	a := &App{file: filepath.Join(dir, "projects.json"), runs: map[string]*run{}}
	defer releaseAppExtras(a)
	p := Project{
		ID: "p1", Name: "demo", Dir: dir,
		Tasks: []Task{
			{ID: "keep", Name: "保留", Command: "echo 1"},
			{ID: "drop", Name: "删除", Command: "echo 2"},
		},
	}
	if err := a.SaveProject(p); err != nil {
		t.Fatal(err)
	}
	oldRun := &run{taskID: "drop", projectID: "p1", taskName: "删除"}
	_, _ = oldRun.writeStream("stdout", []byte("old crash log\n"))
	a.archiveRun("drop", oldRun)
	_ = a.taskLock("drop")
	_ = a.taskLock("keep")

	// 移除任务 drop 后，prevRuns 与 taskLocks 均应同步清理。
	p.Tasks = p.Tasks[:1]
	if err := a.SaveProject(p); err != nil {
		t.Fatal(err)
	}
	ex := lookupAppExtras(a)
	ex.mu.Lock()
	_, hasDropPrev := ex.prevRuns["drop"]
	_, hasDropLock := ex.taskLocks["drop"]
	_, hasKeepLock := ex.taskLocks["keep"]
	ex.mu.Unlock()
	if hasDropPrev || hasDropLock || !hasKeepLock {
		t.Fatalf("删除任务后扩展状态清理不完整：dropPrev=%v dropLock=%v keepLock=%v", hasDropPrev, hasDropLock, hasKeepLock)
	}

	// 释放后再触发通知也不得重建日志状态。
	releaseAppExtras(a)
	a.notifyDirty()
	a.notifyLogAppend("keep")
	a.notifyLogReset("keep")
	if lookupAppExtras(a) != nil {
		t.Fatal("释放后重新创建了日志状态")
	}
}

// TestWaitReadyCancelByStopAndContext 验证 waitReady 不占 taskLock 且可被 Stop 或请求上下文秒级打断。
func TestWaitReadyCancelByStopAndContext(t *testing.T) {
	// 分配一个已关闭的回环端口，确保健康探活持续失败以进入就绪等待。
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	dir := t.TempDir()
	a := &App{runs: map[string]*run{}}
	defer releaseAppExtras(a)
	depTask := Task{
		ID: "dep", Name: "慢依赖", Service: true,
		HealthURL:       fmt.Sprintf("http://127.0.0.1:%d/ready", closedPort),
		ReadyTimeoutSec: 60,
		Command:         "echo dep",
	}
	webTask := Task{
		ID: "web", Name: "前端", Service: true,
		DependsOn: []string{"dep"},
		Command:   "echo web",
	}
	p := Project{ID: "p1", Name: "demo", Dir: dir, Tasks: []Task{depTask, webTask}}
	a.projects = []Project{p}
	// 模拟已运行但尚未就绪的上游依赖进程（job=1 表示活跃，PID=当前进程避免误判退出）。
	depDone := make(chan struct{})
	a.runs["dep"] = &run{Info: Info{PID: os.Getpid(), Status: "running", Phase: "starting"}, job: 1, done: depDone}

	// 1. 通过 Stop(web) 秒级打断等待，且等待期间 taskLock("web") 未被占用。
	startErrCh := make(chan error, 1)
	go func() {
		startErrCh <- a.startTaskWithDeps(context.Background(), p, webTask)
	}()
	// 等待 waitReady 进入就绪轮询。
	time.Sleep(150 * time.Millisecond)

	lockAcquired := make(chan struct{})
	go func() {
		mu := a.taskLock("web")
		mu.Lock()
		mu.Unlock()
		close(lockAcquired)
	}()
	select {
	case <-lockAcquired:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("waitReady 期间 taskLock(web) 被阻塞")
	}

	cancelAt := time.Now()
	if err := a.Stop("web"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-startErrCh:
		if err == nil || time.Since(cancelAt) > 2*time.Second {
			t.Fatalf("Stop 未能秒级打断 waitReady：err=%v elapsed=%v", err, time.Since(cancelAt))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop 未能打断 startTaskWithDeps")
	}

	// 2. 通过父 context 取消秒级打断 waitReady。
	ctx, cancel := context.WithCancel(context.Background())
	errCh2 := make(chan error, 1)
	go func() {
		errCh2 <- a.waitReady(ctx, depTask)
	}()
	time.Sleep(100 * time.Millisecond)
	cancelAt = time.Now()
	cancel()
	select {
	case err := <-errCh2:
		if err == nil || time.Since(cancelAt) > 2*time.Second {
			t.Fatalf("context.Cancel 未能秒级打断 waitReady：err=%v elapsed=%v", err, time.Since(cancelAt))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("context.Cancel 未能打断 waitReady")
	}
}

// TestRunEntriesO1Compaction 验证结构化日志超上限后按 O(1) 懒压缩淘汰并保持错误计数与快照精确。
func TestRunEntriesO1Compaction(t *testing.T) {
	a := &App{runs: map[string]*run{}}
	defer releaseAppExtras(a)
	r := &run{taskID: "t1", projectID: "p1", taskName: "api"}
	a.runs["t1"] = r

	// 先写入 5 条错误，再写入足够多普通日志将这 5 条错误全部淘汰，最后再写入 2 条新错误。
	for i := range 5 {
		_, _ = r.writeStream("stderr", []byte(fmt.Sprintf("ERROR old-%d\n", i)))
	}
	for i := range maxRunLogLines + 1500 {
		_, _ = r.writeStream("stdout", []byte(fmt.Sprintf("INFO line-%d\n", i)))
	}
	_, _ = r.writeStream("stderr", []byte("ERROR fresh-1\n"))
	_, _ = r.writeStream("stderr", []byte("ERROR fresh-2\n"))

	entries, _, truncated, lastID := a.LogEntriesSnapshot([]string{"t1"}, false, 0, false)
	if !truncated || len(entries) != maxRunLogLines || lastID == 0 {
		t.Fatalf("环形淘汰快照异常：len=%d truncated=%v lastID=%d", len(entries), truncated, lastID)
	}
	if a.LogErrorCount("t1") != 2 || !strings.Contains(a.LastErrorLine("t1"), "fresh-2") {
		t.Fatalf("淘汰后错误计数或摘要不准确：count=%d last=%q", a.LogErrorCount("t1"), a.LastErrorLine("t1"))
	}
	if entries[len(entries)-1].Raw != "ERROR fresh-2" {
		t.Fatalf("末尾条目不匹配：%q", entries[len(entries)-1].Raw)
	}
	for i := 1; i < len(entries); i++ {
		if entries[i].ID <= entries[i-1].ID {
			t.Fatalf("条目 ID 未严格递增：%d <= %d", entries[i].ID, entries[i-1].ID)
		}
	}
	r.mu.Lock()
	head := r.entryHead
	r.mu.Unlock()
	if head >= 1024 {
		t.Fatalf("头部空洞未按批量阈值压缩：entryHead=%d", head)
	}
}

// TestManualHealthCheckVerifiesTargetRun 验证手动健康检查仅向同实例且活跃的 *run 回写结果。
func TestManualHealthCheckVerifiesTargetRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	a := &App{
		projects: []Project{{
			ID: "p1", Name: "demo", Dir: t.TempDir(),
			Tasks: []Task{{ID: "t1", Name: "api", Service: true, HealthURL: srv.URL}},
		}},
		runs: map[string]*run{},
	}
	defer releaseAppExtras(a)

	// 1. 非活跃旧实例（job == 0）不应被回写健康状态与运行阶段。
	inactive := &run{Info: Info{PID: os.Getpid(), Status: "stopped", Phase: "stopped"}}
	a.runs["t1"] = inactive
	_ = a.snapshot(desktopRequest{Op: "health", Project: "p1", Task: "t1"})
	if inactive.HealthStatus != "" || inactive.Phase != "stopped" {
		t.Fatalf("非活跃实例被误回写：%+v", inactive.Info)
	}

	// 2. 活跃同实例（job != 0）正常回写 healthy 与 running。
	active := &run{Info: Info{PID: os.Getpid(), Status: "running", Phase: "starting"}, job: 1}
	a.runs["t1"] = active
	_ = a.snapshot(desktopRequest{Op: "health", Project: "p1", Task: "t1"})
	if active.HealthStatus != "healthy" || active.Phase != "running" || active.HealthAt == 0 {
		t.Fatalf("活跃实例未正确回写健康状态：%+v", active.Info)
	}
}

func TestLogSnapshotBoundaries(t *testing.T) {
	r := &run{taskID: "a"}
	a := &App{runs: map[string]*run{"a": r}}
	defer releaseAppExtras(a)
	r.Write([]byte("first\nold\rnew\n中文\n"))
	_, text, cut := a.logSnapshot("a", 0, 8)
	if !cut || *text != "中文\n" {
		t.Fatal(cut, *text)
	}
	a.archiveRun("a", r)
	for _, prev := range []bool{false, true} {
		rows, _, _, last := a.LogEntriesSnapshot([]string{"a"}, false, 0, prev)
		if len(rows) != 3 {
			t.Fatal(rows)
		}
		rows[2].Raw = "other"
		tail, _, _, cursor := a.LogEntriesSnapshot([]string{"a"}, false, rows[1].ID, prev)
		if len(tail) != 1 || tail[0].Raw != "中文" || cursor != last {
			t.Fatal(tail, cursor)
		}
		if rest, _, _, cursor := a.LogEntriesSnapshot([]string{"a"}, false, ^uint64(0), prev); len(rest) != 0 || cursor != ^uint64(0) {
			t.Fatal(rest, cursor)
		}
	}
}
