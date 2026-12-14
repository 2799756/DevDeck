package workbench

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func TestProjectStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	project, err := NewProject(dir, "go run .")
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "config", "projects.json")
	if err := SaveProjects(path, []Project{project}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadProjects(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []Project{project}) {
		t.Fatalf("LoadProjects() = %#v, want %#v", got, []Project{project})
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("config permissions = %o, want no group/other access", info.Mode().Perm())
	}
}

func TestNewProjectRejectsInvalidInputs(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		dir     string
		command string
	}{
		{"", "go run ."},
		{t.TempDir(), ""},
		{file, "go run ."},
	} {
		if _, err := NewProject(test.dir, test.command); err == nil {
			t.Errorf("NewProject(%q, %q) succeeded, want error", test.dir, test.command)
		}
	}
}

func TestLoadMissingConfigReturnsEmptyList(t *testing.T) {
	got, err := LoadProjects(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("LoadProjects() = %#v, want empty list", got)
	}
}

func TestManagerStartsAndStopsProject(t *testing.T) {
	command := "sleep 30"
	if runtime.GOOS == "windows" {
		command = "ping 127.0.0.1 -n 30 > NUL"
	}
	project, err := NewProject(t.TempDir(), command)
	if err != nil {
		t.Fatal(err)
	}

	manager := NewManager()
	if err := manager.Start(project); err != nil {
		t.Fatal(err)
	}
	if !manager.IsRunning(project) {
		t.Fatal("project should be running after Start")
	}
	if err := manager.Start(project); err != ErrAlreadyRunning {
		t.Fatalf("second Start() error = %v, want %v", err, ErrAlreadyRunning)
	}
	if err := manager.Stop(project); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for manager.IsRunning(project) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if manager.IsRunning(project) {
		t.Fatal("project still running after Stop")
	}
}
