// Package pii redacts personal data before text reaches the model and
// restores it in the model's output. With a filter enabled, redaction
// failures stop the request: kith fails closed.
//
// HTTP sidecar protocol (JSON over POST, optional "Authorization: Bearer"):
//
//	POST {url}{redact_path}   {"text": "..."} → {"text": "<redacted>", "tokens": {"<placeholder>": "<original>", ...}}
//	POST {url}{restore_path}  {"text": "..."} → {"text": "<restored>"}        (optional)
//
// "tokens" may be omitted by filters that keep the mapping server-side; then
// restore_path is used to restore output, if configured.
package pii

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Edu963/kith/internal/config"
)

// ErrUnavailable wraps every redaction failure.
var ErrUnavailable = errors.New("privacy filter unavailable")

// Redaction is one redact result.
type Redaction struct {
	Text   string
	Tokens map[string]string // placeholder → original
}

// Filter redacts text.
type Filter interface {
	Redact(ctx context.Context, text string) (Redaction, error)
	// Enabled is false for the no-op filter (lets callers skip work).
	Enabled() bool
}

// Restorer is implemented by filters that restore server-side.
type Restorer interface {
	Restore(ctx context.Context, text string) (string, error)
}

// New builds the configured filter.
func New(cfg config.PII, token config.Secret) Filter {
	if cfg.Provider != "http" {
		return Noop{}
	}
	return &HTTP{
		URL: strings.TrimRight(cfg.HTTP.URL, "/"), RedactPath: cfg.HTTP.RedactPath, RestorePath: cfg.HTTP.RestorePath,
		Token: token, Client: &http.Client{Timeout: cfg.HTTP.Timeout},
	}
}

// Noop passes text through.
type Noop struct{}

// Redact implements Filter.
func (Noop) Redact(_ context.Context, text string) (Redaction, error) {
	return Redaction{Text: text}, nil
}

// Enabled implements Filter.
func (Noop) Enabled() bool { return false }

// HTTP calls a sidecar such as Ocultar.
type HTTP struct {
	URL, RedactPath, RestorePath string
	Token                        config.Secret
	Client                       *http.Client
}

// Enabled implements Filter.
func (h *HTTP) Enabled() bool { return true }

type wire struct {
	Text   string            `json:"text"`
	Tokens map[string]string `json:"tokens,omitempty"`
}

// postRetries is how many times a transient sidecar failure (network error,
// 408, 429, 5xx) is retried. kith fails closed when the filter is down, so a
// sidecar restart shouldn't abort a task that is several turns in.
const postRetries = 2

func (h *HTTP) post(ctx context.Context, path, text string) (wire, error) {
	body, err := json.Marshal(wire{Text: text})
	if err != nil {
		return wire{}, err
	}
	delay := 200 * time.Millisecond
	for attempt := 0; ; attempt++ {
		out, err := h.postOnce(ctx, path, body)
		var se *statusError
		retryable := err != nil && (!errors.As(err, &se) || se.retryable())
		if !retryable || attempt == postRetries || ctx.Err() != nil {
			return out, err
		}
		select {
		case <-ctx.Done():
			return wire{}, errors.Join(err, ctx.Err())
		case <-time.After(delay):
		}
		delay *= 2
	}
}

type statusError struct{ status int }

func (e *statusError) Error() string { return fmt.Sprintf("status %d", e.status) }

func (e *statusError) retryable() bool {
	return e.status == http.StatusRequestTimeout || e.status == http.StatusTooManyRequests || e.status >= 500
}

func (h *HTTP) postOnce(ctx context.Context, path string, body []byte) (wire, error) {
	var out wire
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL+path, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	if !h.Token.Empty() {
		req.Header.Set("Authorization", "Bearer "+h.Token.Reveal())
	}
	resp, err := h.Client.Do(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return out, err
	}
	if resp.StatusCode/100 != 2 {
		return out, &statusError{status: resp.StatusCode}
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("invalid response: %w", err)
	}
	return out, nil
}

