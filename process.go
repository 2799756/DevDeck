package main

import (
	"bytes"
	"fmt"
	netstat "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/windows"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"
)

const maxLogBytes = 256 * 1024

var (
	procMultiByteToWideChar = windows.NewLazySystemDLL("kernel32.dll").NewProc("MultiByteToWideChar")
	logSeqCounter           atomic.Uint64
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
	seq         uint64
	hasErr      bool
}

// bytesHaveErrorHint 以零分配方式快速检测日志片段是否含常见异常关键词。
func bytesHaveErrorHint(b []byte) bool {
	for _, pat := range [][]byte{
		[]byte("ERROR"), []byte("FATAL"), []byte("SEVERE"),
		[]byte("Exception"), []byte("Caused by:"), []byte("BUILD FAILURE"),
		[]byte("ERR!"), []byte("panic:"), []byte("SyntaxError"), []byte("TypeError"),
	} {
		if bytes.Contains(b, pat) {
			return true
		}
	}
	return false
}

// active 判断任务是否仍持有进程组。
func (r *run) active() bool { return r.job != 0 }

// Write 保留最近的进程输出并按行边界限制容量。
func (r *run) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// 先截取有效尾部，避免追加时临时扩容到上限之外。
	tail := b
	if drop := len(r.log) + len(b) - maxLogBytes; drop > 0 {
		var kept []byte
		if drop >= len(r.log) {
			tail = b[drop-len(r.log):]
		} else {
			kept = r.log[drop:]
		}
		if i := bytes.IndexByte(kept, '\n'); i >= 0 {
			kept = kept[i+1:]
		} else if i := bytes.IndexByte(tail, '\n'); i >= 0 && i+1 < len(tail) {
			kept = nil
			tail = tail[i+1:]
		}
		r.log = r.log[:copy(r.log, kept)]
	}
	if len(r.log)+len(tail) > cap(r.log) {
		next := make([]byte, len(r.log), min(maxLogBytes, max(64, 2*cap(r.log), len(r.log)+len(tail))))
		copy(next, r.log)
		r.log = next
	}
	r.log = append(r.log, tail...)
	if !r.hasErr && bytesHaveErrorHint(b) {
		r.hasErr = true
	}
	r.seq = logSeqCounter.Add(1)
	return len(b), nil
}

// decodeLine 使用 Windows 本地代码页解码非 UTF-8 日志。
func decodeLine(line []byte) string {
	if len(line) == 0 {
		return ""
	}
	n, _, _ := procMultiByteToWideChar.Call(0, 0, uintptr(unsafe.Pointer(&line[0])), uintptr(len(line)), 0, 0)
	if n > 0 {
		buf := make([]uint16, n)
		got, _, _ := procMultiByteToWideChar.Call(0, 0, uintptr(unsafe.Pointer(&line[0])), uintptr(len(line)), uintptr(unsafe.Pointer(&buf[0])), n)
		if got > 0 {
			return syscall.UTF16ToString(buf[:got])
		}
	}
	return strings.ToValidUTF8(string(line), "")
}

// decodeLogBytes 规范化终端回车进度覆盖并按行解码日志字节流。
func decodeLogBytes(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}

	var out strings.Builder
	out.Grow(len(raw))
	for {
		line, rest, found := bytes.Cut(raw, []byte{'\n'})
		line = bytes.TrimRight(line, "\r")
		if i := bytes.LastIndexByte(line, '\r'); i >= 0 {
			line = line[i+1:]
		}
		if utf8.Valid(line) {
			out.Write(line)
		} else {
			out.WriteString(decodeLine(line))
		}
		if !found {
			break
		}
		out.WriteByte('\n')
		raw = rest
	}
	return out.String()
}

// Logs 读取任务日志快照并自动处理编码与回车覆盖。
func (a *App) Logs(k string) string {
	a.mu.Lock()
	r := a.runs[k]
	a.mu.Unlock()
	if r == nil {
		return ""
	}
	r.mu.Lock()
	if bytes.IndexByte(r.log, '\r') < 0 && utf8.Valid(r.log) {
		text := string(r.log)
		r.mu.Unlock()
		return text
	}
	snap := bytes.Clone(r.log)
	r.mu.Unlock()
	return decodeLogBytes(snap)
}

// LogSeq 返回任务日志版本号，用于轻量级增量刷新判断。
func (a *App) LogSeq(k string) uint64 {
	a.mu.Lock()
	r := a.runs[k]
	a.mu.Unlock()
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seq
}

