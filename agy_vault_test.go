package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// fakeAgyCredBackend 在内存中模拟 Windows 凭据管理器与可选的临时目录缓存，绝不触碰真实系统凭据。
type fakeAgyCredBackend struct {
	mu           sync.Mutex
	current      *agyCredSnapshot
	cliDir       string
	readErr      error
	writeErr     error
	deleteErr    error
	failWriteSeq int // 第 N 次 Write 失败（1-based，0 表示不按次失败）
	readCalls    int
	writeCalls   int
	deleteCalls  int
}

func (f *fakeAgyCredBackend) Read() (*agyCredSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readCalls++
	if f.readErr != nil {
		return nil, f.readErr
	}
	if f.current == nil {
		return nil, os.ErrNotExist
	}
	cp := f.current.clone()
	if f.cliDir != "" {
		files, err := readAgyCacheFiles(f.cliDir)
		if err != nil {
			return nil, err
		}
		cp.CacheFiles = files
	}
	return cp, nil
}

func (f *fakeAgyCredBackend) Write(snap *agyCredSnapshot) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeCalls++
	if f.failWriteSeq > 0 && f.writeCalls == f.failWriteSeq {
		return errors.New("simulated write failure")
	}
	if f.writeErr != nil {
		return f.writeErr
	}
	f.current = snap.clone()
	if f.cliDir != "" {
		if err := writeAgyCacheFiles(f.cliDir, snap.CacheFiles); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeAgyCredBackend) Delete() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls++
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.current = nil
	if f.cliDir != "" {
		if err := deleteAgyCacheFiles(f.cliDir); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeAgyCredBackend) snapshot() *agyCredSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current.clone()
}

func (f *fakeAgyCredBackend) set(snap *agyCredSnapshot) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.current = snap.clone()
}

func testAgyID(email string) string {
	id, err := agyIdentity("Signed in as " + email + " (Google OAuth).")
	if err != nil {
		panic(err)
	}
	return id
}

func makeFakeSnap(blob string, onboarding string, projectID string) *agyCredSnapshot {
	cache := map[string][]byte{}
	if onboarding != "" {
		cache["onboarding.json"] = []byte(onboarding)
	}
	if projectID != "" {
		cache["default_project_id.txt"] = []byte(projectID)
	}
	return &agyCredSnapshot{
		TargetName: agyCredTargetName,
		Type:       agyCredTypeGeneric,
		Persist:    agyCredPersistLocalMachine,
		UserName:   "antigravity",
		Comment:    "",
		Blob:       []byte(blob),
		CacheFiles: cache,
	}
}

func newTestVault(t *testing.T, backend agyCredBackend, statusFn func(context.Context, string) (string, error), loginFn func(context.Context) error) (*agyVault, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "agy-vault.dpapi")
	var localBusy atomic.Bool
	now := int64(1760000000)
	v := &agyVault{
		file:      file,
		cipher:    projectCipher,
		backend:   backend,
		statusFn:  statusFn,
		loginFn:   loginFn,
		nowFn:     func() time.Time { now++; return time.Unix(now, 0) },
		busy:      &localBusy,
		snapshots: map[string]*agyCredSnapshot{},
	}
	return v, file
}

