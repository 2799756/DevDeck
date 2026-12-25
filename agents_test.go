package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestAgentDelegation 验证双向委派、材料传递与错误短路。
func TestAgentDelegation(t *testing.T) {
	for _, lead := range []string{"Codex", "Claude Code"} {
		helper := "Codex"
		if lead == helper {
			helper = "Claude Code"
		}
		q := agentRequest{ID: 1, Project: "project", Lead: lead, Helper: helper, Prompt: "检查模块"}
		dir := t.TempDir()
		if err := q.validate(dir); err != nil {
			t.Fatal(err)
		}
		var calls []string
		var last agentEvent
		runAgentFlow(t.Context(), q, dir, func(_ context.Context, name, cwd, prompt string) (string, error) {
			if cwd != dir || !strings.Contains(prompt, []string{"检查模块", "任务甲", "依据乙"}[len(calls)]) {
				t.Fatal(cwd, prompt)
			}
			calls = append(calls, name)
			return []string{"任务甲", "依据乙", "结论丙"}[len(calls)-1], nil
		}, func(e agentEvent) { last = e })
		if strings.Join(calls, "/") != lead+"/"+helper+"/"+lead || !last.Done || last.Failed || last.Body != "结论丙" {
			t.Fatal(calls, last)
		}
		count := 0
		runAgentFlow(t.Context(), q, dir, func(_ context.Context, name, _, _ string) (string, error) {
			count++
			if name == helper {
				return "", errors.New("offline")
			}
			return "task", nil
		}, func(e agentEvent) { last = e })
		if count != 2 || !last.Failed || !last.Done || last.Agent != helper {
			t.Fatal(count, last)
		}
	}
}

