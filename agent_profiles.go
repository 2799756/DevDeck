package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type agentProfile struct {
	Claude                            bool `json:",omitempty"`
	Name, Home                        string
	Label, Color, Role, Model, Effort string
	Limit, Timeout                    int
	IdleTimeoutMode                   bool `json:",omitempty"`
	Disabled                          bool
}

type agentProfiles []agentProfile

// loadProfiles 只从用户目录加载实例白名单，配置出错时禁止回退到其他账号。
func loadProfiles(file string) (agentProfiles, error) {
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("无法读取 %s：%w", filepath.Base(file), err)
	}
	var profiles agentProfiles
	if json.Unmarshal(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), &profiles) != nil || profiles == nil {
		return nil, fmt.Errorf("%s 需包含实例名称 Name 和绝对目录 Home 的数组", filepath.Base(file))
	}
	for i := range profiles {
		// 旧界面会把默认的 30 分钟写入配置，保留其他自定义值。
		if !profiles[i].IdleTimeoutMode && profiles[i].Timeout == 30 {
			profiles[i].Timeout = defaultIdleMinutes
		}
		profiles[i].IdleTimeoutMode = false
		profiles[i].Claude = filepath.Base(file) == "claude-profiles.json"
	}
	return profiles, profiles.validate()
}

var profileColor = regexp.MustCompile("^#[a-fA-F0-9]{6}$")

// validate 统一检查磁盘和界面提交的配置。
func (profiles agentProfiles) validate() error {
	if len(profiles) > 64 {
		return fmt.Errorf("最多配置 64 个实例")
	}
	seen := map[string]bool{}
	for i, p := range profiles {
		key := strings.ToLower(p.Name)
		if p.Name == "" || strings.TrimSpace(p.Name) != p.Name || seen[key] || !filepath.IsAbs(p.Home) || strings.ContainsRune(p.Home, 0) {
			return fmt.Errorf("实例标识重复或目录不是绝对路径")
		}
		if p.Claude && (!slices.Contains([]string{"", "low", "medium", "high", "xhigh", "max"}, p.Effort) || !validClaudeModel(p.Model) || strings.ContainsRune(p.Role, 0)) {
			return fmt.Errorf("Claude Code 模型或推理强度无效")
		}
		if len(p.Name) > 96 || len(p.Label) > 96 || len(p.Role) > 4096 || len(p.Model) > 128 || len(p.Effort) > 32 || p.Limit < 0 || p.Limit > 32 || p.Timeout < 0 || p.Timeout > 240 || (p.Color != "" && !profileColor.MatchString(p.Color)) || p.Model == "" && p.Effort != "" {
			return fmt.Errorf("请检查实例字段、并发数与超时时间")
		}
		profiles[i].Home = filepath.Clean(p.Home)
		for _, other := range profiles[:i] {
			if strings.EqualFold(other.Home, profiles[i].Home) {
				return fmt.Errorf("该配置目录已被其他实例使用")
			}
		}
		seen[key] = true
	}
	return nil
}

// resolve 由原生端解析实例名称，拒绝已移除或失效的目录。
func (profiles agentProfiles) resolve(name string) (agentProfile, error) {
	for _, p := range profiles {
		if p.Name == name && !p.Disabled {
			info, err := os.Stat(p.Home)
			if err != nil || !info.IsDir() {
				return agentProfile{}, fmt.Errorf("实例 %s 的配置目录不可用", name)
			}
			return p, nil
		}
	}
	return agentProfile{}, fmt.Errorf("实例不可用，请新建会话并选择已配置的实例")
}

// binding 记录目录指纹，避免实例改名或换目录后误用原线程。
func (p agentProfile) binding() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(p.Home))))
}

// profileEnv 仅替换子进程的实例目录，不改变主进程或其他并发会话。
func profileEnv(base []string, home string) []string {
	env := make([]string, 0, len(base)+1)
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if key == "CODEX_HOME" || key == "CLAUDECODE" || key == "OPENAI_API_KEY" || strings.HasPrefix(key, "CODEX_") || strings.HasPrefix(key, "CLAUDE_") || strings.HasPrefix(key, "ANTHROPIC_") {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "CODEX_HOME="+home)
}

// capacity 为旧配置提供默认并发上限。
func (p agentProfile) capacity() int {
	if p.Limit == 0 {
		return 3
	}
	return p.Limit
}

