package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const (
	remoteCookieName         = "__Host-orvix-remote"
	remoteInviteTTL          = 2 * time.Minute
	remoteSessionIdleTTL     = 7 * 24 * time.Hour
	remoteSessionMaxTTL      = 30 * 24 * time.Hour
	maxPairAttemptsPerMin    = 10
	maxCommandAttemptsPerMin = 30
	maxPairedDevices         = 8
)

type persistedDevice struct {
	ID         string    `json:"id"`
	TokenHash  string    `json:"tokenHash"`
	CSRF       string    `json:"csrf"`
	ProjectID  string    `json:"projectId"`
	ProjectDir string    `json:"projectDir"`
	CanWrite   bool      `json:"canWrite"`
	PairedAt   time.Time `json:"pairedAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	IdleUntil  time.Time `json:"idleUntil"`
	MaxUntil   time.Time `json:"maxUntil"`
}

type persistedAuthFile struct {
	Version int               `json:"version"`
	Devices []persistedDevice `json:"devices"`
}

type activeDevice struct {
	rec       persistedDevice
	tokenHash [32]byte
	ctx       context.Context
	cancel    context.CancelFunc
	cmdReset  time.Time
	cmdCount  int
}

type pendingPair struct {
	inviteHash [32]byte
	tokenHash  [32]byte
	code       string
	canWrite   bool
	until      time.Time
}

type deviceSummary struct {
	ID         string    `json:"id"`
	CanWrite   bool      `json:"canWrite"`
	PairedAt   time.Time `json:"pairedAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

type authStatus struct {
	Paired      bool            `json:"paired"`
	DeviceCount int             `json:"deviceCount"`
	Devices     []deviceSummary `json:"devices"`
	PendingCode string          `json:"pendingCode"`
	PendingTill *time.Time      `json:"pendingUntil,omitempty"`
}

type authenticatedDevice struct {
	ID       string
	CSRF     string
	CanWrite bool
	Ctx      context.Context
}

type authManager struct {
	mu             sync.Mutex
	filePath       string
	projectID      string
	projectDir     string
	serverCanWrite bool
	now            func() time.Time
	closed         bool

	devices map[string]*activeDevice
	pending *pendingPair

	pairReset    time.Time
	pairAttempts int
}

func newAuthManager(dataDir, projectID, projectDir string, serverCanWrite bool) (*authManager, error) {
	m := &authManager{
		filePath:       filepath.Join(dataDir, "devices.json"),
		projectID:      projectID,
		projectDir:     projectDir,
		serverCanWrite: serverCanWrite,
		now:            time.Now,
		devices:        make(map[string]*activeDevice),
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	return m, nil
}

func randomOpaqueToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成安全随机数失败：%w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func randomDeviceID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成设备标识失败：%w", err)
	}
	return "dev_" + hex.EncodeToString(b[:]), nil
}

func randomPairCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", fmt.Errorf("生成配对校验码失败：%w", err)
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func matchesSHA256(value string, expected [32]byte) bool {
	if value == "" {
		return false
	}
	got := sha256.Sum256([]byte(value))
	return subtle.ConstantTimeCompare(got[:], expected[:]) == 1
}

func (m *authManager) load() error {
	var disk persistedAuthFile
	ok, err := readPrivateJSON(m.filePath, &disk)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	now := m.now()
	dirty := false
	for _, rec := range disk.Devices {
		if rec.ID == "" || rec.CSRF == "" || rec.ProjectID != m.projectID || rec.ProjectDir != m.projectDir {
			dirty = true
			continue
		}
		rawHash, err := hex.DecodeString(rec.TokenHash)
		if err != nil || len(rawHash) != 32 {
			dirty = true
			continue
		}
		if !now.Before(rec.IdleUntil) || !now.Before(rec.MaxUntil) {
			dirty = true
			continue
		}
		var hashArr [32]byte
		copy(hashArr[:], rawHash)
		deadline := rec.IdleUntil
		if rec.MaxUntil.Before(deadline) {
			deadline = rec.MaxUntil
		}
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		m.devices[rec.ID] = &activeDevice{
			rec:       rec,
			tokenHash: hashArr,
			ctx:       ctx,
			cancel:    cancel,
		}
	}
	if dirty {
		return m.saveLocked()
	}
	return nil
}

