package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"orvix/internal/mobilemodel"
)

// 目录只携带展示名与不透明选项 ID，实例目录、账号标识及凭据留在主机。
func (p *workspacePacket) remoteModels(project string) mobilemodel.Catalog {
	c := mobilemodel.Catalog{Models: []mobilemodel.Model{}}
	prefs := currentSettings().Agent
	seen := map[string]bool{}
	counts := map[string]int{}
	preferredIDs := map[string]string{}
	firstIDs := map[string]string{}

	add := func(agent, profile, label, model, effort string, levels []string, preferred, readOnly bool) {
		if model != "" && (!validCodexModel(model) || remoteText(model) != model ||
			agent == "Claude Code" && !validClaudeModel(model) || agent == "Antigravity" && !validSlug(model)) {
			return
		}
		id := mobilemodel.ID(agent, profile, model)
		if seen[id] {
			return
		}
		seen[id] = true
		if !slices.Contains(levels, effort) {
			effort = ""
		}
		name := model
		if name == "" {
			name = "主机默认"
		}
		if label == "" || strings.Contains(label, "@") || remoteText(label) != label {
			label = fmt.Sprintf("账号 %d", counts[agent])
		}
		c.Models = append(c.Models, mobilemodel.Model{
			ID: id, Agent: agent, ReadOnly: readOnly, Profile: profile, Account: truncateRunes(label, 36),
			Name: name, Value: model, Efforts: append([]string{}, levels...), Default: effort,
			Favorite: slices.Contains(p.Stars, agent+"|"+model),
		})
		if firstIDs[agent] == "" {
			firstIDs[agent] = id
		}
		if preferred && preferredIDs[agent] == "" {
			preferredIDs[agent] = id
		}
	}
	defaults := func(agent, model, effort string, cli cliDefault) (string, string) {
		for _, v := range p.State.Projects {
			if v.ID == project && v.DefaultModels[agent] != "" {
				return v.DefaultModels[agent], v.DefaultEfforts[agent]
			}
		}
		if model != "" {
			return model, effort
		}
		if prefs.DefaultModels[agent] != "" {
			return prefs.DefaultModels[agent], prefs.DefaultEfforts[agent]
		}
		return cli.Model, cli.Effort
	}
	profiles := p.Configs
	if len(profiles) == 0 && !p.InstanceReady && p.ProfileError == "" {
		profiles = agentProfiles{{}}
	}
	for _, a := range profiles {
		agent := "Codex"
		if a.Claude {
			agent = "Claude Code"
		}
		h := p.Health[a.Name]
		if a.Disabled || h.Authenticating || h.Login == "未登录" || strings.Contains(h.Login, "已失效") ||
			strings.Contains(h.Login, "授权已过期") || strings.Contains(h.Login, "密钥无效") || slices.Contains(p.MissingCLI, agent) {
			continue
		}
		counts[agent]++
		cli := p.CLIDefaults[a.Name]
		model, effort := defaults(agent, a.Model, a.Effort, cli)
		if a.Claude {
			for _, v := range []string{model, cli.Model, a.Model, "sonnet", "opus", "haiku"} {
				if v == "" && model != "" {
					continue
				}
				def := ""
				if v == model {
					def = effort
				}
				levels := []string{"low", "medium", "high", "xhigh", "max"}
				if strings.Contains(strings.ToLower(v), "haiku") {
					levels = nil
				}
				add(agent, a.Name, a.Label, v, def, levels, v == model, false)
			}
			continue
		}
		models := p.Catalogs[a.Name].Models
		if len(models) == 0 && (a.Name == "" || len(p.Profiles) > 0 && a.Name == p.Profiles[0]) {
			models = p.Models
		}
		if len(models) == 0 {
			add(agent, a.Name, a.Label, model, effort, []string{"low", "medium", "high", "xhigh"}, true, false)
		}
		for _, m := range models {
			levels := []string{}
			for _, e := range m.SupportedReasoningEfforts {
				if e.ReasoningEffort != "" {
					levels = append(levels, e.ReasoningEffort)
				}
			}
			def := m.DefaultReasoningEffort
			if model == m.Model && effort != "" {
				def = effort
			}
			add(agent, a.Name, a.Label, m.Model, def, levels, m.Model == model || model == "" && m.IsDefault, false)
		}
	}
	if !slices.Contains(p.MissingCLI, "Antigravity") {
		accounts := slices.Clone(p.AgyAccounts)
		if idx := slices.IndexFunc(accounts, func(a agyAccount) bool { return a.ID == p.AgyCurrent }); idx > 0 {
			accounts[0], accounts[idx] = accounts[idx], accounts[0]
		} else if idx < 0 && (p.AgyCurrent == "custom" || p.AgyCurrent == "gemini") {
			accounts = append([]agyAccount{{ID: p.AgyCurrent}}, accounts...)
		}
		for _, a := range accounts {
			catalog := p.remoteAgy[a.ID]
			if a.ID == p.AgyCurrent {
				catalog = p.AgyCatalog
			}
			if _, err := p.resolveAgyAccount(nil, a.ID, true); err != nil || catalog == nil {
				continue
			}
			counts["Antigravity"]++
			readOnly := !catalog.Auto && !catalog.AcceptEdits
			model, effort := defaults("Antigravity", a.Model, a.Effort, cliDefault{Model: catalog.DefaultModel, Effort: catalog.DefaultEffort})
			model, effort = catalog.selection(model, effort)
			for _, v := range catalog.Models {
				def := ""
				if v == model {
					def = effort
				}
				add("Antigravity", a.ID, a.Label, v, def, catalog.Efforts[v], v == model, readOnly)
			}
		}
	}
	for _, agent := range []string{prefs.DefaultLead, "Codex", "Claude Code", "Antigravity"} {
		if c.Default = preferredIDs[agent]; c.Default != "" {
			break
		}
		if c.Default = firstIDs[agent]; c.Default != "" {
			break
		}
	}
	return c
}

