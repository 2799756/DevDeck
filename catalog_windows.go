package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

type allowance struct {
	Agent, Name string
	Remaining   float64
	Reset       int64
	WindowMins  int64 `json:",omitempty"`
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
	DefaultModel             string `json:",omitempty"`
	DefaultEffort            string `json:",omitempty"`
	Image, Auto, AcceptEdits bool
}

// 仅保存最近一次成功读取的 Google 账号目录。
type agyCatalogCache struct {
	Account string
	Saved   time.Time
	Catalog *agyCatalog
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
	rawEffort := strings.TrimSpace(s.option("thought_level").current())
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
	if slices.Contains(out.Models, current) {
		out.DefaultModel = current
	} else {
		out.DefaultModel = out.Models[0]
	}
	if rawEffort != "" && out.DefaultModel == current {
		for _, level := range out.Efforts[out.DefaultModel] {
			if sel := s.option("thought_level").selection("thought_level", level); sel != "" && strings.EqualFold(sel, rawEffort) {
				out.DefaultEffort = level
				break
			}
		}
	}
	return out, nil
}

// agyModels 在临时目录查询 ACP 会话配置，不发送提示词，不向用户历史插入空会话。
func agyModels(ctx context.Context) (*agyCatalog, error) {
	tmp, err := os.MkdirTemp("", "devdeck-agy-catalog-")
	if err != nil {
		return nil, fmt.Errorf("创建 ACP 探测目录失败：%w", err)
	}
	defer func() {
		if err := os.RemoveAll(tmp); err != nil {
			log.Printf("清理 ACP 探测目录失败：%v", err)
		}
	}()
	args := agentArgs("Antigravity")
	if home := agyContextHome(ctx); home != "" {
		var release func()
		args, release, err = agyPolicyArgs(args, filepath.Join(home, ".gemini"), "read")
		if err != nil {
			return nil, err
		}
		defer release()
	} else {
		root, e := agyRoot()
		if e != nil {
			return nil, e
		}
		data, e := restrictedAgyPolicy(filepath.Join(root, "antigravity-cli"), "read")
		if e != nil {
			return nil, e
		}
		base := filepath.Join(tmp, "antigravity-cli")
		if err := os.Mkdir(base, 0700); err != nil {
			return nil, fmt.Errorf("创建 ACP 探测配置目录失败：%w", err)
		}
		if err := os.WriteFile(filepath.Join(base, "settings.json"), data, 0600); err != nil {
			return nil, fmt.Errorf("写入 ACP 探测配置失败：%w", err)
		}
		args = append(args, "--gemini-dir", tmp)
	}
	args = append(args, "--disable-telemetry")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var catalog *agyCatalog
	_, err = agyTransport(ctx, args, tmp, func(r, w *os.File) (string, error) {
		c, err := connectACP(ctx, r, w)
		if err != nil {
			return "", err
		}
		catalog, err = c.modelCatalog(tmp)
		return "", err
	})
	return catalog, err
}

// modelCatalog 优先直接查询会话选项，旧版或返回不完整时回退到临时会话。
func (c *acpClient) modelCatalog(dir string) (*agyCatalog, error) {
	image := c.caps.PromptCapabilities.Image
	if c.caps.SessionCapabilities.Options != nil {
		var options acpSession
		if err := c.request("session/options", rpcFields{"cwd": dir, "mcpServers": []any{}}, &options); err == nil {
			if catalog, err := options.catalog(image); err == nil {
				return catalog, nil
			}
		}
	}
	s, err := c.openSession(dir, agentRequest{})
	if err != nil {
		return nil, err
	}
	catalog, err := s.catalog(image)
	closeErr := c.closeSession(s.SessionID)
	if err != nil {
		return nil, err
	}
	return catalog, closeErr
}

type usageWindow struct {
	UsedPercent                  *float64
	WindowDurationMins, ResetsAt int64
}

type usageDesktopKey struct{}

