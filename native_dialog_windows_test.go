//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	w "github.com/lxn/win"
)

// TestSysoContainsManifestAndIcons 验证嵌入式资源同时包含应用图标和现代 ComCtl32 v6 / PerMonitorV2 清单。
func TestSysoContainsManifestAndIcons(t *testing.T) {
	raw, err := os.ReadFile("mascot_windows_amd64.syso")
	if err != nil {
		t.Fatalf("read syso: %v", err)
	}
	if len(raw) < 60 || binary.LittleEndian.Uint16(raw[0:2]) != 0x8664 {
		t.Fatalf("unexpected COFF header")
	}
	rawSize := binary.LittleEndian.Uint32(raw[20+16 : 20+20])
	rawPtr := binary.LittleEndian.Uint32(raw[20+20 : 20+24])
	sec := raw[rawPtr : rawPtr+rawSize]

	var iconCount, groupCount int
	var manifest string
	nType := int(binary.LittleEndian.Uint16(sec[12:14])) + int(binary.LittleEndian.Uint16(sec[14:16]))
	for i := 0; i < nType; i++ {
		tOff := 16 + i*8
		resType := binary.LittleEndian.Uint32(sec[tOff : tOff+4])
		tSub := binary.LittleEndian.Uint32(sec[tOff+4 : tOff+8])
		d2 := tSub & 0x7FFFFFFF
		nID := int(binary.LittleEndian.Uint16(sec[d2+12:d2+14])) + int(binary.LittleEndian.Uint16(sec[d2+14:d2+16]))
		for j := 0; j < nID; j++ {
			idOff := d2 + 16 + uint32(j*8)
			resID := binary.LittleEndian.Uint32(sec[idOff : idOff+4])
			idSub := binary.LittleEndian.Uint32(sec[idOff+4 : idOff+8])
			d3 := idSub & 0x7FFFFFFF
			dataEnt := binary.LittleEndian.Uint32(sec[d3+20 : d3+24])
			rva := binary.LittleEndian.Uint32(sec[dataEnt : dataEnt+4])
			sz := binary.LittleEndian.Uint32(sec[dataEnt+4 : dataEnt+8])
			payload := sec[rva : rva+sz]
			switch resType {
			case 3:
				iconCount++
			case 14:
				groupCount++
			case 24:
				if resID == 1 {
					manifest = string(payload)
				}
			}
		}
	}
	if iconCount != 7 || groupCount != 1 {
		t.Fatalf("icon resources changed unexpectedly: icons=%d groups=%d", iconCount, groupCount)
	}
	for _, want := range []string{
		`Microsoft.Windows.Common-Controls`,
		`version="6.0.0.0"`,
		`PerMonitorV2`,
		`{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}`,
	} {
		if !strings.Contains(manifest, want) {
			t.Fatalf("manifest missing %q:\n%s", want, manifest)
		}
	}
}

