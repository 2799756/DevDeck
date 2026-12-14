package main

import (
	"fmt"
	w "github.com/lxn/win"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var (
	ole32   = windows.NewLazySystemDLL("ole32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")

	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procCoTaskMemFree    = ole32.NewProc("CoTaskMemFree")
	procDragAcceptFiles  = shell32.NewProc("DragAcceptFiles")
	procDragQueryFileW   = shell32.NewProc("DragQueryFileW")
	procDragFinish       = shell32.NewProc("DragFinish")
)

var (
	clsidFileOpenDialog = windows.GUID{
		Data1: 0xDC1C5A9C, Data2: 0xE88A, Data3: 0x4DDE,
		Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7},
	}
	iidIFileOpenDialog = windows.GUID{
		Data1: 0xD57C7288, Data2: 0xD4AD, Data3: 0x4768,
		Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60},
	}
)

const (
	fosPickFolders     uint32 = 0x00000020
	fosForceFileSystem uint32 = 0x00000040
	fosAllowMulti      uint32 = 0x00000200
	fosPathMustExist   uint32 = 0x00000800
	sigdnFileSysPath   uint32 = 0x80058000
	hrCanceled         uint32 = 0x800704C7
)

type comObject struct {
	vtbl *[32]uintptr
}

// release 释放 COM 接口引用。
func (o *comObject) release() {
	if o != nil {
		syscall.SyscallN(o.vtbl[2], uintptr(unsafe.Pointer(o)))
	}
}

// newFileOpenDialog 创建现代 Windows IFileOpenDialog 实例。
func newFileOpenDialog() (*comObject, error) {
	var dlg *comObject
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
		0,
		1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
		uintptr(unsafe.Pointer(&dlg)),
	)
	if int32(hr) < 0 || dlg == nil {
		return nil, fmt.Errorf("CoCreateInstance failed: 0x%x", uint32(hr))
	}
	return dlg, nil
}

// configureFolderDialog 配置现代文件夹选择对话框选项与标题。
func configureFolderDialog(dlg *comObject, title string, multi bool) error {
	var opts uint32
	hr, _, _ := syscall.SyscallN(dlg.vtbl[10], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&opts)))
	if int32(hr) < 0 {
		return fmt.Errorf("GetOptions failed: 0x%x", uint32(hr))
	}
	opts |= fosPickFolders | fosForceFileSystem | fosPathMustExist
	if multi {
		opts |= fosAllowMulti
	}
	hr, _, _ = syscall.SyscallN(dlg.vtbl[9], uintptr(unsafe.Pointer(dlg)), uintptr(opts))
	if int32(hr) < 0 {
		return fmt.Errorf("SetOptions failed: 0x%x", uint32(hr))
	}
	if title != "" {
		syscall.SyscallN(dlg.vtbl[17], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(u(title))))
	}
	okText := "选择文件夹"
	if multi {
		okText = "添加选中项目"
	}
	syscall.SyscallN(dlg.vtbl[18], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(u(okText))))
	return nil
}

// shellItemPath 从 IShellItem 提取本地文件系统路径。
func shellItemPath(item *comObject) string {
	if item == nil {
		return ""
	}
	var psz *uint16
	hr, _, _ := syscall.SyscallN(item.vtbl[5], uintptr(unsafe.Pointer(item)), uintptr(sigdnFileSysPath), uintptr(unsafe.Pointer(&psz)))
	if int32(hr) < 0 || psz == nil {
		return ""
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(psz)))
	return windows.UTF16PtrToString(psz)
}

