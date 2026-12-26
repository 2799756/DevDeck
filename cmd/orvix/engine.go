package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"orvix/internal/mobilemodel"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	remoteHistoryLimit     = 60
	remoteMessagesMaxBytes = 64 << 10
	remoteSessionsMaxCount = 300
	maxCommandTextBytes    = 64 << 10
)

// remoteMessage and remoteSession match remote_sessions.go, with Version added per M4 contract.
type remoteMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
	Time string `json:"time"`
}

type remoteSession struct {
	Selection  *mobilemodel.Selection `json:"selection,omitempty"`
	Writes     bool                   `json:"writes,omitempty"`
	ID         string                 `json:"id"`
	Title      string                 `json:"title"`
	Project    string                 `json:"project"`
	Status     string                 `json:"status"`
	Summary    string                 `json:"summary"`
	Time       string                 `json:"time"`
	Version    string                 `json:"version"`
	Messages   []remoteMessage        `json:"messages"`
	Before     int                    `json:"before"`
	HistoryKey string                 `json:"historyKey"`
}

type commandRequest struct {
	Selection *mobilemodel.Selection `json:"selection,omitempty"`
	RequestID string                 `json:"requestId"`
	Action    string                 `json:"action"`
	ID        string                 `json:"id"`
	Version   string                 `json:"version"`
	Text      string                 `json:"text"`
}

type activeRun struct {
	selection  mobilemodel.Selection
	model      string
	runID      uint64
	sessionID  string
	version    int64
	opKey      string
	stopOpKeys []string
	partial    string
	stopping   bool
	cancel     context.CancelFunc
	done       chan struct{}
}

type engineStats struct {
	SessionCount int `json:"sessionCount"`
	RunningCount int `json:"runningCount"`
}

type workspaceEngine struct {
	cfg     serverConfig
	project verifiedProject
	store   *stateStore
	auth    *authManager
	audit   *auditLogger
	runner  turnRunner
	now     func() time.Time

	mu          sync.Mutex
	closing     bool
	nextRunID   uint64
	runs        map[string]*activeRun
	subscribers map[chan struct{}]struct{}
}

func newWorkspaceEngine(cfg serverConfig, project verifiedProject, store *stateStore, auth *authManager, audit *auditLogger, runner turnRunner) *workspaceEngine {
	return &workspaceEngine{
		cfg:         cfg,
		project:     project,
		store:       store,
		auth:        auth,
		audit:       audit,
		runner:      runner,
		now:         time.Now,
		runs:        make(map[string]*activeRun),
		subscribers: make(map[chan struct{}]struct{}),
	}
}

func (e *workspaceEngine) Subscribe() (ch chan struct{}, unsubscribe func()) {
	ch = make(chan struct{}, 1)
	e.mu.Lock()
	e.subscribers[ch] = struct{}{}
	e.mu.Unlock()
	return ch, func() {
		e.mu.Lock()
		delete(e.subscribers, ch)
		e.mu.Unlock()
	}
}

func (e *workspaceEngine) notifyLocked() {
	for ch := range e.subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (e *workspaceEngine) VerifyProject() error {
	if err := e.project.verifyIntact(); err != nil {
		_, _ = e.auth.Revoke("all")
		e.audit.Log("", e.project.Name, "project_check", e.project.ID, "revoked_dir_changed", "")
		return err
	}
	return nil
}

func (e *workspaceEngine) Stats() engineStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	return engineStats{
		SessionCount: len(e.store.sessions),
		RunningCount: len(e.runs),
	}
}

