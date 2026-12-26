package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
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

// instanceCatalog 仅缓存当前账号可用的模型或读取错误。
type instanceCatalog struct {
	Models []codexModel
	Error  string
}
type profileStatus struct {
	agentHealth
	QuotaUpdatedAt           int64 `json:",omitempty"`
	Checking, Authenticating bool
	Checked                  string
}

// cliDefault 表示从本地 CLI 配置目录直接读取的默认模型、推理强度与速度模式。
type cliDefault struct {
	Model  string `json:",omitempty"`
	Effort string `json:",omitempty"`
	Fast   bool   `json:",omitempty"`
}

// quotaProviderStatus 记录各平台官方额度通道的刷新态、最近成功时间与脱敏错误提示。
type quotaProviderStatus struct {
	Checking  bool   `json:",omitempty"`
	UpdatedAt int64  `json:",omitempty"`
	Error     string `json:",omitempty"`
}

// setProfileLimits 将手动检测结果交给会话和管理页共用，按账号替换旧窗口并保留已发出的快照。
func (p *workspacePacket) setProfileLimits(name string, windows []accountQuota) []allowance {
	var limits []allowance
	for _, w := range windows {
		label := w.Label
		if label == "7 天" {
			label = "每周"
		}
		limits = append(limits, allowance{Agent: "Codex", Name: label, Remaining: w.Remaining, Reset: w.ResetsAt * 1000, WindowMins: w.WindowMins})
	}
	if len(p.Profiles) > 0 && name == p.Profiles[0] {
		others := slices.DeleteFunc(slices.Clone(p.Limits), func(q allowance) bool { return q.Agent == "Codex" })
		p.Limits = append(others, limits...)
	} else {
		next := make(map[string][]allowance)
		maps.Copy(next, p.ProfileLimits)
		if len(limits) == 0 {
			delete(next, name)
		} else {
			next[name] = limits
		}
		p.ProfileLimits = next
	}
	return limits
}

// checkAgentAccounts 按实际参与者验证登录状态和模型能力，未切换时续聊优先使用原账号。
func (p *workspacePacket) checkAgentAccounts(q agentRequest, session *chatSession) error {
	var codex string
	for _, agent := range []string{q.Lead, q.Helper, q.Second} {
		if agent != "Codex" && agent != "Claude Code" {
			continue
		}
		name := q.Profile
		if agent == "Claude Code" {
			name = q.ClaudeProfile
			if session != nil && session.ClaudeProfile != "" && (!q.AllowSwitch || name == "") {
				name = session.ClaudeProfile
			}
		} else if session != nil && session.Profile != "" && (!q.AllowSwitch || name == "") {
			name = session.Profile
		}
		if name == "" {
			for _, profile := range p.Configs {
				if !profile.Disabled && profile.Claude == (agent == "Claude Code") {
					name = profile.Name
					break
				}
			}
		}
		if p.Health[name].Authenticating {
			return fmt.Errorf("请等待账号登录或退出完成")
		}
		if agent == "Codex" {
			codex = name
		}
	}
	// 其他 CLI 的独立对话不依赖草稿中保留的 Codex 推理偏好。
	if q.Lead != "Codex" && q.Helper != "Codex" && q.Second != "Codex" {
		return nil
	}
	models := p.Models
	if item, ok := p.Catalogs[codex]; ok {
		models = item.Models
	} else if codex != "" && (len(p.Profiles) == 0 || codex != p.Profiles[0]) {
		models = nil
	}
	return checkModelOptions(q, models)
}

// workspacePacket 包含项目摘要和当前选中的会话，不传递运行环境。
type workspacePacket struct {
	remoteAgy                   map[string]*agyCatalog
	TreeFailed                  int              `json:",omitempty"`
	TreeSetup                   *treeSetupStatus `json:",omitempty"`
	SecretHosts                 map[string]string
	SecretRequests              map[int]*secretRequest
	SecretNames                 []string
	SecretError                 string
	SecretSeq                   int64
	Relays                      []relayInfo
	RelayError, RelayNotice     string
	RelaySeq                    int64
	RelayModels                 []string
	RelayBusy                   bool
	CodexProviderBusy           bool
	CodexProviderSeq            int64
	CodexProviderNotice         string
	CodexProviderModels         []string
	ClaudeError                 string
	Configs                     agentProfiles
	Health                      map[string]profileStatus
	CLIDefaults                 map[string]cliDefault
	Running                     map[string]int
	Changed                     int64
	ChangeError                 string
	Profiles                    []string
	ProfileError                string
	InstanceReady               bool
	Catalogs                    map[string]instanceCatalog
	DailyBuckets                []dailyBucket `json:",omitempty"`
	WeekTokens                  [7]int64
	TotalTokens                 int64
	CLIBusy, CLIMessage         string
	CLIAgent                    string
	CLISeq                      int64
	CLICanceled                 bool `json:",omitempty"`
	CLIUpdate                   bool
	Diagnostics                 []cliDiagnostic
	Diagnosing                  bool
	Dark, HasFork               bool
	Openers                     []openerInfo
	Desktop                     *desktopSnapshot `json:",omitempty"`
	MissingCLI                  []string
	MentionProject              string
	MentionQuery                string
	MentionFiles                []string
	MentionDirs                 []string
	Review                      *reviewView
	Stars                       []string
	AgyCatalog                  *agyCatalog
	AgyPreview                  bool `json:",omitempty"`
	AgyAccounts                 []agyAccount
	AgyCurrent, AgyProfileError string
	AgyChecking, AgyNeedsLogin  bool
	AgyError                    string
	Limits                      []allowance
	ProfileLimits               map[string][]allowance
	QuotaStatus                 map[string]quotaProviderStatus `json:",omitempty"`
	Rows                        []reportRow
	Checking                    bool
	otherDeltas                 map[int]string
	Delta                       string `json:",omitempty"`
	Limit                       int
	ProcessedSend               int64
	State                       workspaceState
	Chats                       []chatSession
	Selected                    int
	Models                      []codexModel
	Notice, ModelError          string
}

// loginAgyAccount 和 checkAgyLogin 在工作台测试中可替换为隔离的官方登录模拟。
var loginAgyAccount = isolatedAgyLogin
var checkAgyLogin = currentAgyAccount

// fetchCodexLimits 与 fetchAgyLimits 供单测注入隔离的额度查询桩，生产环境分别走官方 RPC 与 CLI。
var (
	fetchCodexLimits = readCodexLimits
	fetchAgyLimits   = readAgyLimits
)