// pickFoldersModern 调用 Windows 10/11 现代文件夹选择器（支持地址栏、搜索与多选）。
func pickFoldersModern(owner w.HWND, title string, multi bool) ([]string, error) {
	dlg, err := newFileOpenDialog()
	if err != nil {
		return nil, err
	}
	defer dlg.release()
	if err = configureFolderDialog(dlg, title, multi); err != nil {
		return nil, err
	}
	hr, _, _ := syscall.SyscallN(dlg.vtbl[3], uintptr(unsafe.Pointer(dlg)), uintptr(owner))
	if uint32(hr) == hrCanceled {
		return nil, nil
	}
	if int32(hr) < 0 {
		return nil, fmt.Errorf("Show failed: 0x%x", uint32(hr))
	}

	if multi {
		var arr *comObject
		hr, _, _ = syscall.SyscallN(dlg.vtbl[27], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&arr)))
		if int32(hr) < 0 || arr == nil {
			return nil, fmt.Errorf("GetResults failed: 0x%x", uint32(hr))
		}
		defer arr.release()
		var count uint32
		hr, _, _ = syscall.SyscallN(arr.vtbl[7], uintptr(unsafe.Pointer(arr)), uintptr(unsafe.Pointer(&count)))
		if int32(hr) < 0 {
			return nil, fmt.Errorf("GetCount failed: 0x%x", uint32(hr))
		}
		var out []string
		for i := uint32(0); i < count; i++ {
			var item *comObject
			hr, _, _ = syscall.SyscallN(arr.vtbl[8], uintptr(unsafe.Pointer(arr)), uintptr(i), uintptr(unsafe.Pointer(&item)))
			if int32(hr) >= 0 && item != nil {
				if p := shellItemPath(item); p != "" {
					out = append(out, p)
				}
				item.release()
			}
		}
		return out, nil
	}

	var item *comObject
	hr, _, _ = syscall.SyscallN(dlg.vtbl[20], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&item)))
	if int32(hr) < 0 || item == nil {
		return nil, fmt.Errorf("GetResult failed: 0x%x", uint32(hr))
	}
	defer item.release()
	if p := shellItemPath(item); p != "" {
		return []string{p}, nil
	}
	return nil, nil
}

// pickFoldersFallback 在极端环境下回退到传统目录选择框。
func pickFoldersFallback(owner w.HWND, title string) []string {
	var name [260]uint16
	bi := w.BROWSEINFO{HwndOwner: owner, LpszTitle: u(title), PszDisplayName: &name[0], UlFlags: 0x51}
	pid := w.SHBrowseForFolder(&bi)
	if pid == 0 {
		return nil
	}
	defer w.CoTaskMemFree(pid)
	if w.SHGetPathFromIDList(pid, &name[0]) {
		return []string{syscall.UTF16ToString(name[:])}
	}
	return nil
}

// pickFolders 优先使用现代文件夹选择器，失败时回退传统选择器。
func pickFolders(title string, multi bool) []string {
	dirs, err := pickFoldersModern(wnd, title, multi)
	if err != nil {
		return pickFoldersFallback(wnd, title)
	}
	return dirs
}

// extractDroppedDirs 从 WM_DROPFILES 中提取拖入的文件夹路径（拖入文件则取其所在目录）。
func extractDroppedDirs(hDrop uintptr) []string {
	defer procDragFinish.Call(hDrop)
	n, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
	if n == 0 {
		return nil
	}
	seen := map[string]bool{}
	var dirs []string
	for i := uintptr(0); i < n; i++ {
		need, _, _ := procDragQueryFileW.Call(hDrop, i, 0, 0)
		if need == 0 {
			continue
		}
		buf := make([]uint16, need+1)
		procDragQueryFileW.Call(hDrop, i, uintptr(unsafe.Pointer(&buf[0])), need+1)
		raw := syscall.UTF16ToString(buf)
		st, err := os.Stat(raw)
		if err != nil {
			continue
		}
		dir := raw
		if !st.IsDir() {
			dir = filepath.Dir(raw)
		}
		clean := filepath.Clean(dir)
		key := strings.ToLower(clean)
		if !seen[key] {
			seen[key] = true
			dirs = append(dirs, clean)
		}
	}
	return dirs
}