// TestAgyVaultSaveAndDPAPIIsolation 验证快照 DPAPI 加密落盘、重新加载还原以及 agy-accounts.json 公开字段隔离。
func TestAgyVaultSaveAndDPAPIIsolation(t *testing.T) {
	idA := testAgyID("alpha@example.invalid")
	secretBlob := "opaque-secret-refresh-token-alpha-9911"
	backend := &fakeAgyCredBackend{
		current: makeFakeSnap(secretBlob, `{"tier":"pro"}`, "proj-alpha"),
	}
	v, vaultFile := newTestVault(t, backend, func(context.Context, string) (string, error) {
		return idA, nil
	}, nil)

	savedID, snap, err := v.saveSnapshot(t.Context(), t.TempDir(), nil)
	if err != nil {
		t.Fatalf("保存快照失败: %v", err)
	}
	if savedID != idA || !bytes.Equal(snap.Blob, []byte(secretBlob)) || snap.CapturedAtUnix <= 0 {
		t.Fatalf("保存结果不符合预期: id=%s ts=%d", savedID, snap.CapturedAtUnix)
	}

	rawVault, err := os.ReadFile(vaultFile)
	if err != nil {
		t.Fatalf("读取 vault 文件失败: %v", err)
	}
	if bytes.Contains(rawVault, []byte(secretBlob)) || bytes.Contains(rawVault, []byte("proj-alpha")) {
		t.Fatal("agy-vault.dpapi 不应包含未加密明文凭据或缓存内容")
	}

	// 新建实例重新 DPAPI 解密加载，验证全部元信息与不透明字节完整还原。
	v2 := &agyVault{
		file:      vaultFile,
		cipher:    projectCipher,
		backend:   backend,
		snapshots: map[string]*agyCredSnapshot{},
	}
	if err := v2.load(); err != nil {
		t.Fatalf("重新加载 DPAPI 快照失败: %v", err)
	}
	restored, ok := v2.get(idA)
	if !ok || !bytes.Equal(restored.Blob, []byte(secretBlob)) || restored.UserName != "antigravity" || restored.Persist != agyCredPersistLocalMachine {
		t.Fatal("DPAPI 还原后的快照内容不一致")
	}
	if string(restored.CacheFiles["onboarding.json"]) != `{"tier":"pro"}` || string(restored.CacheFiles["default_project_id.txt"]) != "proj-alpha" {
		t.Fatal("DPAPI 还原后的白名单缓存不一致")
	}

	// 验证 agy-accounts.json 只落盘公开字段，前端快照再通过 syncAgyAccounts 派生只读 HasSnapshot/SnapshotAt。
	accFile := filepath.Join(t.TempDir(), "agy-accounts.json")
	pkt := workspacePacket{AgyCurrent: idA}
	if err := pkt.ensureAgyAccount(accFile, idA, "主力号"); err != nil {
		t.Fatalf("补建账号条目失败: %v", err)
	}
	pkt.syncAgyAccounts(v2)
	if len(pkt.AgyAccounts) != 1 || !pkt.AgyAccounts[0].HasSnapshot || pkt.AgyAccounts[0].SnapshotAt != restored.CapturedAtUnix {
		t.Fatalf("派生快照元数据错误: %+v", pkt.AgyAccounts)
	}
	rawAccounts, err := os.ReadFile(accFile)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawAccounts, []byte("HasSnapshot")) || bytes.Contains(rawAccounts, []byte("SnapshotAt")) || bytes.Contains(rawAccounts, []byte(secretBlob)) {
		t.Fatalf("agy-accounts.json 不应落盘派生快照字段或凭据内容: %s", string(rawAccounts))
	}
	reloaded, err := loadAgyAccounts(accFile)
	if err != nil || len(reloaded) != 1 || reloaded[0].Label != "主力号" || reloaded[0].HasSnapshot || reloaded[0].SnapshotAt != 0 {
		t.Fatalf("重新加载 agy-accounts.json 异常: err=%v items=%+v", err, reloaded)
	}
}

// TestAgyVaultSwitchRefreshesCurrent 验证切号时自动保鲜切出账号的新 token，以及未登录态一键恢复快照。
func TestAgyVaultSwitchRefreshesCurrent(t *testing.T) {
	idA := testAgyID("a@example.invalid")
	idB := testAgyID("b@example.invalid")
	blobToID := map[string]string{
		"blob-A-v1": idA,
		"blob-A-v2": idA,
		"blob-B-v1": idB,
	}
	backend := &fakeAgyCredBackend{current: makeFakeSnap("blob-A-v1", `{"u":"a1"}`, "p-a1")}
	statusFn := func(context.Context, string) (string, error) {
		cur := backend.snapshot()
		if cur == nil {
			return "", errAgyLogin
		}
		if id, ok := blobToID[string(cur.Blob)]; ok {
			return id, nil
		}
		return "", errAgyLogin
	}
	v, _ := newTestVault(t, backend, statusFn, nil)

	// 先存入 A(v1) 与 B(v1)。
	if err := v.put(idA, makeFakeSnap("blob-A-v1", `{"u":"a1"}`, "p-a1")); err != nil {
		t.Fatal(err)
	}
	if err := v.put(idB, makeFakeSnap("blob-B-v1", `{"u":"b1"}`, "p-b1")); err != nil {
		t.Fatal(err)
	}

	// 模拟 CLI 在使用期间静默轮换了账号 A 的 refresh token 到 v2。
	backend.set(makeFakeSnap("blob-A-v2", `{"u":"a2"}`, "p-a2"))

	// 从 A 静默切到 B：必须先把 A(v2) 写回 Vault，再切入 B(v1)。
	res, err := v.switchAccount(t.Context(), t.TempDir(), idB, nil)
	if err != nil {
		t.Fatalf("切到账号 B 失败: %v", err)
	}
	if res.PrevID != idA || res.TargetID != idB {
		t.Fatalf("切号返回结果异常: %+v", res)
	}
	if string(backend.snapshot().Blob) != "blob-B-v1" {
		t.Fatal("切号后系统凭据未变为 B")
	}
	storedA, ok := v.get(idA)
	if !ok || string(storedA.Blob) != "blob-A-v2" || string(storedA.CacheFiles["default_project_id.txt"]) != "p-a2" {
		t.Fatal("切出账号 A 时未保鲜已轮换的新凭据与缓存")
	}

	// 再切回 A，应恢复保鲜后的 blob-A-v2。
	if _, err := v.switchAccount(t.Context(), t.TempDir(), idA, nil); err != nil {
		t.Fatalf("切回账号 A 失败: %v", err)
	}
	if string(backend.snapshot().Blob) != "blob-A-v2" {
		t.Fatal("切回账号 A 未恢复保鲜后的 v2 凭据")
	}

	// 模拟当前未登录（空态），验证一键恢复 B。
	backend.set(nil)
	res, err = v.switchAccount(t.Context(), t.TempDir(), idB, nil)
	if err != nil || res.PrevID != "" || res.TargetID != idB || string(backend.snapshot().Blob) != "blob-B-v1" {
		t.Fatalf("未登录空态一键恢复失败: res=%+v err=%v", res, err)
	}
}

