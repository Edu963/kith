// Package piisidecar is a fake PII filter speaking kith's HTTP protocol. It
// replaces known names and e-mail addresses with numbered placeholders.
package piisidecar

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var emailRe = regexp.MustCompile(`[\w.+-]+@[\w-]+\.[\w.]+`)

// Server is the fake sidecar.
type Server struct {
	*httptest.Server
	Names []string // names to redact
	// ServerSide keeps the map server-side (no "tokens" in the response).
	ServerSide bool
	// Fail makes every request return 503.
	Fail bool

	mu       sync.Mutex
	vault    map[string]string
	Seen     []string // texts received (for assertions)
	AuthSeen []string
}

// New starts a sidecar.
func New(names ...string) *Server {
	s := &Server{Names: names, vault: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /redact", s.redact)
	mux.HandleFunc("POST /restore", s.restore)
	s.Server = httptest.NewServer(mux)
	return s
}

type wire struct {
	Text   string            `json:"text"`
	Tokens map[string]string `json:"tokens,omitempty"`
}

func (s *Server) redact(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	fail := s.Fail
	s.AuthSeen = append(s.AuthSeen, r.Header.Get("Authorization"))
	s.mu.Unlock()
	if fail {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	var in wire
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.Seen = append(s.Seen, in.Text)
	s.mu.Unlock()
	tokens := map[string]string{}
	text := in.Text
	names := append([]string(nil), s.Names...)
	sort.Slice(names, func(i, j int) bool { return len(names[i]) > len(names[j]) })
	n := 0
	for _, name := range names {
		if strings.Contains(text, name) {
			n++
			ph := fmt.Sprintf("[PERSON_%d]", n) // numbering restarts per request on purpose
			tokens[ph] = name
			text = strings.ReplaceAll(text, name, ph)
		}
	}
	e := 0
	text = emailRe.ReplaceAllStringFunc(text, func(m string) string {
		e++
		ph := fmt.Sprintf("[EMAIL_%d]", e)
		tokens[ph] = m
		return ph
	})
	out := wire{Text: text, Tokens: tokens}
	if s.ServerSide {
		s.mu.Lock()
		for k, v := range tokens {
			s.vault[k] = v
		}
		s.mu.Unlock()
		out.Tokens = nil
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request) {
	var in wire
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	text := in.Text
	for k, v := range s.vault {
		text = strings.ReplaceAll(text, k, v)
	}
	s.mu.Unlock()
	_ = json.NewEncoder(w).Encode(wire{Text: text})
}

// SetFail toggles failure mode.
func (s *Server) SetFail(f bool) { s.mu.Lock(); s.Fail = f; s.mu.Unlock() }

// AllSeen joins every text the sidecar received.
func (s *Server) AllSeen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.Seen, "\n")
}
