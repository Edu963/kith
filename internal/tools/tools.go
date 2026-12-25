// Package tools connects to MCP servers, classifies their tools as read or
// write, filters them by each room's allowlist and executes calls.
package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Edu963/kith/internal/config"
)

// Class is a tool's risk class.
type Class string

// Classes.
const (
	Read  Class = "read"
	Write Class = "write"
)

// Tool is one MCP tool as kith sees it.
type Tool struct {
	Server      string
	Name        string
	Description string
	InputSchema json.RawMessage
	Class       Class
	// ModelName is the name exposed to the model (unique, API-safe).
	ModelName string
}

// ID is the "server/tool" form used in allowlists and messages.
func (t Tool) ID() string { return t.Server + "/" + t.Name }

// Result is a tool call's outcome, rendered as text for the model.
type Result struct {
	Text    string
	IsError bool
}

// Connector opens a fresh MCP transport for a server.
type Connector func(ctx context.Context) (mcp.Transport, error)

// Manager owns the MCP client sessions.
type Manager struct {
	cfg     config.Tools
	log     *slog.Logger
	client  *mcp.Client
	servers []*server
	byName  map[string]*server
}

type server struct {
	cfg     config.ToolServer
	connect Connector

	mu      sync.Mutex
	session *mcp.ClientSession
	tools   []Tool
	lastErr error
}

// New creates a manager for the configured servers. Nothing connects until
// Start or the first use.
func New(cfg config.Tools, version string, log *slog.Logger) *Manager {
	conns := map[string]Connector{}
	for _, s := range cfg.Servers {
		conns[s.Name] = TransportFor(s)
	}
	return NewWithConnectors(cfg, conns, version, log)
}

// NewWithConnectors is New with explicit transports (tests, embedding).
func NewWithConnectors(cfg config.Tools, conns map[string]Connector, version string, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	m := &Manager{
		cfg: cfg, log: log, byName: map[string]*server{},
		client: mcp.NewClient(&mcp.Implementation{Name: "kith", Version: version}, &mcp.ClientOptions{KeepAlive: time.Minute}),
	}
	for _, sc := range cfg.Servers {
		s := &server{cfg: sc, connect: conns[sc.Name]}
		m.servers = append(m.servers, s)
		m.byName[sc.Name] = s
	}
	return m
}

// Start connects to every server, retrying failed ones in the background
// until ctx ends.
func (m *Manager) Start(ctx context.Context) {
	for _, s := range m.servers {
		go func(s *server) {
			backoff := 2 * time.Second
			for {
				if _, err := m.ensure(ctx, s); err == nil {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
				}
				backoff = min(backoff*2, 5*time.Minute)
			}
		}(s)
	}
}

// Ready reports an error if any configured server is not connected.
func (m *Manager) Ready() error {
	var down []string
	for _, s := range m.servers {
		s.mu.Lock()
		if s.session == nil {
			down = append(down, s.cfg.Name)
		}
		s.mu.Unlock()
	}
	if len(down) > 0 {
		return fmt.Errorf("MCP servers not connected: %s", strings.Join(down, ", "))
	}
	return nil
}

// Close ends all sessions.
func (m *Manager) Close() error {
	var errs []error
	for _, s := range m.servers {
		s.mu.Lock()
		if s.session != nil {
			errs = append(errs, s.session.Close())
			s.session = nil
		}
		s.mu.Unlock()
	}
	return errors.Join(errs...)
}