func (e *workspaceEngine) SessionViews(selected string) []remoteSession {
	e.mu.Lock()
	defer e.mu.Unlock()

	projectName := truncateRunes(remoteText(e.project.Name), 64)
	list := make([]*sessionRecord, 0, len(e.store.sessions))
	for _, s := range e.store.sessions {
		if s.ProjectID != e.project.ID || s.ProjectDir != e.project.Dir || s.Archived || s.ID == "" {
			continue
		}
		list = append(list, s)
	}

	slices.SortStableFunc(list, func(a, b *sessionRecord) int {
		if (a.Status == "待确认") != (b.Status == "待确认") {
			if a.Status == "待确认" {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(b.UpdatedAt, a.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.ID, a.ID)
	})

	limit := min(remoteSessionsMaxCount, len(list))
	out := make([]remoteSession, 0, limit)
	for _, s := range list[:limit] {
		v := remoteSession{
			ID:       s.ID,
			Title:    truncateRunes(remoteText(s.Title), 80),
			Project:  projectName,
			Time:     remoteTime(s.UpdatedAt),
			Version:  strconv.FormatInt(s.Version, 10),
			Messages: []remoteMessage{},
		}
		switch s.Status {
		case "待确认":
			v.Status = "待回复"
		case "进行中", "等待中":
			v.Status = "运行中"
		case "已完成", "已停止":
			v.Status = s.Status
		default:
			v.Status = "失败"
		}
		v.Summary = v.Status
		if s.Summary != "" {
			v.Summary = truncateRunes(remoteText(s.Summary), 80)
		} else {
			switch s.Status {
			case "等待中", "已停止", "超时":
				v.Summary = s.Status
			}
		}

		if v.ID == selected {
			v.Selection = s.Selection
			if v.Selection == nil {
				pick := e.cfg.defaultSelection()
				v.Selection = &pick
			}
			v.Writes = v.Selection.Write
			partial := ""
			if run := e.runs[s.ID]; run != nil {
				partial = run.partial
			}
			v.Messages, v.Before = buildRemoteMessages(s.Messages, partial)
			v.HistoryKey = v.Version
			if n := len(v.Messages); n > 0 && v.Status != "已停止" && v.Summary == v.Status {
				v.Summary = truncateRunes(strings.Join(strings.Fields(v.Messages[n-1].Text), " "), 80)
			}
		}
		out = append(out, v)
	}
	return out
}

func buildRemoteMessages(msgs []storedMessage, partial string) ([]remoteMessage, int) {
	out := []remoteMessage{}
	remaining := remoteMessagesMaxBytes
	appendText := func(role, body string, at int64) {
		text := truncateHeadTailBytes(remoteText(body), remaining)
		if text != "" {
			out = append(out, remoteMessage{Role: role, Text: text, Time: remoteTime(at)})
			remaining -= len(text)
		}
	}
	if partial != "" {
		appendText("assistant", partial, 0)
	}
	start := max(0, len(msgs)-remoteHistoryLimit)
	before := len(msgs)
	for i := len(msgs) - 1; i >= start && remaining > 0; i-- {
		before = i
		m := msgs[i]
		role := "assistant"
		if m.Role == "user" {
			role = "user"
		}
		appendText(role, m.Text, m.At)
	}
	slices.Reverse(out)
	return out, before
}

func (e *workspaceEngine) history(id, key string, before int) (map[string]any, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.store.sessions[id]
	if s == nil || s.ProjectID != e.project.ID || s.ProjectDir != e.project.Dir || s.Archived || key != strconv.FormatInt(s.Version, 10) || before < 1 || before > len(s.Messages) {
		return nil, false
	}
	messages, next := buildRemoteMessages(s.Messages[:before], "")
	return map[string]any{"messages": messages, "before": next}, true
}

func (e *workspaceEngine) GetOperation(deviceID, requestID string) (operationView, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	op, ok := e.store.ops[opKey(deviceID, requestID)]
	if !ok {
		return operationView{}, false
	}
	if e.now().Sub(op.CreatedAt) > operationRetention {
		delete(e.store.ops, opKey(deviceID, requestID))
		return operationView{}, false
	}
	return op.view(), true
}

func validateCommandRequest(req *commandRequest) string {
	req.RequestID = strings.TrimSpace(req.RequestID)
	req.Action = strings.TrimSpace(req.Action)
	req.ID = strings.TrimSpace(req.ID)
	req.Version = strings.TrimSpace(req.Version)
	req.Text = strings.TrimSpace(req.Text)

	if !validRequestID(req.RequestID) {
		return "缺少或无效的 requestId"
	}
	switch req.Action {
	case "new":
		if req.ID != "" || req.Version != "" {
			return "新建任务不能指定会话 id 或 version"
		}
		if req.Text == "" || len(req.Text) > maxCommandTextBytes || strings.ContainsRune(req.Text, 0) {
			return "消息内容为空或超过长度限制"
		}
	case "send":
		if !isPositiveIntID(req.ID) {
			return "无效的会话 id"
		}
		if req.Version == "" {
			return "缺少会话 version"
		}
		if req.Text == "" || len(req.Text) > maxCommandTextBytes || strings.ContainsRune(req.Text, 0) {
			return "消息内容为空或超过长度限制"
		}
	case "stop":
		if !isPositiveIntID(req.ID) {
			return "无效的会话 id"
		}
		if req.Version == "" {
			return "缺少会话 version"
		}
		if req.Text != "" {
			return "停止命令不能包含正文"
		}
	default:
		return "不支持的操作类型"
	}
	return ""
}

func isPositiveIntID(s string) bool {
	if s == "" {
		return false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}

func (e *workspaceEngine) ExecuteCommand(dev authenticatedDevice, req commandRequest) (sessionID string, status int, errMsg string) {
	if err := e.VerifyProject(); err != nil {
		return "", http.StatusUnauthorized, "授权项目目录已失效，请重新检查"
	}
	if !dev.CanWrite {
		e.audit.Log(dev.ID, e.project.Name, "cmd_"+req.Action, req.ID, "forbidden_readonly", req.RequestID)
		return "", http.StatusForbidden, "当前设备仅允许只读查看"
	}
	if msg := validateCommandRequest(&req); msg != "" {
		return "", http.StatusBadRequest, msg
	}
	if !e.auth.AllowCommand(dev.ID) {
		e.audit.Log(dev.ID, e.project.Name, "cmd_"+req.Action, req.ID, "rate_limited", req.RequestID)
		return "", http.StatusTooManyRequests, "请求过于频繁，请稍后重试"
	}

	payload := req.Text
	if req.Selection != nil {
		if req.Action == "stop" {
			return "", 400, "停止不能指定模型"
		}
		payload += fmt.Sprintf("\x00%s:%s:%t", req.Selection.ID, req.Selection.Effort, req.Selection.Write)
	}
	digest := commandDigest(req.Action, req.ID, req.Version, payload)
	key := opKey(dev.ID, req.RequestID)

	e.mu.Lock()
	if dev.Ctx != nil && dev.Ctx.Err() != nil {
		e.mu.Unlock()
		return "", 401, "授权已失效"
	}
	if e.closing {
		e.mu.Unlock()
		return "", http.StatusServiceUnavailable, "服务正在停止"
	}

	now := e.now()
	if existing, ok := e.store.ops[key]; ok {
		if now.Sub(existing.CreatedAt) <= operationRetention {
			if existing.Digest != digest {
				e.mu.Unlock()
				e.audit.Log(dev.ID, e.project.Name, "cmd_"+req.Action, req.ID, "conflict_request_id", req.RequestID)
				return "", http.StatusConflict, "重复的 requestId 与原请求内容不一致"
			}
			sid := existing.SessionID
			e.mu.Unlock()
			e.audit.Log(dev.ID, e.project.Name, "cmd_"+req.Action, sid, "idempotent_replay", req.RequestID)
			return sid, http.StatusOK, ""
		}
		delete(e.store.ops, key)
	}

	var model string
	if req.Action != "stop" {
		pick := e.cfg.defaultSelection()
		prior := e.store.sessions[req.ID]
		if prior != nil && prior.Selection != nil {
			pick = *prior.Selection
		}
		if req.Selection != nil {
			if prior != nil && pick.Write != req.Selection.Write {
				e.mu.Unlock()
				return "", 403, "不能更改已有会话的写入权限"
			}
			pick = *req.Selection
		}
		var err error
		model, err = e.cfg.modelFor(pick)
		if err != nil {
			e.mu.Unlock()
			return "", 400, err.Error()
		}
		req.Selection = &pick
	}
	switch req.Action {
	case "new":
		if len(e.runs) >= e.cfg.MaxConcurrentRuns {
			e.mu.Unlock()
			return "", http.StatusTooManyRequests, "当前运行任务已达上限，请稍后再试"
		}
		sid := e.store.nextSessionID()
		nowMs := now.UnixMilli()
		rec := &sessionRecord{
			Selection: req.Selection,
			ID:        sid,
			ProjectID: e.project.ID, ProjectDir: e.project.Dir,
			Title:     sessionTitleFromPrompt(req.Text),
			Status:    "进行中",
			Version:   1,
			CreatedAt: nowMs,
			UpdatedAt: nowMs,
		}
		e.store.appendMessage(rec, "user", req.Text, nowMs)
		op := &operationRecord{
			DeviceID:  dev.ID,
			RequestID: req.RequestID,
			Action:    "new",
			Digest:    digest,
			SessionID: sid,
			Version:   "1",
			Status:    "running",
			CreatedAt: now.UTC(),
			UpdatedAt: now.UTC(),
		}
		e.store.sessions[sid] = rec
		e.store.ops[key] = op
		if err := e.store.saveSessions(); err != nil {
			delete(e.store.sessions, sid)
			delete(e.store.ops, key)
			e.mu.Unlock()
			return "", http.StatusInternalServerError, "保存会话失败"
		}
		if err := e.store.saveOperations(); err != nil {
			delete(e.store.sessions, sid)
			delete(e.store.ops, key)
			_ = e.store.saveSessions()
			e.mu.Unlock()
			return "", http.StatusInternalServerError, "记录操作失败"
		}
		run := e.startRunLocked(rec, key, req.Text, "", model)
		e.notifyLocked()
		e.mu.Unlock()
		e.audit.Log(dev.ID, e.project.Name, "new", sid, "accepted", req.RequestID)
		_ = run
		return sid, http.StatusOK, ""

	case "send":
		rec, ok := e.store.sessions[req.ID]
		if !ok || rec.ProjectID != e.project.ID || rec.ProjectDir != e.project.Dir || rec.Archived {
			e.mu.Unlock()
			return "", http.StatusNotFound, "会话不存在"
		}
		if e.runs[rec.ID] != nil || rec.Status == "进行中" || rec.Status == "等待中" {
			e.mu.Unlock()
			return "", http.StatusConflict, "会话正在运行，请等待完成或先停止"
		}
		if strconv.FormatInt(rec.Version, 10) != req.Version {
			e.mu.Unlock()
			return "", http.StatusConflict, "会话状态已更新，请刷新后重试"
		}
		if len(e.runs) >= e.cfg.MaxConcurrentRuns {
			e.mu.Unlock()
			return "", http.StatusTooManyRequests, "当前运行任务已达上限，请稍后再试"
		}

		prev := *rec
		rec.Selection = req.Selection
		prevMsgs := append([]storedMessage(nil), rec.Messages...)
		nowMs := now.UnixMilli()
		rec.Version++
		rec.Status = "进行中"
		rec.Summary = ""
		rec.UpdatedAt = nowMs
		e.store.appendMessage(rec, "user", req.Text, nowMs)
		newVer := strconv.FormatInt(rec.Version, 10)
		op := &operationRecord{
			DeviceID:  dev.ID,
			RequestID: req.RequestID,
			Action:    "send",
			Digest:    digest,
			SessionID: rec.ID,
			Version:   newVer,
			Status:    "running",
			CreatedAt: now.UTC(),
			UpdatedAt: now.UTC(),
		}
		e.store.ops[key] = op
		if err := e.store.saveSessions(); err != nil {
			*rec = prev
			rec.Messages = prevMsgs
			delete(e.store.ops, key)
			e.mu.Unlock()
			return "", http.StatusInternalServerError, "保存会话失败"
		}
		if err := e.store.saveOperations(); err != nil {
			*rec = prev
			rec.Messages = prevMsgs
			delete(e.store.ops, key)
			_ = e.store.saveSessions()
			e.mu.Unlock()
			return "", http.StatusInternalServerError, "记录操作失败"
		}
		threadID := rec.CodexThread
		e.startRunLocked(rec, key, req.Text, threadID, model)
		e.notifyLocked()
		e.mu.Unlock()
		e.audit.Log(dev.ID, e.project.Name, "send", rec.ID, "accepted", req.RequestID)
		return rec.ID, http.StatusOK, ""

	case "stop":
		rec, ok := e.store.sessions[req.ID]
		if !ok || rec.ProjectID != e.project.ID || rec.ProjectDir != e.project.Dir || rec.Archived {
			e.mu.Unlock()
			return "", http.StatusNotFound, "会话不存在"
		}
		if strconv.FormatInt(rec.Version, 10) != req.Version {
			e.mu.Unlock()
			return "", http.StatusConflict, "会话轮次已变化，请刷新"
		}
		run := e.runs[rec.ID]
		if run == nil || run.version != rec.Version {
			e.mu.Unlock()
			return "", http.StatusConflict, "当前会话未在运行"
		}
		run.stopping = true
		rec.Summary = "正在停止"
		op := &operationRecord{
			DeviceID:  dev.ID,
			RequestID: req.RequestID,
			Action:    "stop",
			Digest:    digest,
			SessionID: rec.ID,
			Version:   req.Version,
			Status:    "stopping",
			CreatedAt: now.UTC(),
			UpdatedAt: now.UTC(),
		}
		e.store.ops[key] = op
		run.stopOpKeys = append(run.stopOpKeys, key)
		if err := e.store.saveOperations(); err != nil {
			delete(e.store.ops, key)
			run.stopOpKeys = run.stopOpKeys[:len(run.stopOpKeys)-1]
			e.mu.Unlock()
			return "", http.StatusInternalServerError, "记录停止操作失败"
		}
		cancel := run.cancel
		e.notifyLocked()
		e.mu.Unlock()

		cancel()
		e.audit.Log(dev.ID, e.project.Name, "stop", rec.ID, "accepted", req.RequestID)
		return rec.ID, http.StatusOK, ""
	}

	e.mu.Unlock()
	return "", http.StatusBadRequest, "不支持的操作类型"
}

func (e *workspaceEngine) startRunLocked(rec *sessionRecord, opKey, prompt, threadID, model string) *activeRun {
	e.nextRunID++
	runCtx, cancel := context.WithTimeout(context.Background(), e.cfg.TurnTimeout)
	run := &activeRun{
		selection: *rec.Selection, model: model,
		runID:     e.nextRunID,
		sessionID: rec.ID,
		version:   rec.Version,
		opKey:     opKey,
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	e.runs[rec.ID] = run
	go e.runTurn(runCtx, run, prompt, threadID)
	return run
}

func (e *workspaceEngine) runTurn(ctx context.Context, run *activeRun, prompt, threadID string) {
	defer func() {
		run.cancel()
		close(run.done)
	}()

	sandbox := "read-only"
	if run.selection.Write {
		sandbox = "workspace-write"
	}
	res, err := e.runner.RunTurn(ctx, codexTurnRequest{
		Project: e.project,
		Prompt:  prompt,
		Thread:  threadID,
		Sandbox: sandbox,
		Model:   run.model,
		Effort:  run.selection.Effort,
		OnThread: func(tid string) {
			if tid == "" {
				return
			}
			e.mu.Lock()
			if cur := e.runs[run.sessionID]; cur == run {
				if rec := e.store.sessions[run.sessionID]; rec != nil {
					rec.CodexThread = tid
				}
			}
			e.mu.Unlock()
		},
		OnDelta: func(partial string) {
			e.mu.Lock()
			if cur := e.runs[run.sessionID]; cur == run {
				run.partial = partial
				e.notifyLocked()
			}
			e.mu.Unlock()
		},
	})

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.runs[run.sessionID] != run {
		return
	}
	delete(e.runs, run.sessionID)

	rec := e.store.sessions[run.sessionID]
	now := e.now()
	nowMs := now.UnixMilli()

	var opStatus, opErr, auditResult string
	if rec != nil {
		if err == nil {
			if res.ThreadID != "" {
				rec.CodexThread = res.ThreadID
			}
			e.store.appendMessage(rec, "assistant", res.Text, nowMs)
			rec.Status = "已完成"
			rec.Summary = ""
			rec.Version++
			rec.UpdatedAt = nowMs
			opStatus = "completed"
			auditResult = "completed"
		} else if run.stopping || errors.Is(err, context.Canceled) {
			if strings.TrimSpace(run.partial) != "" {
				e.store.appendMessage(rec, "assistant", run.partial, nowMs)
			}
			rec.Status = "已停止"
			rec.Summary = "已停止"
			rec.Version++
			rec.UpdatedAt = nowMs
			opStatus = "stopped"
			auditResult = "stopped"
		} else if errors.Is(err, context.DeadlineExceeded) {
			if strings.TrimSpace(run.partial) != "" {
				e.store.appendMessage(rec, "assistant", run.partial, nowMs)
			}
			rec.Status = "超时"
			rec.Summary = "超时"
			rec.Version++
			rec.UpdatedAt = nowMs
			opStatus = "failed"
			opErr = "执行超时"
			auditResult = "timeout"
		} else {
			if strings.TrimSpace(run.partial) != "" {
				e.store.appendMessage(rec, "assistant", run.partial, nowMs)
			}
			errText := truncateRunes(remoteText(err.Error()), 200)
			if errText == "" {
				errText = "执行失败"
			}
			rec.Status = "失败"
			rec.Summary = errText
			rec.Version++
			rec.UpdatedAt = nowMs
			opStatus = "failed"
			opErr = errText
			auditResult = "failed"
		}
		verStr := strconv.FormatInt(rec.Version, 10)
		if op, ok := e.store.ops[run.opKey]; ok {
			op.Status = opStatus
			op.Error = opErr
			op.Version = verStr
			op.UpdatedAt = now.UTC()
		}
		for _, sk := range run.stopOpKeys {
			if stopOp, ok := e.store.ops[sk]; ok {
				stopOp.Status = opStatus
				stopOp.Error = opErr
				stopOp.Version = verStr
				stopOp.UpdatedAt = now.UTC()
			}
		}
		if err := e.store.saveSessions(); err != nil {
			rec.Status, rec.Summary = "失败", "主机未能保存本轮记录，请检查数据目录"
			auditResult = "session_save_failed"
			if op := e.store.ops[run.opKey]; op != nil {
				op.Status = "unknown"
				op.Error = rec.Summary
			}
		}
		if err := e.store.saveOperations(); err != nil {
			auditResult = "operation_save_failed"
		}
		e.audit.Log("", e.project.Name, "turn_end", rec.ID, auditResult, "")
	}
	e.notifyLocked()
}

// Shutdown cancels all running Codex turns and waits for child process groups to exit cleanly.
func (e *workspaceEngine) Shutdown(ctx context.Context) error {
	e.mu.Lock()
	e.closing = true
	active := make([]*activeRun, 0, len(e.runs))
	for _, run := range e.runs {
		run.stopping = true
		active = append(active, run)
	}
	e.mu.Unlock()

	for _, run := range active {
		run.cancel()
	}
	for _, run := range active {
		select {
		case <-run.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	e.mu.Lock()
	_ = e.store.saveSessions()
	_ = e.store.saveOperations()
	e.mu.Unlock()
	return nil
}
