// Package fakeapi is an in-process fake of the Anthropic Messages API and of
// the OpenAI-compatible Chat Completions API (streaming only). Tests point the
// real clients at it to exercise the production code path without
// credentials or network access. Both formats share one script queue, and
// OpenAI requests are normalised into the same Request shape so that the
// assertion helpers work for either.
package fakeapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

// ToolUse is a scripted tool call.
type ToolUse struct {
	ID    string
	Name  string
	Input any
}

// Reply is a scripted response.
type Reply struct {
	// HTTP error (when Status != 0 and != 200).
	Status       int
	ErrorType    string
	ErrorMessage string
	Headers      map[string]string
	// MidStreamError sends this error event after the first text chunk.
	MidStreamError string

	Model      string
	Text       string
	ToolUses   []ToolUse
	StopReason string // default: tool_use when ToolUses set, else end_turn
	InputToks  int64
	OutputToks int64
	// ChunkDelay slows streaming (to observe live edits).
	ChunkDelay time.Duration
}

// Request is a captured request body.
type Request struct {
	Model    string           `json:"model"`
	System   []map[string]any `json:"system"`
	Messages []map[string]any `json:"messages"`
	Tools    []map[string]any `json:"tools"`
	Raw      []byte           `json:"-"`
	Header   http.Header      `json:"-"`
	// Format is "anthropic" or "openai".
	Format string `json:"-"`
	// OpenAI holds the raw decoded body of an OpenAI-format request.
	OpenAI map[string]any `json:"-"`
}

// SystemText returns the concatenated system prompt.
func (r Request) SystemText() string {
	var sb strings.Builder
	for _, b := range r.System {
		if t, ok := b["text"].(string); ok {
			sb.WriteString(t)
		}
	}
	return sb.String()
}

// blockTexts extracts text from a message's content (string or blocks),
// including tool_result content.
func blockTexts(m map[string]any) []string {
	switch c := m["content"].(type) {
	case string:
		return []string{c}
	case []any:
		var out []string
		for _, b := range c {
			bm, _ := b.(map[string]any)
			if t, ok := bm["text"].(string); ok {
				out = append(out, t)
			}
			if bm["type"] == "tool_result" {
				switch rc := bm["content"].(type) {
				case string:
					out = append(out, rc)
				case []any:
					for _, x := range rc {
						if xm, ok := x.(map[string]any); ok {
							if t, ok := xm["text"].(string); ok {
								out = append(out, t)
							}
						}
					}
				}
			}
		}
		return out
	}
	return nil
}

// LastUserText returns the text of the last user message.
func (r Request) LastUserText() string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i]["role"] == "user" {
			return strings.Join(blockTexts(r.Messages[i]), "\n")
		}
	}
	return ""
}

// AllText returns every message's text joined (for assertions).
func (r Request) AllText() string {
	var parts []string
	for _, m := range r.Messages {
		parts = append(parts, blockTexts(m)...)
	}
	return strings.Join(parts, "\n")
}

// ToolNames lists the offered tool names.
func (r Request) ToolNames() []string {
	var out []string
	for _, t := range r.Tools {
		if n, ok := t["name"].(string); ok {
			out = append(out, n)
		}
	}
	return out
}

// HasToolResult reports whether the last user message carries tool results.
func (r Request) HasToolResult() bool {
	if len(r.Messages) == 0 {
		return false
	}
	last := r.Messages[len(r.Messages)-1]
	blocks, _ := last["content"].([]any)
	for _, b := range blocks {
		if bm, _ := b.(map[string]any); bm["type"] == "tool_result" {
			return true
		}
	}
	return false
}

// Server is the fake API.
type Server struct {
	*httptest.Server
	mu       sync.Mutex
	queue    []Reply
	handler  func(Request) Reply
	requests []Request
	nextID   int
}

