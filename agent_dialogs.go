package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// agentDialog 在已初始化 COM 的界面线程选择路径，取消时返回空字符串。
func agentDialog(owner uintptr, kind string) (string, error) {
	var dlg *comObject
	var err error
	switch kind {
	case "folder", "import", "cli":
		dlg, err = newFileOpenDialog()
	case "export":
		dlg, err = newAgentSaveDialog()
	default:
		return "", fmt.Errorf("不支持的对话框类型 %q", kind)
	}
	if err != nil {
		return "", err
	}
	defer dlg.release()
	if kind == "folder" {
		err = configureFolderDialog(dlg, "选择文件夹", false)
	} else {
		err = configureAgentFileDialog(dlg, kind == "export", kind == "cli")
	}
	if err != nil {
		return "", err
	}

	hr, _, _ := syscall.SyscallN(dlg.vtbl[3], uintptr(unsafe.Pointer(dlg)), owner)
	if uint32(hr) == hrCanceled {
		return "", nil
	}
	if int32(hr) < 0 {
		return "", fmt.Errorf("Show failed: 0x%x", uint32(hr))
	}
	var item *comObject
	hr, _, _ = syscall.SyscallN(dlg.vtbl[20], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&item)))
	if int32(hr) < 0 || item == nil {
		return "", fmt.Errorf("GetResult failed: 0x%x", uint32(hr))
	}
	defer item.release()
	path := shellItemPath(item)
	if path == "" {
		return "", fmt.Errorf("无法获取所选路径")
	}
	if kind == "cli" {
		if !strings.EqualFold(filepath.Ext(path), ".exe") {
			return "", fmt.Errorf("请选择 CLI 可执行文件")
		}
		return path, nil
	}
	if kind != "folder" && !strings.EqualFold(filepath.Ext(path), ".json") {
		return "", fmt.Errorf("请选择 .json 文件")
	}
	return path, nil
}

// newAgentSaveDialog 创建 Windows 原生 IFileSaveDialog 实例。
func newAgentSaveDialog() (*comObject, error) {
	clsid := windows.GUID{
		Data1: 0xC0B4E2F3, Data2: 0xBA21, Data3: 0x4773,
		Data4: [8]byte{0x8D, 0xBA, 0x33, 0x5E, 0xC9, 0x46, 0xEB, 0x8B},
	}
	iid := windows.GUID{
		Data1: 0x84BCCD23, Data2: 0x5FDE, Data3: 0x4CDB,
		Data4: [8]byte{0xAE, 0xA4, 0xAF, 0x64, 0xB8, 0x3D, 0x78, 0xAB},
	}
	var dlg *comObject
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsid)), 0, 1,
		uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&dlg)),
	)
	if int32(hr) < 0 || dlg == nil {
		return nil, fmt.Errorf("CoCreateInstance(IFileSaveDialog) failed: 0x%x", uint32(hr))
	}
	return dlg, nil
}

// configureAgentFileDialog 按操作过滤 CLI 或 JSON 文件，导出时由系统补全扩展名并确认覆盖。
func configureAgentFileDialog(dlg *comObject, save, cli bool) error {
	const (
		fosOverwritePrompt  = 0x00000002
		fosStrictFileTypes  = 0x00000004
		fosFileMustExist    = 0x00001000
		fosNoTestFileCreate = 0x00010000
	)
	var opts uint32
	hr, _, _ := syscall.SyscallN(dlg.vtbl[10], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&opts)))
	if int32(hr) < 0 {
		return fmt.Errorf("GetOptions failed: 0x%x", uint32(hr))
	}
	opts |= fosForceFileSystem | fosPathMustExist
	title := "导入 JSON 文件"
	if save {
		title = "导出 JSON 文件"
		opts |= fosOverwritePrompt | fosStrictFileTypes | fosNoTestFileCreate
	} else {
		opts |= fosFileMustExist
	}
	hr, _, _ = syscall.SyscallN(dlg.vtbl[9], uintptr(unsafe.Pointer(dlg)), uintptr(opts))
	if int32(hr) < 0 {
		return fmt.Errorf("SetOptions failed: 0x%x", uint32(hr))
	}
	filter := struct{ name, spec *uint16 }{u("JSON 文件 (*.json)"), u("*.json")}
	ext := "json"
	if cli {
		title = "选择官方 CLI"
		filter.name = u("可执行文件 (*.exe)")
		filter.spec = u("*.exe")
		ext = "exe"
	}
	hr, _, _ = syscall.SyscallN(dlg.vtbl[4], uintptr(unsafe.Pointer(dlg)), 1, uintptr(unsafe.Pointer(&filter)))
	if int32(hr) < 0 {
		return fmt.Errorf("SetFileTypes failed: 0x%x", uint32(hr))
	}
	hr, _, _ = syscall.SyscallN(dlg.vtbl[22], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(u(ext))))
	if int32(hr) < 0 {
		return fmt.Errorf("SetDefaultExtension failed: 0x%x", uint32(hr))
	}
	hr, _, _ = syscall.SyscallN(dlg.vtbl[17], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(u(title))))
	if int32(hr) < 0 {
		return fmt.Errorf("SetTitle failed: 0x%x", uint32(hr))
	}
	return nil
}

type profilePath struct {
	path string
	err  error
}
type profileDialogRequest struct {
	kind string
	done chan profilePath
}

var profileDialogs = make(chan profileDialogRequest, 1)
