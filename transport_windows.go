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

// agentTransport 建立独立作业和双向管道，默认隔离到隐藏临时桌面防闪黑窗，取消时回收整个进程树。
func agentTransport(ctx context.Context, args []string, dir string, server bool, exchange func(*os.File, *os.File) (string, error)) (string, error) {
	return managedAgentTransport(ctx, args, dir, server, nil, exchange)
}

// managedAgentTransport 在 Job 生命周期内提供进程句柄，供复用前检查退出状态。
func managedAgentTransport(ctx context.Context, args []string, dir string, server bool, live *liveAgent, exchange func(*os.File, *os.File) (string, error)) (string, error) {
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
			shared, err := codexSharedHome(pair.codex)
			if err != nil {
				return "", err
			}
			if shared != pair.codex {
				if err := prepareCodexLoginHome(pair.codex, shared); err != nil {
					return "", fmt.Errorf("准备 Codex 公共资源失败：%w", err)
				}
				// 独立登录始终使用当前账号目录中的凭据，不继承公共密钥环设置。
				args = append([]string{exe, "-c", `cli_auth_credentials_store="file"`}, args[1:]...)
			}
			env = profileEnv(env, pair.codex)
		case "claude.exe":
			if pair.claude == "" {
				return "", fmt.Errorf("未启用 Claude Code 实例")
			}
			env = claudeEnv(env, pair.claude)
		}
	}
	if extra, ok := ctx.Value(extraEnvContext{}).([]string); ok && len(extra) > 0 {
		env = append(env, extra...)
	}
	// 最后应用独立账号环境，避免继承的 API 变量覆盖所选登录。
	if home := agyContextHome(ctx); home != "" {
		if !filepath.IsAbs(home) || !validDir(home) {
			return "", fmt.Errorf("Antigravity 账号目录不可用")
		}
		env = agyProfileEnv(env, home)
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
	if desktop == nil && ctx.Value(interactiveDesktopKey{}) == nil {
		var release func()
		ctx, release = queryDesktop(ctx)
		defer release()
		desktop, _ = ctx.Value(usageDesktopKey{}).(*uint16)
	}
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
	if live != nil {
		live.process = pi.Process
	}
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
	if live != nil {
		// Job 关闭后等待进程实际退出，确保工作树目录句柄已释放。
		_, _ = windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		live.diagnostic = summary
	}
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

// start 确认连接和账号就绪后登记任务，异步执行并将事件交回会话管理循环。
func (sessions agentSessions) start(q agentRequest, dir string, dispatch func(func()), publish func(agentEvent)) error {
	if err := q.validate(dir); err != nil {
		return err
	}
	if sessions[q.ID] != nil {
		return fmt.Errorf("该会话正在运行")
	}
	if q.usesAgy() && (isAgyGoogleID(q.agyProfile) || q.agyHome != "") {
		if !isAgyGoogleID(q.agyProfile) || !filepath.IsAbs(q.agyHome) || filepath.Base(q.agyHome) != q.agyProfile {
			return fmt.Errorf("Antigravity 独立账号目录与会话不符，请重新登录")
		}
	}
	// 发出首个模型请求前确认所选团队程序齐全，避免协作中途因缺少 CLI 失败。
	for _, name := range []string{q.Lead, q.Helper, q.Second} {
		if name == "" || name == "API" {
			continue
		}
		if _, err := resolveAgentCLI(agentArgs(name)[0]); err != nil {
			return fmt.Errorf("暂时无法使用 %s，请在 Agent 管理中重新连接", name)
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
	if q.createSubtasks != nil {
		create := q.createSubtasks
		q.spawnSubtasks = func(spawnCtx context.Context, specs []subtaskSpec) []int {
			res := make(chan []int, 1)
			dispatch(func() {
				if sessions[q.ID] != job || job.stopping {
					res <- nil
					return
				}
				ids := create(specs)
				res <- ids
				if len(ids) > 0 {
					publish(agentEvent{ID: q.ID, subtasks: ids})
				}
			})
			select {
			case ids := <-res:
				return ids
			case <-spawnCtx.Done():
				return nil
			}
		}
	}
	go func() {
		defer cancel()
		q.idle = newAgentIdle(time.Duration(q.timeout)*time.Minute, cancelCause)
		defer q.idle.stop()
		var changes *roundChanges
		// 登录、CLI 初始化与只读快照可重叠，缓冲结果允许启动失败时直接退出。
		var snapshot <-chan treeImage
		startSnapshot := func(ctx context.Context, dir string, id int) <-chan treeImage {
			result := make(chan treeImage, 1)
			go func() {
				start := time.Now()
				tree := boundedTree(ctx, dir)
				logSlowAgentStep(id, "准备项目快照", start)
				result <- tree
			}()
			return result
		}
		var pendingHint string
		var mask secretMask
		emit := func(event agentEvent) {
			if event.Done && event.ID == q.ID {
				q.idle.stop()
			} else {
				q.idle.observe(event)
			}
			// 密钥可能跨增量分片，等完整回复脱敏后再展示。
			if mask.active() {
				if event.Delta != "" && !event.Done && event.ActivityItem == nil && event.Stat == nil && event.Interaction == nil && event.Approval == "" {
					return
				}
				event.Delta = ""
				event.Body = mask.clean(event.Body)
				event.title = mask.clean(event.title)
				event.nativeTitle = mask.clean(event.nativeTitle)
				event.Activity = mask.clean(event.Activity)
				if event.ActivityItem != nil {
					item := *event.ActivityItem
					item.Title = mask.clean(item.Title)
					item.Detail = mask.clean(item.Detail)
					event.ActivityItem = &item
				}
			}
			// 过程说明结束后释放本段的界面标记，避免吞掉真正的最终回答。
			if event.ID == q.ID && event.Agent == q.Lead && event.ActivityItem != nil && event.ActivityItem.Kind == "commentary" {
				pendingHint = ""
			}
			// 仅主模型的最终回复携带界面提示。
			if event.ID == q.ID && event.Agent == q.Lead && event.Delta != "" && !q.Compact {
				event.Delta = visibleDelta(&pendingHint, event.Delta)
				if event.Delta == "" {
					return
				}
			}
			// 并行协作不混合展示两个提供方的增量文本，持久子线程事件独立路由到各自会话。
			if q.parallel && event.ID == q.ID && event.Agent != q.Lead && (event.Delta != "" || event.Activity != "" && event.ActivityItem == nil) {
				return
			}
			if context.Cause(ctx) == context.DeadlineExceeded && event.Done {
				event = agentEvent{ID: event.ID, Agent: event.Agent, Stage: "超时", Body: fmt.Sprintf("连续 %d 分钟无活动，任务已停止", q.timeout), Done: true, Failed: true}
			}
			dispatch(func() {
				if sessions[q.ID] != job || job.stopping && !event.Done && event.Stat == nil {
					return
				}
				if event.Done && event.ID == q.ID {
					if job.stopping {
						event = agentEvent{ID: q.ID, Agent: event.Agent, Stage: "已停止", Done: true}
					}
					event.predict = q.predict && !mask.active()
					event.changes = changes
					delete(sessions, q.ID)
				} else if event.Done && job.stopping {
					event = agentEvent{ID: event.ID, Agent: event.Agent, Stage: "已停止", Done: true}
				}
				publish(event)
			})
		}
		// 每个阶段独立记账，协作时只有最终汇总的主 Agent 继承写入权限。
		assigned := false
		// 同一会话只允许一个待处理请求，取消时回收对应的空闲计时。
		askSecret := func(r *secretRequest) {
			dispatch(func() {
				if sessions[q.ID] != job || job.stopping || r.ctx.Err() != nil {
					if job.secret == r {
						job.secret = nil
					}
					q.idle.activity(r.ID, false)
					return
				}
				if job.secret != nil {
					r.reply <- secretGrant{}
					return
				}
				job.secret = r
				q.idle.activity(r.ID, true)
			})
		}
		// 在协议返回时截断模型耗时，进程回收和文件核对仍占用原任务槽位。
		call := func(ctx context.Context, name, dir, prompt string) (answer string, callErr error) {
			childID := subtaskTarget(ctx)
			childMode := childID > 0
			targetID := q.ID
			if childMode {
				targetID = childID
			}
			stage := "回答"
			if q.Compact {
				stage = "压缩上下文"
			}
			if q.Helper != "" {
				stage = "协作"
				if !childMode && name == q.Lead {
					stage = "汇总"
					if !assigned {
						stage = "分派"
						assigned = true
					}
				}
			}
			resumed := !childMode && (q.Thread != "" || stage == "汇总" && q.summaryThread != "")
			stat := callStat{resumed: resumed, Agent: name, Model: q.choice(name), Stage: stage}
			started := time.Now()
			// 每个并行调用单独记录协议起点，避免把进程启动和握手计入工作耗时。
			forward := emit
			var firstText time.Time
			emit := func(e agentEvent) {
				if !e.workStart.IsZero() {
					started = e.workStart
					firstText = started
				}
				if e.Delta != "" && !firstText.IsZero() {
					logSlowAgentStep(targetID, name+" 请求发出至首段文本", firstText)
					firstText = time.Time{}
				}
				forward(e)
			}
			var ended time.Time
			// 启动失败时没有模型工作时间，收尾与用量采用同一个截止点。
			workMillis := func() int64 {
				if started.IsZero() {
					return 0
				}
				return ended.Sub(started).Milliseconds()
			}
			// 仅最终回答和持久子线程进入收尾，分派和无子线程协作不改变主会话状态。
			finish := func(body string, err error) (string, error) {
				ended = time.Now()
				if (childMode || name == q.Lead && (stage == "回答" || stage == "汇总")) && ctx.Err() == nil {
					emit(agentEvent{ID: targetID, Agent: name, finish: &turnFinish{
						At: ended.UnixMilli(), Millis: workMillis(),
						Checking: !childMode && name != "API" && q.canWrite(name, stage),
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
				stat.Millis = workMillis()
				stat.Failed = callErr != nil
				if meter != nil {
					stat.ContextSize = meter.ModelContextWindow
					if meter.Last != nil {
						stat.ContextUsed = meter.Last.Total
					}
					if meter.Total != nil {
						if !stat.resumed {
							stat.Tokens = meter.Total.difference(tokenCount{})
						} else if q.baseline != nil {
							stat.Tokens = meter.Total.difference(*q.baseline)
						}
					}
				}
				emit(agentEvent{ID: targetID, Agent: name, Stat: &stat, Meter: meter, Model: stat.Model})
			}()
			if name == "API" {
				relay := q.relay
				relay.idle = q.idle
				if q.secretAPI {
					relay.grant = (&secretScope{ctx: ctx, ask: askSecret, api: true}).request
					relay.backup = nil
				}
				return finish(relay.turn(ctx, prompt, &stat))
			}
			// 分派和协作阶段一律只读，持久子线程以独立只读会话运行并保留原生线程供后续直接追问。
			turn := q
			turn.ID = targetID
			prompt = turn.prepareReply(stage, prompt)
			turn.verifyTests = !childMode && name == q.Lead && (stage == "回答" || stage == "汇总")
			decisions := job.decisions
			if childMode {
				turn.Lead = name
				turn.Helper = ""
				turn.Second = ""
				turn.Thread = ""
				turn.steer = nil
				turn.Write = false
				turn.Review = false
				turn.Permission = ""
				turn.Plan = false
				decisions = nil
			} else {
				if stage == "汇总" {
					// 汇总与独立回答共用主线程，分派和无子线程的协作者始终临时运行。
					turn.Helper, turn.Second, turn.Thread = "", "", q.summaryThread
					turn.steer = nil
				} else if turn.Helper != "" {
					turn.Thread = ""
					turn.steer = nil
				}
				turn.Write = q.canWrite(name, stage)
				turn.Review = turn.Write && q.Review
				if !turn.Write {
					turn.Permission = ""
				}
				if !q.remote && (stage == "汇总" || q.Helper == "") && !q.Compact && !q.Plan && name == q.Lead {
					turn.browserMCP = currentBrowserMCP(q.Project)
					if turn.browserMCP != nil {
						if !childMode {
							scope := &secretScope{history: q.history, historyOnly: stage == "汇总", readOnly: !turn.Write, ctx: ctx, mask: &mask, ask: askSecret}
							defer bindSecretScope(turn.browserMCP, q.ID, scope)()
						}
						if turn.Write {
							defer setBrowserAgentOverlay(false, "")
						}
					}
				}
			}
			args, err := sessionArgs(name, turn)
			if err != nil {
				return "", err
			}
			if turn.Helper == "" && name != "Codex" {
				defer func() {
					if callErr != nil {
						stat.USD = nil
						return
					}
					if turn.Thread != "" && turn.Thread != stat.nativeID && !stat.recovered {
						stat.USD = nil
						stat.Tokens = nil
						answer = ""
						callErr = fmt.Errorf("未能确认原会话，已停止，请新建会话或切换到本地历史")
						return
					}
					if nativeUUID.MatchString(stat.nativeID) || name == "Antigravity" && acpSessionID.MatchString(stat.nativeID) {
						emit(agentEvent{ID: targetID, Agent: name, Thread: stat.nativeID})
					}
				}()
			}
			keep := turn.Helper == "" && !turn.Compact
			if turn.Write {
				// 原生工具回执只用于核实来源，整轮预览和撤销仍以本地快照为准。
				if snapshot == nil {
					snapshot = startSnapshot(ctx, dir, targetID)
				}
				var before treeImage
				var base string
				reports, record := changeReports(dir)
				turn.report = record
				ready := false
				turn.beforePrompt = func() error {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case before = <-snapshot:
						snapshot = nil
					}
					if q.autoStart != "" {
						base = roundBase(ctx, dir, q.autoStart, q.autoPrevious)
					}
					ready = ctx.Err() == nil
					return ctx.Err()
				}
				if !keep {
					if err := turn.beforePrompt(); err != nil {
						return "", err
					}
				}
				started = time.Now()
				defer func() {
					if !ready {
						return
					}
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
			if keep {
				started = time.Time{}
			}
			if turn.Compact {
				forgetAgent(turn.ID)
			}
			var release func()
			switch name {
			case "Antigravity":
				ctx := withAgyHome(ctx, q.agyHome)
				if stage == "汇总" {
					// 协作可能持续很久，汇总前确认账号目录仍属于分派时的身份。
					current, err := agyTurnAccount(ctx, dir)
					if err != nil {
						return "", err
					}
					if err = matchAgyAccount(q.agyProfile, current); err != nil {
						return "", err
					}
				}
				args, release, err = agyLaunchArgs(args, turn)
				if err != nil {
					return "", err
				}
				if keep {
					return finish(liveAgentTurn(ctx, args, dir, turn, prompt, &stat, decisions, emit, release))
				}
				if release != nil {
					defer release()
				}
				return agyTransport(ctx, args, dir, func(r, w *os.File) (string, error) {
					return finish(agyTurn(ctx, r, w, turn, dir, prompt, &stat, decisions, emit))
				})
			case "Claude Code":
				args = append(args, "--setting-sources", "user")
				if turn.browserMCP != nil {
					if mcpFile, cleanup, err := writeClaudeBrowserMCPConfig(turn.browserMCP); err == nil && mcpFile != "" {
						release = cleanup
						args = append(args, "--mcp-config", mcpFile)
						if turn.browserMCP.SecretOnly {
							tools := "mcp__orvix_browser__handoff_read"
							if stage != "汇总" {
								tools += ",mcp__orvix_browser__request_secret"
							}
							args = append(args, "--allowedTools", tools)
						}
					} else {
						turn.browserMCP = nil
					}
				}
				role := turn.claude.Role
				if hint := browserMCPInstruction(turn.browserMCP); hint != "" {
					role = strings.TrimSpace(role + "\n" + hint)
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
				if keep {
					return finish(liveAgentTurn(ctx, args, dir, turn, prompt, &stat, decisions, emit, release))
				}
				if release != nil {
					defer release()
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
				turnCtx := ctx
				if turn.browserMCP != nil {
					mcpArgs, mcpEnv := codexBrowserMCPArgs(turn.browserMCP)
					args = append(args, mcpArgs...)
					if len(mcpEnv) > 0 {
						turnCtx = withExtraEnv(ctx, mcpEnv)
					}
				}
				observe := func(e agentEvent) {
					if e.Meter != nil {
						q.idle.observe(e)
						meter = e.Meter
						return
					}
					if len(e.limits) > 0 {
						e.ID = q.ID
					}
					if e.Model != "" {
						stat.Model = e.Model
					}
					emit(e)
				}
				if keep {
					return finish(liveAgentTurn(turnCtx, args, dir, turn, prompt, &stat, decisions, observe, nil))
				}
				return agentTransport(turnCtx, args, dir, true, func(r, w *os.File) (string, error) {
					return finish(codexTurn(ctx, r, w, turn, dir, prompt, decisions, observe))
				})
			}
		}
		// 新会话并行握手与登录检查，已绑定的直接追问仅在重连时核验。
		// 排队、协作、压缩和未绑定的旧线程仍在分派前核验。
		newAgy := q.Lead == "Antigravity" && q.Helper == "" && q.Second == "" && !q.Compact && !q.waited && q.Thread == ""
		if newAgy || q.canReuseAgyLogin() {
			q.checkAgyOnStart = agyTurnAccount
		} else if job.agy {
			// 单人可写回答并行读取登录和项目基线，两者就绪后才向模型发出请求。
			if !q.Compact && q.canWrite("Antigravity", "回答") {
				snapshot = startSnapshot(ctx, dir, q.ID)
			}
			start := time.Now()
			current, err := agyTurnAccount(withAgyHome(ctx, q.agyHome), dir)
			logSlowAgentStep(q.ID, "Antigravity 登录检查", start)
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

// agyTransport 取消时先发 ACP 取消通知再在有限时间内回收进程树，隐藏桌面由 agentTransport 统一隔离。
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

type interactiveDesktopKey struct{}

// withInteractiveDesktop 允许需要唤起默认浏览器的登录授权流程继续使用当前用户桌面。
func withInteractiveDesktop(ctx context.Context) context.Context {
	return context.WithValue(ctx, interactiveDesktopKey{}, true)
}

type instanceContext struct{}
type instanceHomes struct{ codex, claude string }
type extraEnvContext struct{}

// withExtraEnv 仅向当前子进程注入临时环境变量（如本次内置浏览器 MCP 令牌）。
func withExtraEnv(ctx context.Context, env []string) context.Context {
	return context.WithValue(ctx, extraEnvContext{}, env)
}

// withInstances 将实例目录限定在独立进程树，避免并发任务串用。
func withInstances(ctx context.Context, codex, claude string) context.Context {
	return context.WithValue(ctx, instanceContext{}, instanceHomes{codex, claude})
}
