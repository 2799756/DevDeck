package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRemoteLiveStreamRevocation(t *testing.T) {
	s, e := testRemoteEndpoint(t)
	invite := remoteManageTest(t, s, e, "invite", "")["invite"].(string)
	pair := remoteCallTest(e, "POST", "pair", fmt.Sprintf("{\"invite\":%q}", invite), nil, "")
	remoteManageTest(t, s, e, "approve", e.code)
	ts := httptest.NewServer(e)
	defer ts.Close()
	client := ts.Client()
	client.Timeout = 4 * time.Second
	req, err := http.NewRequest("GET", ts.URL+"/remote/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = e.host
	req.Header.Set("Origin", e.origin)
	req.AddCookie(pair.Result().Cookies()[0])
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	first, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(first, "snapshot") {
		t.Fatalf("缺少首帧 %q %v", first, err)
	}
	remoteManageTest(t, s, e, "revoke", "")
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatalf("撤权未正常关闭事件流：%v", err)
	}
}

func testRemoteEndpoint(t *testing.T) (*remoteServer, *remoteEndpoint) {
	t.Helper()
	d := &dashboard{}
	d.latest.State = workspaceState{dirs: map[string]string{"p": "project-dir"}, Projects: []workspaceProject{{ID: "p", Name: "Demo"}}}
	e := &remoteEndpoint{d: d, server: &http.Server{}, origin: "https://demo.example", host: "demo.example", port: 17836, project: "p", dir: "project-dir", name: "Demo"}
	s := &remoteServer{current: e}
	t.Cleanup(s.close)
	return s, e
}

func remoteManageTest(t *testing.T, s *remoteServer, e *remoteEndpoint, action, code string) object {
	t.Helper()
	body, _ := json.Marshal(object{"action": action, "code": code})
	v, err := s.manage(e.d, httptest.NewRequest("POST", "/api/remote", strings.NewReader(string(body))))
	if err != nil {
		t.Fatal(err)
	}
	return v.(object)
}

func remoteCallTest(e *remoteEndpoint, method, path, body string, c *http.Cookie, csrf string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, e.origin+"/remote/v1/"+path, strings.NewReader(body))
	r.Header.Set("Origin", e.origin)
	r.Header.Set("Content-Type", "application/json")
	if c != nil {
		r.AddCookie(c)
	}
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	return w
}

func TestRemoteDevicePairAndRevoke(t *testing.T) {
	for _, action := range []string{"logout", "revoke", "stop", "expired", "projectChanged"} {
		t.Run(action, func(t *testing.T) {
			s, e := testRemoteEndpoint(t)
			invite := remoteManageTest(t, s, e, "invite", "")["invite"].(string)
			if invite == "" || remoteManageTest(t, s, e, "status", "")["invite"] != "" {
				t.Fatal("邀请仅在创建时返回")
			}
			raw := fmt.Sprintf("{\"invite\":%q}", invite)
			pair := remoteCallTest(e, "POST", "pair", raw, nil, "")
			cookies := pair.Result().Cookies()
			if pair.Code != 200 || len(cookies) != 1 {
				t.Fatalf("pair %d", pair.Code)
			}
			c := cookies[0]
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || c.Name != remoteCookie {
				t.Fatal("配对 Cookie 属性无效")
			}
			if remoteCallTest(e, "POST", "pair", raw, nil, "").Code != 401 {
				t.Fatal("邀请可重复使用")
			}
			if remoteCallTest(e, "GET", "bootstrap", "", c, "").Code != 401 {
				t.Fatal("主机确认前已开放访问")
			}
			var reply struct{ Code string }
			if json.Unmarshal(pair.Body.Bytes(), &reply) != nil || len(reply.Code) != 6 || remoteManageTest(t, s, e, "status", "")["code"] != reply.Code {
				t.Fatal("设备配对码不一致")
			}
			if _, err := s.manage(e.d, httptest.NewRequest("POST", "/", strings.NewReader("{\"action\":\"approve\",\"code\":\"wrong\"}"))); err == nil {
				t.Fatal("错误校验码未被拒绝")
			}
			if remoteManageTest(t, s, e, "approve", reply.Code)["paired"] != true {
				t.Fatal("确认失败")
			}
			if remoteCallTest(e, "GET", "bootstrap", "", nil, "").Code != 401 {
				t.Fatal("匿名访问成功")
			}
			result := remoteCallTest(e, "GET", "bootstrap", "", c, "")
			var boot struct{ Host, Project, CSRF string }
			if json.Unmarshal(result.Body.Bytes(), &boot) != nil || boot.Host != e.host || boot.Project != "Demo" || boot.CSRF == "" {
				t.Fatal("缺少设备信息")
			}
			if remoteCallTest(e, "POST", "logout", "{}", c, "wrong").Code != 403 {
				t.Fatal("未验证 CSRF")
			}
			ctx := e.access
			switch action {
			case "expired":
				e.until = time.Now().Add(-time.Second)
			case "projectChanged":
				e.d.latest.State.dirs["p"] = "other-dir"
			case "logout":
				if remoteCallTest(e, "POST", "logout", "{}", c, boot.CSRF).Code != 200 {
					t.Fatal("注销失败")
				}
			default:
				remoteManageTest(t, s, e, action, "")
			}
			if remoteCallTest(e, "GET", "bootstrap", "", c, "").Code != 401 {
				t.Fatal("授权未撤销")
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
				t.Fatal("设备事件上下文未取消")
			}
		})
	}
}

