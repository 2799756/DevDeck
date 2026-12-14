package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	webview "github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	w "github.com/lxn/win"
)

const workbenchFlag = "--agent-workbench"

//go:embed workbench/assets
var workbenchFiles embed.FS

type workspaceProject struct {
	ID   string
	Name string
}

type workspaceState struct {
	dirs     map[string]string
	Projects []workspaceProject
	Select   string
	Activate bool
}

// workspacePacket 包含项目摘要和当前选中的会话，不传递运行环境。
type workspacePacket struct {
	ProcessedSend      int64
	State              workspaceState
	Chats              []chatSession
	Selected           int
	Models             []codexModel
	Notice, ModelError string
}

// 工作台生命周期和待发送快照均由 deck.mu 保护。
var workspaceUpdates chan workspaceState

// openWorkbench 复用已有工作台，首次打开时启动独立的 WebView2 消息循环。
func openWorkbench(projectID string) {
	exe, err := os.Executable()
	if err != nil {
		warn(err)
		return
	}
	deck.mu.Lock()
	if workspaceUpdates == nil {
		workspaceUpdates = make(chan workspaceState, 1)
		go serveWorkbench(exe, workspaceUpdates)
	}
	updateWorkbenchLocked(projectID, true)
	deck.mu.Unlock()
}

// updateWorkbenchLocked 合并尚未发送的项目变动，仅传递界面需要的字段。
func updateWorkbenchLocked(selected string, activate bool) {
	if workspaceUpdates == nil {
		return
	}
	select {
	case prev := <-workspaceUpdates:
		if !activate {
			selected, activate = prev.Select, prev.Activate
		}
	default:
	}
	state := workspaceState{make(map[string]string), make([]workspaceProject, 0, len(deck.projects)), selected, activate}
	for _, p := range deck.projects {
		state.dirs[p.ID] = p.Dir
		state.Projects = append(state.Projects, workspaceProject{p.ID, p.Name})
	}
	workspaceUpdates <- state
}

// closeWorkbench 主窗口退出时结束快照流，让子进程正常释放资源。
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

// workbenchWindow 每个窗口拥有独立管道，关闭窗口不影响后台任务。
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
	}
}

// enqueue 仅保留最新快照，复制正在展示的消息以便写管道时后台仍可更新历史。
func (win *workbenchWindow) enqueue(packet workspacePacket) {
	select {
	case previous := <-win.packets:
		packet.State.preserveActivation(previous.State)
	default:
	}
	for i := range packet.Chats {
		if len(packet.Chats[i].Messages) > 0 {
			packet.Chats[i].Messages = append([]chatMessage(nil), packet.Chats[i].Messages...)
		}
	}
	win.packets <- packet
}

// startWorkbenchWindow 通过匿名管道异步收发窗口消息。
func startWorkbenchWindow(exe string) (*workbenchWindow, error) {
	cmd := exec.Command(exe, workbenchFlag)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return nil, err
	}
	win := &workbenchWindow{make(chan chatCommand), make(chan workspacePacket, 1), make(chan struct{})}
	go func() {
		defer in.Close()
		enc := json.NewEncoder(in)
		for {
			select {
			case <-win.done:
				return
			case data, ok := <-win.packets:
				if !ok {
					return
				}
				if err := enc.Encode(data); err != nil {
					return
				}
			}
		}
	}()
	go func() {
		defer close(win.done)
		dec := json.NewDecoder(out)
		for {
			var cmdMsg chatCommand
			if dec.Decode(&cmdMsg) != nil {
				break
			}
			win.commands <- cmdMsg
		}
		if err := cmd.Wait(); err != nil {
			warn(fmt.Errorf("工作台意外退出：%w", err))
		}
	}()
	return win, nil
}

// serveWorkbench 在原生进程维护会话，工作台关闭后继续处理执行和审批事件。
func serveWorkbench(exe string, updates chan workspaceState) {
	store, err := loadChats(filepath.Join(filepath.Dir(deck.file), "agent-sessions.json"))
	runWorkspaceLoop(store, err, updates, func() (*workbenchWindow, error) { return startWorkbenchWindow(exe) }, func(ctx context.Context) ([]codexModel, error) { return listCodexModels(ctx, filepath.Dir(exe)) })
}

