package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const browserMCPGuidance = "预览或调试网页时，优先使用与用户共享的内置浏览器 devdeck_browser。"

type mcpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// browserMCPServer 提供符合 MCP Streamable HTTP 规范的本地内置浏览器调试服务。
type browserMCPServer struct {
	exec  browserExecutor
	token string
}

// newBrowserMCPServer 绑定内置浏览器执行器与进程内独立 Bearer 令牌。
func newBrowserMCPServer(exec browserExecutor, token string) *browserMCPServer {
	return &browserMCPServer{exec: exec, token: token}
}

// browserMCPTools 返回内置浏览器 MCP 暴露的全部精简调试工具定义。
func browserMCPTools() []mcpToolDef {
	obj := func(props map[string]any, req ...string) map[string]any {
		schema := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			schema["required"] = req
		}
		return schema
	}
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	num := func(desc string) map[string]any { return map[string]any{"type": "number", "description": desc} }
	boolean := func(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
	return []mcpToolDef{
		{
			Name:        "browser_open",
			Description: "Open a URL in DevDeck's built-in interactive browser pane (visible to both the agent and the user). Automatically opens the browser pane.",
			InputSchema: obj(map[string]any{
				"url":     str("Target http:// or https:// URL (e.g. http://localhost:5173)"),
				"new_tab": boolean("Open in a new tab instead of reusing the active tab"),
				"tab_id":  str("Optional target tab ID"),
			}, "url"),
		},
		{
			Name:        "browser_tabs",
			Description: "List open browser tabs, switch to a tab, or close a tab.",
			InputSchema: obj(map[string]any{
				"action": map[string]any{"type": "string", "enum": []string{"list", "select", "close"}, "description": "Tab action (defaults to list)"},
				"tab_id": str("Tab ID for select or close"),
			}),
		},
		{
			Name:        "browser_snapshot",
			Description: "Capture a compact interactive DOM/accessibility snapshot with element refs (e1, e2, ...) and visible text. Call this before clicking or typing.",
			InputSchema: obj(map[string]any{
				"tab_id": str("Optional tab ID (defaults to active tab)"),
			}),
		},
		{
			Name:        "browser_click",
			Description: "Click an element by snapshot ref (e.g. 'e3'), CSS selector, or viewport coordinates (x, y).",
			InputSchema: obj(map[string]any{
				"ref":          str("Element ref from browser_snapshot (e.g. 'e3')"),
				"selector":     str("CSS selector fallback when ref is omitted"),
				"x":            num("Viewport X coordinate (when clicking by coordinates)"),
				"y":            num("Viewport Y coordinate (when clicking by coordinates)"),
				"double_click": boolean("Perform a double click"),
				"right_click":  boolean("Perform a right click"),
				"tab_id":       str("Optional tab ID"),
			}),
		},
		{
			Name:        "browser_type",
			Description: "Type text into an input/textarea/contenteditable element by ref or CSS selector (or currently focused element).",
			InputSchema: obj(map[string]any{
				"text":     str("Text to type"),
				"ref":      str("Element ref from browser_snapshot"),
				"selector": str("CSS selector fallback"),
				"clear":    boolean("Clear existing text before typing"),
				"submit":   boolean("Press Enter after typing"),
				"tab_id":   str("Optional tab ID"),
			}, "text"),
		},
		{
			Name:        "browser_key",
			Description: "Press a keyboard key or shortcut (e.g. 'Enter', 'Escape', 'Tab', 'ArrowDown', 'Control+K').",
			InputSchema: obj(map[string]any{
				"key":    str("Key name or shortcut combo"),
				"tab_id": str("Optional tab ID"),
			}, "key"),
		},
		{
			Name:        "browser_scroll",
			Description: "Scroll the page or a scrollable container element.",
			InputSchema: obj(map[string]any{
				"direction": map[string]any{"type": "string", "enum": []string{"down", "up", "top", "bottom"}, "description": "Scroll direction when delta_y is omitted"},
				"delta_x":   num("Horizontal scroll pixels"),
				"delta_y":   num("Vertical scroll pixels"),
				"ref":       str("Optional scrollable container ref"),
				"selector":  str("Optional scrollable container CSS selector"),
				"tab_id":    str("Optional tab ID"),
			}),
		},
		{
			Name:        "browser_screenshot",
			Description: "Take a PNG screenshot of the built-in browser page. Returns both the image for visual inspection and a local file path you can embed as Markdown.",
			InputSchema: obj(map[string]any{
				"full_page": boolean("Capture full scrollable page instead of viewport only"),
				"tab_id":    str("Optional tab ID"),
			}),
		},
		{
			Name:        "browser_console",
			Description: "Read captured browser console logs, uncaught JS exceptions, and network requests/errors for the tab.",
			InputSchema: obj(map[string]any{
				"only_errors": boolean("Only return warnings/errors and failed network requests (status >= 400 or network error)"),
				"clear":       boolean("Clear captured logs after reading"),
				"tab_id":      str("Optional tab ID"),
			}),
		},
		{
			Name:        "browser_eval",
			Description: "Evaluate a JavaScript expression in the page context (supports Promises) to inspect DOM, computed styles, or app state.",
			InputSchema: obj(map[string]any{
				"expression": str("JavaScript expression to evaluate"),
				"tab_id":     str("Optional tab ID"),
			}, "expression"),
		},
		{
			Name:        "browser_wait",
			Description: "Wait for visible text, a CSS selector, a URL substring, or a fixed delay (up to 15000ms).",
			InputSchema: obj(map[string]any{
				"text":         str("Wait until this text appears on the page"),
				"selector":     str("Wait until this CSS selector matches a visible element"),
				"url_contains": str("Wait until location.href contains this substring"),
				"ms":           num("Fixed wait duration in milliseconds (max 15000)"),
				"timeout_ms":   num("Maximum wait timeout in milliseconds (default 8000, max 15000)"),
				"tab_id":       str("Optional tab ID"),
			}),
		},
	}
}

