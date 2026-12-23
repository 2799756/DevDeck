package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const agyVaultVersion = 1

var errAgyOpBusy = errors.New("请先结束 Antigravity 正在进行的任务和账号操作")

// agyCredSnapshot 保存单个 Antigravity Google OAuth 账号的不透明系统凭据与白名单缓存快照。
// Blob 始终作为不透明字节存储，绝不解析、记录日志或暴露给前端与错误消息。
type agyCredSnapshot struct {
	TargetName     string            `json:"targetName"`
	Type           uint32            `json:"type"`
	Persist        uint32            `json:"persist"`
	UserName       string            `json:"userName,omitempty"`
	Comment        string            `json:"comment,omitempty"`
	Blob           []byte            `json:"blob"`
	CacheFiles     map[string][]byte `json:"cacheFiles,omitempty"`
	CapturedAtUnix int64             `json:"capturedAtUnix"`
}

// clone 返回凭据快照的深拷贝，避免并发读写共享底层字节切片。
func (s *agyCredSnapshot) clone() *agyCredSnapshot {
	if s == nil {
		return nil
	}
	cp := *s
	cp.Blob = bytes.Clone(s.Blob)
	if len(s.CacheFiles) > 0 {
		cp.CacheFiles = make(map[string][]byte, len(s.CacheFiles))
		for k, v := range s.CacheFiles {
			cp.CacheFiles[k] = bytes.Clone(v)
		}
	} else {
		cp.CacheFiles = nil
	}
	return &cp
}

// normalize 补齐标准凭据元信息与快照采集时间。
func (s *agyCredSnapshot) normalize(capturedAt int64) {
	if s == nil {
		return
	}
	s.TargetName = agyCredTargetName
	s.Type = agyCredTypeGeneric
	if s.Persist == 0 {
		s.Persist = agyCredPersistLocalMachine
	}
	if capturedAt > 0 {
		s.CapturedAtUnix = capturedAt
	}
}

// valid 校验凭据快照的结构合法性与白名单缓存边界，不解析不透明 Blob 内容。
func (s *agyCredSnapshot) valid() bool {
	if s == nil || len(s.Blob) == 0 || len(s.Blob) > agyMaxCredBlobBytes {
		return false
	}
	if s.TargetName != "" && s.TargetName != agyCredTargetName {
		return false
	}
	if s.Type != 0 && s.Type != agyCredTypeGeneric {
		return false
	}
	if s.Persist != 0 && s.Persist != agyCredPersistSession && s.Persist != agyCredPersistLocalMachine && s.Persist != agyCredPersistEnterprise {
		return false
	}
	for name, data := range s.CacheFiles {
		if !slices.Contains(agyWhitelistCacheFiles, name) || len(data) > agyMaxCacheFileBytes {
			return false
		}
	}
	return true
}

// agyCredBackend 抽象本机 Antigravity 凭据与白名单缓存读写，便于单测隔离真实系统凭据。
type agyCredBackend interface {
	Read() (*agyCredSnapshot, error)
	Write(*agyCredSnapshot) error
	Delete() error
}

// agyVaultFile 是 DPAPI 加密落盘到 agy-vault.dpapi 的凭据快照集合。
type agyVaultFile struct {
	Version   int                         `json:"version"`
	Snapshots map[string]*agyCredSnapshot `json:"snapshots"`
}

// agyAddResult 记录添加新账号过程中备份的原账号与新登录账号标识。
type agyAddResult struct {
	PrevID   string
	NewID    string
	Canceled bool
}

// agySwitchResult 记录一键切号过程中保护性刷新的原账号与切入目标账号标识。
type agySwitchResult struct {
	PrevID   string
	TargetID string
}

// agyVault 管理 agy-vault.dpapi 加密快照库以及保存、添加、静默切号与回滚逻辑。
type agyVault struct {
	mu        sync.Mutex
	file      string
	cipher    func([]byte, bool) ([]byte, error)
	backend   agyCredBackend
	statusFn  func(context.Context, string) (string, error)
	loginFn   func(context.Context) error
	nowFn     func() time.Time
	busy      *atomic.Bool
	holding   atomic.Bool
	snapshots map[string]*agyCredSnapshot
	loadErr   string
}