// ensure connects s if needed and loads its tools. It returns the session
// read under s.mu, so callers never see one that a concurrent failed call has
// just reset to nil.
func (m *Manager) ensure(ctx context.Context, s *server) (*mcp.ClientSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session != nil {
		return s.session, nil
	}
	if s.connect == nil {
		s.lastErr = fmt.Errorf("no transport for server %q", s.cfg.Name)
		return nil, s.lastErr
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	t, err := s.connect(cctx)
	if err == nil {
		var sess *mcp.ClientSession
		sess, err = m.client.Connect(cctx, t, nil)
		if err == nil {
			var tools []Tool
			tools, err = m.listTools(cctx, s.cfg, sess)
			if err == nil {
				s.session, s.tools, s.lastErr = sess, tools, nil
				m.log.Info("MCP server connected", "server", s.cfg.Name, "tools", len(tools))
				return sess, nil
			}
			_ = sess.Close()
		}
	}
	s.lastErr = err
	m.log.Warn("MCP server unavailable", "server", s.cfg.Name, "err", err)
	return nil, err
}

func (m *Manager) listTools(ctx context.Context, sc config.ToolServer, sess *mcp.ClientSession) ([]Tool, error) {
	var out []Tool
	for t, err := range sess.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("list tools: %w", err)
		}
		schema, err := json.Marshal(t.InputSchema)
		if err != nil || string(schema) == "null" {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		out = append(out, Tool{
			Server: sc.Name, Name: t.Name, Description: t.Description, InputSchema: schema,
			Class: Classify(sc, t.Name, t.Annotations), ModelName: ModelName(sc.Name, t.Name),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Classify applies ADR 0007: explicit class, then server default, then the
// readOnlyHint annotation, else write.
func Classify(sc config.ToolServer, tool string, ann *mcp.ToolAnnotations) Class {
	if c, ok := sc.Classes[tool]; ok {
		return Class(c)
	}
	if sc.DefaultClass != "" {
		return Class(sc.DefaultClass)
	}
	if ann != nil && ann.ReadOnlyHint {
		return Read
	}
	return Write
}

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// ModelName builds an API-safe unique tool name ("server__tool", ≤ 64 chars).
func ModelName(server, tool string) string {
	n := unsafeName.ReplaceAllString(server, "_") + "__" + unsafeName.ReplaceAllString(tool, "_")
	if len(n) <= 64 {
		return n
	}
	sum := sha256.Sum256([]byte(server + "/" + tool))
	return n[:55] + "_" + hex.EncodeToString(sum[:4])
}

// Tools returns every tool of every connected server.
func (m *Manager) Tools() []Tool {
	var out []Tool
	for _, s := range m.servers {
		s.mu.Lock()
		out = append(out, s.tools...)
		s.mu.Unlock()
	}
	return out
}

// Servers returns the configured server names and their connection error.
func (m *Manager) Servers() map[string]error {
	out := map[string]error{}
	for _, s := range m.servers {
		s.mu.Lock()
		if s.session == nil {
			out[s.cfg.Name] = s.lastErr
			if s.lastErr == nil {
				out[s.cfg.Name] = errors.New("not connected yet")
			}
		} else {
			out[s.cfg.Name] = nil
		}
		s.mu.Unlock()
	}
	return out
}

// HasServer reports whether a server is configured.
func (m *Manager) HasServer(name string) bool { _, ok := m.byName[name]; return ok }

// Allowed reports whether t is allowed by a room allowlist of "server" or
// "server/tool" entries.
func Allowed(allow []string, t Tool) bool {
	for _, a := range allow {
		if a == t.Server || a == t.ID() {
			return true
		}
	}
	return false
}

// ForRoom returns the tools allowed by allow.
func (m *Manager) ForRoom(allow []string) []Tool {
	if len(allow) == 0 {
		return nil
	}
	var out []Tool
	for _, t := range m.Tools() {
		if Allowed(allow, t) {
			out = append(out, t)
		}
	}
	return out
}

// Call runs a tool. Transport failures reset the session so the next call
// reconnects; tool-level errors come back as Result.IsError.
func (m *Manager) Call(ctx context.Context, t Tool, input json.RawMessage) (Result, error) {
	s, ok := m.byName[t.Server]
	if !ok {
		return Result{}, fmt.Errorf("unknown tool server %q", t.Server)
	}
	sess, err := m.ensure(ctx, s)
	if err != nil {
		return Result{}, fmt.Errorf("tool server %s unavailable: %w", t.Server, err)
	}
	if m.cfg.CallTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, m.cfg.CallTimeout)
		defer cancel()
	}
	var args any = map[string]any{}
	if len(input) > 0 && string(input) != "null" {
		args = input
	}
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: t.Name, Arguments: args})
	if err != nil {
		if ctx.Err() == nil {
			s.mu.Lock()
			if s.session == sess {
				_ = sess.Close()
				s.session = nil
				s.lastErr = err
			}
			s.mu.Unlock()
		}
		return Result{}, fmt.Errorf("call %s: %w", t.ID(), err)
	}
	return Result{Text: Render(res, m.cfg.MaxResultChars), IsError: res.IsError}, nil
}