// TestAgentIsolation 使用临时项目同时运行两个真实子进程，取消其中一个并验证另一个正常返回。
func TestAgentIsolation(t *testing.T) {
	node, err := exec.LookPath("node.exe")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := runAgentCLI(first, []string{node, "-e", `require('fs').writeFileSync('ready','');setInterval(()=>{},1000)`}, dir, "first")
		done <- err
	}()
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatal("第一会话提前结束", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	prompt := "中文 & echo test | %PATH%\n第二行"
	second := make(chan error, 1)
	go func() {
		body, err := runAgentCLI(ctx, []string{node, "-e", `require('fs').writeFileSync('second','');process.stdin.pipe(process.stdout);console.error('diagnostic');setTimeout(()=>{},300)`}, dir, prompt)
		if err == nil && body != prompt {
			err = errors.New("消息串流或被修改")
		}
		second <- err
	}()
	for {
		if _, err := os.Stat(filepath.Join(dir, "second")); err == nil {
			break
		}
		select {
		case err := <-second:
			t.Fatal("第二会话提前结束", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
}

// TestAgentValidation 防止错误归属、重复启动和任意可执行文件调用。
func TestAgentValidation(t *testing.T) {
	dir := t.TempDir()
	q := agentRequest{ID: 1, Project: "p", Lead: "Codex", Prompt: "hello"}
	if q.validate("") == nil {
		t.Fatal("未知项目")
	}
	sessions := agentSessions{1: &agentJob{project: "p", dir: dir}}
	if sessions.start(q, dir, nil, nil) == nil {
		t.Fatal("重复启动")
	}
	q.Helper = q.Lead
	if q.validate(dir) == nil {
		t.Fatal("重复角色")
	}
	q.Lead = "cmd.exe"
	if q.validate(dir) == nil {
		t.Fatal("未知程序")
	}
}

// TestCLIWinGetPath 使用临时文件模拟安装后 PATH 尚未更新，不运行任何程序。
func TestCLIWinGetPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("PATH", root)
	for agent, source := range cliSources {
		name := agentArgs(agent)[0]
		dir := filepath.Join(root, "Microsoft", "WinGet", "Packages", source.pkg+"_Microsoft.Winget.Source_8wekyb3d8bbwe")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(dir, name)
		if err := os.WriteFile(want, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := resolveAgentCLI(name); err != nil || got != want {
			t.Fatalf("%s 未从本机安装目录解析：%v", agent, err)
		}
	}
}

// TestAgentCLIHelp 在已安装 CLI 时通过实际托管路径验证参数，不发送模型请求。
func TestAgentCLIHelp(t *testing.T) {
	for _, name := range []string{"Codex", "Claude Code"} {
		t.Run(name, func(t *testing.T) {
			if name == "Codex" && os.Getenv("DEVDECK_TEST_CODEX") != "1" {
				t.Skip("仅显式测试指定实例")
			}
			args := agentArgs(name)
			exe, err := resolveAgentCLI(args[0])
			if err != nil {
				t.Skip(err)
			}
			args[0] = exe
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			result, err := runAgentCLI(ctx, append(args, "--help"), t.TempDir(), "")
			if err != nil || !strings.Contains(result, "Usage:") {
				t.Fatalf("%s 帮助检查失败：%v", name, err)
			}
		})
	}
}

// TestLocalCodexHandshake 按需验证本机官方服务握手和模型清单，不发起推理。
func TestLocalCodexHandshake(t *testing.T) {
	if os.Getenv("DEVDECK_TEST_CODEX") != "1" {
		t.Skip("仅在本机集成验证时运行")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	models, err := listCodexModels(ctx, t.TempDir())
	if err != nil || len(models) == 0 {
		t.Fatal(err, len(models))
	}
	t.Logf("官方服务返回 %d 个模型", len(models))
}

// TestCodexNpmPath 用临时目录验证官方 npm 包布局，只解析原生程序且优先使用已安装版本。
func TestCodexNpmPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root)
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("USERPROFILE", root)
	if err := os.WriteFile(filepath.Join(root, "codex.cmd"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveAgentCLI("codex.exe"); err == nil {
		t.Fatal("不应执行包装脚本")
	}
	pkg, target := "codex-win32-x64", "x86_64-pc-windows-msvc"
	if runtime.GOARCH == "arm64" {
		pkg, target = "codex-win32-arm64", "aarch64-pc-windows-msvc"
	}
	base := filepath.Join(root, "node_modules", "@openai", "codex")
	for _, file := range []string{
		filepath.Join(base, "vendor", target, "codex", "codex.exe"),
		filepath.Join(base, "node_modules", "@openai", pkg, "vendor", target, "bin", "codex.exe"),
		filepath.Join(root, "codex.exe"),
	} {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := resolveAgentCLI("codex.exe"); err != nil || got != file {
			t.Fatalf("程序定位错误 %q %v", got, err)
		}
	}
}

// TestClaudeNpmPath 隔离用户安装目录，验证只识别官方包内程序，原生安装优先。
func TestClaudeNpmPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("LOCALAPPDATA", dir)
	t.Setenv("USERPROFILE", dir)
	npm := filepath.Join(dir, "node_modules", "@anthropic-ai", "claude-code", "bin", "claude.exe")
	if err := os.MkdirAll(filepath.Dir(npm), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "claude.cmd"), npm, filepath.Join(dir, "claude.exe")} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := resolveAgentCLI("claude.exe")
		if filepath.Ext(path) == ".cmd" {
			if err == nil {
				t.Fatal("不能直接运行 cmd")
			}
		} else if err != nil || got != path {
			t.Fatalf("%q %v", got, err)
		}
	}
}

// TestToolProgress 验证执行中和结束后命令都只显示在步骤里。
func TestToolProgress(t *testing.T) {
	for _, lead := range []string{"Antigravity", "Codex"} {
		s := &chatSession{ID: 1, Lead: lead, Status: "进行中"}
		store := &chatStore{items: []*chatSession{s}}
		a := beginActivity("cmd", "command", "git status --short")
		store.update(agentEvent{ID: 1, Agent: lead, Activity: a.Title, ActivityItem: &a})
		done := agentEvent{ID: 1, Agent: lead, ActivityItem: a.finish(nil)}
		if lead == "Codex" {
			done.Activity = a.Title
		}
		store.update(done)
		if s.Progress != lead+" · 正在工作中" || len(s.Activities) != 1 || s.Activities[0].Title != a.Title || s.Activities[0].Status != "done" {
			t.Fatalf("%s 标题或命令记录异常：%q %+v", lead, s.Progress, s.Activities)
		}
	}
}

// TestAgentFinishTiming 验证收尾期间保留正文和任务占用，历史耗时不包含文件检查。
func TestAgentFinishTiming(t *testing.T) {
	root := t.TempDir()
	s := &chatSession{ID: 1, Project: "p", Dir: root, Lead: "Codex", Status: "进行中", CanSteer: true}
	store := &chatStore{items: []*chatSession{s}, jobs: agentSessions{1: &agentJob{}}}
	dirs := map[string]string{"p": root}
	store.update(agentEvent{ID: 1, Agent: "Codex", Activity: "正在启动"})
	if s.Started != 0 {
		t.Fatal("启动期不应计时")
	}
	ready := turnStarted(1, "Codex")
	ready.workStart = time.Now().Add(-15 * time.Second)
	store.update(ready)
	if s.Started != ready.workStart.UnixMilli() {
		t.Fatal("应按协议就绪时间计时")
	}
	store.update(agentEvent{ID: 1, Delta: "正文"})
	end := time.Now().Add(-3 * time.Second).UnixMilli()
	f := &turnFinish{At: end, Millis: 12000, Checking: true}
	store.update(agentEvent{ID: 1, finish: f})
	item := store.snapshot(dirs, 1)[0]
	if item.Finish != f || item.Partial != "正文" || item.CanSteer || item.Status != "进行中" || len(item.Messages) != 0 {
		t.Fatal("收尾状态异常", item)
	}
	store.update(agentEvent{ID: 1, Agent: "Codex", Stage: "回答", Body: "正文", Done: true})
	item = store.snapshot(dirs, 1)[0]
	if item.Finish != nil || item.Status != "已完成" || len(item.Messages) != 1 {
		t.Fatal("完成状态异常", item)
	}
	m := item.Messages[0]
	if m.At != end || m.Millis != 12000 || m.LocalMillis < 3000 {
		t.Fatal("收尾耗时计入模型时间", m)
	}
}
