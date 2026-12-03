package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm/fakeapi"
)

func newOpenAITestClient(t *testing.T, o OpenAIOptions) (*OpenAI, *fakeapi.Server) {
	t.Helper()
	srv := fakeapi.New()
	t.Cleanup(srv.Close)
	o.BaseURL = srv.URL + "/v1"
	o.BaseBackoff = time.Millisecond
	return NewOpenAI(o), srv
}

func TestOpenAIStreamTextAndUsage(t *testing.T) {
	c, srv := newOpenAITestClient(t, OpenAIOptions{APIKey: config.NewSecret("local-key")})
	srv.Script(fakeapi.Reply{Text: "Hello from a local model, streamed in chunks.", InputToks: 90, OutputToks: 11, Model: "llama3.1:8b"})
	var deltas []string
	resp, err := c.Stream(context.Background(), Request{
		Model: "llama3.1:8b", System: "be nice", MaxTokens: 1000, Effort: "high", Fallback: true,
		Messages: []Message{UserText("hi")},
	}, func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text() != "Hello from a local model, streamed in chunks." || len(deltas) < 2 {
		t.Fatalf("text=%q deltas=%d", resp.Text(), len(deltas))
	}
	if resp.Usage.InputTokens != 90 || resp.Usage.OutputTokens != 11 || resp.StopReason != StopEndTurn || resp.Model != "llama3.1:8b" {
		t.Fatalf("resp = %+v", resp)
	}
	req := srv.Requests()[0]
	if req.Format != "openai" || req.SystemText() != "be nice" || req.LastUserText() != "hi" {
		t.Fatalf("request = %+v", req)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer local-key" {
		t.Fatalf("auth header = %q", got)
	}
	// Anthropic-only knobs are not sent to OpenAI-compatible servers.
	for _, k := range []string{"thinking", "output_config", "effort", "reasoning_effort", "response_format"} {
		if _, ok := req.OpenAI[k]; ok {
			t.Fatalf("unexpected field %q in %s", k, req.Raw)
		}
	}
	if req.OpenAI["stream"] != true {
		t.Fatalf("not streaming: %s", req.Raw)
	}
}

func TestOpenAINoAuthHeaderWithoutKey(t *testing.T) {
	c, srv := newOpenAITestClient(t, OpenAIOptions{})
	if _, err := c.Stream(context.Background(), Request{Model: "m", MaxTokens: 300, Messages: []Message{UserText("x")}}, nil); err != nil {
		t.Fatal(err)
	}
	if h := srv.Requests()[0].Header.Get("Authorization"); h != "" {
		t.Fatalf("auth header sent without a key: %q", h)
	}
}

func TestOpenAIToolCallRoundTrip(t *testing.T) {
	c, srv := newOpenAITestClient(t, OpenAIOptions{})
	srv.Script(
		fakeapi.Reply{Text: "Let me look.", ToolUses: []fakeapi.ToolUse{
			{ID: "call_a", Name: "github__search_issues", Input: map[string]any{"query": "deploy freeze"}},
			{ID: "call_b", Name: "update_checklist", Input: map[string]any{"steps": []any{}}},
		}},
		fakeapi.Reply{Text: "Found #12."},
	)
	tools := []Tool{{Name: "github__search_issues", Description: "search", InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}}}`)}}
	req := Request{Model: "qwen2.5", MaxTokens: 500, Tools: tools, Messages: []Message{UserText("find it")}}
	resp, err := c.Stream(context.Background(), req, nil)
	if err != nil {
		t.Fatal(err)
	}
	uses := resp.ToolUses()
	if resp.StopReason != StopToolUse || len(uses) != 2 || resp.Text() != "Let me look." {
		t.Fatalf("resp = %+v", resp)
	}
	if uses[0].ToolUseID != "call_a" || uses[0].ToolName != "github__search_issues" || string(uses[0].Input) != `{"query":"deploy freeze"}` {
		t.Fatalf("tool use 0 = %+v (%s)", uses[0], uses[0].Input)
	}
	if uses[1].ToolName != "update_checklist" {
		t.Fatalf("tool use 1 = %+v", uses[1])
	}

	req.Messages = append(req.Messages, resp.AssistantMessage(), Message{Role: "user", Blocks: []Block{
		{Type: BlockToolResult, ToolUseID: "call_a", Result: "#12 Friday freeze"},
		{Type: BlockToolResult, ToolUseID: "call_b", Result: "bad steps", IsError: true},
		{Type: BlockText, Text: "(note from kith)"},
	}})
	resp, err = c.Stream(context.Background(), req, nil)
	if err != nil || resp.Text() != "Found #12." {
		t.Fatalf("second turn: %v %+v", err, resp)
	}

	second := srv.Requests()[1]
	if names := second.ToolNames(); len(names) != 1 || names[0] != "github__search_issues" {
		t.Fatalf("tools = %v", names)
	}
	msgs, _ := second.OpenAI["messages"].([]any)
	var roles []string
	for _, m := range msgs {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	// user, assistant (with tool_calls), tool, tool, then the extra text.
	if strings.Join(roles, ",") != "user,assistant,tool,tool,user" {
		t.Fatalf("roles = %v\n%s", roles, second.Raw)
	}
	asst := msgs[1].(map[string]any)
	calls, _ := asst["tool_calls"].([]any)
	if len(calls) != 2 || asst["content"] != "Let me look." {
		t.Fatalf("assistant = %v", asst)
	}
	fn := calls[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "github__search_issues" || fn["arguments"] != `{"query":"deploy freeze"}` {
		t.Fatalf("function = %v", fn)
	}
	tool1 := msgs[2].(map[string]any)
	tool2 := msgs[3].(map[string]any)
	if tool1["tool_call_id"] != "call_a" || tool1["content"] != "#12 Friday freeze" || tool2["content"] != "Error: bad steps" {
		t.Fatalf("tool messages = %v %v", tool1, tool2)
	}
}

func TestOpenAIStructuredOutputModes(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"respond":{"type":"boolean"}},"required":["respond"],"additionalProperties":false}`)
	for _, mode := range []string{StructuredJSONSchema, StructuredJSONObject, StructuredPrompt} {
		t.Run(mode, func(t *testing.T) {
			c, srv := newOpenAITestClient(t, OpenAIOptions{StructuredOutput: mode})
			srv.Script(fakeapi.Reply{Text: `{"respond":false}`})
			resp, err := c.Stream(context.Background(), Request{Model: "m", System: "gate", MaxTokens: 300, JSONSchema: schema, Messages: []Message{UserText("x")}}, nil)
			if err != nil || resp.Text() != `{"respond":false}` {
				t.Fatalf("%v %+v", err, resp)
			}
			req := srv.Requests()[0]
			if !strings.HasPrefix(req.SystemText(), "gate") || !strings.Contains(req.SystemText(), `"respond"`) {
				t.Fatalf("schema not in system prompt: %q", req.SystemText())
			}
			rf, has := req.OpenAI["response_format"].(map[string]any)
			switch mode {
			case StructuredJSONSchema:
				js, _ := rf["json_schema"].(map[string]any)
				if rf["type"] != "json_schema" || js["schema"] == nil || js["strict"] != true {
					t.Fatalf("response_format = %v", rf)
				}
			case StructuredJSONObject:
				if rf["type"] != "json_object" {
					t.Fatalf("response_format = %v", rf)
				}
			case StructuredPrompt:
				if has {
					t.Fatalf("prompt mode sent response_format: %v", rf)
				}
			}
		})
	}
}

