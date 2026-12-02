package pii

import (
	"context"

	"github.com/Edu963/kith/internal/llm"
)

// Client wraps an llm.Client for one-shot calls (memory updates, the
// ambient gate): it redacts every text and tool-result block of the request
// with a fresh session and restores placeholders in the response text.
type Client struct {
	Inner  llm.Client
	Filter Filter
	// OnError is called when redaction fails (metrics).
	OnError func()
}

// Stream implements llm.Client.
func (c *Client) Stream(ctx context.Context, req llm.Request, onText func(string)) (*llm.Response, error) {
	if c.Filter == nil || !c.Filter.Enabled() {
		return c.Inner.Stream(ctx, req, onText)
	}
	sess := NewSession(c.Filter)
	msgs := make([]llm.Message, len(req.Messages))
	for i, m := range req.Messages {
		if m.Native != nil && m.Role == "assistant" {
			msgs[i] = m
			continue
		}
		nm := llm.Message{Role: m.Role, Blocks: make([]llm.Block, len(m.Blocks))}
		for j, b := range m.Blocks {
			var err error
			switch b.Type {
			case llm.BlockText:
				b.Text, err = sess.Redact(ctx, b.Text)
			case llm.BlockToolResult:
				b.Result, err = sess.Redact(ctx, b.Result)
			}
			if err != nil {
				if c.OnError != nil {
					c.OnError()
				}
				return nil, err
			}
			nm.Blocks[j] = b
		}
		msgs[i] = nm
	}
	req.Messages = msgs
	wrapped := onText
	if onText != nil {
		wrapped = func(string) {} // partial text may contain half placeholders; callers of one-shot calls don't stream
	}
	resp, err := c.Inner.Stream(ctx, req, wrapped)
	if err != nil {
		return resp, err
	}
	for i, b := range resp.Blocks {
		if b.Type == llm.BlockText {
			resp.Blocks[i].Text = sess.Restore(ctx, b.Text)
		}
	}
	return resp, nil
}
