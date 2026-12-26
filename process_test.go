package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestRestartConfigChange(t *testing.T) {
	for _, mode := range []string{"command", "disabled", "remove", "rename", "saveFailure"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			task := Task{ID: "s", Name: "服务", Service: true, AutoRestart: true, Command: "echo old"}
			p := Project{ID: "p", Name: "项目", Dir: dir, Tasks: []Task{task}}
			r := &run{Info: Info{Phase: "restarting", Status: "failed", RestartAt: time.Now().Add(time.Hour).UnixMilli()}, restartTimer: time.AfterFunc(time.Hour, func() {})}
			defer r.restartTimer.Stop()
			a := &App{projects: []Project{p}, runs: map[string]*run{"s": r}, file: filepath.Join(dir, "projects.json")}
			switch mode {
			case "command":
				task.Command = "echo changed"
			case "disabled":
				task.AutoRestart = false
			case "rename":
				task.Name = "显示名称"
			case "saveFailure":
				a.file = filepath.Join(dir, "missing", "projects.json")
				task.AutoRestart = false
			}
			p.Tasks = []Task{task}
			if mode == "remove" {
				p.Tasks = nil
			}
			err := a.SaveProject(p)
			if (err != nil) != (mode == "saveFailure") {
				t.Fatal(err)
			}
			if mode == "rename" || mode == "saveFailure" {
				if r.stop || r.restartTimer == nil || r.Phase != "restarting" {
					t.Fatal("误取消重启")
				}
			} else if !r.stop || r.restartTimer != nil || r.RestartAt != 0 || r.Phase == "restarting" {
				t.Fatal("旧配置仍会自动重启")
			}
		})
	}
}

func TestLifecycle(t *testing.T) {
	d := t.TempDir()
	a := &App{runs: map[string]*run{}, file: filepath.Join(d, "projects.json")}
	os.WriteFile(filepath.Join(d, "package.json"), []byte(`{"scripts":{"dev":"node server.js"}}`), 0600)
	os.WriteFile(filepath.Join(d, "server.js"), []byte(`require("net").createServer().listen(0,"127.0.0.1",()=>console.log(process.env.ORVIX_TEST))`), 0600)
	p := a.Detect(d)
	p.Env = "ORVIX_TEST=ready"
	if len(p.Tasks) != 1 {
		t.Fatal(p)
	}
	k := p.Tasks[0].ID
	if e := a.SaveProject(p); e != nil {
		t.Fatal(e)
	}
	if e := a.Run(p.ID, k); e != nil {
		t.Fatal(e)
	}
	defer a.Stop(k)
	if a.Restart("unknown", k) == nil || a.State()["runs"].(map[string]Info)[k].Status != "running" {
		t.Fatal("invalid restart interrupted running task")
	}
	port := 0
	for i := 0; i < 2; i++ {
		if i > 0 {
			if e := a.Restart(p.ID, k); e != nil {
				t.Fatal(e)
			}
		}
		deadline := time.Now().Add(12 * time.Second)
		for {
			v := a.State()["runs"].(map[string]Info)[k]
			if v.Memory > 0 && len(v.Ports) > 0 && strings.Contains(a.Logs(k), "ready") {
				port = v.Ports[0]
				break
			}
			if time.Now().After(deadline) || v.Status == "failed" {
				t.Fatal(v, a.Logs(k))
			}
			time.Sleep(250 * time.Millisecond)
		}
		if a.Run(p.ID, k) == nil {
			t.Fatal("duplicate launch")
		}
	}
	if e := a.Stop(k); e != nil {
		t.Fatal(e)
	}
	l, e := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if e != nil {
		t.Fatal(e)
	}
	l.Close()
}

