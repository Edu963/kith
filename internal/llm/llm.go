// Package llm is kith's model-provider abstraction. The agent works with the
// neutral types here; anthropic.go maps them onto the Anthropic SDK.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// Block types.
const (
	BlockText       = "text"
	BlockToolUse    = "tool_use"
	BlockToolResult = "tool_result"
)

// Block is one content block.
type Block struct {
	Type string

	Text string // text

	ToolUseID string          // tool_use, tool_result
	ToolName  string          // tool_use
	Input     json.RawMessage // tool_use

	Result  string // tool_result
	IsError bool   // tool_result
}

// Message is one conversation turn.
type Message struct {
	Role   string // "user" or "assistant"
	Blocks []Block
	// Native is the provider's own representation of an assistant turn,
	// replayed unchanged on the next request so that thinking blocks and
	// signatures survive tool loops. Providers that don't need it ignore it.
	Native any
}

// UserText builds a user message with one text block.
func UserText(text string) Message {
	return Message{Role: "user", Blocks: []Block{{Type: BlockText, Text: text}}}
}

// Tool is a tool definition offered to the model.
type Tool struct {
	Name        string
	Description string
	InputSchema json.RawMessage // JSON Schema object
}

// Request is one model call.
type Request struct {
	Model     string
	System    string // stable instructions; cached
	Messages  []Message
	Tools     []Tool
	MaxTokens int64
	Effort    string // low|medium|high|xhigh|max; "" = model default
	// JSONSchema, when set, asks for structured output matching the schema.
	JSONSchema json.RawMessage
	// Fallback allows a server-side fallback model on refusal (if enabled).
	Fallback bool
	// Purpose labels the call for metrics and usage ("task", "memory", …).
	Purpose string
}

// Usage counts tokens for one call.
type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// Total sums every kind of token.
func (u Usage) Total() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// Add accumulates another usage.
func (u *Usage) Add(o Usage) {
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
	u.CacheReadTokens += o.CacheReadTokens
	u.CacheWriteTokens += o.CacheWriteTokens
}

// Stop reasons.
const (
	StopEndTurn   = "end_turn"
	StopToolUse   = "tool_use"
	StopMaxTokens = "max_tokens"
	StopRefusal   = "refusal"
	StopPauseTurn = "pause_turn"
)

// Response is the model's reply.
type Response struct {
	Model      string // model that actually served the request (may be a fallback)
	StopReason string
	Blocks     []Block
	Native     any // provider's assistant message, for replay
	Usage      Usage
	RequestID  string
}

// Text concatenates the text blocks.
func (r *Response) Text() string {
	var s string
	for _, b := range r.Blocks {
		if b.Type == BlockText {
			s += b.Text
		}
	}
	return s
}

// ToolUses returns the tool_use blocks.
func (r *Response) ToolUses() []Block {
	var out []Block
	for _, b := range r.Blocks {
		if b.Type == BlockToolUse {
			out = append(out, b)
		}
	}
	return out
}

// AssistantMessage converts the response into a history entry.
func (r *Response) AssistantMessage() Message {
	return Message{Role: "assistant", Blocks: r.Blocks, Native: r.Native}
}

// Client calls a model. Stream invokes onText with text deltas as they
// arrive (it may be nil) and returns the complete response.
type Client interface {
	Stream(ctx context.Context, req Request, onText func(delta string)) (*Response, error)
}

// APIError is a provider error with an HTTP status.
type APIError struct {
	Status    int
	Type      string
	Message   string
	RequestID string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("model API error %d %s: %s", e.Status, e.Type, e.Message)
}

// Retryable reports whether retrying might succeed.
func (e *APIError) Retryable() bool {
	return e.Status == 408 || e.Status == 409 || e.Status == 429 || e.Status >= 500
}

// IsRetryable reports whether err is worth retrying.
func IsRetryable(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Retryable()
	}
	return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// UserFacingError turns a provider error into a short explanation for chat.
func UserFacingError(err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Status == 401 || apiErr.Status == 403:
			return "the model API rejected my credentials — an admin needs to check the API key."
		case apiErr.Status == 429:
			return "the model API is rate-limiting me right now. Please try again in a minute."
		case apiErr.Status == 529 || apiErr.Status == 503:
			return "the model API is overloaded right now. Please try again shortly."
		case apiErr.Status >= 500:
			return "the model API had an internal error. Please try again."
		case apiErr.Status == 400:
			return "the model API rejected the request (" + apiErr.Message + ")."
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "the request timed out."
	}
	return "I couldn't reach the model API."
}

func asAPIError(err error, target **APIError) bool { return errors.As(err, target) }
