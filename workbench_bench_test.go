package main

import (
	"strconv"
	"strings"
	"testing"
)

func BenchmarkWorkbenchHotPaths(b *testing.B) {
	b.Run("ChatList", func(b *testing.B) {
		dirs := map[string]string{"p": "root"}
		var store chatStore
		for i := 1; i <= 500; i++ {
			store.items = append(store.items, &chatSession{ID: i, Project: "p", Dir: "root", Title: "conversation"})
		}
		for b.Loop() {
			store.workspaceList(dirs, 1, true)
		}
	})
	b.Run("Stream", func(b *testing.B) {
		delta := strings.Repeat("a", 64)
		for b.Loop() {
			p := workspacePacket{Chats: []chatSession{{ID: 1, Partial: "start"}}}
			for range 1024 {
				p.appendDelta(1, delta)
			}
		}
	})
	b.Run("LogSnapshot", func(b *testing.B) {
		r := &run{}
		a := &App{runs: map[string]*run{"x": r}}
		for range 10000 {
			r.appendEntryLocked("system", []byte("service ready"), 1)
		}
		for b.Loop() {
			a.LogEntriesSnapshot([]string{"x"}, false, 0, false)
		}
	})
	b.Run("ServiceOutput", func(b *testing.B) {
		r := &run{log: []byte(strings.Repeat("server started\n", maxLogBytes/15))}
		a := &App{runs: map[string]*run{"x": r}}
		for b.Loop() {
			a.logSnapshot("x", 0, 128<<10)
		}
	})
	b.Run("LogLevel", func(b *testing.B) {
		for b.Loop() {
			classifyLogLevel("GET /api/user/124 HTTP/1.1 200 OK 125ms", "stdout")
		}
	})
}

func BenchmarkGitCommand(b *testing.B) {
	dir := b.TempDir()
	for b.Loop() {
		gitCommand(b.Context(), dir, "", nil, "status")
	}
}

func BenchmarkDesktopSnapshot(b *testing.B) {
	p := Project{ID: "p"}
	for i := range 100 {
		p.Tasks = append(p.Tasks, Task{ID: strconv.Itoa(i), Name: "service", Command: "npm run dev -- --port " + strconv.Itoa(3000+i)})
	}
	a := &App{projects: []Project{p}}
	for b.Loop() {
		a.snapshot(desktopRequest{})
	}
}
