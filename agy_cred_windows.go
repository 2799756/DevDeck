package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	agyCredTargetName          = "gemini:antigravity"
	agyCredTypeGeneric         = 1 // CRED_TYPE_GENERIC
	agyCredPersistSession      = 1 // CRED_PERSIST_SESSION
	agyCredPersistLocalMachine = 2 // CRED_PERSIST_LOCAL_MACHINE
	agyCredPersistEnterprise   = 3 // CRED_PERSIST_ENTERPRISE
	agyMaxCredBlobBytes        = 512 * 1024
	agyMaxCacheFileBytes       = 1 << 20 // 1 MiB
)

// agyWhitelistCacheFiles 严格限定随凭据快照同步的 Antigravity CLI 账号级缓存白名单。
var agyWhitelistCacheFiles = []string{
	"onboarding.json",
	"default_project_id.txt",
}

var (
	agyAdvapi32        = windows.NewLazySystemDLL("advapi32.dll")
	procAgyCredReadW   = agyAdvapi32.NewProc("CredReadW")
	procAgyCredWriteW  = agyAdvapi32.NewProc("CredWriteW")
	procAgyCredDeleteW = agyAdvapi32.NewProc("CredDeleteW")
	procAgyCredFree    = agyAdvapi32.NewProc("CredFree")
)

// winCredential 对应 Win32 CREDENTIALW 结构体内存布局。
type winCredential struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        windows.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

// winAgyCredBackend 使用 Windows 凭据管理器与两份白名单缓存实现 Antigravity 凭据读写。
type winAgyCredBackend struct {
	rootFn func() (string, error)
}

// newWinAgyCredBackend 创建默认的 Windows 原生 Antigravity 凭据后端。
func newWinAgyCredBackend() *winAgyCredBackend {
	return &winAgyCredBackend{rootFn: agyRoot}
}

// cliDir 定位 antigravity-cli 配置根目录，校验路径必须为绝对路径。
func (b *winAgyCredBackend) cliDir() (string, error) {
	fn := b.rootFn
	if fn == nil {
		fn = agyRoot
	}
	root, err := fn()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("Antigravity 配置根目录无效")
	}
	return filepath.Join(root, "antigravity-cli"), nil
}

// Read 读取当前系统中的 gemini:antigravity 凭据与两份白名单缓存。
func (b *winAgyCredBackend) Read() (*agyCredSnapshot, error) {
	snap, err := readWinGenericCred(agyCredTargetName)
	if err != nil {
		return nil, err
	}
	if len(snap.Blob) == 0 {
		return nil, fmt.Errorf("Antigravity 系统凭据内容为空")
	}
	cliDir, err := b.cliDir()
	if err != nil {
		return nil, err
	}
	cacheFiles, err := readAgyCacheFiles(cliDir)
	if err != nil {
		return nil, err
	}
	snap.CacheFiles = cacheFiles
	snap.CapturedAtUnix = time.Now().Unix()
	return snap, nil
}

// Write 将目标凭据快照写回 Windows 凭据管理器并同步两份白名单缓存。
func (b *winAgyCredBackend) Write(snap *agyCredSnapshot) error {
	if snap == nil || !snap.valid() {
		return fmt.Errorf("Antigravity 凭据快照无效")
	}
	cliDir, err := b.cliDir()
	if err != nil {
		return err
	}
	if err := writeWinGenericCred(snap); err != nil {
		return err
	}
	if err := writeAgyCacheFiles(cliDir, snap.CacheFiles); err != nil {
		return err
	}
	return nil
}

// Delete 仅删除本地凭据槽位与两份白名单缓存，绝不调用 agy logout 吊销远端令牌。
func (b *winAgyCredBackend) Delete() error {
	if err := deleteWinGenericCred(agyCredTargetName); err != nil {
		return err
	}
	cliDir, err := b.cliDir()
	if err != nil {
		return err
	}
	return deleteAgyCacheFiles(cliDir)
}

// utf16PtrString 安全转换可为空的 Win32 UTF-16 指针，避免空指针解引用。
func utf16PtrString(p *uint16) string {
	if p == nil {
		return ""
	}
	return windows.UTF16PtrToString(p)
}