// newAgyVault 创建默认使用 DPAPI 与 Windows 凭据管理器的 Antigravity 快照库。
func newAgyVault(file string) *agyVault {
	return &agyVault{
		file:      file,
		cipher:    projectCipher,
		backend:   newWinAgyCredBackend(),
		statusFn:  currentAgyAccount,
		loginFn:   runAgyLogin,
		nowFn:     time.Now,
		busy:      &agyAccountBusy,
		snapshots: map[string]*agyCredSnapshot{},
	}
}

// load 读取并解密 agy-vault.dpapi；读取或解密失败时保留原文件并锁定写入。
func (v *agyVault) load() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.snapshots = map[string]*agyCredSnapshot{}
	v.loadErr = ""
	if v.file == "" {
		return nil
	}
	raw, err := os.ReadFile(v.file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		v.loadErr = "无法读取 Antigravity 凭据快照库，原文件已保留，已禁止覆盖"
		return fmt.Errorf("%s：%w", v.loadErr, err)
	}
	if len(raw) == 0 || len(raw) > 32<<20 {
		v.loadErr = "Antigravity 凭据快照库已损坏，原文件已保留，已禁止覆盖"
		return errors.New(v.loadErr)
	}
	plain, err := v.cipher(raw, false)
	if err != nil {
		v.loadErr = "无法解密 Antigravity 凭据快照库，请检查当前 Windows 用户。原文件已保留，已禁止覆盖"
		return fmt.Errorf("%s：%w", v.loadErr, err)
	}
	var data agyVaultFile
	if err := json.Unmarshal(plain, &data); err != nil || data.Version != agyVaultVersion {
		v.loadErr = "Antigravity 凭据快照库数据损坏或版本不受支持，原文件已保留，已禁止覆盖"
		if err != nil {
			return fmt.Errorf("%s：%w", v.loadErr, err)
		}
		return errors.New(v.loadErr)
	}
	if len(data.Snapshots) > 64 {
		v.loadErr = "Antigravity 凭据快照数量超出上限，原文件已保留，已禁止覆盖"
		return errors.New(v.loadErr)
	}
	for id, snap := range data.Snapshots {
		if !isAgyGoogleID(id) || !snap.valid() {
			v.loadErr = "Antigravity 凭据快照记录无效，原文件已保留，已禁止覆盖"
			return errors.New(v.loadErr)
		}
		v.snapshots[id] = snap.clone()
	}
	return nil
}

// errText 返回当前快照库的加载保护错误（为空表示可正常读写）。
func (v *agyVault) errText() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.loadErr
}

// hasSnapshot 判断指定 Google OAuth 账号在 Vault 中是否存在有效快照。
func (v *agyVault) hasSnapshot(id string) bool {
	ok, _ := v.snapshotMeta(id)
	return ok
}

// snapshotMeta 返回指定账号是否存在有效快照及其最近采集时间戳（Unix 秒）。
func (v *agyVault) snapshotMeta(id string) (bool, int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.loadErr != "" {
		return false, 0
	}
	snap, ok := v.snapshots[id]
	if !ok || !snap.valid() {
		return false, 0
	}
	return true, snap.CapturedAtUnix
}

// get 读取指定账号的快照深拷贝。
func (v *agyVault) get(id string) (*agyCredSnapshot, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.loadErr != "" {
		return nil, false
	}
	snap, ok := v.snapshots[id]
	if !ok || !snap.valid() {
		return nil, false
	}
	return snap.clone(), true
}

// saveLocked 将内存快照集合加密后原子落盘，损坏状态下严格禁止覆写原文件。
func (v *agyVault) saveLocked() error {
	if v.loadErr != "" {
		return errors.New(v.loadErr)
	}
	if v.file == "" {
		return fmt.Errorf("未配置 Antigravity 凭据快照存储路径")
	}
	payload := agyVaultFile{
		Version:   agyVaultVersion,
		Snapshots: v.snapshots,
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("编码 Antigravity 凭据快照失败：%w", err)
	}
	encrypted, err := v.cipher(plain, true)
	if err != nil {
		return fmt.Errorf("加密 Antigravity 凭据快照失败：%w", err)
	}
	if err := atomicWrite(v.file, encrypted); err != nil {
		return fmt.Errorf("保存 Antigravity 凭据快照失败：%w", err)
	}
	return nil
}