// running 汇总该实例占用的任务，包括审批等待中的任务。
func (s *chatStore) running(name string) int {
	count := 0
	for _, job := range s.jobs {
		if job.profile == name || job.claude == name {
			count++
		}
	}
	return count
}

// permit 限定本机允许的标识和目录组合，未设置策略的用户可自由添加。
func (allowed agentProfiles) permit(profiles agentProfiles) error {
	if allowed == nil {
		return nil
	}
	for _, p := range profiles {
		if p.Claude {
			continue
		}
		if !slices.ContainsFunc(allowed, func(a agentProfile) bool { return a.Name == p.Name && strings.EqualFold(a.Home, p.Home) }) {
			return fmt.Errorf("该实例或目录不在本机允许范围内")
		}
	}
	return nil
}

// addLoginProfile 为新登录创建独立空目录，账号名称不会拼进文件路径。
func (s *chatStore) addLoginProfile(p agentProfile) error {
	if !p.Claude && s.allowed != nil {
		return fmt.Errorf("本机只允许使用已登记的 Codex 目录")
	}
	if p.Disabled || p.Home != "" || !filepath.IsAbs(s.file) {
		return fmt.Errorf("请检查新账号状态和配置目录")
	}
	parent := filepath.Join(filepath.Dir(s.file), "agent-homes")
	if err := os.MkdirAll(parent, 0700); err != nil {
		return fmt.Errorf("创建账号目录失败：%w", err)
	}
	prefix := "codex-"
	if p.Claude {
		prefix = "claude-"
	}
	home, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return fmt.Errorf("分配独立目录失败：%w", err)
	}
	p.Home = home
	if err = s.profileChange("addProfile", p); err != nil {
		// 仅移除本次分配且仍为空的目录。
		_ = os.Remove(home)
		return err
	}
	return nil
}

// profileChange 单次只更新一个实例，保存成功后再替换内存快照。
func (s *chatStore) profileChange(action string, p agentProfile) error {
	if action == "addLoginProfile" {
		return s.addLoginProfile(p)
	}
	next := slices.Clone(s.profiles)
	i := slices.IndexFunc(next, func(v agentProfile) bool { return v.Name == p.Name })
	if i < 0 && action != "addProfile" {
		return fmt.Errorf("实例不存在")
	}
	if i >= 0 && next[i].Claude != p.Claude {
		return fmt.Errorf("不能更改实例类型")
	}
	for _, q := range s.queue {
		if (q.codex.Name == p.Name || q.claude.Name == p.Name) && (action == "removeProfile" || p.Disabled) {
			return fmt.Errorf("请先结束排队任务")
		}
	}
	switch action {
	case "addProfile":
		if i >= 0 {
			return fmt.Errorf("实例标识已存在")
		}
		next = append(next, p)
	case "saveProfile":
		if !strings.EqualFold(next[i].Home, p.Home) {
			return fmt.Errorf("请新建实例以使用另一个配置目录")
		}
		if p.Disabled && s.running(p.Name) > 0 {
			return fmt.Errorf("请先结束该实例的任务")
		}
		next[i] = p
	case "removeProfile":
		if s.running(p.Name) > 0 {
			return fmt.Errorf("实例仍有运行中的任务")
		}
		next = slices.Delete(next, i, i+1)
	case "defaultProfile":
		if next[i].Disabled {
			return fmt.Errorf("请先启用实例")
		}
		selected := next[i]
		copy(next[1:i+1], next[:i])
		next[0] = selected
	default:
		return fmt.Errorf("未知实例操作")
	}
	if err := next.validate(); err != nil {
		return err
	}
	if err := s.allowed.permit(next); err != nil {
		return err
	}
	if (action == "addProfile" || action == "saveProfile") && !p.Disabled {
		if _, err := next.resolve(p.Name); err != nil {
			return err
		}
	}
	filename := "codex-profiles.json"
	if p.Claude {
		filename = "claude-profiles.json"
	}
	file := filepath.Join(filepath.Dir(s.file), filename)
	group := agentProfiles{}
	for _, entry := range next {
		if entry.Claude == p.Claude {
			entry.IdleTimeoutMode = true
			group = append(group, entry)
		}
	}
	if err := writeProfileJSON(file, group); err != nil {
		return err
	}
	s.profiles = next
	return nil
}

// writeProfileJSON 使用同目录临时文件保存配置，写入失败保留原文件。
func writeProfileJSON(file string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(file, data)
}

