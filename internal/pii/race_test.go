package pii

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/config"
)

// countingFilter returns a new placeholder on every call, so each Redact
// writes to the session's token map.
type countingFilter struct{ n atomic.Int64 }

func (f *countingFilter) Enabled() bool { return true }

func (f *countingFilter) Redact(_ context.Context, text string) (Redaction, error) {
	k := fmt.Sprintf("[P_%d]", f.n.Add(1))
	return Redaction{Text: k, Tokens: map[string]string{k: text}}, nil
}

// Regression: Restore read the token map outside the lock while Redact wrote
// to it (reply streaming vs. tool output), a fatal error under load. Run with
// -race.
func TestRestoreConcurrentWithRedact(t *testing.T) {
	s := NewSession(&countingFilter{})
	ctx := context.Background()
	if _, err := s.Redact(ctx, "seed"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 500 {
			if _, err := s.Redact(ctx, fmt.Sprintf("value %d", i)); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 500 {
			_ = s.Restore(ctx, "hello [P_1]")
		}
	}()
	wg.Wait()
	if got := s.Restore(ctx, "hello [P_1]"); got != "hello seed" {
		t.Fatalf("restore = %q", got)
	}
}

func TestSidecarTransientFailureIsRetried(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"text":"[PERSON_1]","tokens":{"[PERSON_1]":"Alice"}}`))
	}))
	defer srv.Close()
	got, err := NewSession(httpFilter(srv.URL)).Redact(context.Background(), "Alice")
	if err != nil || got != "[PERSON_1]" || calls.Load() != 2 {
		t.Fatalf("got %q err %v after %d calls", got, err, calls.Load())
	}
}

func TestSidecarClientErrorIsNotRetried(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	f := New(config.PII{Provider: "http", HTTP: config.PIIHTTP{URL: srv.URL, RedactPath: "/redact", Timeout: time.Second}}, config.Secret{})
	_, err := NewSession(f).Redact(context.Background(), "Alice")
	if err == nil || !strings.Contains(err.Error(), "status 401") || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
}
