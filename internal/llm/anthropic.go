package llm

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/Edu963/kith/internal/config"
)

// AnthropicOptions configures the Anthropic client.
type AnthropicOptions struct {
	APIKey     config.Secret
	BaseURL    string
	MaxRetries int
	// RefusalFallback enables server-side fallback (beta) when the model
	// declines a request. Applied only to requests with Request.Fallback set.
	RefusalFallback bool
	// BaseBackoff is the first retry delay (default 1s; tests use less).
	BaseBackoff time.Duration
	// RequestTimeout bounds one streamed attempt (0 = no limit).
	RequestTimeout time.Duration
	HTTPClient     *http.Client
	Log            *slog.Logger
}

// Anthropic implements Client with the official Go SDK (beta Messages API).
type Anthropic struct {
	client anthropic.Client
	opts   AnthropicOptions
}

// NewAnthropic builds the client. The SDK's own retries are disabled: Stream
// retries the whole streamed call itself (including mid-stream failures).
func NewAnthropic(o AnthropicOptions) *Anthropic {
	if o.BaseBackoff == 0 {
		o.BaseBackoff = time.Second
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	opts := []option.RequestOption{option.WithMaxRetries(0)}
	if !o.APIKey.Empty() {
		opts = append(opts, option.WithAPIKey(o.APIKey.Reveal()))
	}
	if o.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(o.BaseURL))
	}
	if o.HTTPClient != nil {
		opts = append(opts, option.WithHTTPClient(o.HTTPClient))
	}
	return &Anthropic{client: anthropic.NewClient(opts...), opts: o}
}

// Stream sends req with streaming and retries retryable failures with
// exponential backoff (honouring Retry-After), as long as no text has been
// emitted to the caller yet.
func (a *Anthropic) Stream(ctx context.Context, req Request, onText func(string)) (*Response, error) {
	params, err := a.buildParams(req)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 0; attempt <= a.opts.MaxRetries; attempt++ {
		emitted := false
		wrapped := func(d string) {
			emitted = true
			if onText != nil {
				onText(d)
			}
		}
		resp, err := a.streamOnce(ctx, params, wrapped)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if emitted || !IsRetryable(err) || attempt == a.opts.MaxRetries || ctx.Err() != nil {
			break
		}
		delay := a.backoff(attempt, err)
		a.opts.Log.Warn("model call failed; retrying", "attempt", attempt+1, "retry_in", delay.String(), "err", err)
		select {
		case <-ctx.Done():
			return nil, errors.Join(lastErr, ctx.Err())
		case <-time.After(delay):
		}
	}
	return nil, lastErr
}

type retryAfterError struct {
	error
	after time.Duration
}

func (e *retryAfterError) Unwrap() error { return e.error }

func (a *Anthropic) backoff(attempt int, err error) time.Duration {
	var ra *retryAfterError
	if errors.As(err, &ra) && ra.after > 0 {
		return min(ra.after, 2*time.Minute)
	}
	d := a.opts.BaseBackoff << attempt
	jitter := time.Duration(rand.Int64N(int64(d)/4 + 1)) //nolint:gosec // jitter, not security
	return min(d+jitter, 60*time.Second)
}

func (a *Anthropic) streamOnce(ctx context.Context, params anthropic.BetaMessageNewParams, onText func(string)) (*Response, error) {
	if a.opts.RequestTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, a.opts.RequestTimeout)
		defer cancel()
	}
	stream := a.client.Beta.Messages.NewStreaming(ctx, params)
	defer stream.Close()
	var msg anthropic.BetaMessage
	for stream.Next() {
		ev := stream.Current()
		if err := msg.Accumulate(ev); err != nil {
			return nil, err
		}
		if d, ok := ev.AsAny().(anthropic.BetaRawContentBlockDeltaEvent); ok {
			if td, ok := d.Delta.AsAny().(anthropic.BetaTextDelta); ok {
				onText(td.Text)
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, convertError(err)
	}
	return convertMessage(&msg), nil
}

func convertError(err error) error {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) {
		return err
	}
	out := &APIError{Status: apiErr.StatusCode, Type: string(apiErr.Type()), Message: apiErr.Message, RequestID: apiErr.RequestID}
	if out.Message == "" {
		out.Message = http.StatusText(apiErr.StatusCode)
	}
	if apiErr.Response != nil {
		if s := apiErr.Response.Header.Get("Retry-After"); s != "" {
			if secs, perr := strconv.Atoi(s); perr == nil {
				return &retryAfterError{error: out, after: time.Duration(secs) * time.Second}
			}
		}
	}
	return out
}

