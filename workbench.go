package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
type workspacePacket struct {
	DailyBuckets       []dailyBucket `json:",omitempty"`
	Diagnostics        []cliDiagnostic
	Diagnosing         bool
	Alerts             bool
	Dark, HasFork      bool
	Openers            []openerInfo
	Desktop            *desktopSnapshot `json:",omitempty"`
	MissingCLI         []string
	MentionProject     string
	MentionQuery       string
	MentionFiles       []string
	MentionDirs        []string
	Review             *reviewView
	Stars, AgyModels   []string
	AgyError           string
	Limits             []allowance
	Rows               []reportRow
	Checking           bool
	Delta              string `json:",omitempty"`
	Limit              int
	ProcessedSend      int64
	State              workspaceState
	Chats              []chatSession
	Selected           int
	Models             []codexModel
	Notice, ModelError string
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
	var packet workspacePacket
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
	loopCtx, cancelLoop := context.WithCancel(context.Background())
	helper := newCodexHelper(loopCtx, 30*time.Second, startCodexProbe(dir))
	defer func() { cancelLoop(); <-helper.done }()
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
		go func() {
			ctx, cancel := context.WithTimeout(loopCtx, 25*time.Second)
			defer cancel()
			models, err := modelsForWindow(ctx)
			dispatch(func() {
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
		if packet.Alerts {
			switch {
			case e.Approval != "":
				alertAgent(0)
			case e.Done && e.Stage == "已停止":
			case e.Done && (e.Failed || e.Stage == "超时"):
				alertAgent(2)
			case e.Done:
				alertAgent(1)
			}
		}
		if e.Done || e.Thread != "" || e.Approval != "" {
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
			case "review", "undoFile", "closeReview", "gitAction":
				reviewer.handle(&packet, store, cmd, dispatch)
			case "diagnoseCLI":
				if !packet.Diagnosing {
					packet.Diagnosing = true
					checkCLI()
					go func() {
						results := diagnoseCLI(loopCtx, dir, helper)
						dispatch(func() { packet.Diagnostics = results; packet.Diagnosing = false })
					}()
				}
			case "mentions":
				project := cmd.Request.Project
				root := packet.State.dirs[project]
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
			case "alerts":
				packet.Alerts = cmd.ID == 1
			case "usage":
				reporting = true
				// 打开面板仅汇总本地数据，外部查询由刷新按钮显式触发。
			case "refreshUsage":
				if reporting && !packet.Checking {
					packet.Checking = true
					go func() {
						ctx, cancel := context.WithTimeout(loopCtx, 20*time.Second)
						defer cancel()
						limits := readLimits(ctx, dir, helper)
						dispatch(func() {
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
					if e := checkModelOptions(cmd.Request, packet.Models); e != nil {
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