// Render turns MCP content into text for the model.
func Render(res *mcp.CallToolResult, maxChars int) string {
	var b strings.Builder
	for _, c := range res.Content {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		switch v := c.(type) {
		case *mcp.TextContent:
			b.WriteString(v.Text)
		case *mcp.ImageContent:
			fmt.Fprintf(&b, "[image %s omitted]", v.MIMEType)
		case *mcp.AudioContent:
			fmt.Fprintf(&b, "[audio %s omitted]", v.MIMEType)
		case *mcp.ResourceLink:
			fmt.Fprintf(&b, "[resource %s: %s]", v.Name, v.URI)
		case *mcp.EmbeddedResource:
			if v.Resource != nil && v.Resource.Text != "" {
				fmt.Fprintf(&b, "[resource %s]\n%s", v.Resource.URI, v.Resource.Text)
			} else if v.Resource != nil {
				fmt.Fprintf(&b, "[binary resource %s omitted]", v.Resource.URI)
			}
		default:
			b.WriteString("[unsupported content omitted]")
		}
	}
	if b.Len() == 0 && res.StructuredContent != nil {
		if raw, err := json.Marshal(res.StructuredContent); err == nil {
			b.Write(raw)
		}
	}
	text := b.String()
	if text == "" {
		text = "(no output)"
	}
	if maxChars > 0 && len([]rune(text)) > maxChars {
		r := []rune(text)
		text = string(r[:maxChars]) + fmt.Sprintf("\n[truncated: %d more characters]", len(r)-maxChars)
	}
	return text
}

// baseEnv is passed to every stdio server; nothing else from kith's
// environment leaks unless listed in the server's env.
var baseEnv = []string{"PATH", "HOME", "LANG", "LC_ALL", "TZ", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR"}

// TransportFor builds the connector for a configured server.
func TransportFor(sc config.ToolServer) Connector {
	switch sc.Transport {
	case "stdio":
		return func(context.Context) (mcp.Transport, error) {
			if len(sc.Command) == 0 {
				return nil, errors.New("stdio server has no command")
			}
			env, err := envFor(sc.Env)
			if err != nil {
				return nil, err
			}
			cmd := exec.Command(sc.Command[0], sc.Command[1:]...) //nolint:gosec,noctx // operator-configured command; lifetime is managed by the transport
			cmd.Env = env
			cmd.Stderr = os.Stderr
			return &mcp.CommandTransport{Command: cmd}, nil
		}
	case "http", "sse":
		return func(context.Context) (mcp.Transport, error) {
			headers := http.Header{}
			for h, envName := range sc.HeadersFromEnv {
				v := os.Getenv(envName)
				if v == "" {
					return nil, fmt.Errorf("environment variable %s (header %s) is not set", envName, h)
				}
				headers.Set(h, v)
			}
			hc := &http.Client{Transport: &headerTransport{base: http.DefaultTransport, headers: headers}}
			if sc.Transport == "sse" {
				return &mcp.SSEClientTransport{Endpoint: sc.URL, HTTPClient: hc}, nil
			}
			return &mcp.StreamableClientTransport{Endpoint: sc.URL, HTTPClient: hc}, nil
		}
	default:
		return func(context.Context) (mcp.Transport, error) {
			return nil, fmt.Errorf("unknown transport %q", sc.Transport)
		}
	}
}

func envFor(names []string) ([]string, error) {
	var env []string
	for _, n := range baseEnv {
		if v, ok := os.LookupEnv(n); ok {
			env = append(env, n+"="+v)
		}
	}
	for _, n := range names {
		v, ok := os.LookupEnv(n)
		if !ok {
			return nil, fmt.Errorf("environment variable %s is not set", n)
		}
		env = append(env, n+"="+v)
	}
	return env, nil
}

type headerTransport struct {
	base    http.RoundTripper
	headers http.Header
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for k, v := range t.headers {
		req.Header[k] = v
	}
	return t.base.RoundTrip(req)
}
