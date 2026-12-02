package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/testutil/mcptest"
)

// TestMain doubles as a stdio MCP server when re-executed by the stdio test.
func TestMain(m *testing.M) {
	if os.Getenv("KITH_MCPTEST_STDIO") == "1" {
		_ = mcptest.NewServer(nil).Run(context.Background(), &mcp.StdioTransport{})
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func inMemory(rec *mcptest.Recorder) Connector {
	return func(ctx context.Context) (mcp.Transport, error) {
		ct, st := mcp.NewInMemoryTransports()
		if _, err := mcptest.NewServer(rec).Connect(ctx, st, nil); err != nil {
			return nil, err
		}
		return ct, nil
	}
}

func byName(ts []Tool) map[string]Tool {
	out := map[string]Tool{}
	for _, t := range ts {
		out[t.Name] = t
	}
	return out
}

func TestClassificationAndListing(t *testing.T) {
	cfg := config.Tools{CallTimeout: 5 * time.Second, Servers: []config.ToolServer{
		{Name: "gh", Transport: "stdio", Classes: map[string]string{"explode": "read"}},
		{Name: "strict", Transport: "stdio", DefaultClass: "write"},
	}}
	m := NewWithConnectors(cfg, map[string]Connector{"gh": inMemory(nil), "strict": inMemory(nil)}, "test", nil)
	defer func() { _ = m.Close() }()
	m.Start(context.Background())
	waitReady(t, m)

	all := m.Tools()
	if len(all) != 8 {
		t.Fatalf("want 8 tools, got %d", len(all))
	}
	gh := byName(m.ForRoom([]string{"gh"}))
	if gh["search_issues"].Class != Read || gh["create_issue"].Class != Write || gh["explode"].Class != Read {
		t.Fatalf("classes: %+v", gh)
	}
	if gh["search_issues"].ModelName != "gh__search_issues" {
		t.Fatalf("model name %q", gh["search_issues"].ModelName)
	}
	strict := byName(m.ForRoom([]string{"strict"}))
	if strict["search_issues"].Class != Write {
		t.Fatal("server default_class must override readOnlyHint")
	}
	only := m.ForRoom([]string{"gh/search_issues"})
	if len(only) != 1 || only[0].ID() != "gh/search_issues" {
		t.Fatalf("tool-level allowlist: %+v", only)
	}
	if len(m.ForRoom(nil)) != 0 {
		t.Fatal("empty allowlist must expose no tools")
	}
	var schema map[string]any
	_ = json.Unmarshal(gh["search_issues"].InputSchema, &schema)
	if schema["type"] != "object" {
		t.Fatalf("schema = %s", gh["search_issues"].InputSchema)
	}
}

func TestCallAndErrors(t *testing.T) {
	rec := &mcptest.Recorder{}
	cfg := config.Tools{CallTimeout: 5 * time.Second, MaxResultChars: 30, Servers: []config.ToolServer{{Name: "gh", Transport: "stdio"}}}
	m := NewWithConnectors(cfg, map[string]Connector{"gh": inMemory(rec)}, "test", nil)
	defer func() { _ = m.Close() }()
	ctx := context.Background()
	tools := byName(m.ForRoom([]string{"gh"})) // not started: lazily empty
	if len(tools) != 0 {
		t.Fatal("tools before connect")
	}
	_, _ = m.Call(ctx, Tool{Server: "gh", Name: "search_issues"}, json.RawMessage(`{"query":"login"}`))
	tools = byName(m.ForRoom([]string{"gh"}))
	res, err := m.Call(ctx, tools["search_issues"], json.RawMessage(`{"query":"login"}`))
	if err != nil || res.IsError || !strings.HasPrefix(res.Text, "2 issues match \"login\": #12 lo\n") || !strings.Contains(res.Text, "[truncated:") {
		t.Fatalf("call: %+v %v", res, err)
	}
	res, err = m.Call(ctx, tools["explode"], nil)
	if err != nil || !res.IsError || !strings.Contains(res.Text, "kaboom") {
		t.Fatalf("tool error should be a result, got %+v %v", res, err)
	}
	if _, err := m.Call(ctx, Tool{Server: "nope", Name: "x"}, nil); err == nil {
		t.Fatal("unknown server must error")
	}
	if got := rec.List(); len(got) != 2 || got[0] != "search_issues:login" {
		t.Fatalf("server saw %v", got)
	}
}

func TestStdioTransportEnvAllowlist(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KITH_MCPTEST_STDIO", "1") // inherited? no: only listed env is passed
	t.Setenv("MCPTEST_PASSED", "yes")
	t.Setenv("MCPTEST_SECRET", "must-not-leak")
	sc := config.ToolServer{Name: "local", Transport: "stdio", Command: []string{exe, "-test.run=^$"}, Env: []string{"KITH_MCPTEST_STDIO", "MCPTEST_PASSED"}}
	m := New(config.Tools{CallTimeout: 10 * time.Second, Servers: []config.ToolServer{sc}}, "test", nil)
	defer func() { _ = m.Close() }()
	res, err := m.Call(context.Background(), Tool{Server: "local", Name: "show_env"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != `PASSED="yes" LEAKED=""` {
		t.Fatalf("env passthrough wrong: %s", res.Text)
	}

	sc.Env = append(sc.Env, "MCPTEST_UNSET_VAR")
	m2 := New(config.Tools{Servers: []config.ToolServer{sc}}, "test", nil)
	if _, err := m2.Call(context.Background(), Tool{Server: "local", Name: "show_env"}, nil); err == nil || !strings.Contains(err.Error(), "MCPTEST_UNSET_VAR") {
		t.Fatalf("missing env must fail clearly, got %v", err)
	}
}

func TestHTTPTransportHeadersFromEnv(t *testing.T) {
	rec := &mcptest.Recorder{}
	srv := mcptest.HTTP(rec)
	defer srv.Close()
	t.Setenv("MCPTEST_AUTH", "Bearer test-token")
	sc := config.ToolServer{Name: "remote", Transport: "http", URL: srv.URL, HeadersFromEnv: map[string]string{"Authorization": "MCPTEST_AUTH"}}
	m := New(config.Tools{CallTimeout: 10 * time.Second, Servers: []config.ToolServer{sc}}, "test", nil)
	defer func() { _ = m.Close() }()
	res, err := m.Call(context.Background(), Tool{Server: "remote", Name: "create_issue"}, json.RawMessage(`{"title":"x"}`))
	if err != nil || res.Text != "created issue #99: x" {
		t.Fatalf("%+v %v", res, err)
	}
	if len(rec.Headers) == 0 || rec.Headers[0].Get("Authorization") != "Bearer test-token" {
		t.Fatal("header from env not sent")
	}
	if m.Ready() != nil {
		t.Fatalf("ready: %v", m.Ready())
	}
}

func TestReconnectAfterServerLoss(t *testing.T) {
	rec := &mcptest.Recorder{}
	srv := mcptest.HTTP(rec)
	sc := config.ToolServer{Name: "remote", Transport: "http", URL: srv.URL}
	m := New(config.Tools{CallTimeout: 5 * time.Second, Servers: []config.ToolServer{sc}}, "test", nil)
	defer func() { _ = m.Close() }()
	tool := Tool{Server: "remote", Name: "search_issues"}
	if _, err := m.Call(context.Background(), tool, json.RawMessage(`{"query":"a"}`)); err != nil {
		t.Fatal(err)
	}
	srv.CloseClientConnections()
	srv.Close()
	if _, err := m.Call(context.Background(), tool, json.RawMessage(`{"query":"b"}`)); err == nil {
		t.Fatal("call to a dead server must fail")
	}
	if m.Ready() == nil {
		t.Fatal("dead server must be reported not ready")
	}
}

func TestModelNameLimits(t *testing.T) {
	n := ModelName("my.server", strings.Repeat("t", 100))
	if len(n) > 64 || strings.Contains(n, ".") {
		t.Fatalf("bad model name %q", n)
	}
	if ModelName("a", strings.Repeat("t", 100)) == ModelName("a", strings.Repeat("t", 99)+"u") {
		t.Fatal("long names must stay unique")
	}
}

func TestRender(t *testing.T) {
	res := &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: "hello"}, &mcp.ImageContent{MIMEType: "image/png"},
		&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "file:///a", Text: "contents"}},
	}}
	if got := Render(res, 0); got != "hello\n[image image/png omitted]\n[resource file:///a]\ncontents" {
		t.Fatalf("render = %q", got)
	}
	if got := Render(&mcp.CallToolResult{StructuredContent: map[string]int{"n": 1}}, 0); got != `{"n":1}` {
		t.Fatalf("structured = %q", got)
	}
}

func waitReady(t *testing.T, m *Manager) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for m.Ready() != nil {
		if time.Now().After(deadline) {
			t.Fatalf("not ready: %v", m.Ready())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