// usageDesktop 将受管 CLI 及其子进程的窗口隔离到临时桌面，不切换用户桌面。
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
	for i, v := range []*usageWindow{res.RateLimits.Primary, res.RateLimits.Secondary} {
		if v != nil && v.UsedPercent != nil && *v.UsedPercent >= 0 && *v.UsedPercent <= 100 {
			label := []string{"主要额度", "次要额度"}[i]
			if mins := v.WindowDurationMins; mins > 0 {
				switch {
				case mins == 10080:
					label = "每周"
				case mins%1440 == 0:
					label = fmt.Sprintf("%d 天", mins/1440)
				case mins%60 == 0:
					label = fmt.Sprintf("%d 小时", mins/60)
				default:
					label = fmt.Sprintf("%d 分钟", mins)
				}
			}
			out = append(out, allowance{
				Agent:      "Codex",
				Name:       label,
				Remaining:  100 - *v.UsedPercent,
				Reset:      v.ResetsAt * 1000,
				WindowMins: v.WindowDurationMins,
			})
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

// replaceAgentLimits 仅替换指定提供方的额度窗口，保留其余提供方缓存且不改写旧快照。
func replaceAgentLimits(current []allowance, agent string, updates []allowance) []allowance {
	next := slices.DeleteFunc(slices.Clone(current), func(a allowance) bool { return a.Agent == agent })
	return append(next, updates...)
}

var quotaWindowUnitRe = regexp.MustCompile(`(?i)(\d+)\s*(weeks?|wks?|w|days?|d|hours?|hrs?|h|mins?|minutes?|m|周|天|小时|分钟)`)

// parseQuotaWindowMins 从窗口标签提取周期时长（分钟），无法识别时返回 0。
func parseQuotaWindowMins(label string) int64 {
	s := strings.ToLower(strings.TrimSpace(label))
	if s == "" {
		return 0
	}
	if strings.Contains(s, "weekly") || strings.Contains(s, "每周") {
		return 10080
	}
	if strings.Contains(s, "daily") || strings.Contains(s, "每日") {
		return 1440
	}
	if strings.Contains(s, "hourly") || strings.Contains(s, "每小时") {
		return 60
	}
	sub := quotaWindowUnitRe.FindStringSubmatch(s)
	if len(sub) < 3 {
		return 0
	}
	n, err := strconv.ParseInt(sub[1], 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	switch sub[2] {
	case "w", "wk", "wks", "week", "weeks", "周":
		return n * 10080
	case "d", "day", "days", "天":
		return n * 1440
	case "h", "hr", "hrs", "hour", "hours", "小时":
		return n * 60
	case "m", "min", "mins", "minute", "minutes", "分钟":
		return n
	}
	return 0
}

// quotaAuthHint 检查错误或输出文本是否明确指向未登录或授权失效，排除网络与探测超时文案。
func quotaAuthHint(text string) bool {
	s := strings.ToLower(text)
	if strings.Contains(s, "超时") || strings.Contains(s, "timeout") || strings.Contains(s, "timed out") || strings.Contains(s, "deadline exceeded") {
		return false
	}
	for _, k := range []string{"unauthenticated", "unauthorized", "not logged in", "not signed in", "sign in", "please login", "login required", "token_revoked", "refresh token", "revoked", "请检查 cli 登录状态", "未登录", "登录已失效", "重新登录", "授权失效", "授权已过期", "身份验证失败", "密钥无效"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

// classifyQuotaError 将底层 CLI/RPC 错误收敛为脱敏中文提示，区分超时、未登录与常规连接异常。
func classifyQuotaError(agent string, ctx context.Context, err error, raw string) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("查询超时，请检查网络或稍后重试")
	}
	if quotaAuthHint(raw) || (err != nil && quotaAuthHint(err.Error())) {
		return fmt.Errorf("未登录或授权已过期，请先登录 %s", agent)
	}
	return fmt.Errorf("暂时无法读取 %s 额度，请检查网络或稍后重试", agent)
}

// readCodexLimits 单独读取默认 Codex 账号的官方额度窗口，失败时返回脱敏中文错误。
func readCodexLimits(ctx context.Context, helper *codexHelper) ([]allowance, error) {
	var out []allowance
	err := helper.query(ctx, func(c *codexRPC) error {
		var res codexUsage
		if err := c.request(2, "account/rateLimits/read", nil, &res); err != nil {
			return err
		}
		out = res.allowances()
		return nil
	})
	if err != nil {
		return nil, classifyQuotaError("Codex", ctx, err, "")
	}
	return out, nil
}

// readAgyLimits 单独读取 Antigravity 当前登录账号的官方额度窗口，失败时返回脱敏中文错误。
func readAgyLimits(ctx context.Context, dir string) ([]allowance, error) {
	if agyContextHome(ctx) == "" {
		return nil, errAgyLogin
	}
	raw, err := runAgentCLI(ctx, []string{"agy.exe", "usage", "--json"}, dir, "")
	if err != nil {
		return nil, classifyQuotaError("Antigravity", ctx, err, raw)
	}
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
	if json.Unmarshal([]byte(raw), &res) != nil || res.Status != "SUCCESS" {
		if quotaAuthHint(raw) {
			return nil, fmt.Errorf("未登录或授权已过期，请先登录 Antigravity")
		}
		return nil, fmt.Errorf("Antigravity 额度接口返回异常，请稍后重试")
	}
	var out []allowance
	for _, g := range res.Command.Data.Groups {
		for _, b := range g.Buckets {
			if b.Fraction == nil || *b.Fraction < 0 || *b.Fraction > 1 {
				continue
			}
			t, _ := time.Parse(time.RFC3339, b.Reset)
			name := strings.TrimSpace(g.Name + " " + b.Window)
			if name == "" {
				name = "订阅额度"
			}
			out = append(out, allowance{
				Agent:      "Antigravity",
				Name:       name,
				Remaining:  *b.Fraction * 100,
				Reset:      max(0, t.UnixMilli()),
				WindowMins: parseQuotaWindowMins(b.Window),
			})
		}
	}
	return out, nil
}
