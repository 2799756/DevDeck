package main

import (
	"context"
	"fmt"
	"golang.org/x/sys/windows"
	"io"
	"os"
	"strings"
	"time"
)

// runAgentCLI 读取 CLI 文本输出，独立处理标准输入和输出。
func runAgentCLI(ctx context.Context, args []string, dir, prompt string) (string, error) {
	return agentTransport(ctx, args, dir, false, func(reader, writer *os.File) (string, error) {
		sent := make(chan error, 1)
		go func() { _, err := io.WriteString(writer, prompt); writer.Close(); sent <- err }()
		data, err := io.ReadAll(io.LimitReader(reader, maxLogBytes+1))
		if err != nil {
			return "", err
		}
		if len(data) > maxLogBytes {
			return "", fmt.Errorf("回复超过 256 KiB，请缩小任务范围")
		}
		if err := <-sent; err != nil {
			return "", err
		}
		body := strings.TrimSpace(string(data))
		if body == "" {
			return "", fmt.Errorf("Agent 未返回文本，请检查 CLI 登录和网络")
		}
		return body, nil
	})
}

// agentTransport 建立独立作业和双向管道，取消时回收整个进程树。
func agentTransport(ctx context.Context, args []string, dir string, server bool, exchange func(*os.File, *os.File) (string, error)) (string, error) {
	exe, err := resolveAgentCLI(args[0])
	if err != nil {
		return "", fmt.Errorf("请安装 %s 并加入 PATH：%w", args[0], err)
	}
	args[0] = exe
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("访问项目目录失败：%w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("项目路径不是目录")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	in, writer, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer in.Close()
	defer writer.Close()
	reader, out, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer reader.Close()
	defer out.Close()
	diagnostics, diag, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer diag.Close()
	defer diagnostics.Close()
	desktop, _ := ctx.Value(usageDesktopKey{}).(*uint16)
	job, pi, err := launchManaged(args[0], windows.ComposeCommandLine(args), dir, desktop, os.Environ(), in, out, diag)
	if err != nil {
		return "", fmt.Errorf("启动失败：%w", err)
	}
	defer windows.CloseHandle(pi.Process)
	diag.Close()
	hint := make(chan string, 1)
	go func() {
		var tail diagnosticTail
		_, _ = io.Copy(&tail, diagnostics)
		hint <- tail.summary()
	}()
	in.Close()
	out.Close()
	done := make(chan struct{})
	closed := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-done:
		}
		windows.CloseHandle(job)
		close(closed)
	}()
	body, exchangeErr := exchange(reader, writer)
	writer.Close()
	if !server && exchangeErr == nil {
		_, err = windows.WaitForSingleObject(pi.Process, windows.INFINITE)
	}
	close(done)
	<-closed
	summary := <-hint
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if exchangeErr != nil {
		return "", fmt.Errorf("%w%s", exchangeErr, summary)
	}
	if err != nil {
		return "", err
	}
	if !server {
		var code uint32
		if err = windows.GetExitCodeProcess(pi.Process, &code); err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("调用失败（退出码 %d）%s", code, summary)
		}
	}
	return body, nil
}

