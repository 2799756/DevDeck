package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

//go:embed workbench/assets
var workbenchFiles embed.FS

type workspaceProject struct {
	Group, FixedContext           string
	LastUsed                      int64
	DefaultModels, DefaultEfforts map[string]string
	ID                            string
	Name                          string
}

type workspaceState struct {
	LogDraft string `json:",omitempty"`
	dirs     map[string]string
	Projects []workspaceProject
	Select   string
	Activate bool
}

// workspacePacket 包含项目摘要和当前选中的会话，不传递运行环境。
type instanceCatalog struct {
	Models []codexModel
	Error  string
}
type profileStatus struct {
	agentHealth
	Checking bool
	Checked  string
}
type workspacePacket struct {
	Relays                  []relayInfo
	RelayError, RelayNotice string
	RelaySeq                int64
	RelayBusy               bool
	ClaudeError             string
	Configs, Allowed        agentProfiles
	Health                  map[string]profileStatus
	Running                 map[string]int
	Changed                 int64
	ChangeError             string
	Profiles                []string
	ProfileError            string
	InstanceReady           bool
	Catalogs                map[string]instanceCatalog
	DailyBuckets            []dailyBucket `json:",omitempty"`
	Diagnostics             []cliDiagnostic
	Diagnosing              bool
	Dark, HasFork           bool
	Openers                 []openerInfo
	Desktop                 *desktopSnapshot `json:",omitempty"`
	MissingCLI              []string
	MentionProject          string
	MentionQuery            string
	MentionFiles            []string
	MentionDirs             []string
	Review                  *reviewView
	Stars, AgyModels        []string
	AgyError                string
	Limits                  []allowance
	ProfileLimits           map[string][]allowance
	Rows                    []reportRow
	Checking                bool
	Delta                   string `json:",omitempty"`
	Limit                   int
	ProcessedSend           int64
	State                   workspaceState
	Chats                   []chatSession
	Selected                int
	Models                  []codexModel
	Notice, ModelError      string
}

// 工作台生命周期和待发送快照均由 deck.mu 保护。
var workspaceUpdates chan workspaceState

// updateWorkbenchLocked 合并尚未发送的项目变动，仅传递界面需要的字段。
func updateWorkbenchLocked(selected string, activate bool, excerpts ...string) {
	var excerpt string
	if len(excerpts) > 0 {
		excerpt = excerpts[0]
	}
	if workspaceUpdates == nil {
		return
	}
	select {
	case prev := <-workspaceUpdates:
		if !activate {
			selected, activate, excerpt = prev.Select, prev.Activate, prev.LogDraft
		}
	default:
	}
	state := workspaceState{dirs: make(map[string]string), Projects: make([]workspaceProject, 0, len(deck.projects)), Select: selected, Activate: activate, LogDraft: excerpt}
	for _, p := range deck.projects {
		state.dirs[p.ID] = p.Dir
		state.Projects = append(state.Projects, workspaceProject{ID: p.ID, Name: p.Name, Group: p.Group, LastUsed: p.LastUsed, FixedContext: p.FixedContext, DefaultModels: p.DefaultModels, DefaultEfforts: p.DefaultEfforts})
	}
	workspaceUpdates <- state
}

// closeWorkbench 主窗口退出时结束快照流，让会话循环释放资源。
func closeWorkbench() {
	if deck == nil {
		return
	}
	deck.mu.Lock()
	defer deck.mu.Unlock()
	if workspaceUpdates != nil {
		close(workspaceUpdates)
		workspaceUpdates = nil
	}
}

// workbenchWindow 连接会话事件循环与本地广播器。
type workbenchWindow struct {
	commands chan chatCommand
	packets  chan workspacePacket
	done     chan struct{}
}

// preserveActivation 合并快照时保留尚未交付的打开请求，以最后一次主动选择为准。
func (state *workspaceState) preserveActivation(previous workspaceState) {
	if !state.Activate && previous.Activate {
		state.Activate = true
		state.Select = previous.Select
		state.LogDraft = previous.LogDraft
	}
}

