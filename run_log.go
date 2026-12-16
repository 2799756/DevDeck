package main

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/windows"
)

var errorHints = [][]byte{
	[]byte("ERROR"), []byte("FATAL"), []byte("SEVERE"),
	[]byte("Exception"), []byte("Caused by:"), []byte("BUILD FAILURE"),
	[]byte("ERR!"), []byte("panic:"), []byte("SyntaxError"), []byte("TypeError"),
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
		r.logDropped = true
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
		r.lastHint = max(0, r.lastHint-(len(r.log)-len(kept)))
		r.log = r.log[:copy(r.log, kept)]
	}
	if len(r.log)+len(tail) > cap(r.log) {
		next := make([]byte, len(r.log), min(maxLogBytes, max(64, 2*cap(r.log), len(r.log)+len(tail))))
		copy(next, r.log)
		r.log = next
	}
	r.log = append(r.log, tail...)
	// 从新旧块交界处扫描，记录最近关键词在当前缓冲区的起点。
	start := max(0, len(r.log)-len(tail)-15)
	for _, pat := range errorHints {
		if i := bytes.LastIndex(r.log[start:], pat); i >= 0 {
			r.hasErr = true
			r.lastHint = max(r.lastHint, start+i+1)
		}
	}
	r.seq = logSeqCounter.Add(1)
	return len(b), nil
}

// decodeLine 使用指定 Windows 代码页解码非 UTF-8 日志，默认使用系统 ANSI 代码页。
func decodeLine(line []byte, codePage uint32) string {
	if len(line) == 0 {
		return ""
	}
	n, err := windows.MultiByteToWideChar(codePage, 0, &line[0], int32(len(line)), nil, 0)
	if err == nil && n > 0 {
		buf := make([]uint16, n)
		if got, err := windows.MultiByteToWideChar(codePage, 0, &line[0], int32(len(line)), &buf[0], n); err == nil && got > 0 {
			return windows.UTF16ToString(buf[:got])
		}
	}
	return strings.ToValidUTF8(string(line), "")
}

// decodeLogBytes 规范化终端回车进度覆盖并按行解码日志字节流。
func decodeLogBytes(raw []byte, codePage uint32) string {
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
			out.WriteString(decodeLine(line, codePage))
		}
		if !found {
			break
		}
		out.WriteByte('\n')
		raw = rest
	}
	return out.String()
}

// logSnapshot 在同一把锁下读取版本和正文，锁外解码并按完整行或 UTF-8 字符截取尾部。
func (a *App) logSnapshot(k string, prev uint64, limit int) (uint64, *string, bool) {
	a.mu.Lock()
	r := a.runs[k]
	a.mu.Unlock()
	if r == nil {
		return 0, new(string), false
	}
	r.mu.Lock()
	seq, truncated := r.seq, r.logDropped
	if prev != 0 && prev == seq {
		r.mu.Unlock()
		return seq, nil, truncated
	}
	snap := bytes.Clone(r.log)
	r.mu.Unlock()
	// 单行超过内存上限时，缓冲区可能从多字节字符中间开始。
	if truncated {
		for len(snap) > 0 && !utf8.RuneStart(snap[0]) {
			snap = snap[1:]
		}
	}
	var text string
	if bytes.IndexByte(snap, '\r') < 0 && utf8.Valid(snap) {
		text = string(snap)
	} else {
		text = decodeLogBytes(snap, r.logCodePage)
	}
	if limit > 0 && len(text) > limit {
		truncated = true
		start := len(text) - limit
		if text[start-1] != '\n' {
			if i := strings.IndexByte(text[start:], '\n'); i >= 0 && start+i+1 < len(text) {
				start += i + 1
			} else {
				for start < len(text) && !utf8.RuneStart(text[start]) {
					start++
				}
			}
		}
		text = text[start:]
	}
	return seq, &text, truncated
}

// Logs 读取完整内存日志并自动处理编码与回车覆盖。
func (a *App) Logs(k string) string {
	_, text, _ := a.logSnapshot(k, 0, 0)
	return *text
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

// HasLogError 以 O(1) 开销判断任务是否退出异常或当前日志包含错误（用于后台红点提醒）。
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
	return r.lastHint > 0 || failed
}

// Clear 清空任务的内存日志。
func (a *App) Clear(k string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r := a.runs[k]; r != nil {
		r.mu.Lock()
		r.log = nil
		r.logDropped = false
		r.hasErr = false
		r.lastHint = 0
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
