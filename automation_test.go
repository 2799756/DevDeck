package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

func TestAutomationMissingHour(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 7, 12, 0, 0, 0, loc)
	a := automation{Frequency: "daily", Clock: "02:30"}
	want := time.Date(2026, 3, 9, 2, 30, 0, 0, loc)
	if got := time.UnixMilli(a.next(now)).In(loc); !got.Equal(want) {
		t.Fatalf("跳过不存在的钟点，得到 %v，期望 %v", got, want)
	}
	a.Frequency = "weekly"
	a.Weekday = int(time.Sunday)
	if got := time.UnixMilli(a.next(now)).In(loc); got != time.Date(2026, 3, 15, 2, 30, 0, 0, loc) {
		t.Fatal(got)
	}
}

func TestAutomationPromptLimit(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	b := loadAutomations(filepath.Join(dir, "history.json"), now)
	a := automation{Name: "日报", Project: "p", Lead: "Codex", Prompt: strings.Repeat("检", 5334), Clock: "09:30", Frequency: "daily"}
	save := func() error {
		return b.change(&automationCommand{Op: "save", Task: a}, now, map[string]string{"p": dir}, nil)
	}
	if save() == nil || len(b.Tasks) != 0 {
		t.Fatal("保存了无法发送的超长提示词")
	}
	a.Prompt = strings.Repeat("检", 5333) + "a"
	if err := save(); err != nil {
		t.Fatal(err)
	}
}

func TestAutomationCalendar(t *testing.T) {
	now := time.Date(2026, 12, 25, 9, 30, 0, 0, time.Local)
	for _, c := range []struct {
		freq  string
		days  int
		hours int
	}{{"daily", 1, 0}, {"weekly", 7, 0}, {"weekdays", 3, 0}, {"hourly", 0, 1}} {
		a := automation{Frequency: c.freq, Clock: "09:30", Weekday: 5}
		if got := a.next(now); got != now.AddDate(0, 0, c.days).Add(time.Duration(c.hours)*time.Hour).UnixMilli() {
			t.Fatal(c, time.UnixMilli(got))
		}
		a.Paused = true
		if a.next(now) != 0 {
			t.Fatal("暂停后仍有执行时间")
		}
	}
}

func TestAutomationSchedule(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "history.json")
	now := time.Date(2026, 12, 25, 9, 29, 0, 0, time.Local)
	b := loadAutomations(file, now)
	store := &chatStore{}
	p := &workspacePacket{State: workspaceState{dirs: map[string]string{"p": dir}}, Selected: 42}
	run := func(a *automation) error { return a.enqueue(now, store, p, true) }
	change := func(op string, a automation) error {
		return b.change(&automationCommand{Op: op, Task: a}, now, p.State.dirs, run)
	}
	a := automation{Name: "巡检", Project: "p", Lead: "Codex", Prompt: "检查项目", Frequency: "daily", Clock: "09:30", Session: 99}
	if err := change("save", a); err != nil {
		t.Fatal(err)
	}
	b = loadAutomations(file, now)
	if len(b.Tasks) != 1 || b.Tasks[0].Session != 0 || len(store.queue) != 0 {
		t.Fatal(b)
	}
	now = now.Add(time.Minute)
	for range 2 {
		if err := b.tick(now, run); err != nil {
			t.Fatal(err)
		}
	}
	a = b.Tasks[0]
	if len(store.queue) != 1 || store.queue[0].Write || store.queue[0].Project != "p" || store.queue[0].Prompt != "检查项目" || p.Selected != 42 || a.Session == 0 {
		t.Fatal(a, store.queue)
	}
	if change("run", a) == nil {
		t.Fatal("重复运行")
	}
	if err := change("pause", a); err != nil {
		t.Fatal(err)
	}
	now = now.AddDate(0, 0, 1)
	b = loadAutomations(file, now)
	if b.Tasks[0].Next != 0 || !b.Tasks[0].Paused {
		t.Fatal(b)
	}
	if err := change("resume", a); err != nil {
		t.Fatal(err)
	}
	if err := b.tick(now.AddDate(0, 0, 1).Add(time.Minute), func(*automation) error { t.Fatal("错过时刻不应补跑"); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := change("delete", a); err != nil || len(b.Tasks) != 0 || store.find(a.Session) == nil {
		t.Fatal(b, err)
	}
}

func TestAutomationInvalid(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "history.json")
	now := time.Now()
	b := loadAutomations(file, now)
	a := automation{Name: "检查", Lead: "Codex", Prompt: "执行", Project: "missing", Clock: "09:30", Frequency: "daily"}
	if b.change(&automationCommand{Op: "save", Task: a}, now, nil, nil) == nil {
		t.Fatal("接受了不存在的项目")
	}
	if err := os.WriteFile(b.file, []byte("["), 0600); err != nil {
		t.Fatal(err)
	}
	b = loadAutomations(file, now)
	if b.change(&automationCommand{Op: "save", Task: a}, now, map[string]string{"missing": dir}, nil) == nil {
		t.Fatal("覆盖了损坏的数据")
	}
	if err := os.WriteFile(b.file, []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := b.change(&automationCommand{}, now, nil, nil); err != nil {
		t.Fatal("修复文件后重试仍然失败", err)
	}
}