func TestOpenAIRetryAndErrors(t *testing.T) {
	c, srv := newOpenAITestClient(t, OpenAIOptions{MaxRetries: 2})
	srv.Script(
		fakeapi.Reply{Status: 503, ErrorMessage: "model is loading"},
		fakeapi.Reply{Status: 429, ErrorMessage: "slow down", Headers: map[string]string{"Retry-After": "0"}},
		fakeapi.Reply{Text: "ok now"},
	)
	resp, err := c.Stream(context.Background(), Request{Model: "m", MaxTokens: 300, Messages: []Message{UserText("x")}}, nil)
	if err != nil || resp.Text() != "ok now" || len(srv.Requests()) != 3 {
		t.Fatalf("%v %+v requests=%d", err, resp, len(srv.Requests()))
	}

	srv.Script(fakeapi.Reply{Status: 404, ErrorType: "not_found", ErrorMessage: `model "nope" not found, try pulling it first`})
	_, err = c.Stream(context.Background(), Request{Model: "nope", MaxTokens: 300, Messages: []Message{UserText("x")}}, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 404 || !strings.Contains(apiErr.Message, "try pulling") || len(srv.Requests()) != 4 {
		t.Fatalf("err = %v (requests %d)", err, len(srv.Requests()))
	}
}

func TestOpenAIBareStringErrorAndMidStreamError(t *testing.T) {
	// Ollama-style {"error": "…"} bodies.
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":"invalid tool schema"}`))
	}))
	defer hs.Close()
	_, err := NewOpenAI(OpenAIOptions{BaseURL: hs.URL}).Stream(context.Background(), Request{Model: "m", MaxTokens: 300, Messages: []Message{UserText("x")}}, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Message != "invalid tool schema" {
		t.Fatalf("err = %v", err)
	}

	c, srv := newOpenAITestClient(t, OpenAIOptions{MaxRetries: 3})
	srv.Script(fakeapi.Reply{Text: "partial answer that breaks", MidStreamError: "server_error"})
	var shown strings.Builder
	_, err = c.Stream(context.Background(), Request{Model: "m", MaxTokens: 300, Messages: []Message{UserText("x")}}, func(d string) { shown.WriteString(d) })
	if err == nil || shown.Len() == 0 || len(srv.Requests()) != 1 {
		t.Fatalf("want one failed attempt after text was shown; err=%v requests=%d", err, len(srv.Requests()))
	}
}

