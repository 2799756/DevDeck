package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLifecycle(t *testing.T) {
	d := t.TempDir()
	a := &App{runs: map[string]*run{}, file: filepath.Join(d, "projects.json")}
	os.WriteFile(filepath.Join(d, "package.json"), []byte(`{"scripts":{"dev":"node server.js"}}`), 0600)
	os.WriteFile(filepath.Join(d, "server.js"), []byte(`require("net").createServer().listen(0,"127.0.0.1",()=>console.log(process.env.DEVDECK_TEST))`), 0600)
	p := a.Detect(d)
	p.Env = "DEVDECK_TEST=ready"
	if len(p.Tasks) != 1 {
		t.Fatal(p)
	}
	k := p.Tasks[0].ID
	if e := a.SaveProject(p); e != nil {
		t.Fatal(e)
	}
	if e := a.Run(p.ID, k); e != nil {
		t.Fatal(e)
	}
	defer a.Stop(k)
	if a.Restart("unknown", k) == nil || a.State()["runs"].(map[string]Info)[k].Status != "running" {
		t.Fatal("invalid restart interrupted running task")
	}
	port := 0
	for i := 0; i < 2; i++ {
		if i > 0 {
			if e := a.Restart(p.ID, k); e != nil {
				t.Fatal(e)
			}
		}
		deadline := time.Now().Add(12 * time.Second)
		for {
			v := a.State()["runs"].(map[string]Info)[k]
			if v.Memory > 0 && len(v.Ports) > 0 && strings.Contains(a.Logs(k), "ready") {
				port = v.Ports[0]
				break
			}
			if time.Now().After(deadline) || v.Status == "failed" {
				t.Fatal(v, a.Logs(k))
			}
			time.Sleep(250 * time.Millisecond)
		}
		if a.Run(p.ID, k) == nil {
			t.Fatal("duplicate launch")
		}
	}
	if e := a.Stop(k); e != nil {
		t.Fatal(e)
	}
	l, e := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if e != nil {
		t.Fatal(e)
	}
	l.Close()
}
