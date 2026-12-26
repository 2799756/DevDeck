package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var remoteRequestID = regexp.MustCompile("^[a-zA-Z0-9_-]{16,80}$")

func remoteFailure(w http.ResponseWriter, status int, reason string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(object{"error": reason})
}

func (e *remoteEndpoint) handleRemote(w http.ResponseWriter, r *http.Request, ctx context.Context, device [32]byte) {
	if ctx.Err() != nil {
		w.WriteHeader(401)
		return
	}
	params := r.URL.Query()
	qid := params.Get("id")
	var result any
	var err error
	switch r.URL.Path {
	case "/remote/v1/commands":
		var q remoteCommandRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF || !remoteRequestID.MatchString(q.RequestID) {
			remoteFailure(w, 400, "请求格式无效")
			return
		}
		service := false
		allowed := false
		switch q.Action {
		case "new", "send", "stop":
			allowed = e.grants.Execute
		case "answer", "deny":
			allowed = e.grants.Respond
		case "start", "restart", "stopService":
			service = true
			allowed = len(e.grants.Services) > 0
		}
		if !allowed {
			remoteFailure(w, 403, "该操作未获主机授权")
			return
		}
		q.AllowWrite = e.grants.Write
		e.operation(w, ctx, device, q.RequestID, &q, service)
		return
	case "/remote/v1/changes":
		if !e.grants.Changes {
			w.WriteHeader(403)
			return
		}
		result, err = e.d.remoteChangesView(ctx, e.project, e.dir, qid, params.Get("version"))
	case "/remote/v1/history":
		before, _ := strconv.Atoi(params.Get("before"))
		result, err = e.d.remoteHistory(ctx, e.project, e.dir, qid, params.Get("key"), before)
	case "/remote/v1/service-log":
		if !e.grants.Logs || len(e.grants.Services) == 0 {
			w.WriteHeader(403)
			return
		}
		result, err = e.d.remoteServiceLog(e.project, e.dir, e.grants.Services, qid)
	case "/remote/v1/services":
		if len(e.grants.Services) == 0 {
			w.WriteHeader(403)
			return
		}
		result, err = e.d.remoteServices(e.project, e.dir, e.grants.Services)
	case "/remote/v1/push", "/remote/v1/unsubscribe":
		e.mu.Lock()
		if e.access != ctx || ctx.Err() != nil {
			e.mu.Unlock()
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/remote/v1/unsubscribe" {
			e.stopNotificationsLocked()
			e.pushEnabled = false
		} else {
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			err = e.push.subscribe(ctx, r)
			if err == nil {
				if e.stopPush != nil {
					e.stopPush()
				}
				var watch context.Context
				watch, e.stopPush = context.WithCancel(ctx)
				go e.watchNotifications(watch)
				e.pushEnabled = true
			}
		}
		e.mu.Unlock()
		result = object{"ok": err == nil}
	default:
		key := strings.TrimPrefix(r.URL.Path, "/remote/v1/operations/")
		if !remoteRequestID.MatchString(key) {
			w.WriteHeader(404)
			return
		}
		e.operation(w, ctx, device, key, nil, false)
		return
	}
	if ctx.Err() != nil {
		w.WriteHeader(401)
		return
	}
	if err != nil {
		remoteFailure(w, 409, truncateRunes(remoteText(err.Error()), 160))
		return
	}
	_ = json.NewEncoder(w).Encode(result)
}

// 先持久化请求编号再交付工作区。崩溃或结果落盘失败时保留 pending，禁止自动重放。
func (e *remoteEndpoint) operation(w http.ResponseWriter, ctx context.Context, device [32]byte, key string, q *remoteCommandRequest, service bool) {
	e.d.mu.Lock()
	db := e.d.history
	e.d.mu.Unlock()
	fail := func() { remoteFailure(w, 503, "操作记录暂不可用，请核对任务状态") }
	if db == nil {
		fail()
		return
	}
	owner := fmt.Sprintf("%x", device)
	_, err := db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS remote_operations(request TEXT PRIMARY KEY,owner TEXT,project TEXT,action TEXT,target TEXT,digest TEXT,created INTEGER,status INTEGER,result TEXT)")
	if err != nil {
		fail()
		return
	}
	var digest string
	if q != nil {
		raw, _ := json.Marshal(q)
		digest = fmt.Sprintf("%x", sha256.Sum256(raw))
		now := time.Now().Unix()
		_, err = db.ExecContext(ctx, "DELETE FROM remote_operations WHERE created<?", now-7*86400)
		if err != nil {
			fail()
			return
		}
		insert, err := db.ExecContext(ctx, "INSERT OR IGNORE INTO remote_operations VALUES (?,?,?,?,?,?,?,202,'')", key, owner, e.project, q.Action, fmt.Sprintf("%x", sha256.Sum256([]byte(q.ID))), digest, now)
		if err != nil {
			fail()
			return
		}
		if n, _ := insert.RowsAffected(); n == 1 {
			runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			var id string
			if service {
				action := q.Action
				if action == "stopService" {
					action = "stop"
				}
				id = q.ID
				err = e.d.remoteServiceAction(runCtx, e.project, e.dir, e.grants.Services, id, action)
			} else {
				id, err = e.d.runRemoteCommand(runCtx, e.project, e.dir, *q)
			}
			status := 200
			if err != nil {
				status = 409
				id = ""
			}
			if _, saveErr := db.Exec("UPDATE remote_operations SET status=?,result=? WHERE request=? AND owner=?", status, id, key, owner); saveErr != nil {
				fail()
				return
			}
			if ctx.Err() != nil {
				w.WriteHeader(401)
				return
			}
			if err != nil {
				remoteFailure(w, status, truncateRunes(remoteText(err.Error()), 180))
				return
			}
		}
	}
	var status int
	var existing, id string
	err = db.QueryRowContext(ctx, "SELECT status,digest,result FROM remote_operations WHERE request=? AND owner=? AND project=?", key, owner, e.project).Scan(&status, &existing, &id)
	if errors.Is(err, sql.ErrNoRows) {
		remoteFailure(w, 404, "未找到该设备的操作记录")
		return
	}
	if err != nil {
		fail()
		return
	}
	if q != nil && digest != existing {
		remoteFailure(w, 409, "请求编号已被使用")
		return
	}
	if status == 409 {
		remoteFailure(w, 409, "操作未执行，请刷新任务")
		return
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(object{"id": id, "pending": status == 202})
}

func (e *remoteEndpoint) stopNotificationsLocked() {
	if e.stopPush != nil {
		e.stopPush()
		e.stopPush = nil
	}
	e.push.clear()
}

// 手机上没有打开事件流时也能收到状态变化。只在订阅期间观察工作区。
func (e *remoteEndpoint) watchNotifications(ctx context.Context) {
	ch := make(chan struct{}, 1)
	d := e.d
	d.mu.Lock()
	if d.remoteChanges == nil {
		d.remoteChanges = map[chan struct{}]bool{}
	}
	d.remoteChanges[ch] = true
	d.mu.Unlock()
	defer func() { d.mu.Lock(); delete(d.remoteChanges, ch); d.mu.Unlock() }()
	for {
		if dir, _ := remoteProject(d, e.project); dir != e.dir {
			return
		}
		rows := d.remoteSessionViews(e.project, "")
		e.mu.Lock()
		if !e.pushEnabled || ctx.Err() != nil {
			e.mu.Unlock()
			return
		}
		e.push.update(rows)
		e.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ch:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
