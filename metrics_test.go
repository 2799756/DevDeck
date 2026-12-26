package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// readyTestProject 在独立 Job 中启动临时服务，监听端口由 cmd 派生的子进程持有。
func readyTestProject(t testing.TB, count int) (*App, Task, string) {
	t.Helper()
	p := Project{ID: "ready", Dir: t.TempDir()}
	const script = `const s = require("http").createServer((req, res) => res.end());
s.listen(0, "127.0.0.1", () => console.log("LISTEN 127.0.0.1:" + s.address().port));`
	if err := os.WriteFile(filepath.Join(p.Dir, "listen.js"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	for i := range count {
		id := fmt.Sprintf("svc%d", i)
		p.Tasks = append(p.Tasks, Task{ID: id, Name: id, Service: true, Command: "node listen.js", ReadyTimeoutSec: 5})
	}
	a := &App{projects: []Project{p}, runs: map[string]*run{}}
	t.Cleanup(func() { releaseAppExtras(a) })
	for _, task := range p.Tasks {
		if err := a.Run(p.ID, task.ID); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := a.Stop(task.ID); err != nil {
				t.Error(err)
			}
		})
	}
	deadline := time.Now().Add(10 * time.Second)
	var address string
	for _, task := range p.Tasks {
		for {
			log := a.Logs(task.ID)
			if _, rest, ok := strings.Cut(log, "LISTEN "); ok {
				if addr, _, complete := strings.Cut(rest, "\n"); complete {
					address = strings.TrimSpace(addr)
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("等待子进程监听超时：%s", log)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	return a, p.Tasks[count-1], address
}

// TestWaitReadyTargetOnly 验证仅探测目标进程树，不推进任何 CPU 采样基线或其他服务的就绪时间。
func TestWaitReadyTargetOnly(t *testing.T) {
	a, task, address := readyTestProject(t, 2)
	if err := a.waitReady(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	target, other := a.runs[task.ID], a.runs["svc0"]
	if target.Phase != "running" || target.ReadySeconds == 0 || other.ReadySeconds != 0 {
		t.Errorf("就绪状态异常：目标 %+v，其他 %+v", target.Info, other.Info)
	}
	if !target.last.IsZero() || !other.last.IsZero() {
		t.Error("就绪等待不应推进 CPU 采样基线")
	}
	a.mu.Unlock()
	if err := a.Stop(task.ID); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", address)
	if err != nil {
		t.Fatalf("停止后端口未释放：%v", err)
	}
	_ = ln.Close()
	if err := a.waitReady(t.Context(), task); err == nil || !strings.Contains(err.Error(), "已退出") {
		t.Fatalf("停止后错误异常：%v", err)
	}
}

// TestWaitReadyRestartWithoutPort 验证重启后不能沿用旧实例或其他任务的监听端口。
func TestWaitReadyRestartWithoutPort(t *testing.T) {
	a, task, address := readyTestProject(t, 2)
	task.HealthURL = "http://" + address
	if err := a.waitReady(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	old := a.runs[task.ID]
	if old.HealthStatus != "healthy" || old.HealthAt == 0 || !old.healthProbed || old.Phase != "running" || old.ReadySeconds == 0 {
		t.Errorf("HTTP 就绪状态异常：%+v", old.Info)
	}
	if !old.last.IsZero() || !a.runs["svc0"].last.IsZero() {
		t.Error("HTTP 就绪等待不应推进 CPU 采样基线")
	}
	a.mu.Unlock()

	p := a.projects[0]
	if err := os.WriteFile(filepath.Join(p.Dir, "listen.js"), []byte("setInterval(() => {}, 1000)"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.Restart(p.ID, task.ID); err != nil {
		t.Fatal(err)
	}
	task.HealthURL = ""
	task.ReadyTimeoutSec = 3
	if err := a.waitReady(t.Context(), task); err == nil || !strings.Contains(err.Error(), "就绪超时") {
		t.Fatalf("无监听端口的实例应等待超时：%v", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	cur := a.runs[task.ID]
	if cur == old || cur.Phase != "starting" || cur.ReadySeconds != 0 || !cur.last.IsZero() || !a.runs["svc0"].last.IsZero() {
		t.Errorf("重启后就绪轮询状态异常：%+v", cur.Info)
	}
}

// TestWaitReadyReplaced 验证旧实例的 HTTP 成功响应不能放行新实例的下游任务。
func TestWaitReadyReplaced(t *testing.T) {
	old := &run{Info: Info{PID: 1, Phase: "starting"}, job: 1, done: make(chan struct{})}
	next := &run{Info: Info{PID: 2, Phase: "starting"}, job: 1, done: make(chan struct{})}
	a := &App{runs: map[string]*run{"dep": old}}
	defer releaseAppExtras(a)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		a.mu.Lock()
		a.runs["dep"] = next
		close(old.done)
		a.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	err := a.waitReady(t.Context(), Task{ID: "dep", Name: "上游", HealthURL: server.URL})
	if err == nil || !strings.Contains(err.Error(), "已退出") || next.Phase != "starting" || next.healthProbed {
		t.Fatalf("旧实例探活误报成功：%v，当前实例 %+v", err, next.Info)
	}
}

// BenchmarkWaitReady 对已监听的目标执行单轮就绪检查，排除启动和轮询间隔。
func BenchmarkWaitReady(b *testing.B) {
	a, task, address := readyTestProject(b, 8)
	for _, mode := range []string{"Port", "HTTP"} {
		b.Run(mode, func(b *testing.B) {
			if mode == "HTTP" {
				task.HealthURL = "http://" + address
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := a.waitReady(b.Context(), task); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
