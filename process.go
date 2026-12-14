package main

import (
	"fmt"
	netstat "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/windows"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

type Info struct {
	Status  string  `json:"status"`
	PID     int     `json:"pid"`
	CPU     float64 `json:"cpu"`
	Memory  float64 `json:"memory"`
	Seconds int     `json:"seconds"`
	Ports   []int   `json:"ports"`
	Error   string  `json:"error"`
}
type run struct {
	Info
	job         windows.Handle
	start, last time.Time
	cpu         float64
	stop        bool
	done        chan struct{}
	mu          sync.Mutex
	log         []byte
}

func (r *run) active() bool { return r.job != 0 }
func (r *run) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log = append(r.log, b...)
	if len(r.log) > 256*1024 {
		r.log = r.log[len(r.log)-256*1024:]
	}
	return len(b), nil
}
func (a *App) Logs(k string) string {
	a.mu.Lock()
	r := a.runs[k]
	a.mu.Unlock()
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.ToValidUTF8(string(r.log), "�")
}
func (a *App) Clear(k string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r := a.runs[k]; r != nil {
		r.mu.Lock()
		r.log = nil
		r.mu.Unlock()
	}
}
func (a *App) Run(pid, k string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r := a.runs[k]; r != nil && r.active() {
		return fmt.Errorf("任务正在运行")
	}
	for _, p := range a.projects {
		if p.ID == pid {
			for _, t := range p.Tasks {
				if t.ID == k {
					return a.start(p, t)
				}
			}
		}
	}
	return fmt.Errorf("未找到任务")
}
func (a *App) start(p Project, t Task) (err error) {
	job, e := windows.CreateJobObject(nil, nil)
	if e != nil {
		return e
	}
	defer func() {
		if err != nil {
			windows.CloseHandle(job)
		}
	}()
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, e = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); e != nil {
		return e
	}
	r := &run{Info: Info{Status: "running", Ports: []int{}}, job: job, start: time.Now(), done: make(chan struct{})}
	c := exec.Command(os.Getenv("ComSpec"))
	c.Dir = p.Dir
	c.Env = c.Environ()
	for _, v := range strings.Split(p.Env, "\n") {
		if v = strings.TrimSpace(v); v != "" {
			c.Env = append(c.Env, v)
		}
	}
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW, CmdLine: `cmd.exe /d /s /c "chcp 65001 >nul & ` + t.Command + `"`}
	c.Stdout = r
	c.Stderr = r
	c.WaitDelay = 2 * time.Second
	if e = c.Start(); e != nil {
		return e
	}
	r.PID = c.Process.Pid
	h, e := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_SUSPEND_RESUME, false, uint32(r.PID))
	if e == nil {
		defer windows.CloseHandle(h)
		e = windows.AssignProcessToJobObject(job, h)
	}
	if e == nil {
		code, _, _ := windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess").Call(uintptr(h))
		if code != 0 {
			e = fmt.Errorf("启动失败 %x", code)
		}
	}
	if e != nil {
		c.Process.Kill()
		c.Wait()
		return e
	}
	a.runs[t.ID] = r
	go func() {
		e := c.Wait()
		a.mu.Lock()
		defer a.mu.Unlock()
		windows.CloseHandle(job)
		r.job = 0
		r.Seconds = int(time.Since(r.start).Seconds())
		r.Status = "stopped"
		r.PID = 0
		r.Ports = []int{}
		r.Memory = 0
		r.CPU = 0
		if e != nil && !r.stop {
			r.Status = "failed"
			r.Error = e.Error()
			fmt.Fprintf(r, "\n%s\n", e)
		}
		close(r.done)
	}()
	return nil
}
func (a *App) Stop(k string) error {
	a.mu.Lock()
	r := a.runs[k]
	if r == nil || !r.active() {
		a.mu.Unlock()
		return nil
	}
	r.stop = true
	e := windows.TerminateJobObject(r.job, 1)
	a.mu.Unlock()
	if e != nil {
		return e
	}
	select {
	case <-r.done:
		return nil
	case <-time.After(6 * time.Second):
		return fmt.Errorf("等待退出超时")
	}
}
func (a *App) Restart(p, k string) error {
	if e := a.Stop(k); e != nil {
		return e
	}
	return a.Run(p, k)
}
func (a *App) State() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]Info{}
	owners := map[int32]string{}
	now := time.Now()
	for k, r := range a.runs {
		i := r.Info
		if r.active() {
			i.Seconds = int(now.Sub(r.start).Seconds())
			var ids struct {
				Assigned, Count uint32
				IDs             [2048]uintptr
			}
			if windows.QueryInformationJobObject(r.job, 3, uintptr(unsafe.Pointer(&ids)), uint32(unsafe.Sizeof(ids)), nil) == nil {
				var total float64
				for _, n := range ids.IDs[:ids.Count] {
					pid := int32(n)
					owners[pid] = k
					pr := &process.Process{Pid: pid}
					if mem, e := pr.MemoryInfo(); e == nil {
						i.Memory += float64(mem.RSS) / 1048576
					}
					if ts, e := pr.Times(); e == nil {
						total += ts.User + ts.System
					}
				}
				if !r.last.IsZero() && total >= r.cpu {
					i.CPU = min(100, (total-r.cpu)*100/now.Sub(r.last).Seconds()/float64(runtime.NumCPU()))
				}
				r.last = now
				r.cpu = total
			}
		}
		out[k] = i
	}
	if len(owners) > 0 {
		conns, _ := netstat.Connections("tcp")
		for _, c := range conns {
			if k, ok := owners[c.Pid]; ok && c.Status == "LISTEN" {
				i := out[k]
				port := int(c.Laddr.Port)
				found := false
				for _, v := range i.Ports {
					if v == port {
						found = true
					}
				}
				if !found {
					i.Ports = append(i.Ports, port)
					out[k] = i
				}
			}
		}
	}
	return map[string]any{"projects": a.projects, "runs": out}
}
