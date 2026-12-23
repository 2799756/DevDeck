package main

import (
	"context"
	"encoding/json"
	"errors"
)

// callWithSecret 对显式启用保险箱的 API 消息执行一次工具交互，结果仅回传到原账号。
func (a relayAccount) callWithSecret(ctx context.Context, path string, payload rpcFields, out any) (tokenCount, error) {
	var usage tokenCount
	if a.grant == nil {
		return usage, a.call(ctx, path, payload, out)
	}
	tool := secretTool()
	props := tool.InputSchema["properties"].(map[string]any)
	props["mode"] = rpcFields{"type": "string", "enum": []string{"https"}}
	desc := "通过 DevDeck 保险箱请求用户授权一次 HTTPS 代调，严禁要求用户在聊天中填写密钥。每次仅能调用一次。"
	fn := rpcFields{"name": tool.Name, "description": desc, "parameters": tool.InputSchema}
	switch a.Protocol {
	case "messages":
		payload["tools"] = []rpcFields{{"name": tool.Name, "description": desc, "input_schema": tool.InputSchema}}
	case "responses":
		fn["type"] = "function"
		fn["strict"] = false
		payload["tools"] = []rpcFields{fn}
	default:
		payload["tools"] = []rpcFields{{"type": "function", "function": fn}}
	}
	var raw json.RawMessage
	if err := a.call(ctx, path, payload, &raw); err != nil {
		return usage, err
	}
	var reply struct {
		Choices []struct {
			Message struct {
				Calls []struct {
					ID       string
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
		}
		Content []struct {
			Type, ID, Name string
			Input          json.RawMessage
		}
		Output []struct {
			Type, Name, Arguments string
			CallID                string `json:"call_id"`
		}
		Usage struct {
			Input      int64 `json:"input_tokens"`
			Output     int64 `json:"output_tokens"`
			Prompt     int64 `json:"prompt_tokens"`
			Completion int64 `json:"completion_tokens"`
			Total      int64 `json:"total_tokens"`
		}
	}
	invalid := errors.New("API 工具请求格式无效或一次请求了多个操作")
	if json.Unmarshal(raw, &reply) != nil {
		return usage, invalid
	}
	var id, name string
	var args json.RawMessage
	count := 0
	switch a.Protocol {
	case "messages":
		for _, b := range reply.Content {
			if b.Type == "tool_use" {
				count++
				id, name, args = b.ID, b.Name, b.Input
			}
		}
	case "responses":
		for _, b := range reply.Output {
			if b.Type == "function_call" {
				count++
				id, name, args = b.CallID, b.Name, json.RawMessage(b.Arguments)
			}
		}
	default:
		if len(reply.Choices) > 0 {
			for _, b := range reply.Choices[0].Message.Calls {
				count++
				id, name, args = b.ID, b.Function.Name, json.RawMessage(b.Function.Arguments)
			}
		}
	}
	if count == 0 {
		return usage, json.Unmarshal(raw, out)
	}
	if count != 1 || name != tool.Name || id == "" || len(id) > 256 {
		return usage, invalid
	}
	u := reply.Usage
	usage.Input = max(u.Input, u.Prompt)
	usage.Output = max(u.Output, u.Completion)
	usage.Total = max(u.Total, usage.Input+usage.Output)
	result, err := a.grant(ctx, args)
	if err != nil {
		return usage, err
	}
	// 不向后续请求提供工具，避免自动重试或循环授权。
	delete(payload, "tools")
	switch a.Protocol {
	case "responses":
		var original struct{ Output []json.RawMessage }
		if json.Unmarshal(raw, &original) != nil {
			return usage, invalid
		}
		input := []any{rpcFields{"role": "user", "content": payload["input"]}}
		for _, item := range original.Output {
			input = append(input, item)
		}
		payload["input"] = append(input, rpcFields{"type": "function_call_output", "call_id": id, "output": result})
	case "messages":
		payload["messages"] = append(payload["messages"].([]rpcFields),
			rpcFields{"role": "assistant", "content": []rpcFields{{"type": "tool_use", "name": name, "id": id, "input": args}}},
			rpcFields{"role": "user", "content": []rpcFields{{"type": "tool_result", "tool_use_id": id, "content": result}}})
	default:
		payload["messages"] = append(payload["messages"].([]rpcFields),
			rpcFields{"role": "assistant", "tool_calls": []rpcFields{{"id": id, "type": "function", "function": rpcFields{"name": name, "arguments": string(args)}}}},
			rpcFields{"role": "tool", "tool_call_id": id, "content": result})
	}
	if err := a.call(ctx, path, payload, out); err != nil {
		return usage, errors.New("接口已调用，原模型未能处理结果。请勿重复执行写操作")
	}
	return usage, nil
}
