package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestAgyIsolatedLogin 验证登录环境、隔离失效时拒绝授权、文件采集和临时目录清理。
func TestAgyIsolatedLogin(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, inherited := range []bool{true, false} {
		var home string
		started := false
		status := func(ctx context.Context, dir string) (string, error) {
			home = dir
			if inherited || started {
				return id, nil
			}
			return "", errAgyLogin
		}
		login := func(ctx context.Context) error {
			started = true
			env := agyProfileEnv([]string{"GEMINI_API_KEY=host", "UserProfile=host"}, agyContextHome(ctx))
			for _, s := range env {
				if strings.Contains(s, "=host") {
					t.Fatal("继承了宿主认证")
				}
			}
			for _, item := range []string{"USERPROFILE=" + home, "HOME=" + home, "GEMINI_HOME=" + filepath.Join(home, ".gemini"), "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1"} {
				if !slices.Contains(env, item) {
					t.Fatal("未隔离授权环境")
				}
			}
			return os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", agyTokenFile), []byte("temporary"), 0600)
		}
		got, snap, err := loginInAgyHome(t.Context(), status, login)
		if inherited {
			if started || err == nil {
				t.Fatal("继承登录时不应继续授权")
			}
		} else if err != nil || got != id || string(snap.Blob) != "temporary" {
			t.Fatalf("独立授权失败：%v", err)
		}
		if _, err := os.Stat(home); !os.IsNotExist(err) {
			t.Fatal("临时登录目录未清理")
		}
	}
}

