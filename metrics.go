package main

import (
	"encoding/binary"
	"golang.org/x/sys/windows"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"
	"unsafe"
)

// processImageName 查询目标进程的可执行文件名，权限不足或进程已退出时返回空字符串。
func processImageName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil || size == 0 {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:size]))
}

// workingSet 读取单个受管进程的工作集大小。
func workingSet(pid uint32) float64 {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(h)

	var mem processMemoryCounters
	mem.CB = uint32(unsafe.Sizeof(mem))
	if ok, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&mem)), unsafe.Sizeof(mem)); ok != 0 {
		return float64(mem.WorkingSetSize) / 1048576
	}

	return 0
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

type jobAccounting struct {
	User, Kernel, PeriodUser, PeriodKernel int64
	Faults, Total, Active, Exited          uint32
}

// accounting 获取包含已退出子进程的作业累计时间。
func accounting(job windows.Handle) (v jobAccounting, err error) {
	err = windows.QueryInformationJobObject(job, 1, uintptr(unsafe.Pointer(&v)), uint32(unsafe.Sizeof(v)), nil)
	return
}

type sampleJob struct {
	r   *run
	job windows.Handle
	key string
}

// measure 在全局锁外采样，副本仅在系统查询期间持有。
func (j sampleJob) measure(owners map[uint32]string, now time.Time, info Info, a *App) Info {
	defer windows.CloseHandle(j.job)
	info.Seconds = int(now.Sub(j.r.start).Seconds())
	if stats, err := accounting(j.job); err == nil {
		total := float64(stats.User+stats.Kernel) / 1e7
		a.mu.Lock()
		if now.After(j.r.last) {
			if !j.r.last.IsZero() && total >= j.r.cpu {
				info.CPU = min(100, (total-j.r.cpu)*100/now.Sub(j.r.last).Seconds()/float64(runtime.NumCPU()))
			}
			j.r.last, j.r.cpu = now, total
		}
		a.mu.Unlock()
	}
	var ids struct {
		Assigned, Count uint32
		IDs             [2048]uintptr
	}
	if windows.QueryInformationJobObject(j.job, 3, uintptr(unsafe.Pointer(&ids)), uint32(unsafe.Sizeof(ids)), nil) == nil {
		for _, n := range ids.IDs[:ids.Count] {
			pid := uint32(n)
			owners[pid] = j.key
			info.Memory += workingSet(pid)
		}
	}
	return info
}

// State 仅在复制句柄与核对实例时锁定任务表，避免阻塞绘制。
func (a *App) State() map[string]any {
	out := map[string]Info{}
	owners := map[uint32]string{}
	var jobs []sampleJob
	instances := make(map[string]*run)
	a.mu.Lock()
	self := windows.CurrentProcess()
	for k, r := range a.runs {
		out[k] = r.Info
		instances[k] = r
		var dup windows.Handle
		if r.active() && windows.DuplicateHandle(self, r.job, self, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS) == nil {
			jobs = append(jobs, sampleJob{r, dup, k})
		}
	}
	a.mu.Unlock()
	now := time.Now()
	for _, j := range jobs {
		out[j.key] = j.measure(owners, now, out[j.key], a)
	}
	if len(owners) > 0 {
		collectListeningPorts(owners, out)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range out {
		if a.runs[k] == nil {
			delete(out, k)
		}
	}
	for k, r := range a.runs {
		if !r.active() || instances[k] != r {
			out[k] = r.Info
		} else if info := out[k]; len(info.Ports) > 0 {
			if r.ReadySeconds == 0 {
				r.ReadySeconds = max(1, int(time.Since(r.start).Seconds()))
			}
			info.ReadySeconds = r.ReadySeconds
			out[k] = info
		}
	}
	return map[string]any{"projects": slices.Clone(a.projects), "runs": out}
}
