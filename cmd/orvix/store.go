package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"orvix/internal/mobilemodel"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"
)

const (
	maxSessionFileBytes            = 128 << 20
	maxPersistedMessagesPerSession = 500
	maxPersistedSessions           = 500
	maxPersistedOperations         = 2000
	operationRetention             = 48 * time.Hour
	maxAuditFileBytes              = 2 << 20
)

type storedMessage struct {
	ID   string `json:"id"`
	Role string `json:"role"` // "user" or "assistant"
	Text string `json:"text"`
	At   int64  `json:"at"`
}

type sessionRecord struct {
	Selection   *mobilemodel.Selection `json:"selection,omitempty"`
	ID          string                 `json:"id"`
	ProjectID   string                 `json:"projectId"`
	ProjectDir  string                 `json:"projectDir"`
	Title       string                 `json:"title"`
	Status      string                 `json:"status"` // "进行中", "已完成", "已停止", "超时", "失败", "待确认"
	Summary     string                 `json:"summary,omitempty"`
	Version     int64                  `json:"version"`
	CodexThread string                 `json:"codexThread,omitempty"`
	CreatedAt   int64                  `json:"createdAt"`
	UpdatedAt   int64                  `json:"updatedAt"`
	Messages    []storedMessage        `json:"messages"`
	Archived    bool                   `json:"archived,omitempty"`
}

type persistedSessionsFile struct {
	Version   int             `json:"version"`
	NextID    int64           `json:"nextId"`
	NextMsgID int64           `json:"nextMsgId"`
	Sessions  []sessionRecord `json:"sessions"`
}

