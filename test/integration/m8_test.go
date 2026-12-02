//go:build integration

package integration

import (
	"strings"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm/fakeapi"
	"github.com/Edu963/kith/internal/testutil/piisidecar"
)

func TestPIIFilterRedactsAndRestores(t *testing.T) {
	sc := piisidecar.New("Alice Martin")
	t.Cleanup(sc.Close)
	e := newEnv(t)
	b := e.startBot(t, func(c *config.Config) {
		c.PII = config.PII{Provider: "http", HTTP: config.PIIHTTP{URL: sc.URL, RedactPath: "/redact", Timeout: 5 * time.Second}}
	})
	b.api.SetHandler(func(r fakeapi.Request) fakeapi.Reply {
		if r.Model == b.cfg.Anthropic.CheapModel {
			return fakeapi.Reply{Model: r.Model, Text: `{"summary":"","add":[],"remove":[]}`}
		}
		return fakeapi.Reply{Text: "I'll draft the note to [PERSON_1] ([EMAIL_1])."}
	})
	alice := e.newClient(t, "alice")
	room := alice.createRoom(true, b.userID)
	alice.waitJoined(room, b.userID)
	trigger := alice.mention(room, b.userID, "write to Alice Martin at alice.martin@example.org about the outage")
	alice.waitReply(room, b.userID, trigger, "draft the note to Alice Martin (alice.martin@example.org)", 60*time.Second)

	for _, r := range b.api.Requests() {
		if txt := r.AllText(); strings.Contains(txt, "Alice Martin") || strings.Contains(txt, "alice.martin@example.org") {
			t.Fatalf("PII reached the model API:\n%s", txt)
		}
	}
}

func TestPIIFilterDownFailsClosed(t *testing.T) {
	sc := piisidecar.New("Alice Martin")
	sc.Close() // unreachable
	e := newEnv(t)
	b := e.startBot(t, func(c *config.Config) {
		c.PII = config.PII{Provider: "http", HTTP: config.PIIHTTP{URL: sc.URL, RedactPath: "/redact", Timeout: 2 * time.Second}}
	})
	alice := e.newClient(t, "alice")
	room := alice.createRoom(false, b.userID)
	alice.waitJoined(room, b.userID)
	trigger := alice.mention(room, b.userID, "hello Alice Martin")
	alice.waitReply(room, b.userID, trigger, "privacy filter is unavailable", 60*time.Second)
	if n := len(b.api.Requests()); n != 0 {
		t.Fatalf("model called %d times with the filter down", n)
	}
}
