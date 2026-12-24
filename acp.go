package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// acpFrame 保留服务端请求的原始编号，避免字符串编号或大整数被改写。
type acpFrame struct {
	JSONRPC        string
	ID             json.RawMessage
	Method         string
	Params, Result json.RawMessage
	Error          *struct {
		Code    int
		Message string
		Data    json.RawMessage
	}
	readErr error
}

type acpCapabilities struct {
	LoadSession        bool
	PromptCapabilities struct{ Image bool }
	MCPCapabilities    struct {
		HTTP bool `json:"http"`
	} `json:"mcpCapabilities"`
	SessionCapabilities struct {
		Resume, Close, Options *struct{}
	}
}

// acpClient 每个进程只服务一个会话，读协程不修改轮次状态，写入由调用方串行完成。
type acpClient struct {
	ctx              context.Context
	frames           <-chan acpFrame
	out              *json.Encoder
	seq              int
	caps             acpCapabilities
	personalOAuth    bool
	commandsSession  string
	compactAvailable bool
}

// readACP 按行读取有界 JSON-RPC 帧，进程退出或调用结束时释放接收端。
func readACP(ctx context.Context, r io.Reader) <-chan acpFrame {
	frames := make(chan acpFrame)
	go func() {
		defer close(frames)
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 64<<10), 16<<20)
		for scanner.Scan() {
			var f acpFrame
			if err := json.Unmarshal(scanner.Bytes(), &f); err != nil || f.JSONRPC != "2.0" {
				f.readErr = fmt.Errorf("Antigravity ACP 消息格式无效，请检查 agy acp 版本")
			}
			select {
			case <-ctx.Done():
				return
			case frames <- f:
			}
			if f.readErr != nil {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case <-ctx.Done():
			case frames <- acpFrame{readErr: fmt.Errorf("读取 ACP 事件失败：%w", err)}:
			}
		}
	}()
	return frames
}

// connectACP 仅声明工作台实际支持的能力，不将文件和终端执行权限交给反向请求。
func connectACP(ctx context.Context, r io.Reader, w io.Writer) (*acpClient, error) {
	c := &acpClient{ctx: ctx, frames: readACP(ctx, r), out: json.NewEncoder(w)}
	var init struct {
		ProtocolVersion   int
		AgentCapabilities acpCapabilities
		AuthMethods       []struct{ ID string }
	}
	params := rpcFields{
		"protocolVersion":    1,
		"clientInfo":         rpcFields{"name": "devdeck", "title": "DevDeck", "version": "1.0.0"},
		"clientCapabilities": rpcFields{},
	}
	if err := c.request("initialize", params, &init); err != nil {
		return nil, fmt.Errorf("Antigravity ACP 握手失败，请检查 agy acp：%w", err)
	}
	if init.ProtocolVersion != 1 {
		return nil, fmt.Errorf("需要 ACP v1，Antigravity 返回版本 %d", init.ProtocolVersion)
	}
	c.caps = init.AgentCapabilities
	for _, method := range init.AuthMethods {
		if method.ID == "oauth-personal" {
			c.personalOAuth = true
		}
	}
	return c, nil
}

// send 分配连接内递增的请求编号，提示词和配置值只通过标准输入发送。
func (c *acpClient) send(method string, params rpcFields) (string, error) {
	if err := c.ctx.Err(); err != nil {
		return "", err
	}
	c.seq++
	err := c.out.Encode(rpcFields{"jsonrpc": "2.0", "id": c.seq, "method": method, "params": params})
	if err != nil {
		return "", fmt.Errorf("发送 ACP %s 失败：%w", method, err)
	}
	return strconv.Itoa(c.seq), nil
}

// replyPermission 只选择服务端提供的一次性选项，没有安全匹配项时取消。
func (c *acpClient) replyPermission(id json.RawMessage, option string) error {
	outcome := rpcFields{"outcome": "cancelled"}
	if option != "" {
		outcome = rpcFields{"outcome": "selected", "optionId": option}
	}
	return c.out.Encode(rpcFields{"jsonrpc": "2.0", "id": id, "result": rpcFields{"outcome": outcome}})
}

