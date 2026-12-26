package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func checkpointFixture(t *testing.T) (string, *chatStore) {
	t.Helper()
	dir := initSwitchGitRepo(t)
	if _, err := runGit(t.Context(), dir, "config", "core.autocrlf", "false"); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first.txt", "A")
	write("deleted.txt", "keep")
	before := boundedTree(t.Context(), dir)
	write("first.txt", "B")
	write("second.txt", "new")
	mid := boundedTree(t.Context(), dir)
	write("first.txt", "C")
	if err := os.Remove(filepath.Join(dir, "deleted.txt")); err != nil {
		t.Fatal(err)
	}
	after := boundedTree(t.Context(), dir)
	q := agentRequest{ID: 42, Project: "p"}
	s := &chatStore{}
	for _, r := range []*roundChanges{compareRound(dir, q, before, mid), compareRound(dir, q, mid, after)} {
		if len(r.files) != 2 {
			t.Fatalf("snapshot: %s %v", r.notice, r.roundPaths())
		}
		for _, p := range r.files {
			p.verified = true
		}
		s.rounds = keepRound(s.rounds, r)
	}
	t.Cleanup(func() {
		for _, r := range s.rounds {
			r.discard()
		}
	})
	return dir, s
}

func TestCheckpointRangeRestore(t *testing.T) {
	dir, s := checkpointFixture(t)
	newer, older := s.rounds[0], s.rounds[1]
	q := reviewRequest{Project: "p", RoundID: newer.id, CompareID: older.id}
	span, rev, e := s.checkpointRange(42, dir, q)
	if e != nil || !rev || len(span) != 1 {
		t.Fatal(rev, e)
	}
	d, e := buildCheckpoint(t.Context(), dir, span, false, rev)
	if e != nil || len(d.files) != 2 || string(d.files["first.txt"].before.data) != "B" || string(d.files["first.txt"].after.data) != "A" {
		t.Fatal(d, e)
	}
	if _, _, e = s.checkpointRange(33, dir, q); e == nil {
		t.Fatal("cross-session access")
	}
	q.RoundID, q.CompareID = older.id, ""
	span, _, e = s.checkpointRange(42, dir, q)
	if e != nil {
		t.Fatal(e)
	}
	d, e = buildCheckpoint(t.Context(), dir, span, true, false)
	if e != nil || len(d.files) != 3 || len(d.blocked) > 0 {
		t.Fatal(e, d)
	}
	r, e := d.restore(dir, []string{"first.txt"}, older, false)
	if e != nil {
		t.Fatal(e)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "first.txt")); string(got) != "A" {
		t.Fatal(string(got))
	}
	if e = r.restoreFile("first.txt"); e != nil {
		t.Fatal(e)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "first.txt")); string(got) != "C" {
		t.Fatal(string(got))
	}
	if _, e = d.restore(dir, []string{"deleted.txt", "second.txt"}, older, false); e != nil {
		t.Fatal(e)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "deleted.txt")); string(got) != "keep" {
		t.Fatal(string(got))
	}
	if _, e := os.Stat(filepath.Join(dir, "second.txt")); !os.IsNotExist(e) {
		t.Fatal(e)
	}
}

func TestCheckpointRejectManualChange(t *testing.T) {
	dir, s := checkpointFixture(t)
	a, b := s.rounds[1], s.rounds[0]
	a.files["second.txt"].verified = false
	span := []*roundChanges{a, b}
	d, e := buildCheckpoint(t.Context(), dir, span, true, false)
	if e != nil || d.blocked["second.txt"] == "" {
		t.Fatal(e)
	}
	if _, e = d.restore(dir, []string{"second.txt"}, a, false); e == nil {
		t.Fatal("unverified")
	}
	if e = os.WriteFile(filepath.Join(dir, "first.txt"), []byte("manual"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = d.restore(dir, []string{"deleted.txt", "first.txt"}, a, false); e == nil {
		t.Fatal("stale restore")
	}
	if _, e = os.Stat(filepath.Join(dir, "deleted.txt")); !os.IsNotExist(e) {
		t.Fatal("partial write")
	}
	next, e := buildCheckpoint(t.Context(), dir, span, true, false)
	if e != nil || next.stamp == d.stamp || next.blocked["first.txt"] == "" {
		t.Fatal(e)
	}
	if _, e = next.restore(dir, []string{"first.txt"}, a, false); e == nil {
		t.Fatal("manual edit overwritten")
	}
}

func TestCheckpointControllerFork(t *testing.T) {
	dir, s := checkpointFixture(t)
	c := &reviewController{}
	p := &workspacePacket{Selected: 42}
	p.State.dirs = map[string]string{"p": dir}
	q := reviewRequest{Mode: "checkpoint", Project: "p", RoundID: s.rounds[1].id}
	dispatch := make(chan func(), 1)
	run := func(action string) {
		t.Helper()
		c.handle(p, s, chatCommand{Action: action, ID: 42, Review: q}, func(f func()) { dispatch <- f })
		if p.Review == nil || !p.Review.Busy {
			t.Fatal(p.Notice)
		}
		select {
		case f := <-dispatch:
			f()
		case <-time.After(15 * time.Second):
			t.Fatal("timeout")
		}
	}
	run("review")
	if p.Review.Token == "" || p.Review.Patch == "" {
		t.Fatal(p.Review.Message)
	}
	q.Token, q.Op = p.Review.Token, "fork"
	run("checkpointAction")
	if p.Review.ForkPath == "" || p.Review.ForkBranch == "" {
		t.Fatal(p.Review.Message)
	}
	if got, _ := os.ReadFile(filepath.Join(p.Review.ForkPath, "first.txt")); string(got) != "A" {
		t.Fatal(string(got))
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "first.txt")); string(got) != "C" {
		t.Fatal(string(got))
	}
	q.Token, q.Op, q.Paths = p.Review.Token, "restore", []string{"first.txt"}
	run("checkpointAction")
	if len(s.rounds) != 3 || len(p.Review.Files) != 2 || c.writing {
		t.Fatal(p.Review.Message)
	}
}

func TestCheckpointEmptyAndIdenticalRange(t *testing.T) {
	c := &reviewController{}
	p := &workspacePacket{Selected: 42}
	s := &chatStore{}
	dir := t.TempDir()
	p.State.dirs = map[string]string{"p": dir}
	q := reviewRequest{Mode: "checkpoint", Project: "p"}
	c.handle(p, s, chatCommand{Action: "review", ID: 42, Review: q}, nil)
	if p.Review == nil || p.Review.Busy || p.Review.Token != "" || p.Review.Mode != "checkpoint" {
		t.Fatal("empty state")
	}
	s.rounds = []*roundChanges{{session: 42, project: "p", dir: dir, id: "new"}}
	q.CompareID = "new"
	if _, _, e := s.checkpointRange(42, dir, q); e == nil {
		t.Fatal("cannot compare to same endpoint")
	}
}