// TestAgyVaultSwitchRollbackOnFailure 验证写入失败、快照失效、账号验真不匹配时均秒级无损回滚原账号。
func TestAgyVaultSwitchRollbackOnFailure(t *testing.T) {
	idA := testAgyID("keep@example.invalid")
	idB := testAgyID("target@example.invalid")
	idC := testAgyID("wrong@example.invalid")
	secretA := "secret-keep-A-token"
	secretB := "secret-broken-B-token"

	cases := []struct {
		name         string
		failWriteSeq int
		verifyID     string
		verifyErr    error
	}{
		{name: "写入目标失败回滚", failWriteSeq: 1},
		{name: "目标快照失效回滚", verifyErr: errAgyLogin},
		{name: "目标验真账号不匹配回滚", verifyID: idC},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend := &fakeAgyCredBackend{
				current:      makeFakeSnap(secretA, `{"keep":true}`, "proj-keep"),
				failWriteSeq: tc.failWriteSeq,
			}
			calls := 0
			statusFn := func(context.Context, string) (string, error) {
				calls++
				if calls == 1 {
					return idA, nil
				}
				return tc.verifyID, tc.verifyErr
			}
			v, _ := newTestVault(t, backend, statusFn, nil)
			if err := v.put(idB, makeFakeSnap(secretB, `{"bad":true}`, "proj-bad")); err != nil {
				t.Fatal(err)
			}

			_, err := v.switchAccount(t.Context(), t.TempDir(), idB, nil)
			if err == nil {
				t.Fatal("预期切号失败并触发回滚，但返回 nil")
			}
			if strings.Contains(err.Error(), secretA) || strings.Contains(err.Error(), secretB) {
				t.Fatalf("错误消息泄露不透明 Blob: %v", err)
			}
			cur := backend.snapshot()
			if cur == nil || string(cur.Blob) != secretA || string(cur.CacheFiles["default_project_id.txt"]) != "proj-keep" {
				t.Fatalf("异常后未无损回滚至原账号 A: %+v", cur)
			}
		})
	}
}

// TestAgyVaultAddAccountBackupAndRollback 验证添加新账号先强制备份当前号、不删旧快照及取消/超时无损回滚。
func TestAgyVaultAddAccountBackupAndRollback(t *testing.T) {
	idA := testAgyID("existing@example.invalid")
	idB := testAgyID("newbie@example.invalid")

	// 1. 当前已登录 A 但 Read() 失败时，必须立即中止且绝不调用 Delete()。
	t.Run("备份当前号失败直接中止且不删凭据", func(t *testing.T) {
		backend := &fakeAgyCredBackend{
			current: makeFakeSnap("blob-A", `{"a":1}`, "p-a"),
			readErr: errors.New("cred read denied"),
		}
		v, _ := newTestVault(t, backend, func(context.Context, string) (string, error) {
			return idA, nil
		}, func(context.Context) error {
			t.Fatal("备份失败时绝不应启动登录流程")
			return nil
		})
		if _, err := v.addAccount(t.Context(), t.TempDir(), nil); err == nil {
			t.Fatal("预期备份失败返回错误")
		}
		if backend.deleteCalls != 0 || backend.snapshot() == nil {
			t.Fatal("备份失败时错误清理了本地凭据")
		}
	})

	// 2. 登录取消或超时：先备份 A 到 Vault，再清本地槽位，失败后立即 Write(prevSnap) 无损回滚 A。
	for _, tc := range []struct {
		name     string
		loginErr error
		wantText string
	}{
		{name: "登录取消回滚", loginErr: context.Canceled, wantText: "取消"},
		{name: "登录超时回滚", loginErr: context.DeadlineExceeded, wantText: "超时"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &fakeAgyCredBackend{current: makeFakeSnap("blob-A", `{"a":1}`, "p-a")}
			v, _ := newTestVault(t, backend, func(context.Context, string) (string, error) {
				return idA, nil
			}, func(context.Context) error {
				if backend.snapshot() != nil {
					t.Error("运行登录前应先删除本地凭据槽位")
				}
				return tc.loginErr
			})

			res, err := v.addAccount(t.Context(), t.TempDir(), nil)
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("回滚错误提示不符合预期: %v", err)
			}
			if res.PrevID != idA {
				t.Fatalf("未返回已备份的 PrevID: %+v", res)
			}
			if backend.deleteCalls != 1 || backend.snapshot() == nil || string(backend.snapshot().Blob) != "blob-A" {
				t.Fatal("取消/超时后未将原账号 A 无损写回本地凭据")
			}
			if !v.hasSnapshot(idA) {
				t.Fatal("添加前应已将原账号 A 快照落盘保护")
			}
		})
	}

	// 3. 登录成功：先备份 A，删本地槽位，登录写入 B 后双账号均安全存入 Vault。
	t.Run("添加新账号成功并保留原账号快照", func(t *testing.T) {
		backend := &fakeAgyCredBackend{current: makeFakeSnap("blob-A", `{"a":1}`, "p-a")}
		statusFn := func(context.Context, string) (string, error) {
			cur := backend.snapshot()
			if cur == nil {
				return "", errAgyLogin
			}
			if string(cur.Blob) == "blob-B" {
				return idB, nil
			}
			return idA, nil
		}
		v, _ := newTestVault(t, backend, statusFn, func(context.Context) error {
			if backend.snapshot() != nil {
				return errors.New("slot not cleared")
			}
			backend.set(makeFakeSnap("blob-B", `{"b":2}`, "p-b"))
			return nil
		})

		res, err := v.addAccount(t.Context(), t.TempDir(), nil)
		if err != nil {
			t.Fatalf("添加新账号失败: %v", err)
		}
		if res.PrevID != idA || res.NewID != idB {
			t.Fatalf("添加结果不匹配: %+v", res)
		}
		if !v.hasSnapshot(idA) || !v.hasSnapshot(idB) {
			t.Fatal("添加成功后 Vault 应同时保留原账号 A 与新账号 B 快照")
		}
	})
}

