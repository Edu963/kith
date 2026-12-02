// Package mcptest provides a small MCP server for tests: a read tool
// (search_issues), a write tool (create_issue), an echo of an environment
// variable (show_env) and a failing tool (explode).
package mcptest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Recorder records calls received by the server.
type Recorder struct {
	mu      sync.Mutex
	Calls   []string
	Headers []http.Header
}

// Add records a call.
func (r *Recorder) Add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Calls = append(r.Calls, s)
}

// List returns recorded calls.
func (r *Recorder) List() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.Calls...)
}

type searchIn struct {
	Query string `json:"query" jsonschema:"search text"`
}
type createIn struct {
	Title string `json:"title" jsonschema:"issue title"`
}
type empty struct{}

// NewServer builds the test server. rec may be nil.
func NewServer(rec *Recorder) *mcp.Server {
	if rec == nil {
		rec = &Recorder{}
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "issues", Version: "test"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "search_issues", Description: "Search issues.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest, in searchIn) (*mcp.CallToolResult, any, error) {
			rec.Add("search_issues:" + in.Query)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("2 issues match %q: #12 login bug, #15 slow search", in.Query)}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "create_issue", Description: "Create an issue."},
		func(_ context.Context, _ *mcp.CallToolRequest, in createIn) (*mcp.CallToolResult, any, error) {
			rec.Add("create_issue:" + in.Title)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "created issue #99: " + in.Title}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "show_env", Description: "Show env.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("PASSED=%q LEAKED=%q", os.Getenv("MCPTEST_PASSED"), os.Getenv("MCPTEST_SECRET"))}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "explode", Description: "Always fails."},
		func(_ context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
			return nil, nil, fmt.Errorf("kaboom")
		})
	return s
}

// HTTP serves the test server over streamable HTTP. It records request
// headers in rec.
func HTTP(rec *Recorder) *httptest.Server {
	srv := NewServer(rec)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rec != nil {
			rec.mu.Lock()
			rec.Headers = append(rec.Headers, r.Header.Clone())
			rec.mu.Unlock()
		}
		h.ServeHTTP(w, r)
	}))
}