// readWinGenericCred 从 Windows 凭据管理器读取指定泛型凭据，返回深拷贝的不透明快照。
func readWinGenericCred(targetName string) (*agyCredSnapshot, error) {
	targetPtr, err := windows.UTF16PtrFromString(targetName)
	if err != nil {
		return nil, fmt.Errorf("凭据目标名称无效：%w", err)
	}
	var cred *winCredential
	r1, _, callErr := procAgyCredReadW.Call(
		uintptr(unsafe.Pointer(targetPtr)),
		agyCredTypeGeneric,
		0,
		uintptr(unsafe.Pointer(&cred)),
	)
	runtime.KeepAlive(targetPtr)
	if r1 == 0 {
		if errors.Is(callErr, windows.ERROR_NOT_FOUND) {
			return nil, fmt.Errorf("未找到 Antigravity 系统凭据：%w", os.ErrNotExist)
		}
		return nil, fmt.Errorf("读取 Antigravity 系统凭据失败：%w", callErr)
	}
	if cred == nil {
		return nil, fmt.Errorf("读取 Antigravity 系统凭据失败：返回空指针")
	}
	defer procAgyCredFree.Call(uintptr(unsafe.Pointer(cred)))

	if cred.CredentialBlobSize > agyMaxCredBlobBytes {
		return nil, fmt.Errorf("Antigravity 系统凭据大小超出限制")
	}
	// 在 CredFree 释放系统缓冲区前完成全部字段与字节切片深拷贝，杜绝悬垂指针。
	var blob []byte
	if cred.CredentialBlobSize > 0 && cred.CredentialBlob != nil {
		blob = bytes.Clone(unsafe.Slice(cred.CredentialBlob, cred.CredentialBlobSize))
	}
	snap := &agyCredSnapshot{
		TargetName: targetName,
		Type:       cred.Type,
		Persist:    cred.Persist,
		UserName:   utf16PtrString(cred.UserName),
		Comment:    utf16PtrString(cred.Comment),
		Blob:       blob,
	}
	if got := utf16PtrString(cred.TargetName); got != "" {
		snap.TargetName = got
	}
	return snap, nil
}

// writeWinGenericCred 按原 Persist/UserName/Comment/Blob 将快照写回 Windows 凭据管理器。
func writeWinGenericCred(snap *agyCredSnapshot) error {
	if snap == nil || !snap.valid() {
		return fmt.Errorf("Antigravity 凭据快照无效")
	}
	targetPtr, err := windows.UTF16PtrFromString(agyCredTargetName)
	if err != nil {
		return fmt.Errorf("凭据目标名称无效：%w", err)
	}
	var userPtr, commentPtr *uint16
	if snap.UserName != "" {
		if userPtr, err = windows.UTF16PtrFromString(snap.UserName); err != nil {
			return fmt.Errorf("凭据用户名字段无效：%w", err)
		}
	}
	if snap.Comment != "" {
		if commentPtr, err = windows.UTF16PtrFromString(snap.Comment); err != nil {
			return fmt.Errorf("凭据备注字段无效：%w", err)
		}
	}
	persist := snap.Persist
	if persist == 0 {
		persist = agyCredPersistLocalMachine
	}
	blob := bytes.Clone(snap.Blob)
	cred := winCredential{
		Type:               agyCredTypeGeneric,
		TargetName:         targetPtr,
		Comment:            commentPtr,
		CredentialBlobSize: uint32(len(blob)),
		CredentialBlob:     &blob[0],
		Persist:            persist,
		UserName:           userPtr,
	}
	r1, _, callErr := procAgyCredWriteW.Call(uintptr(unsafe.Pointer(&cred)), 0)
	runtime.KeepAlive(targetPtr)
	runtime.KeepAlive(userPtr)
	runtime.KeepAlive(commentPtr)
	runtime.KeepAlive(blob)
	runtime.KeepAlive(&cred)
	if r1 == 0 {
		return fmt.Errorf("写入 Antigravity 系统凭据失败：%w", callErr)
	}
	return nil
}

