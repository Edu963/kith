//go:build integration

// Package integration runs kith against a real Synapse homeserver
// (dev/docker-compose.yml). Run with `make integration`.
package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto/cryptohelper"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/bot"
	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/dbopen"
	"github.com/Edu963/kith/internal/llm/fakeapi"
	"github.com/Edu963/kith/internal/testutil/synapseadmin"
)

type env struct {
	hs, secret string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	hs, secret := os.Getenv("KITH_IT_HOMESERVER"), os.Getenv("KITH_IT_SHARED_SECRET")
	if hs == "" || secret == "" {
		t.Skip("KITH_IT_HOMESERVER / KITH_IT_SHARED_SECRET not set; run `make integration`")
	}
	return &env{hs: hs, secret: secret}
}

func randSuffix() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// register creates a fresh user and returns its ID and password.
func (e *env) register(t *testing.T, prefix string) (id.UserID, string) {
	t.Helper()
	name := prefix + "-" + randSuffix()
	pw := "pw-" + randSuffix()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reg, err := synapseadmin.Register(ctx, e.hs, e.secret, name, pw, false)
	if err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
	return id.UserID(reg.UserID), pw
}

// testClient is a human-like Matrix user with E2EE.
type testClient struct {
	t      *testing.T
	cli    *mautrix.Client
	helper *cryptohelper.CryptoHelper
	mu     sync.Mutex
	events []*event.Event
	notify chan struct{}
}