// isAgyAccountAction 判断当前是否有 Antigravity 登录或切号操作在进行。
func isAgyAccountAction(action string) bool {
	return action == "openCLI" || action == "addAgyAccount" || action == "switchAgyAccount"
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

// treeSetupStatus 只向对应发送请求展示准备阶段。
type treeSetupStatus struct {
	ID    int
	Seq   int64
	Stage string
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
	packet.AgyAccounts = slices.Clone(packet.AgyAccounts)
	for i := range packet.Chats {
		if len(packet.Chats[i].Messages) > 0 {
			packet.Chats[i].Messages = append([]chatMessage(nil), packet.Chats[i].Messages...)
		}
	}
	win.packets <- packet
}

// runWorkspaceLoop 串行处理项目、登录回执和会话事件，后台操作不阻塞窗口。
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
	health := map[string]profileStatus{}
	cliDefaults := map[string]cliDefault{}
	syncProfiles := func() {
		packet.Configs = store.profiles
		packet.Profiles = nil
		nextDefaults := make(map[string]cliDefault, len(store.profiles))
		for _, p := range store.profiles {
			if !p.Claude && !p.Disabled {
				packet.Profiles = append(packet.Profiles, p.Name)
			}
			if p.Disabled {
				continue
			}
			var def cliDefault
			if p.Claude {
				def.Model, def.Effort = readClaudeConfigDefaults(p.Home)
			} else {
				pub := readCodexConfigPublic(p.Home)
				def.Model, def.Effort, def.Fast = pub.DefaultModel, pub.DefaultEffort, pub.DefaultFast
			}
			if def.Model == "" {
				def.Model = health[p.Name].DefaultModel
			}
			if def.Effort == "" {
				def.Effort = health[p.Name].DefaultEffort
			}
			if !def.Fast {
				def.Fast = health[p.Name].DefaultFast
			}
			if def.Model != "" || def.Effort != "" || def.Fast {
				nextDefaults[p.Name] = def
			}
		}
		cliDefaults = nextDefaults
	}
	syncProfiles()

	dir := filepath.Dir(store.file)
	// 保险箱与账号配置隔离，快照仅包含名称。
	var secrets *secretVault
	if store.file != "" {
		var loadErr error
		secrets, loadErr = openSecretVault(filepath.Join(dir, "secrets.dpapi"))
		if loadErr != nil {
			packet.SecretError = loadErr.Error()
		} else {
			packet.SecretNames = secrets.names()
		}
	}
	agyProfiles := filepath.Join(dir, "agy-accounts.json")
	if accounts, e := loadAgyAccounts(agyProfiles); e == nil {
		packet.AgyAccounts = accounts
		for _, a := range accounts {
			if a.SignedIn && (packet.AgyCurrent == "" || a.Default) {
				packet.AgyCurrent = a.ID
			}
		}
	} else {
		packet.AgyProfileError = e.Error()
	}
	favorites := filepath.Join(dir, "model-stars.json")
	if raw, e := os.ReadFile(favorites); e == nil {
		_ = json.Unmarshal(raw, &packet.Stars)
	}
	reporting := false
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
	var cancelAgyLogin context.CancelFunc
	var agyLoginDone chan struct{}
	// 窗口退出只取消本次浏览器授权，进程退出前等待独立登录目录清理。
	stopAgyLogin := func() {
		if cancelAgyLogin != nil {
			cancelAgyLogin()
		}
	}
	defer func() {
		stopAgyLogin()
		if agyLoginDone != nil {
			<-agyLoginDone
		}
	}()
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
	var pendingCodexLimits []allowance
	var probedDefault bool
	var codexChecking, agyChecking bool
	var codexRetry, agyRetry bool
	quotaStatus := map[string]quotaProviderStatus{}
	// syncQuotaStatus 同步全局及分平台额度刷新状态，写入独立副本避免污染已发布快照。
	syncQuotaStatus := func() {
		packet.Checking = codexChecking || agyChecking
		if len(quotaStatus) == 0 {
			packet.QuotaStatus = nil
			return
		}
		packet.QuotaStatus = maps.Clone(quotaStatus)
	}
	// updateQuotaStatus 局部更新指定提供方的额度状态并同步到当前快照。
	updateQuotaStatus := func(agent string, fn func(*quotaProviderStatus)) {
		s := quotaStatus[agent]
		fn(&s)
		if !s.Checking && s.UpdatedAt == 0 && s.Error == "" {
			delete(quotaStatus, agent)
		} else {
			quotaStatus[agent] = s
		}
		syncQuotaStatus()
	}
	// 批量刷新最多并发检测三个账号，未登录的结果也记录时间，便于之后自动复查。
	probeSlots := make(chan struct{}, 3)
	probeSeq := map[string]int{}
	// pendingAuth 记录进行中的账号登录/退出流程，支持用户主动取消并恢复之前状态。
	type pendingAuth struct {
		cancel   context.CancelFunc
		seq      int
		previous profileStatus
		logout   bool
	}
	authOps := map[string]pendingAuth{}
	authSeq := map[string]int{}
	check := func(name string) {
		if health[name].Checking {
			return
		}
		p, err := store.profiles.resolve(name)
		if err != nil {
			health[name] = profileStatus{agentHealth: agentHealth{Login: err.Error()}}
			return
		}
		probeSeq[name]++
		seq := probeSeq[name]
		prev := health[name].agentHealth
		if !p.Claude {
			prev.Managed = isManagedCodexHome(dir, p.Home)
		}
		health[name] = profileStatus{
			agentHealth: agentHealth{
				AuthMode:      prev.AuthMode,
				Provider:      prev.Provider,
				ServiceHost:   prev.ServiceHost,
				BaseURL:       prev.BaseURL,
				DefaultModel:  prev.DefaultModel,
				DefaultEffort: prev.DefaultEffort,
				DefaultFast:   prev.DefaultFast,
				Managed:       prev.Managed,
			},
			Checking: true,
		}
		go func() {
			select {
			case probeSlots <- struct{}{}:
				defer func() { <-probeSlots }()
			case <-probeCtx.Done():
				return
			}
			ctx, cancel := context.WithTimeout(probeCtx, 20*time.Second)
			defer cancel()
			probe := probeCodex
			if p.Claude {
				probe = probeClaude
			}
			result, err := probe(ctx, filepath.Dir(store.file), p.Home)
			if err != nil && result.Login == "" {
				result.Login = probeFallbackLogin(err)
			}
			result.CheckedAt = time.Now().Unix()
			dispatch(func() {
				if probeSeq[name] == seq && health[name].Checking {
					authInvalid := result.Login == "未登录" || quotaAuthHint(result.Login) || (err != nil && quotaAuthHint(err.Error()))
					if authInvalid {
						result.Windows = nil
						result.Quota = ""
					}
					health[name] = profileStatus{agentHealth: result, Checked: time.Now().Format("15:04:05")}
					if result.DefaultModel != "" || result.DefaultEffort != "" || result.DefaultFast {
						cliDefaults[name] = cliDefault{Model: result.DefaultModel, Effort: result.DefaultEffort, Fast: result.DefaultFast}
					}
					if !p.Claude && (len(result.Windows) > 0 || authInvalid || result.AuthMode == "apikey" || result.AuthMode == "custom") {
						limits := packet.setProfileLimits(name, result.Windows)
						if store.profiles.matchesCodex(name, base.codex) {
							if codexChecking {
								probedDefault, pendingCodexLimits = true, limits
							}
							if len(result.Windows) > 0 {
								updateQuotaStatus("Codex", func(s *quotaProviderStatus) {
									s.UpdatedAt = time.Now().UnixMilli()
									s.Error = ""
								})
							} else if authInvalid {
								errText := ""
								if result.Login != "未登录" {
									errText = result.Login
								}
								updateQuotaStatus("Codex", func(s *quotaProviderStatus) {
									s.UpdatedAt = 0
									s.Error = errText
								})
							} else if result.AuthMode == "apikey" || result.AuthMode == "custom" {
								updateQuotaStatus("Codex", func(s *quotaProviderStatus) {
									s.UpdatedAt = 0
									s.Error = ""
								})
							}
						}
					}
				}
			})
		}()
	}

	// 按实例保存模型，编辑另一实例时保留当前会话的目录。
	cache, closeCache := openModelCache(dir, writable && store.file != "")
	defer closeCache()
	catalogs := map[string]instanceCatalog{}
	queries := map[string]context.CancelFunc{}
	versions := map[string]int{}
	lastQuery := map[string]time.Time{}
	// 默认账号和其他实例共用目录，避免前端切换时重复启动客户端。
	defaultName := func() string {
		if len(packet.Profiles) > 0 {
			return packet.Profiles[0]
		}
		return ""
	}
	// 首屏和默认账号变化时同步恢复所有启用实例，切换菜单无需等查询返回。
	restoreCodex := func() {
		for _, p := range store.profiles {
			if p.Disabled || p.Claude {
				continue
			}
			entry := cache.Entries[codexCacheKey(p.Home)]
			if len(entry.Codex) > 0 {
				catalogs[p.Name] = instanceCatalog{Models: entry.Codex}
				lastQuery[p.Name] = entry.Saved
			}
		}
		packet.Models = catalogs[defaultName()].Models
	}
	restoreCodex()
	clearCatalog := func(name string) {
		if cancel := queries[name]; cancel != nil {
			cancel()
			delete(queries, name)
		}
		versions[name]++
		delete(catalogs, name)
		delete(lastQuery, name)
		if name == defaultName() {
			packet.Models, packet.ModelError = nil, ""
		}
	}
	// 仅在目录失效或用户强制刷新时查询，失败仍展示原有列表。
	loadInstance := func(name string, force bool) {
		home := base.codex
		fetch := modelsForWindow
		parent := profileCtx
		if name != defaultName() {
			p, e := store.profiles.resolve(name)
			if e != nil || p.Claude {
				packet.Notice = "请选择已启用的 Codex 实例"
				return
			}
			home = p.Home
			parent = withInstances(loopCtx, home, "")
			fetch = func(ctx context.Context) ([]codexModel, error) { return listCodexModels(ctx, dir) }
		}
		if queries[name] != nil || health[name].Authenticating {
			return
		}
		ttl := modelFreshness
		if item := catalogs[name]; len(item.Models) == 0 || item.Error != "" {
			ttl = 15 * time.Second
		}
		if !force && time.Since(lastQuery[name]) < ttl {
			return
		}
		lastQuery[name] = time.Now()
		key := codexCacheKey(home)
		ctx, cancel := context.WithTimeout(parent, 25*time.Second)
		queries[name] = cancel
		seq := versions[name]
		go func() {
			defer cancel()
			models, err := fetch(ctx)
			dispatch(func() {
				if versions[name] != seq {
					return
				}
				delete(queries, name)
				result := catalogs[name]
				if err != nil {
					result.Error = err.Error()
				} else if len(models) == 0 {
					result.Error = "Codex 未返回可用模型"
				} else {
					result = instanceCatalog{Models: models}
					if key != "" && key == codexCacheKey(home) {
						cache.Entries[key] = modelSnapshot{Saved: time.Now(), Codex: models}
						cache.save()
					}
				}
				catalogs[name] = result
				if name == defaultName() {
					packet.Models, packet.ModelError = result.Models, result.Error
				}
			})
		}()
	}
	refresh := func() { loadInstance(defaultName(), true) }
	var win *workbenchWindow
	var reviewer reviewController
	defer reviewer.stopLive()
	defer reviewer.close(&packet)
	var commands <-chan chatCommand
	var done <-chan struct{}
	var lastAgy time.Time
	var mentionSeq int
	var stopMentions context.CancelFunc

	// 按当前账号确认独立登录后加载模型，区分未登录、检测中与网络错误；仅明确未登录时清空既有账号与模型缓存。
	queryModels := func(force bool) {
		freshSince := lastAgy
		if entry := cache.Entries[packet.AgyCurrent]; entry.Google != nil {
			freshSince = entry.Saved
		}
		if !force && packet.AgyCurrent != "" && packet.AgyCatalog != nil && packet.AgyError == "" && time.Since(freshSince) < modelFreshness {
			return
		}
		if packet.AgyChecking || isAgyAccountAction(packet.CLIBusy) || !force && time.Since(lastAgy) < 15*time.Second || slices.Contains(packet.MissingCLI, "Antigravity") {
			return
		}
		lastAgy = time.Now()
		packet.AgyChecking = true
		current := lastAgy
		identity := packet.AgyCurrent
		entries := maps.Clone(cache.Entries)
		if packet.AgyCurrent != "" && packet.AgyCatalog == nil {
			packet.AgyCatalog = entries[packet.AgyCurrent].Google
		}
		go func() {
			ctx, cancel := context.WithTimeout(loopCtx, 30*time.Second)
			defer cancel()
			ctx = withAgyHome(ctx, agyProfileHome(dir, identity))
			account, verified := verifiedAgyAccount(agyContextHome(ctx))
			var e error
			if force || !verified {
				account, e = checkAgyLogin(ctx, dir)
			}
			if e == nil && isAgyGoogleID(identity) && account != identity {
				e = errAgyLogin
			}
			var catalog *agyCatalog
			if e == nil {
				// 身份确认后先发布缓存，实时查询仍在后台继续。
				entry := entries[account]
				cached := entry.Google
				dispatch(func() {
					if current != lastAgy {
						return
					}
					if packet.AgyCurrent != account {
						packet.AgyCatalog = nil
					}
					if packet.AgyCurrent != "" && packet.AgyCurrent != account || account == "gemini" || account == "custom" {
						packet.Limits = replaceAgentLimits(packet.Limits, "Antigravity", nil)
						updateQuotaStatus("Antigravity", func(s *quotaProviderStatus) { s.UpdatedAt, s.Error = 0, "" })
					}
					packet.AgyCurrent, packet.AgyNeedsLogin = account, false
					if cache.LastGoogle != account && (cache.LastGoogle != "" || cached != nil) {
						cache.LastGoogle = account
						cache.save()
					}
					if packet.AgyCatalog == nil && cached != nil {
						packet.AgyCatalog = cached
						packet.Stars = cached.favorites(packet.Stars)
						packet.AgyError = ""
					}
				})
				if force || cached == nil || time.Since(entry.Saved) >= modelFreshness {
					catalog, e = agyModels(ctx)
				}
			}
			dispatch(func() {
				if current != lastAgy {
					return
				}
				packet.AgyChecking = false
				if errors.Is(e, errAgyLogin) {
					packet.AgyNeedsLogin = true
					packet.markAgySignedOut(identity)
					cache.LastGoogle = ""
					cache.save()
					packet.AgyCurrent = ""
					packet.AgyCatalog = nil
					packet.Limits = replaceAgentLimits(packet.Limits, "Antigravity", nil)
					updateQuotaStatus("Antigravity", func(s *quotaProviderStatus) { s.UpdatedAt, s.Error = 0, "" })
					packet.AgyError = e.Error()
					return
				}
				packet.AgyNeedsLogin = false
				if catalog != nil {
					packet.AgyCatalog = catalog
					packet.Stars = catalog.favorites(packet.Stars)
					if isAgyGoogleID(account) && e == nil {
						cache.LastGoogle = account
						cache.Entries[account] = modelSnapshot{Saved: time.Now(), Google: catalog}
						cache.save()
					}
				}
				packet.AgyError = ""
				if e != nil {
					packet.AgyError = "暂时无法获取 Antigravity 模型，请重试"
					if packet.AgyCurrent == "" {
						packet.AgyError = e.Error()
					}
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
	// 仅查找本机程序，不启动客户端。
	checkCLI()
	// 仅预览上次目录，登录身份始终由本次检测决定。
	if !slices.Contains(packet.MissingCLI, "Antigravity") {
		packet.AgyCatalog = cache.Entries[packet.AgyCurrent].Google
	}
	save := func() {
		if writable {
			if err := store.save(); err != nil {
				packet.Notice = "会话保存失败：" + err.Error()
			}
		}
	}
	var refreshUsage func(string, bool)
	// 分平台并行查询并各自独立回传，失败时保留上次有效缓存并记录脱敏原因，避免慢接口拖垮整页。
	refreshUsage = func(target string, retryIfBusy bool) {
		wantCodex := target == "" || target == "Codex"
		wantAgy := target == "" || target == "Antigravity"
		if wantCodex {
			defaultCodex := ""
			if len(packet.Profiles) > 0 {
				defaultCodex = packet.Profiles[0]
			}
			authMode := health[defaultCodex].AuthMode
			switch {
			case slices.Contains(packet.MissingCLI, "Codex"):
				updateQuotaStatus("Codex", func(s *quotaProviderStatus) { s.Checking, s.Error = false, "" })
			case packet.InstanceReady && len(packet.Profiles) == 0:
				packet.Limits = replaceAgentLimits(packet.Limits, "Codex", nil)
				updateQuotaStatus("Codex", func(s *quotaProviderStatus) { s.Checking, s.UpdatedAt, s.Error = false, 0, "" })
			case defaultCodex != "" && (authMode == "apikey" || authMode == "custom"):
				packet.Limits = replaceAgentLimits(packet.Limits, "Codex", nil)
				updateQuotaStatus("Codex", func(s *quotaProviderStatus) { s.Checking, s.UpdatedAt, s.Error = false, 0, "" })
			case codexChecking:
				if retryIfBusy {
					codexRetry = true
				}
			default:
				codexRetry = false
				codexChecking = true
				probedDefault = false
				pendingCodexLimits = nil
				updateQuotaStatus("Codex", func(s *quotaProviderStatus) { s.Checking, s.Error = true, "" })
				current, h := profileCtx, helper
				go func() {
					ctx, cancel := context.WithTimeout(loopCtx, 20*time.Second)
					defer cancel()
					limits, err := fetchCodexLimits(ctx, h)
					dispatch(func() {
						if current != profileCtx {
							return
						}
						codexChecking = false
						if probedDefault {
							// 逐账号探测已直接替换默认账号窗口，丢弃慢查询旧结果，仅补合实时通知。
							probedDefault = false
							if len(pendingCodexLimits) > 0 {
								packet.Limits = mergeCodexLimits(packet.Limits, pendingCodexLimits)
							}
							pendingCodexLimits = nil
							updateQuotaStatus("Codex", func(s *quotaProviderStatus) { s.Checking = false })
						} else if err != nil {
							if quotaAuthHint(err.Error()) {
								// 明确认证失效或令牌被撤销时立即清空旧额度缓存，避免继续展示过期数值。
								packet.Limits = replaceAgentLimits(packet.Limits, "Codex", nil)
								pendingCodexLimits = nil
								updateQuotaStatus("Codex", func(s *quotaProviderStatus) {
									s.Checking = false
									s.UpdatedAt = 0
									s.Error = err.Error()
								})
							} else {
								// 临时网络或超时失败保留上次成功缓存，仅合并期间收到的实时推送。
								if len(pendingCodexLimits) > 0 {
									packet.Limits = mergeCodexLimits(packet.Limits, pendingCodexLimits)
								}
								pendingCodexLimits = nil
								updateQuotaStatus("Codex", func(s *quotaProviderStatus) {
									s.Checking = false
									s.Error = err.Error()
								})
							}
						} else {
							next := replaceAgentLimits(packet.Limits, "Codex", limits)
							packet.Limits = mergeCodexLimits(next, pendingCodexLimits)
							pendingCodexLimits = nil
							updateQuotaStatus("Codex", func(s *quotaProviderStatus) {
								s.Checking = false
								s.UpdatedAt = time.Now().UnixMilli()
								s.Error = ""
							})
						}
						if codexRetry {
							codexRetry = false
							refreshUsage("Codex", false)
						}
					})
				}()
			}
		}
		if wantAgy {
			switch {
			case slices.Contains(packet.MissingCLI, "Antigravity"):
				updateQuotaStatus("Antigravity", func(s *quotaProviderStatus) { s.Checking, s.Error = false, "" })
			case packet.AgyCurrent == "gemini" || packet.AgyCurrent == "custom":
				packet.Limits = replaceAgentLimits(packet.Limits, "Antigravity", nil)
				updateQuotaStatus("Antigravity", func(s *quotaProviderStatus) { s.Checking, s.UpdatedAt, s.Error = false, 0, "" })
			case isAgyAccountAction(packet.CLIBusy):
				if retryIfBusy {
					agyRetry = true
				}
			case agyChecking:
				if retryIfBusy {
					agyRetry = true
				}
			default:
				agyRetry = false
				agyChecking = true
				updateQuotaStatus("Antigravity", func(s *quotaProviderStatus) { s.Checking, s.Error = true, "" })
				current, identity := profileCtx, packet.AgyCurrent
				go func() {
					ctx, cancel := context.WithTimeout(loopCtx, 20*time.Second)
					defer cancel()
					limits, err := fetchAgyLimits(withAgyHome(ctx, agyProfileHome(dir, identity)), dir)
					dispatch(func() {
						if current != profileCtx {
							return
						}
						agyChecking = false
						if identity != packet.AgyCurrent || packet.AgyCurrent == "gemini" || packet.AgyCurrent == "custom" {
							updateQuotaStatus("Antigravity", func(s *quotaProviderStatus) { s.Checking, s.Error = false, "" })
						} else if err != nil {
							updateQuotaStatus("Antigravity", func(s *quotaProviderStatus) {
								s.Checking = false
								s.Error = err.Error()
							})
						} else {
							packet.Limits = replaceAgentLimits(packet.Limits, "Antigravity", limits)
							updateQuotaStatus("Antigravity", func(s *quotaProviderStatus) {
								s.Checking = false
								s.UpdatedAt = time.Now().UnixMilli()
								s.Error = ""
							})
						}
						if agyRetry {
							agyRetry = false
							refreshUsage("Antigravity", false)
						}
					})
				}()
			}
		}
	}
	// 切换默认目录或登录身份后，旧连接的模型、诊断和额度不再适用。
	resetDefault := func() {
		cancelProfiles()
		base = homes()
		profileCtx, cancelProfiles = profileContext(base)
		helper = newCodexHelper(profileCtx, 30*time.Second, startCodexProbe(dir))
		modelsForWindow = helper.models
		for name := range queries {
			clearCatalog(name)
		}
		packet.Diagnostics, packet.Models, packet.Limits, pendingCodexLimits = nil, nil, nil, nil
		probedDefault, codexChecking, agyChecking, codexRetry, agyRetry = false, false, false, false, false
		quotaStatus = map[string]quotaProviderStatus{}
		packet.QuotaStatus = nil
		packet.ModelError = ""
		packet.ProfileLimits = nil
		packet.Diagnosing, packet.Checking = false, false
		restoreCodex()
	}
	// 安装、路径切换和手动检测共用版本读取流程，过期回调不再覆盖新目录。
	diagnose := func(reset bool, selected string) {
		if reset {
			resetDefault()
			packet.AgyCatalog, packet.AgyError = nil, ""
			lastAgy = time.Time{}
			packet.AgyChecking, packet.AgyNeedsLogin = false, false
			for name := range catalogs {
				clearCatalog(name)
			}
			refresh()
			if slices.Contains(packet.Profiles, selected) && selected != packet.Profiles[0] {
				loadInstance(selected, true)
			}
			queryModels(true)
		}
		if !packet.Diagnosing {
			packet.Diagnosing = true
			checkCLI()
			current, h := profileCtx, helper
			identity := packet.AgyCurrent
			go func() {
				results := diagnoseCLI(current, dir, h, agyProfileHome(dir, identity))
				dispatch(func() {
					if current != profileCtx {
						return
					}
					if identity != packet.AgyCurrent {
						results = slices.DeleteFunc(results, func(d cliDiagnostic) bool { return d.Agent == "Antigravity" })
					}
					packet.Diagnostics = results
					packet.Diagnosing = false
				})
			}()
		}
	}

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
						// 实时额度更新不延长账号登录检测的有效期。
						status := health[p.Name]
						status.QuotaUpdatedAt = time.Now().UnixMilli()
						health[p.Name] = status
						break
					}
				}
				return
			}
			if codexChecking {
				pendingCodexLimits = mergeCodexLimits(pendingCodexLimits, e.limits)
			}
			packet.Limits = mergeCodexLimits(packet.Limits, e.limits)
			updateQuotaStatus("Codex", func(s *quotaProviderStatus) {
				s.UpdatedAt = time.Now().UnixMilli()
				s.Error = ""
			})
			return
		}
		// 分屏与当前会话共享增量通道，未订阅的会话仍只保留后台状态。
		skipSnapshot = e.Delta != ""
		if skipSnapshot {
			s := store.find(e.ID)
			if s == nil || len(s.Partial)+len(e.Delta) > maxLogBytes {
				return
			}
			store.update(e)
			if win != nil && (e.ID == packet.Selected || slices.Contains(store.observed, e.ID) || store.remoteObserved[e.ID] > 0 || (packet.Selected > 0 && s.ParentID == packet.Selected)) && s.belongsTo(packet.State.dirs) {
				win.enqueue(workspacePacket{Selected: e.ID, Delta: e.Delta})
			}
			return
		}
		if e.changes != nil {
			store.rounds = keepRound(store.rounds, e.changes)
			if packet.Review != nil && packet.Review.Session == e.ID && (packet.Review.Mode == "round" || packet.Review.Mode == "checkpoint") {
				reviewer.close(&packet)
			}
		}
		store.update(e)
		if e.Done && e.predict && !e.Failed && e.Body != "" && currentSettings().Agent.PromptSuggestions {
			if s := store.find(e.ID); s != nil && s.canSuggest() {
				send, thread := s.SendID, s.Thread
				startSuggestion(s.ID, thread, func(text string) {
					dispatch(func() {
						if store.find(s.ID) == s && s.SendID == send && s.Thread == thread && s.canSuggest() && currentSettings().Agent.PromptSuggestions {
							s.suggestion = text
						}
					})
				})
			}
		}
		if e.Done && e.Failed && (e.Agent == "Codex" || e.Agent == "Claude Code") && quotaAuthHint(e.Body) {
			if s := store.find(e.ID); s != nil {
				target := s.Profile
				if e.Agent == "Claude Code" {
					target = s.ClaudeProfile
					if target == "" {
						for _, p := range store.profiles {
							if p.Claude && !p.Disabled {
								target = p.Name
								break
							}
						}
					}
				} else if target == "" && len(packet.Profiles) > 0 {
					target = packet.Profiles[0]
				}
				if target != "" {
					if e.Agent == "Codex" {
						packet.setProfileLimits(target, nil)
						if store.profiles.matchesCodex(target, base.codex) {
							updateQuotaStatus("Codex", func(qs *quotaProviderStatus) {
								qs.UpdatedAt = 0
								qs.Error = "未登录或授权已过期，请重新登录 Codex"
							})
						}
					}
					if cur := health[target]; !cur.Checking && !cur.Authenticating {
						check(target)
					}
				}
			}
		}
		if e.Done || e.Thread != "" || e.Approval != "" || len(e.subtasks) > 0 || e.steering != nil && e.steering.id != 0 {
			save()
		}
	}
	// activateAgy 只改变新会话的默认账号，旧会话和已入队任务保留绑定。
	activateAgy := func(id string) {
		if e := packet.selectAgyDefault(agyProfiles, id); e != nil {
			packet.CLIMessage = e.Error()
			return
		}
		packet.AgyCurrent = id
		packet.Diagnostics = slices.DeleteFunc(slices.Clone(packet.Diagnostics), func(d cliDiagnostic) bool { return d.Agent == "Antigravity" })
		packet.AgyNeedsLogin = false
		packet.AgyCatalog, packet.AgyError = nil, ""
		packet.Limits = replaceAgentLimits(packet.Limits, "Antigravity", nil)
		updateQuotaStatus("Antigravity", func(s *quotaProviderStatus) { s.UpdatedAt, s.Error = 0, "" })
		lastAgy, packet.AgyChecking = time.Time{}, false
		queryModels(false)
		refreshUsage("Antigravity", true)
	}

	// 旧版快照由官方 CLI 在后台逐个核验，恢复期间允许用户继续操作工作台。
	var pendingLegacy []string
	if !slices.Contains(packet.MissingCLI, "Antigravity") {
		for _, a := range packet.AgyAccounts {
			if needsLegacyAgyLogin(dir, a) {
				if a.Default {
					pendingLegacy = slices.Insert(pendingLegacy, 0, a.ID)
				} else {
					pendingLegacy = append(pendingLegacy, a.ID)
				}
			}
		}
	}
	if len(pendingLegacy) > 0 {
		go func() {
			logins, err := legacyAgyLogins(dir)
			if err != nil {
				dispatch(func() { packet.Notice = "无法读取旧版 Antigravity 登录，原文件已保留" })
				return
			}
			for _, id := range pendingLegacy {
				if loopCtx.Err() != nil {
					return
				}
				if logins[id] == nil {
					continue
				}
				snap, err := verifyLegacyAgyLogin(loopCtx, id, logins[id], agyGoogleStatus)
				dispatch(func() {
					if err != nil {
						if !packet.agySignedIn(id) {
							packet.Notice = "未能验证旧版 Antigravity 登录，请在账号管理中重新登录"
						}
						return
					}
					restored, e := packet.restoreLegacyAgyLogin(dir, id, snap)
					if e != nil {
						packet.Notice = "保存旧版 Antigravity 登录失败，原文件已保留"
					} else if restored && packet.AgyCurrent == "" && !isAgyAccountAction(packet.CLIBusy) {
						activateAgy(id)
					}
				})
			}
		}()
	}

	book := loadAutomations(store.file, time.Now())
	alarm := time.NewTimer(time.Until(time.Now().Truncate(time.Minute).Add(time.Minute)))
	defer alarm.Stop()
	for {
		saveAfterSchedule := false
		runAutomation := func(a *automation) error {
			if err := a.enqueue(time.Now(), store, &packet, writable); err != nil {
				return err
			}
			saveAfterSchedule = true
			return nil
		}
		var sendStart time.Time
		var sendSession int
		select {
		case <-alarm.C:
			now := time.Now()
			alarm.Reset(time.Until(now.Truncate(time.Minute).Add(time.Minute)))
			if e := book.tick(now, runAutomation); e != nil {
				warn(e)
			}
			if !saveAfterSchedule {
				continue
			}
		case state, ok := <-updates:
			if !ok {
				if win != nil {
					defer close(win.packets)
				}
				return
			}
			// 设置保存会推送工作台状态，在调度线程中应用新上限，已启动的任务继续运行。
			store.limit = currentSettings().Agent.ParallelLimit
			if !currentSettings().Agent.PromptSuggestions {
				for _, s := range store.items {
					s.suggestion = ""
				}
			}
			if state.Activate && done != nil {
				select {
				case <-done:
					stopAgyLogin()
					win = nil
					commands = nil
					done = nil
				default:
				}
			}
			reviewer.onWorkspaceUpdate(&packet, state)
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
					warnNative(fmt.Errorf("打开工作台失败：%w", err))
					continue
				}
				commands, done = win.commands, win.done
				packet.ProcessedSend = 0
				reporting = false
				packet.Rows = nil
				packet.DailyBuckets = nil
			}
		case <-done:
			stopAgyLogin()
			reviewer.stopLive()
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
			if req := cmd.remoteRound; req != nil {
				req.read(store, packet.State.dirs)
				continue
			}
			if c := cmd.remoteCommand; c != nil {
				id, err := c.execute(store, &packet, writable)
				c.reply <- remoteCommandResult{id, err}
				if err != nil {
					continue
				}
				saveAfterSchedule = true
				break
			}
			if watch := cmd.remoteWatch; watch != nil {
				store.watchRemote(watch, packet.State.dirs)
				break
			}
			if c := cmd.automation; c != nil {
				e := book.change(c, time.Now(), packet.State.dirs, runAutomation)
				c.reply <- automationResult{book.Tasks, e}
				if !saveAfterSchedule {
					continue
				}
				break
			}
			if cmd.Action == "openCLI" && cmd.Request.Lead == "Antigravity" {
				cmd.Action = "addAgyAccount"
			}
			if cmd.Action == "warmAgy" {
				// 仅使用已登记的目录和当前账号，预热不改变工作台快照或通知。
				q := cmd.Request
				q.ID, q.Lead, q.agyProfile = cmd.ID, "Antigravity", packet.AgyCurrent
				root := packet.State.dirs[q.Project]
				if !writable || root == "" || store.jobs[q.ID] != nil || packet.CLIBusy != "" {
					continue
				}
				if s := store.find(q.ID); s != nil {
					if s.Project != q.Project || !s.belongsTo(packet.State.dirs) || s.Status == "已归档" {
						continue
					}
					root = s.Dir
					if packet.agySignedIn(s.AgyProfile) {
						q.agyProfile = s.AgyProfile
					}
				} else if q.Project == standaloneChat || q.WorktreeDir != "" {
					continue
				}
				if q.Review {
					q.Write = true
				}
				if !packet.agySignedIn(q.agyProfile) {
					continue
				}
				q.agyHome = agyProfileHome(dir, q.agyProfile)
				warmAgy(loopCtx, q, root)
				continue
			}
			if writable {
				packet.Notice = ""
			}
			switch cmd.Action {
			case "allowSecret", "denySecret":
				if e := store.jobs[cmd.ID].resolveSecret(cmd, secrets); e != nil {
					packet.Notice = e.Error()
				} else if cmd.SaveSecret && secrets != nil {
					packet.SecretNames = secrets.names()
				}
			case "saveSecret", "deleteSecret":
				packet.SecretSeq = cmd.SendID
				if secrets == nil {
					packet.SecretError = "密钥保险箱不可用，已禁止写入"
				} else if e := secrets.update(cmd.SecretName, cmd.Text, cmd.Action == "deleteSecret"); e != nil {
					packet.SecretError = e.Error()
				} else {
					packet.SecretError = ""
					packet.SecretNames = secrets.names()
				}
			case "saveRelay", "deleteRelay", "probeRelay", "listRelayModels", "testRelay":
				if packet.RelayBusy {
					break
				}
				packet.RelaySeq = cmd.SendID
				packet.RelayNotice = packet.RelayError
				if packet.RelayError != "" {
					break
				}
				packet.RelayModels = nil
				if cmd.Action == "probeRelay" || cmd.Action == "listRelayModels" || cmd.Action == "testRelay" {
					a, err := store.probeAccount(cmd.Relay)
					if err != nil {
						packet.RelayNotice = err.Error()
						break
					}
					packet.RelayBusy = true
					packet.RelayNotice = "正在连接…"
					go func(action string) {
						models, msg := a.probe(loopCtx, action)
						dispatch(func() { packet.RelayBusy = false; packet.RelayNotice = msg; packet.RelayModels = models })
					}(cmd.Action)
				} else if e := store.changeRelay(cmd.Action, cmd.Relay); e != nil {
					packet.RelayNotice = e.Error()
				} else {
					packet.Relays = store.relayList()
				}
			case "instanceModels":
				loadInstance(cmd.Request.Profile, cmd.Force)
			case "loginProfile", "logoutProfile":
				name := cmd.Request.Profile
				p, e := store.profiles.resolve(name)
				if packet.CLIBusy == "installCLI" || packet.CLIBusy == "updateCLI" {
					packet.Notice = "请等待安装或更新完成"
					break
				}
				if e != nil || health[name].Checking || store.running(name) > 0 || slices.ContainsFunc(store.queue, func(q agentRequest) bool { return q.codex.Name == name || q.claude.Name == name }) {
					packet.Notice = "请确认账号可用，并等待该账号的任务结束"
					break
				}
				logout := cmd.Action == "logoutProfile"
				label := "等待浏览器登录"
				if logout {
					label = "正在退出…"
				}
				previous := health[name]
				probeSeq[name]++
				authSeq[name]++
				seq := authSeq[name]
				authCtx, cancelAuth := context.WithCancel(loopCtx)
				authOps[name] = pendingAuth{cancel: cancelAuth, seq: seq, previous: previous, logout: logout}
				health[name] = profileStatus{Checking: true, Authenticating: true, agentHealth: agentHealth{Login: label}}
				clearCatalog(name)
				go func() {
					defer cancelAuth()
					err := profileAuth(authCtx, filepath.Dir(store.file), p, logout)
					dispatch(func() {
						if authSeq[name] != seq {
							return
						}
						delete(authOps, name)
						delete(health, name)
						if err != nil {
							// 保留退出前的有效状态，首次授权取消后仍可在原账号上重试。
							health[name] = previous
							packet.Notice = "退出未完成，请重试"
							if !logout {
								health[name] = profileStatus{agentHealth: agentHealth{Login: "未登录", CheckedAt: time.Now().Unix()}}
								packet.Notice = "登录未完成，请重试"
							}
							return
						}
						if base.codex == p.Home || base.claude == p.Home {
							resetDefault()
							if base.codex != "" && (!logout || p.Claude) {
								refresh()
							}
						} else if !p.Claude {
							packet.ProfileLimits = maps.Clone(packet.ProfileLimits)
							delete(packet.ProfileLimits, name)
							if !logout {
								loadInstance(name, true)
							}
						}
						check(name)
					})
				}()
			case "cancelLogin":
				name := cmd.Request.Profile
				op, ok := authOps[name]
				if !ok {
					break
				}
				authSeq[name]++
				delete(authOps, name)
				op.cancel()
				prev := op.previous
				prev.Checking = false
				prev.Authenticating = false
				if op.logout {
					health[name] = prev
					packet.Notice = "已取消退出"
				} else {
					if prev.Login == "" {
						prev = profileStatus{agentHealth: agentHealth{Login: "未登录", CheckedAt: time.Now().Unix()}}
					}
					health[name] = prev
					packet.Notice = "已取消登录"
				}
			case "probeCodexProvider":
				if packet.CodexProviderBusy {
					break
				}
				packet.CodexProviderSeq = cmd.SendID
				packet.CodexProviderModels = nil
				baseURL, apiKey, err := store.prepareCodexProviderProbe(cmd.CodexProvider)
				if err != nil {
					packet.CodexProviderNotice = err.Error()
					break
				}
				packet.CodexProviderBusy = true
				packet.CodexProviderNotice = "正在连接…"
				go func(targetBase, targetKey string) {
					models, msg := probeCodexProviderModels(loopCtx, targetBase, targetKey)
					dispatch(func() {
						packet.CodexProviderBusy = false
						packet.CodexProviderNotice = msg
						packet.CodexProviderModels = models
					})
				}(baseURL, apiKey)
			case "addCodexProvider", "saveCodexProvider":
				if packet.CodexProviderBusy {
					break
				}
				packet.CodexProviderSeq = cmd.SendID
				packet.CodexProviderModels = nil
				packet.CodexProviderNotice = packet.ProfileError
				if packet.CodexProviderNotice != "" {
					break
				}
				if cmd.Action == "saveCodexProvider" && health[strings.TrimSpace(cmd.CodexProvider.Profile)].Authenticating {
					packet.CodexProviderNotice = "请等待账号登录或退出完成"
					break
				}
				var saved agentProfile
				var err error
				if cmd.Action == "addCodexProvider" {
					saved, err = store.addCodexProvider(cmd.CodexProvider)
				} else {
					saved, err = store.saveCodexProvider(cmd.CodexProvider)
				}
				if err != nil {
					packet.CodexProviderNotice = err.Error()
					break
				}
				packet.CodexProviderNotice = ""
				clearCatalog(saved.Name)
				probeSeq[saved.Name]++
				delete(health, saved.Name)
				packet.setProfileLimits(saved.Name, nil)
				syncProfiles()
				if homes() != base || base.codex == saved.Home {
					resetDefault()
					if base.codex != "" && !slices.Contains(packet.MissingCLI, "Codex") {
						refresh()
					}
				}
				if !saved.Disabled {
					// 立即预填托管标记与公开连接摘要并触发探测，避免刷新期间界面闪烁。
					seed := agentHealth{AuthMode: "apikey", Managed: true}
					applyCodexConfigSummary(&seed, readCodexConfigPublic(saved.Home))
					health[saved.Name] = profileStatus{agentHealth: seed}
					check(saved.Name)
				}
			case "probeProfile":
				check(cmd.Request.Profile)
			case "saveProfile", "addProfile", "addLoginProfile", "removeProfile", "defaultProfile":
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
							if !cmd.Config.Claude {
								packet.setProfileLimits(cmd.Config.Name, nil)
							}
						}
						syncProfiles()
						if homes() != base {
							resetDefault()
						}
					}
				}

			case "watchGit", "pauseGit":
				// 预读和隐藏不推送空快照，避免打断正在打开的弹窗。
				reviewer.handle(&packet, store, cmd, func(f func()) {
					dispatch(func() {
						before := packet.Review
						f()
						skipSnapshot = before == packet.Review
					})
				})
				continue
			case "review", "undoFile", "closeReview", "gitAction", "checkpointAction":
				if cmd.Action == "checkpointAction" && !writable {
					packet.Notice = "当前窗口只读"
					break
				}
				reviewer.handle(&packet, store, cmd, dispatch)
			case "saveAgyAccount":
				packet.Changed = cmd.SendID
				packet.ChangeError = ""
				if e := packet.changeAgyAccount(agyProfiles, cmd.AgyAccount, false); e != nil {
					packet.ChangeError = e.Error()
				}
			case "removeAgyAccount":
				packet.Changed = cmd.SendID
				packet.ChangeError = ""
				if packet.AgyProfileError != "" {
					packet.ChangeError = packet.AgyProfileError
					break
				}
				if isAgyAccountAction(packet.CLIBusy) {
					packet.ChangeError = "请先等待 Antigravity 账号操作完成"
					break
				}
				if store.agyInUse(cmd.AgyAccount.ID) {
					packet.ChangeError = "此账号还有任务，结束后才能移除"
					break
				}
				prevAccounts := slices.Clone(packet.AgyAccounts)
				if e := packet.changeAgyAccount(agyProfiles, cmd.AgyAccount, true); e != nil {
					packet.ChangeError = e.Error()
					break
				}
				id := cmd.AgyAccount.ID
				if isAgyGoogleID(id) {
					if e := removeAgyLogin(agyProfileHome(dir, id)); e != nil {
						_ = writeAgyAccounts(agyProfiles, prevAccounts)
						packet.AgyAccounts = prevAccounts
						packet.ChangeError = e.Error()
						break
					}
				}
				delete(cache.Entries, id)
				cache.save()
				if packet.AgyCurrent == id {
					packet.AgyCurrent, packet.AgyCatalog, packet.AgyError = "", nil, ""
					packet.Limits = replaceAgentLimits(packet.Limits, "Antigravity", nil)
					lastAgy, packet.AgyChecking = time.Time{}, false
					for _, a := range packet.AgyAccounts {
						if a.SignedIn {
							packet.AgyCurrent = a.ID
							break
						}
					}
					queryModels(false)
					refreshUsage("Antigravity", true)
				}
			case "cancelAgyLogin":
				if cmd.SendID == packet.CLISeq {
					stopAgyLogin()
				}
			case "addAgyAccount":
				if packet.CLIBusy != "" {
					break
				}
				seq := cmd.SendID
				label, expectedID := cmd.AgyAccount.Label, cmd.AgyAccount.ID
				packet.CLICanceled = false
				packet.CLIAgent, packet.CLIMessage, packet.CLIUpdate, packet.CLISeq = "Antigravity", "", false, seq
				if packet.AgyProfileError != "" {
					packet.CLIMessage = packet.AgyProfileError
					break
				}
				if slices.Contains(packet.MissingCLI, "Antigravity") {
					packet.CLIMessage = "请先安装 Antigravity CLI"
					break
				}
				packet.CLIBusy = "addAgyAccount"
				loginCtx, cancel := context.WithCancel(loopCtx)
				cancelAgyLogin = cancel
				agyLoginDone = make(chan struct{})
				go func(finished chan struct{}) {
					id, snap, addErr := loginAgyAccount(loginCtx)
					canceled := loginCtx.Err() != nil
					cancel()
					close(finished)
					dispatch(func() {
						cancelAgyLogin, agyLoginDone = nil, nil
						packet.CLIBusy = ""
						if addErr != nil || canceled {
							packet.CLICanceled = canceled
							if !canceled {
								packet.CLIMessage = addErr.Error()
							}
							return
						}
						if expectedID != "" && expectedID != id {
							packet.CLIMessage = "登录的账号与所选账号不同，请选择原账号或使用添加账号"
							return
						}
						if !snap.valid() || !isAgyGoogleID(id) {
							packet.CLIMessage = "登录凭据无效，请重新授权"
							return
						}
						if store.agyInUse(id) {
							packet.CLIMessage = "此账号正在执行任务，已保留原登录"
							return
						}
						if label == "" && !slices.ContainsFunc(packet.AgyAccounts, func(a agyAccount) bool { return a.ID == id }) {
							label = snap.Email
						}
						prior := packet.AgyAccounts
						if e := packet.ensureAgyAccount(agyProfiles, id, label); e != nil {
							packet.CLIMessage = e.Error()
							return
						}
						if e := installAgyLogin(agyProfileHome(dir, id), snap); e != nil {
							if restore := writeAgyAccounts(agyProfiles, prior); restore == nil {
								packet.AgyAccounts = prior
							} else {
								packet.AgyProfileError = restore.Error()
							}
							packet.CLIMessage = e.Error()
							return
						}
						activateAgy(id)
					})
				}(agyLoginDone)
			case "switchAgyAccount":
				if packet.CLIBusy != "" {
					break
				}
				seq := cmd.SendID
				packet.CLICanceled = false
				targetID := strings.TrimSpace(cmd.AgyAccount.ID)
				packet.CLIAgent, packet.CLIMessage, packet.CLIUpdate, packet.CLISeq = "Antigravity", "", false, seq
				if packet.AgyProfileError != "" {
					packet.CLIMessage = packet.AgyProfileError
					break
				}
				if slices.Contains(packet.MissingCLI, "Antigravity") {
					packet.CLIMessage = "请先安装 Antigravity CLI"
					break
				}
				if !packet.agySignedIn(targetID) {
					packet.CLIMessage = "请重新登录此账号"
					break
				}
				packet.CLIBusy = "switchAgyAccount"
				go func() {
					id, e := checkAgyLogin(withAgyHome(loopCtx, agyProfileHome(dir, targetID)), dir)
					dispatch(func() {
						packet.CLIBusy = ""
						if e != nil || id != targetID {
							packet.CLIMessage = "账号校验失败，请重新登录"
							if errors.Is(e, errAgyLogin) || e == nil {
								packet.markAgySignedOut(targetID)
							}
							return
						}
						activateAgy(targetID)
					})
				}()
			case "downloadCLI", "installCLI", "updateCLI", "checkCLI":
				if packet.CLIBusy != "" {
					break
				}
				agent, action := cmd.Request.Lead, cmd.Action
				packet.CLICanceled = false
				cliCtx := loopCtx
				// 回传发起操作的编号，只有对应的安装完成后才能继续登录。
				packet.CLIAgent, packet.CLIMessage, packet.CLIUpdate, packet.CLISeq = agent, "", false, cmd.SendID
				if action == "installCLI" || action == "updateCLI" {
					if len(store.jobs) > 0 || len(store.queue) > 0 {
						packet.CLIMessage = "请等待运行和排队的任务结束"
						break
					}
					if slices.ContainsFunc(store.profiles, func(p agentProfile) bool { return health[p.Name].Authenticating }) {
						packet.CLIMessage = "请等待账号登录或退出完成"
						break
					}
				}
				packet.CLIBusy = action
				go func() {
					result, err := manageCLI(cliCtx, dir, agent, action)
					dispatch(func() {
						packet.CLIBusy = ""
						if err != nil {
							packet.CLIMessage = err.Error()
							return
						}
						packet.CLIMessage, packet.CLIUpdate = result.Message, result.UpdateAvailable
						// 安装后只检查刚连接的提供商，已安装的其他账号继续使用原有连接。
						if action == "installCLI" {
							checkCLI()
							packet.Diagnostics = slices.DeleteFunc(slices.Clone(packet.Diagnostics), func(d cliDiagnostic) bool { return d.Agent == agent })
							if agent == "Codex" && base.codex != "" {
								refresh()
							}
						}
						if action == "installCLI" && agent == "Antigravity" {
							packet.AgyCatalog, packet.AgyError = nil, ""
							packet.Limits = replaceAgentLimits(packet.Limits, "Antigravity", nil)
							updateQuotaStatus("Antigravity", func(s *quotaProviderStatus) { s.UpdatedAt, s.Error = 0, "" })
							lastAgy, packet.AgyChecking, packet.AgyNeedsLogin = time.Time{}, false, false
							queryModels(false)
						}
						if action == "updateCLI" {
							diagnose(true, cmd.Request.Profile)
						}
					})
				}()
			case "refreshCLI", "diagnoseCLI":
				if cmd.Action == "refreshCLI" {
					packet.CLIMessage, packet.CLIUpdate = "", false
				}
				diagnose(cmd.Action == "refreshCLI", cmd.Request.Profile)
			case "mentions":
				project := cmd.Request.Project
				projectRoot := packet.State.dirs[project]
				if projectRoot == "" || project == standaloneChat || cmd.ID != packet.Selected {
					continue
				}
				tree := cmd.Request.WorktreeDir
				if item := store.find(cmd.ID); item != nil {
					if item.Project != project || !item.belongsTo(packet.State.dirs) {
						continue
					}
					tree = item.WorktreeDir
				}
				root := projectRoot
				if tree != "" {
					root, _ = registeredWorktree(projectRoot, tree)
					if root == "" {
						continue
					}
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
						// 项目归属按主目录校验，候选来自会话实际使用的工作树。
						item := store.find(cmd.ID)
						if seq != mentionSeq || cmd.ID != packet.Selected || packet.State.dirs[project] != projectRoot ||
							item != nil && (item.Project != project || item.WorktreeDir != tree || !item.belongsTo(packet.State.dirs)) {
							skipSnapshot = true
							return
						}
						packet.MentionQuery = needle
						packet.MentionProject = project
						packet.MentionFiles = paths
						packet.MentionDirs = dirs
					})
				}()
			case "models":
				name := cmd.Request.Profile
				if name == "" {
					name = defaultName()
				}
				loadInstance(name, cmd.Force)
				if !cmd.Force {
					queryModels(false)
				}
			case "agyModels":
				queryModels(cmd.Force)
			case "refreshAgyModels":
				if !packet.AgyChecking {
					lastAgy = time.Time{}
					queryModels(true)
				}
				if packet.CLIAgent == "Antigravity" {
					packet.CLIMessage = ""
				}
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
				// 进入账号页时也能识别从官网安装的组件，不要求重启工作台。
				checkCLI()
			case "refreshUsage":
				refreshUsage(cmd.Request.Lead, false)
			case "observe":
				// 最多三个分屏和一个临时引用预览。
				if len(cmd.IDs) <= 4 {
					store.observed = slices.Clone(cmd.IDs)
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
				if packet.Selected != cmd.ID {
					reviewer.stopLive()
				}
				reviewer.close(&packet)
				packet.Selected = cmd.ID
			case "applyTree":
				if cmd.treeReply == nil {
					break
				}
				var result treeApplyResult
				switch {
				case !writable:
					result.err = fmt.Errorf("历史读取失败，已暂停修改以保护原文件")
				case reviewer.writing || cmd.ID != packet.Selected:
					result.err = fmt.Errorf("当前会话已切换或 Git 操作进行中")
				default:
					result = store.applyTreeNow(cmd, packet.State.dirs)
					if result.err == nil && result.Conflict == nil {
						reviewer.close(&packet)
						saveAfterSchedule = true
					} else if item := store.find(cmd.ID); item != nil && item.Status == "已归档" && !item.saved {
						saveAfterSchedule = true
					}
				}
				cmd.treeReply <- result
			case "ready":
				store.observed = nil
			default:
				if cmd.Action == "send" {
					sendStart, sendSession = time.Now(), cmd.ID
					packet.ProcessedSend = cmd.SendID
					packet.TreeFailed = 0
					if win != nil {
						cmd.treeProgress = func(stage string) {
							view := packet
							packet.TreeFailed = cmd.ID
							view.ProcessedSend = 0
							view.TreeSetup = &treeSetupStatus{cmd.ID, cmd.SendID, stage}
							chats, e := store.workspaceList(packet.State.dirs, packet.Selected, true)
							if e == nil {
								view.Chats = chats
								win.enqueue(view)
							}
						}
					}
					if cmd.SecretName != "" {
						packet.Notice = "已停用明文发送，请通过密钥授权卡片操作"
						break
					}
				}
				if cmd.Action == "send" || cmd.Action == "enqueueFollow" {
					request := cmd.Request
					if cmd.Action == "send" {
						request.AllowSwitch = cmd.AllowSwitch || cmd.Request.AllowSwitch
						store.setAgyLabels(packet.AgyAccounts)
					} else {
						request.AllowSwitch = false
					}
					session := store.find(cmd.ID)
					if cmd.Action == "enqueueFollow" && session != nil {
						request.Lead = session.Lead
					}
					if request.usesAgy() {
						id, e := packet.resolveAgyAccount(session, cmd.AgyAccount.ID, request.AllowSwitch)
						if e != nil {
							packet.Notice = e.Error()
							break
						}
						cmd.Request.agyProfile = id
						catalog := packet.AgyCatalog
						if id != packet.AgyCurrent {
							catalog = cache.Entries[id].Google
						}
						cmd.Request.AgyModel, cmd.Request.AgyEffort = catalog.selection(cmd.Request.AgyModel, cmd.Request.AgyEffort)
					}
					if e := packet.checkAgentAccounts(request, session); e != nil {
						packet.Notice = e.Error()
						break
					}
				}
				if cmd.Action == "finishTree" && (reviewer.writing || cmd.ID != packet.Selected) {
					packet.Notice = "当前会话已切换或 Git 操作进行中"
					break
				}
				if !writable && cmd.Action != "stop" && cmd.Action != "stopProject" && cmd.Action != "stopAll" {
					packet.Notice = "历史读取失败，已暂停修改以保护原文件"
				} else if err := store.handle(cmd, packet.State.dirs); err != nil {
					packet.Notice = err.Error()
					if cmd.Action == "send" && cmd.Request.DevelopmentMode == "fallback" {
						packet.TreeFailed = cmd.ID
					}
					// 应用成功但临时分支仍被 Git 保留时，也要持久化已经归档的会话。
					if cmd.Action == "finishTree" {
						if item := store.find(cmd.ID); item != nil && item.Status == "已归档" && !item.saved {
							saveAfterSchedule = true
						}
					}
				} else {
					if cmd.Action == "send" {
						packet.TreeFailed = 0
					}
					if cmd.Action == "finishTree" {
						reviewer.close(&packet)
						packet.Notice = "已应用到主目录，未自动暂存或提交，会话已归档"
					}
					// 分屏发送保留主会话选中状态，继续向两个窗口推送消息。
					if cmd.Action == "send" && !cmd.KeepSelection {
						if item := store.find(cmd.ID); item != nil && item.ParentID > 0 {
							packet.Selected = item.ParentID
						} else {
							packet.Selected = cmd.ID
						}
					} else if cmd.Action == "fork" {
						packet.Selected = cmd.ForkID
					}
					saveAfterSchedule = true
				}
			}
		}
		if packet.CLIBusy != "installCLI" && packet.CLIBusy != "updateCLI" && !reviewer.writing && store.schedule(packet.State.dirs, func(q agentRequest, dir string) error {
			s := store.find(q.ID)
			q.predict = currentSettings().Agent.PromptSuggestions && s != nil && s.ParentID == 0 && q.Helper == "" && !q.Compact && !q.Plan && (q.Lead == "Codex" || q.Lead == "Claude Code")
			if q.usesAgy() && isAgyGoogleID(q.agyProfile) {
				if !packet.agySignedIn(q.agyProfile) {
					return errAgyLogin
				}
				q.agyHome = agyProfileHome(filepath.Dir(agyProfiles), q.agyProfile)
				if q.agyHome == "" {
					return errAgyLogin
				}
			}
			return store.jobs.start(q, dir, dispatch, publish)
		}) || saveAfterSchedule {
			save()
		}
		if writable && !reviewer.writing && len(store.treeQueue) > 0 {
			reviewed := 0
			if packet.Review != nil {
				reviewed = packet.Review.Session
			}
			if store.completeTrees(packet.State.dirs, reviewed, func(id int) {
				// 先推送已完成的回答，避免同步 Git 操作期间页面继续计时。
				if win == nil {
					return
				}
				view := packet
				chats, err := store.workspaceList(packet.State.dirs, packet.Selected, true)
				if err != nil {
					return
				}
				for i := range chats {
					chats[i].TreeApplying = chats[i].ID == id
				}
				view.Chats = chats
				win.enqueue(view)
			}) {
				save()
			}
		}
		store.pruneRounds(packet.State.dirs)
		packet.Limit = store.capacity()
		if reporting {
			packet.Rows = store.usageRows(packet.State.dirs)
			packet.DailyBuckets = store.dailyBuckets()
		}
		if l := reviewer.live; l != nil && (l.id != packet.Selected || win == nil) {
			reviewer.stopLive()
		}
		if win == nil {
			store.releaseBodies(0)
			continue
		}
		packet.Running = make(map[string]int)
		packet.WeekTokens = store.weekTokens(time.Now())
		packet.TotalTokens = store.totalTokens()
		if secrets != nil {
			packet.SecretHosts = secrets.hosts
		}
		packet.SecretRequests = make(map[int]*secretRequest)
		for id, job := range store.jobs {
			if job.secret != nil && !job.stopping && job.secret.ctx.Err() == nil {
				packet.SecretRequests[id] = job.secret
			}
			if job.profile != "" {
				packet.Running[job.profile]++
			}
			if job.claude != "" {
				packet.Running[job.claude]++
			}
		}
		packet.Health = maps.Clone(health)
		packet.CLIDefaults = maps.Clone(cliDefaults)
		packet.Catalogs = maps.Clone(catalogs)
		packet.remoteAgy = make(map[string]*agyCatalog)
		for _, account := range packet.AgyAccounts {
			packet.remoteAgy[account.ID] = cache.Entries[account.ID].Google
		}
		packet.AgyPreview = packet.AgyCurrent == "" && packet.AgyCatalog != nil

		packet.Chats, err = store.workspaceList(packet.State.dirs, packet.Selected, true)
		if err != nil {
			packet.Notice = err.Error()
			packet.Chats, _ = store.workspaceChats(packet.State.dirs, 0)
		}
		store.releaseBodies(packet.Selected)
		packet.Dark = desktopDark.Load()
		packet.Openers, packet.HasFork = availableOpeners()
		win.enqueue(packet)
		if !sendStart.IsZero() {
			logSlowAgentStep(sendSession, "接收消息至推送工作台快照", sendStart)
		}
		packet.Chats = nil
		packet.State.Activate = false
		packet.State.Select = ""
		packet.State.LogDraft = ""
	}
}

// appendDelta 合并尚未发送的主会话或直属子线程增量片段，防止慢窗口丢字。
func (p *workspacePacket) appendDelta(id int, delta string) {
	if p.Delta != "" {
		if p.Selected == id {
			p.Delta += delta
		} else {
			// 发送槽只有一个，跨会话增量分别累积，下一次发布时一并广播。
			if p.otherDeltas == nil {
				p.otherDeltas = map[int]string{}
			}
			p.otherDeltas[id] += delta
		}
		return
	}
	for i := range p.Chats {
		if p.Chats[i].ID == id {
			p.Chats[i].appendPartial(delta)
			return
		}
	}
}