// put 写入或刷新单个 Google OAuth 账号快照并原子落盘，失败时回滚内存状态。
func (v *agyVault) put(id string, snap *agyCredSnapshot) error {
	if !isAgyGoogleID(id) {
		return fmt.Errorf("仅支持保存 Google OAuth 登录账号快照，Gemini API 与自定义提供方无需保存")
	}
	if !snap.valid() {
		return fmt.Errorf("Antigravity 凭据快照无效")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.loadErr != "" {
		return errors.New(v.loadErr)
	}
	if v.snapshots == nil {
		v.snapshots = map[string]*agyCredSnapshot{}
	}
	prev, existed := v.snapshots[id]
	if !existed && len(v.snapshots) >= 64 {
		return fmt.Errorf("最多保存 64 组账号快照")
	}
	v.snapshots[id] = snap.clone()
	if err := v.saveLocked(); err != nil {
		if existed {
			v.snapshots[id] = prev
		} else {
			delete(v.snapshots, id)
		}
		return err
	}
	return nil
}

// remove 从 Vault 中移除指定账号快照并落盘，不删除系统当前活跃登录。
func (v *agyVault) remove(id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.loadErr != "" {
		if isAgyGoogleID(id) {
			return errors.New(v.loadErr)
		}
		return nil
	}
	prev, existed := v.snapshots[id]
	if !existed {
		return nil
	}
	delete(v.snapshots, id)
	if err := v.saveLocked(); err != nil {
		v.snapshots[id] = prev
		return err
	}
	return nil
}

// acquireOp 检查 Antigravity 运行/排队任务与账号互斥锁，成功时返回幂等释放函数。
func (v *agyVault) acquireOp(isAgyBusy func() bool) (func(), error) {
	if isAgyBusy != nil && isAgyBusy() {
		return nil, errAgyOpBusy
	}
	lock := v.busy
	if lock == nil {
		lock = &agyAccountBusy
	}
	if !lock.CompareAndSwap(false, true) {
		return nil, errAgyOpBusy
	}
	drainAgents("Antigravity", "")
	v.holding.Store(true)
	var once sync.Once
	return func() {
		once.Do(func() {
			v.holding.Store(false)
			lock.Store(false)
		})
	}, nil
}

// releaseIfHeld 在工作台循环退出时兜底释放本 Vault 持有的账号互斥锁。
func (v *agyVault) releaseIfHeld() {
	if v.holding.CompareAndSwap(true, false) {
		lock := v.busy
		if lock == nil {
			lock = &agyAccountBusy
		}
		lock.Store(false)
	}
}

// currentAccount 查询当前本机 Antigravity 登录身份指纹。
func (v *agyVault) currentAccount(ctx context.Context, dir string) (string, error) {
	return v.statusFn(ctx, dir)
}

// saveSnapshot 带并发门禁保存当前活跃 Google OAuth 账号快照。
func (v *agyVault) saveSnapshot(ctx context.Context, dir string, isAgyBusy func() bool) (string, *agyCredSnapshot, error) {
	release, err := v.acquireOp(isAgyBusy)
	if err != nil {
		return "", nil, err
	}
	defer release()
	return v.saveSnapshotOp(ctx, dir)
}

// saveSnapshotOp 在已持有账号互斥锁的前提下采集并落盘当前活跃 Google OAuth 账号快照。
func (v *agyVault) saveSnapshotOp(ctx context.Context, dir string) (string, *agyCredSnapshot, error) {
	if msg := v.errText(); msg != "" {
		return "", nil, errors.New(msg)
	}
	id, err := v.statusFn(ctx, dir)
	if err != nil {
		if errors.Is(err, errAgyLogin) {
			return "", nil, fmt.Errorf("请先登录 Antigravity Google 账号")
		}
		return "", nil, err
	}
	if !isAgyGoogleID(id) {
		return "", nil, fmt.Errorf("仅支持保存 Google OAuth 登录账号快照，Gemini API 与自定义提供方无需保存")
	}
	snap, err := v.backend.Read()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, fmt.Errorf("未读取到本机 Antigravity 登录凭据，请重新登录后再试")
		}
		return "", nil, fmt.Errorf("读取 Antigravity 系统凭据失败：%w", err)
	}
	snap.normalize(v.nowFn().Unix())
	if !snap.valid() {
		return "", nil, fmt.Errorf("Antigravity 系统凭据内容无效，请重新登录后再试")
	}
	if err := v.put(id, snap); err != nil {
		return "", nil, err
	}
	return id, snap.clone(), nil
}

