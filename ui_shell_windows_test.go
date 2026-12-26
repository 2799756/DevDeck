//go:build windows

package main

import (
	"strings"
	"syscall"
	"testing"
	"unsafe"

	w "github.com/lxn/win"
)

func TestShellIconSizes(t *testing.T) {
	for _, size := range []int32{48, 24, 40, 20, 32, 16} {
		icon := buildAppIcon(size)
		if icon == 0 {
			t.Fatalf("missing %dpx icon", size)
		}
		defer w.DestroyIcon(icon)
		var info w.ICONINFO
		if !w.GetIconInfo(icon, &info) {
			t.Fatal("GetIconInfo failed")
		}
		defer w.DeleteObject(w.HGDIOBJ(info.HbmColor))
		defer w.DeleteObject(w.HGDIOBJ(info.HbmMask))
		var bitmap w.BITMAP
		if w.GetObject(w.HGDIOBJ(info.HbmColor), unsafe.Sizeof(bitmap), unsafe.Pointer(&bitmap)) == 0 ||
			bitmap.BmWidth != size || bitmap.BmHeight != size {
			t.Errorf("wanted %dpx icon, got %dx%d", size, bitmap.BmWidth, bitmap.BmHeight)
		}
	}
}

// TestShellSplash 验证头像资源可解码，首帧和超时消息重复到达也只释放一次。
func TestShellSplash(t *testing.T) {
	prev := currentShell
	defer func() { currentShell = prev }()
	s := &uiShell{splash: mascotIcon(152)}
	if s.splash == 0 {
		t.Fatal("启动图标解码失败")
	}
	currentShell = s
	defer s.clearSplash()
	s.clearSplash()
	s.clearSplash()
	if s.splash != 0 {
		t.Fatal("启动图标未释放")
	}
}

// TestShellBrowserEnv 验证主界面覆盖旧参数、保留其他环境项及默认 GPU 和 V8 策略。
func TestShellBrowserEnv(t *testing.T) {
	base := []string{
		"PATH=C:\\Windows",
		"WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS=--old-flag",
		"webview2_additional_browser_arguments=--dup-flag",
		"HOME=C:\\Users\\demo",
	}
	got := shellBrowserEnv(base)
	count := 0
	hasHome := false
	for _, kv := range got {
		if strings.HasPrefix(kv, "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS=") {
			count++
			if strings.Contains(kv, "--max-old-space-size") {
				t.Fatalf("unexpected V8 heap limit: %s", kv)
			}
			if strings.Contains(kv, "--disable-gpu") {
				t.Fatalf("GPU acceleration or compositing disabled: %s", kv)
			}
			if !strings.Contains(kv, "--disable-background-networking") {
				t.Fatalf("missing trim flags: %s", kv)
			}
			if strings.Contains(kv, "--old-flag") {
				t.Fatalf("stale arg not stripped: %s", kv)
			}
		}
		if kv == "HOME=C:\\Users\\demo" {
			hasHome = true
		}
	}
	if count != 1 || !hasHome {
		t.Fatalf("unexpected env result: count=%d hasHome=%v env=%v", count, hasHome, got)
	}
}

// TestValidateShellURLAndOrigin 验证无边框壳仅接受本机回环 HTTP 并严格校验同源。
func TestValidateShellURLAndOrigin(t *testing.T) {
	origin, err := validateShellURL("http://127.0.0.1:51234/?token=abc")
	if err != nil || origin != "http://127.0.0.1:51234/" {
		t.Fatalf("validateShellURL valid loopback = (%q, %v)", origin, err)
	}
	if !sameShellOrigin("http://127.0.0.1:51234/", origin) ||
		!sameShellOrigin("http://127.0.0.1:51234", origin) ||
		!sameShellOrigin("http://127.0.0.1:51234/index.html", origin) {
		t.Fatal("sameShellOrigin rejected valid origin")
	}
	for _, bad := range []string{"http://127.0.0.1:512340/", "http://localhost:51234/", "https://127.0.0.1:51234/", ""} {
		if sameShellOrigin(bad, origin) {
			t.Fatalf("sameShellOrigin accepted invalid origin: %q", bad)
		}
	}
	for _, badURL := range []string{"", "https://127.0.0.1:8080/", "http://example.com:8080/", "file:///C:/test.html", "javascript:alert(1)"} {
		if _, err := validateShellURL(badURL); err == nil {
			t.Fatalf("validateShellURL accepted unsafe URL: %q", badURL)
		}
	}
}