// localProfile 首次使用时识别官方默认目录，不读取凭据，也不覆盖已配置的账号。
func localProfile(claude bool, existing agentProfiles) agentProfiles {
	if len(existing) >= 64 {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return nil
	}
	p := agentProfile{Name: "Codex", Home: filepath.Join(home, ".codex")}
	if claude {
		p = agentProfile{Name: "Claude", Home: filepath.Join(home, ".claude"), Claude: true, Color: "#bf6342"}
	}
	if info, err := os.Stat(p.Home); err != nil || !info.IsDir() {
		return nil
	}
	for _, other := range existing {
		if strings.EqualFold(other.Name, p.Name) || strings.EqualFold(other.Home, p.Home) {
			return nil
		}
	}
	return agentProfiles{p}
}

// loadInstances 优先使用明确保存的账号，空列表表示用户已移除，受限设备不自动添加 Codex。
func (store *chatStore) loadInstances() error {
	store.managed = true
	profiles, profileErr := loadProfiles(filepath.Join(filepath.Dir(store.file), "codex-profiles.json"))
	allowed, errPolicy := loadProfiles(filepath.Join(filepath.Dir(store.file), "codex-allowed.json"))
	if errPolicy != nil {
		profileErr = errPolicy
	}
	if profileErr == nil {
		profileErr = allowed.permit(profiles)
	}
	store.allowed = allowed
	claudes, ce := loadProfiles(filepath.Join(filepath.Dir(store.file), "claude-profiles.json"))
	if profileErr == nil {
		if profiles == nil && allowed == nil {
			profiles = localProfile(false, claudes)
		}
		store.profiles = profiles
	}
	if ce == nil && claudes == nil {
		claudes = localProfile(true, store.profiles)
	}
	if ce == nil {
		combined := append(store.profiles, claudes...)
		if ce = combined.validate(); ce == nil {
			store.profiles = combined
		}
	}
	if ce != nil {
		store.claudeError = ce.Error()
	}

	return profileErr
}

// bindInstances 将本轮参与的每个提供方绑定到已校验的配置目录。
func (store *chatStore) bindInstances(q *agentRequest, s *chatSession) error {
	if q.usesAgy() && s != nil && s.AgyProfile != "" {
		if err := matchAgyAccount(s.AgyProfile, q.agyProfile); err != nil {
			return err
		}
		q.agyProfile = s.AgyProfile
	}
	if !store.managed && store.profiles == nil {
		return nil
	}
	q.timeout = 240
	for _, agent := range []string{q.Lead, q.Helper, q.Second} {
		if agent != "Codex" && agent != "Claude Code" {
			continue
		}
		claude := agent == "Claude Code"
		name, target := &q.Profile, &q.codex
		if claude {
			name, target = &q.ClaudeProfile, &q.claude
		}
		if s != nil {
			bound, key := s.Profile, s.ProfileKey
			if claude {
				bound, key = s.ClaudeProfile, s.ClaudeKey
			}
			if bound != "" {
				if *name != "" && *name != bound {
					return fmt.Errorf("原 %s 实例已绑定，请新建会话", agent)
				}
				*name = bound
				p, err := store.profiles.resolve(bound)
				if err != nil || p.binding() != key {
					return fmt.Errorf("原 %s 实例已移除、禁用或换目录", agent)
				}
			} else if s.Lead == agent && s.Thread != "" {
				return fmt.Errorf("原线程没有实例绑定，请分支后继续")
			}
		}
		if *name == "" {
			for _, p := range store.profiles {
				if !p.Disabled && p.Claude == claude {
					*name = p.Name
					break
				}
			}
		}
		p, err := store.profiles.resolve(*name)
		if err != nil {
			return err
		}
		if p.Claude != claude {
			return fmt.Errorf("实例类型与 %s 不符", agent)
		}
		*target = p
		timeout := p.Timeout
		if timeout == 0 {
			timeout = defaultIdleMinutes
		}
		q.timeout = min(q.timeout, timeout)
	}
	if q.codex.Name == "" && q.claude.Name == "" {
		q.timeout = defaultIdleMinutes
	}
	return nil
}

// matchesCodex 只接收与当前默认目录绑定的启用实例的实时额度。
func (profiles agentProfiles) matchesCodex(name, home string) bool {
	for _, p := range profiles {
		if !p.Claude && !p.Disabled && p.Name == name && p.Home == home && home != "" {
			return true
		}
	}
	return false
}
