package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// liveAgent 仅服务一个本地会话，借出期间由当前轮次独占协议读写。
type liveAgent struct {
	idleSince      time.Time
	id             int
	diagnostic     string
	key            [32]byte
	thread         string
	provider, home string
	ctx            context.Context
	cancel         context.CancelFunc
	done           chan struct{}
	process        windows.Handle
	reader, writer *os.File
	timer          *time.Timer
	codex          *codexRPC
	meta           agentEvent
	acp            *acpClient
	session        acpSession
	warm           chan *acpClient
	warmIdentity   agyWarmIdentity
	agyModel       string
	agyEffort      string
	claude         *claudeStream
	sampling       bool
	predict        bool
}

var idleAgents = struct {
	sync.Mutex
	items    map[int]*liveAgent
	roots    map[*liveAgent]string
	removing map[string]bool
	stopped  bool
	warming  map[string]*agyWarmRequest
}{warming: make(map[string]*agyWarmRequest), items: make(map[int]*liveAgent), roots: make(map[*liveAgent]string), removing: make(map[string]bool)}

// logSlowAgentStep 只记录明显影响发送体验的慢步骤，不记录消息、配置和账号。
func logSlowAgentStep(id int, step string, start time.Time) {
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		log.Printf("会话 %d %s耗时 %dms", id, step, elapsed.Milliseconds())
	}
}

// liveKey 将启动配置与账号绑定，临时文件按内容比较，避免保存明文凭据。
func liveKey(dir string, q agentRequest, args []string) ([32]byte, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode([]any{dir, q.Project, q.Lead, q.Permission, q.Write, q.Review, q.Plan, q.browserMCP, q.predict})
	// 子线程追问时不再携带其他协作者的实例，只比较本进程实际使用的配置。
	// 登录或实例配置在原目录被替换时也重新握手。
	var files []string
	switch q.Lead {
	case "Codex":
		_ = enc.Encode([]any{q.Profile, q.codex, q.Model})
		shared, err := codexSharedHome(q.codex.Home)
		if err != nil {
			return [32]byte{}, err
		}
		_ = enc.Encode(shared)
		files = []string{filepath.Join(q.codex.Home, "auth.json"), filepath.Join(shared, "config.toml"), filepath.Join(shared, "AGENTS.md")}
		if shared != codexResourceHome(q.codex.Home) {
			files = append(files, filepath.Join(q.codex.Home, "config.toml"))
		}
	case "Antigravity":
		// 显式选择可在原会话更新，切回默认值时重建以免沿用旧配置。
		_ = enc.Encode([]any{q.agyProfile, q.agyHome, q.AgyModel != "", q.AgyEffort != ""})
		if q.agyHome != "" {
			identity, ok := profileWarmIdentity(q.agyHome)
			if !ok {
				return [32]byte{}, errAgyLogin
			}
			_ = enc.Encode(identity.file)
			_ = enc.Encode(identity.policy)
		}
	case "Claude Code":
		_ = enc.Encode([]any{q.ClaudeProfile, q.claude, q.ClaudeModel, q.ClaudeEffort})
		files = []string{filepath.Join(q.claude.Home, ".credentials.json"), filepath.Join(q.claude.Home, "settings.json")}
	}
	for _, file := range files {
		if info, err := os.Stat(file); err == nil {
			_ = enc.Encode([]int64{info.Size(), info.ModTime().UnixNano()})
		} else if !os.IsNotExist(err) {
			return [32]byte{}, fmt.Errorf("检查 Agent 配置失败：%w", err)
		} else {
			_ = enc.Encode(nil)
		}
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if q.Lead == "Claude Code" && arg == "--resume" && i+1 < len(args) && args[i+1] == q.Thread {
			i++
			continue
		}
		_ = enc.Encode(arg)
		if (q.Lead == "Claude Code" && arg == "--mcp-config" || q.Lead == "Antigravity" && arg == "--cli_dir_name") && i+1 < len(args) {
			i++
			path := args[i]
			if arg == "--cli_dir_name" && i >= 2 {
				path = filepath.Join(args[i-2], "antigravity-cli", path, "settings.json")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return [32]byte{}, fmt.Errorf("读取 Agent 临时配置失败：%w", err)
			}
			_ = enc.Encode(data)
		}
	}
	var key [32]byte
	copy(key[:], h.Sum(nil))
	return key, nil
}

