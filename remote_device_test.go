package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRemoteRememberProjects(t *testing.T) {
	s, e := testRemoteEndpoint(t)
	d := e.d
	d.app = &App{file: filepath.Join(t.TempDir(), "projects.json")}
	d.latest.State.dirs["b"] = "second-dir"
	d.latest.State.Projects = append(d.latest.State.Projects, workspaceProject{ID: "b", Name: "Second"})
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	s.current = nil
	body := fmt.Sprintf(`{"action":"start","origin":"https://demo.example","project":"p","projects":["b","p"],"remember":true,"port":%d,"grants":{"execute":true,"write":true,"approve":true}}`, port)
	out, err := s.manage(d, httptest.NewRequest("POST", "/", strings.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	e = s.current
	invite := out.(object)["invite"].(string)
	if invite == "" || len(e.projects) != 2 {
		t.Fatal("没有自动生成邀请或授权项目不完整")
	}
	pair := remoteCallTest(e, "POST", "pair", fmt.Sprintf(`{"invite":%q}`, invite), nil, "")
	cookie := pair.Result().Cookies()[0]
	if _, err := os.Stat(d.deviceFile()); !os.IsNotExist(err) {
		t.Fatal("未授权设备被保存")
	}
	remoteManageTest(t, s, e, "approve", e.code)
	csrf := e.csrf
	keys := newTestPushClientKeys(t)
	req := testPushSubReq("https://fcm.googleapis.com/fcm/send/test", keys, "")
	b, _ := io.ReadAll(req.Body)
	if r := remoteCallTest(e, "POST", "push", string(b), cookie, csrf); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	s.close()
	raw, err := os.ReadFile(d.deviceFile())
	if err != nil || bytes.Contains(raw, []byte("second-dir")) || bytes.Contains(raw, []byte(keys.auth64)) {
		t.Fatal("授权未加密", err)
	}
	next := &remoteServer{}
	defer next.close()
	if err := next.restore(d); err != nil {
		t.Fatal(err)
	}
	e = next.current
	if e == nil || e.csrf == csrf || !e.pushEnabled || !e.grants.Approve {
		t.Fatal("授权恢复失败")
	}
	ok := remoteCallTest(e, "GET", "bootstrap?project=b", "", cookie, "")
	var res struct {
		ProjectID  string
		Projects   []remoteScope
		Subscribed bool
	}
	if ok.Code != 200 || json.Unmarshal(ok.Body.Bytes(), &res) != nil || res.ProjectID != "b" || !res.Subscribed || len(res.Projects) != 2 || strings.Contains(ok.Body.String(), "second-dir") {
		t.Fatal("次项目访问异常", ok.Code)
	}
	if r := remoteCallTest(e, "GET", "bootstrap?project=c", "", cookie, ""); r.Code != 403 {
		t.Fatal("未授权项目被访问")
	}
	if r := remoteCallTest(e, "POST", "logout", "{}", cookie, csrf); r.Code != 403 {
		t.Fatal("接受了旧 CSRF")
	}
	remoteManageTest(t, next, e, "revoke", "")
	if _, err := os.Stat(d.deviceFile()); !os.IsNotExist(err) {
		t.Fatal("撤销后设备仍可恢复")
	}
	if r := remoteCallTest(e, "GET", "bootstrap", "", cookie, ""); r.Code != 401 {
		t.Fatal("撤销后仍有权限")
	}
}

func TestRemoteDeltaRecovery(t *testing.T) {
	var syncer remoteSync
	rows := []remoteSession{{ID: "1", Title: "old"}, {ID: "2", Title: "unchanged"}, {ID: "3"}}
	cursor, snapshot := syncer.frame("p", "1", "", rows, true)
	if !bytes.Contains(snapshot, []byte("event: snapshot\nid: "+cursor)) {
		t.Fatal(string(snapshot))
	}
	if _, frame := syncer.frame("p", "1", cursor, rows, false); len(frame) != 0 {
		t.Fatal("重复推送")
	}
	rows = rows[:2]
	rows[0].Title = "new"
	_, delta := syncer.frame("p", "1", cursor, rows, true)
	if !bytes.Contains(delta, []byte("event: delta")) || !bytes.Contains(delta, []byte(`"remove":["3"]`)) || !bytes.Contains(delta, []byte("new")) || bytes.Contains(delta, []byte("unchanged")) {
		t.Fatal(string(delta))
	}
	for _, key := range [][2]string{{"b", "1"}, {"p", "2"}} {
		if _, frame := syncer.frame(key[0], key[1], cursor, rows, true); !bytes.HasPrefix(frame, []byte("event: snapshot")) {
			t.Fatal("跨项目或会话使用游标")
		}
	}
	for i := 0; i < 32; i++ {
		syncer.frame("p", "1", "", rows, true)
	}
	if _, frame := syncer.frame("p", "1", cursor, rows, true); !bytes.HasPrefix(frame, []byte("event: snapshot")) {
		t.Fatal("旧游标未回退")
	}
}

func TestRemoteLANCertificate(t *testing.T) {
	var pair remoteTLS
	ip := net.ParseIP("127.0.0.1")
	cfg, id, err := pair.config(ip)
	if err != nil {
		t.Fatal(err)
	}
	if _, again, err := pair.config(ip); err != nil || again != id || id == "" {
		t.Fatal("证书未复用")
	}
	if _, _, err := pair.config(net.ParseIP("192.168.1.9")); err == nil {
		t.Fatal("错误地址接受了证书")
	}
	ln, err := tls.Listen("tcp4", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, e := testRemoteEndpoint(t)
	e.host = ln.Addr().String()
	e.origin = "https://" + e.host
	e.server.Handler = e
	go e.server.Serve(ln)
	pool := x509.NewCertPool()
	cert, _ := x509.ParseCertificate(pair.Cert)
	pool.AddCert(cert)
	client := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	defer client.CloseIdleConnections()
	res, err := client.Get(e.origin + "/remote/v1/bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatal(res.Status)
	}
}

func TestRemoteDesktopWriteAndApproval(t *testing.T) {
	for action, expected := range map[string]string{"approve": "accept", "reject": "decline"} {
		store, p, c := remoteCommandFixture(t)
		cmd := chatCommand{ID: 1, SendID: 100, Action: "send", Request: agentRequest{Project: "p", Lead: "Codex", Model: "model-a", Write: true, Permission: "auto", Prompt: "修改示例"}}
		if err := store.handle(cmd, p.State.dirs); err != nil {
			t.Fatal(err)
		}
		s := store.find(1)
		if s.remoteTurn || !remoteSafeSession(s) {
			t.Fatal("普通桌面写入轮次无法接续")
		}
		decisions := make(chan string, 1)
		store.queue = nil
		store.jobs[1] = &agentJob{dir: c.dir, project: "p", decisions: decisions}
		s.Status, s.ApprovalID, s.Approval = "待确认", "one", "运行命令\ngo test ./..."
		s.Interaction = &codexInteraction{Agent: "Codex", singleCommand: true}
		c.request = remoteCommandRequest{ID: "1", Action: action, Version: remoteVersion(s), RequestID: "req", ApprovalID: "one", AllowWrite: true}
		if _, err := c.execute(store, p, true); err == nil {
			t.Fatal("未授予审批权限")
		}
		c.request.AllowApprove = true
		c.request.AllowWrite = false
		s.Interaction.TurnPermission = true
		if _, err := c.execute(store, p, true); err == nil {
			t.Fatal("允许整轮提权")
		}
		s.Interaction.TurnPermission = false
		s.Approval = "运行命令\nPRIVATE KEY"
		if remoteApproval(s) {
			t.Fatal("敏感审批被公开")
		}
		s.Approval = "运行命令\ngo test ./..."
		if _, err := c.execute(store, p, true); err != nil {
			t.Fatal(err)
		}
		if len(decisions) != 1 || <-decisions != expected || p.Selected != 88 {
			t.Fatal("审批未交付或改变桌面选择")
		}
		if _, err := c.execute(store, p, true); err == nil {
			t.Fatal("重复审批")
		}
		delete(store.jobs, 1)
		s.Status = "已完成"
		c.request = remoteCommandRequest{ID: "1", Action: "send", Version: remoteVersion(s), RequestID: "next", AllowWrite: true, Text: "继续"}
		if _, err := c.execute(store, p, true); err != nil {
			t.Fatal(err)
		}
		if len(store.queue) != 1 || !store.queue[0].remote || !store.queue[0].Write || store.queue[0].Permission == "full" {
			t.Fatal("接续改变权限")
		}
	}
}

func TestRemoteProxyIsolation(t *testing.T) {
	for _, test := range []struct {
		data             string
		exists, conflict bool
	}{
		{`{}`, false, false},
		{`{"TCP":{"443":{"HTTPS":true}}}`, false, false},
		{`{"TCP":{"17836":{"HTTPS":true}},"Web":{"pc.ts.net:17836":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:17836"}}}}}`, true, false},
		{`{"TCP":{"17836":{"HTTPS":true}}}`, false, true},
		{`{"Web":{"pc.ts.net:17836":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:17836"},"/other":{"Path":"test"}}}}}`, false, true},
		{`{"Web":{"pc.ts.net:17836":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8080"}}}}}`, false, true},
		{`{"AllowFunnel":{"pc.ts.net:17836":true}}`, false, true},
		{`null`, false, true},
	} {
		exists, err := checkTailscaleProxy([]byte(test.data), "pc.ts.net:17836", 17836)
		if exists != test.exists || (err != nil) != test.conflict {
			t.Fatalf("代理状态误判 %s %v %v", test.data, exists, err)
		}
	}
}

func TestRemoteProjectDriftOnRestart(t *testing.T) {
	s, e := testRemoteEndpoint(t)
	d := e.d
	d.app = &App{file: filepath.Join(t.TempDir(), "projects.json")}
	e.remember = true
	invite := remoteManageTest(t, s, e, "invite", "")["invite"].(string)
	remoteCallTest(e, "POST", "pair", fmt.Sprintf(`{"invite":%q}`, invite), nil, "")
	remoteManageTest(t, s, e, "approve", e.code)
	s.close()
	d.latest.State.dirs["p"] = "different"
	next := &remoteServer{}
	defer next.close()
	if next.restore(d) == nil || next.current != nil {
		t.Fatal("自动恢复到了新的项目目录")
	}
	if _, err := os.Stat(d.deviceFile()); !os.IsNotExist(err) {
		t.Fatal("保存了已失效的授权")
	}
}

func TestRemoteStreamReconnectAndGrantFilter(t *testing.T) {
	s, e := testRemoteEndpoint(t)
	e.projects = []remoteScope{{"p", "Demo", "project-dir"}, {"b", "Second", "b-dir"}}
	e.d.latest.State.Projects = append(e.d.latest.State.Projects, workspaceProject{ID: "b", Name: "Second"})
	e.d.latest.State.dirs["b"] = "b-dir"
	e.d.latest.Chats = []chatSession{
		{ID: 1, Project: "p", Title: "private"},
		{ID: 2, Project: "b", Title: "before", Lead: "Codex", Status: "待确认", Write: true, RemoteWritable: true, ApprovalID: "single", Approval: "运行命令\ngo test", Interaction: &codexInteraction{Agent: "Codex", singleCommand: true}},
	}
	invite := remoteManageTest(t, s, e, "invite", "")["invite"].(string)
	pair := remoteCallTest(e, "POST", "pair", fmt.Sprintf(`{"invite":%q}`, invite), nil, "")
	remoteManageTest(t, s, e, "approve", e.code)
	ts := httptest.NewServer(e)
	defer ts.Close()
	client := ts.Client()
	client.Timeout = 4 * time.Second
	read := func(cursor string) (string, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", ts.URL+"/remote/v1/events?project=b&session=2&cursor="+cursor, nil)
		req.Host = e.host
		req.AddCookie(pair.Result().Cookies()[0])
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatal(res.Status)
		}
		reader := bufio.NewReader(res.Body)
		event, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		key, _ := reader.ReadString('\n')
		data, _ := reader.ReadString('\n')
		if strings.Contains(data, "private") || strings.Contains(data, "go test") || strings.Contains(data, "single") {
			t.Fatal("泄露其他项目或未授权审批")
		}
		return strings.TrimSpace(strings.TrimPrefix(key, "id: ")), event + data
	}
	cursor, first := read("")
	if cursor == "" || !strings.Contains(first, "event: snapshot") || !strings.Contains(first, "before") {
		t.Fatal(first)
	}
	e.d.mu.Lock()
	e.d.latest.Chats[1].Title = "after"
	e.d.mu.Unlock()
	_, second := read(cursor)
	if !strings.Contains(second, "event: delta") || !strings.Contains(second, "after") {
		t.Fatal(second)
	}
}
