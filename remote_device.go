package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

type remoteScope struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Dir  string `json:"-"`
}

type remoteSetup struct {
	Mode, Origin, Project string
	Projects              []string
	Port                  int
	Remember              bool
	Grants                remoteGrants
}
type remoteSaved struct {
	remoteSetup
	Dirs            map[string]string
	Device          [32]byte
	Until           time.Time
	TLS             remoteTLS
	Push            json.RawMessage
	Public, Private string
}

func (d *dashboard) deviceFile() string {
	if d.app == nil || d.app.file == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(d.app.file), "mobile-device.dat")
}

func (e *remoteEndpoint) scopes() []remoteScope {
	if len(e.projects) == 0 {
		return []remoteScope{{e.project, e.name, e.dir}}
	}
	return e.projects
}

func (e *remoteEndpoint) validProjects() bool {
	e.d.mu.Lock()
	defer e.d.mu.Unlock()
	for _, p := range e.scopes() {
		if dir, _ := e.d.latest.State.remoteProject(p.ID); dir == "" || dir != p.Dir {
			return false
		}
	}
	return true
}

func (e *remoteEndpoint) projectIDs() []string {
	ids := []string{}
	for _, p := range e.scopes() {
		ids = append(ids, p.ID)
	}
	return ids
}

func (e *remoteEndpoint) forgetLocked() error {
	if !e.remember {
		return nil
	}
	err := os.Remove(e.d.deviceFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// 只在桌面核对校验码后持久化。授权摘要、项目路径、TLS 私钥和推送订阅一起由 Windows DPAPI 保护。
func (e *remoteEndpoint) saveLocked() error {
	if !e.remember || e.access == nil {
		return nil
	}
	saved := remoteSaved{
		remoteSetup: remoteSetup{Mode: e.mode, Origin: e.origin, Project: e.project, Projects: e.projectIDs(), Port: e.port, Remember: true, Grants: e.grants},
		Dirs:        map[string]string{}, Device: e.device, Until: e.until, TLS: e.tlsPair,
	}
	for _, p := range e.scopes() {
		saved.Dirs[p.ID] = p.Dir
	}
	e.push.mu.Lock()
	if e.pushEnabled && e.push.sub != nil {
		saved.Push, _ = json.Marshal(e.push.sub)
		saved.Public, saved.Private = e.push.vapidPublic, e.push.vapidPrivate
	}
	e.push.mu.Unlock()
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	encrypted, err := projectCipher(raw, true)
	if err != nil {
		return err
	}
	return atomicWrite(e.d.deviceFile(), encrypted)
}

// 系统登录时网络可能比工作台更晚就绪，只重试短暂的监听或代理错误。
type remoteListenError struct{ error }

func (s *remoteServer) restoreOnStartup(d *dashboard) {
	for _, delay := range []time.Duration{0, 5 * time.Second, 15 * time.Second, 45 * time.Second, 2 * time.Minute} {
		if delay > 0 {
			select {
			case <-d.window.done:
				return
			case <-time.After(delay):
			}
		}
		err := s.restore(d)
		if err == nil {
			return
		}
		var transient remoteListenError
		if !errors.As(err, &transient) || delay == 2*time.Minute {
			warn(fmt.Errorf("恢复手机控制失败：%w", err))
			return
		}
	}
}

func (s *remoteServer) restore(d *dashboard) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.current != nil {
		return nil
	}
	raw, err := os.ReadFile(d.deviceFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, err = projectCipher(raw, false)
	if err != nil {
		return err
	}
	var saved remoteSaved
	if json.Unmarshal(raw, &saved) != nil || !saved.Remember || saved.Device == ([32]byte{}) || len(saved.Projects) == 0 {
		return errors.New("手机授权记录无效")
	}
	if !time.Now().Before(saved.Until) {
		return os.Remove(d.deviceFile())
	}
	for _, id := range append([]string{saved.Project}, saved.Projects...) {
		if dir, _ := remoteProject(d, id); dir == "" || saved.Dirs[id] != dir {
			if err := os.Remove(d.deviceFile()); err != nil {
				return err
			}
			return errors.New("授权项目发生变化，请重新配对")
		}
	}
	if err := s.listenLocked(d, saved.remoteSetup, saved.TLS); err != nil {
		return remoteListenError{err}
	}
	e := s.current
	e.mu.Lock()
	defer e.mu.Unlock()
	e.device, e.until, e.csrf = saved.Device, saved.Until, remoteToken()
	e.access, e.cancel = context.WithDeadline(context.Background(), e.until)
	if len(saved.Push) > 0 {
		e.push.vapidPrivate, e.push.vapidPublic = saved.Private, saved.Public
		r, _ := http.NewRequest("POST", "/", bytes.NewReader(saved.Push))
		if err := e.push.subscribe(e.access, r); err != nil {
			return err
		}
		e.watchPushLocked(e.access)
	}
	return nil
}

func (e *remoteEndpoint) watchPushLocked(ctx context.Context) {
	if e.stopPush != nil {
		e.stopPush()
	}
	watch, cancel := context.WithCancel(ctx)
	e.stopPush = cancel
	e.pushEnabled = true
	go e.watchNotifications(watch)
}