// takeAgent 在锁内撤销回收定时器，避免旧定时器误关新轮次。
func takeAgent(id int) *liveAgent {
	idleAgents.Lock()
	defer idleAgents.Unlock()
	// 正式发送或关闭先于预热进程就绪时，禁止它随后占用同一会话。
	for home, r := range idleAgents.warming {
		if r.id == id {
			delete(idleAgents.warming, home)
		}
	}
	p := idleAgents.items[id]
	if p != nil {
		delete(idleAgents.items, id)
		p.timer.Stop()
		if p.sampling {
			p.cancel()
		}
	}
	return p
}

// forgetAgent 释放已归档、删除或更换配置的会话。
func forgetAgent(id int) {
	if p := takeAgent(id); p != nil {
		p.cancel()
	}
}

// drainAgents 在登录、切换账号或退出时回收相应进程，锁外等待临时文件清理。
func drainAgents(provider, home string) {
	idleAgents.Lock()
	if provider == "" || provider == "Antigravity" {
		for path := range idleAgents.warming {
			if home == "" || strings.EqualFold(home, path) {
				delete(idleAgents.warming, path)
			}
		}
		if home == "" {
			verifiedAgyProfiles.Clear()
		} else {
			verifiedAgyProfiles.Delete(home)
		}
	}
	if provider == "" {
		idleAgents.stopped = true
	}
	var pending []*liveAgent
	for id, p := range idleAgents.items {
		if provider != "" && (p.provider != provider || home != "" && !strings.EqualFold(home, p.home)) {
			continue
		}
		p.timer.Stop()
		delete(idleAgents.items, id)
		p.cancel()
		pending = append(pending, p)
	}
	idleAgents.Unlock()
	for _, p := range pending {
		<-p.done
	}
}

// park 将健康连接保留十分钟，限制空闲进程数量。
func (p *liveAgent) park(id int, ttl time.Duration) {
	idleAgents.Lock()
	defer idleAgents.Unlock()
	p.parkLocked(id, ttl)
}

// parkLocked 在连接池锁内登记回收定时器，防止借出与到期并发。
func (p *liveAgent) parkLocked(id int, ttl time.Duration) {
	if idleAgents.stopped || idleAgents.items[id] != nil {
		p.cancel()
		return
	}
	// 协作会不断产生新子线程，优先保留最近使用的连接。
	if len(idleAgents.items) >= 6 {
		var oldest *liveAgent
		var victim int
		for otherID, other := range idleAgents.items {
			if oldest == nil || other.idleSince.Before(oldest.idleSince) {
				oldest, victim = other, otherID
			}
		}
		delete(idleAgents.items, victim)
		oldest.timer.Stop()
		oldest.cancel()
	}
	p.idleSince = time.Now()
	idleAgents.items[id] = p
	var timer *time.Timer
	timer = time.AfterFunc(ttl, func() {
		idleAgents.Lock()
		defer idleAgents.Unlock()
		if idleAgents.items[id] == p && p.timer == timer {
			delete(idleAgents.items, id)
			p.cancel()
		}
	})
	p.timer = timer
}

type lockedAgentTree struct{}

