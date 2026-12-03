package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/Edu963/kith/internal/config"
)

// Structured-output modes for OpenAI-compatible servers.
const (
	StructuredJSONSchema = "json_schema" // response_format with a JSON Schema
	StructuredJSONObject = "json_object" // response_format JSON mode, schema in the prompt
	StructuredPrompt     = "prompt"      // schema in the prompt only
)

// OpenAIOptions configures the OpenAI-compatible client.
type OpenAIOptions struct {
	// BaseURL includes the API version path, e.g. http://localhost:11434/v1.
	BaseURL        string
	APIKey         config.Secret // optional; sent as a bearer token
	MaxRetries     int
	BaseBackoff    time.Duration // first retry delay (default 1s)
	RequestTimeout time.Duration // per streamed attempt (0 = no limit)
	// StructuredOutput is one of the Structured* modes (default json_schema).
	StructuredOutput string
	// StripThinking removes <think>…</think> reasoning that some local
	// models put inline in their answer.
	StripThinking bool
	HTTPClient    *http.Client
	Log           *slog.Logger
}

// OpenAI implements Client against the OpenAI-compatible Chat Completions
// API (/chat/completions with streaming), as served by Ollama, vLLM,
// LM Studio, llama.cpp, LocalAI, LiteLLM and most company AI gateways.
//
// Anthropic-only request features (prompt caching, effort, the refusal
// fallback) are not sent; everything kith needs (streaming, tool calls,
// JSON answers, usage) maps onto the common subset.
type OpenAI struct {
	opts OpenAIOptions
	http *http.Client
}

