package main

import (
	"encoding/json"
	"fmt"
	"time"
)

// observeCommands 记录会话初始化或切换配置时公布的命令，忽略历史消息与普通文本。
func (c *acpClient) observeCommands(params json.RawMessage) {
	var p struct {
		SessionID string
		Update    struct {
			SessionUpdate     string
			AvailableCommands []struct{ Name string }
		}
	}
	if json.Unmarshal(params, &p) != nil || p.Update.SessionUpdate != "available_commands_update" || p.SessionID == "" {
		return
	}
	c.commandsSession, c.compactAvailable = p.SessionID, false
	for _, cmd := range p.Update.AvailableCommands {
		if cmd.Name == "compact" {
			c.compactAvailable = true
			break
		}
	}
}

// requireCompact 等待指定会话实际声明压缩能力，避免不支持的客户端把命令作为普通消息执行。
func (c *acpClient) requireCompact(session string) error {
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for c.commandsSession != session {
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-timeout.C:
			return fmt.Errorf("Antigravity 未确认原生压缩能力，请检查 CLI 版本")
		case f, open := <-c.frames:
			if err := f.check(open); err != nil {
				return err
			}
			if len(f.ID) > 0 {
				if f.Method == "" {
					return fmt.Errorf("等待 Antigravity 压缩能力时收到意外响应")
				}
				if err := c.reject(f); err != nil {
					return err
				}
			} else if f.Method == "session/update" {
				c.observeCommands(f.Params)
			}
		}
	}
	if !c.compactAvailable {
		return fmt.Errorf("当前 Antigravity 会话未提供原生压缩")
	}
	return nil
}