// deleteWinGenericCred 删除 Windows 凭据管理器中的本机条目（不存在视为已清理）。
func deleteWinGenericCred(targetName string) error {
	targetPtr, err := windows.UTF16PtrFromString(targetName)
	if err != nil {
		return fmt.Errorf("凭据目标名称无效：%w", err)
	}
	r1, _, callErr := procAgyCredDeleteW.Call(
		uintptr(unsafe.Pointer(targetPtr)),
		agyCredTypeGeneric,
		0,
	)
	runtime.KeepAlive(targetPtr)
	if r1 == 0 && !errors.Is(callErr, windows.ERROR_NOT_FOUND) {
		return fmt.Errorf("清理 Antigravity 系统凭据失败：%w", callErr)
	}
	return nil
}

// readAgyCacheFiles 仅读取两份白名单缓存文件，单文件上限 1MiB，严禁触碰其他文件。
func readAgyCacheFiles(cliDir string) (map[string][]byte, error) {
	cacheDir := filepath.Join(cliDir, "cache")
	var out map[string][]byte
	for _, name := range agyWhitelistCacheFiles {
		path := filepath.Join(cacheDir, name)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("检查 Antigravity 缓存文件失败：%w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("Antigravity 缓存文件类型无效")
		}
		if info.Size() > agyMaxCacheFileBytes {
			return nil, fmt.Errorf("Antigravity 缓存文件超过 1MiB 上限")
		}
		f, err := os.Open(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("读取 Antigravity 缓存文件失败：%w", err)
		}
		data, readErr := io.ReadAll(io.LimitReader(f, agyMaxCacheFileBytes+1))
		closeErr := f.Close()
		if readErr != nil {
			return nil, fmt.Errorf("读取 Antigravity 缓存文件失败：%w", readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("关闭 Antigravity 缓存文件失败：%w", closeErr)
		}
		if len(data) > agyMaxCacheFileBytes {
			return nil, fmt.Errorf("Antigravity 缓存文件超过 1MiB 上限")
		}
		if out == nil {
			out = make(map[string][]byte, len(agyWhitelistCacheFiles))
		}
		out[name] = data
	}
	return out, nil
}

// writeAgyCacheFiles 原子同步两份白名单缓存；目标快照缺失对应文件时删除旧残留，不动任何非白名单文件。
func writeAgyCacheFiles(cliDir string, files map[string][]byte) error {
	for name, data := range files {
		if !slices.Contains(agyWhitelistCacheFiles, name) {
			return fmt.Errorf("包含未允许同步的 Antigravity 缓存文件")
		}
		if len(data) > agyMaxCacheFileBytes {
			return fmt.Errorf("Antigravity 缓存文件超过 1MiB 上限")
		}
	}
	cacheDir := filepath.Join(cliDir, "cache")
	if len(files) > 0 {
		if err := os.MkdirAll(cacheDir, 0700); err != nil {
			return fmt.Errorf("创建 Antigravity 缓存目录失败：%w", err)
		}
		if info, err := os.Lstat(cacheDir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("Antigravity 缓存目录不可用")
		}
	}
	for _, name := range agyWhitelistCacheFiles {
		path := filepath.Join(cacheDir, name)
		data, ok := files[name]
		if !ok {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("清理旧 Antigravity 缓存失败：%w", err)
			}
			continue
		}
		if info, err := os.Lstat(path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return fmt.Errorf("Antigravity 缓存目标类型无效")
			}
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("检查 Antigravity 缓存目标失败：%w", err)
		}
		if err := atomicWrite(path, data); err != nil {
			return fmt.Errorf("写入 Antigravity 缓存文件失败：%w", err)
		}
	}
	return nil
}

// deleteAgyCacheFiles 仅清理两份白名单缓存文件，忽略不存在错误，严禁触碰其他配置或会话数据。
func deleteAgyCacheFiles(cliDir string) error {
	cacheDir := filepath.Join(cliDir, "cache")
	for _, name := range agyWhitelistCacheFiles {
		path := filepath.Join(cacheDir, name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("清理 Antigravity 缓存文件失败：%w", err)
		}
	}
	return nil
}
