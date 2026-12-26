package main

import "testing"

func TestRemoteWatchIsolation(t *testing.T) {
	store := chatStore{observed: []int{2}}
	dirs := map[string]string{"p": "dir"}
	for i := 1; i <= 3; i++ {
		store.items = append(store.items, &chatSession{ID: i, Project: "p", Dir: "dir", Partial: "流式正文", Status: "进行中"})
	}
	var a, b, rejected bool
	watch := func(project string, add bool, registered *bool) {
		store.watchRemote(&remoteWatch{3, project, add, registered}, dirs)
	}
	watch("p", true, &a)
	watch("p", true, &b)
	watch("q", true, &rejected)
	watch("q", false, &rejected)
	watch("p", false, &a)
	rows := store.sessionSummaries(dirs, 1, true)
	if rejected || store.remoteObserved[3] != 1 || rows[0].Partial == "" || rows[1].Partial == "" || rows[2].Partial == "" {
		t.Fatal("手机观察覆盖了分屏或重复订阅")
	}
	watch("p", false, &b)
	rows = store.sessionSummaries(dirs, 1, true)
	if len(store.remoteObserved) != 0 || rows[2].Partial != "" || rows[1].Partial == "" {
		t.Fatal("断线未清理或误清理桌面观察")
	}
}
