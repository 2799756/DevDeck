package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"
)

type allowance struct {
	Agent, Name string
	Remaining   float64
	Reset       int64
}
type reportRow struct {
	callStat
	Session int
	Project string
}

// usageRows 只返回本机调用的计数、阶段与模型，不包含项目路径或对话。
func (s *chatStore) usageRows(dirs map[string]string) []reportRow {
	rows := []reportRow{}
	for _, c := range s.items {
		for _, v := range c.Stats {
			// 旧记录没有可靠的历史归属，只计入所有项目和当前会话。
			key := v.OriginProject
			if dirs[key] == "" {
				key = ""
			}
			rows = append(rows, reportRow{v, c.ID, key})
		}
	}
	return rows
}

// toggleFavorite 收藏按提供方区分，独立保存，落盘失败保持原状态。
func (p *workspacePacket) toggleFavorite(file string, q agentRequest) error {
	if agentArgs(q.Lead) == nil || !validSlug(q.Model) {
		return fmt.Errorf("无效的模型收藏")
	}
	if q.Lead == "Antigravity" {
		q.Model, _ = p.AgyCatalog.selection(q.Model, "")
	}
	key := q.Lead + "|" + q.Model
	next := p.AgyCatalog.favorites(p.Stars)
	if i := slices.Index(next, key); i >= 0 {
		next = slices.Delete(next, i, i+1)
	} else {
		if len(next) >= 256 {
			return fmt.Errorf("收藏已达上限")
		}
		next = append(next, key)
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err = atomicWrite(file, data); err != nil {
		return err
	}
	p.Stars = next
	return nil
}

type agyCatalog struct {
	Models                   []string
	Efforts                  map[string][]string
	Image, Auto, AcceptEdits bool
}

// selection 只有目录明确提供基础模型与该强度时才拆旧后缀，同名独立模型优先。
func (c *agyCatalog) selection(model, effort string) (string, string) {
	if c == nil || slices.Contains(c.Models, model) {
		return model, effort
	}
	if i := strings.LastIndexByte(model, '-'); i > 0 {
		base, level := model[:i], model[i+1:]
		if slices.Contains(c.Models, base) && slices.Contains(c.Efforts[base], level) {
			if effort == "" || !slices.Contains(c.Efforts[base], effort) {
				effort = level
			}
			return base, effort
		}
	}
	return model, effort
}

// favorites 按基础模型合并不同强度的旧收藏，保留其他提供方和未知模型。
func (c *agyCatalog) favorites(stars []string) []string {
	result := make([]string, 0, len(stars))
	for _, key := range stars {
		if model, ok := strings.CutPrefix(key, "Antigravity|"); ok {
			base, _ := c.selection(model, "")
			key = "Antigravity|" + base
		}
		if !slices.Contains(result, key) {
			result = append(result, key)
		}
	}
	return result
}

// catalog 按 ACP 选项返回基础模型和对应思考强度，不把强度后缀当成另一款模型。
func (s *acpSession) catalog(image bool) (*agyCatalog, error) {
	out := &agyCatalog{Image: image, Efforts: map[string][]string{}}
	out.Auto = s.option("mode").selection("mode", "auto") != ""
	out.AcceptEdits = s.option("mode").selection("mode", "accept-edits") != ""
	if s.option("mode").ID == "" {
		for _, mode := range s.Modes.AvailableModes {
			out.Auto = out.Auto || mode.ID == "auto"
			out.AcceptEdits = out.AcceptEdits || mode.ID == "accept-edits"
		}
	}
	current := s.option("model").current()
	for _, choice := range s.option("model").values() {
		model := choice.Value
		if !validSlug(model) || slices.Contains(out.Models, model) {
			continue
		}
		out.Models = append(out.Models, model)
		var levels []string
		for _, level := range []string{"none", "low", "medium", "high", "xhigh", "max"} {
			if model == current {
				if s.option("thought_level").selection("thought_level", level) != "" {
					levels = append(levels, level)
				}
			} else {
				for _, variant := range s.Models.AvailableModels {
					if variant.ModelID == model+"-"+level {
						levels = append(levels, level)
						break
					}
				}
			}
		}
		out.Efforts[model] = levels
		if model == current {
			out.Efforts[""] = levels
		}
	}
	if len(out.Models) == 0 {
		return nil, fmt.Errorf("Antigravity ACP 未提供可用模型")
	}
	return out, nil
}

// agyModels 在临时目录查询 ACP 会话配置，不发送提示词，不向用户历史插入空会话。
func agyModels(ctx context.Context) (*agyCatalog, error) {
	root, err := agyRoot()
	if err != nil {
		return nil, err
	}
	data, err := restrictedAgyPolicy(filepath.Join(root, "antigravity-cli"), "read")
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "devdeck-agy-catalog-")
	if err != nil {
		return nil, fmt.Errorf("创建 ACP 探测目录失败：%w", err)
	}
	defer func() {
		if err := os.RemoveAll(tmp); err != nil {
			log.Printf("清理 ACP 探测目录失败：%v", err)
		}
	}()
	base := filepath.Join(tmp, "antigravity-cli")
	if err := os.Mkdir(base, 0700); err != nil {
		return nil, fmt.Errorf("创建 ACP 探测配置目录失败：%w", err)
	}
	if err := os.WriteFile(filepath.Join(base, "settings.json"), data, 0600); err != nil {
		return nil, fmt.Errorf("写入 ACP 探测配置失败：%w", err)
	}
	args := append(agentArgs("Antigravity"), "--gemini-dir", tmp, "--disable-telemetry")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var catalog *agyCatalog
	_, err = agyTransport(ctx, args, tmp, func(r, w *os.File) (string, error) {
		c, err := connectACP(ctx, r, w)
		if err != nil {
			return "", err
		}
		s, err := c.openSession(tmp, agentRequest{})
		if err != nil {
			return "", err
		}
		catalog, err = s.catalog(c.caps.PromptCapabilities.Image)
		if err != nil {
			return "", err
		}
		return "", c.closeSession(s.SessionID)
	})
	return catalog, err
}

