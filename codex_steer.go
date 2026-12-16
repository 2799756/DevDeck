package main

import (
	"context"
	"encoding/json"
	"fmt"
)

type steerInput struct {
	id           int64
	text         string
	block, label string
	images       []string
}

type steerResult struct {
	steerInput
	ready   bool
	problem string
}

// steerReader 单独读取通知，所有协议写入仍由轮次循环串行执行。
func (c *codexRPC) steerReader(ctx context.Context, q agentRequest, thread, turn string, emit func(agentEvent)) func() (codexFrame, error) {
	type packet struct {
		frame codexFrame
		err   error
	}
	frames := make(chan packet)
	go func() {
		for {
			f, err := c.read()
			select {
			case frames <- packet{f, err}:
			case <-ctx.Done():
				return
			}
			if err != nil || f.Method == "turn/completed" && completedTurn(f, thread, turn) {
				return
			}
		}
	}()
	var pending steerInput
	var requestID string
	emit(agentEvent{ID: q.ID, steering: &steerResult{ready: true}})
	return func() (codexFrame, error) {
		for {
			select {
			case <-ctx.Done():
				return codexFrame{}, ctx.Err()
			case msg := <-q.steer:
				requestID = fmt.Sprintf("steer-%d", msg.id)
				pending = msg
				params := rpcFields{"threadId": thread, "expectedTurnId": turn, "input": codexInput(msg.block+msg.text, msg.images)}
				if err := c.out.Encode(rpcFields{"id": requestID, "method": "turn/steer", "params": params}); err != nil {
					return codexFrame{}, fmt.Errorf("发送引导失败：%w", err)
				}
			case p := <-frames:
				f := p.frame
				if pending.id == 0 || f.Method != "" || string(f.ID) != fmt.Sprintf("%q", requestID) {
					return f, p.err
				}
				var result struct{ TurnID string }
				ack := steerResult{steerInput: pending, ready: true}
				if f.Error != nil {
					ack.problem = "引导失败：" + activityText(f.Error.Message, 512)
				} else if json.Unmarshal(f.Result, &result) != nil || result.TurnID != turn {
					ack.problem = "引导未获当前轮次确认"
				}
				pending = steerInput{}
				emit(agentEvent{ID: q.ID, steering: &ack})
			}
		}
	}
}

// completedTurn 避免读取已完成轮次的下一帧而阻塞管道关闭。
func completedTurn(f codexFrame, thread, turn string) bool {
	var p struct {
		ThreadID string
		Turn     struct{ ID string }
	}
	return json.Unmarshal(f.Params, &p) == nil && p.ThreadID == thread && p.Turn.ID == turn
}