func TestOpenAIStripsThinking(t *testing.T) {
	c, srv := newOpenAITestClient(t, OpenAIOptions{StripThinking: true})
	srv.Script(fakeapi.Reply{Text: "<think>The user wants a greeting. I should be brief.</think>\n\nHello there!"})
	var shown strings.Builder
	resp, err := c.Stream(context.Background(), Request{Model: "deepseek-r1", MaxTokens: 300, Messages: []Message{UserText("hi")}}, func(d string) { shown.WriteString(d) })
	if err != nil || resp.Text() != "Hello there!" || shown.String() != "Hello there!" {
		t.Fatalf("err=%v text=%q shown=%q", err, resp.Text(), shown.String())
	}

	keep, srv2 := newOpenAITestClient(t, OpenAIOptions{StripThinking: false})
	srv2.Script(fakeapi.Reply{Text: "<think>x</think>y"})
	resp, _ = keep.Stream(context.Background(), Request{Model: "m", MaxTokens: 300, Messages: []Message{UserText("hi")}}, nil)
	if resp.Text() != "<think>x</think>y" {
		t.Fatalf("thinking stripped although disabled: %q", resp.Text())
	}
	_ = srv
}

func TestThinkFilterSplitTags(t *testing.T) {
	in := "Sure. <think>secret plan with < and </ inside</think>\nDone <b>bold</b> <thin"
	// Feed every split point of every chunking into 1..4-byte pieces.
	for size := 1; size <= 4; size++ {
		f := newThinkFilter(true)
		var out strings.Builder
		for i := 0; i < len(in); i += size {
			out.WriteString(f.push(in[i:min(i+size, len(in))]))
		}
		out.WriteString(f.flush())
		if want := "Sure. Done <b>bold</b> <thin"; out.String() != want {
			t.Fatalf("size %d: got %q want %q", size, out.String(), want)
		}
	}
	f := newThinkFilter(true)
	if got := f.push("<think>never closed") + f.flush(); got != "" {
		t.Fatalf("unterminated think leaked: %q", got)
	}
}