type usageWindow struct {
	UsedPercent                  *float64
	WindowDurationMins, ResetsAt int64
}

type usageDesktopKey struct{}

// usageDesktop 将额度查询及其子进程的窗口隔离到临时桌面，不切换用户桌面。
func usageDesktop(ctx context.Context) (context.Context, func(), error) {
	name := u("DevDeckUsage-" + rand.Text())
	const desktopCreateWindow = 0x0002
	handle, _, err := user32.NewProc("CreateDesktopW").Call(uintptr(unsafe.Pointer(name)), 0, 0, 0, desktopCreateWindow, 0)
	if handle == 0 {
		return ctx, nil, fmt.Errorf("创建用量查询桌面失败：%w", err)
	}
	return context.WithValue(ctx, usageDesktopKey{}, name), func() {
		if ok, _, err := user32.NewProc("CloseDesktop").Call(handle); ok == 0 {
			log.Printf("释放用量查询桌面失败：%v", err)
		}
	}, nil
}

// queryDesktop 创建临时桌面失败时保留隐藏窗口模式。
func queryDesktop(ctx context.Context) (context.Context, func()) {
	c, release, err := usageDesktop(ctx)
	if err != nil {
		log.Printf("%v，沿用隐藏窗口模式", err)
		return ctx, func() {}
	}
	return c, release
}

type codexUsage struct {
	RateLimits struct{ Primary, Secondary *usageWindow }
}

// allowances 统一转换主动查询和聊天通知中的额度窗口。
func (res codexUsage) allowances() []allowance {
	var out []allowance
	for _, v := range []*usageWindow{res.RateLimits.Primary, res.RateLimits.Secondary} {
		if v != nil && v.UsedPercent != nil && *v.UsedPercent >= 0 && *v.UsedPercent <= 100 {
			label := fmt.Sprintf("%d 分钟", v.WindowDurationMins)
			if v.WindowDurationMins == 10080 {
				label = "每周"
			} else if v.WindowDurationMins%60 == 0 {
				label = fmt.Sprintf("%d 小时", v.WindowDurationMins/60)
			}
			out = append(out, allowance{"Codex", label, 100 - *v.UsedPercent, v.ResetsAt * 1000})
		}
	}
	return out
}

// mergeCodexLimits 按周期合并通知，保留其他周期和提供方。
func mergeCodexLimits(current, updates []allowance) []allowance {
	next := slices.Clone(current)
	for _, v := range updates {
		i := slices.IndexFunc(next, func(a allowance) bool { return a.Agent == v.Agent && a.Name == v.Name })
		if i < 0 {
			next = append(next, v)
		} else {
			next[i] = v
		}
	}
	return next
}

// readLimits 并行读取额度，Codex 复用模型查询连接。
func readLimits(ctx context.Context, dir string, helper *codexHelper) []allowance {
	rows := make(chan []allowance, 2)
	go func() {
		var out []allowance
		_ = helper.query(ctx, func(c *codexRPC) error {
			var res codexUsage
			if err := c.request(2, "account/rateLimits/read", nil, &res); err != nil {
				return err
			}
			out = res.allowances()
			return nil
		})
		rows <- out
	}()
	go func() {
		var out []allowance
		ctx, release := queryDesktop(ctx)
		defer release()
		raw, err := runAgentCLI(ctx, []string{"agy.exe", "usage", "--json"}, dir, "")
		var res struct {
			Status  string
			Command struct {
				Data struct {
					Groups []struct {
						Name    string
						Buckets []struct {
							Window   string
							Fraction *float64 `json:"remaining_fraction"`
							Reset    string   `json:"reset_time"`
						}
					}
				}
			}
		}
		if err == nil && json.Unmarshal([]byte(raw), &res) == nil && res.Status == "SUCCESS" {
			for _, g := range res.Command.Data.Groups {
				for _, b := range g.Buckets {
					if b.Fraction == nil || *b.Fraction < 0 || *b.Fraction > 1 {
						continue
					}
					t, _ := time.Parse(time.RFC3339, b.Reset)
					out = append(out, allowance{"Antigravity", g.Name + " " + b.Window, *b.Fraction * 100, max(0, t.UnixMilli())})
				}
			}
		}
		rows <- out
	}()
	return append(<-rows, (<-rows)...)
}