// TestAgyVaultConcurrencyGate 验证 store.agyBusy() 与 agyAccountBusy 并发互斥门禁以及锁释放。
func TestAgyVaultConcurrencyGate(t *testing.T) {
	idA := testAgyID("busy-a@example.invalid")
	idB := testAgyID("busy-b@example.invalid")
	backend := &fakeAgyCredBackend{current: makeFakeSnap("blob-A", `{}`, "p-a")}
	v, _ := newTestVault(t, backend, func(context.Context, string) (string, error) {
		return idA, nil
	}, func(context.Context) error { return nil })
	if err := v.put(idB, makeFakeSnap("blob-B", `{}`, "p-b")); err != nil {
		t.Fatal(err)
	}

	// 1. chatStore 有运行中或排队中的 Antigravity 任务时全部被拦。
	st := &chatStore{jobs: agentSessions{1: &agentJob{agy: true}}}
	if _, _, err := v.saveSnapshot(t.Context(), t.TempDir(), st.agyBusy); !errors.Is(err, errAgyOpBusy) {
		t.Fatalf("运行中任务未拦截 saveSnapshot: %v", err)
	}
	if _, err := v.addAccount(t.Context(), t.TempDir(), st.agyBusy); !errors.Is(err, errAgyOpBusy) {
		t.Fatalf("运行中任务未拦截 addAccount: %v", err)
	}
	if _, err := v.switchAccount(t.Context(), t.TempDir(), idB, st.agyBusy); !errors.Is(err, errAgyOpBusy) {
		t.Fatalf("运行中任务未拦截 switchAccount: %v", err)
	}

	// 队列中存在协作为 Antigravity 的请求时同样拦截。
	st.jobs = agentSessions{}
	st.queue = []agentRequest{{Lead: "Codex", Second: "Antigravity"}}
	if _, err := v.switchAccount(t.Context(), t.TempDir(), idB, st.agyBusy); !errors.Is(err, errAgyOpBusy) {
		t.Fatalf("排队任务未拦截 switchAccount: %v", err)
	}
	st.queue = nil

	// 2. 互斥锁被占用时拦截并发操作，释放后立刻恢复可用。
	v.busy.Store(true)
	if _, _, err := v.saveSnapshot(t.Context(), t.TempDir(), st.agyBusy); !errors.Is(err, errAgyOpBusy) {
		t.Fatalf("busy 锁占用时未拦截 saveSnapshot: %v", err)
	}
	if _, err := v.switchAccount(t.Context(), t.TempDir(), idB, st.agyBusy); !errors.Is(err, errAgyOpBusy) {
		t.Fatalf("busy 锁占用时未拦截 switchAccount: %v", err)
	}
	v.busy.Store(false)

	if _, _, err := v.saveSnapshot(t.Context(), t.TempDir(), st.agyBusy); err != nil {
		t.Fatalf("门禁解除后应正常保存快照: %v", err)
	}
	if v.busy.Load() {
		t.Fatal("操作完成后未释放账号互斥锁")
	}
}

