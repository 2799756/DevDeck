package main

import (
	"context"
	"encoding/binary"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// init 为 Windows 工作区启用原生目录通知。
func init() { watchGitDirectory = watchGitWindows }

// watchGitWindows 使用重叠读取，取消时等待系统释放缓冲区后再关闭句柄。
func watchGitWindows(ctx context.Context, dir string, notify func(string)) {
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return
	}
	h, err := windows.CreateFile(path, windows.FILE_LIST_DIRECTORY, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return
	}
	defer windows.CloseHandle(event)
	buf := make([]byte, 64<<10)
	for ctx.Err() == nil {
		ov := windows.Overlapped{HEvent: event}
		err = windows.ReadDirectoryChanges(h, &buf[0], uint32(len(buf)), true, windows.FILE_NOTIFY_CHANGE_FILE_NAME|windows.FILE_NOTIFY_CHANGE_DIR_NAME|windows.FILE_NOTIFY_CHANGE_LAST_WRITE, nil, &ov, 0)
		if err != nil && err != windows.ERROR_IO_PENDING {
			return
		}
		done := make(chan struct{})
		stop := context.AfterFunc(ctx, func() { windows.CancelIoEx(h, &ov); close(done) })
		var n uint32
		err = windows.GetOverlappedResult(h, &ov, &n, true)
		if !stop() {
			<-done
		}
		if err != nil {
			return
		}
		if n == 0 {
			notify("")
			continue
		}
		for b := buf[:n]; len(b) >= 12; {
			next, size := int(binary.LittleEndian.Uint32(b)), int(binary.LittleEndian.Uint32(b[8:]))
			if size > len(b)-12 || size%2 != 0 {
				notify("")
				break
			}
			name := make([]uint16, size/2)
			for i := range name {
				name[i] = binary.LittleEndian.Uint16(b[12+i*2:])
			}
			notify(string(utf16.Decode(name)))
			if next == 0 || next > len(b) {
				break
			}
			b = b[next:]
		}
	}
}