// TestTaskDirAndStreamSeparation 验证任务级工作目录、环境变量覆盖以及 stdout/stderr 分流采集。
func TestTaskDirAndStreamSeparation(t *testing.T) {
	d := t.TempDir()
	sub := filepath.Join(d, "svc")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "emit.js"), []byte(`console.log("OUT:" + process.env.MY_VAL + ":" + process.cwd()); console.error("ERR:boom");`), 0600); err != nil {
		t.Fatal(err)
	}
	a := &App{runs: map[string]*run{}, file: filepath.Join(d, "projects.json")}
	p := Project{
		ID:   "p",
		Name: "demo",
		Dir:  d,
		Env:  "MY_VAL=from-proj",
		Tasks: []Task{{
			ID:      "t",
			Name:    "emit",
			Command: "node emit.js",
			Dir:     "svc",
			Env:     "MY_VAL=from-task",
			Service: false,
		}},
	}
	if err := a.SaveProject(p); err != nil {
		t.Fatal(err)
	}
	if err := a.Run(p.ID, "t"); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	r := a.runs["t"]
	a.mu.Unlock()
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		t.Fatal("子任务退出超时")
	}
	entries, _, _, _ := a.LogEntriesSnapshot([]string{"t"}, false, 0, false)
	var sawStartCmd, sawOut, sawErr bool
	for _, e := range entries {
		if e.Stream == "system" && strings.Contains(e.Raw, "[Orvix] 启动 emit") && strings.Contains(e.Raw, "node emit.js") && !strings.Contains(e.Raw, "命令参数已隐藏") {
			sawStartCmd = true
		}
		if e.Stream == "stdout" && strings.Contains(e.Raw, "OUT:from-task:") && strings.Contains(strings.ToLower(e.Raw), strings.ToLower(sub)) {
			sawOut = true
		}
		if e.Stream == "stderr" && strings.Contains(e.Raw, "ERR:boom") {
			sawErr = true
		}
	}
	if !sawStartCmd || !sawOut || !sawErr {
		t.Fatalf("任务启动命令/目录/变量或分流异常: sawStartCmd=%v sawOut=%v sawErr=%v entries=%+v", sawStartCmd, sawOut, sawErr, entries)
	}
}

// TestFindManagedTaskByPIDZeroHandleLeak 验证两轮 PID 查找命中主进程不复制句柄且全路径关闭 Job 句柄。
func TestFindManagedTaskByPIDZeroHandleLeak(t *testing.T) {
	var jobs []windows.Handle
	for range 3 {
		job, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}
	defer func() {
		for _, job := range jobs {
			_ = windows.CloseHandle(job)
		}
	}()
	a := &App{runs: map[string]*run{
		"t1": {Info: Info{PID: 999991}, job: jobs[0]},
		"t2": {Info: Info{PID: 999992}, job: jobs[1]},
		"t3": {Info: Info{PID: 999993}, job: jobs[2]},
	}}
	// 先热身一次，随后连续多轮测试主 PID 命中与未命中路径，核对进程内核句柄数不增长。
	_ = a.findManagedTaskByPID(999992)
	_ = a.findManagedTaskByPID(999999)
	procHandleCount := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")
	readHandleCount := func() uint32 {
		var count uint32
		r1, _, err := procHandleCount.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&count)))
		if r1 == 0 {
			t.Fatalf("GetProcessHandleCount 失败：%v", err)
		}
		return count
	}
	before := readHandleCount()
	for range 40 {
		if got := a.findManagedTaskByPID(999991); got != "t1" {
			t.Fatalf("主 PID 匹配异常：%q", got)
		}
		if got := a.findManagedTaskByPID(999992); got != "t2" {
			t.Fatalf("主 PID 匹配异常：%q", got)
		}
		if got := a.findManagedTaskByPID(999999); got != "" {
			t.Fatalf("未托管 PID 误匹配：%q", got)
		}
	}
	after := readHandleCount()
	if after > before+4 {
		t.Fatalf("检测到 Job 句柄泄漏：before=%d after=%d", before, after)
	}
}