// lockAgentTree 阻止移除期间新建连接，只关闭目标目录内空闲进程，等待 Job 释放句柄。
func lockAgentTree(ctx context.Context, dir string) (func(), error) {
	root := writeRoot(dir)
	if ctx.Value(lockedAgentTree{}) == root {
		return func() {}, nil
	}
	idleAgents.Lock()
	for path := range idleAgents.removing {
		if strings.HasPrefix(path, root) || strings.HasPrefix(root, path) {
			idleAgents.Unlock()
			return nil, fmt.Errorf("工作树正在清理")
		}
	}
	var pending []*liveAgent
	for p, path := range idleAgents.roots {
		if !strings.HasPrefix(path, root) {
			continue
		}
		if p.ctx.Err() == nil && idleAgents.items[p.id] != p {
			idleAgents.Unlock()
			return nil, fmt.Errorf("工作树仍有运行中的 Agent，请等待任务结束")
		}
		pending = append(pending, p)
	}
	idleAgents.removing[root] = true
	for _, p := range pending {
		if idleAgents.items[p.id] == p {
			delete(idleAgents.items, p.id)
			p.timer.Stop()
		}
		p.cancel()
	}
	idleAgents.Unlock()
	unlock := func() { idleAgents.Lock(); delete(idleAgents.removing, root); idleAgents.Unlock() }
	for _, p := range pending {
		select {
		case <-p.done:
		case <-ctx.Done():
			unlock()
			return nil, fmt.Errorf("等待工作树进程退出：%w", ctx.Err())
		}
	}
	return unlock, nil
}

// startLiveAgent 让受管 Job、桌面、临时配置和管道跟随连接存活。
func startLiveAgent(ctx context.Context, id int, args []string, dir string, release func()) (*liveAgent, error) {
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p := &liveAgent{id: id, ctx: life, cancel: cancel, done: make(chan struct{})}
	root := writeRoot(dir)
	idleAgents.Lock()
	for path := range idleAgents.removing {
		if strings.HasPrefix(root, path) {
			idleAgents.Unlock()
			cancel()
			if release != nil {
				release()
			}
			return nil, fmt.Errorf("工作树正在清理，请稍后再试")
		}
	}
	idleAgents.roots[p] = root
	idleAgents.Unlock()
	ready := make(chan error, 1)
	go func() {
		defer func() {
			idleAgents.Lock()
			delete(idleAgents.roots, p)
			close(p.done)
			idleAgents.Unlock()
		}()
		if release != nil {
			defer release()
		}
		_, err := managedAgentTransport(life, args, dir, true, p, func(r, w *os.File) (string, error) {
			p.reader, p.writer = r, w
			ready <- nil
			<-life.Done()
			return "", nil
		})
		if p.reader == nil {
			ready <- err
		}
	}()
	select {
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	case err := <-ready:
		if err != nil {
			cancel()
			return nil, err
		}
		return p, nil
	}
}

// matches 仅在尚未发送新消息时检查进程，发送失败后绝不自动重放。
func (p *liveAgent) matches(key [32]byte, thread string) bool {
	return thread != "" && p.thread == thread && p.key == key && p.alive()
}

// alive 检查空闲期间已退出但管道尚未回收的进程。
func (p *liveAgent) alive() bool {
	if p.ctx.Err() != nil {
		return false
	}
	state, err := windows.WaitForSingleObject(p.process, 0)
	return err == nil && state == uint32(windows.WAIT_TIMEOUT)
}