// reject 对不支持的反向请求显式答复，避免服务端一直等待。
func (c *acpClient) reject(f acpFrame) error {
	if f.Method == "session/request_permission" {
		return c.replyPermission(f.ID, "")
	}
	return c.out.Encode(rpcFields{"jsonrpc": "2.0", "id": f.ID, "error": rpcFields{"code": -32601, "message": "Unsupported request"}})
}

// response 校验响应编号和结果，未登录时复用账号页的提示，不泄露服务端原始数据。
func (f acpFrame) response(requestID, method string, dest any) error {
	if f.Method != "" || string(f.ID) != requestID {
		return fmt.Errorf("ACP %s 响应编号不匹配", method)
	}
	if f.Error != nil {
		switch f.Error.Code {
		case -32000:
			return errAgyLogin
		case -32002:
			return errAgySessionMissing
		case -32603:
			// 仅恢复请求的内部错误可交接，认证、权限等已知故障保留具体诊断。
			if method == "session/resume" || method == "session/load" {
				diagnosis := agentDiagnosis("", f.Error.Message+" "+string(f.Error.Data))
				if diagnosis == unknownAgentDiagnosis || diagnosis == missingThreadDiagnosis {
					return fmt.Errorf("Antigravity ACP %s 失败（-32603）：%w", method, errAgyResumeInternal)
				}
				return fmt.Errorf("Antigravity ACP %s 失败（-32603）：%s", method, diagnosis)
			}
		case -32601:
			return fmt.Errorf("Antigravity 不支持 ACP %s，请更新 agy", method)
		}
		return fmt.Errorf("Antigravity ACP %s 失败（%d）：%s", method, f.Error.Code, agentDiagnosis("", f.Error.Message))
	}
	if len(f.Result) == 0 || f.Result[0] != '{' || dest != nil && json.Unmarshal(f.Result, dest) != nil {
		return fmt.Errorf("ACP %s 返回结果无效", method)
	}
	return nil
}

// check 识别传输失败，阻止畸形帧被当作普通通知忽略。
func (f acpFrame) check(open bool) error {
	if !open {
		return fmt.Errorf("Antigravity ACP 已断开，请检查 agy acp 版本和登录状态")
	}
	if f.readErr != nil {
		return f.readErr
	}
	if len(f.ID) > 0 && f.ID[0] != '"' {
		if _, err := strconv.ParseInt(string(f.ID), 10, 64); err != nil {
			return fmt.Errorf("ACP 消息编号无效")
		}
	}
	return nil
}

// request 在握手和配置阶段不转发历史重放内容，也不批准任何反向操作。
func (c *acpClient) request(method string, params rpcFields, dest any) error {
	requestID, err := c.send(method, params)
	if err != nil {
		return err
	}
	for {
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case f, open := <-c.frames:
			if err := f.check(open); err != nil {
				return err
			}
			if f.Method == "" {
				return f.response(requestID, method, dest)
			}
			if f.Method == "session/update" && len(f.ID) == 0 {
				c.observeCommands(f.Params)
			}
			if len(f.ID) > 0 {
				if err := c.reject(f); err != nil {
					return err
				}
			}
		}
	}
}

// acpPrompt 将已校验的图文附件转换为 ACP 内容块，不引用本机临时文件。
func acpPrompt(session, prompt string, images []string) rpcFields {
	blocks := []rpcFields{{"type": "text", "text": prompt}}
	for _, url := range images {
		head, data, _ := strings.Cut(url, ",")
		mime := strings.TrimSuffix(strings.TrimPrefix(head, "data:"), ";base64")
		blocks = append(blocks, rpcFields{"type": "image", "mimeType": mime, "data": data})
	}
	return rpcFields{"sessionId": session, "prompt": blocks}
}