// matchesToken 使用恒定时间校验 Bearer 令牌，防止令牌泄露。
func (m *browserMCPServer) matchesToken(header string) bool {
	if m.token == "" {
		return false
	}
	got, ok := strings.CutPrefix(strings.TrimSpace(header), "Bearer ")
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(m.token)) == 1
}

// ServeHTTP 处理 MCP Streamable HTTP 协议请求。
func (m *browserMCPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	scope, scoped := scopedContext(r)
	if !scoped && !m.matchesToken(r.Header.Get("Authorization")) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(object{"error": "MCP 认证失败"})
		return
	}
	switch r.Method {
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	case http.MethodPost:
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		m.writeRPC(w, mcpRPCResponse{JSONRPC: "2.0", Error: &mcpRPCError{Code: -32700, Message: "读取请求失败"}})
		return
	}
	var req mcpRPCRequest
	if err := json.Unmarshal(body, &req); err != nil || req.Method == "" {
		m.writeRPC(w, mcpRPCResponse{JSONRPC: "2.0", Error: &mcpRPCError{Code: -32600, Message: "无效的 JSON-RPC 请求"}})
		return
	}
	// JSON-RPC 通知不返回响应正文，按 Streamable HTTP 规范返回 202。
	if len(req.ID) == 0 || string(req.ID) == "null" {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	ctx := r.Context()
	if scoped {
		ctx = context.WithValue(ctx, secretScopeKey{}, scope)
	}
	resp := m.dispatch(ctx, req)
	if req.Method == "initialize" {
		w.Header().Set("Mcp-Session-Id", "devdeck-browser-1")
	}
	m.writeRPC(w, resp)
}

func (m *browserMCPServer) writeRPC(w http.ResponseWriter, resp mcpRPCResponse) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

func (m *browserMCPServer) dispatch(ctx context.Context, req mcpRPCRequest) mcpRPCResponse {
	resp := mcpRPCResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		version := "2025-03-26"
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &p) == nil && p.ProtocolVersion != "" {
			version = p.ProtocolVersion
		}
		resp.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "devdeck_browser", "version": "1.0.0"},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "resources/list":
		resp.Result = map[string]any{"resources": []any{}}
	case "resources/templates/list":
		resp.Result = map[string]any{"resourceTemplates": []any{}}
	case "prompts/list":
		resp.Result = map[string]any{"prompts": []any{}}
	case "tools/list":
		tools := browserMCPTools()
		if scope, ok := ctx.Value(secretScopeKey{}).(*secretScope); ok {
			if scope.readOnly {
				tools = nil
			}
			if !scope.historyOnly {
				tools = append(tools, secretTool())
			}
			if scope.history != nil {
				tools = append(tools, handoffReadTool())
			}
		}
		resp.Result = map[string]any{"tools": tools}
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &call) != nil || call.Name == "" {
			resp.Error = &mcpRPCError{Code: -32602, Message: "缺少工具名称"}
			return resp
		}
		result, err := m.callTool(ctx, call.Name, call.Arguments)
		if err != nil {
			resp.Result = map[string]any{
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
				"isError": true,
			}
			return resp
		}
		resp.Result = result
	default:
		resp.Error = &mcpRPCError{Code: -32601, Message: "不支持的方法: " + req.Method}
	}
	return resp
}

