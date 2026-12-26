package main

import (
	"net/http"
	"strconv"
	"time"
)

func remoteAssets(w http.ResponseWriter, r *http.Request) {
	var name, kind string
	switch r.URL.Path {
	case "/":
		name, kind = "mobile.html", "text/html"
	case "/manifest.webmanifest":
		name, kind = "manifest.webmanifest", "application/manifest+json"
	case "/mobile-icon.png":
		name, kind = "mobile-icon.png", "image/png"
	case "/mobile-sw.js":
		name, kind = "mobile-sw.js", "text/javascript"
	case "/mobile.js":
		name, kind = "mobile.js", "text/javascript"
	case "/mobile.css":
		name, kind = "mobile.css", "text/css"
	default:
		http.NotFound(w, r)
		return
	}
	data, err := workbenchFiles.ReadFile("workbench/assets/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", kind+"; charset=utf-8")
	w.Write(data)
}

type remoteWatch struct {
	id         int
	project    string
	add        bool
	registered *bool
}

// 手机观察与桌面选中、分屏独立计数，关闭旧连接不会取消新连接。
func (store *chatStore) watchRemote(w *remoteWatch, dirs map[string]string) {
	if !w.add {
		if !*w.registered {
			return
		}
		if store.remoteObserved[w.id] <= 1 {
			delete(store.remoteObserved, w.id)
		} else {
			store.remoteObserved[w.id]--
		}
		return
	}
	s := store.find(w.id)
	if s == nil || s.Project != w.project || !s.belongsTo(dirs) {
		return
	}
	if store.remoteObserved == nil {
		store.remoteObserved = map[int]int{}
	}
	store.remoteObserved[w.id]++
	*w.registered = true
}

func (d *dashboard) remoteEvents(w http.ResponseWriter, r *http.Request, project, dir string, grants remoteGrants, syncer *remoteSync) {
	selected := r.URL.Query().Get("session")
	if selected != "" {
		id, err := strconv.Atoi(selected)
		if err != nil || id <= 0 || strconv.Itoa(id) != selected {
			http.Error(w, "invalid session", 400)
			return
		}
		if win := d.window; win != nil {
			var registered bool
			select {
			case win.commands <- chatCommand{remoteWatch: &remoteWatch{id, project, true, &registered}}:
			case <-win.done:
				return
			case <-r.Context().Done():
				return
			}
			defer func() {
				select {
				case win.commands <- chatCommand{remoteWatch: &remoteWatch{id, project, false, &registered}}:
				case <-win.done:
				}
			}()
		}
	}
	changes := make(chan struct{}, 1)
	d.mu.Lock()
	if d.remoteChanges == nil {
		d.remoteChanges = map[chan struct{}]bool{}
	}
	d.remoteChanges[changes] = true
	d.mu.Unlock()
	defer func() { d.mu.Lock(); delete(d.remoteChanges, changes); d.mu.Unlock() }()
	send := eventSender(w)
	cursor := r.Header.Get("Last-Event-ID")
	if cursor == "" {
		cursor = r.URL.Query().Get("cursor")
	}
	initial := true
	snapshot := func() bool {
		if current, _ := remoteProject(d, project); current != dir || r.Context().Err() != nil {
			return false
		}
		rows := d.remoteSessionViews(project, selected)
		for i := range rows {
			if !grants.Execute {
				rows[i].Selection = nil
			}
			if !grants.Changes {
				rows[i].HasChanges = false
			}
			if len(rows[i].Questions) > 0 && !grants.Respond || len(rows[i].Questions) == 0 && !grants.Approve {
				rows[i].ApprovalID = ""
				rows[i].Approval = ""
				rows[i].Questions = nil
			}
		}
		next, frame := syncer.frame(project, selected, cursor, rows, initial)
		if current, _ := remoteProject(d, project); current != dir || r.Context().Err() != nil {
			return false
		}
		if len(frame) == 0 {
			return true
		}
		cursor, initial = next, false
		return send(frame)
	}
	if !snapshot() {
		return
	}
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	// 合并流式输出，慢连接只保留一次刷新请求。
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if !send([]byte(": keepalive\n\n")) {
				return
			}
		case <-changes:
			select {
			case <-time.After(250 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			if !snapshot() {
				return
			}
		}
	}
}