// HasLog 以 O(1) 开销判断任务是否存在非空日志输出，避免解码隐藏任务日志。
func (a *App) HasLog(k string) bool {
	a.mu.Lock()
	r := a.runs[k]
	a.mu.Unlock()
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.log) > 0
}

// HasLogError 以 O(1) 开销判断任务是否退出异常或曾输出错误日志（用于后台红点提醒）。
func (a *App) HasLogError(k string) bool {
	a.mu.Lock()
	r := a.runs[k]
	failed := r != nil && r.Status == "failed"
	a.mu.Unlock()
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hasErr || failed
}

// Clear 清空任务的内存日志。
func (a *App) Clear(k string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r := a.runs[k]; r != nil {
		r.mu.Lock()
		r.log = nil
		r.hasErr = false
		r.seq = logSeqCounter.Add(1)
		r.mu.Unlock()
	}
}

// AppendLog 向已有日志会话追加文本（如在日志视图中按回车插入空行分隔）。
func (a *App) AppendLog(k, text string) bool {
	if text == "" {
		return false
	}
	a.mu.Lock()
	r := a.runs[k]
	a.mu.Unlock()
	if r == nil {
		return false
	}
	_, _ = r.Write([]byte(text))
	return true
}

// taskLocked 在持锁期间查找归属正确的任务。
func (a *App) taskLocked(pid, k string) (Project, Task, error) {
	if r := a.runs[k]; r != nil && r.active() {
		return Project{}, Task{}, fmt.Errorf("任务正在运行")
	}
	for _, p := range a.projects {
		if p.ID == pid {
			for _, t := range p.Tasks {
				if t.ID == k {
					return p, t, nil
				}
			}
		}
	}
	return Project{}, Task{}, fmt.Errorf("未找到任务")
}

// Run 在锁外读取运行环境，启动前重新检查配置与任务状态。
func (a *App) Run(pid, k string) error {
	a.mu.Lock()
	p, t, err := a.taskLocked(pid, k)
	a.mu.Unlock()
	if err != nil {
		return err
	}
	plan := projectRuntime(p, installedRuntimes())
	env, err := childEnvironment(os.Environ(), p, plan)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	current, task, err := a.taskLocked(pid, k)
	if err != nil {
		return err
	}
	if current.Dir != p.Dir || current.Runtime != p.Runtime || current.Env != p.Env || task != t {
		return fmt.Errorf("项目配置已更改，请重新启动")
	}
	return a.start(p, t, env)
}

// start 先绑定进程组再恢复任务执行。
func (a *App) start(p Project, t Task, env []string) (err error) {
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
	c.Env = env
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW, CmdLine: `cmd.exe /d /s /c "chcp 65001 >nul 2>nul & ` + t.Command + `"`}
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
		fmt.Fprintf(r, "[DevDeck] 启动 %s (PID %d): %s\n", t.Name, r.PID, t.Command)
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
			fmt.Fprintf(r, "\n[DevDeck] 运行失败 (%s) · 耗时 %ds\n", e, r.Seconds)
		} else {
			fmt.Fprintf(r, "\n[DevDeck] 已结束 · 耗时 %ds\n", r.Seconds)
		}
		r.mu.Lock()
		if cap(r.log)-len(r.log) > 16384 {
			r.log = bytes.Clone(r.log)
		}
		r.mu.Unlock()
		close(r.done)
	}()
	return nil
}

// Stop 终止受管进程树并等待退出。
func (a *App) Stop(k string) error {
	a.mu.Lock()
	r := a.runs[k]
	if r == nil || !r.active() {
		a.mu.Unlock()
		return nil
	}
	e := windows.TerminateJobObject(r.job, 1)
	r.stop = e == nil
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

// Restart 核对任务归属后停止并重新运行。
func (a *App) Restart(p, k string) error {
	a.mu.Lock()
	valid := false
	for _, proj := range a.projects {
		if proj.ID == p {
			for _, task := range proj.Tasks {
				if task.ID == k {
					valid = true
					break
				}
			}
			break
		}
	}
	a.mu.Unlock()
	if !valid {
		return fmt.Errorf("任务不属于当前项目")
	}
	if e := a.Stop(k); e != nil {
		return e
	}
	return a.Run(p, k)
}

// State 汇总受管进程资源与监听端口。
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
					slices.Sort(i.Ports)
					out[k] = i
				}
			}
		}
	}
	return map[string]any{"projects": a.projects, "runs": out}
}