func convertMessage(msg *anthropic.BetaMessage) *Response {
	resp := &Response{
		Model:      msg.Model,
		StopReason: string(msg.StopReason),
		Native:     msg.ToParam(),
		Usage: Usage{
			InputTokens:      msg.Usage.InputTokens,
			OutputTokens:     msg.Usage.OutputTokens,
			CacheReadTokens:  msg.Usage.CacheReadInputTokens,
			CacheWriteTokens: msg.Usage.CacheCreationInputTokens,
		},
	}
	for _, b := range msg.Content {
		switch b.Type {
		case "text":
			resp.Blocks = append(resp.Blocks, Block{Type: BlockText, Text: b.Text})
		case "tool_use":
			resp.Blocks = append(resp.Blocks, Block{Type: BlockToolUse, ToolUseID: b.ID, ToolName: b.Name, Input: b.Input})
		case "fallback":
			// A fallback model took over; text from the declining model is superseded.
			resp.Blocks = nil
		}
	}
	return resp
}

func (a *Anthropic) buildParams(req Request) (anthropic.BetaMessageNewParams, error) {
	p := anthropic.BetaMessageNewParams{
		Model:        req.Model,
		MaxTokens:    req.MaxTokens,
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
	}
	if req.System != "" {
		p.System = []anthropic.BetaTextBlockParam{{Text: req.System, CacheControl: anthropic.NewBetaCacheControlEphemeralParam()}}
	}
	if req.Effort != "" {
		p.OutputConfig.Effort = anthropic.BetaOutputConfigEffort(req.Effort)
	}
	if len(req.JSONSchema) > 0 {
		p.OutputConfig.Format = anthropic.BetaJSONOutputFormatParam{Schema: req.JSONSchema}
	}
	if a.opts.RefusalFallback && req.Fallback {
		p.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
		p.Betas = append(p.Betas, anthropic.AnthropicBetaServerSideFallback2026_07_01)
	}
	for _, t := range req.Tools {
		schema, err := toolSchema(t.InputSchema)
		if err != nil {
			return p, err
		}
		tp := anthropic.BetaToolParam{Name: t.Name, InputSchema: schema}
		if t.Description != "" {
			tp.Description = anthropic.String(t.Description)
		}
		p.Tools = append(p.Tools, anthropic.BetaToolUnionParam{OfTool: &tp})
	}
	for _, m := range req.Messages {
		p.Messages = append(p.Messages, toParam(m))
	}
	return p, nil
}

func toolSchema(raw json.RawMessage) (anthropic.BetaToolInputSchemaParam, error) {
	var out anthropic.BetaToolInputSchemaParam
	if len(raw) == 0 {
		out.Properties = map[string]any{}
		return out, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return out, err
	}
	out.Properties = m["properties"]
	if out.Properties == nil {
		out.Properties = map[string]any{}
	}
	if req, ok := m["required"].([]any); ok {
		for _, r := range req {
			if s, ok := r.(string); ok {
				out.Required = append(out.Required, s)
			}
		}
	}
	delete(m, "properties")
	delete(m, "required")
	delete(m, "type")
	if len(m) > 0 {
		out.ExtraFields = m
	}
	return out, nil
}

func toParam(m Message) anthropic.BetaMessageParam {
	if native, ok := m.Native.(anthropic.BetaMessageParam); ok {
		return native
	}
	var blocks []anthropic.BetaContentBlockParamUnion
	for _, b := range m.Blocks {
		switch b.Type {
		case BlockText:
			if b.Text != "" {
				blocks = append(blocks, anthropic.NewBetaTextBlock(b.Text))
			}
		case BlockToolUse:
			input := b.Input
			if len(input) == 0 {
				input = json.RawMessage(`{}`)
			}
			blocks = append(blocks, anthropic.BetaContentBlockParamUnion{OfToolUse: &anthropic.BetaToolUseBlockParam{ID: b.ToolUseID, Name: b.ToolName, Input: input}})
		case BlockToolResult:
			blocks = append(blocks, anthropic.NewBetaToolResultBlock(b.ToolUseID, b.Result, b.IsError))
		}
	}
	if m.Role == "assistant" {
		return anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{Content: blocks}}
	}
	return anthropic.NewBetaUserMessage(blocks...)
}

var _ Client = (*Anthropic)(nil)