// liveAgentTurn 串行借用连接，取消、协议异常和原生编号异常均淘汰进程。
func liveAgentTurn(ctx context.Context, args []string, dir string, q agentRequest, prompt string, stat *callStat, decisions <-chan string, emit func(agentEvent), release func()) (string, error) {
	args = append([]string(nil), args...)
	exe, err := resolveAgentCLI(args[0])
	if err != nil {
		if release != nil {
			release()
		}
		return "", fmt.Errorf("查找 %s CLI 失败：%w", q.Lead, err)
	}
	args[0] = exe
	key, err := liveKey(dir, q, args)
	if err != nil {
		if release != nil {
			release()
		}
		return "", err
	}
	p := takeAgent(q.ID)
	if p != nil && p.warm != nil {
		if q.Lead == "Antigravity" && q.checkAgyOnStart != nil && p.ctx.Err() == nil {
			warmKey, keyErr := agyWarmKey(dir, q, args)
			if keyErr == nil && p.key == warmKey {
				emit(agentEvent{ID: q.ID, Agent: q.Lead, Activity: "正在启动"})
				err = p.adoptWarmAgy(ctx, func() (agyWarmIdentity, bool) { return profileWarmIdentity(q.agyHome) })
				if err != nil {
					p.cancel()
					<-p.done
					if release != nil {
						release()
					}
					return "", err
				}
			}
		}
		if p.acp == nil || !p.alive() {
			p.cancel()
			<-p.done
			p = nil
		} else {
			p.key = key
			p.warm = nil
			p.warmIdentity = agyWarmIdentity{}
		}
	} else if p != nil && !p.matches(key, q.Thread) {
		p.cancel()
		<-p.done
		p = nil
	}
	if p == nil {
		if q.Lead == "Antigravity" || q.Lead == "Codex" {
			emit(agentEvent{ID: q.ID, Agent: q.Lead, Activity: "正在启动"})
		}
		if q.Lead == "Claude Code" {
			args = append(args, "--input-format", "stream-json")
			if q.predict {
				probe, stop := context.WithTimeout(ctx, 4*time.Second)
				help, err := runAgentCLI(probe, []string{exe, "--help"}, dir, "")
				stop()
				q.predict = err == nil && strings.Contains(help, "--prompt-suggestions")
				if q.predict {
					args = append(args, "--prompt-suggestions", "true")
				}
			}
		}
		start := time.Now()
		p, err = startLiveAgent(ctx, q.ID, args, dir, release)
		logSlowAgentStep(q.ID, "创建 Agent 进程", start)
		if err != nil {
			return "", err
		}
		p.key = key
		p.predict = q.predict
		p.provider = q.Lead
		if q.Lead == "Codex" {
			p.home = q.codex.Home
		} else if q.Lead == "Claude Code" {
			p.home = q.claude.Home
		} else if q.Lead == "Antigravity" {
			p.home = q.agyHome
		}
	} else if release != nil {
		release()
	}
	stop := context.AfterFunc(ctx, p.cancel)
	if q.Lead == "Antigravity" && p.acp == nil {
		bound := q.agyProfile
		err = p.connectAgy(ctx, &q, dir, emit)
		if err == nil && bound != q.agyProfile {
			// 首轮核验后按实际账号绑定连接。
			p.key, err = liveKey(dir, q, args)
		}
	}
	var body string
	if err == nil {
		body, err = p.exchange(ctx, q, dir, prompt, stat, decisions, emit)
	}
	stop()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil || p.thread == "" || q.Thread != "" && p.thread != q.Thread && !stat.recovered {
		p.cancel()
		<-p.done
		if err == nil {
			err = fmt.Errorf("无法确认 Agent 原生会话")
		} else if ctx.Err() == nil && p.diagnostic != "" {
			if q.Lead == "Claude Code" && q.Thread != "" && claudeMissingSession(p.diagnostic) {
				stat.missingThread = true
			}
			err = fmt.Errorf("%w%s", err, p.diagnostic)
		}
		return "", err
	}
	p.park(q.ID, 10*time.Minute)
	return body, nil
}

// connectAgy 仅并行执行协议握手，身份通过前不打开线程或发送正文。
func (p *liveAgent) connectAgy(ctx context.Context, q *agentRequest, dir string, emit func(agentEvent)) error {
	ready := make(chan error, 1)
	go func() {
		start := time.Now()
		var err error
		p.acp, err = connectACP(p.ctx, p.reader, p.writer)
		logSlowAgentStep(q.ID, "ACP 握手", start)
		ready <- err
	}()
	if q.checkAgyOnStart != nil {
		start := time.Now()
		current, err := q.checkAgyOnStart(ctx, dir)
		logSlowAgentStep(q.ID, "Antigravity 登录检查", start)
		if err == nil {
			err = matchAgyAccount(q.agyProfile, current)
		}
		if err != nil {
			p.cancel()
			<-ready
			return err
		}
		if q.agyProfile != current {
			q.agyProfile = current
			emit(agentEvent{ID: q.ID, agyProfile: current})
		}
	}
	return <-ready
}