// enqueue 仅保留最新快照，复制正在展示的消息以便广播时后台仍可更新历史。
func (win *workbenchWindow) enqueue(packet workspacePacket) {
	select {
	case previous := <-win.packets:
		if packet.Delta != "" {
			previous.appendDelta(packet.Selected, packet.Delta)
			win.packets <- previous
			return
		}
		packet.State.preserveActivation(previous.State)
	default:
	}
	packet.Stars = append([]string(nil), packet.Stars...)
	for i := range packet.Chats {
		if len(packet.Chats[i].Messages) > 0 {
			packet.Chats[i].Messages = append([]chatMessage(nil), packet.Chats[i].Messages...)
		}
	}
	win.packets <- packet
}

// runWorkspaceLoop 串行处理项目变更、窗口重连和 Agent 事件，窗口生命周期独立于会话。
func runWorkspaceLoop(store *chatStore, err error, updates <-chan workspaceState, open func() (*workbenchWindow, error), modelsForWindow func(context.Context) ([]codexModel, error)) {
	if store.db != nil {
		store.db.SetMaxIdleConns(1)
		defer store.db.Close()
	}
	var packet workspacePacket
	if store.file != "" {
		if store.loadRelays() != nil {
			packet.RelayError = "无法解密 API 账号，请检查当前 Windows 用户。已禁止覆盖。"
		}
		packet.Relays = store.relayList()
	}
	if modelsForWindow == nil {
		if e := store.loadInstances(); e != nil {
			packet.ProfileError = e.Error()
		}
	}
	packet.InstanceReady = store.managed
	packet.ClaudeError = store.claudeError
	packet.Allowed = store.allowed
	health := map[string]profileStatus{}
	syncProfiles := func() {
		packet.Configs = store.profiles
		packet.Profiles = nil
		for _, p := range store.profiles {
			if !p.Claude && !p.Disabled {
				packet.Profiles = append(packet.Profiles, p.Name)
			}
		}
	}
	syncProfiles()

	dir := filepath.Dir(store.file)
	favorites := filepath.Join(dir, "model-stars.json")
	if raw, e := os.ReadFile(favorites); e == nil {
		_ = json.Unmarshal(raw, &packet.Stars)
	}
	reporting := false
	querying := false
	if err != nil {
		packet.Notice = "读取历史失败，原文件已保留，本次暂停保存"
		go warn(err)
	} else if store.skippedSessions > 0 {
		packet.Notice = fmt.Sprintf("已跳过 %d 条异常会话，原文件已保留，其余会话可正常使用", store.skippedSessions)
	}
	writable := err == nil
	homes := func() instanceHomes {
		var homes instanceHomes
		for _, p := range store.profiles {
			if !p.Disabled {
				if p.Claude && homes.claude == "" {
					homes.claude = p.Home
				}
				if !p.Claude && homes.codex == "" {
					homes.codex = p.Home
				}
			}
		}
		return homes
	}
	base := homes()
	loopCtx, cancelLoop := context.WithCancel(context.Background())
	profileContext := func(h instanceHomes) (context.Context, context.CancelFunc) {
		return context.WithCancel(withInstances(loopCtx, h.codex, h.claude))
	}
	profileCtx, cancelProfiles := profileContext(base)
	helper := newCodexHelper(profileCtx, 30*time.Second, startCodexProbe(dir))
	defer func() { cancelProfiles(); cancelLoop(); <-helper.done }()
	if modelsForWindow == nil {
		modelsForWindow = helper.models
	}
	callbacks := make(chan func(), 64)
	shutdown := make(chan struct{})
	defer close(shutdown)
	defer func() {
		for _, round := range store.rounds {
			round.discard()
		}
	}()
	defer store.reconcile(nil)
	dispatch := func(f func()) {
		select {
		case callbacks <- f:
		case <-shutdown:
		}
	}
	probeCtx, stopProbes := context.WithCancel(context.Background())
	defer stopProbes()
	check := func(name string) {
		if health[name].Checking {
			return
		}
		p, err := store.profiles.resolve(name)
		if err != nil {
			health[name] = profileStatus{agentHealth: agentHealth{Login: err.Error()}}
			return
		}
		health[name] = profileStatus{Checking: true}
		go func() {
			ctx, cancel := context.WithTimeout(probeCtx, 20*time.Second)
			defer cancel()
			probe := probeCodex
			if p.Claude {
				probe = probeClaude
			}
			result, err := probe(ctx, filepath.Dir(store.file), p.Home)
			if err != nil && result.Login == "" {
				result.Login = "连接失败，请检查 CLI 和登录状态"
			}
			dispatch(func() {
				if health[name].Checking {
					health[name] = profileStatus{agentHealth: result, Checked: time.Now().Format("15:04:05")}
				}
			})
		}()
	}

	// 按实例保存模型，编辑另一实例时保留当前会话的目录。
	catalogs := map[string]instanceCatalog{}
	queries := map[string]context.CancelFunc{}
	versions := map[string]int{}
	clearCatalog := func(name string) {
		if cancel := queries[name]; cancel != nil {
			cancel()
			delete(queries, name)
		}
		versions[name]++
		delete(catalogs, name)
	}
	loadInstance := func(name string) {
		p, e := store.profiles.resolve(name)
		if e != nil || p.Claude {
			packet.Notice = "请选择已启用的 Codex 实例"
			return
		}
		if queries[name] != nil {
			return
		}
		ctx, cancel := context.WithTimeout(withInstances(loopCtx, p.Home, ""), 25*time.Second)
		queries[name] = cancel
		seq := versions[name]
		go func() {
			defer cancel()
			models, err := listCodexModels(ctx, dir)
			dispatch(func() {
				if versions[name] != seq {
					return
				}
				delete(queries, name)
				result := instanceCatalog{Models: models}
				if err != nil {
					result.Error = err.Error()
				}
				catalogs[name] = result
			})
		}()
	}
	var win *workbenchWindow
	var reviewer reviewController
	defer reviewer.close(&packet)
	var commands <-chan chatCommand
	var done <-chan struct{}
	var loading bool
	var lastModels, lastAgy time.Time
	var mentionSeq int
	var stopMentions context.CancelFunc
	queryModels := func() {
		if querying || time.Since(lastAgy) < 15*time.Second {
			return
		}
		lastAgy = time.Now()
		querying = true
		go func() {
			ctx, cancel := context.WithTimeout(loopCtx, 20*time.Second)
			defer cancel()
			models, e := agyModels(ctx, dir)
			dispatch(func() {
				querying = false
				packet.AgyModels = models
				packet.AgyError = ""
				if e != nil {
					packet.AgyError = "请检查 agy 安装、版本及登录状态"
				}
			})
		}()
	}
	checkCLI := func() {
		packet.MissingCLI = nil
		for _, agent := range []string{"Codex", "Claude Code", "Antigravity"} {
			if _, e := resolveAgentCLI(agentArgs(agent)[0]); e != nil {
				packet.MissingCLI = append(packet.MissingCLI, agent)
			}
		}
	}
	// PATH 检查不启动程序，打开工作台即可提示缺失的客户端。
	checkCLI()
	refresh := func() {
		checkCLI()
		if loading || time.Since(lastModels) < 15*time.Second {
			return
		}
		lastModels = time.Now()
		loading = true
		current, modelsForWindow := profileCtx, modelsForWindow
		go func() {
			ctx, cancel := context.WithTimeout(loopCtx, 25*time.Second)
			defer cancel()
			models, err := modelsForWindow(ctx)
			dispatch(func() {
				if current != profileCtx {
					return
				}
				loading = false
				packet.Models = models
				packet.ModelError = ""
				if err != nil {
					packet.ModelError = err.Error()
				}
			})
		}()
	}
	save := func() {
		if writable {
			if err := store.save(); err != nil {
				packet.Notice = "会话保存失败：" + err.Error()
			}
		}
	}
	var pendingLimits []allowance
	skipSnapshot := false
	publish := func(e agentEvent) {
		if len(e.limits) > 0 {
			// 汇总页展示默认实例额度，其他实例的实时消息不能覆盖它。
			job := store.jobs[e.ID]
			if job == nil {
				return
			}
			if !store.profiles.matchesCodex(job.profile, base.codex) {
				// 非默认实例的额度单独交给会话状态栏，保持已发布快照不变。
				for _, p := range store.profiles {
					if !p.Claude && !p.Disabled && p.Name == job.profile {
						next := make(map[string][]allowance)
						maps.Copy(next, packet.ProfileLimits)
						next[p.Name] = mergeCodexLimits(next[p.Name], e.limits)
						packet.ProfileLimits = next
						break
					}
				}
				return
			}
			if packet.Checking {
				pendingLimits = mergeCodexLimits(pendingLimits, e.limits)
			}
			packet.Limits = mergeCodexLimits(packet.Limits, e.limits)
			return
		}
		// 后台会话的增量文本不在侧栏显示，切换时再发送最新正文。
		skipSnapshot = e.Delta != ""
		if skipSnapshot {
			s := store.find(e.ID)
			if s == nil || len(s.Partial)+len(e.Delta) > maxLogBytes {
				return
			}
			store.update(e)
			if win != nil && e.ID == packet.Selected && s.belongsTo(packet.State.dirs) {
				win.enqueue(workspacePacket{Selected: e.ID, Delta: e.Delta})
			}
			return
		}
		if e.changes != nil {
			store.rounds = keepRound(store.rounds, e.changes)
			if packet.Review != nil && packet.Review.Session == e.ID && packet.Review.Mode == "round" {
				reviewer.close(&packet)
			}
		}
		store.update(e)
		if e.Done || e.Thread != "" || e.Approval != "" || e.steering != nil && e.steering.id != 0 {
			save()
		}
	}
	for {
		saveAfterSchedule := false
		select {
		case state, ok := <-updates:
			if !ok {
				if win != nil {
					defer close(win.packets)
				}
				return
			}
			if state.Activate && done != nil {
				select {
				case <-done:
					win = nil
					commands = nil
					done = nil
				default:
				}
			}
			reviewer.close(&packet)
			// 仅登记执行根目录，独立对话不参与项目列表、服务和任务统计。
			if state.dirs == nil {
				state.dirs = make(map[string]string)
			}
			state.dirs[standaloneChat] = filepath.Join(dir, "chat-workspaces")
			packet.State = state
			store.roots = state.dirs
			store.fixed = make(map[string]string)
			for _, p := range state.Projects {
				store.fixed[p.ID] = p.FixedContext
			}
			store.reconcile(state.dirs)
			if state.Activate && win == nil {
				win, err = open()
				if err != nil {
					warn(fmt.Errorf("打开工作台失败：%w", err))
					continue
				}
				commands, done = win.commands, win.done
				packet.ProcessedSend = 0
				reporting = false
				packet.Rows = nil
				packet.DailyBuckets = nil
			}
		case <-done:
			reviewer.close(&packet)
			win = nil
			commands = nil
			done = nil
			continue
		case f := <-callbacks:
			skipSnapshot = false
			f()
			if skipSnapshot {
				continue
			}
		case cmd := <-commands:
			if writable {
				packet.Notice = ""
			}
			switch cmd.Action {
			case "saveRelay", "deleteRelay", "probeRelay":
				if packet.RelayBusy {
					break
				}
				packet.RelaySeq = cmd.SendID
				packet.RelayNotice = packet.RelayError
				if packet.RelayError != "" {
					break
				}
				if cmd.Action == "probeRelay" {
					packet.RelayNotice = "账号已失效"
					for _, a := range store.relays {
						if a.ID != cmd.Relay.ID {
							continue
						}
						packet.RelayBusy = true
						packet.RelayNotice = "正在验证模型列表…"
						go func(a relayAccount) {
							ctx, cancel := context.WithTimeout(loopCtx, 15*time.Second)
							defer cancel()
							var res struct{ Data []struct{ ID string } }
							msg := "接口可达，模型列表未包含所填模型"
							if e := a.call(ctx, "/models", nil, &res); e != nil {
								msg = e.Error() + "，部分中转站未开放模型列表"
							} else {
								for _, m := range res.Data {
									if m.ID == a.Model {
										msg = "已连接，找到所填模型"
										break
									}
								}
							}
							dispatch(func() { packet.RelayBusy = false; packet.RelayNotice = a.Name + " · " + msg })
						}(a)
						break
					}
				} else if e := store.changeRelay(cmd.Action, cmd.Relay); e != nil {
					packet.RelayNotice = e.Error()
				} else {
					packet.Relays = store.relayList()
				}
			case "instanceModels":
				loadInstance(cmd.Request.Profile)
			case "loginProfile":
				name := cmd.Request.Profile
				p, e := store.profiles.resolve(name)
				if e != nil || p.Claude || health[name].Checking || store.running(name) > 0 || store.allowed.permit(agentProfiles{p}) != nil || slices.ContainsFunc(store.queue, func(q agentRequest) bool { return q.codex.Name == name }) {
					packet.Notice = "请先停止该实例任务并检查实例配置"
					break
				}
				health[name] = profileStatus{Checking: true, agentHealth: agentHealth{Login: "等待浏览器登录"}}
				go func() {
					err := loginCodex(loopCtx, filepath.Dir(store.file), p.Home)
					dispatch(func() {
						delete(health, name)
						if err != nil {
							health[name] = profileStatus{agentHealth: agentHealth{Login: "登录未完成，请重试或使用官方 CLI"}}
							return
						}
						clearCatalog(name)
						if base.codex == p.Home {
							cancelProfiles()
							profileCtx, cancelProfiles = profileContext(base)
							helper = newCodexHelper(profileCtx, 30*time.Second, startCodexProbe(dir))
							modelsForWindow = helper.models
							lastModels = time.Time{}
							packet.Models, packet.Diagnostics, packet.Limits, pendingLimits = nil, nil, nil, nil
							packet.ProfileLimits = nil
							loading, packet.Diagnosing, packet.Checking = false, false, false
						}
						check(name)
					})
				}()
			case "probeProfile":
				check(cmd.Request.Profile)
			case "saveProfile", "addProfile", "removeProfile", "defaultProfile":
				packet.Changed = cmd.SendID
				packet.ChangeError = packet.ProfileError
				if cmd.Config.Claude {
					packet.ChangeError = packet.ClaudeError
				}
				if packet.ChangeError == "" {
					if health[cmd.Config.Name].Checking {
						packet.ChangeError = "正在检测，请稍后重试"
					} else if e := store.profileChange(cmd.Action, cmd.Config); e != nil {
						packet.ChangeError = e.Error()
					} else {
						if cmd.Action == "removeProfile" || cmd.Config.Disabled {
							delete(health, cmd.Config.Name)
							clearCatalog(cmd.Config.Name)
						}
						syncProfiles()
						if next := homes(); next != base {
							cancelProfiles()
							base = next
							profileCtx, cancelProfiles = profileContext(base)
							helper = newCodexHelper(profileCtx, 30*time.Second, startCodexProbe(dir))
							modelsForWindow = helper.models
							lastModels = time.Time{}
							packet.Diagnostics, packet.Models, packet.Limits, pendingLimits = nil, nil, nil, nil
							packet.ProfileLimits = nil
							packet.Diagnosing, packet.Checking, loading = false, false, false
						}
					}
				}

			case "review", "undoFile", "closeReview", "gitAction":
				reviewer.handle(&packet, store, cmd, dispatch)
			case "diagnoseCLI":
				if !packet.Diagnosing {
					packet.Diagnosing = true
					checkCLI()
					current, h := profileCtx, helper
					go func() {
						results := diagnoseCLI(current, dir, h)
						dispatch(func() {
							if current != profileCtx {
								return
							}
							packet.Diagnostics = results
							packet.Diagnosing = false
						})
					}()
				}
			case "mentions":
				project := cmd.Request.Project
				root := packet.State.dirs[project]
				if project == standaloneChat {
					root = ""
				}
				if root == "" || cmd.ID != packet.Selected {
					continue
				}
				mentionSeq++
				seq := mentionSeq
				if stopMentions != nil {
					stopMentions()
				}
				ctx, cancel := context.WithTimeout(loopCtx, 4*time.Second)
				stopMentions = cancel
				needle := strings.ToLower(cmd.Request.Prompt)
				go func() {
					defer cancel()
					paths, dirs := listProjectMentionCandidates(ctx, root, needle, 64)
					dispatch(func() {
						if seq != mentionSeq {
							skipSnapshot = true
							return
						}
						if packet.State.dirs[project] == root {
							packet.MentionQuery = needle
							packet.MentionProject = project
							packet.MentionFiles = paths
							packet.MentionDirs = dirs
						}
					})
				}()
			case "models":
				refresh()
				queryModels()
			case "agyModels":
				queryModels()
			case "favorite":
				if e := packet.toggleFavorite(favorites, cmd.Request); e != nil {
					packet.Notice = e.Error()
				}
			case "hideUsage":
				reporting = false
				packet.Rows = nil
				packet.DailyBuckets = nil
			case "usage":
				reporting = true
				// 打开面板仅汇总本地数据，外部查询由刷新按钮显式触发。
			case "refreshUsage":
				// 输入框状态栏也可手动刷新，无需开启用量报表。
				if !packet.Checking {
					packet.Checking = true
					current, h := profileCtx, helper
					go func() {
						ctx, cancel := context.WithTimeout(loopCtx, 20*time.Second)
						defer cancel()
						limits := readLimits(ctx, dir, h)
						dispatch(func() {
							if current != profileCtx {
								return
							}
							// 慢查询返回时保留期间收到的实时额度。
							packet.Limits = mergeCodexLimits(limits, pendingLimits)
							pendingLimits = nil
							packet.Checking = false
						})
					}()
				}
			case "select":
				if stopMentions != nil {
					stopMentions()
				}
				mentionSeq++
				packet.MentionQuery = ""
				packet.MentionProject = ""
				packet.MentionFiles = nil
				packet.MentionDirs = nil
				reviewer.close(&packet)
				packet.Selected = cmd.ID
			case "ready":
			default:
				if cmd.Action == "send" {
					packet.ProcessedSend = cmd.SendID
				}
				if cmd.Action == "send" || cmd.Action == "enqueueFollow" {
					catalog := packet.Models
					name := cmd.Request.Profile
					if name == "" {
						if s := store.find(cmd.ID); s != nil {
							name = s.Profile
						}
					}
					if health[name].Login == "等待浏览器登录" && cmd.Request.Lead != "API" {
						packet.Notice = "该实例正在登录"
						break
					}
					if s := store.find(cmd.ID); s != nil && s.Profile != "" {
						name = s.Profile
					}
					if name != "" {
						if item, ok := catalogs[name]; ok {
							catalog = item.Models
						} else if len(packet.Profiles) == 0 || name != packet.Profiles[0] {
							catalog = nil
						}
					}
					if e := checkModelOptions(cmd.Request, catalog); e != nil {
						packet.Notice = e.Error()
						break
					}
				}
				if !writable && cmd.Action != "stop" && cmd.Action != "stopProject" && cmd.Action != "stopAll" {
					packet.Notice = "历史读取失败，已暂停修改以保护原文件"
				} else if err := store.handle(cmd, packet.State.dirs); err != nil {
					packet.Notice = err.Error()
				} else {
					if cmd.Action == "send" {
						packet.Selected = cmd.ID
					} else if cmd.Action == "fork" {
						packet.Selected = cmd.ForkID
					}
					saveAfterSchedule = true
				}
			}
		}
		if !reviewer.writing && store.schedule(packet.State.dirs, func(q agentRequest, dir string) error { return store.jobs.start(q, dir, dispatch, publish) }) || saveAfterSchedule {
			save()
		}
		store.pruneRounds(packet.State.dirs)
		packet.Limit = store.capacity()
		if reporting {
			packet.Rows = store.usageRows(packet.State.dirs)
			packet.DailyBuckets = store.dailyBuckets()
		}
		if win == nil {
			store.releaseBodies(0)
			continue
		}
		packet.Running = make(map[string]int)
		for _, job := range store.jobs {
			if job.profile != "" {
				packet.Running[job.profile]++
			}
			if job.claude != "" {
				packet.Running[job.claude]++
			}
		}
		packet.Health = maps.Clone(health)
		packet.Catalogs = maps.Clone(catalogs)

		packet.Chats, err = store.workspaceChats(packet.State.dirs, packet.Selected)
		if err != nil {
			packet.Notice = err.Error()
			packet.Chats, _ = store.workspaceChats(packet.State.dirs, 0)
		}
		store.releaseBodies(packet.Selected)
		packet.Dark = desktopDark.Load()
		packet.Openers, packet.HasFork = availableOpeners()
		win.enqueue(packet)
		packet.Chats = nil
		packet.State.Activate = false
		packet.State.Select = ""
		packet.State.LogDraft = ""
	}
}

// appendDelta 合并尚未发送的片段，防止慢窗口丢字或丢掉首次打开的完整快照。
func (p *workspacePacket) appendDelta(id int, delta string) {
	if p.Selected != id {
		return
	}
	if p.Delta != "" {
		p.Delta += delta
		return
	}
	for i := range p.Chats {
		if p.Chats[i].ID == id {
			p.Chats[i].Partial += delta
			return
		}
	}
}
