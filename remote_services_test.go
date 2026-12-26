package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func remoteServiceFixture(t *testing.T) (*dashboard, string, string) {
	t.Helper()
	dir := t.TempDir()
	p := Project{ID: "p", Dir: dir, Name: "tmp", Env: "ORVIX_REMOTE=secret-value", Tasks: []Task{
		{ID: "svc", Name: "后端", Service: true, Command: "node server.js"},
		{ID: "build", Name: "不可执行", Command: "echo build"},
		{ID: "private", Name: "本机任务", Service: true, Command: "echo hidden", Dir: t.TempDir()},
		{ID: "second", Name: "其他服务", Service: true, Command: "echo hidden"},
	}}
	d := &dashboard{app: &App{projects: []Project{p}, runs: map[string]*run{}, file: filepath.Join(dir, "projects.json")}}
	got, err := d.remoteServices("p", dir, nil)
	if err != nil || len(got) != 2 || got[0].Name != "后端" || got[0].ID == "" || got[0].Running {
		t.Fatal(got, err)
	}
	return d, dir, got[0].ID
}

func TestRemoteServicePermissions(t *testing.T) {
	d, dir, id := remoteServiceFixture(t)
	ctx := context.Background()
	allowed := []string{id}
	got, err := d.remoteServices("p", dir, allowed)
	if err != nil || len(got) != 1 || got[0].ID != id {
		t.Fatal(got, err)
	}
	raw, _ := json.Marshal(got)
	for _, secret := range []string{"secret-value", "server.js", "hidden", "其他服务", "projects.json"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("服务信息未按授权隔离")
		}
	}
	if got, err := d.remoteServices("p", dir, []string{}); err != nil || len(got) != 0 || got == nil {
		t.Fatal(got, err)
	}
	for _, tc := range []struct {
		project, dir, id, action string
		allowed                  []string
	}{
		{"p", dir, id, "start", nil},
		{"p", dir, "svc", "start", allowed},
		{"q", dir, id, "start", allowed},
		{"p", t.TempDir(), id, "stop", allowed},
		{"p", dir, id, "shell", allowed},
	} {
		if err := d.remoteServiceAction(ctx, tc.project, tc.dir, tc.allowed, tc.id, tc.action); err == nil {
			t.Fatal("越界启动被接受")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(d.remoteServiceAction(canceled, "p", dir, allowed, id, "start"), context.Canceled) {
		t.Fatal("已过期的请求仍然有效")
	}
	p := &d.app.projects[0]
	p.Tasks[0].Command = "echo replaced"
	if err := d.remoteServiceAction(ctx, "p", dir, allowed, id, "restart"); !errors.Is(err, errRemoteService) {
		t.Fatal(err)
	}
	p.Tasks[0].Command = "node server.js"
	p.Env = "ORVIX_REMOTE=updated"
	if got, err := d.remoteServices("p", dir, allowed); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	p.Env = "ORVIX_REMOTE=secret-value"
	p.Tasks[0].DependsOn = []string{"second"}
	list, err := d.remoteServices("p", dir, nil)
	if err != nil || len(list) == 0 {
		t.Fatal(list, err)
	}
	if err := d.remoteServiceAction(ctx, "p", dir, []string{list[0].ID}, list[0].ID, "start"); err == nil || !strings.Contains(err.Error(), "依赖") {
		t.Fatal(err)
	}
	if len(d.app.runs) > 0 {
		t.Fatal("意外拉起未授权服务")
	}
}

func TestRemoteServiceLifecycle(t *testing.T) {
	d, dir, id := remoteServiceFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "server.js"), []byte("require('net').createServer().listen(0,'127.0.0.1')"), 0600); err != nil {
		t.Fatal(err)
	}
	defer d.app.Stop("svc")
	allowed := []string{id}
	act := func(action string) error {
		return d.remoteServiceAction(context.Background(), "p", dir, allowed, id, action)
	}
	checkPort := func(port int) {
		t.Helper()
		ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatal(err)
		}
		ln.Close()
	}
	previous := 0
	for _, action := range []string{"start", "restart"} {
		if err := act(action); err != nil {
			t.Fatal(err)
		}
		if act("start") == nil {
			t.Fatal("重复启动未被阻止")
		}
		until := time.Now().Add(10 * time.Second)
		for {
			info := d.app.State()["runs"].(map[string]Info)["svc"]
			if len(info.Ports) > 0 {
				if previous != 0 && info.Ports[0] != previous {
					checkPort(previous)
				}
				previous = info.Ports[0]
				break
			}
			if time.Now().After(until) || info.Status == "failed" {
				t.Fatalf("服务未监听，状态 %s", info.Status)
			}
			time.Sleep(150 * time.Millisecond)
		}
		rows, err := d.remoteServices("p", dir, allowed)
		if err != nil || len(rows) != 1 || !rows[0].Running || rows[0].Status != "运行中" {
			t.Fatal(rows, err)
		}
	}
	if err := act("stop"); err != nil {
		t.Fatal(err)
	}
	checkPort(previous)
	rows, err := d.remoteServices("p", dir, allowed)
	if err != nil || len(rows) != 1 || rows[0].Running || rows[0].Status != "已停止" {
		t.Fatal(rows, err)
	}
}

func TestRemoteServiceRecheck(t *testing.T) {
	d, dir, id := remoteServiceFixture(t)
	ctx := context.Background()
	p := d.app.projects[0]
	tk := p.Tasks[0]
	wd := remoteServiceDir(p, tk)
	action := func() error { return d.remoteServiceAction(ctx, "p", dir, []string{id}, id, "stop") }
	lock := d.app.taskLock(tk.ID)
	lock.Lock()
	err := action()
	lock.Unlock()
	if err == nil {
		t.Fatal("未拒绝并发控制")
	}
	r := &run{projectID: "another", taskID: tk.ID, Info: Info{Phase: "restarting"}}
	d.app.runs[tk.ID] = r
	if err := action(); !errors.Is(err, errRemoteService) || r.stop {
		t.Fatal("误取消其他项目的重启", err)
	}
	r.projectID = p.ID
	// 通过外部校验到真正取得锁之间，本机可能已将同一任务换成另一条命令。
	d.app.projects[0].Tasks = []Task{{ID: tk.ID, Name: tk.Name, Service: true, Command: "echo changed"}}
	if err := d.app.applyRemoteService(ctx, p, tk, id, wd, "stop"); !errors.Is(err, errRemoteService) || r.stop {
		t.Fatal("旧授权未失效", err)
	}
	d.app.projects[0] = p
	if err := action(); err != nil || !r.stop || r.Phase != "stopped" {
		t.Fatal("未取消已授权服务的重启", err)
	}
}

func TestRemoteServiceLog(t *testing.T) {
	d, dir, id := remoteServiceFixture(t)
	r := &run{projectID: "p", taskID: "svc", log: []byte("token=hidden\n服务就绪")}
	d.app.runs["svc"] = r
	if _, err := d.remoteServiceLog("p", dir, nil, id); err == nil {
		t.Fatal("日志未授权")
	}
	if got, err := d.remoteServiceLog("p", dir, []string{id}, id); err != nil || strings.Contains(got, "hidden") || !strings.Contains(got, "服务就绪") {
		t.Fatalf("日志脱敏异常 %q %v", got, err)
	}
	r.projectID = "other"
	if _, err := d.remoteServiceLog("p", dir, []string{id}, id); err == nil {
		t.Fatal("日志串项目")
	}
}
