package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRemoteRoundSnapshot(t *testing.T) {
	dir := t.TempDir()
	state := workspaceState{dirs: map[string]string{"p": dir}, Projects: []workspaceProject{{ID: "p", Name: "测试"}}}
	s := &chatSession{ID: 1, Project: "p", Dir: dir, Status: "已完成", SendID: 1}
	pair := func(text string) *filePair {
		return &filePair{after: fileImage{data: []byte(text), present: true}, verified: true}
	}
	r := &roundChanges{session: 1, id: "current", project: "p", dir: dir, files: map[string]*filePair{
		"src/demo.txt": pair("ok\npassword=hidden\nC:\\Users\\private\\foo"),
		"../outside":   pair("ignored"),
		".env":         pair("ignored"),
		"saved.pem":    pair("ignored"),
		"unknown":      {after: fileImage{data: []byte("ignored"), present: true}},
		"binary":       pair("secret\x00body"),
		"reverted":     {verified: true, undone: true},
	}}
	r.archiveFiles()
	defer r.discard()
	store := &chatStore{items: []*chatSession{s}, rounds: []*roundChanges{r}}
	win := &workbenchWindow{commands: make(chan chatCommand), done: make(chan struct{})}
	d := &dashboard{window: win, latest: workspacePacket{State: state, Selected: 5, Chats: store.sessionSummaries(state.dirs, 0, true)}}
	selected := d.remoteSessionViews("p", "1")[0]
	if !selected.HasChanges {
		t.Fatal("未投影变更")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go func() {
		select {
		case c := <-win.commands:
			c.remoteRound.read(store, state.dirs)
		case <-ctx.Done():
		}
	}()
	results, err := d.remoteChangesView(ctx, "p", dir, "1", selected.Version)
	if err != nil || len(results) != 2 || results[0].Path != "binary" || strings.Contains(results[0].Patch, "secret") || results[1].Path != "src/demo.txt" || !strings.Contains(results[1].Patch, "ok") || strings.Contains(results[1].Patch, "hidden") || strings.Contains(results[1].Patch, "private") {
		t.Fatal(results, err)
	}
	if d.latest.Selected != 5 {
		t.Fatal("改变了桌面选中项")
	}
	for _, bad := range []struct{ project, root, id, version string }{
		{"wrong", dir, "1", selected.Version}, {"p", "other", "1", selected.Version}, {"p", dir, "2", selected.Version}, {"p", dir, "1", "stale"},
	} {
		if _, err = d.remoteChangesView(ctx, bad.project, bad.root, bad.id, bad.version); err != errRemoteSessionChanged {
			t.Fatal(bad, err)
		}
	}
	q := remoteRoundRequest{project: "p", dir: dir, id: 1, version: selected.Version, roundID: "old", reply: make(chan []remotePair, 1)}
	q.read(store, state.dirs)
	if <-q.reply != nil {
		t.Fatal("读取旧轮次")
	}
	q.roundID = "current"
	s.SendID++
	q.read(store, state.dirs)
	if <-q.reply != nil {
		t.Fatal("忽略轮次改变")
	}
}