func TestRemoteOriginAndRouteIsolation(t *testing.T) {
	_, e := testRemoteEndpoint(t)
	for _, q := range []struct {
		method, path, host, origin, kind string
		want                             int
	}{
		{"GET", "/api/command", e.host, e.origin, "", 404},
		{"GET", "/events", e.host, e.origin, "", 404},
		{"GET", "/remote/v1/events", e.host, e.origin, "", 401},
		{"GET", "/remote/v1/bootstrap", "localhost", e.origin, "", 403},
		{"GET", "/remote/v1/bootstrap", e.host, "https://another.example", "", 403},
		{"POST", "/remote/v1/pair", e.host, "", "application/json", 403},
		{"POST", "/remote/v1/pair", e.host, e.origin, "text/plain", 415},
		{"POST", "/remote/v1/pair", e.host, e.origin, "application/json", 400},
	} {
		r := httptest.NewRequest(q.method, q.path, strings.NewReader("{\"extra\":1}"))
		r.Host = q.host
		if q.origin != "" {
			r.Header.Set("Origin", q.origin)
		}
		r.Header.Set("Content-Type", q.kind)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if w.Code != q.want {
			t.Errorf("%s %s got %d want %d", q.method, q.path, w.Code, q.want)
		}
	}
	for _, origin := range []string{"http://demo.example", "https://demo.example?token=1", "https://user@demo.example", "https://demo.example:99999", "https://demo.example/extra"} {
		s := &remoteServer{}
		if err := s.startLocked(e.d, origin, "p", 17836); err == nil {
			s.close()
			t.Fatalf("允许无效地址 %s", origin)
		}
	}
}

func TestRemoteInvitationExpiresAndRateLimits(t *testing.T) {
	s, e := testRemoteEndpoint(t)
	invite := remoteManageTest(t, s, e, "invite", "")["invite"].(string)
	e.pendingUntil = time.Now().Add(-time.Second)
	for i := 0; i < 11; i++ {
		w := remoteCallTest(e, "POST", "pair", fmt.Sprintf("{\"invite\":%q}", invite), nil, "")
		if i < 10 && w.Code != 401 || i == 10 && w.Code != 429 {
			t.Fatalf("第 %d 次兑换结果 %d", i+1, w.Code)
		}
	}
}

func TestRemoteHomeScreenPairing(t *testing.T) {
	s, e := testRemoteEndpoint(t)
	first := remoteManageTest(t, s, e, "invite", "")
	pair := func(token string) *httptest.ResponseRecorder {
		return remoteCallTest(e, "POST", "pair", fmt.Sprintf(`{"invite":%q}`, token), nil, "")
	}
	original := pair(first["invite"].(string)).Result().Cookies()[0]
	remoteManageTest(t, s, e, "approve", e.code)
	check := func(c *http.Cookie, want int) {
		t.Helper()
		if got := remoteCallTest(e, "GET", "bootstrap", "", c, "").Code; got != want {
			t.Fatalf("访问状态 %d，预期 %d", got, want)
		}
	}
	check(original, 200)
	check(nil, 401)
	issue := func() string {
		pin, _ := remoteManageTest(t, s, e, "transfer", "")["pin"].(string)
		if len(pin) != 8 {
			t.Fatal("缺少主屏幕配对码")
		}
		return pin
	}
	pin := issue()
	if pair("wrong").Code != 401 {
		t.Fatal("错误号码可用")
	}
	pending := pair(pin).Result().Cookies()[0]
	check(original, 200)
	check(pending, 401)
	if pair(pin).Code != 401 {
		t.Fatal("配对码被重复使用")
	}
	remoteManageTest(t, s, e, "cancel", "")
	check(original, 200)
	pin = issue()
	e.pendingUntil = time.Now().Add(-time.Second)
	if pair(pin).Code != 401 {
		t.Fatal("过期号码可用")
	}
	check(original, 200)
	home := pair(issue()).Result().Cookies()[0]
	check(home, 401)
	old := e.access
	remoteManageTest(t, s, e, "approve", e.code)
	if old.Err() == nil {
		t.Fatal("原连接未断开")
	}
	check(home, 200)
	check(original, 401)
	check(pending, 401)
}
