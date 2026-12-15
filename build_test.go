package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJavaBuild(t *testing.T) {
	if _, err := exec.LookPath("javac"); err != nil {
		t.Skip("JDK not available")
	}
	d := t.TempDir()
	a := &App{file: filepath.Join(d, "projects.json"), runs: map[string]*run{}}
	os.WriteFile(filepath.Join(d, "pom.xml"), nil, 0600)
	p := a.Detect(d)
	if len(p.Tasks) != 3 {
		t.Fatal(p)
	}
	k := id()
	p.Tasks = append(p.Tasks, Task{ID: k, Name: "Java build", Command: "javac Sample.java"})
	if err := a.SaveProject(p); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ src, status string }{{"class Sample { broken }", "failed"}, {"class Sample {}", "stopped"}} {
		if err := os.WriteFile(filepath.Join(d, "Sample.java"), []byte(item.src), 0600); err != nil {
			t.Fatal(err)
		}
		if err := a.Run(p.ID, k); err != nil {
			t.Fatal(err)
		}
		select {
		case <-a.runs[k].done:
		case <-time.After(20 * time.Second):
			a.Stop(k)
			t.Fatal("compiler stalled")
		}
		r := a.runs[k]
		if r.Status != item.status {
			t.Fatal(r.Info, a.Logs(k))
		}
		if item.status == "failed" && !strings.Contains(a.Logs(k), "Sample.java") {
			t.Fatal(a.Logs(k))
		}
	}
	if _, err := os.Stat(filepath.Join(d, "Sample.class")); err != nil {
		t.Fatal(err)
	}
}