// runWorkspaceLoop 串行处理项目变更、窗口重连和 Agent 事件，窗口生命周期独立于会话。
func runWorkspaceLoop(store *chatStore, err error, updates <-chan workspaceState, open func() (*workbenchWindow, error), modelsForWindow func(context.Context) ([]codexModel, error)) {
	var packet workspacePacket
	if err != nil {
		packet.Notice = "读取历史失败，原文件已保留，本次暂停保存"
		warn(err)
	}
	writable := err == nil
	callbacks := make(chan func(), 64)
	shutdown := make(chan struct{})
	defer close(shutdown)
	defer store.jobs.reconcile(nil)
	dispatch := func(f func()) {
		select {
		case callbacks <- f:
		case <-shutdown:
		}
	}
	var win *workbenchWindow
	var commands <-chan chatCommand
	var done <-chan struct{}
	var loading bool
	refresh := func() {
		if loading {
			return
		}
		loading = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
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
	skipSnapshot := false
	publish := func(e agentEvent) {
		// 后台会话的增量文本不在侧栏显示，切换时再发送最新正文。
		skipSnapshot = e.Delta != "" && e.ID != packet.Selected
		store.update(e)
		if e.Done || e.Thread != "" || e.Approval != "" {
			save()
		}
	}
	for {
		select {
		case state, ok := <-updates:
			if !ok {
				if win != nil {
					close(win.packets)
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
			packet.State = state
			store.jobs.reconcile(state.dirs)
			if state.Activate && win == nil {
				win, err = open()
				if err != nil {
					warn(fmt.Errorf("打开工作台失败：%w", err))
					continue
				}
				commands, done = win.commands, win.done
				packet.ProcessedSend = 0
				refresh()
			}
		case <-done:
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
			case "models":
				refresh()
			case "select":
				packet.Selected = cmd.ID
			case "ready":
			default:
				if cmd.Action == "send" {
					packet.ProcessedSend = cmd.SendID
				}
				if err := store.handle(cmd, packet.State.dirs, dispatch, publish); err != nil {
					packet.Notice = err.Error()
				} else {
					if cmd.Action == "send" {
						packet.Selected = cmd.ID
					}
					save()
				}
			}
		}
		if win == nil {
			continue
		}
		packet.Chats = store.snapshot(packet.State.dirs, packet.Selected)
		win.enqueue(packet)
		packet.Chats = nil
		packet.State.Activate = false
		packet.State.Select = ""
	}
}

// runWorkbench 在子进程主线程创建窗口，仅加载随程序打包的本地资源。
func runWorkbench() error {
	if err := webviewloader.Check(); err != nil {
		return err
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return fmt.Errorf("获取工作台缓存目录失败: %w", err)
	}
	html, err := workbenchFiles.ReadFile("workbench/assets/index.html")
	if err != nil {
		return err
	}
	js, err := workbenchFiles.ReadFile("workbench/assets/ui.js")
	if err != nil {
		return fmt.Errorf("缺少工作台资源，请通过 build.ps1 构建: %w", err)
	}
	view := webview.NewWithOptions(webview.WebViewOptions{
		DataPath:  filepath.Join(dir, "DevDeck", "WebView2"),
		AutoFocus: true,
		WindowOptions: webview.WindowOptions{
			Title: "DevDeck  ·  Agent 工作台", Width: 1280, Height: 800, Center: true,
		},
	})
	if view == nil {
		return fmt.Errorf("创建工作台失败，请检查 WebView2 Runtime")
	}
	defer view.Destroy()
	view.SetSize(780, 540, webview.HintMin)
	var latest workspacePacket
	ready := false
	enc := json.NewEncoder(os.Stdout)
	push := func() {
		if ready && latest.State.Projects != nil {
			data, _ := json.Marshal(latest)
			view.Eval("window.receiveWorkspace(" + string(data) + ")")
		}
	}
	if err := view.Bind("workbenchCommand", func(cmd chatCommand) error {
		if cmd.Action == "ready" {
			ready = true
			push()
			return nil
		}
		return enc.Encode(cmd)
	}); err != nil {
		return fmt.Errorf("绑定工作台通信失败：%w", err)
	}
	go func() {
		dec := json.NewDecoder(os.Stdin)
		for {
			var packet workspacePacket
			if dec.Decode(&packet) != nil {
				view.Dispatch(view.Terminate)
				return
			}
			view.Dispatch(func() {
				if !ready {
					packet.State.preserveActivation(latest.State)
				}
				latest = packet
				push()
				if packet.State.Activate {
					h := w.HWND(uintptr(view.Window()))
					if w.IsIconic(h) {
						w.ShowWindow(h, w.SW_RESTORE)
					}
					w.SetForegroundWindow(h)
				}
			})
		}
	}()
	view.SetHtml(strings.Replace(string(html), "/*BUNDLE*/", string(js), 1))
	view.Run()
	return nil
}