// awaitBaseline 允许 CLI 提前握手，但采集完写入基线并确认未取消后才能发送正文。
func (q agentRequest) awaitBaseline(ctx context.Context) error {
	if q.beforePrompt != nil {
		if err := q.beforePrompt(); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// exchange 只在连接首轮执行握手，每次都使用当前任务的权限回调与用量记录。
func (p *liveAgent) exchange(ctx context.Context, q agentRequest, dir, prompt string, stat *callStat, decisions <-chan string, emit func(agentEvent)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var err error
	// 仅在发送正文前交接，已经启动的轮次不会重新执行。
	if q.Thread != "" && !q.Compact && q.history != nil {
		q.onMissingThread = func() {
			q.Thread = ""
			stat.resumed, stat.recovered = false, true
			prompt = q.history.recoveryPrefix() + prompt
			emit(agentEvent{ID: q.ID, Agent: q.Lead, Activity: "正在向新会话交接上下文"})
		}
	}
	switch q.Lead {
	case "Codex":
		if p.codex == nil {
			p.codex, p.meta, err = openCodexThread(p.reader, p.writer, q, dir)
			if err != nil {
				return "", err
			}
			p.thread = p.meta.Thread
		}
		if err = q.awaitBaseline(ctx); err != nil {
			return "", err
		}
		return p.codex.runTurn(ctx, p.meta, q, dir, prompt, decisions, emit)
	case "Antigravity":
		start := time.Now()
		if len(q.images()) > 0 && !p.acp.caps.PromptCapabilities.Image {
			return "", fmt.Errorf("当前 Antigravity ACP 未声明图片支持")
		}
		if p.thread == "" {
			p.session, err = p.acp.openSession(dir, q)
			if err != nil {
				return "", err
			}
			p.thread = p.session.SessionID
			logSlowAgentStep(q.ID, "ACP 会话初始化", start)
		} else if p.agyModel != q.AgyModel || p.agyEffort != q.AgyEffort {
			p.session, err = p.acp.configureSession(p.session, q)
			if err != nil {
				return "", err
			}
			logSlowAgentStep(q.ID, "ACP 更新模型配置", start)
		}
		p.agyModel, p.agyEffort = q.AgyModel, q.AgyEffort
		if err = q.awaitBaseline(ctx); err != nil {
			return "", err
		}
		return p.acp.runSession(p.session, q, dir, prompt, stat, decisions, emit)
	case "Claude Code":
		if p.claude == nil {
			p.claude = &claudeStream{Scanner: bufio.NewScanner(p.reader)}
			p.claude.Buffer(make([]byte, 65536), 4<<20)
		}
		if err = q.awaitBaseline(ctx); err != nil {
			return "", err
		}
		msg := rpcFields{"type": "user", "message": rpcFields{"role": "user", "content": prompt}, "parent_tool_use_id": nil, "session_id": q.Thread}
		if err = json.NewEncoder(p.writer).Encode(msg); err != nil {
			return "", fmt.Errorf("发送 Claude Code 消息失败：%w", err)
		}
		emit(turnStarted(q.ID, "Claude Code"))
		body, err := readClaudeTurn(p.claude, q, stat, emit, true)
		if err == nil && !nativeUUID.MatchString(stat.nativeID) {
			return "", fmt.Errorf("Claude Code 未返回有效会话编号")
		}
		p.thread = stat.nativeID
		return body, err
	}
	return "", fmt.Errorf("不支持的 Agent")
}
