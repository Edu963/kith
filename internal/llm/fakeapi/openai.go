package fakeapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// parseOpenAI decodes a Chat Completions request and normalises it into the
// Anthropic-shaped Request used by the assertion helpers: the system message
// becomes System, tool messages become user tool_result blocks, and function
// tools are listed by name.
func parseOpenAI(raw []byte) (Request, error) {
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return Request{}, err
	}
	req := Request{Format: "openai", OpenAI: body}
	req.Model, _ = body["model"].(string)
	msgs, _ := body["messages"].([]any)
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		role, _ := mm["role"].(string)
		switch role {
		case "system", "developer":
			if t, ok := mm["content"].(string); ok {
				req.System = append(req.System, map[string]any{"type": "text", "text": t})
			}
		case "tool":
			block := map[string]any{"type": "tool_result", "tool_use_id": mm["tool_call_id"], "content": mm["content"]}
			// Consecutive tool messages fold into one user turn, as in the
			// Anthropic format.
			if n := len(req.Messages); n > 0 && req.Messages[n-1]["role"] == "user" {
				if blocks, ok := req.Messages[n-1]["content"].([]any); ok {
					req.Messages[n-1]["content"] = append(blocks, block)
					continue
				}
			}
			req.Messages = append(req.Messages, map[string]any{"role": "user", "content": []any{block}})
		default:
			req.Messages = append(req.Messages, map[string]any{"role": role, "content": mm["content"], "tool_calls": mm["tool_calls"]})
		}
	}
	tools, _ := body["tools"].([]any)
	for _, t := range tools {
		tm, _ := t.(map[string]any)
		fn, _ := tm["function"].(map[string]any)
		req.Tools = append(req.Tools, map[string]any{"name": fn["name"], "description": fn["description"], "input_schema": fn["parameters"]})
	}
	return req, nil
}

func writeOpenAIErr(w http.ResponseWriter, status int, typ, msg string, headers map[string]string) {
	if typ == "" {
		typ = "server_error"
	}
	for k, v := range headers {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("x-request-id", "req_fake_error")
	w.WriteHeader(status)
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"type": typ, "message": msg}})
	_, _ = w.Write(b)
}

func (s *Server) streamOpenAI(w http.ResponseWriter, req Request, reply Reply, msgID string) {
	model := reply.Model
	if model == "" {
		model = req.Model
	}
	finish := map[string]string{"end_turn": "stop", "tool_use": "tool_calls", "max_tokens": "length", "refusal": "content_filter"}[reply.StopReason]
	if finish == "" {
		finish = "stop"
		if len(reply.ToolUses) > 0 {
			finish = "tool_calls"
		}
	}
	in, out := reply.InputToks, reply.OutputToks
	if in == 0 {
		in = int64(len(req.Raw)/4 + 1)
	}
	if out == 0 {
		out = int64(len(reply.Text)/4 + 1)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("x-request-id", "req_"+msgID)
	flusher, _ := w.(http.Flusher)
	created := time.Now().Unix()
	send := func(delta map[string]any, finishReason any) {
		chunk := map[string]any{
			"id": "chatcmpl-" + msgID, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finishReason}},
		}
		b, _ := json.Marshal(chunk)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	send(map[string]any{"role": "assistant", "content": ""}, nil)
	for i, chunk := range chunks(reply.Text, 12) {
		send(map[string]any{"content": chunk}, nil)
		if i == 0 && reply.MidStreamError != "" {
			b, _ := json.Marshal(map[string]any{"error": map[string]any{"type": reply.MidStreamError, "message": "injected mid-stream error"}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			return
		}
		if reply.ChunkDelay > 0 {
			time.Sleep(reply.ChunkDelay)
		}
	}
	for i, tu := range reply.ToolUses {
		id := tu.ID
		if id == "" {
			id = fmt.Sprintf("call_%s_%d", msgID, i)
		}
		input, _ := json.Marshal(tu.Input)
		if tu.Input == nil {
			input = []byte("{}")
		}
		// Arguments arrive in two pieces to exercise accumulation.
		half := len(input) / 2
		send(map[string]any{"tool_calls": []any{map[string]any{"index": i, "id": id, "type": "function",
			"function": map[string]any{"name": tu.Name, "arguments": string(input[:half])}}}}, nil)
		send(map[string]any{"tool_calls": []any{map[string]any{"index": i,
			"function": map[string]any{"arguments": string(input[half:])}}}}, nil)
	}
	send(map[string]any{}, finish)
	// Final usage chunk (stream_options.include_usage).
	usage := map[string]any{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out}
	b, _ := json.Marshal(map[string]any{"id": "chatcmpl-" + msgID, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []any{}, "usage": usage})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
	if flusher != nil {
		flusher.Flush()
	}
}