func (m *authManager) saveLocked() error {
	out := persistedAuthFile{
		Version: 1,
		Devices: make([]persistedDevice, 0, len(m.devices)),
	}
	for _, d := range m.devices {
		out.Devices = append(out.Devices, d.rec)
	}
	slices.SortFunc(out.Devices, func(a, b persistedDevice) int {
		if a.PairedAt.Before(b.PairedAt) {
			return -1
		}
		if a.PairedAt.After(b.PairedAt) {
			return 1
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writePrivateFileAtomic(m.filePath, raw)
}

func (m *authManager) expireLocked(now time.Time) bool {
	changed := false
	if m.pending != nil && !now.Before(m.pending.until) {
		m.pending = nil
	}
	for id, d := range m.devices {
		if !now.Before(d.rec.IdleUntil) || !now.Before(d.rec.MaxUntil) {
			if d.cancel != nil {
				d.cancel()
			}
			delete(m.devices, id)
			changed = true
		}
	}
	return changed
}

// CreateInvite creates a 2-minute one-time pairing invitation (replacing any unconfirmed pending invite).
func (m *authManager) CreateInvite(canWrite bool) (invite string, expiresAt time.Time, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", time.Time{}, errors.New("服务正在停止")
	}
	now := m.now()
	if m.expireLocked(now) {
		_ = m.saveLocked()
	}
	if len(m.devices) >= maxPairedDevices {
		return "", time.Time{}, errors.New("已配对设备数达到上限，请先撤销旧设备")
	}
	token, err := randomOpaqueToken()
	if err != nil {
		return "", time.Time{}, err
	}
	expiresAt = now.Add(remoteInviteTTL)
	m.pending = &pendingPair{
		inviteHash: sha256.Sum256([]byte(token)),
		canWrite:   canWrite && m.serverCanWrite,
		until:      expiresAt,
	}
	return token, expiresAt, nil
}

// ExchangeInvite consumes the one-time invite, returning a 6-digit verification code and opaque cookie token.
// Access remains unauthorized until the host operator confirms the code locally.
func (m *authManager) ExchangeInvite(invite string) (code, cookieToken string, statusCode int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if m.expireLocked(now) {
		_ = m.saveLocked()
	}
	if !now.Before(m.pairReset) {
		m.pairReset = now.Add(time.Minute)
		m.pairAttempts = 0
	}
	m.pairAttempts++
	if m.pairAttempts > maxPairAttemptsPerMin {
		return "", "", 429
	}
	if m.closed || m.pending == nil || m.pending.code != "" || !matchesSHA256(invite, m.pending.inviteHash) {
		return "", "", 401
	}
	pairCode, err := randomPairCode()
	if err != nil {
		return "", "", 500
	}
	token, err := randomOpaqueToken()
	if err != nil {
		return "", "", 500
	}
	// Invalidate invite immediately so it cannot be exchanged a second time.
	m.pending.inviteHash = [32]byte{}
	m.pending.tokenHash = sha256.Sum256([]byte(token))
	m.pending.code = pairCode
	return pairCode, token, 200
}

// Approve confirms a pending pairing using the 6-digit code shown on both mobile and host terminal.
func (m *authManager) Approve(code string) (deviceSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return deviceSummary{}, errors.New("服务正在停止")
	}
	now := m.now()
	if m.expireLocked(now) {
		_ = m.saveLocked()
	}
	if m.pending == nil || m.pending.code == "" || subtle.ConstantTimeCompare([]byte(m.pending.code), []byte(code)) != 1 {
		return deviceSummary{}, errors.New("配对校验码无效或已过期")
	}
	if len(m.devices) >= maxPairedDevices {
		m.pending = nil
		return deviceSummary{}, errors.New("已配对设备数达到上限")
	}
	devID, err := randomDeviceID()
	if err != nil {
		return deviceSummary{}, err
	}
	csrf, err := randomOpaqueToken()
	if err != nil {
		return deviceSummary{}, err
	}
	idleUntil := now.Add(remoteSessionIdleTTL)
	maxUntil := now.Add(remoteSessionMaxTTL)
	rec := persistedDevice{
		ID:         devID,
		TokenHash:  hex.EncodeToString(m.pending.tokenHash[:]),
		CSRF:       csrf,
		ProjectID:  m.projectID,
		ProjectDir: m.projectDir,
		CanWrite:   m.pending.canWrite && m.serverCanWrite,
		PairedAt:   now.UTC(),
		LastSeenAt: now.UTC(),
		IdleUntil:  idleUntil.UTC(),
		MaxUntil:   maxUntil.UTC(),
	}
	ctx, cancel := context.WithDeadline(context.Background(), idleUntil)
	m.devices[devID] = &activeDevice{
		rec:       rec,
		tokenHash: m.pending.tokenHash,
		ctx:       ctx,
		cancel:    cancel,
	}
	m.pending = nil
	if err := m.saveLocked(); err != nil {
		cancel()
		delete(m.devices, devID)
		return deviceSummary{}, fmt.Errorf("保存设备授权失败：%w", err)
	}
	return m.summaryFor(rec), nil
}

func (m *authManager) summaryFor(rec persistedDevice) deviceSummary {
	exp := rec.IdleUntil
	if rec.MaxUntil.Before(exp) {
		exp = rec.MaxUntil
	}
	return deviceSummary{
		ID:         rec.ID,
		CanWrite:   rec.CanWrite && m.serverCanWrite,
		PairedAt:   rec.PairedAt,
		LastSeenAt: rec.LastSeenAt,
		ExpiresAt:  exp,
	}
}

// Authenticate verifies a device cookie in constant time across active devices.
func (m *authManager) Authenticate(cookieValue string) (authenticatedDevice, bool) {
	if cookieValue == "" {
		return authenticatedDevice{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return authenticatedDevice{}, false
	}
	now := m.now()
	if m.expireLocked(now) {
		_ = m.saveLocked()
	}
	got := sha256.Sum256([]byte(cookieValue))
	var matched *activeDevice
	for _, d := range m.devices {
		if subtle.ConstantTimeCompare(got[:], d.tokenHash[:]) == 1 {
			matched = d
		}
	}
	if matched == nil {
		return authenticatedDevice{}, false
	}
	// Refresh idle deadline lazily (at most once per hour to avoid disk churn).
	if now.Sub(matched.rec.LastSeenAt) >= time.Hour {
		newIdle := now.Add(remoteSessionIdleTTL)
		if newIdle.After(matched.rec.MaxUntil) {
			newIdle = matched.rec.MaxUntil
		}
		matched.rec.LastSeenAt = now.UTC()
		matched.rec.IdleUntil = newIdle.UTC()
		// 让旧流重新认证，新连接采用续期后的截止时间。
		matched.cancel()
		matched.ctx, matched.cancel = context.WithDeadline(context.Background(), newIdle)
		_ = m.saveLocked()
	}
	return authenticatedDevice{
		ID:       matched.rec.ID,
		CSRF:     matched.rec.CSRF,
		CanWrite: matched.rec.CanWrite && m.serverCanWrite,
		Ctx:      matched.ctx,
	}, true
}

func (m *authManager) AllowCommand(deviceID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.devices[deviceID]
	if !ok {
		return false
	}
	now := m.now()
	if !now.Before(d.cmdReset) {
		d.cmdReset = now.Add(time.Minute)
		d.cmdCount = 0
	}
	d.cmdCount++
	return d.cmdCount <= maxCommandAttemptsPerMin
}

func (m *authManager) VerifyCSRF(expected, provided string) bool {
	if expected == "" || provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}

// Revoke removes a single device by ID, or revokes all devices and any pending pairing when id is "" or "all".
func (m *authManager) Revoke(deviceID string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	revoked := 0
	if deviceID == "" || deviceID == "all" {
		if m.pending != nil {
			m.pending = nil
		}
		for id, d := range m.devices {
			if d.cancel != nil {
				d.cancel()
			}
			delete(m.devices, id)
			revoked++
		}
	} else if deviceID == "pending" {
		if m.pending != nil {
			m.pending = nil
			revoked = 1
		}
	} else {
		d, ok := m.devices[deviceID]
		if !ok {
			return 0, fmt.Errorf("设备不存在：%s", deviceID)
		}
		if d.cancel != nil {
			d.cancel()
		}
		delete(m.devices, deviceID)
		revoked = 1
	}
	if err := m.saveLocked(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return revoked, err
	}
	return revoked, nil
}

// Close cancels all in-memory contexts and drops pending pairing without deleting persisted devices.
func (m *authManager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.pending = nil
	for _, d := range m.devices {
		if d.cancel != nil {
			d.cancel()
		}
	}
}

func (m *authManager) Status() authStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if m.expireLocked(now) {
		_ = m.saveLocked()
	}
	list := make([]deviceSummary, 0, len(m.devices))
	for _, d := range m.devices {
		list = append(list, m.summaryFor(d.rec))
	}
	slices.SortFunc(list, func(a, b deviceSummary) int {
		if a.PairedAt.Before(b.PairedAt) {
			return -1
		}
		if a.PairedAt.After(b.PairedAt) {
			return 1
		}
		return 0
	})
	st := authStatus{
		Paired:      len(list) > 0,
		DeviceCount: len(list),
		Devices:     list,
	}
	if m.pending != nil && m.pending.code != "" {
		st.PendingCode = m.pending.code
		t := m.pending.until.UTC()
		st.PendingTill = &t
	}
	return st
}
