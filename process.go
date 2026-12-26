package main

import (
	"bytes"
	"context"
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
	ReadySeconds   int     `json:"readySeconds"`
	RestartCount   int     `json:"restartCount"`
	PortConflict   int     `json:"portConflict"`
	ConflictPID    uint32  `json:"conflictPID"`
	ConflictName   string  `json:"conflictName,omitempty"`
	ConflictTaskID string  `json:"conflictTaskID,omitempty"`
	Status         string  `json:"status"`
	Phase          string  `json:"phase,omitempty"`
	HealthStatus   string  `json:"healthStatus,omitempty"`
	HealthDetail   string  `json:"healthDetail,omitempty"`
	HealthAt       int64   `json:"healthAt,omitempty"`
	RestartAt      int64   `json:"restartAt,omitempty"`
	LastErrorLine  string  `json:"lastErrorLine,omitempty"`
	PID            int     `json:"pid"`
	CPU            float64 `json:"cpu"`
	Memory         float64 `json:"memory"`
	Seconds        int     `json:"seconds"`
	Ports          []int   `json:"ports"`
	Error          string  `json:"error"`
}

type run struct {
	Info
	job            windows.Handle
	start, last    time.Time
	cpu            float64
	stop           bool
	done           chan struct{}
	restartTimer   *time.Timer
	healthProbed   bool
	mu             sync.Mutex
	log            []byte
	logDropped     bool
	logCodePage    uint32
	seq            uint64
	hasErr         bool
	lastHint       int
	entries        []LogEntry
	entryHead      int
	entryBytes     int
	entriesDropped bool
	errCount       int
	lastErrLine    string
	partials       map[string]*streamPartial
	taskID         string
	projectID      string
	taskName       string
	onLog          func(taskID string)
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

// runTask 在启动前再次确认自动重启仍指向同一次失败，并合并任务级目录与变量。
func (a *App) runTask(pid, k string, previous *run) error {
	a.mu.Lock()
	p, t, err := a.taskLocked(pid, k)
	a.mu.Unlock()
	if err != nil {
		return err
	}
	workDir, err := resolveTaskDir(p.Dir, t.Dir)
	if err != nil {
		return err
	}
	env, _, err := childEnvironment(p, t.Env)
	if err != nil {
		return err
	}
	a.mu.Lock()
	current, task, err := a.taskLocked(pid, k)
	if err != nil {
		a.mu.Unlock()
		return err
	}
	if current.Dir != p.Dir || current.Runtime != p.Runtime || current.Env != p.Env || !reflect.DeepEqual(task, t) {
		a.mu.Unlock()
		return fmt.Errorf("项目配置已更改，请重新启动")
	}
	if previous != nil && (a.runs[k] != previous || previous.stop || !t.Service || !t.AutoRestart || previous.RestartCount >= restartLimit(t)) {
		a.mu.Unlock()
		return nil
	}
	if err := a.start(p, t, workDir, env); err != nil {
		a.mu.Unlock()
		return err
	}
	if previous != nil {
		a.runs[k].RestartCount = previous.RestartCount + 1
	}
	a.mu.Unlock()
	a.notifyDirty()
	return nil
}

// encodeEnvBlock 对环境变量按大写键名去重（后写胜出）后编码为 Windows Unicode 环境块。
func encodeEnvBlock(env []string) ([]uint16, error) {
	if len(env) == 0 {
		return []uint16{0, 0}, nil
	}
	dedup := make([]string, 0, len(env))
	indexByKey := make(map[string]int, len(env))
	for _, entry := range env {
		if strings.IndexByte(entry, 0) >= 0 {
			return nil, fmt.Errorf("环境变量包含非法空字符")
		}
		k, _, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		upper := strings.ToUpper(k)
		if idx, exists := indexByKey[upper]; exists {
			dedup[idx] = entry
		} else {
			indexByKey[upper] = len(dedup)
			dedup = append(dedup, entry)
		}
	}
	if len(dedup) == 0 {
		return []uint16{0, 0}, nil
	}
	slices.SortFunc(dedup, func(a, b string) int {
		ka, _, _ := strings.Cut(a, "=")
		kb, _, _ := strings.Cut(b, "=")
		return strings.Compare(strings.ToUpper(ka), strings.ToUpper(kb))
	})
	block := make([]uint16, 0, len(dedup)*32)
	for _, entry := range dedup {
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
func (a *App) start(p Project, t Task, workDir string, env []string) (err error) {
	stdinFile, e := os.Open(os.DevNull)
	if e != nil {
		return e
	}
	defer stdinFile.Close()
	return a.startWithInput(p, t, workDir, env, stdinFile, "")
}

// findManagedTaskByPID 检查指定 PID 是否归属于本应用托管的其他活跃任务进程树。
func (a *App) findManagedTaskByPID(pid uint32) string {
	if pid == 0 {
		return ""
	}
	type jobRef struct {
		id  string
		job windows.Handle
	}
	var refs []jobRef
	defer func() {
		for _, ref := range refs {
			_ = windows.CloseHandle(ref.job)
		}
	}()

	a.mu.Lock()
	// 第一轮仅比对主进程 PID，命中立即返回且不复制任何 Job 句柄。
	for id, r := range a.runs {
		if r != nil && r.active() && uint32(r.PID) == pid {
			a.mu.Unlock()
			return id
		}
	}
	// 第二轮仅在主 PID 未命中时复制活跃任务 Job 句柄，供锁外查询进程树成员。
	self := windows.CurrentProcess()
	for id, r := range a.runs {
		if r == nil || !r.active() {
			continue
		}
		var dup windows.Handle
		if windows.DuplicateHandle(self, r.job, self, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS) == nil {
			refs = append(refs, jobRef{id: id, job: dup})
		}
	}
	a.mu.Unlock()

	for _, ref := range refs {
		var ids struct {
			Assigned, Count uint32
			IDs             [2048]uintptr
		}
		if windows.QueryInformationJobObject(ref.job, 3, uintptr(unsafe.Pointer(&ids)), uint32(unsafe.Sizeof(ids)), nil) == nil {
			for _, n := range ids.IDs[:min(int(ids.Count), len(ids.IDs))] {
				if uint32(n) == pid {
					return ref.id
				}
			}
		}
	}
	return ""
}

// startWithInput 拆分 stdout 与 stderr 管道，让服务与终端共用进程树托管与结构化日志回收。
func (a *App) startWithInput(p Project, t Task, workDir string, env []string, stdinFile *os.File, shellKind string) (err error) {
	if workDir == "" {
		workDir = p.Dir
	}
	comspec, e := resolveComSpec()
	if e != nil {
		return fmt.Errorf("定位命令解释器失败: %w", e)
	}
	outR, outW, e := os.Pipe()
	if e != nil {
		return e
	}
	defer outW.Close()
	errR, errW, e := os.Pipe()
	if e != nil {
		_ = outR.Close()
		return e
	}
	defer errW.Close()
	defer func() {
		if err != nil {
			_ = outR.Close()
			_ = errR.Close()
		}
	}()

	command := `cmd.exe /d /s /c "chcp 65001 >nul 2>nul & ` + t.Command + `"`
	if shellKind != "" {
		comspec, command, e = resolveShellLaunch(shellKind)
		if e != nil {
			return e
		}
	}
	job, pi, e := launchManaged(comspec, command, workDir, nil, env, stdinFile, outW, errW)
	if e != nil {
		return e
	}

	// 启动新实例前取消旧实例待触发的自动重启并归档上次日志快照。
	if old := a.runs[t.ID]; old != nil {
		if old.restartTimer != nil {
			old.restartTimer.Stop()
			old.restartTimer = nil
		}
		a.archiveRun(t.ID, old)
	}

	phase := "running"
	if t.Service && shellKind == "" {
		phase = "starting"
	}
	r := &run{
		Info: Info{
			Status:       "running",
			Phase:        phase,
			HealthStatus: "unknown",
			PID:          int(pi.ProcessId),
			Ports:        []int{},
		},
		job:       job,
		start:     time.Now(),
		done:      make(chan struct{}),
		taskID:    t.ID,
		projectID: p.ID,
		taskName:  t.Name,
		onLog:     a.notifyLogAppend,
	}
	if shellKind == "cmd" {
		r.logCodePage = cmdCodePage
	}
	a.runs[t.ID] = r
	resetSeq := logEntryCounter.Add(1)
	a.notifyLogResetSeq(t.ID, resetSeq)
	if cmdText := strings.TrimSpace(t.Command); cmdText != "" {
		r.writeSystem(fmt.Sprintf("[Orvix] 启动 %s (PID %d): %s\n", t.Name, r.PID, cmdText))
	} else {
		r.writeSystem(fmt.Sprintf("[Orvix] 启动 %s (PID %d)\n", t.Name, r.PID))
	}

	ioDone := make(chan struct{})
	var ioWG sync.WaitGroup
	ioWG.Add(2)
	go func() {
		defer ioWG.Done()
		_, _ = io.Copy(runStreamWriter{r: r, stream: "stdout"}, outR)
	}()
	go func() {
		defer ioWG.Done()
		_, _ = io.Copy(runStreamWriter{r: r, stream: "stderr"}, errR)
	}()
	go func() {
		ioWG.Wait()
		close(ioDone)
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
		_ = outR.Close()
		_ = errR.Close()
		r.flushStreams()

		var port int
		var owner uint32
		var conflictName, conflictTaskID string
		if runErr != nil && t.Service {
			port = extractPortConflictHint(a.Logs(t.ID))
			if port > 0 {
				_, owner = findListeningPortOwner(port)
				if owner != 0 {
					conflictName = processImageName(owner)
					conflictTaskID = a.findManagedTaskByPID(owner)
				}
			}
		}

		a.mu.Lock()
		windows.CloseHandle(job)
		r.job = 0
		r.Seconds = int(time.Since(r.start).Seconds())
		r.Status = "stopped"
		r.Phase = "stopped"
		r.PID = 0
		r.Ports = []int{}
		r.Memory = 0
		r.CPU = 0
		r.HealthStatus = "unknown"
		r.HealthDetail = ""
		r.RestartAt = 0
		r.mu.Lock()
		r.LastErrorLine = r.lastErrLine
		r.mu.Unlock()

		if runErr != nil && !r.stop {
			r.Status = "failed"
			r.Phase = "failed"
			r.Error = runErr.Error()
			if t.Service {
				r.PortConflict = port
				r.ConflictPID = owner
				r.ConflictName = conflictName
				r.ConflictTaskID = conflictTaskID

				// 运行期间可能关闭了自动重启或调低了上限，以当前保存的设置为准。
				_, current, lookupErr := a.taskLocked(p.ID, t.ID)
				if lookupErr == nil && current.AutoRestart && r.RestartCount < restartLimit(current) {
					delay := time.Second << (1 + min(2, r.RestartCount))
					r.Phase = "restarting"
					r.RestartAt = time.Now().Add(delay).UnixMilli()
					r.restartTimer = time.AfterFunc(delay, func() {
						if err := a.runTask(p.ID, t.ID, r); err != nil {
							r.writeSystem(fmt.Sprintf("[Orvix] 自动重启失败：%s\n", err))
							a.mu.Lock()
							if a.runs[t.ID] == r && !r.active() {
								r.Phase = "failed"
								r.RestartAt = 0
								r.restartTimer = nil
							}
							a.mu.Unlock()
							a.notifyDirty()
						}
					})
				}
			}
			r.writeSystem(fmt.Sprintf("\n[Orvix] 运行失败 (%s) · 耗时 %ds\n", runErr, r.Seconds))
		} else {
			r.writeSystem(fmt.Sprintf("\n[Orvix] 已结束 · 耗时 %ds\n", r.Seconds))
		}
		r.mu.Lock()
		if cap(r.log)-len(r.log) > 16384 {
			r.log = bytes.Clone(r.log)
		}
		r.LastErrorLine = r.lastErrLine
		r.mu.Unlock()

		close(r.done)
		a.mu.Unlock()
		a.notifyDirty()
	}()
	return nil
}

// triggerInitialHealthProbe 在服务首次监听端口后异步探活一次并回写健康状态。
func (a *App) triggerInitialHealthProbe(t Task, r *run, ports []int) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		status, detail := probeTaskHealth(ctx, t, ports)
		now := time.Now().UnixMilli()
		changed := false
		a.mu.Lock()
		if a.runs[t.ID] == r && r.active() {
			r.HealthStatus = status
			r.HealthDetail = detail
			r.HealthAt = now
			if status == "healthy" {
				r.Phase = "running"
			}
			changed = true
		}
		a.mu.Unlock()
		if changed {
			a.notifyDirty()
		}
	}()
}

// restartLimit 限制连续异常退出后的重试次数，与前端 1–10 校验保持一致。
func restartLimit(t Task) int {
	if t.MaxRestarts == 0 {
		return 3
	}
	return min(10, max(1, t.MaxRestarts))
}

// 在 App 锁内撤销倒计时。回调可能已在读取环境，stop 使启动前的复核失效。
func (r *run) cancelRestart() bool {
	r.stop = true
	changed := r.restartTimer != nil || r.Phase == "restarting"
	if r.restartTimer != nil {
		r.restartTimer.Stop()
		r.restartTimer = nil
	}
	if r.Phase == "restarting" {
		r.Phase, r.Status, r.RestartAt = "stopped", "stopped", 0
	}
	return changed
}

// Stop 终止受管进程树、打断关联的就绪等待并取消退避倒计时中的自动重启任务。
func (a *App) Stop(k string) error {
	a.cancelTaskWaits(k)
	a.mu.Lock()
	r := a.runs[k]
	if r == nil || !r.active() {
		changed := r != nil && r.cancelRestart()
		a.mu.Unlock()
		if changed {
			a.notifyDirty()
		}
		return nil
	}
	if r.restartTimer != nil {
		r.restartTimer.Stop()
		r.restartTimer = nil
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
	runtime.KeepAlive(desktop)
	if e != nil {
		return job, pi, e
	}
	_ = windows.CloseHandle(pi.Thread)

	return job, pi, nil
}