// addAccount 带并发门禁添加并登录新的 Antigravity Google OAuth 账号。
func (v *agyVault) addAccount(ctx context.Context, dir string, isAgyBusy func() bool) (agyAddResult, error) {
	release, err := v.acquireOp(isAgyBusy)
	if err != nil {
		return agyAddResult{}, err
	}
	defer release()
	return v.addAccountOp(ctx, dir)
}

// addAccountOp 在已持有账号互斥锁的前提下备份当前号、清本地槽位、运行登录并在失败时无损回滚。
func (v *agyVault) addAccountOp(ctx context.Context, dir string) (agyAddResult, error) {
	if msg := v.errText(); msg != "" {
		return agyAddResult{}, errors.New(msg)
	}
	var prevID string
	var prevSnap *agyCredSnapshot

	liveID, statusErr := v.statusFn(ctx, dir)
	if ctx.Err() == context.Canceled {
		return agyAddResult{Canceled: true}, context.Canceled
	}
	switch {
	case statusErr == nil && isAgyGoogleID(liveID):
		snap, err := v.backend.Read()
		if err != nil {
			return agyAddResult{}, fmt.Errorf("备份当前 Antigravity 账号凭据失败，已中止添加：%w", err)
		}
		snap.normalize(v.nowFn().Unix())
		if !snap.valid() {
			return agyAddResult{}, fmt.Errorf("当前 Antigravity 账号凭据无效，已中止添加")
		}
		if err := v.put(liveID, snap); err != nil {
			return agyAddResult{}, fmt.Errorf("保存当前 Antigravity 账号快照失败，已中止添加：%w", err)
		}
		prevID = liveID
		prevSnap = snap.clone()
	case statusErr == nil && (liveID == "gemini" || liveID == "custom"):
		return agyAddResult{}, fmt.Errorf("当前已配置 Gemini API 或自定义提供方，请先切换回 Google 登录模式后再添加账号")
	case errors.Is(statusErr, errAgyLogin):
		// 当前未登录，可直接清理残留并启动新登录。
	default:
		return agyAddResult{}, fmt.Errorf("无法确认当前 Antigravity 登录状态，已中止添加：%w", statusErr)
	}

	// 只有成功还原原凭据或清理空槽位后，才将取消标记为已完成。
	rollback := func(reason string) (agyAddResult, error) {
		canceled := ctx.Err() == context.Canceled
		if canceled {
			reason = "已取消添加 Antigravity 账号"
		}
		if prevSnap != nil {
			if rbErr := v.backend.Write(prevSnap.clone()); rbErr != nil {
				return agyAddResult{PrevID: prevID}, fmt.Errorf("%s，且恢复原账号失败，请重新登录：%w", reason, rbErr)
			}
			return agyAddResult{PrevID: prevID, Canceled: canceled}, errors.New(reason + "，已恢复原账号")
		}
		if err := v.backend.Delete(); err != nil {
			return agyAddResult{}, fmt.Errorf("%s，清理登录凭据失败：%w", reason, err)
		}
		return agyAddResult{Canceled: canceled}, errors.New(reason)
	}

	// 绝不调用 agy logout，仅删除本地凭据槽位与两份白名单缓存，保护已保存快照的 refresh token。
	if err := v.backend.Delete(); err != nil {
		if prevSnap != nil {
			_ = v.backend.Write(prevSnap.clone())
		}
		return agyAddResult{PrevID: prevID}, fmt.Errorf("清理本地 Antigravity 登录槽位失败：%w", err)
	}

	if err := v.loginFn(ctx); err != nil || ctx.Err() != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return rollback("Antigravity 登录超时")
		}
		if errors.Is(err, context.Canceled) {
			return rollback("已取消添加 Antigravity 账号")
		}
		return rollback("Antigravity 登录未完成")
	}

	newID, err := v.statusFn(ctx, dir)
	if err != nil || !isAgyGoogleID(newID) {
		return rollback("未能确认新登录的 Antigravity Google 账号")
	}
	newSnap, err := v.backend.Read()
	if err != nil {
		return rollback("读取新账号系统凭据失败")
	}
	newSnap.normalize(v.nowFn().Unix())
	if !newSnap.valid() {
		return rollback("新账号系统凭据内容无效")
	}
	if ctx.Err() != nil {
		return rollback("Antigravity 登录未完成")
	}
	if err := v.put(newID, newSnap); err != nil {
		return rollback("保存新账号凭据快照失败")
	}
	return agyAddResult{PrevID: prevID, NewID: newID}, nil
}