// TestAgyProfileIsolation 验证默认选择、独立凭据、重启恢复以及只移除指定账号。
func TestAgyProfileIsolation(t *testing.T) {
	dir := t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	file := filepath.Join(dir, "agy-accounts.json")
	p := workspacePacket{}
	for _, id := range []string{a, b} {
		if err := installAgyLogin(agyProfileHome(dir, id), &agyCredSnapshot{Blob: []byte("secret-" + id)}); err != nil {
			t.Fatal(err)
		}
		if err := p.ensureAgyAccount(file, id, ""); err != nil {
			t.Fatal(err)
		}
		if err := p.selectAgyDefault(file, id); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(file)
	if strings.Contains(string(data), "secret-") {
		t.Fatal("账号清单不应包含凭据")
	}
	items, err := loadAgyAccounts(file)
	if err != nil || len(items) != 2 || items[0].Default || !items[1].Default || !items[0].SignedIn || !items[1].SignedIn {
		t.Fatalf("未恢复两处独立登录 %v", err)
	}
	if err := removeAgyLogin(agyProfileHome(dir, b)); err != nil {
		t.Fatal(err)
	}
	path, _ := profileToken(agyProfileHome(dir, a), false)
	first, err := readAgyToken(path)
	if err != nil || string(first.Blob) != "secret-"+a {
		t.Fatal("切号或移除影响了另一个账号")
	}
	if agyProfileHome(dir, "../other") != "" {
		t.Fatal("账号路径越界")
	}
}

// TestAgySessionRouting 默认账号切换后，原会话、排队任务和其他账号互不影响。
func TestAgySessionRouting(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	p := workspacePacket{AgyAccounts: []agyAccount{{ID: a, SignedIn: true}, {ID: b, SignedIn: true}}, AgyCurrent: b}
	s := &chatSession{ID: 1, AgyProfile: a, Lead: "Antigravity"}
	store := chatStore{items: []*chatSession{s}, jobs: agentSessions{1: &agentJob{agy: true}}}
	if !store.agyInUse(a) || store.agyInUse(b) {
		t.Fatal("运行任务错误锁定其他账号")
	}
	if got, err := p.resolveAgyAccount(s, b, false); err != nil || got != a {
		t.Fatal("历史会话被默认账号覆盖")
	}
	if got, err := p.resolveAgyAccount(s, b, true); err != nil || got != b {
		t.Fatal("未按选择切换账号")
	}
	if got, err := p.resolveAgyAccount(nil, a, false); err != nil || got != a {
		t.Fatal("发送期间切换默认账号改变了目标")
	}
	p.markAgySignedOut(a)
	if _, err := p.resolveAgyAccount(s, "", false); err == nil {
		t.Fatal("失效账号不能回退到默认登录")
	}
}

// TestAgyWorkspaceLoopCommands 验证独立添加、选择和取消授权。
func TestAgyWorkspaceLoopCommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("LOCALAPPDATA", dir)
	if err := os.WriteFile(filepath.Join(dir, "agy.exe"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	origLogin, origStatus := loginAgyAccount, checkAgyLogin
	defer func() { loginAgyAccount, checkAgyLogin = origLogin, origStatus }()
	ids := make(chan string, 2)
	ids <- a
	ids <- b
	loginAgyAccount = func(ctx context.Context) (string, *agyCredSnapshot, error) {
		select {
		case id := <-ids:
			return id, &agyCredSnapshot{Blob: []byte(id)}, nil
		case <-ctx.Done():
			return "", nil, ctx.Err()
		}
	}
	checkAgyLogin = func(ctx context.Context, _ string) (string, error) {
		home := agyContextHome(ctx)
		if home == "" {
			return "", errAgyLogin
		}
		return filepath.Base(home), nil
	}
	store := &chatStore{file: filepath.Join(dir, "history.json"), jobs: agentSessions{}}
	win := &workbenchWindow{make(chan chatCommand, 8), make(chan workspacePacket, 4), make(chan struct{})}
	updates := make(chan workspaceState, 1)
	updates <- workspaceState{Activate: true}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runWorkspaceLoop(store, nil, updates, func() (*workbenchWindow, error) { return win, nil }, nil)
	}()
	defer func() {
		close(updates)
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Error("工作台循环未正常退出")
		}
	}()

	await := func(ready func(workspacePacket) bool) workspacePacket {
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case p := <-win.packets:
				if ready(p) {
					return p
				}
			case <-timer.C:
				t.Fatal("等待工作台快照回执超时")
			}
		}
	}

	first := await(func(p workspacePacket) bool { return p.InstanceReady })
	if slices.Contains(first.MissingCLI, "Antigravity") {
		t.Fatalf("初始工作台状态异常: missing=%v", first.MissingCLI)
	}

	for seq, id := range []string{a, b} {
		n := int64(seq + 1)
		win.commands <- chatCommand{Action: "addAgyAccount", SendID: n}
		p := await(func(p workspacePacket) bool { return p.CLISeq == n && p.CLIBusy == "" })
		if p.AgyCurrent != id || !p.agySignedIn(id) {
			t.Fatalf("独立登录失败 %s", p.CLIMessage)
		}
	}
	win.commands <- chatCommand{Action: "switchAgyAccount", SendID: 3, AgyAccount: agyAccount{ID: a}}
	p := await(func(p workspacePacket) bool { return p.CLISeq == 3 && p.CLIBusy == "" })
	if p.AgyCurrent != a || !p.agySignedIn(b) {
		t.Fatal("切换默认账号时丢失独立登录")
	}
	ids <- b
	win.commands <- chatCommand{Action: "addAgyAccount", SendID: 40, AgyAccount: agyAccount{ID: a}}
	mismatch := await(func(p workspacePacket) bool { return p.CLISeq == 40 && p.CLIBusy == "" })
	if mismatch.CLIMessage == "" || mismatch.AgyCurrent != a {
		t.Fatal("错选账号不应覆盖原登录")
	}
	win.commands <- chatCommand{Action: "addAgyAccount", SendID: 4}
	await(func(p workspacePacket) bool { return p.CLISeq == 4 && p.CLIBusy == "addAgyAccount" })
	win.commands <- chatCommand{Action: "cancelAgyLogin", SendID: 4}
	p = await(func(p workspacePacket) bool { return p.CLISeq == 4 && p.CLIBusy == "" })
	if !p.CLICanceled || p.AgyCurrent != a || !p.agySignedIn(b) {
		t.Fatal("取消登录不应修改已有账号")
	}
}
