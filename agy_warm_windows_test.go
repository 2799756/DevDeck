package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestAgyProfileVerification 只允许复用官方 CLI 在同一目录核验过的稳定登录。
func TestAgyProfileVerification(t *testing.T) {
	base := t.TempDir()
	account := strings.Repeat("a", 64)
	home := agyProfileHome(base, account)
	defer drainAgents("Antigravity", home)
	path, err := profileToken(home, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("mock-account"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := withAgyHome(t.Context(), home)
	check := func(context.Context, string) (string, error) { return account, nil }
	if _, err := verifyAgyProfile(ctx, base, check); err != nil {
		t.Fatal(err)
	}
	if id, err := agyTurnAccount(ctx, base); err != nil || id != account {
		t.Fatal("未复用已核验的登录", err)
	}
	if _, err := verifyAgyProfile(ctx, base, func(context.Context, string) (string, error) { return strings.Repeat("b", 64), nil }); err == nil {
		t.Fatal("串号未被拦截")
	}
	if _, ok := verifiedAgyProfiles.Load(home); ok {
		t.Fatal("串号后未失效")
	}
	calls := 0
	if _, err := verifyAgyProfile(ctx, base, func(context.Context, string) (string, error) {
		calls++
		return account, os.WriteFile(path, []byte("rotated"), 0600)
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := verifiedAgyAccount(home); !ok || calls != 2 {
		t.Fatal("令牌刷新后应重新核验")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := verifiedAgyAccount(home); ok {
		t.Fatal("已移除的凭据不能复用")
	}
}

// TestAgyProfileCLI 在实际子进程内核对账号目录、策略和环境，再模拟 ACP。
func TestAgyProfileCLI(t *testing.T) {
	i := slices.Index(os.Args, "fake-agent")
	if i < 0 {
		return
	}
	account := os.Args[i+1]
	home := os.Getenv("USERPROFILE")
	root := filepath.Join(home, ".gemini")
	if filepath.Base(home) != account || home != os.Getenv("HOME") || root != os.Getenv("GEMINI_HOME") ||
		os.Getenv("AGY_CLI_FORCE_FILE_TOKEN_STORAGE") != "1" || os.Getenv("AGY_ACP_FORCE_FILE_STORAGE") != "1" ||
		os.Getenv("GEMINI_API_KEY") != "" || os.Getenv("AGY_ADC_AUTH") != "" {
		os.Exit(11)
	}
	j := slices.Index(os.Args, "--gemini-dir")
	if j < 0 || os.Args[j+1] != root {
		os.Exit(12)
	}
	if k := slices.Index(os.Args, "--cli_dir_name"); k >= 0 {
		if _, err := os.Stat(filepath.Join(root, "antigravity-cli", os.Args[k+1], "settings.json")); err != nil {
			os.Exit(13)
		}
	}
	// 预热期间只允许握手和个人账号认证，不接受提前创建的会话。
	decoder := json.NewDecoder(os.Stdin)
	for _, method := range []string{"initialize", "authenticate"} {
		var request struct {
			ID     int
			Method string
			Params struct{ MethodID string }
		}
		if decoder.Decode(&request) != nil || request.Method != method {
			os.Exit(14)
		}
		if method == "initialize" {
			fmt.Println(strings.Replace(acpInit, `"protocolVersion":1`, `"protocolVersion":1,"authMethods":[{"id":"oauth-personal"}]`, 1))
		} else {
			if request.Params.MethodID != "oauth-personal" {
				os.Exit(15)
			}
			fmt.Printf(`{"jsonrpc":"2.0","id":%d,"result":{}}`+"\n", request.ID)
		}
	}
	TestLiveAgentCLI(t)
}

// TestAgyProfileConcurrent 两个账号在同一项目保留独立进程，移除一个不影响另一个续聊。
func TestAgyProfileConcurrent(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ctx = withExtraEnv(ctx, []string{"GEMINI_API_KEY=synthetic", "AGY_ADC_AUTH=true"})
	cli := func(id string) []string {
		return []string{os.Args[0], "-test.run=^TestAgyProfileCLI$", "--", "fake-agent", id}
	}
	var requests [2]agentRequest
	for i, letter := range []string{"a", "b"} {
		id := strings.Repeat(letter, 64)
		home := agyProfileHome(dir, id)
		path, err := profileToken(home, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("mock-"+letter), 0600); err != nil {
			t.Fatal(err)
		}
		defer drainAgents("Antigravity", home)
		q := agentRequest{ID: 7470 + i, Project: "p", Lead: "Antigravity", agyHome: home, agyProfile: id}
		q.checkAgyOnStart = func(context.Context, string) (string, error) { return "", errors.New("未复用预热进程") }
		if i == 1 {
			q.Write = true
			// 模拟 CLI 仅声明 default，使用直接加载账号目录的启动分支。
			q.Permission = "full"
		}
		requests[i] = q
		if _, err := verifyAgyProfile(withAgyHome(ctx, home), dir, func(context.Context, string) (string, error) { return id, nil }); err != nil {
			t.Fatal(err)
		}
		warmAgyProcess(ctx, q, dir, cli(id))
	}
	for _, q := range requests {
		for {
			idleAgents.Lock()
			p := idleAgents.items[q.ID]
			pending := idleAgents.warming[q.agyHome] != nil
			idleAgents.Unlock()
			if p != nil {
				break
			}
			if !pending || ctx.Err() != nil {
				t.Fatal("账号预热失败")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	send := func(q agentRequest) (string, error) {
		args, release, err := agyLaunchArgs(cli(q.agyProfile), q)
		if err != nil {
			return "", err
		}
		return liveAgentTurn(withAgyHome(ctx, q.agyHome), args, dir, q, "hello", &callStat{}, nil, func(agentEvent) {}, release)
	}
	done := make(chan error, 2)
	for _, q := range requests {
		go func() {
			body, err := send(q)
			if err == nil && body != "round1" {
				err = errors.New("首次回复异常")
			}
			done <- err
		}()
	}
	for range requests {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	drainAgents("Antigravity", requests[0].agyHome)
	q := requests[1]
	q.Thread = "session-A"
	if body, err := send(q); err != nil || body != "round2" {
		t.Fatalf("另一账号未沿用原连接：%q %v", body, err)
	}
	q.agyHome = requests[0].agyHome
	if _, err := send(q); err == nil {
		t.Fatal("未拒绝错配账号目录")
	}
}

// TestAgyWarmKey 核对启动边界，只有会话创建时才生效的选项能在预热后指定。
func TestAgyWarmKey(t *testing.T) {
	dir := t.TempDir()
	q := agentRequest{Lead: "Antigravity", Project: "p", agyProfile: "A"}
	args := agentArgs(q.Lead)
	key, err := agyWarmKey(dir, q, args)
	if err != nil {
		t.Fatal(err)
	}
	q.AgyModel, q.AgyEffort, q.Thread = "two", "high", "session-A"
	if next, err := agyWarmKey(dir, q, args); err != nil || key != next {
		t.Fatal("模型和原生线程应在认证后指定")
	}
	for _, change := range []func(*agentRequest){
		func(q *agentRequest) { q.agyProfile = "B" },
		func(q *agentRequest) { q.Project = "other" },
		func(q *agentRequest) { q.Write = true },
		func(q *agentRequest) { q.Plan = true },
	} {
		v := q
		change(&v)
		if next, _ := agyWarmKey(dir, v, args); next == key {
			t.Fatal("预热未隔离启动配置")
		}
	}
}

// TestAgyWarmAdopt 核验借出前再次检查身份，认证失败允许重新启动。
func TestAgyWarmAdopt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	original := agyWarmIdentity{file: [32]byte{1}, policy: [32]byte{2}}
	for _, v := range []struct {
		current  agyWarmIdentity
		ok, want bool
	}{
		{original, true, true},
		{original, false, false},
		{agyWarmIdentity{file: [32]byte{3}, policy: original.policy}, true, false},
		{agyWarmIdentity{file: original.file, policy: [32]byte{4}}, true, false},
	} {
		p := &liveAgent{ctx: ctx, warm: make(chan *acpClient, 1), warmIdentity: original}
		p.warm <- &acpClient{}
		err := p.adoptWarmAgy(ctx, func() (agyWarmIdentity, bool) { return v.current, v.ok })
		if err != nil || (p.acp != nil) != v.want {
			t.Fatal("预热身份校验异常", err)
		}
	}
}

// TestLocalAgyEmptyHome 用真实 CLI 检查临时登录环境不会继承本机已有账号。
func TestLocalAgyEmptyHome(t *testing.T) {
	if os.Getenv("DEVDECK_TEST_AGY_WARM") != "1" {
		t.Skip("仅显式检查本机 CLI 隔离")
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(withAgyHome(t.Context(), home), 15*time.Second)
	defer cancel()
	if id, err := agyGoogleStatus(ctx, home); id != "" || !errors.Is(err, errAgyLogin) {
		t.Fatalf("空白目录未返回未登录状态：%v", err)
	}
}

// TestLocalAgyWarm 用真实 CLI 验证登录、预热和打开空会话，不发送消息。
func TestLocalAgyWarm(t *testing.T) {
	if os.Getenv("DEVDECK_TEST_AGY_WARM") != "1" {
		t.Skip("仅显式检查本机预热")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	dir := t.TempDir()
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	base = filepath.Join(base, "DevDeck")
	accounts, err := loadAgyAccounts(filepath.Join(base, "agy-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(accounts, func(a agyAccount) bool { return a.SignedIn && a.Default })
	if index < 0 {
		t.Skip("本机尚未授权独立默认账号")
	}
	account := accounts[index].ID
	home := agyProfileHome(base, account)
	ctx = withAgyHome(ctx, home)
	if id, err := currentAgyAccount(ctx, dir); err != nil || id != account {
		t.Fatal("未确认当前 Google 登录", err)
	}
	q := agentRequest{ID: 7487, Project: "test", Lead: "Antigravity", agyProfile: account, agyHome: home, checkAgyOnStart: agyTurnAccount}
	defer forgetAgent(q.ID)
	start := time.Now()
	warmAgy(ctx, q, dir)
	var p *liveAgent
	for p == nil {
		select {
		case <-ctx.Done():
			t.Fatal("未创建预热进程")
		case <-time.After(20 * time.Millisecond):
			idleAgents.Lock()
			started := idleAgents.items[q.ID] != nil
			idleAgents.Unlock()
			if started {
				p = takeAgent(q.ID)
			}
		}
	}
	defer func() { p.cancel(); <-p.done }()
	select {
	case c := <-p.warm:
		if c == nil {
			t.Fatal("认证失败")
		}
		p.warm <- c
	case <-ctx.Done():
		t.Fatal("认证超时")
	}
	t.Log("后台预热", time.Since(start))
	// 从正式入口借出，配置完成后在正文发送前主动结束。
	p.park(q.ID, time.Minute)
	args, release, err := agyLaunchArgs(agentArgs(q.Lead), q)
	if err != nil {
		t.Fatal(err)
	}
	q.checkAgyOnStart = func(context.Context, string) (string, error) { return "", errors.New("未复用预热进程") }
	checked := false
	q.beforePrompt = func() error {
		checked = true
		t.Log("发送前核验及创建会话", time.Since(start))
		if err := p.acp.closeSession(p.session.SessionID); err != nil {
			t.Error(err)
		}
		return context.Canceled
	}
	start = time.Now()
	_, err = liveAgentTurn(ctx, args, dir, q, "", &callStat{}, nil, func(agentEvent) {}, release)
	if !checked || err == nil {
		t.Fatal("未到达发送前检查点", err)
	}
}