// TestAgyVaultRejectsNonGoogleIDs 验证 gemini / custom / 非法 ID 严禁保存快照、添加或切号。
func TestAgyVaultRejectsNonGoogleIDs(t *testing.T) {
	idValid := testAgyID("google@example.invalid")
	for _, nonGoogle := range []string{"gemini", "custom", "", "not-a-64-hex-id"} {
		backend := &fakeAgyCredBackend{current: makeFakeSnap("blob-x", `{}`, "p-x")}
		v, _ := newTestVault(t, backend, func(context.Context, string) (string, error) {
			return nonGoogle, nil
		}, func(context.Context) error { return nil })
		if err := v.put(idValid, makeFakeSnap("blob-valid", `{}`, "p-v")); err != nil {
			t.Fatal(err)
		}

		if err := v.put(nonGoogle, makeFakeSnap("blob-x", `{}`, "p-x")); err == nil {
			t.Fatalf("不应允许写入非 Google ID %q", nonGoogle)
		}
		if _, _, err := v.saveSnapshot(t.Context(), t.TempDir(), nil); err == nil {
			t.Fatalf("saveSnapshot 不应接受 %q", nonGoogle)
		}
		if _, err := v.addAccount(t.Context(), t.TempDir(), nil); err == nil {
			t.Fatalf("addAccount 不应接受当前模式 %q", nonGoogle)
		}
		if _, err := v.switchAccount(t.Context(), t.TempDir(), idValid, nil); err == nil {
			t.Fatalf("switchAccount 不应在当前模式 %q 下覆盖凭据", nonGoogle)
		}
		if _, err := v.switchAccount(t.Context(), t.TempDir(), nonGoogle, nil); err == nil {
			t.Fatalf("switchAccount 不应接受目标 %q", nonGoogle)
		}
		if backend.deleteCalls != 0 || backend.writeCalls != 0 {
			t.Fatalf("拒绝非 Google 模式 %q 时不应改写或删除本地凭据", nonGoogle)
		}
	}
}

// TestAgyVaultCorruptFileProtection 验证 agy-vault.dpapi 损坏或解密失败时保留原文件并禁止任何覆写。
func TestAgyVaultCorruptFileProtection(t *testing.T) {
	idA := testAgyID("corrupt@example.invalid")

	cases := []struct {
		name   string
		raw    []byte
		cipher func([]byte, bool) ([]byte, error)
	}{
		{
			name:   "DPAPI 解密失败",
			raw:    []byte("corrupt-dpapi-ciphertext-bytes"),
			cipher: projectCipher,
		},
		{
			name: "版本不兼容",
			raw:  []byte(`{"version":99,"snapshots":{}}`),
			cipher: func(b []byte, encrypt bool) ([]byte, error) {
				return bytes.Clone(b), nil
			},
		},
		{
			name: "包含非法快照记录",
			raw:  []byte(`{"version":1,"snapshots":{"gemini":{"blob":"YWJj"}}}`),
			cipher: func(b []byte, encrypt bool) ([]byte, error) {
				return bytes.Clone(b), nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			vaultFile := filepath.Join(dir, "agy-vault.dpapi")
			if err := os.WriteFile(vaultFile, tc.raw, 0600); err != nil {
				t.Fatal(err)
			}
			backend := &fakeAgyCredBackend{current: makeFakeSnap("blob-A", `{}`, "p-a")}
			var localBusy atomic.Bool
			v := &agyVault{
				file:      vaultFile,
				cipher:    tc.cipher,
				backend:   backend,
				statusFn:  func(context.Context, string) (string, error) { return idA, nil },
				loginFn:   func(context.Context) error { return nil },
				nowFn:     time.Now,
				busy:      &localBusy,
				snapshots: map[string]*agyCredSnapshot{},
			}
			if err := v.load(); err == nil || v.errText() == "" {
				t.Fatal("预期损坏的 vault 加载失败并记录错误")
			}
			if _, _, err := v.saveSnapshot(t.Context(), dir, nil); err == nil {
				t.Fatal("损坏状态下必须禁止 saveSnapshot")
			}
			if _, err := v.addAccount(t.Context(), dir, nil); err == nil {
				t.Fatal("损坏状态下必须禁止 addAccount")
			}
			if err := v.remove(idA); err == nil {
				t.Fatal("损坏状态下必须禁止 remove Google 快照")
			}
			after, err := os.ReadFile(vaultFile)
			if err != nil || !bytes.Equal(after, tc.raw) {
				t.Fatal("原损坏的 agy-vault.dpapi 文件内容被意外改写")
			}
		})
	}
}

