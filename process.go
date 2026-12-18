package main

import (
	"bytes"

	"fmt"
	"golang.org/x/sys/windows"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"time"
	"unicode/utf16"

	"unsafe"
)

const (

	// PROC_THREAD_ATTRIBUTE_JOB_LIST (Windows 10+) 在创建进程时直接关联 Job Object，避免挂起后再恢复。
	procThreadAttributeJobList = 0x0002000D
	tcpTableOwnerPidListener   = 3
)

var (
	procGetProcessMemoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")
	procGetExtendedTCPTable  = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")
	logSeqCounter            atomic.Uint64
)

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

type Info struct {
	ReadySeconds int     `json:"readySeconds"`
	RestartCount int     `json:"restartCount"`
	PortConflict int     `json:"portConflict"`
	ConflictPID  uint32  `json:"conflictPID"`
	Status       string  `json:"status"`
	PID          int     `json:"pid"`
	CPU          float64 `json:"cpu"`
	Memory       float64 `json:"memory"`
	Seconds      int     `json:"seconds"`
	Ports        []int   `json:"ports"`
	Error        string  `json:"error"`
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
	logDropped  bool
	logCodePage uint32
	seq         uint64
	hasErr      bool
	lastHint    int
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
func (a *App) Run(pid, k string) error { return a.runTask(pid, k, nil) }

// runTask 在启动前再次确认自动重启仍指向同一次失败。
func (a *App) runTask(pid, k string, previous *run) error {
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
	if current.Dir != p.Dir || current.Runtime != p.Runtime || current.Env != p.Env || !reflect.DeepEqual(task, t) {
		return fmt.Errorf("项目配置已更改，请重新启动")
	}
	if previous != nil && (a.runs[k] != previous || previous.stop || !t.Service || !t.AutoRestart || previous.RestartCount >= restartLimit(t)) {
		return nil
	}
	if err := a.start(p, t, env); err != nil {
		return err
	}
	if previous != nil {
		a.runs[k].RestartCount = previous.RestartCount + 1
	}
	return nil
}

// encodeEnvBlock 将环境变量列表编码为 Windows Unicode 环境块。
func encodeEnvBlock(env []string) ([]uint16, error) {
	if len(env) == 0 {
		return []uint16{0, 0}, nil
	}
	sorted := slices.Clone(env)
	slices.SortFunc(sorted, func(a, b string) int {
		ka, _, _ := strings.Cut(a, "=")
		kb, _, _ := strings.Cut(b, "=")
		return strings.Compare(strings.ToUpper(ka), strings.ToUpper(kb))
	})
	block := make([]uint16, 0, len(sorted)*32)
	for _, entry := range sorted {
		if strings.IndexByte(entry, 0) >= 0 {
			return nil, fmt.Errorf("环境变量包含非法空字符")
		}
		block = append(block, utf16.Encode([]rune(entry))...)
		block = append(block, 0)
	}
	block = append(block, 0)
	return block, nil
}

// resolveComSpec 始终从 Windows 系统目录定位命令解释器。
func resolveComSpec() (string, error) {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return "", fmt.Errorf("读取系统目录失败：%w", err)
	}
	return filepath.Join(dir, "cmd.exe"), nil
}

// start 通过扩展启动属性直接将子进程归入 Job Object 后运行。
func (a *App) start(p Project, t Task, env []string) (err error) {
	stdinFile, e := os.Open(os.DevNull)
	if e != nil {
		return e
	}
	defer stdinFile.Close()
	return a.startWithInput(p, t, env, stdinFile, "")
}

