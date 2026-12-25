package main

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// secretFile 只为当前用户创建短期文件，关闭最后一个句柄时由 Windows 删除。
func secretFile(ctx context.Context, value string) (string, error) {
	fail := errors.New("无法创建私有临时文件")
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fail
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return "", fail
	}
	path := filepath.Join(os.TempDir(), "devdeck-"+rand.Text()+".key")
	if !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 {
		return "", fail
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", fail
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE|windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_TEMPORARY|windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
	if err != nil {
		return "", fail
	}
	f := os.NewFile(uintptr(h), path)
	if _, err = f.WriteString(value); err != nil || ctx.Err() != nil {
		f.Close()
		return "", fail
	}
	go func() {
		defer f.Close()
		timer := time.NewTimer(5 * time.Minute)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}()
	return "仅供本轮使用，最长 5 分钟。使用支持 FileShare.ReadWrite | FileShare.Delete 的读取方式（如 Node fs.readFileSync），禁止输出、复制或记录内容。路径：" + path, nil
}
