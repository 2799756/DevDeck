package main

import (
	"context"
	"fmt"
	"golang.org/x/sys/windows"
	"io"
	"os"
	"path/filepath"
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

type agentExitError struct {
	code    uint32
	summary string
}

// Error 保留原有的退出提示，登录检测等调用方可直接读取退出码。
func (e *agentExitError) Error() string {
	return fmt.Sprintf("调用失败（退出码 %d）%s", e.code, e.summary)
}

// agentTransport 建立独立作业和双向管道，取消时回收整个进程树。
func agentTransport(ctx context.Context, args []string, dir string, server bool, exchange func(*os.File, *os.File) (string, error)) (string, error) {
	exe, err := resolveAgentCLI(args[0])
	if err != nil {
		return "", fmt.Errorf("请安装 %s 并加入 PATH：%w", args[0], err)
	}
	args[0] = exe
	env := os.Environ()
	if pair, ok := ctx.Value(instanceContext{}).(instanceHomes); ok {
		switch strings.ToLower(filepath.Base(exe)) {
		case "codex.exe":
			if pair.codex == "" {
				return "", fmt.Errorf("未启用 Codex 实例")
			}
			env = profileEnv(env, pair.codex)
		case "claude.exe":
			if pair.claude == "" {
				return "", fmt.Errorf("未启用 Claude Code 实例")
			}
			env = claudeEnv(env, pair.claude)
		}
	}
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
	job, pi, err := launchManaged(args[0], windows.ComposeCommandLine(args), dir, desktop, env, in, out, diag)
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
	} else if server && len(args) > 1 && args[1] == "acp" {
		// 给服务端短暂时间处理取消或 EOF，超时后仍由本次 Job 回收。
		_, _ = windows.WaitForSingleObject(pi.Process, 500)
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
			return body, &agentExitError{code: code, summary: summary}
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
	if q.usesAgy() && agyTerminalOpen.Load() {
		return fmt.Errorf("请先完成 Antigravity 账号操作")
	}
	// 发出首个模型请求前确认所选团队程序齐全，避免协作中途因缺少 CLI 失败。
	for _, name := range []string{q.Lead, q.Helper, q.Second} {
		if name == "" || name == "API" {
			continue
		}
		if _, err := resolveAgentCLI(agentArgs(name)[0]); err != nil {
			return fmt.Errorf("未找到 %s，请安装官方 %s 并加入 PATH", name, agentArgs(name)[0])
		}
	}
	if q.timeout == 0 {
		q.timeout = defaultIdleMinutes
	}
	ctx, cancelCause := context.WithCancelCause(withInstances(context.Background(), q.codex.Home, q.claude.Home))
	cancel := func() { cancelCause(context.Canceled) }
	job := &agentJob{profile: q.codex.Name, claude: q.claude.Name, parallel: q.parallel, project: q.Project, dir: dir, cancel: cancel, decisions: make(chan string, 1)}
	if (q.Lead == "Codex" || q.Lead == "Antigravity") && q.Helper == "" && !q.Compact {
		job.steer = make(chan steerInput, 1)
		q.steer = job.steer
	}
	job.agy = q.usesAgy()
	sessions[q.ID] = job
	go func() {
		defer cancel()
		q.idle = newAgentIdle(time.Duration(q.timeout)*time.Minute, cancelCause)
		defer q.idle.stop()
		var changes *roundChanges
		var pendingHint string
		emit := func(event agentEvent) {
			if event.Done {
				q.idle.stop()
			} else {
				q.idle.observe(event)
			}
			// 过程说明结束后释放本段的界面标记，避免吞掉真正的最终回答。
			if event.Agent == q.Lead && event.ActivityItem != nil && event.ActivityItem.Kind == "commentary" {
				pendingHint = ""
			}
			// 仅主模型的最终回复携带界面提示。
			if event.Agent == q.Lead && event.Delta != "" && !q.Compact {
				event.Delta = visibleDelta(&pendingHint, event.Delta)
				if event.Delta == "" {
					return
				}
			}
			// 并行协作不混合展示两个提供方的增量文本，完整回复由编排层按角色交付。
			if q.parallel && event.Agent != q.Lead && (event.Delta != "" || event.Activity != "" && event.ActivityItem == nil) {
				return
			}
			if context.Cause(ctx) == context.DeadlineExceeded && event.Done {
				event = agentEvent{ID: q.ID, Agent: event.Agent, Stage: "超时", Body: fmt.Sprintf("连续 %d 分钟无活动，任务已停止", q.timeout), Done: true, Failed: true}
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
		// 每个阶段独立记账，协作时只有最终汇总的主 Agent 继承写入权限。
		assigned := false
		// 在协议返回时截断模型耗时，进程回收和文件核对仍占用原任务槽位。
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
			var ended time.Time
			// 仅最终回答进入收尾，协作中的分派和子任务不改变会话状态。
			finish := func(body string, err error) (string, error) {
				ended = time.Now()
				if name == q.Lead && (stage == "回答" || stage == "汇总") && ctx.Err() == nil {
					emit(agentEvent{ID: q.ID, Agent: name, finish: &turnFinish{
						At: ended.UnixMilli(), Millis: ended.Sub(started).Milliseconds(),
						Checking: name != "API" && q.canWrite(name, stage),
					}})
				}
				return body, err
			}
			var meter *codexTokens
			defer func() {
				if ended.IsZero() {
					ended = time.Now()
				}
				stat.At = ended.UnixMilli()
				stat.Millis = ended.Sub(started).Milliseconds()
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
			if name == "API" {
				relay := q.relay
				relay.idle = q.idle
				return finish(relay.turn(ctx, prompt, &stat))
			}
			// 分派和协作阶段一律只读，只有主 Agent 的回答或汇总继承权限。
			turn := q
			turn.verifyTests = name == q.Lead && (stage == "回答" || stage == "汇总")
			if turn.Helper != "" {
				turn.Thread = ""
				turn.steer = nil
			}
			turn.Write = q.canWrite(name, stage)
			turn.Review = turn.Write && q.Review
			if !turn.Write {
				turn.Permission = ""
			}
			args, err := sessionArgs(name, turn)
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
					if nativeUUID.MatchString(stat.nativeID) || name == "Antigravity" && acpSessionID.MatchString(stat.nativeID) {
						emit(agentEvent{ID: q.ID, Agent: name, Thread: stat.nativeID})
					}
				}()
			}
			if turn.Write {
				// 原生工具回执只用于核实来源，整轮预览和撤销仍以本地快照为准。
				before := boundedTree(ctx, dir)
				var base string
				if q.autoStart != "" {
					base = roundBase(ctx, dir, q.autoStart, q.autoPrevious)
				}
				reports, record := changeReports(dir)
				turn.report = record
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				started = time.Now()
				defer func() {
					changes = compareRound(dir, q, before, boundedTree(context.Background(), dir))
					if q.autoStart != "" && callErr == nil {
						check, cancel := context.WithTimeout(context.Background(), 15*time.Second)
						defer cancel()
						changes.verifyRound(check, base)
					}
					for path, pair := range changes.files {
						pair.verified = reports(path, pair)
					}
				}()
			}
			switch name {
			case "Antigravity":
				if stage == "汇总" {
					// 协作可能持续很久，汇总进程启动前确保仍是分派时的登录。
					current, err := currentAgyAccount(ctx, dir)
					if err != nil {
						return "", err
					}
					if err = matchAgyAccount(q.agyProfile, current); err != nil {
						return "", err
					}
				}
				if !turn.Write || turn.Review || turn.Permission == "accept-edits" {
					root, err := agyRoot()
					if err != nil {
						return "", err
					}
					mode := "read"
					if turn.Review {
						mode = "review"
					} else if turn.Write {
						mode = turn.Permission
					}
					var cleanup func()
					args, cleanup, err = agyPolicyArgs(args, root, mode)
					if err != nil {
						return "", err
					}
					defer cleanup()
				}
				return agyTransport(ctx, args, dir, func(r, w *os.File) (string, error) {
					return finish(agyTurn(ctx, r, w, turn, dir, prompt, &stat, job.decisions, emit))
				})
			case "Claude Code":
				args = append(args, "--setting-sources", "user")
				role := q.claude.Role
				if turn.Write && !q.Plan && name == q.Lead {
					role = strings.TrimSpace(role + "\n" + taskGuidance)
				}
				// 只读任务也接收流式进度，避免长回复被当作空闲。
				for i, arg := range args {
					if arg == "--output-format" {
						args[i+1] = "stream-json"
						break
					}
				}
				args = append(args, "--verbose", "--include-partial-messages")
				if role != "" {
					args = append(args, "--append-system-prompt", role)
				}
				if q.ClaudeModel != "" {
					args = append(args, "--model", q.ClaudeModel)
				}
				return agentTransport(ctx, args, dir, false, func(r, w *os.File) (string, error) {
					sent := make(chan error, 1)
					go func() { _, err := io.WriteString(w, prompt); w.Close(); sent <- err }()
					answer, err := finish(claudeTaskStream(r, turn, &stat, emit))
					if err != nil {
						return "", err
					}
					return answer, <-sent
				})
			default:
				return agentTransport(ctx, args, dir, true, func(r, w *os.File) (string, error) {
					return finish(codexTurn(ctx, r, w, turn, dir, prompt, job.decisions, func(e agentEvent) {
						if e.Meter != nil {
							q.idle.observe(e)
							meter = e.Meter
							return
						}
						if e.Model != "" {
							stat.Model = e.Model
						}
						emit(e)
					}))
				})
			}
		}
		// 官方登录由本机共享，启动时再次核对，不能把排队的旧请求发给新账号。
		if job.agy {
			current, err := currentAgyAccount(ctx, dir)
			if err == nil {
				err = matchAgyAccount(q.agyProfile, current)
			}
			if err != nil {
				emit(agentEvent{ID: q.ID, Agent: "Antigravity", Stage: "失败", Body: err.Error(), Done: true, Failed: true})
				return
			}
			q.agyProfile = current
			emit(agentEvent{ID: q.ID, agyProfile: current})
		}
		runAgentFlow(ctx, q, dir, call, emit)
	}()
	return nil
}

// agyTransport 先让 ACP 发出取消通知，管道阻塞时仍在有限时间内回收本次作业进程树。
func agyTransport(ctx context.Context, args []string, dir string, exchange func(*os.File, *os.File) (string, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	managed, kill := context.WithCancel(context.WithoutCancel(ctx))
	defer kill()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(500*time.Millisecond, kill) })
	defer stop()
	body, err := agentTransport(managed, args, dir, true, exchange)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return body, err
}

type instanceContext struct{}
type instanceHomes struct{ codex, claude string }

// withInstances 将实例目录限定在独立进程树，避免并发任务串用。
func withInstances(ctx context.Context, codex, claude string) context.Context {
	return context.WithValue(ctx, instanceContext{}, instanceHomes{codex, claude})
}