// startWithInput 让服务和交互命令行复用同一套进程树托管与输出回收逻辑。
func (a *App) startWithInput(p Project, t Task, env []string, stdinFile *os.File, shellKind string) (err error) {
	comspec, e := resolveComSpec()
	if e != nil {
		return fmt.Errorf("定位命令解释器失败: %w", e)
	}
	rPipe, wPipe, e := os.Pipe()
	if e != nil {
		return e
	}
	defer wPipe.Close()
	defer func() {
		if err != nil {
			_ = rPipe.Close()
		}
	}()

	command := `cmd.exe /d /s /c "chcp 65001 >nul 2>nul & ` + t.Command + `"`
	if shellKind != "" {
		comspec, command, e = resolveShellLaunch(shellKind)
		if e != nil {
			return e
		}
	}
	job, pi, e := launchManaged(comspec, command, p.Dir, nil, env, stdinFile, wPipe, wPipe)
	if e != nil {
		return e
	}
	r := &run{Info: Info{Status: "running", PID: int(pi.ProcessId), Ports: []int{}}, job: job, start: time.Now(), done: make(chan struct{})}
	if shellKind == "cmd" {
		r.logCodePage = cmdCodePage
	}
	fmt.Fprintf(r, "[DevDeck] 启动 %s (PID %d): %s\n", t.Name, r.PID, "命令参数已隐藏")
	a.runs[t.ID] = r

	ioDone := make(chan struct{})
	go func() {
		defer close(ioDone)
		_, _ = io.Copy(r, rPipe)
	}()

	go func() {
		var runErr error
		if _, werr := windows.WaitForSingleObject(pi.Process, windows.INFINITE); werr != nil {
			runErr = werr
		} else {
			var exitCode uint32
			if gerr := windows.GetExitCodeProcess(pi.Process, &exitCode); gerr != nil {
				runErr = gerr
			} else if exitCode != 0 {
				runErr = fmt.Errorf("exit status %d", exitCode)
			}
		}
		_ = windows.CloseHandle(pi.Process)
		// 按需等待启动器派生的服务，用户停止仍由同一作业统一回收。
		if t.FollowTree && runErr == nil {
			for {
				stats, e := accounting(job)
				if e != nil {
					runErr = e
					break
				}
				if stats.Active == 0 {
					break
				}
				time.Sleep(time.Second)
			}
		}

		select {
		case <-ioDone:
		case <-time.After(2 * time.Second):
			_ = windows.TerminateJobObject(job, 1)
			select {
			case <-ioDone:
			case <-time.After(time.Second):
			}
		}
		_ = rPipe.Close()
		var port int
		var owner uint32
		if runErr != nil && t.Service {
			port = extractPortConflictHint(a.Logs(t.ID))
			if port > 0 {
				_, owner = findListeningPortOwner(port)
			}
		}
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
		if runErr != nil && !r.stop {
			r.Status = "failed"
			r.Error = runErr.Error()
			if t.Service {
				r.PortConflict, r.ConflictPID = port, owner

				if t.AutoRestart && r.RestartCount < restartLimit(t) {
					time.AfterFunc(time.Second<<(1+min(2, r.RestartCount)), func() {
						if err := a.runTask(p.ID, t.ID, r); err != nil {
							fmt.Fprintf(r, "[DevDeck] 自动重启失败：%s\n", err)
						}
					})
				}
			}
			fmt.Fprintf(r, "\n[DevDeck] 运行失败 (%s) · 耗时 %ds\n", runErr, r.Seconds)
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

// restartLimit 限制连续异常退出后的重试次数。
func restartLimit(t Task) int {
	if t.MaxRestarts == 0 {
		return 3
	}
	return min(5, max(1, t.MaxRestarts))
}

// Stop 终止受管进程树并等待退出。
func (a *App) Stop(k string) error {
	a.mu.Lock()
	r := a.runs[k]
	if r == nil || !r.active() {
		if r != nil {
			r.stop = true
		}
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

// launchManaged 在创建进程时绑定独立作业对象，仅继承指定的标准流。
func launchManaged(exe, command, dir string, desktop *uint16, env []string, stdinFile, wPipe, stderr *os.File) (job windows.Handle, pi windows.ProcessInformation, err error) {
	var e error
	job, e = windows.CreateJobObject(nil, nil)
	if e != nil {
		return job, pi, e
	}
	defer func() {
		if err != nil {
			windows.CloseHandle(job)
		}
	}()
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, e = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); e != nil {
		return job, pi, e
	}

	appPtr, e := windows.UTF16PtrFromString(exe)
	if e != nil {
		return job, pi, e
	}
	cmdPtr, e := windows.UTF16PtrFromString(command)
	if e != nil {
		return job, pi, e
	}
	var dirPtr *uint16
	if dir != "" {
		dirPtr, e = windows.UTF16PtrFromString(dir)
		if e != nil {
			return job, pi, e
		}
	}
	envBlock, e := encodeEnvBlock(env)
	if e != nil {
		return job, pi, e
	}

	// 与 Go 标准库一致，仅让子进程继承临时副本，原始句柄始终保持原有属性。
	var inherit [3]windows.Handle
	current := windows.CurrentProcess()
	for i, file := range []*os.File{stdinFile, wPipe, stderr} {
		if e = windows.DuplicateHandle(current, windows.Handle(file.Fd()), current, &inherit[i], 0, true, windows.DUPLICATE_SAME_ACCESS); e != nil {
			return job, pi, fmt.Errorf("复制标准流 %d 失败：%w", i, e)
		}
		defer windows.CloseHandle(inherit[i])
	}

	al, e := windows.NewProcThreadAttributeList(2)
	if e != nil {
		return job, pi, e
	}
	defer al.Delete()
	jobList := []windows.Handle{job}
	if e = al.Update(procThreadAttributeJobList, unsafe.Pointer(&jobList[0]), unsafe.Sizeof(jobList[0])); e != nil {
		return job, pi, e
	}
	if e = al.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&inherit[0]), unsafe.Sizeof(inherit)); e != nil {
		return job, pi, e
	}

	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW
	si.ShowWindow = windows.SW_HIDE
	si.Desktop = desktop
	si.StdInput = inherit[0]
	si.StdOutput = inherit[1]
	si.StdErr = inherit[2]
	si.ProcThreadAttributeList = al.List()

	flags := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT)
	e = windows.CreateProcess(appPtr, cmdPtr, nil, nil, true, flags, &envBlock[0], dirPtr, &si.StartupInfo, &pi)
	runtime.KeepAlive(stdinFile)
	runtime.KeepAlive(wPipe)
	runtime.KeepAlive(stderr)
	runtime.KeepAlive(jobList)
	runtime.KeepAlive(inherit)
	runtime.KeepAlive(envBlock)
	if e != nil {
		return job, pi, e
	}
	_ = windows.CloseHandle(pi.Thread)

	return job, pi, nil
}
