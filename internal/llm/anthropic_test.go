package llm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm/fakeapi"
)

func newTestClient(t *testing.T, retries int) (*Anthropic, *fakeapi.Server) {
	t.Helper()
	srv := fakeapi.New()
	t.Cleanup(srv.Close)
	c := NewAnthropic(AnthropicOptions{
		APIKey: config.NewSecret("sk-ant-test"), BaseURL: srv.URL, MaxRetries: retries,
		RefusalFallback: true, BaseBackoff: time.Millisecond,
	})
	return c, srv
}

func TestStreamTextAndUsage(t *testing.T) {
	c, srv := newTestClient(t, 0)
	srv.Script(fakeapi.Reply{Text: "Hello from the fake model, streamed in chunks.", InputToks: 120, OutputToks: 12})
	var deltas []string
	resp, err := c.Stream(context.Background(), Request{
		Model: "claude-sonnet-5-5", System: "be nice", MaxTokens: 1000, Effort: "medium", Fallback: true,
		Messages: []Message{UserText("hi")},
	}, func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text() != "Hello from the fake model, streamed in chunks." || len(deltas) < 2 {
		t.Fatalf("text=%q deltas=%d", resp.Text(), len(deltas))
	}
	if resp.Usage.InputTokens != 120 || resp.Usage.OutputTokens != 12 || resp.StopReason != StopEndTurn {
		t.Fatalf("usage/stop = %+v %s", resp.Usage, resp.StopReason)
	}
	req := srv.Requests()[0]
	var body map[string]any
	_ = json.Unmarshal(req.Raw, &body)
	if body["fallbacks"] != "default" {
		t.Errorf("fallbacks = %v", body["fallbacks"])
	}
	if !strings.Contains(req.Header.Get("anthropic-beta"), "server-side-fallback-2026-07-01") {
		t.Errorf("beta header = %q", req.Header.Get("anthropic-beta"))
	}
	if oc, _ := body["output_config"].(map[string]any); oc["effort"] != "medium" {
		t.Errorf("output_config = %v", body["output_config"])
	}
	if req.SystemText() != "be nice" {
		t.Errorf("system = %q", req.SystemText())
	}
	if req.Header.Get("X-Api-Key") != "sk-ant-test" && req.Header.Get("Authorization") != "Bearer sk-ant-test" {
		t.Errorf("api key header missing")
	}
}

func TestNoFallbackWhenNotRequested(t *testing.T) {
	c, srv := newTestClient(t, 0)
	if _, err := c.Stream(context.Background(), Request{Model: "claude-haiku-5-5", MaxTokens: 100, Messages: []Message{UserText("x")}}, nil); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(srv.Requests()[0].Raw, &body)
	if _, ok := body["fallbacks"]; ok {
		t.Fatalf("fallbacks sent for a request that didn't ask for it")
	}
}

func TestRetryOn429ThenSuccess(t *testing.T) {
	c, srv := newTestClient(t, 3)
	srv.Script(
		fakeapi.Reply{Status: 429, ErrorType: "rate_limit_error", ErrorMessage: "slow down", Headers: map[string]string{"Retry-After": "0"}},
		fakeapi.Reply{Status: 529, ErrorType: "overloaded_error", ErrorMessage: "overloaded"},
		fakeapi.Reply{Text: "finally"},
	)
	resp, err := c.Stream(context.Background(), Request{Model: "m", MaxTokens: 100, Messages: []Message{UserText("x")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text() != "finally" || len(srv.Requests()) != 3 {
		t.Fatalf("text=%q requests=%d", resp.Text(), len(srv.Requests()))
	}
}

func TestRetriesExhausted(t *testing.T) {
	c, srv := newTestClient(t, 2)
	for range 3 {
		srv.Script(fakeapi.Reply{Status: 500, ErrorType: "api_error", ErrorMessage: "boom"})
	}
	_, err := c.Stream(context.Background(), Request{Model: "m", MaxTokens: 100, Messages: []Message{UserText("x")}}, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	if len(srv.Requests()) != 3 {
		t.Fatalf("requests = %d, want 3 (1 + 2 retries)", len(srv.Requests()))
	}
	if msg := UserFacingError(err); !strings.Contains(msg, "internal error") {
		t.Fatalf("user-facing = %q", msg)
	}
}

func TestNoRetryOn400(t *testing.T) {
	c, srv := newTestClient(t, 3)
	srv.Script(fakeapi.Reply{Status: 400, ErrorType: "invalid_request_error", ErrorMessage: "bad"})
	_, err := c.Stream(context.Background(), Request{Model: "m", MaxTokens: 100, Messages: []Message{UserText("x")}}, nil)
	if err == nil || len(srv.Requests()) != 1 {
		t.Fatalf("err=%v requests=%d", err, len(srv.Requests()))
	}
	var apiErr *APIError
	if !asAPIError(err, &apiErr) || apiErr.Status != 400 {
		t.Fatalf("want APIError 400, got %v", err)
	}
}

func TestNoRetryAfterTextEmitted(t *testing.T) {
	c, srv := newTestClient(t, 3)
	srv.Script(fakeapi.Reply{Text: "partial text that will be cut", MidStreamError: "overloaded_error"})
	_, err := c.Stream(context.Background(), Request{Model: "m", MaxTokens: 100, Messages: []Message{UserText("x")}}, func(string) {})
	if err == nil {
		t.Fatal("expected mid-stream error")
	}
	if len(srv.Requests()) != 1 {
		t.Fatalf("must not retry after streaming text; requests = %d", len(srv.Requests()))
	}
}

func TestToolUseRoundTrip(t *testing.T) {
	c, srv := newTestClient(t, 0)
	srv.Script(
		fakeapi.Reply{Text: "Let me look.", ToolUses: []fakeapi.ToolUse{{ID: "toolu_1", Name: "search", Input: map[string]any{"q": "kith"}}}},
		fakeapi.Reply{Text: "Found it."},
	)
	tools := []Tool{{Name: "search", Description: "search things", InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"],"additionalProperties":false}`)}}
	msgs := []Message{UserText("find kith")}
	resp, err := c.Stream(context.Background(), Request{Model: "m", MaxTokens: 100, Messages: msgs, Tools: tools}, nil)
	if err != nil {
		t.Fatal(err)
	}
	uses := resp.ToolUses()
	if resp.StopReason != StopToolUse || len(uses) != 1 || uses[0].ToolName != "search" || string(uses[0].Input) != `{"q":"kith"}` {
		t.Fatalf("tool use = %+v stop=%s", uses, resp.StopReason)
	}
	msgs = append(msgs, resp.AssistantMessage(), Message{Role: "user", Blocks: []Block{{Type: BlockToolResult, ToolUseID: "toolu_1", Result: "kith is a bot"}}})
	resp, err = c.Stream(context.Background(), Request{Model: "m", MaxTokens: 100, Messages: msgs, Tools: tools}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text() != "Found it." {
		t.Fatalf("text = %q", resp.Text())
	}
	second := srv.Requests()[1]
	if !second.HasToolResult() || !strings.Contains(second.AllText(), "kith is a bot") {
		t.Fatalf("tool result not sent: %s", second.Raw)
	}
	// The assistant turn is replayed with its tool_use block intact.
	if !strings.Contains(string(second.Raw), `"toolu_1"`) {
		t.Fatalf("assistant tool_use not replayed")
	}
	tool := second.Tools[0]
	schema, _ := tool["input_schema"].(map[string]any)
	if schema["additionalProperties"] != false || schema["type"] != "object" {
		t.Fatalf("schema extras lost: %v", schema)
	}
}

func TestPricer(t *testing.T) {
	p := NewPricer(map[string]config.ModelPrice{"custom": {InputPerMTok: 1, OutputPerMTok: 2}})
	if got := p.CostMicros("claude-sonnet-5-5", Usage{InputTokens: 1_000_000, OutputTokens: 100_000}); got != 3_000_000 {
		t.Fatalf("sonnet cost = %d", got)
	}
	if got := p.CostMicros("custom", Usage{InputTokens: 10, OutputTokens: 10}); got != 30 {
		t.Fatalf("custom cost = %d", got)
	}
	// Unknown models are priced at the most expensive known rate.
	if got := p.CostMicros("mystery", Usage{InputTokens: 1_000_000}); got != 8_000_000 {
		t.Fatalf("unknown model cost = %d", got)
	}
}

func TestRequestTimeoutPerAttempt(t *testing.T) {
	srv := fakeapi.New()
	defer srv.Close()
	srv.Script(fakeapi.Reply{Text: "slow answer that takes a while", ChunkDelay: 100 * time.Millisecond})
	c := NewAnthropic(AnthropicOptions{APIKey: config.NewSecret("sk-ant-test"), BaseURL: srv.URL, RequestTimeout: 150 * time.Millisecond, BaseBackoff: time.Millisecond})
	start := time.Now()
	_, err := c.Stream(context.Background(), Request{Model: "claude-sonnet-5-5", MaxTokens: 10, Messages: []Message{UserText("hi")}}, nil)
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("want timeout error quickly, got %v after %s", err, time.Since(start))
	}
}