func TestOpenAIInvalidToolArgumentsAreReportedNotFatal(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"t","arguments":"{\"a\": tru"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer hs.Close()
	resp, err := NewOpenAI(OpenAIOptions{BaseURL: hs.URL}).Stream(context.Background(), Request{Model: "m", MaxTokens: 300, Messages: []Message{UserText("x")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	uses := resp.ToolUses()
	if len(uses) != 1 || !json.Valid(uses[0].Input) || !strings.Contains(string(uses[0].Input), "_invalid_arguments") {
		t.Fatalf("uses = %+v", uses)
	}
}

func TestOpenAIStreamCutShortIsAnError(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"model":"m","choices":[{"index":0,"delta":{"content":"half"},"finish_reason":null}]}`+"\n\n")
	}))
	defer hs.Close()
	_, err := NewOpenAI(OpenAIOptions{BaseURL: hs.URL}).Stream(context.Background(), Request{Model: "m", MaxTokens: 300, Messages: []Message{UserText("x")}}, nil)
	if err == nil {
		t.Fatal("want error for a stream without finish_reason or [DONE]")
	}
}

func TestLocalPricer(t *testing.T) {
	p := NewLocalPricer(map[string]config.ModelPrice{"gpt-oss:120b": {InputPerMTok: 1, OutputPerMTok: 2}})
	if got := p.CostMicros("llama3.1:8b", Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}); got != 0 {
		t.Fatalf("unpriced local model cost = %d", got)
	}
	if got := p.CostMicros("gpt-oss:120b", Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}); got != 3_000_000 {
		t.Fatalf("priced local model cost = %d", got)
	}
}

func TestSniffToolText(t *testing.T) {
	cases := map[string]toolTextDecision{
		"":                       undecided,
		"  \n":                   undecided,
		"Hello":                  passThrough,
		`{"name"`:                holdBack,
		"<|python":               undecided,
		pythonTag + "{":          holdBack,
		"``":                     undecided,
		"```":                    undecided,
		"```go\nfunc":            passThrough,
		"```json\n":              undecided,
		"```json\n{":             holdBack,
		"```\n[":                 holdBack,
		"```\nplain":             passThrough,
		"```averyveryverylongln": passThrough,
	}
	for in, want := range cases {
		if got := sniffToolText(in); got != want {
			t.Errorf("sniff(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestOpenAITextToolCallsAreConverted(t *testing.T) {
	tools := []Tool{{Name: "update_checklist", InputSchema: json.RawMessage(`{"type":"object"}`)}, {Name: "get_weather", InputSchema: json.RawMessage(`{"type":"object"}`)}}
	cases := []struct {
		text  string
		calls int
		name  string
		input string
	}{
		{"```json\n{\n  \"name\": \"update_checklist\",\n  \"parameters\": {\"steps\": []}\n}\n```", 1, "update_checklist", `{"steps": []}`},
		{pythonTag + `{"name": "get_weather", "arguments": "{\"city\":\"Paris\"}"}`, 1, "get_weather", `{"city":"Paris"}`},
		{`[{"name": "get_weather", "parameters": {"city": "Oslo"}}, {"name": "get_weather", "parameters": {"city": "Rome"}}]`, 2, "get_weather", `{"city": "Oslo"}`},
	}
	for _, tc := range cases {
		c, srv := newOpenAITestClient(t, OpenAIOptions{})
		srv.Script(fakeapi.Reply{Text: tc.text})
		var shown strings.Builder
		resp, err := c.Stream(context.Background(), Request{Model: "llama3.1", MaxTokens: 300, Tools: tools, Messages: []Message{UserText("x")}}, func(d string) { shown.WriteString(d) })
		if err != nil {
			t.Fatal(err)
		}
		uses := resp.ToolUses()
		if resp.StopReason != StopToolUse || len(uses) != tc.calls || uses[0].ToolName != tc.name || string(uses[0].Input) != tc.input || resp.Text() != "" {
			t.Fatalf("%q → %+v", tc.text, resp)
		}
		if shown.Len() != 0 {
			t.Fatalf("tool-call JSON was shown to the room: %q", shown.String())
		}
		if len(uses) == 2 && uses[0].ToolUseID == uses[1].ToolUseID {
			t.Fatal("duplicate tool call ids")
		}
	}
}

func TestOpenAIJSONLookingTextIsKept(t *testing.T) {
	tools := []Tool{{Name: "get_weather", InputSchema: json.RawMessage(`{"type":"object"}`)}}
	for _, text := range []string{
		`{"name": "rm_rf", "parameters": {}}`, // not an offered tool
		"```json\n{\"version\": 2}\n```",      // ordinary JSON answer
		"{ this is not json",
	} {
		c, srv := newOpenAITestClient(t, OpenAIOptions{})
		srv.Script(fakeapi.Reply{Text: text})
		var shown strings.Builder
		resp, err := c.Stream(context.Background(), Request{Model: "m", MaxTokens: 300, Tools: tools, Messages: []Message{UserText("x")}}, func(d string) { shown.WriteString(d) })
		if err != nil {
			t.Fatal(err)
		}
		if resp.StopReason != StopEndTurn || resp.Text() != text || shown.String() != text || len(resp.ToolUses()) != 0 {
			t.Fatalf("%q → shown %q, resp %+v", text, shown.String(), resp)
		}
	}
	// Without tools, nothing is held back: the first delta streams at once.
	c, srv := newOpenAITestClient(t, OpenAIOptions{})
	srv.Script(fakeapi.Reply{Text: `{"name": "get_weather", "parameters": {}} and more text after it`})
	var first string
	_, _ = c.Stream(context.Background(), Request{Model: "m", MaxTokens: 300, Messages: []Message{UserText("x")}}, func(d string) {
		if first == "" {
			first = d
		}
	})
	if first != `{"name": "ge` {
		t.Fatalf("first delta = %q", first)
	}
}