// NewOpenAI builds the client.
func NewOpenAI(o OpenAIOptions) *OpenAI {
	if o.BaseBackoff == 0 {
		o.BaseBackoff = time.Second
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.StructuredOutput == "" {
		o.StructuredOutput = StructuredJSONSchema
	}
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	hc := o.HTTPClient
	if hc == nil {
		hc = &http.Client{}
	}
	return &OpenAI{opts: o, http: hc}
}

// Stream sends req with streaming, retrying retryable failures while no text
// has been shown yet.
func (c *OpenAI) Stream(ctx context.Context, req Request, onText func(string)) (*Response, error) {
	body, err := c.buildBody(req)
	if err != nil {
		return nil, err
	}
	var offered map[string]bool
	if len(req.Tools) > 0 {
		offered = make(map[string]bool, len(req.Tools))
		for _, t := range req.Tools {
			offered[t.Name] = true
		}
	}
	return withRetry(ctx, retryPolicy{max: c.opts.MaxRetries, base: c.opts.BaseBackoff, log: c.opts.Log}, onText,
		func(ctx context.Context, emit func(string)) (*Response, error) {
			return c.streamOnce(ctx, body, offered, emit)
		})
}

// --- request ---

type oaMessage struct {
	Role       string       `json:"role"`
	Content    *string      `json:"content"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
}

type oaToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func strPtr(s string) *string { return &s }

// schemaInstruction is appended to the system prompt when JSON is requested,
// so that models without native structured output still know the shape.
func schemaInstruction(schema json.RawMessage) string {
	return "\n\n# Output format\nAnswer with a single JSON object and nothing else (no prose, no code fences). It must match this JSON Schema:\n" + string(schema)
}

func (c *OpenAI) buildBody(req Request) ([]byte, error) {
	system := req.System
	if len(req.JSONSchema) > 0 {
		system += schemaInstruction(req.JSONSchema)
	}
	var msgs []oaMessage
	if system != "" {
		msgs = append(msgs, oaMessage{Role: "system", Content: strPtr(system)})
	}
	for _, m := range req.Messages {
		msgs = append(msgs, toOpenAIMessages(m)...)
	}
	body := map[string]any{
		"model":          req.Model,
		"messages":       msgs,
		"max_tokens":     req.MaxTokens,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			var params any = map[string]any{"type": "object", "properties": map[string]any{}}
			if len(t.InputSchema) > 0 {
				params = t.InputSchema
			}
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": params,
			}})
		}
		body["tools"] = tools
	}
	if len(req.JSONSchema) > 0 {
		switch c.opts.StructuredOutput {
		case StructuredJSONSchema:
			body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{
				"name": "kith_output", "schema": req.JSONSchema, "strict": true,
			}}
		case StructuredJSONObject:
			body["response_format"] = map[string]any{"type": "json_object"}
		}
	}
	return json.Marshal(body)
}

// toOpenAIMessages maps one neutral message. Tool results become "tool"
// messages, which must directly follow the assistant turn that called the
// tools, so they are emitted before any text in the same user turn.
func toOpenAIMessages(m Message) []oaMessage {
	if m.Role == "assistant" {
		out := oaMessage{Role: "assistant"}
		var text strings.Builder
		for _, b := range m.Blocks {
			switch b.Type {
			case BlockText:
				text.WriteString(b.Text)
			case BlockToolUse:
				tc := oaToolCall{ID: b.ToolUseID, Type: "function"}
				tc.Function.Name = b.ToolName
				tc.Function.Arguments = string(b.Input)
				if tc.Function.Arguments == "" {
					tc.Function.Arguments = "{}"
				}
				out.ToolCalls = append(out.ToolCalls, tc)
			}
		}
		if text.Len() > 0 || len(out.ToolCalls) == 0 {
			out.Content = strPtr(text.String())
		}
		return []oaMessage{out}
	}
	var out []oaMessage
	var text []string
	for _, b := range m.Blocks {
		switch b.Type {
		case BlockToolResult:
			content := b.Result
			if b.IsError {
				content = "Error: " + content
			}
			out = append(out, oaMessage{Role: "tool", ToolCallID: b.ToolUseID, Content: strPtr(content)})
		case BlockText:
			text = append(text, b.Text)
		}
	}
	if len(text) > 0 {
		out = append(out, oaMessage{Role: "user", Content: strPtr(strings.Join(text, "\n\n"))})
	}
	return out
}

// --- response ---

type oaChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			Refusal   string `json:"refusal"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int64 `json:"prompt_tokens"`
		CompletionTokens    int64 `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error json.RawMessage `json:"error"`
}

type pendingCall struct {
	id, name string
	args     strings.Builder
}

func (c *OpenAI) streamOnce(ctx context.Context, body []byte, offered map[string]bool, onText func(string)) (*Response, error) {
	if c.opts.RequestTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.opts.RequestTimeout)
		defer cancel()
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.opts.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "text/event-stream")
	if !c.opts.APIKey.Empty() {
		hreq.Header.Set("Authorization", "Bearer "+c.opts.APIKey.Reveal())
	}
	resp, err := c.http.Do(hreq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	reqID := resp.Header.Get("x-request-id")
	if resp.StatusCode != http.StatusOK {
		return nil, withRetryAfter(readOpenAIError(resp, reqID), resp.Header)
	}

	out := &Response{RequestID: reqID}
	var (
		text   strings.Builder
		finish string
		refuse bool
		calls  = map[int]*pendingCall{}
		filter = newThinkFilter(c.opts.StripThinking)
	)
	// While tools are offered, text that starts like JSON is held back in
	// case it is a tool call written as text (see texttools.go).
	sniff := passThrough
	if len(offered) > 0 {
		sniff = undecided
	}
	shown := 0 // bytes of text already passed to onText
	emit := func(s string) {
		if s == "" {
			return
		}
		text.WriteString(s)
		if sniff == undecided {
			sniff = sniffToolText(text.String())
		}
		if sniff == passThrough {
			onText(text.String()[shown:])
			shown = text.Len()
		}
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	done := false
	for !done && sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			done = true
			break
		}
		var ch oaChunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return nil, fmt.Errorf("decode stream chunk: %w", err)
		}
		if len(ch.Error) > 0 && string(ch.Error) != "null" {
			return nil, &APIError{Status: 500, Type: "stream_error", Message: errorMessage(ch.Error), RequestID: reqID}
		}
		if ch.Model != "" {
			out.Model = ch.Model
		}
		if ch.Usage != nil {
			out.Usage.InputTokens = ch.Usage.PromptTokens
			out.Usage.OutputTokens = ch.Usage.CompletionTokens
			if d := ch.Usage.PromptTokensDetails; d != nil && d.CachedTokens > 0 && d.CachedTokens <= ch.Usage.PromptTokens {
				out.Usage.CacheReadTokens = d.CachedTokens
				out.Usage.InputTokens -= d.CachedTokens
			}
		}
		for _, choice := range ch.Choices {
			emit(filter.push(choice.Delta.Content))
			if choice.Delta.Refusal != "" {
				refuse = true
				emit(choice.Delta.Refusal)
			}
			for _, tc := range choice.Delta.ToolCalls {
				p := calls[tc.Index]
				if p == nil {
					p = &pendingCall{}
					calls[tc.Index] = p
				}
				if tc.ID != "" {
					p.id = tc.ID
				}
				if tc.Function.Name != "" {
					p.name = tc.Function.Name
				}
				p.args.WriteString(tc.Function.Arguments)
			}
			if choice.FinishReason != "" {
				finish = choice.FinishReason
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if !done && finish == "" {
		return nil, &APIError{Status: 502, Type: "stream_error", Message: "stream ended early", RequestID: reqID}
	}
	emit(filter.flush())

	if len(calls) == 0 && sniff != passThrough && text.Len() > 0 {
		if uses := parseTextToolCalls(text.String(), offered); uses != nil {
			c.opts.Log.Debug("model wrote its tool call as text; treating it as a tool call", "tools", len(uses))
			out.Blocks = uses
			out.StopReason = StopToolUse
			return out, nil
		}
	}
	if shown < text.Len() {
		onText(text.String()[shown:])
	}
	if t := text.String(); t != "" {
		out.Blocks = append(out.Blocks, Block{Type: BlockText, Text: t})
	}
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for n, i := range idx {
		p := calls[i]
		args := strings.TrimSpace(p.args.String())
		if args == "" {
			args = "{}"
		}
		if !json.Valid([]byte(args)) {
			// Hand the model a parse error instead of failing the task: the
			// agent loop reports invalid input back as a tool error.
			args = fmt.Sprintf(`{"_invalid_arguments":%q}`, args)
		}
		id := p.id
		if id == "" {
			id = fmt.Sprintf("call_%d", n)
		}
		out.Blocks = append(out.Blocks, Block{Type: BlockToolUse, ToolUseID: id, ToolName: p.name, Input: json.RawMessage(args)})
	}

	switch {
	case refuse || finish == "content_filter":
		out.StopReason = StopRefusal
	case len(calls) > 0:
		// Some servers report "stop" even when they return tool calls.
		out.StopReason = StopToolUse
	case finish == "length":
		out.StopReason = StopMaxTokens
	default:
		out.StopReason = StopEndTurn
	}
	return out, nil
}

func readOpenAIError(resp *http.Response, reqID string) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	e := &APIError{Status: resp.StatusCode, Type: "api_error", RequestID: reqID}
	var body struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil && len(body.Error) > 0 {
		e.Message = errorMessage(body.Error)
		var typed struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(body.Error, &typed) == nil && typed.Type != "" {
			e.Type = typed.Type
		}
	}
	if e.Message == "" {
		e.Message = strings.TrimSpace(string(raw))
		if len(e.Message) > 300 {
			e.Message = e.Message[:300] + "…"
		}
	}
	if e.Message == "" {
		e.Message = http.StatusText(resp.StatusCode)
	}
	return e
}

// errorMessage reads {"message": …} or a bare string (Ollama).
func errorMessage(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Message != "" {
		return obj.Message
	}
	return string(raw)
}

// --- <think> stripping ---

const (
	thinkOpen  = "<think>"
	thinkClose = "</think>"
)

// thinkFilter removes <think>…</think> spans from a stream of deltas, even
// when a tag is split across deltas. Text that might be the start of a tag is
// held back until the next delta decides it.
type thinkFilter struct {
	enabled bool
	inside  bool
	held    string
	// trimNL drops newlines right after </think>, even across deltas.
	trimNL bool
}

func newThinkFilter(enabled bool) *thinkFilter { return &thinkFilter{enabled: enabled} }

func (f *thinkFilter) push(s string) string {
	if !f.enabled {
		return s
	}
	buf := f.held + s
	f.held = ""
	var out strings.Builder
	for buf != "" {
		if f.trimNL && !f.inside {
			buf = strings.TrimLeft(buf, "\r\n")
			if buf == "" {
				break
			}
			f.trimNL = false
		}
		tag := thinkOpen
		if f.inside {
			tag = thinkClose
		}
		if i := strings.Index(buf, tag); i >= 0 {
			if !f.inside {
				out.WriteString(buf[:i])
			}
			buf = buf[i+len(tag):]
			f.inside = !f.inside
			// Drop the blank line models usually put after </think>.
			f.trimNL = !f.inside
			continue
		}
		keep := partialSuffix(buf, tag)
		if !f.inside {
			out.WriteString(buf[:len(buf)-keep])
		}
		f.held = buf[len(buf)-keep:]
		buf = ""
	}
	return out.String()
}

// flush returns held-back text at the end of the stream. An unterminated
// <think> block is dropped.
func (f *thinkFilter) flush() string {
	if !f.enabled || f.inside {
		return ""
	}
	s := f.held
	f.held = ""
	return s
}

// partialSuffix is the length of the longest suffix of s that is a proper
// prefix of tag.
func partialSuffix(s, tag string) int {
	for n := min(len(s), len(tag)-1); n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}