// TestPackWebViewColor 验证 COREWEBVIEW2_COLOR 按 {A,R,G,B} 内存字节序打包。
func TestPackWebViewColor(t *testing.T) {
	got := packWebViewColor(0xFF, 0x18, 0x19, 0x1C)
	type rawColor struct{ A, R, G, B byte }
	c := *(*rawColor)(unsafe.Pointer(&got))
	if c.A != 0xFF || c.R != 0x18 || c.G != 0x19 || c.B != 0x1C {
		t.Fatalf("packed color mismatch: %+v (0x%08x)", c, got)
	}
}

// TestShellWndProcFrameless 验证 WM_NCCALCSIZE 保留原生缩放框、WebView2 贴满客户区以及缩放命中。
func TestShellWndProcFrameless(t *testing.T) {
	prev := currentShell
	defer func() { currentShell = prev }()

	inst := w.GetModuleHandle(nil)
	clsName := u("Orvix.TestFrameless.01")
	cls := w.WNDCLASSEX{
		HInstance:     inst,
		LpszClassName: clsName,
		LpfnWndProc:   syscall.NewCallback(w.DefWindowProc),
	}
	cls.CbSize = uint32(unsafe.Sizeof(cls))
	w.RegisterClassEx(&cls)

	hwnd := w.CreateWindowEx(0, clsName, u("Test"), w.WS_OVERLAPPEDWINDOW, 100, 100, 900, 600, 0, 0, inst, nil)
	if hwnd == 0 {
		t.Skip("headless window creation unavailable")
	}
	defer w.DestroyWindow(hwnd)

	currentShell = &uiShell{hwnd: hwnd, dpi: 96}

	// 非最大化（含半屏）状态 WM_NCCALCSIZE 保留左右与底部不可见缩放框，且不侵占顶部客户区。
	fx, fy := shellFrameInsets(hwnd)
	params := nccalcsizeParams{rgrc: [3]w.RECT{{Left: 100, Top: 100, Right: 1000, Bottom: 700}}}
	if ret := shellWndProc(hwnd, w.WM_NCCALCSIZE, 1, unsafe.Pointer(&params)); ret != 0 {
		t.Fatalf("WM_NCCALCSIZE returned %d, want 0", ret)
	}
	got := params.rgrc[0]
	if got.Left != 100+fx || got.Top != 100 || got.Right != 1000-fx || got.Bottom != 700-fy {
		t.Fatalf("WM_NCCALCSIZE rect = %+v, want insets (%d,%d)", got, fx, fy)
	}

	// WebView2 始终铺满客户区，不再向内缩进留出外白框；启动图期间移出可视区。
	client := w.RECT{Left: 0, Top: 0, Right: 880, Bottom: 580}
	if full := shellWebViewBounds(client, false); full != client {
		t.Fatalf("shellWebViewBounds(normal) = %+v, want %+v", full, client)
	}
	if hidden := shellWebViewBounds(client, true); hidden.Left != -880 || hidden.Right != 0 || hidden.Bottom != 580 {
		t.Fatalf("shellWebViewBounds(splash) = %+v, want offscreen left", hidden)
	}

	// 最小跟踪宽度应兼容 1536dp/1280dp 逻辑宽度屏幕的半屏贴靠。
	var mi w.MINMAXINFO
	shellWndProc(hwnd, w.WM_GETMINMAXINFO, 0, unsafe.Pointer(&mi))
	if mi.PtMinTrackSize.X != 640 || mi.PtMinTrackSize.Y != 480 {
		t.Fatalf("WM_GETMINMAXINFO minTrack = %+v, want {640 480}", mi.PtMinTrackSize)
	}

	if shellResizeHit("top") != w.HTTOP || shellResizeHit("topLeft") != w.HTTOPLEFT || shellResizeHit("topRight") != w.HTTOPRIGHT || shellResizeHit("other") != 0 {
		t.Fatal("shellResizeHit mapping mismatch")
	}

	var rc w.RECT
	w.GetWindowRect(hwnd, &rc)
	hitAt := func(x, y int32) uintptr {
		return shellHitTest(hwnd, currentShell, x, y)
	}
	if hit := hitAt(rc.Left+2, rc.Top+2); hit != w.HTTOPLEFT {
		t.Fatalf("top-left hit = %d, want HTTOPLEFT (%d)", hit, w.HTTOPLEFT)
	}
	if hit := hitAt((rc.Left+rc.Right)/2, rc.Top+2); hit != w.HTTOP {
		t.Fatalf("top edge hit = %d, want HTTOP (%d)", hit, w.HTTOP)
	}
	if hit := hitAt(rc.Right-2, rc.Bottom-2); hit != w.HTBOTTOMRIGHT {
		t.Fatalf("bottom-right hit = %d, want HTBOTTOMRIGHT (%d)", hit, w.HTBOTTOMRIGHT)
	}
	if hit := hitAt((rc.Left+rc.Right)/2, (rc.Top+rc.Bottom)/2); hit != w.HTCLIENT {
		t.Fatalf("center hit = %d, want HTCLIENT (%d)", hit, w.HTCLIENT)
	}

	// WM_ACTIVATE 失焦与激活应同步更新宿主失焦标志，供前端与 DWM 外框柔化。
	shellWndProc(hwnd, w.WM_ACTIVATE, 0, nil)
	if !currentShell.inactive {
		t.Fatal("WM_ACTIVATE(WA_INACTIVE) did not mark shell inactive")
	}
	shellWndProc(hwnd, w.WM_ACTIVATE, 1, nil)
	if currentShell.inactive {
		t.Fatal("WM_ACTIVATE(WA_ACTIVE) did not restore shell active")
	}

	// 同属本窗口的子弹层/附属窗口激活时（如 WebView2 下拉框或系统对话框），不应误标为主窗口失焦。
	owned := w.CreateWindowEx(0, u("STATIC"), u(""), w.WS_POPUP, 0, 0, 120, 80, hwnd, 0, inst, nil)
	if owned == 0 {
		t.Fatal("CreateWindowEx owned popup failed")
	}
	defer w.DestroyWindow(owned)
	syscall.SyscallN(syscall.NewCallback(shellWndProc), uintptr(hwnd), w.WM_ACTIVATE, 0, uintptr(owned))
	if currentShell.inactive {
		t.Fatal("WM_ACTIVATE(WA_INACTIVE, ownedPopup) should keep shell active")
	}

	// 前端交互自愈回告 shellMarkActiveMsg 时，宿主失焦标志应立即复位。
	shellWndProc(hwnd, w.WM_ACTIVATE, 0, nil)
	if !currentShell.inactive {
		t.Fatal("expected shell inactive before shellMarkActiveMsg")
	}
	shellWndProc(hwnd, shellMarkActiveMsg, 0, nil)
	if currentShell.inactive {
		t.Fatal("shellMarkActiveMsg did not restore shell active")
	}
}

