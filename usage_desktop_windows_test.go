package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestUsageDesktopChild 在测试子进程中返回实际桌面名。
func TestUsageDesktopChild(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "usage-desktop-child" {
		t.SkipNow()
	}
	h, _, _ := user32.NewProc("GetThreadDesktop").Call(uintptr(windows.GetCurrentThreadId()))
	var buf [128]uint16
	var size uint32
	if ok, _, err := user32.NewProc("GetUserObjectInformationW").Call(h, 2, uintptr(unsafe.Pointer(&buf[0])), unsafe.Sizeof(buf), uintptr(unsafe.Pointer(&size))); ok == 0 {
		t.Fatal(err)
	}
	fmt.Println(windows.UTF16ToString(buf[:]))
}

// TestUsageDesktop 验证显式指定桌面、默认自动隔离隐藏桌面与交互登录放行当前桌面。
func TestUsageDesktop(t *testing.T) {
	base, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ctx, release, err := usageDesktop(base)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	name := windows.UTF16PtrToString(ctx.Value(usageDesktopKey{}).(*uint16))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runChild := func(c context.Context) string {
		t.Helper()
		out, err := runAgentCLI(c, []string{exe, "-test.run=^TestUsageDesktopChild$", "--", "usage-desktop-child"}, t.TempDir(), "")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := runChild(ctx); !strings.Contains(out, name) {
		t.Fatalf("显式隐藏桌面不符 %q", out)
	}
	if out := runChild(base); strings.Contains(out, name) || !strings.Contains(out, "DevDeckUsage-") {
		t.Fatalf("默认受管 CLI 未自动隔离到独立隐藏桌面 %q", out)
	}
	if out := runChild(withInteractiveDesktop(base)); strings.Contains(out, "DevDeckUsage-") {
		t.Fatalf("交互式登录桌面不应被隔离到隐藏桌面 %q", out)
	}
}