func remotePick(s *chatSession) mobilemodel.Selection {
	profile, model, effort := s.Profile, s.Model, s.Effort
	switch s.Lead {
	case "Claude Code":
		profile, model, effort = s.ClaudeProfile, s.ClaudeModel, s.ClaudeEffort
	case "Antigravity":
		profile, model, effort = s.AgyProfile, s.AgyModel, s.AgyEffort
	}
	return mobilemodel.Selection{ID: mobilemodel.ID(s.Lead, profile, model), Effort: effort, Write: s.Write}
}

func (p *workspacePacket) applyRemotePick(store *chatStore, req *agentRequest, s *chatSession, q remoteCommandRequest) error {
	pick := q.Selection
	if pick == nil && s != nil {
		old := remotePick(s)
		pick = &old
	}
	catalog := p.remoteModels(req.Project)
	if pick == nil {
		// 旧版手机没有选择字段，保留原有的 Codex 默认行为。
		for _, m := range catalog.Models {
			if m.Agent == "Codex" && (pick == nil || m.ID == catalog.Default) {
				pick = &mobilemodel.Selection{ID: m.ID, Effort: m.Default, Write: q.AllowWrite}
			}
		}
	}
	if pick == nil {
		return errors.New("主机没有可用模型")
	}
	if pick.Write && !q.AllowWrite || s != nil && pick.Write != s.Write {
		return errors.New("当前会话不允许更改写入权限")
	}
	m, ok := catalog.Resolve(*pick)
	if !ok {
		return errors.New("模型、账号或推理强度已不可用，请刷新后重新选择")
	}
	if m.ReadOnly && pick.Write {
		return errors.New("该模型只支持只读任务")
	}
	req.Lead, req.Write = m.Agent, pick.Write
	switch m.Agent {
	case "Codex":
		req.Profile, req.Model, req.Effort = m.Profile, m.Value, pick.Effort
	case "Claude Code":
		req.ClaudeProfile, req.ClaudeModel, req.ClaudeEffort = m.Profile, m.Value, pick.Effort
	case "Antigravity":
		req.agyProfile, req.AgyModel, req.AgyEffort = m.Profile, m.Value, pick.Effort
		store.setAgyLabels(p.AgyAccounts)
	}
	req.AllowSwitch = s != nil && detectSwitch(s, *req).switched()
	if req.Write {
		req.Permission = "auto"
		if req.Lead == "Antigravity" {
			cat := p.remoteAgy[m.Profile]
			if m.Profile == p.AgyCurrent {
				cat = p.AgyCatalog
			}
			if cat != nil && !cat.Auto && cat.AcceptEdits {
				req.Permission = "accept-edits"
			}
		}
	}
	if err := p.checkAgentAccounts(*req, s); err != nil {
		return errors.New("请在主机核对账号和模型")
	}
	return nil
}