// TestInitShellVtbls 验证所有 COM 回调与宿主 WndProc 均满足 Windows 回调签名要求。
func TestInitShellVtbls(t *testing.T) {
	initShellVtbls()
	if shellEnvVtbl[3] == 0 || shellCtrlVtbl[3] == 0 || shellScriptVtbl[3] == 0 || shellMsgVtbl[3] == 0 || shellPermVtbl[3] == 0 || shellNewWVtbl[3] == 0 {
		t.Fatal("COM callback vtable entry missing")
	}
	if cb := syscall.NewCallback(shellWndProc); cb == 0 {
		t.Fatal("shellWndProc callback registration failed")
	}
	// 初始化脚本回调应安全处理空接收者与幂等导航保护。
	onInitScriptCompleted(nil, 0, nil)
	s := &uiShell{navigated: true}
	onInitScriptCompleted(&shellHandler{shell: s}, 0, nil)
}

// 拖动期间合并高频位置通知，松手后立即同步最终坐标。
func TestShellMoveNotifications(t *testing.T) {
	prev := currentShell
	defer func() { currentShell = prev }()
	calls := 0
	table := &[128]uintptr{}
	table[23] = syscall.NewCallback(func(_ uintptr) uintptr { calls++; return 0 })
	currentShell = &uiShell{controller: &shellComObj{vtbl: table}}
	shellWndProc(0, w.WM_ENTERSIZEMOVE, 0, nil)
	for i := 0; i < 100; i++ {
		shellWndProc(0, w.WM_MOVE, 0, nil)
	}
	if calls == 0 || calls >= 100 {
		t.Fatalf("100 次连续移动触发 %d 次通知", calls)
	}
	before := calls
	shellWndProc(0, w.WM_EXITSIZEMOVE, 0, nil)
	shellWndProc(0, w.WM_MOVE, 0, nil)
	if calls != before+2 {
		t.Fatal("拖动结束或普通移动未同步")
	}
}
