package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"golang.org/x/sys/windows"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

const (
	maxLogBytes = 256 * 1024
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
	const ansiCodePage = 0 // CP_ACP 使用当前系统 ANSI 代码页。
	n, err := windows.MultiByteToWideChar(ansiCodePage, 0, &line[0], int32(len(line)), nil, 0)
	if err == nil && n > 0 {
		buf := make([]uint16, n)
		if got, err := windows.MultiByteToWideChar(ansiCodePage, 0, &line[0], int32(len(line)), &buf[0], n); err == nil && got > 0 {
			return windows.UTF16ToString(buf[:got])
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
	comspec, e := resolveComSpec()
	if e != nil {
		return fmt.Errorf("定位命令解释器失败: %w", e)
	}
	stdinFile, e := os.Open(os.DevNull)
	if e != nil {
		return e
	}
	defer stdinFile.Close()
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
	job, pi, e := launchManaged(comspec, command, p.Dir, env, stdinFile, wPipe, wPipe)
	if e != nil {
		return e
	}
	r := &run{Info: Info{Status: "running", PID: int(pi.ProcessId), Ports: []int{}}, job: job, start: time.Now(), done: make(chan struct{})}
	fmt.Fprintf(r, "[DevDeck] 启动 %s (PID %d): %s\n", t.Name, r.PID, t.Command)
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

// filetimeSeconds 将 Windows FILETIME 转换为秒。
func filetimeSeconds(ft windows.Filetime) float64 {
	return float64(uint64(ft.HighDateTime)<<32|uint64(ft.LowDateTime)) / 1e7
}

// queryProcessMetrics 读取单个受管进程的工作集内存（MiB）与累计 CPU 秒数。
func queryProcessMetrics(pid uint32) (rssMB float64, cpuSec float64) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, 0
	}
	defer windows.CloseHandle(h)

	var mem processMemoryCounters
	mem.CB = uint32(unsafe.Sizeof(mem))
	if ok, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&mem)), unsafe.Sizeof(mem)); ok != 0 {
		rssMB = float64(mem.WorkingSetSize) / 1048576
	}

	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) == nil {
		cpuSec = filetimeSeconds(user) + filetimeSeconds(kernel)
	}
	return rssMB, cpuSec
}

// collectListeningPorts 通过系统 IP Helper API 收集受管进程正在监听的本地 TCP 端口。
func collectListeningPorts(owners map[uint32]string, out map[string]Info) {
	for _, spec := range []struct {
		family  uint32
		rowSize int
		portOff int
		pidOff  int
	}{
		{windows.AF_INET, 24, 8, 20},
		{windows.AF_INET6, 56, 20, 52},
	} {
		var buf []byte
		var size uint32
		for retry := 0; retry < 8; retry++ {
			var ptr uintptr
			if len(buf) > 0 {
				ptr = uintptr(unsafe.Pointer(&buf[0]))
			}
			r1, _, _ := procGetExtendedTCPTable.Call(ptr, uintptr(unsafe.Pointer(&size)), 1, uintptr(spec.family), tcpTableOwnerPidListener, 0)
			if r1 == 0 {
				break
			}
			if syscall.Errno(r1) != windows.ERROR_INSUFFICIENT_BUFFER || retry == 7 {
				buf = nil
				break
			}
			buf = make([]byte, size+4096)
			size = uint32(len(buf))
		}
		if len(buf) < 4 {
			continue
		}
		count := int(binary.LittleEndian.Uint32(buf[:4]))
		for i := 0; i < count; i++ {
			off := 4 + i*spec.rowSize
			if off+spec.rowSize > len(buf) {
				break
			}
			pid := binary.LittleEndian.Uint32(buf[off+spec.pidOff : off+spec.pidOff+4])
			k, ok := owners[pid]
			if !ok {
				continue
			}
			port := int(binary.BigEndian.Uint16(buf[off+spec.portOff : off+spec.portOff+2]))
			if port <= 0 {
				continue
			}
			info := out[k]
			if !slices.Contains(info.Ports, port) {
				info.Ports = append(info.Ports, port)
				slices.Sort(info.Ports)
				out[k] = info
			}
		}
	}
}

// State 汇总受管进程资源与监听端口。
func (a *App) State() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]Info{}
	owners := map[uint32]string{}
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
					pid := uint32(n)
					owners[pid] = k
					memMB, cpuSec := queryProcessMetrics(pid)
					i.Memory += memMB
					total += cpuSec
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
		collectListeningPorts(owners, out)
	}
	return map[string]any{"projects": a.projects, "runs": out}
}

// launchManaged 在创建进程时绑定独立作业对象，仅继承指定的标准流。
func launchManaged(exe, command, dir string, env []string, stdinFile, wPipe, stderr *os.File) (job windows.Handle, pi windows.ProcessInformation, err error) {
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