func (e *env) newClient(t *testing.T, prefix string) *testClient {
	t.Helper()
	userID, pw := e.register(t, prefix)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cli, err := mautrix.NewClient(e.hs, userID, "")
	if err != nil {
		t.Fatal(err)
	}
	db, err := dbopen.SQLite(ctx, filepath.Join(t.TempDir(), "client.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	dbu, err := wrapDB(db)
	if err != nil {
		t.Fatal(err)
	}
	helper, err := cryptohelper.NewCryptoHelper(cli, []byte("test-pickle"), dbu)
	if err != nil {
		t.Fatal(err)
	}
	helper.LoginAs = &mautrix.ReqLogin{
		Type:       mautrix.AuthTypePassword,
		Identifier: mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: string(userID)},
		Password:   pw, StoreCredentials: true,
	}
	if err := helper.Init(ctx); err != nil {
		t.Fatalf("client crypto init: %v", err)
	}
	cli.Crypto = helper
	tc := &testClient{t: t, cli: cli, helper: helper, notify: make(chan struct{}, 1)}
	syncer := cli.Syncer.(*mautrix.DefaultSyncer)
	record := func(_ context.Context, evt *event.Event) {
		tc.mu.Lock()
		tc.events = append(tc.events, evt)
		tc.mu.Unlock()
		select {
		case tc.notify <- struct{}{}:
		default:
		}
	}
	syncer.OnEventType(event.EventMessage, record)
	syncer.OnEventType(event.EventReaction, record)
	syncer.OnEventType(event.StateMember, record)
	go func() { _ = cli.SyncWithContext(ctx) }()
	return tc
}

func (tc *testClient) crypto() *cryptohelper.CryptoHelper { return tc.helper }

// waitFor returns the first recorded event matching pred.
func (tc *testClient) waitFor(timeout time.Duration, what string, pred func(*event.Event) bool) *event.Event {
	tc.t.Helper()
	deadline := time.After(timeout)
	for {
		tc.mu.Lock()
		for _, evt := range tc.events {
			if pred(evt) {
				tc.mu.Unlock()
				return evt
			}
		}
		tc.mu.Unlock()
		select {
		case <-tc.notify:
		case <-time.After(200 * time.Millisecond):
		case <-deadline:
			tc.t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
	}
}

func (tc *testClient) createRoom(encrypted bool, invite ...id.UserID) id.RoomID {
	tc.t.Helper()
	return tc.createRoomOpts(encrypted, false, invite...)
}

func (tc *testClient) createRoomOpts(encrypted, direct bool, invite ...id.UserID) id.RoomID {
	tc.t.Helper()
	req := &mautrix.ReqCreateRoom{Preset: "private_chat", Invite: invite, IsDirect: direct}
	if !direct {
		req.Name = "kith test " + randSuffix()
	}
	if encrypted {
		req.InitialState = []*event.Event{{
			Type:    event.StateEncryption,
			Content: event.Content{Parsed: &event.EncryptionEventContent{Algorithm: id.AlgorithmMegolmV1}},
		}}
	}
	resp, err := tc.cli.CreateRoom(context.Background(), req)
	if err != nil {
		tc.t.Fatalf("create room: %v", err)
	}
	return resp.RoomID
}

func (tc *testClient) waitJoined(room id.RoomID, user id.UserID) {
	tc.t.Helper()
	tc.waitFor(60*time.Second, string(user)+" to join", func(evt *event.Event) bool {
		return evt.RoomID == room && evt.Type == event.StateMember && evt.GetStateKey() == string(user) &&
			evt.Content.AsMember().Membership == event.MembershipJoin
	})
}

// mention sends a message with an intentional mention of user.
func (tc *testClient) mention(room id.RoomID, user id.UserID, text string) id.EventID {
	tc.t.Helper()
	content := &event.MessageEventContent{
		MsgType:  event.MsgText,
		Body:     fmt.Sprintf("%s: %s", user.Localpart(), text),
		Mentions: &event.Mentions{UserIDs: []id.UserID{user}},
	}
	resp, err := tc.cli.SendMessageEvent(context.Background(), room, event.EventMessage, content)
	if err != nil {
		tc.t.Fatalf("send: %v", err)
	}
	return resp.EventID
}

func (tc *testClient) say(room id.RoomID, text string) id.EventID {
	tc.t.Helper()
	resp, err := tc.cli.SendText(context.Background(), room, text)
	if err != nil {
		tc.t.Fatalf("send: %v", err)
	}
	return resp.EventID
}

func (tc *testClient) react(room id.RoomID, target id.EventID, key string) {
	tc.t.Helper()
	if _, err := tc.cli.SendReaction(context.Background(), room, target, key); err != nil {
		tc.t.Fatalf("react: %v", err)
	}
}

// threadReply matches a message from sender in the thread rooted at root.
func threadReply(room id.RoomID, sender id.UserID, root id.EventID, contains string) func(*event.Event) bool {
	return func(evt *event.Event) bool {
		if evt.RoomID != room || evt.Sender != sender || evt.Type != event.EventMessage {
			return false
		}
		c := evt.Content.AsMessage()
		if c.RelatesTo == nil || c.RelatesTo.GetThreadParent() != root {
			return false
		}
		return contains == "" || strings.Contains(c.Body, contains)
	}
}

// latestBody follows m.replace edits and returns the newest body of target.
func (tc *testClient) latestBody(target id.EventID) string {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	body := ""
	for _, evt := range tc.events {
		if evt.Type != event.EventMessage {
			continue
		}
		c := evt.Content.AsMessage()
		if evt.ID == target {
			body = c.Body
		}
		if c.RelatesTo != nil && c.RelatesTo.Type == event.RelReplace && c.RelatesTo.EventID == target && c.NewContent != nil {
			body = c.NewContent.Body
		}
	}
	return body
}

type runningBot struct {
	api    *fakeapi.Server
	bot    *bot.Bot
	cfg    *config.Config
	userID id.UserID
	cancel context.CancelFunc
	done   chan error
}

// botAccount identifies a bot's account and persistent state.
type botAccount struct {
	userID  id.UserID
	pw      string
	dataDir string
	pickle  string
}

func (e *env) newBotAccount(t *testing.T) botAccount {
	userID, pw := e.register(t, "kith")
	return botAccount{userID: userID, pw: pw, dataDir: t.TempDir(), pickle: "it-pickle-" + randSuffix()}
}

// startBot registers a bot account and runs kith in-process.
func (e *env) startBot(t *testing.T, mutate func(*config.Config)) *runningBot {
	t.Helper()
	return e.startBotAs(t, e.newBotAccount(t), mutate)
}

// startBotAs runs kith in-process with an existing account and data dir.
func (e *env) startBotAs(t *testing.T, acct botAccount, mutate func(*config.Config)) *runningBot {
	t.Helper()
	userID := acct.userID
	cfg := config.Defaults()
	cfg.DataDir = acct.dataDir
	cfg.HTTP.Listen = "127.0.0.1:0"
	cfg.Matrix.Homeserver = e.hs
	cfg.Matrix.UserID = string(userID)
	cfg.Matrix.InvitePolicy = "any"
	cfg.Secrets.MatrixPassword = config.NewSecret(acct.pw)
	cfg.Secrets.PickleKey = config.NewSecret(acct.pickle)
	cfg.Secrets.AnthropicAPIKey = config.NewSecret("sk-ant-test-not-real")
	api := fakeapi.New()
	t.Cleanup(api.Close)
	cfg.Anthropic.BaseURL = api.URL
	// Same fake, OpenAI-compatible format; used when a test selects provider openai.
	cfg.OpenAI.BaseURL = api.URL + "/v1"
	cfg.Agent.StreamEditInterval = 300 * time.Millisecond
	if mutate != nil {
		mutate(&cfg)
	}
	cfg.ApplyDerivedDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("bot config: %v", err)
	}
	log := slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithCancel(context.Background())
	rb := &runningBot{api: api, cfg: &cfg, userID: userID, cancel: cancel, done: make(chan error, 1)}
	ready := make(chan *bot.Bot, 1)
	go func() {
		rb.done <- bot.Run(ctx, &cfg, log, bot.Options{Version: "it", OnReady: func(b *bot.Bot) { ready <- b }})
	}()
	select {
	case rb.bot = <-ready:
	case err := <-rb.done:
		t.Fatalf("bot exited during startup: %v", err)
	case <-time.After(90 * time.Second):
		t.Fatal("bot did not start")
	}
	t.Cleanup(rb.stop)
	// Wait for the first sync.
	deadline := time.Now().Add(60 * time.Second)
	for rb.bot.Chat().Ready(context.Background()) != nil {
		if time.Now().After(deadline) {
			t.Fatal("bot never completed a sync")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return rb
}

// stop shuts the bot down and waits for it to exit.
func (rb *runningBot) stop() {
	rb.cancel()
	select {
	case <-rb.done:
	case <-time.After(15 * time.Second):
	}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

var _ io.Writer = testWriter{}
