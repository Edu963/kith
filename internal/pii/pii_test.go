package pii

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm"
	"github.com/Edu963/kith/internal/llm/fakeapi"
	"github.com/Edu963/kith/internal/testutil/piisidecar"
)

func httpFilter(url string) Filter {
	return New(config.PII{Provider: "http", HTTP: config.PIIHTTP{URL: url, RedactPath: "/redact", RestorePath: "/restore", Timeout: 2 * time.Second}}, config.NewSecret("pii-token"))
}

func TestNoop(t *testing.T) {
	s := NewSession(New(config.PII{Provider: "none"}, config.Secret{}))
	out, err := s.Redact(context.Background(), "Alice Martin <alice@example.org>")
	if err != nil || out != "Alice Martin <alice@example.org>" || s.Enabled() {
		t.Fatalf("%q %v", out, err)
	}
}

func TestSessionRedactRestoreAndMerge(t *testing.T) {
	sc := piisidecar.New("Alice Martin", "Bob Stone")
	defer sc.Close()
	ctx := context.Background()
	s := NewSession(httpFilter(sc.URL))

	a, err := s.Redact(ctx, "Alice Martin (alice@example.org) asked about the deploy.")
	if err != nil {
		t.Fatal(err)
	}
	if a != "[PERSON_1] ([EMAIL_1]) asked about the deploy." {
		t.Fatalf("redacted = %q", a)
	}
	// The sidecar numbers from 1 again; Bob must not collide with Alice.
	b, _ := s.Redact(ctx, "Bob Stone replied to Alice Martin.")
	if strings.Contains(b, "Bob") || strings.Count(b, "[PERSON_1]") != 1 {
		t.Fatalf("second redaction = %q", b)
	}
	restored := s.Restore(ctx, "Tell "+strings.Fields(b)[0]+" "+strings.Fields(b)[1]+" and [PERSON_1] at [EMAIL_1].")
	if !strings.Contains(restored, "Alice Martin at alice@example.org") || !strings.Contains(restored, "Bob Stone") {
		t.Fatalf("restored = %q (b = %q)", restored, b)
	}
	args := s.RestoreJSON(ctx, json.RawMessage(`{"to":"[EMAIL_1]","cc":["[PERSON_1]"],"n":3}`))
	var v map[string]any
	_ = json.Unmarshal(args, &v)
	if v["to"] != "alice@example.org" || v["cc"].([]any)[0] != "Alice Martin" || v["n"] != 3.0 {
		t.Fatalf("restored JSON = %s", args)
	}
	if sc.AuthSeen[0] != "Bearer pii-token" {
		t.Fatal("bearer token not sent")
	}
}

func TestFailsClosedWithoutLeakingText(t *testing.T) {
	sc := piisidecar.New("Alice")
	sc.SetFail(true)
	defer sc.Close()
	s := NewSession(httpFilter(sc.URL))
	_, err := s.Redact(context.Background(), "secret text about Alice")
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "secret text") {
		t.Fatalf("err = %v", err)
	}
	sc.Close()
	if _, err := NewSession(httpFilter(sc.URL)).Redact(context.Background(), "x y z"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unreachable sidecar: %v", err)
	}
}

func TestServerSideRestore(t *testing.T) {
	sc := piisidecar.New("Alice Martin")
	sc.ServerSide = true
	defer sc.Close()
	s := NewSession(httpFilter(sc.URL))
	r, err := s.Redact(context.Background(), "ping Alice Martin")
	if err != nil || r != "ping [PERSON_1]" {
		t.Fatalf("%q %v", r, err)
	}
	if got := s.Restore(context.Background(), "Hello [PERSON_1]!"); got != "Hello Alice Martin!" {
		t.Fatalf("server-side restore = %q", got)
	}
}

func TestOverlappingPlaceholders(t *testing.T) {
	f := &staticFilter{results: []Redaction{
		{Text: "P1 P10", Tokens: map[string]string{"P1": "Ann", "P10": "Ben"}},
		{Text: "P1 P10", Tokens: map[string]string{"P1": "Cid", "P10": "Ben"}},
	}}
	s := NewSession(f)
	ctx := context.Background()
	first, _ := s.Redact(ctx, "x")
	second, _ := s.Redact(ctx, "y")
	if first != "P1 P10" || second != "P1#2 P10" {
		t.Fatalf("first=%q second=%q", first, second)
	}
	if got := s.Restore(ctx, "P1 P10 P1#2"); got != "Ann Ben Cid" {
		t.Fatalf("restore = %q", got)
	}
}

type staticFilter struct {
	results []Redaction
	i       int
}

func (f *staticFilter) Enabled() bool { return true }
func (f *staticFilter) Redact(context.Context, string) (Redaction, error) {
	r := f.results[f.i]
	f.i++
	return r, nil
}

func TestClientWrapper(t *testing.T) {
	sc := piisidecar.New("Alice Martin")
	defer sc.Close()
	api := fakeapi.New()
	defer api.Close()
	api.Script(fakeapi.Reply{Text: `{"note":"[PERSON_1] prefers email"}`})
	inner := llm.NewAnthropic(llm.AnthropicOptions{APIKey: config.NewSecret("k"), BaseURL: api.URL, BaseBackoff: time.Millisecond})
	errs := 0
	c := &Client{Inner: inner, Filter: httpFilter(sc.URL), OnError: func() { errs++ }}
	resp, err := c.Stream(context.Background(), llm.Request{Model: "m", MaxTokens: 10, Messages: []llm.Message{llm.UserText("Alice Martin prefers email")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := api.Requests()[0].AllText(); strings.Contains(got, "Alice") || !strings.Contains(got, "[PERSON_1]") {
		t.Fatalf("model saw %q", got)
	}
	if resp.Text() != `{"note":"Alice Martin prefers email"}` {
		t.Fatalf("response not restored: %q", resp.Text())
	}
	sc.SetFail(true)
	if _, err := c.Stream(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{llm.UserText("Alice Martin")}}, nil); err == nil || errs != 1 {
		t.Fatalf("wrapper must fail closed: %v errs=%d", err, errs)
	}
	if len(api.Requests()) != 1 {
		t.Fatal("model was called although redaction failed")
	}
}

func TestSessionMergesDuplicatePlaceholdersDeterministically(t *testing.T) {
	sc := piisidecar.New("Alice Martin")
	defer sc.Close()
	f := New(config.PII{Provider: "http", HTTP: config.PIIHTTP{URL: sc.URL, RedactPath: "/redact", Timeout: 2 * time.Second}}, config.Secret{})
	for i := 0; i < 50; i++ {
		s := NewSession(f)
		out, err := s.Redact(context.Background(), "Alice Martin (alice.martin@example.org); cc alice.martin@example.org")
		if err != nil {
			t.Fatal(err)
		}
		if out != "[PERSON_1] ([EMAIL_1]); cc [EMAIL_1]" {
			t.Fatalf("run %d: %q", i, out)
		}
		if got := s.Restore(context.Background(), "mail [EMAIL_1]"); got != "mail alice.martin@example.org" {
			t.Fatalf("restore = %q", got)
		}
	}
}