func (m *browserMCPServer) setOverlay(ctx context.Context, label string) {
	c, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	_, _ = m.exec.call(c, browserShellReq{Op: "setAgentState", Active: true, Label: label})
}

// callTool 执行单个内置浏览器 MCP 工具并格式化文本或图片返回块。
func (m *browserMCPServer) callTool(ctx context.Context, name string, argsRaw json.RawMessage) (map[string]any, error) {
	if len(argsRaw) == 0 {
		argsRaw = []byte("{}")
	}
	textResult := func(s string) map[string]any {
		return map[string]any{"content": []map[string]any{{"type": "text", "text": s}}, "isError": false}
	}
	if name == "handoff_read" {
		scope, ok := ctx.Value(secretScopeKey{}).(*secretScope)
		if !ok || scope.history == nil || scope.ctx.Err() != nil {
			return nil, fmt.Errorf("当前任务无法读取交接记录")
		}
		body, err := scope.history.read(argsRaw)
		if err != nil {
			return nil, err
		}
		return textResult(body), nil
	}
	if name == "request_secret" {
		s, ok := ctx.Value(secretScopeKey{}).(*secretScope)
		if !ok || s.historyOnly {
			return nil, fmt.Errorf("当前会话不支持密钥授权")
		}
		result, err := s.request(ctx, argsRaw)
		if err != nil {
			return nil, err
		}
		return textResult(result), nil
	}
	if s, ok := ctx.Value(secretScopeKey{}).(*secretScope); ok && s.readOnly {
		return nil, fmt.Errorf("只读授权连接不能操作浏览器")
	}
	jsonText := func(raw json.RawMessage) map[string]any {
		return textResult(string(raw))
	}

	switch name {
	case "browser_open":
		var a struct {
			URL    string `json:"url"`
			NewTab bool   `json:"new_tab"`
			TabID  string `json:"tab_id"`
		}
		if err := json.Unmarshal(argsRaw, &a); err != nil {
			return nil, fmt.Errorf("参数格式无效：%w", err)
		}
		clean, err := validateBrowserURL(a.URL, m.exec.forbiddenOrigin())
		if err != nil {
			return nil, err
		}
		m.setOverlay(ctx, "Navigating...")
		raw, err := m.exec.call(ctx, browserShellReq{Op: "open", URL: clean, NewTab: a.NewTab, TabID: a.TabID})
		if err != nil {
			return nil, err
		}
		m.setOverlay(ctx, "Thinking...")
		return jsonText(raw), nil

	case "browser_tabs":
		var a struct {
			Action string `json:"action"`
			TabID  string `json:"tab_id"`
		}
		_ = json.Unmarshal(argsRaw, &a)
		op := "status"
		switch a.Action {
		case "", "list":
			op = "status"
		case "select":
			op = "selectTab"
		case "close":
			op = "closeTab"
		default:
			return nil, fmt.Errorf("不支持的标签操作: %s", a.Action)
		}
		raw, err := m.exec.call(ctx, browserShellReq{Op: op, TabID: a.TabID})
		if err != nil {
			return nil, err
		}
		return jsonText(raw), nil

	case "browser_snapshot":
		var a struct {
			TabID string `json:"tab_id"`
		}
		_ = json.Unmarshal(argsRaw, &a)
		m.setOverlay(ctx, "Inspecting...")
		raw, err := m.exec.call(ctx, browserShellReq{Op: "snapshot", TabID: a.TabID})
		if err != nil {
			return nil, err
		}
		m.setOverlay(ctx, "Thinking...")
		var snap struct {
			Tree string `json:"tree"`
		}
		if json.Unmarshal(raw, &snap) == nil && snap.Tree != "" {
			return textResult(snap.Tree), nil
		}
		return jsonText(raw), nil

	case "browser_click":
		var a struct {
			Ref         string   `json:"ref"`
			Selector    string   `json:"selector"`
			X           *float64 `json:"x"`
			Y           *float64 `json:"y"`
			DoubleClick bool     `json:"double_click"`
			RightClick  bool     `json:"right_click"`
			TabID       string   `json:"tab_id"`
		}
		if err := json.Unmarshal(argsRaw, &a); err != nil {
			return nil, fmt.Errorf("参数格式无效：%w", err)
		}
		req := browserShellReq{
			Op:          "click",
			TabID:       a.TabID,
			Ref:         strings.TrimSpace(a.Ref),
			Selector:    strings.TrimSpace(a.Selector),
			DoubleClick: a.DoubleClick,
			RightClick:  a.RightClick,
		}
		if a.X != nil && a.Y != nil {
			req.X, req.Y, req.HasXY = *a.X, *a.Y, true
		}
		if req.Ref == "" && req.Selector == "" && !req.HasXY {
			return nil, fmt.Errorf("请提供 ref、selector 或 x/y 坐标")
		}
		m.setOverlay(ctx, "Clicking...")
		raw, err := m.exec.call(ctx, req)
		if err != nil {
			return nil, err
		}
		m.setOverlay(ctx, "Thinking...")
		return jsonText(raw), nil

	case "browser_type":
		var a struct {
			Text     string `json:"text"`
			Ref      string `json:"ref"`
			Selector string `json:"selector"`
			Clear    bool   `json:"clear"`
			Submit   bool   `json:"submit"`
			TabID    string `json:"tab_id"`
		}
		if err := json.Unmarshal(argsRaw, &a); err != nil {
			return nil, fmt.Errorf("参数格式无效：%w", err)
		}
		m.setOverlay(ctx, "Typing...")
		raw, err := m.exec.call(ctx, browserShellReq{
			Op:       "type",
			TabID:    a.TabID,
			Text:     a.Text,
			Ref:      strings.TrimSpace(a.Ref),
			Selector: strings.TrimSpace(a.Selector),
			Clear:    a.Clear,
			Submit:   a.Submit,
		})
		if err != nil {
			return nil, err
		}
		m.setOverlay(ctx, "Thinking...")
		return jsonText(raw), nil

	case "browser_key":
		var a struct {
			Key   string `json:"key"`
			TabID string `json:"tab_id"`
		}
		if err := json.Unmarshal(argsRaw, &a); err != nil || strings.TrimSpace(a.Key) == "" {
			return nil, fmt.Errorf("请提供有效的按键名称")
		}
		m.setOverlay(ctx, "Pressing "+a.Key+"...")
		raw, err := m.exec.call(ctx, browserShellReq{Op: "key", Key: a.Key, TabID: a.TabID})
		if err != nil {
			return nil, err
		}
		m.setOverlay(ctx, "Thinking...")
		return jsonText(raw), nil

	case "browser_scroll":
		var a struct {
			Direction string  `json:"direction"`
			DeltaX    float64 `json:"delta_x"`
			DeltaY    float64 `json:"delta_y"`
			Ref       string  `json:"ref"`
			Selector  string  `json:"selector"`
			TabID     string  `json:"tab_id"`
		}
		_ = json.Unmarshal(argsRaw, &a)
		raw, err := m.exec.call(ctx, browserShellReq{
			Op:        "scroll",
			TabID:     a.TabID,
			Direction: a.Direction,
			DeltaX:    a.DeltaX,
			DeltaY:    a.DeltaY,
			Ref:       strings.TrimSpace(a.Ref),
			Selector:  strings.TrimSpace(a.Selector),
		})
		if err != nil {
			return nil, err
		}
		return jsonText(raw), nil

	case "browser_screenshot":
		var a struct {
			FullPage bool   `json:"full_page"`
			TabID    string `json:"tab_id"`
		}
		_ = json.Unmarshal(argsRaw, &a)
		m.setOverlay(ctx, "Capturing...")
		raw, err := m.exec.call(ctx, browserShellReq{Op: "screenshot", FullPage: a.FullPage, TabID: a.TabID})
		if err != nil {
			return nil, err
		}
		m.setOverlay(ctx, "Thinking...")
		var shot struct {
			Data  string `json:"data"`
			URL   string `json:"url"`
			Title string `json:"title"`
		}
		if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
			return nil, fmt.Errorf("未获取到有效截图数据")
		}
		savedPath, err := m.exec.saveScreenshot(shot.Data)
		if err != nil {
			return nil, err
		}
		note := fmt.Sprintf("Screenshot captured for %s (%s)\nSaved path: %s", shot.Title, shot.URL, savedPath)
		return map[string]any{
			"content": []map[string]any{
				{"type": "image", "mimeType": "image/png", "data": shot.Data},
				{"type": "text", "text": note},
			},
			"isError": false,
		}, nil

	case "browser_console":
		var a struct {
			OnlyErrors bool   `json:"only_errors"`
			Clear      bool   `json:"clear"`
			TabID      string `json:"tab_id"`
		}
		_ = json.Unmarshal(argsRaw, &a)
		raw, err := m.exec.call(ctx, browserShellReq{Op: "logs", OnlyErrors: a.OnlyErrors, Clear: a.Clear, TabID: a.TabID})
		if err != nil {
			return nil, err
		}
		return jsonText(raw), nil

	case "browser_eval":
		var a struct {
			Expression string `json:"expression"`
			TabID      string `json:"tab_id"`
		}
		if err := json.Unmarshal(argsRaw, &a); err != nil || strings.TrimSpace(a.Expression) == "" {
			return nil, fmt.Errorf("请提供待执行的 JavaScript 表达式")
		}
		if len(a.Expression) > 32768 {
			return nil, fmt.Errorf("表达式过长（上限 32 KiB）")
		}
		raw, err := m.exec.call(ctx, browserShellReq{Op: "eval", Expression: a.Expression, TabID: a.TabID})
		if err != nil {
			return nil, err
		}
		return jsonText(raw), nil

	case "browser_wait":
		var a struct {
			Text        string `json:"text"`
			Selector    string `json:"selector"`
			URLContains string `json:"url_contains"`
			MS          int    `json:"ms"`
			TimeoutMS   int    `json:"timeout_ms"`
			TabID       string `json:"tab_id"`
		}
		_ = json.Unmarshal(argsRaw, &a)
		if a.Text == "" && a.Selector == "" && a.URLContains == "" {
			delay := min(max(a.MS, 100), 15000)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(delay) * time.Millisecond):
				return textResult(fmt.Sprintf("Waited %dms", delay)), nil
			}
		}
		timeout := a.TimeoutMS
		if timeout <= 0 {
			timeout = 8000
		}
		timeout = min(timeout, 15000)
		deadline := time.Now().Add(time.Duration(timeout) * time.Millisecond)
		condPayload, _ := json.Marshal(map[string]any{
			"text":        a.Text,
			"selector":    a.Selector,
			"urlContains": a.URLContains,
		})
		checkExpr := `((c) => {
			if (c.urlContains && !location.href.includes(c.urlContains)) return false;
			if (c.selector) {
				const el = document.querySelector(c.selector);
				if (!el) return false;
				const r = el.getBoundingClientRect();
				if (r.width <= 0 || r.height <= 0) return false;
			}
			if (c.text && !(document.body?.innerText || '').includes(c.text)) return false;
			return true;
		})(` + string(condPayload) + `)`
		for {
			raw, err := m.exec.call(ctx, browserShellReq{Op: "eval", Expression: checkExpr, TabID: a.TabID})
			if err == nil {
				var res struct {
					Value bool `json:"value"`
				}
				if json.Unmarshal(raw, &res) == nil && res.Value {
					return textResult("Condition satisfied"), nil
				}
			}
			if time.Now().After(deadline) {
				return nil, fmt.Errorf("等待超时（%dms）：条件尚未满足", timeout)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}

	default:
		return nil, fmt.Errorf("未知工具: %s", name)
	}
}