// TestAgyCacheWhitelistSyncIsolation 验证仅同步两份白名单缓存（<=1MiB），严格零修改任何非白名单文件与目录。
func TestAgyCacheWhitelistSyncIsolation(t *testing.T) {
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		if got := unsafe.Sizeof(winCredential{}); got != 80 {
			t.Fatalf("64 位 winCredential 结构体大小应为 80 字节，实际 %d", got)
		}
	}

	// 空目录（尚无 cache 子目录）下读取与删除均应正常返回 nil。
	emptyCLI := filepath.Join(t.TempDir(), "antigravity-cli")
	if got, err := readAgyCacheFiles(emptyCLI); err != nil || len(got) != 0 {
		t.Fatalf("空目录读取白名单缓存异常: got=%v err=%v", got, err)
	}
	if err := deleteAgyCacheFiles(emptyCLI); err != nil {
		t.Fatalf("空目录删除白名单缓存异常: %v", err)
	}

	cliDir := filepath.Join(t.TempDir(), "antigravity-cli")
	cacheDir := filepath.Join(cliDir, "cache")
	convDir := filepath.Join(cliDir, "conversations")
	for _, d := range []string{cacheDir, convDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}

	untouched := map[string][]byte{
		filepath.Join(cliDir, "settings.json"):                []byte(`{"theme":"dark"}`),
		filepath.Join(cliDir, "conversation_summaries.db"):    []byte("sqlite-header-dummy"),
		filepath.Join(convDir, "session-001.json"):            []byte(`{"messages":[1,2,3]}`),
		filepath.Join(cacheDir, "conversation_metadata.json"): []byte(`{"meta":"keep"}`),
		filepath.Join(cliDir, "jetski_state.pbtxt"):           []byte("state: 1\n"),
		filepath.Join(cliDir, "installation_id"):              []byte("install-12345"),
	}
	for p, data := range untouched {
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "onboarding.json"), []byte(`{"done":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "default_project_id.txt"), []byte("proj-1"), 0600); err != nil {
		t.Fatal(err)
	}

	// 读取仅返回两份白名单缓存，不含 conversation_metadata.json。
	files, err := readAgyCacheFiles(cliDir)
	if err != nil {
		t.Fatalf("读取白名单缓存失败: %v", err)
	}
	if len(files) != 2 || string(files["onboarding.json"]) != `{"done":true}` || string(files["default_project_id.txt"]) != "proj-1" {
		t.Fatalf("白名单读取内容异常: %+v", files)
	}

	// 写入只含 onboarding.json 的目标快照：应替换 onboarding.json 并删除旧 default_project_id.txt。
	if err := writeAgyCacheFiles(cliDir, map[string][]byte{"onboarding.json": []byte(`{"done":false}`)}); err != nil {
		t.Fatalf("写入目标白名单缓存失败: %v", err)
	}
	gotOnboarding, err := os.ReadFile(filepath.Join(cacheDir, "onboarding.json"))
	if err != nil || string(gotOnboarding) != `{"done":false}` {
		t.Fatal("onboarding.json 未更新")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "default_project_id.txt")); !os.IsNotExist(err) {
		t.Fatal("目标快照缺失的旧白名单缓存未清理")
	}

	// 拒绝写入非白名单文件与超过 1MiB 的文件。
	if err := writeAgyCacheFiles(cliDir, map[string][]byte{"../settings.json": []byte("evil")}); err == nil {
		t.Fatal("不应允许写入非白名单缓存路径")
	}
	if err := writeAgyCacheFiles(cliDir, map[string][]byte{"onboarding.json": bytes.Repeat([]byte("a"), agyMaxCacheFileBytes+1)}); err == nil {
		t.Fatal("不应允许写入超过 1MiB 的缓存文件")
	}

	// 删除仅清理两份白名单缓存。
	if err := deleteAgyCacheFiles(cliDir); err != nil {
		t.Fatalf("清理白名单缓存失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "onboarding.json")); !os.IsNotExist(err) {
		t.Fatal("deleteAgyCacheFiles 未删除 onboarding.json")
	}

	// 逐一核对全部非白名单文件保持 100% 原样。
	for p, want := range untouched {
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("非白名单文件被意外改动: %s", p)
		}
	}
}

// TestAgyWorkspaceLoopCommands 端到端验证工作台命令（saveAgySnapshot/addAgyAccount/switchAgyAccount/saveAgyAccount/removeAgyAccount）与 Vault 错误透传。
func TestAgyWorkspaceLoopCommands(t *testing.T) {
	idA := testAgyID("loop-a@example.invalid")
	idB := testAgyID("loop-b@example.invalid")

	dir := t.TempDir()
	for _, key := range []string{"PATH", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, dir)
	}
	// 放一个空字节占位 agy.exe 仅用于通过 MissingCLI 路径查找，测试全程由 Mock 回调接管，绝不运行真实 agy.exe。
	if err := os.WriteFile(filepath.Join(dir, "agy.exe"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	originalSettings := currentSettings()
	defer storeSettings(originalSettings)
	settings := originalSettings
	settings.Agent.CLIPaths = nil
	storeSettings(settings)

	backend := &fakeAgyCredBackend{
		current: makeFakeSnap("loop-blob-A", `{"a":true}`, "proj-a"),
		cliDir:  filepath.Join(dir, ".gemini", "antigravity-cli"),
	}
	blobToID := map[string]string{
		"loop-blob-A": idA,
		"loop-blob-B": idB,
	}
	statusFn := func(context.Context, string) (string, error) {
		cur := backend.snapshot()
		if cur == nil {
			return "", errAgyLogin
		}
		if id, ok := blobToID[string(cur.Blob)]; ok {
			return id, nil
		}
		return "", errAgyLogin
	}
	var waitForCancel atomic.Bool
	loginStarted := make(chan struct{})
	loginFn := func(ctx context.Context) error {
		if waitForCancel.Load() {
			close(loginStarted)
			<-ctx.Done()
			return ctx.Err()
		}
		backend.set(makeFakeSnap("loop-blob-B", `{"b":true}`, "proj-b"))
		return nil
	}

	origFactory := newAgyVaultForLoop
	defer func() { newAgyVaultForLoop = origFactory }()
	var localBusy atomic.Bool
	now := int64(1761000000)
	newAgyVaultForLoop = func(file string) *agyVault {
		return &agyVault{
			file:      file,
			cipher:    projectCipher,
			backend:   backend,
			statusFn:  statusFn,
			loginFn:   loginFn,
			nowFn:     func() time.Time { now++; return time.Unix(now, 0) },
			busy:      &localBusy,
			snapshots: map[string]*agyCredSnapshot{},
		}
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
	if first.AgyVaultError != "" || slices.Contains(first.MissingCLI, "Antigravity") {
		t.Fatalf("初始工作台状态异常: vaultErr=%q missing=%v", first.AgyVaultError, first.MissingCLI)
	}

	// 1. saveAgySnapshot 自动保存当前号 A 并补建默认名 "Google 账号 1"。
	win.commands <- chatCommand{Action: "saveAgySnapshot", SendID: 1}
	saved := await(func(p workspacePacket) bool { return p.Changed == 1 })
	if saved.ChangeError != "" || saved.AgyCurrent != idA || len(saved.AgyAccounts) != 1 || saved.AgyAccounts[0].Label != "Google 账号 1" || !saved.AgyAccounts[0].HasSnapshot || saved.AgyAccounts[0].SnapshotAt <= 0 {
		t.Fatalf("saveAgySnapshot 回执异常: err=%q cur=%s accounts=%+v", saved.ChangeError, saved.AgyCurrent, saved.AgyAccounts)
	}

	// 2. addAgyAccount 自动添加并登录账号 B。
	win.commands <- chatCommand{Action: "addAgyAccount", SendID: 2, AgyAccount: agyAccount{Label: "工作号 B"}}
	added := await(func(p workspacePacket) bool { return p.CLISeq == 2 && p.CLIBusy == "" })
	if added.CLIMessage != "" || added.CLIAgent != "Antigravity" || added.AgyCurrent != idB || len(added.AgyAccounts) != 2 {
		t.Fatalf("addAgyAccount 回执异常: msg=%q agent=%q cur=%s accounts=%+v", added.CLIMessage, added.CLIAgent, added.AgyCurrent, added.AgyAccounts)
	}
	for _, acc := range added.AgyAccounts {
		if !acc.HasSnapshot || acc.SnapshotAt <= 0 {
			t.Fatalf("添加后双账号都应具有有效快照: %+v", added.AgyAccounts)
		}
	}

	// 3. saveAgyAccount 允许为非活跃账号 A 修改名称。
	win.commands <- chatCommand{Action: "saveAgyAccount", SendID: 3, AgyAccount: agyAccount{ID: idA, Label: "主力号 A"}}
	renamed := await(func(p workspacePacket) bool { return p.Changed == 3 })
	if renamed.ChangeError != "" || renamed.AgyAccounts[0].Label != "主力号 A" || !renamed.AgyAccounts[0].HasSnapshot {
		t.Fatalf("非活跃账号改名异常: err=%q accounts=%+v", renamed.ChangeError, renamed.AgyAccounts)
	}

	// 4. switchAgyAccount 一键静默切回账号 A。
	win.commands <- chatCommand{Action: "switchAgyAccount", SendID: 4, AgyAccount: agyAccount{ID: idA}}
	switched := await(func(p workspacePacket) bool { return p.CLISeq == 4 && p.CLIBusy == "" })
	if switched.CLIMessage != "" || switched.CLIAgent != "Antigravity" || switched.AgyCurrent != idA {
		t.Fatalf("switchAgyAccount 回执异常: msg=%q cur=%s", switched.CLIMessage, switched.AgyCurrent)
	}
	if string(backend.snapshot().Blob) != "loop-blob-A" {
		t.Fatal("切号后底层凭据未切回账号 A")
	}

	// 5. removeAgyAccount 同步删除账号 B 的设置与快照，不删除当前活跃账号 A 的系统凭据。
	win.commands <- chatCommand{Action: "removeAgyAccount", SendID: 5, AgyAccount: agyAccount{ID: idB}}
	removed := await(func(p workspacePacket) bool { return p.Changed == 5 })
	if removed.ChangeError != "" || len(removed.AgyAccounts) != 1 || removed.AgyAccounts[0].ID != idA {
		t.Fatalf("removeAgyAccount 回执异常: err=%q accounts=%+v", removed.ChangeError, removed.AgyAccounts)
	}
	if string(backend.snapshot().Blob) != "loop-blob-A" {
		t.Fatal("移除非活跃账号不应影响当前活跃登录")
	}
	// 再尝试切到已移除的 B 必须失败。
	win.commands <- chatCommand{Action: "switchAgyAccount", SendID: 6, AgyAccount: agyAccount{ID: idB}}
	missingSnap := await(func(p workspacePacket) bool { return p.CLISeq == 6 && p.CLIBusy == "" })
	if missingSnap.CLIMessage == "" {
		t.Fatal("已移除账号的快照未同步清理")
	}

	// 取消正在等待浏览器授权的请求，回执发出时原凭据必须已恢复。
	waitForCancel.Store(true)
	win.commands <- chatCommand{Action: "addAgyAccount", SendID: 70}
	await(func(p workspacePacket) bool { return p.CLISeq == 70 && p.CLIBusy == "addAgyAccount" })
	select {
	case <-loginStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("未进入浏览器授权等待")
	}
	win.commands <- chatCommand{Action: "cancelAgyLogin", SendID: 70}
	canceled := await(func(p workspacePacket) bool { return p.CLISeq == 70 && p.CLIBusy == "" })
	if !canceled.CLICanceled || canceled.CLIMessage != "" || canceled.AgyCurrent != idA || localBusy.Load() {
		t.Fatal("取消登录后未清除等待状态或错误切换了账号")
	}
	if snap := backend.snapshot(); snap == nil || string(snap.Blob) != "loop-blob-A" {
		t.Fatal("取消登录未恢复原凭据")
	}

	// 校验落盘 JSON 协议字段中没有旧 AgySwitcher，且包含派生 HasSnapshot/SnapshotAt。
	rawPacket, err := json.Marshal(removed)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawPacket, []byte(`"AgySwitcher"`)) {
		t.Fatal("workspacePacket 不应再包含已移除的 AgySwitcher 字段")
	}
	if !bytes.Contains(rawPacket, []byte(`"AgyVaultError"`)) || !bytes.Contains(rawPacket, []byte(`"HasSnapshot":true`)) {
		t.Fatalf("workspacePacket 缺少约定的契约字段: %s", string(rawPacket))
	}

	// 6. 验证损坏的 agy-vault.dpapi 在工作台启动时透传 AgyVaultError 且禁止覆写原文件。
	t.Run("损坏 Vault 透传 AgyVaultError 且禁止覆写", func(t *testing.T) {
		badDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(badDir, "agy.exe"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		badVaultPath := filepath.Join(badDir, "agy-vault.dpapi")
		corruptBytes := []byte("broken-dpapi-payload-must-stay-intact")
		if err := os.WriteFile(badVaultPath, corruptBytes, 0600); err != nil {
			t.Fatal(err)
		}
		badStore := &chatStore{file: filepath.Join(badDir, "history.json"), jobs: agentSessions{}}
		badWin := &workbenchWindow{make(chan chatCommand, 4), make(chan workspacePacket, 4), make(chan struct{})}
		badUpdates := make(chan workspaceState, 1)
		badUpdates <- workspaceState{Activate: true}
		badDone := make(chan struct{})
		go func() {
			defer close(badDone)
			runWorkspaceLoop(badStore, nil, badUpdates, func() (*workbenchWindow, error) { return badWin, nil }, nil)
		}()
		defer func() {
			close(badUpdates)
			select {
			case <-badDone:
			case <-time.After(4 * time.Second):
				t.Error("工作台循环未正常退出")
			}
		}()
		awaitBad := func(ready func(workspacePacket) bool) workspacePacket {
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			for {
				select {
				case p := <-badWin.packets:
					if ready(p) {
						return p
					}
				case <-timer.C:
					t.Fatal("等待损坏 Vault 快照超时")
				}
			}
		}
		initPkt := awaitBad(func(p workspacePacket) bool { return p.InstanceReady })
		if initPkt.AgyVaultError == "" {
			t.Fatal("损坏的 agy-vault.dpapi 未向前端透传 AgyVaultError")
		}
		badWin.commands <- chatCommand{Action: "saveAgySnapshot", SendID: 11}
		rejSave := awaitBad(func(p workspacePacket) bool { return p.Changed == 11 })
		if rejSave.ChangeError == "" {
			t.Fatal("损坏 Vault 下不应允许 saveAgySnapshot")
		}
		after, err := os.ReadFile(badVaultPath)
		if err != nil || !bytes.Equal(after, corruptBytes) {
			t.Fatal("损坏的 agy-vault.dpapi 被覆写")
		}
	})
}
