package llm

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// TestOpenAILive runs against a real OpenAI-compatible server when
// KITH_TEST_OPENAI_URL (e.g. http://localhost:11434/v1) and
// KITH_TEST_OPENAI_MODEL (e.g. llama3.1) are set. Skipped otherwise.
func TestOpenAILive(t *testing.T) {
	base, model := os.Getenv("KITH_TEST_OPENAI_URL"), os.Getenv("KITH_TEST_OPENAI_MODEL")
	if base == "" || model == "" {
		t.Skip("set KITH_TEST_OPENAI_URL and KITH_TEST_OPENAI_MODEL to run against a live server")
	}
	c := NewOpenAI(OpenAIOptions{BaseURL: base, MaxRetries: 1, StripThinking: true, RequestTimeout: 5 * time.Minute})
	ctx := context.Background()

	t.Run("stream", func(t *testing.T) {
		var deltas int
		resp, err := c.Stream(ctx, Request{Model: model, System: "You are terse.", MaxTokens: 300,
			Messages: []Message{UserText("Reply with exactly the word: pong")}}, func(string) { deltas++ })
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("text=%q deltas=%d usage=%+v stop=%s", resp.Text(), deltas, resp.Usage, resp.StopReason)
		if !strings.Contains(strings.ToLower(resp.Text()), "pong") || resp.Usage.InputTokens == 0 || resp.StopReason != StopEndTurn {
			t.Fatalf("unexpected response %+v", resp)
		}
	})

	t.Run("tools", func(t *testing.T) {
		tools := []Tool{{Name: "get_weather", Description: "Current weather for a city.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`)}}
		req := Request{Model: model, System: "Use tools when they help.", MaxTokens: 500, Tools: tools,
			Messages: []Message{UserText("What's the weather in Paris right now? Use the tool.")}}
		resp, err := c.Stream(ctx, req, nil)
		if err != nil {
			t.Fatal(err)
		}
		uses := resp.ToolUses()
		t.Logf("stop=%s uses=%+v", resp.StopReason, uses)
		if resp.StopReason != StopToolUse || len(uses) == 0 || uses[0].ToolName != "get_weather" || !strings.Contains(strings.ToLower(string(uses[0].Input)), "paris") {
			t.Fatalf("no tool call: %+v", resp)
		}
		req.Messages = append(req.Messages, resp.AssistantMessage(), Message{Role: "user", Blocks: []Block{
			{Type: BlockToolResult, ToolUseID: uses[0].ToolUseID, Result: `{"temp_c": 17, "sky": "light rain"}`},
		}})
		resp, err = c.Stream(ctx, req, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("final=%q", resp.Text())
		if !strings.Contains(resp.Text(), "17") {
			t.Fatalf("tool result not used: %q", resp.Text())
		}
	})

	t.Run("structured", func(t *testing.T) {
		schema := json.RawMessage(`{"type":"object","properties":{"respond":{"type":"boolean"},"reason":{"type":"string"}},"required":["respond","reason"],"additionalProperties":false}`)
		resp, err := c.Stream(ctx, Request{Model: model, System: "Decide whether an assistant should reply to this chat message.", MaxTokens: 300, JSONSchema: schema,
			Messages: []Message{UserText("Message: 'Does anyone know how to rotate the staging TLS cert?'")}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Respond bool   `json:"respond"`
			Reason  string `json:"reason"`
		}
		t.Logf("json=%q", resp.Text())
		if err := DecodeJSONObject(resp.Text(), &out); err != nil || out.Reason == "" {
			t.Fatalf("not valid structured output: %v %q", err, resp.Text())
		}
	})
}