// switchAccount 带并发门禁执行一键静默切号，含保鲜当前号、写目标快照、验真与秒级回滚。
func (v *agyVault) switchAccount(ctx context.Context, dir, targetID string, isAgyBusy func() bool) (agySwitchResult, error) {
	release, err := v.acquireOp(isAgyBusy)
	if err != nil {
		return agySwitchResult{}, err
	}
	defer release()
	return v.switchAccountOp(ctx, dir, targetID)
}

// switchAccountOp 在已持有账号互斥锁的前提下静默切换至目标账号快照，失败时自动回滚原账号。
func (v *agyVault) switchAccountOp(ctx context.Context, dir, targetID string) (agySwitchResult, error) {
	if msg := v.errText(); msg != "" {
		return agySwitchResult{}, errors.New(msg)
	}
	if !isAgyGoogleID(targetID) {
		return agySwitchResult{}, fmt.Errorf("仅支持切换已保存的 Google OAuth 账号快照")
	}
	targetSnap, ok := v.get(targetID)
	if !ok {
		return agySwitchResult{}, fmt.Errorf("未找到该账号的有效凭据快照，请重新登录并保存")
	}

	var prevID string
	var prevSnap *agyCredSnapshot

	liveID, statusErr := v.statusFn(ctx, dir)
	switch {
	case statusErr == nil && isAgyGoogleID(liveID):
		snap, readErr := v.backend.Read()
		if readErr == nil {
			snap.normalize(v.nowFn().Unix())
			if snap.valid() {
				if err := v.put(liveID, snap); err != nil {
					return agySwitchResult{}, fmt.Errorf("保存当前账号最新凭据失败，已中止切号：%w", err)
				}
				prevID = liveID
				prevSnap = snap.clone()
				if liveID == targetID {
					return agySwitchResult{PrevID: prevID, TargetID: targetID}, nil
				}
			} else if liveID != targetID {
				return agySwitchResult{}, fmt.Errorf("当前 Antigravity 账号凭据无效，已中止切号")
			}
		} else if liveID != targetID {
			return agySwitchResult{}, fmt.Errorf("读取当前 Antigravity 账号凭据失败，已中止切号：%w", readErr)
		}
	case statusErr == nil && (liveID == "gemini" || liveID == "custom"):
		return agySwitchResult{}, fmt.Errorf("当前已配置 Gemini API 或自定义提供方，无法切换 Google OAuth 快照")
	case errors.Is(statusErr, errAgyLogin):
		// 当前处于未登录态，直接按目标快照恢复登录。
	default:
		return agySwitchResult{}, fmt.Errorf("无法确认当前 Antigravity 登录状态，已中止切号：%w", statusErr)
	}

	rollback := func(reason string) (agySwitchResult, error) {
		if prevSnap != nil {
			if rbErr := v.backend.Write(prevSnap.clone()); rbErr != nil {
				return agySwitchResult{PrevID: prevID}, fmt.Errorf("%s，且自动回滚原账号失败，请重新登录：%w", reason, rbErr)
			}
			return agySwitchResult{PrevID: prevID}, errors.New(reason + "，已自动回滚至原账号")
		}
		_ = v.backend.Delete()
		return agySwitchResult{}, errors.New(reason)
	}

	if err := v.backend.Write(targetSnap.clone()); err != nil {
		return rollback("写入目标账号凭据失败，请重新登录该账号")
	}

	verifiedID, verifyErr := v.statusFn(ctx, dir)
	if verifyErr != nil {
		if errors.Is(verifyErr, errAgyLogin) {
			return rollback("目标账号快照已失效，请重新登录该账号")
		}
		return rollback("切号后校验登录状态失败，请重试或重新登录该账号")
	}
	if verifiedID != targetID {
		return rollback("切号后账号校验不匹配，请重新登录该账号")
	}
	return agySwitchResult{PrevID: prevID, TargetID: targetID}, nil
}