type operationRecord struct {
	DeviceID  string    `json:"deviceId"`
	RequestID string    `json:"requestId"`
	Action    string    `json:"action"`
	Digest    string    `json:"digest"`
	SessionID string    `json:"sessionId"`
	Version   string    `json:"version"`
	Status    string    `json:"status"` // "accepted", "running", "stopping", "completed", "stopped", "failed", "unknown"
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type operationView struct {
	RequestID string    `json:"requestId"`
	Action    string    `json:"action"`
	Status    string    `json:"status"`
	ID        string    `json:"id"`
	Pending   bool      `json:"pending"`
	Version   string    `json:"version"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type persistedOperationsFile struct {
	Version    int               `json:"version"`
	Operations []operationRecord `json:"operations"`
}

func commandDigest(action, id, version, text string) string {
	h := sha256.New()
	h.Write([]byte(action))
	h.Write([]byte{0})
	h.Write([]byte(id))
	h.Write([]byte{0})
	h.Write([]byte(version))
	h.Write([]byte{0})
	h.Write([]byte(text))
	return hex.EncodeToString(h.Sum(nil))
}

func opKey(deviceID, requestID string) string {
	return deviceID + "\x00" + requestID
}

func (r operationRecord) view() operationView {
	return operationView{
		RequestID: r.RequestID,
		Action:    r.Action,
		Status:    r.Status,
		ID:        r.SessionID,
		Pending:   r.Status == "accepted" || r.Status == "unknown",
		Version:   r.Version,
		Error:     remoteText(r.Error),
		CreatedAt: r.CreatedAt.UTC(),
		UpdatedAt: r.UpdatedAt.UTC(),
	}
}

type stateStore struct {
	sessionsPath string
	opsPath      string
	now          func() time.Time

	nextID    int64
	nextMsgID int64
	sessions  map[string]*sessionRecord
	ops       map[string]*operationRecord
}

func newStateStore(dataDir string) (*stateStore, error) {
	s := &stateStore{
		sessionsPath: filepath.Join(dataDir, "sessions.json"),
		opsPath:      filepath.Join(dataDir, "operations.json"),
		now:          time.Now,
		nextID:       1,
		nextMsgID:    1,
		sessions:     make(map[string]*sessionRecord),
		ops:          make(map[string]*operationRecord),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *stateStore) load() error {
	now := s.now()
	var sFile persistedSessionsFile
	ok, err := readPrivateJSON(s.sessionsPath, &sFile)
	if err != nil {
		return err
	}
	sessionsDirty := false
	if ok {
		if sFile.NextID > 0 {
			s.nextID = sFile.NextID
		}
		if sFile.NextMsgID > 0 {
			s.nextMsgID = sFile.NextMsgID
		}
		for i := range sFile.Sessions {
			rec := sFile.Sessions[i]
			if rec.ID == "" {
				continue
			}
			if n, err := strconv.ParseInt(rec.ID, 10, 64); err == nil && n >= s.nextID {
				s.nextID = n + 1
			}
			if rec.Version <= 0 {
				rec.Version = 1
				sessionsDirty = true
			}
			// Recover interrupted turns after daemon restart/crash without re-running paid calls.
			if rec.Status == "进行中" || rec.Status == "等待中" {
				rec.Status = "失败"
				rec.Summary = "服务重启中断"
				rec.Version++
				rec.UpdatedAt = now.UnixMilli()
				sessionsDirty = true
			}
			cp := rec
			s.sessions[rec.ID] = &cp
		}
	}

	var oFile persistedOperationsFile
	okOps, err := readPrivateJSON(s.opsPath, &oFile)
	if err != nil {
		return err
	}
	opsDirty := false
	if okOps {
		for i := range oFile.Operations {
			rec := oFile.Operations[i]
			if rec.DeviceID == "" || rec.RequestID == "" {
				opsDirty = true
				continue
			}
			if now.Sub(rec.CreatedAt) > operationRetention {
				opsDirty = true
				continue
			}
			// Mark in-flight operations from a previous process lifetime as unknown (never auto-replay).
			if rec.Status == "accepted" || rec.Status == "running" || rec.Status == "stopping" {
				rec.Status = "unknown"
				rec.Error = "服务已重启，结果待核对"
				rec.UpdatedAt = now.UTC()
				opsDirty = true
			}
			cp := rec
			s.ops[opKey(rec.DeviceID, rec.RequestID)] = &cp
		}
	}

	if sessionsDirty {
		if err := s.saveSessions(); err != nil {
			return err
		}
	}
	if opsDirty {
		if err := s.saveOperations(); err != nil {
			return err
		}
	}
	return nil
}

func (s *stateStore) nextSessionID() string {
	id := strconv.FormatInt(s.nextID, 10)
	s.nextID++
	return id
}

func (s *stateStore) nextMessageID() string {
	id := "m" + strconv.FormatInt(s.nextMsgID, 10)
	s.nextMsgID++
	return id
}

func (s *stateStore) appendMessage(rec *sessionRecord, role, text string, at int64) {
	rec.Messages = append(rec.Messages, storedMessage{
		ID:   s.nextMessageID(),
		Role: role,
		Text: text,
		At:   at,
	})
	if len(rec.Messages) > maxPersistedMessagesPerSession {
		rec.Messages = append([]storedMessage(nil), rec.Messages[len(rec.Messages)-maxPersistedMessagesPerSession:]...)
	}
}

func (s *stateStore) pruneSessionsIfNeeded() {
	if len(s.sessions) <= maxPersistedSessions {
		return
	}
	list := make([]*sessionRecord, 0, len(s.sessions))
	for _, rec := range s.sessions {
		if rec.Status == "进行中" || rec.Status == "等待中" {
			continue
		}
		list = append(list, rec)
	}
	slices.SortFunc(list, func(a, b *sessionRecord) int {
		if a.UpdatedAt < b.UpdatedAt {
			return -1
		}
		if a.UpdatedAt > b.UpdatedAt {
			return 1
		}
		return 0
	})
	for i := 0; i < len(list) && len(s.sessions) > maxPersistedSessions; i++ {
		delete(s.sessions, list[i].ID)
	}
}

func (s *stateStore) pruneOperationsLocked(now time.Time) {
	for k, op := range s.ops {
		if now.Sub(op.CreatedAt) > operationRetention {
			delete(s.ops, k)
		}
	}
	if len(s.ops) <= maxPersistedOperations {
		return
	}
	list := make([]*operationRecord, 0, len(s.ops))
	for _, op := range s.ops {
		list = append(list, op)
	}
	slices.SortFunc(list, func(a, b *operationRecord) int {
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return 1
		}
		return 0
	})
	for i := 0; i < len(list) && len(s.ops) > maxPersistedOperations; i++ {
		op := list[i]
		if op.Status == "running" || op.Status == "stopping" || op.Status == "accepted" {
			continue
		}
		delete(s.ops, opKey(op.DeviceID, op.RequestID))
	}
}

func (s *stateStore) saveSessions() error {
	s.pruneSessionsIfNeeded()
	out := persistedSessionsFile{
		Version:   1,
		NextID:    s.nextID,
		NextMsgID: s.nextMsgID,
		Sessions:  make([]sessionRecord, 0, len(s.sessions)),
	}
	for _, rec := range s.sessions {
		out.Sessions = append(out.Sessions, *rec)
	}
	slices.SortFunc(out.Sessions, func(a, b sessionRecord) int {
		if a.UpdatedAt > b.UpdatedAt {
			return -1
		}
		if a.UpdatedAt < b.UpdatedAt {
			return 1
		}
		return 0
	})
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if len(raw) > maxSessionFileBytes {
		return errors.New("会话文件已达容量上限，请备份历史并切换私有数据目录")
	}
	return writePrivateFileAtomic(s.sessionsPath, raw)
}

func (s *stateStore) saveOperations() error {
	s.pruneOperationsLocked(s.now())
	out := persistedOperationsFile{
		Version:    1,
		Operations: make([]operationRecord, 0, len(s.ops)),
	}
	for _, op := range s.ops {
		out.Operations = append(out.Operations, *op)
	}
	slices.SortFunc(out.Operations, func(a, b operationRecord) int {
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return 1
		}
		return 0
	})
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writePrivateFileAtomic(s.opsPath, raw)
}

// auditLogger records sanitized metadata only (never prompt bodies, replies, secrets, or env values).
type auditLogger struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
}

type auditEntry struct {
	Time      string `json:"time"`
	DeviceID  string `json:"deviceId,omitempty"`
	Project   string `json:"project,omitempty"`
	Action    string `json:"action"`
	Target    string `json:"target,omitempty"`
	Result    string `json:"result"`
	RequestID string `json:"requestId,omitempty"`
}

func newAuditLogger(dataDir string) *auditLogger {
	return &auditLogger{
		path: filepath.Join(dataDir, "audit.log"),
		now:  time.Now,
	}
}

func (a *auditLogger) Log(deviceID, project, action, target, result, requestID string) {
	if a == nil || a.path == "" {
		return
	}
	entry := auditEntry{
		Time:      a.now().UTC().Format(time.RFC3339),
		DeviceID:  truncateRunes(deviceID, 64),
		Project:   truncateRunes(remoteText(project), 64),
		Action:    truncateRunes(action, 32),
		Target:    truncateRunes(target, 64),
		Result:    truncateRunes(result, 64),
		RequestID: truncateRunes(requestID, 128),
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	line = append(line, '\n')

	a.mu.Lock()
	defer a.mu.Unlock()
	if info, err := os.Lstat(a.path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return
		}
		if info.Size()+int64(len(line)) > maxAuditFileBytes {
			rotated := a.path + ".1"
			_ = os.Remove(rotated)
			_ = os.Rename(a.path, rotated)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return
	}
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(line)
	_ = f.Close()
	_ = os.Chmod(a.path, 0o600)
}