// Redact implements Filter. Errors never include the text.
func (h *HTTP) Redact(ctx context.Context, text string) (Redaction, error) {
	if strings.TrimSpace(text) == "" {
		return Redaction{Text: text}, nil
	}
	w, err := h.post(ctx, h.RedactPath, text)
	if err != nil {
		return Redaction{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if w.Text == "" {
		return Redaction{}, fmt.Errorf("%w: empty redaction", ErrUnavailable)
	}
	return Redaction(w), nil
}

// Restore implements Restorer when a restore path is configured.
func (h *HTTP) Restore(ctx context.Context, text string) (string, error) {
	if h.RestorePath == "" {
		return text, nil
	}
	w, err := h.post(ctx, h.RestorePath, text)
	if err != nil {
		return text, err
	}
	return w.Text, nil
}

// Session keeps one task's placeholders consistent across several Redact
// calls and restores model output.
type Session struct {
	filter Filter
	mu     sync.Mutex
	tokens map[string]string // placeholder → original
	byVal  map[string]string // original → placeholder
	keys   []string          // placeholders, longest first
}

// NewSession starts a session. A nil filter means no-op.
func NewSession(f Filter) *Session {
	if f == nil {
		f = Noop{}
	}
	return &Session{filter: f, tokens: map[string]string{}, byVal: map[string]string{}}
}

// Enabled reports whether redaction is active.
func (s *Session) Enabled() bool { return s.filter.Enabled() }

// Redact redacts text, renaming placeholders that clash with earlier ones.
func (s *Session) Redact(ctx context.Context, text string) (string, error) {
	if !s.filter.Enabled() {
		return text, nil
	}
	r, err := s.filter.Redact(ctx, text)
	if err != nil {
		return "", err
	}
	out := r.Text
	s.mu.Lock()
	defer s.mu.Unlock()
	// Merge in order of first appearance, so that when the filter gives one
	// value several placeholders ("[EMAIL_1]" and "[EMAIL_2]"), the one the
	// model sees is always the first, whatever the map order.
	order := make([]string, 0, len(r.Tokens))
	for k := range r.Tokens {
		order = append(order, k)
	}
	pos := func(k string) int {
		if i := strings.Index(out, k); i >= 0 {
			return i
		}
		return len(out)
	}
	sort.Slice(order, func(i, j int) bool {
		if pi, pj := pos(order[i]), pos(order[j]); pi != pj {
			return pi < pj
		}
		return order[i] < order[j]
	})
	// Replace longest placeholders first so "[P_1]" doesn't clobber "[P_10]".
	newKeys := append([]string(nil), order...)
	sortLongestFirst(newKeys)
	renames := map[string]string{}
	for _, k := range order {
		orig := r.Tokens[k]
		if existing, ok := s.byVal[orig]; ok {
			if existing != k {
				renames[k] = existing
			}
			continue
		}
		final := k
		for i := 2; ; i++ {
			if _, clash := s.tokens[final]; !clash {
				break
			}
			final = fmt.Sprintf("%s#%d", k, i)
		}
		if final != k {
			renames[k] = final
		}
		s.tokens[final] = orig
		s.byVal[orig] = final
	}
	if len(renames) > 0 {
		// Two passes through unique markers, longest placeholder first, so
		// renames can't chain (a→b, b→c) or clobber overlapping names.
		final := make([]string, len(newKeys))
		for i, k := range newKeys {
			out = strings.ReplaceAll(out, k, fmt.Sprintf("\x00%d\x00", i))
			final[i] = k
			if to, ok := renames[k]; ok {
				final[i] = to
			}
		}
		for i := range newKeys {
			out = strings.ReplaceAll(out, fmt.Sprintf("\x00%d\x00", i), final[i])
		}
	}
	s.keys = s.keys[:0]
	for k := range s.tokens {
		s.keys = append(s.keys, k)
	}
	sortLongestFirst(s.keys)
	return out, nil
}

// sortLongestFirst orders placeholders longest first, then alphabetically.
func sortLongestFirst(keys []string) {
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
}

// Restore replaces placeholders in model output with the originals.
func (s *Session) Restore(ctx context.Context, text string) string {
	if !s.filter.Enabled() || text == "" {
		return text
	}
	// Copy the pairs under the lock: Redact may add tokens concurrently (tool
	// output is redacted while the reply streamer restores), and an unlocked
	// map read racing that write is a fatal runtime error.
	s.mu.Lock()
	pairs := make([]string, 0, 2*len(s.keys))
	for _, k := range s.keys {
		pairs = append(pairs, k, s.tokens[k])
	}
	s.mu.Unlock()
	if len(pairs) == 0 {
		if r, ok := s.filter.(Restorer); ok {
			rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if restored, err := r.Restore(rctx, text); err == nil {
				return restored
			}
		}
		return text
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// RestoreJSON restores placeholders inside the string values of a JSON
// document (tool arguments), keeping it valid JSON.
func (s *Session) RestoreJSON(ctx context.Context, raw json.RawMessage) json.RawMessage {
	if !s.filter.Enabled() || len(raw) == 0 {
		return raw
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	v = s.walk(ctx, v)
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

func (s *Session) walk(ctx context.Context, v any) any {
	switch t := v.(type) {
	case string:
		return s.Restore(ctx, t)
	case []any:
		for i := range t {
			t[i] = s.walk(ctx, t[i])
		}
		return t
	case map[string]any:
		for k, val := range t {
			t[k] = s.walk(ctx, val)
		}
		return t
	default:
		return v
	}
}
