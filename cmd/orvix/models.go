package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"orvix/internal/mobilemodel"
)

type cachedModel struct {
	Slug       string `json:"slug"`
	Visibility string `json:"visibility"`
	Default    string `json:"default_reasoning_level"`
	Levels     []struct {
		Effort string `json:"effort"`
	} `json:"supported_reasoning_levels"`
}

// 不启动模型进程。缺失或格式不兼容时仍可使用 CLI 默认模型。
func cachedCodexModels(project string) []cachedModel {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		home = filepath.Join(user, ".codex")
	}
	file, err := filepath.EvalSymlinks(filepath.Join(home, "models_cache.json"))
	if err != nil || !filepath.IsAbs(file) || isWithinDir(file, project) {
		return nil
	}
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 {
		return nil
	}
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	var cache struct {
		Models []cachedModel `json:"models"`
	}
	if json.NewDecoder(io.LimitReader(f, 8<<20)).Decode(&cache) != nil {
		return nil
	}
	return cache.Models
}

// 显式配置优先于本机缓存。未指定时保留 CLI 默认入口，避免改变旧会话行为。
func (c serverConfig) modelCatalog() mobilemodel.Catalog {
	var catalog mobilemodel.Catalog
	names := []string{c.CodexModel}
	if c.CodexModel == "" && c.CodexModels != "" {
		names = strings.Split(c.CodexModels, ",")
	}
	seen := map[string]bool{}
	for _, value := range names {
		value = strings.TrimSpace(value)
		if seen[value] || value == "" && c.CodexModels != "" {
			continue
		}
		seen[value] = true
		name := value
		if name == "" {
			name = "主机默认"
		}
		levels := []string{"low", "medium", "high", "xhigh"}
		if c.CodexEffort != "" {
			levels = []string{c.CodexEffort}
		}
		m := mobilemodel.Model{ID: mobilemodel.ID("Codex", "", value), Agent: "Codex", Name: name, Value: value, Efforts: levels, Default: c.CodexEffort}
		catalog.Models = append(catalog.Models, m)
		if catalog.Default == "" {
			catalog.Default = m.ID
		}
	}
	for _, v := range c.cachedModels {
		if v.Visibility != "list" || seen[v.Slug] || v.Slug == "" || validateModelName(v.Slug) != nil || remoteText(v.Slug) != v.Slug {
			continue
		}
		seen[v.Slug] = true
		m := mobilemodel.Model{ID: mobilemodel.ID("Codex", "", v.Slug), Agent: "Codex", Value: v.Slug, Name: v.Slug, Efforts: []string{}}
		for _, level := range v.Levels {
			if level.Effort != "" && validateEffort(level.Effort) == nil {
				m.Efforts = append(m.Efforts, level.Effort)
			}
		}
		if slices.Contains(m.Efforts, v.Default) {
			m.Default = v.Default
		}
		if c.CodexEffort != "" {
			if !slices.Contains(m.Efforts, c.CodexEffort) {
				continue
			}
			m.Default = c.CodexEffort
			m.Efforts = []string{m.Default}
		}
		catalog.Models = append(catalog.Models, m)
	}
	return catalog
}
func (c serverConfig) defaultSelection() mobilemodel.Selection {
	return mobilemodel.Selection{ID: c.modelCatalog().Default, Effort: c.CodexEffort, Write: c.CodexSandbox == "workspace-write"}
}
func (c serverConfig) modelFor(s mobilemodel.Selection) (string, error) {
	m, ok := c.modelCatalog().Resolve(s)
	if !ok || c.CodexEffort != "" && s.Effort != c.CodexEffort {
		return "", errors.New("模型或强度已不可用，请刷新后重新选择")
	}
	if s.Write && c.CodexSandbox != "workspace-write" {
		return "", errors.New("主机未授权写入")
	}
	return m.Value, nil
}