// New starts a fake API. By default it answers with "echo: <last user text>".
func New() *Server {
	s := &Server{}
	s.handler = func(r Request) Reply { return Reply{Text: "echo: " + r.LastUserText()} }
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// Script queues replies served (FIFO) before the handler is consulted.
func (s *Server) Script(replies ...Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue = append(s.queue, replies...)
}

// SetHandler sets the dynamic handler used when the queue is empty.
func (s *Server) SetHandler(h func(Request) Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handler = h
}

// Requests returns a copy of every captured request.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	openai := strings.HasSuffix(r.URL.Path, "/chat/completions")
	if r.Method != http.MethodPost || (!openai && !strings.HasSuffix(r.URL.Path, "/v1/messages")) {
		http.Error(w, `{"type":"error","error":{"type":"not_found_error","message":"not found"}}`, http.StatusNotFound)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var req Request
	var err error
	if openai {
		req, err = parseOpenAI(raw)
	} else {
		err = json.Unmarshal(raw, &req)
		req.Format = "anthropic"
	}
	if err != nil {
		writeErr(w, 400, "invalid_request_error", err.Error(), nil)
		return
	}
	req.Raw, req.Header = raw, r.Header.Clone()

	s.mu.Lock()
	s.requests = append(s.requests, req)
	var reply Reply
	if len(s.queue) > 0 {
		reply, s.queue = s.queue[0], s.queue[1:]
	} else {
		reply = s.handler(req)
	}
	s.nextID++
	msgID := fmt.Sprintf("msg_fake_%d", s.nextID)
	s.mu.Unlock()

	if reply.Status != 0 && reply.Status != http.StatusOK {
		if openai {
			writeOpenAIErr(w, reply.Status, reply.ErrorType, reply.ErrorMessage, reply.Headers)
			return
		}
		writeErr(w, reply.Status, reply.ErrorType, reply.ErrorMessage, reply.Headers)
		return
	}
	if openai {
		s.streamOpenAI(w, req, reply, msgID)
		return
	}
	s.stream(w, req, reply, msgID)
}

func writeErr(w http.ResponseWriter, status int, typ, msg string, headers map[string]string) {
	if typ == "" {
		typ = "api_error"
	}
	for k, v := range headers {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("request-id", "req_fake_error")
	w.WriteHeader(status)
	b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": typ, "message": msg}})
	_, _ = w.Write(b)
}

func (s *Server) stream(w http.ResponseWriter, req Request, reply Reply, msgID string) {
	model := reply.Model
	if model == "" {
		model = req.Model
	}
	stop := reply.StopReason
	if stop == "" {
		stop = "end_turn"
		if len(reply.ToolUses) > 0 {
			stop = "tool_use"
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
	w.Header().Set("request-id", "req_"+msgID)
	flusher, _ := w.(http.Flusher)
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	send("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": msgID, "type": "message", "role": "assistant", "model": model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": in, "output_tokens": 1, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0},
	}})
	idx := 0
	if reply.Text != "" {
		send("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]any{"type": "text", "text": ""}})
		for i, chunk := range chunks(reply.Text, 12) {
			send("content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "text_delta", "text": chunk}})
			if i == 0 && reply.MidStreamError != "" {
				send("error", map[string]any{"type": "error", "error": map[string]any{"type": reply.MidStreamError, "message": "injected mid-stream error"}})
				return
			}
			if reply.ChunkDelay > 0 {
				time.Sleep(reply.ChunkDelay)
			}
		}
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	for i, tu := range reply.ToolUses {
		id := tu.ID
		if id == "" {
			id = fmt.Sprintf("toolu_%s_%d", msgID, i)
		}
		input, _ := json.Marshal(tu.Input)
		if tu.Input == nil {
			input = []byte("{}")
		}
		send("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]any{"type": "tool_use", "id": id, "name": tu.Name, "input": map[string]any{}}})
		send("content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": out}})
	send("message_stop", map[string]any{"type": "message_stop"})
}

func chunks(s string, n int) []string {
	var out []string
	r := []rune(s)
	for len(r) > 0 {
		k := min(n, len(r))
		out = append(out, string(r[:k]))
		r = r[k:]
	}
	return out
}