// start 在原生后台登记任务，异步执行并将事件交回会话管理循环。
func (sessions agentSessions) start(q agentRequest, dir string, dispatch func(func()), publish func(agentEvent)) error {
	if err := q.validate(dir); err != nil {
		return err
	}
	if sessions[q.ID] != nil {
		return fmt.Errorf("该会话正在运行")
	}
	// 发出首个模型请求前确认所选团队程序齐全，避免协作中途因缺少 CLI 失败。
	for _, name := range []string{q.Lead, q.Helper, q.Second} {
		if name == "" {
			continue
		}
		if _, err := resolveAgentCLI(agentArgs(name)[0]); err != nil {
			return fmt.Errorf("未找到 %s，请安装官方 %s 并加入 PATH", name, agentArgs(name)[0])
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	job := &agentJob{parallel: q.parallel, project: q.Project, dir: dir, cancel: cancel, decisions: make(chan string, 1)}
	sessions[q.ID] = job
	go func() {
		defer cancel()
		var changes *roundChanges
		emit := func(event agentEvent) {
			// 并行协作不混合展示两个提供方的增量文本，完整回复由编排层按角色交付。
			if q.parallel && event.Agent != q.Lead && (event.Delta != "" || event.Activity != "" && event.ActivityItem == nil) {
				return
			}
			if ctx.Err() == context.DeadlineExceeded && event.Done {
				event = agentEvent{ID: q.ID, Agent: event.Agent, Stage: "超时", Body: "调用超过 30 分钟", Done: true, Failed: true}
			}
			dispatch(func() {
				if sessions[q.ID] != job || job.stopping && !event.Done && event.Stat == nil {
					return
				}
				if event.Done {
					if job.stopping {
						event = agentEvent{ID: q.ID, Agent: event.Agent, Stage: "已停止", Done: true}
					}
					event.changes = changes
					delete(sessions, q.ID)
				}
				publish(event)
			})
		}
		// 每个阶段独立记账，协作时只有最终汇总的 Codex 可以使用用户选择的写入权限。
		assigned := false
		call := func(ctx context.Context, name, dir, prompt string) (answer string, callErr error) {

			stage := "回答"
			if q.Compact {
				stage = "压缩上下文"
			}
			if q.Helper != "" {
				stage = "协作"
				if name == q.Lead {
					stage = "汇总"
					if !assigned {
						stage = "分派"
						assigned = true
					}
				}
			}
			stat := callStat{resumed: q.Thread != "", Agent: name, Model: q.choice(name), Stage: stage}
			started := time.Now()
			var meter *codexTokens
			defer func() {
				stat.At = time.Now().UnixMilli()
				stat.Millis = time.Since(started).Milliseconds()
				stat.Failed = callErr != nil
				if meter != nil {
					stat.ContextSize = meter.ModelContextWindow
					if meter.Last != nil {
						stat.ContextUsed = meter.Last.Total
					}
					if meter.Total != nil {
						if q.Thread == "" {
							stat.Tokens = meter.Total.difference(tokenCount{})
						} else if q.baseline != nil {
							stat.Tokens = meter.Total.difference(*q.baseline)
						}
					}
				}
				emit(agentEvent{ID: q.ID, Agent: name, Stat: &stat, Meter: meter, Model: stat.Model})
			}()
			args, err := sessionArgs(name, q)
			if err != nil {
				return "", err
			}
			if q.Helper == "" && name != "Codex" {
				defer func() {
					if callErr != nil {
						stat.USD = nil
						return
					}
					if q.Thread != "" && q.Thread != stat.nativeID {
						stat.USD = nil
						stat.Tokens = nil
						answer = ""
						callErr = fmt.Errorf("未能确认原会话，已停止，请新建会话或交接")
						return
					}
					if nativeUUID.MatchString(stat.nativeID) {
						emit(agentEvent{ID: q.ID, Agent: name, Thread: stat.nativeID})
					}
				}()
			}
			switch name {
			case "Antigravity":
				if q.AgyModel != "" {
					args = append(args, "--model", q.AgyModel)
				}
				return agentTransport(ctx, args, dir, false, func(r, w *os.File) (string, error) { return agyTurn(r, w, q, prompt, &stat, emit) })
			case "Claude Code":
				if q.ClaudeModel != "" {
					args = append(args, "--model", q.ClaudeModel)
				}
				body, err := runAgentCLI(ctx, args, dir, prompt)
				if err != nil {
					return "", err
				}
				return parseClaude(body, &stat)
			default:
				turn := q
				turn.Write = q.canWrite(name, stage)
				if turn.Write {
					before := boundedTree(ctx, dir)
					reports, record := changeReports(dir)
					turn.report = record
					if ctx.Err() != nil {
						return "", ctx.Err()
					}
					started = time.Now()
					defer func() {
						after := boundedTree(context.Background(), dir)
						changes = compareRound(dir, q, before, after)
						for path, pair := range changes.files {
							pair.verified = reports(path, pair)
						}
					}()
				}
				return agentTransport(ctx, args, dir, true, func(r, w *os.File) (string, error) {
					return codexTurn(ctx, r, w, turn, dir, prompt, job.decisions, func(e agentEvent) {
						if e.Meter != nil {
							meter = e.Meter
							return
						}
						if e.Model != "" {
							stat.Model = e.Model
						}
						emit(e)
					})
				})
			}
		}
		runAgentFlow(ctx, q, dir, call, emit)
	}()
	return nil
}