// TestTaskDialogIndirectLayoutAndAutoDismiss 验证 64 位紧凑结构布局与 ComCtl32 v6 TaskDialogIndirect 真实调用。
func TestTaskDialogIndirectLayoutAndAutoDismiss(t *testing.T) {
	cfg := packTaskDialogConfig(0x1234, 0x1008, 1, 0x2000, tdWarningIcon, 0x3000, 0x4000, 2, 0x5000, w.IDCANCEL, 0x6000)
	if binary.LittleEndian.Uint32(cfg[0:4]) != taskDialogConfigSize64 {
		t.Fatalf("cbSize mismatch: %d", binary.LittleEndian.Uint32(cfg[0:4]))
	}
	if binary.LittleEndian.Uint64(cfg[4:12]) != 0x1234 ||
		binary.LittleEndian.Uint32(cfg[20:24]) != 0x1008 ||
		binary.LittleEndian.Uint64(cfg[44:52]) != 0x3000 ||
		binary.LittleEndian.Uint64(cfg[64:72]) != 0x5000 ||
		binary.LittleEndian.Uint32(cfg[72:76]) != uint32(w.IDCANCEL) ||
		binary.LittleEndian.Uint64(cfg[140:148]) != 0x6000 {
		t.Fatalf("packed TASKDIALOGCONFIG offsets mismatch")
	}
	btnRaw := packTaskDialogButton(w.IDYES, 0x7788)
	if binary.LittleEndian.Uint32(btnRaw[0:4]) != uint32(w.IDYES) || binary.LittleEndian.Uint64(btnRaw[4:12]) != 0x7788 {
		t.Fatalf("packed TASKDIALOG_BUTTON offsets mismatch")
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const (
		tdnCreated     = 0
		tdmClickButton = w.WM_USER + 102
	)
	cb := syscall.NewCallback(func(hwnd uintptr, msg uint32, wParam, lParam, refData uintptr) uintptr {
		if msg == tdnCreated {
			w.PostMessage(w.HWND(hwnd), tdmClickButton, uintptr(w.IDCANCEL), 0)
		}
		return 0
	})
	clicked, err := runTaskDialog(taskDialogParams{
		title:           "Orvix 测试",
		mainInstruction: "TaskDialogIndirect 验证",
		content:         "自动关闭测试",
		buttons: []taskDialogButtonSpec{
			{id: w.IDYES, text: "运行"},
			{id: w.IDCANCEL, text: "取消"},
		},
		defaultButton: w.IDCANCEL,
		icon:          tdWarningIcon,
		callback:      cb,
	})
	if err != nil {
		t.Fatalf("TaskDialogIndirect failed (manifest/comctl32 v6 required): %v", err)
	}
	if clicked != w.IDCANCEL {
		t.Fatalf("expected IDCANCEL (%d), got %d", w.IDCANCEL, clicked)
	}
}

// TestHostNoticeQueueAndSSEFlush 验证启动期宿主提示会暂存去重，在首个 SSE 连接时立即下发并支持在线实时广播。
func TestHostNoticeQueueAndSSEFlush(t *testing.T) {
	ready := make(chan struct{})
	close(ready)
	d := &dashboard{
		app:     &App{runs: map[string]*run{}},
		clients: map[chan []byte]bool{},
		ready:   ready,
	}
	n1 := hostNotice{Title: "快捷键冲突", Message: "截图快捷键 Ctrl+Alt+A 注册失败，请在全局设置中更换组合键", Action: "shortcuts"}
	d.publishHostNotice(n1)
	d.publishHostNotice(n1) // 去重
	if len(d.pendingNotices) != 1 {
		t.Fatalf("expected 1 deduped pending notice, got %d", len(d.pendingNotices))
	}

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.events(rec, req)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		connected := len(d.clients) == 1
		d.mu.Unlock()
		if connected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	d.publishHostNotice(hostNotice{Title: "提示", Message: "实时通知测试"})
	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done

	body := rec.Body.String()
	if !strings.Contains(body, "event: host-notice") || !strings.Contains(body, "Ctrl+Alt+A") || !strings.Contains(body, "实时通知测试") {
		t.Fatalf("missing host-notice frames in SSE body:\n%s", body)
	}
	if len(d.pendingNotices) != 0 {
		t.Fatalf("pending notices should be drained after SSE connect, got %d", len(d.pendingNotices))
	}
}

// TestShellHostRPCAndNoticeDispatch 验证宿主 RPC 响应路由、通知事件转发和子进程关闭唤醒。
func TestShellHostRPCAndNoticeDispatch(t *testing.T) {
	origSend := hostShellRPC.sendFn
	t.Cleanup(func() {
		hostShellRPC.sendFn = origSend
		hostShellRPC.onClosed()
		registerHostNoticeSink(nil)
	})

	hostShellRPC.sendFn = func(d shellDirective) error {
		if d.Op != "pickFolders" {
			t.Fatalf("unexpected op: %s", d.Op)
		}
		go func() {
			raw, _ := json.Marshal(shellOutbound{
				Kind:   "host-resp",
				ID:     d.ID,
				Result: json.RawMessage(`{"dirs":["D:\\demo"]}`),
			})
			handleShellOutboundLine(raw)
		}()
		return nil
	}

	raw, err := hostShellRPC.call(context.Background(), "pickFolders", shellFolderDialogReq{Title: "测试", Multi: false})
	if err != nil {
		t.Fatalf("hostShellRPC.call failed: %v", err)
	}
	var resp shellFolderDialogResp
	if err := json.Unmarshal(raw, &resp); err != nil || len(resp.Dirs) != 1 || resp.Dirs[0] != `D:\demo` {
		t.Fatalf("unexpected resp: %s (%v)", string(raw), err)
	}

	gotNotice := make(chan hostNotice, 1)
	registerHostNoticeSink(func(n hostNotice) bool {
		gotNotice <- n
		return true
	})
	evRaw, _ := json.Marshal(shellOutbound{
		Kind:   "event",
		Event:  "notice",
		Result: json.RawMessage(`{"title":"截图失败","message":"无法截取桌面"}`),
	})
	handleShellOutboundLine(evRaw)
	select {
	case n := <-gotNotice:
		if n.Title != "截图失败" || n.Message != "无法截取桌面" {
			t.Fatalf("unexpected notice: %+v", n)
		}
	case <-time.After(time.Second):
		t.Fatal("notice event was not forwarded")
	}

	// 验证子进程退出时立即唤醒阻塞中的 RPC。
	hostShellRPC.sendFn = func(d shellDirective) error {
		go func() {
			time.Sleep(15 * time.Millisecond)
			notifyShellHostClosed()
		}()
		return nil
	}
	if _, err := hostShellRPC.call(context.Background(), "agentDialog", shellAgentDialogReq{Kind: "folder"}); err == nil {
		t.Fatal("expected error when shell closes during RPC")
	}
}
