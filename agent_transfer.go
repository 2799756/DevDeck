package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// 便携模板仅携带运行设置，不包含本机目录、身份、历史和启用状态。
type profileTemplate struct {
	Version                           int
	Provider                          string
	Label, Color, Model, Effort, Role string
	Limit, Timeout                    int
}

type dialogResult struct {
	Kind, Folder, Error string
	Template            *profileTemplate
	Canceled            bool
}

// makeTemplate 默认省略可能含有私密信息的角色指令。
func makeTemplate(p agentProfile, withRole bool) profileTemplate {
	provider := "Codex"
	if p.Claude {
		provider = "Claude Code"
	}
	t := profileTemplate{Version: 1, Provider: provider, Label: p.Label, Color: p.Color, Model: p.Model, Effort: p.Effort, Limit: p.capacity(), Timeout: p.Timeout}
	if t.Timeout == 0 {
		t.Timeout = defaultIdleMinutes
	}
	if withRole {
		t.Role = p.Role
	}
	return t
}

// readTemplate 限制大小和字段，在展示预览前检查设置。
func readTemplate(file string) (*profileTemplate, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("打开模板失败：%w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return nil, fmt.Errorf("读取模板失败：%w", err)
	}
	if len(data) > 65536 {
		return nil, fmt.Errorf("模板超过 64 KiB")
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})))
	dec.DisallowUnknownFields()
	var t profileTemplate
	if dec.Decode(&t) != nil || dec.Decode(new(any)) != io.EOF || t.Version != 1 || (t.Provider != "Codex" && t.Provider != "Claude Code") || t.Limit < 1 || t.Timeout < 1 {
		return nil, fmt.Errorf("请选择 DevDeck 导出的版本 1 实例模板")
	}
	p := agentProfile{Name: "preview", Home: filepath.Dir(file), Claude: t.Provider == "Claude Code", Label: t.Label, Color: t.Color, Model: t.Model, Effort: t.Effort, Role: t.Role, Limit: t.Limit, Timeout: t.Timeout}
	if err := (agentProfiles{p}).validate(); err != nil {
		return nil, err
	}
	return &t, nil
}

// finishDialog 只处理原生对话框返回的路径，禁止覆盖应用自身配置。
func finishDialog(kind, path string, p agentProfile, withRole bool) (out dialogResult) {
	out.Kind = kind
	if path == "" {
		out.Canceled = true
		return
	}
	switch kind {
	case "folder", "cli":
		out.Folder = path
	case "import":
		t, err := readTemplate(path)
		if err != nil {
			out.Error = err.Error()
		} else {
			out.Template = t
		}
	case "export":
		if dir, err := os.UserConfigDir(); err != nil || strings.EqualFold(filepath.Dir(path), filepath.Join(dir, "DevDeck")) {
			out.Error = "请在 DevDeck 配置目录以外保存模板"
			return
		}
		if err := writeProfileJSON(path, makeTemplate(p, withRole)); err != nil {
			out.Error = "无法导出模板，请检查目录写入权限"
		}
	}
	return
}