// codexBrowserMCPArgs 为 Codex app-server 生成单次会话有效的内置浏览器 MCP 命令行覆盖参数。
func codexBrowserMCPArgs(cfg *browserMCPConfig) ([]string, []string) {
	if cfg == nil || cfg.URL == "" || cfg.Token == "" {
		return nil, nil
	}
	args := []string{
		"-c", "mcp_servers.devdeck_browser.url=" + tomlString(cfg.URL),
		"-c", `mcp_servers.devdeck_browser.bearer_token_env_var="DEVDECK_BROWSER_MCP_TOKEN"`,
	}
	env := []string{"DEVDECK_BROWSER_MCP_TOKEN=" + cfg.Token}
	return args, env
}

// writeClaudeBrowserMCPConfig 为单次 Claude Code 调用写入临时 MCP 配置文件并返回清理函数。
func writeClaudeBrowserMCPConfig(cfg *browserMCPConfig) (string, func(), error) {
	if cfg == nil || cfg.URL == "" || cfg.Token == "" {
		return "", func() {}, nil
	}
	payload := map[string]any{
		"mcpServers": map[string]any{
			"devdeck_browser": map[string]any{
				"type": "http",
				"url":  cfg.URL,
				"headers": map[string]string{
					"Authorization": "Bearer " + cfg.Token,
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", nil, err
	}
	f, err := os.CreateTemp("", "devdeck-claude-mcp-*.json")
	if err != nil {
		return "", nil, fmt.Errorf("创建 Claude MCP 临时配置失败：%w", err)
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	if err := os.Chmod(path, 0600); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}
