package matrix

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/crypto/cryptohelper"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/format"
	"maunium.net/go/mautrix/id"
	"maunium.net/go/mautrix/sqlstatestore"

	"github.com/Edu963/kith/internal/config"
)

// Options configures a Client.
type Options struct {
	Homeserver      string
	UserID          string
	DeviceName      string
	DisplayName     string
	Password        config.Secret
	AccessToken     config.Secret
	PickleKey       config.Secret
	RecoveryKey     config.Secret
	E2EE            bool
	Bootstrap       bool
	RecoveryKeyFile string
	ShareKeysTrust  string
	InvitePolicy    string
	AllowedInviters []string
	// DB holds the mautrix state store (and crypto store when E2EE is on).
	DB        *sql.DB
	DBDialect string // "sqlite" or "postgres"
	Log       *slog.Logger
	// CatchUpWindow: messages older than startup minus this are not
	// treated as new triggers (e.g. after downtime). Default 10 minutes.
	CatchUpWindow time.Duration
	// OnSyncError is called for each failed sync (metrics hook).
	OnSyncError func(error)
	// OnDecryptError is called for each undecryptable event (metrics hook).
	OnDecryptError func()
}

// Client is kith's Matrix connection.
type Client struct {
	opts    Options
	cli     *mautrix.Client
	crypto  *cryptohelper.CryptoHelper
	log     *slog.Logger
	history *historyCache

	handler   atomic.Pointer[handlerBox]
	startedAt time.Time
	lastSync  atomic.Int64
	roomInit  sync.Map  // id.RoomID → *roomInit
	backfills sync.Map  // id.RoomID → *sync.Mutex (one backfill per room at a time)
	ownEvents *eventSet // events we sent, for reply detection (bounded)
	joining   sync.Map  // id.RoomID → struct{} (invites being handled)

	directMu sync.RWMutex
	direct   map[id.RoomID]bool // rooms the bot was invited to as a DM (m.direct)
}

type handlerBox struct{ h Handler }

// roomInit tracks loading a room's state. A failed load is retried, but not
// more often than roomStateRetry, so a failing room can't stall the sync loop.
type roomInit struct {
	mu      sync.Mutex
	done    bool
	lastTry time.Time
}

const roomStateRetry = 30 * time.Second

// ownEventsCap bounds the set of event IDs the bot sent. Recent bot messages
// are also in the history cache; this covers replies to older ones.
const ownEventsCap = 10_000

// New logs in, initialises encryption (if enabled) and prepares the syncer.
// It does not start syncing; call Run.
func New(ctx context.Context, opts Options) (*Client, error) {
	if opts.CatchUpWindow == 0 {
		opts.CatchUpWindow = 10 * time.Minute
	}
	log := opts.Log
	cli, err := mautrix.NewClient(opts.Homeserver, id.UserID(opts.UserID), "")
	if err != nil {
		return nil, fmt.Errorf("create matrix client: %w", err)
	}
	cli.Log = newZerolog(ctx, log)
	cli.DefaultHTTPRetries = 4 // also honours 429 Retry-After
	cli.MaxHTTPBackoff = time.Minute

	c := &Client{opts: opts, cli: cli, log: log, history: newHistoryCache(300), ownEvents: newEventSet(ownEventsCap), startedAt: time.Now(), direct: map[id.RoomID]bool{}}

	dialect := opts.DBDialect
	if dialect == "" {
		dialect = "sqlite"
	}
	db, err := dbutil.NewWithDB(opts.DB, dialect)
	if err != nil {
		return nil, fmt.Errorf("wrap matrix db: %w", err)
	}
	db.Log = dbutil.ZeroLogger(cli.Log.With().Str("db", "matrix").Logger())

	if opts.E2EE {
		if err := c.initCrypto(ctx, db); err != nil {
			return nil, err
		}
	} else {
		if err := c.loginPlain(ctx); err != nil {
			return nil, err
		}
		ss := sqlstatestore.NewSQLStateStore(db, dbutil.ZeroLogger(cli.Log), false)
		if err := ss.Upgrade(ctx); err != nil {
			return nil, fmt.Errorf("upgrade state store: %w", err)
		}
		cli.StateStore = ss
		cli.Syncer.(mautrix.ExtensibleSyncer).OnEvent(cli.StateStoreSyncHandler)
	}

	syncer := cli.Syncer.(*mautrix.DefaultSyncer)
	syncer.OnSync(c.filterOldEvents)
	syncer.OnEventType(event.EventMessage, c.onMessage)
	syncer.OnEventType(event.EventReaction, c.onReaction)
	syncer.OnEventType(event.StateMember, c.onMember)
	syncer.OnSync(func(context.Context, *mautrix.RespSync, string) bool {
		c.lastSync.Store(time.Now().UnixMilli())
		return true
	})

	c.loadDirectRooms(ctx)
	if opts.DisplayName != "" {
		if prof, err := cli.GetOwnDisplayName(ctx); err == nil && prof.DisplayName != opts.DisplayName {
			if err := cli.SetDisplayName(ctx, opts.DisplayName); err != nil {
				log.Warn("could not set display name", "err", err)
			}
		}
	}
	log.Info("matrix client ready", "user_id", cli.UserID, "device_id", cli.DeviceID, "e2ee", opts.E2EE)
	return c, nil
}

func (c *Client) loginPlain(ctx context.Context) error {
	if !c.opts.AccessToken.Empty() {
		c.cli.AccessToken = c.opts.AccessToken.Reveal()
		who, err := c.cli.Whoami(ctx)
		if err != nil {
			return fmt.Errorf("whoami with access token: %w", err)
		}
		c.cli.UserID, c.cli.DeviceID = who.UserID, who.DeviceID
		return nil
	}
	_, err := c.cli.Login(ctx, c.loginRequest())
	if err != nil {
		return fmt.Errorf("password login: %w", err)
	}
	return nil
}

func (c *Client) loginRequest() *mautrix.ReqLogin {
	return &mautrix.ReqLogin{
		Type:                     mautrix.AuthTypePassword,
		Identifier:               mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: c.opts.UserID},
		Password:                 c.opts.Password.Reveal(),
		InitialDeviceDisplayName: c.opts.DeviceName,
		StoreCredentials:         true,
	}
}

func (c *Client) initCrypto(ctx context.Context, db *dbutil.Database) error {
	helper, err := cryptohelper.NewCryptoHelper(c.cli, []byte(c.opts.PickleKey.Reveal()), db)
	if err != nil {
		return fmt.Errorf("crypto helper: %w", err)
	}
	if !c.opts.AccessToken.Empty() {
		c.cli.AccessToken = c.opts.AccessToken.Reveal()
		who, err := c.cli.Whoami(ctx)
		if err != nil {
			return fmt.Errorf("whoami with access token: %w", err)
		}
		if who.DeviceID == "" {
			return errors.New("access token has no device ID; E2EE needs a device-bound token")
		}
		c.cli.UserID, c.cli.DeviceID = who.UserID, who.DeviceID
	} else {
		helper.LoginAs = c.loginRequest()
	}
	helper.DecryptErrorCallback = func(evt *event.Event, err error) {
		c.log.Warn("could not decrypt event", "room_id", evt.RoomID, "event_id", evt.ID, "sender", evt.Sender, "err", err)
		if c.opts.OnDecryptError != nil {
			c.opts.OnDecryptError()
		}
	}
	if err := helper.Init(ctx); err != nil {
		return fmt.Errorf("init crypto: %w", err)
	}
	c.cli.Crypto = helper
	c.crypto = helper

	mach := helper.Machine()
	switch c.opts.ShareKeysTrust {
	case "cross_signed_tofu":
		mach.SendKeysMinTrust = id.TrustStateCrossSignedTOFU
		mach.ShareKeysMinTrust = id.TrustStateCrossSignedTOFU
	case "cross_signed_verified":
		mach.SendKeysMinTrust = id.TrustStateCrossSignedVerified
		mach.ShareKeysMinTrust = id.TrustStateCrossSignedVerified
	default:
		mach.SendKeysMinTrust = id.TrustStateUnset
	}
	if err := c.bootstrapCrossSigning(ctx, mach); err != nil {
		// Not fatal: the bot works, but its device shows as unverified.
		c.log.Error("cross-signing setup failed; the bot's device will show as unverified", "err", err)
	}
	return nil
}

// bootstrapCrossSigning makes the bot's device cross-signed:
//   - with a recovery key (env, or the file written on first bootstrap):
//     fetch the cross-signing keys from secret storage and sign this device;
//   - with no keys on the server yet: generate them, store them in secret
//     storage, sign this device and write the new recovery key to a 0600 file.
//
// The recovery key itself is never logged.
func (c *Client) bootstrapCrossSigning(ctx context.Context, mach *crypto.OlmMachine) error {
	recoveryKey := c.opts.RecoveryKey.Reveal()
	if recoveryKey == "" && c.opts.RecoveryKeyFile != "" {
		if raw, err := os.ReadFile(c.opts.RecoveryKeyFile); err == nil {
			recoveryKey = strings.TrimSpace(string(raw))
		}
	}
	if recoveryKey != "" {
		if err := mach.VerifyWithRecoveryKey(ctx, recoveryKey); err != nil {
			return fmt.Errorf("verify with recovery key: %w", err)
		}
		c.log.Info("device cross-signed using the recovery key")
		return nil
	}
	existing, err := mach.GetOwnCrossSigningPublicKeys(ctx)
	if err != nil {
		return fmt.Errorf("fetch own cross-signing keys: %w", err)
	}
	if existing != nil {
		c.log.Warn("the bot account already has cross-signing keys but no recovery key was given; set KITH_RECOVERY_KEY to verify this device")
		return nil
	}
	if !c.opts.Bootstrap {
		c.log.Info("cross-signing bootstrap disabled; the bot's device stays unverified")
		return nil
	}
	if c.opts.Password.Empty() {
		return errors.New("bootstrapping cross-signing needs KITH_MATRIX_PASSWORD (user-interactive auth)")
	}
	key, _, err := mach.GenerateAndUploadCrossSigningKeysWithPassword(ctx, c.opts.Password.Reveal(), "")
	if err != nil {
		return fmt.Errorf("generate cross-signing keys: %w", err)
	}
	if err := mach.SignOwnDevice(ctx, mach.OwnIdentity()); err != nil {
		return fmt.Errorf("sign own device: %w", err)
	}
	if err := mach.SignOwnMasterKey(ctx); err != nil {
		return fmt.Errorf("sign own master key: %w", err)
	}
	if err := writeSecretFile(c.opts.RecoveryKeyFile, key+"\n"); err != nil {
		return fmt.Errorf("cross-signing keys were created but saving the recovery key failed: %w", err)
	}
	c.log.Warn("created cross-signing keys; the recovery key was written to a file — move it to your secret store and set KITH_RECOVERY_KEY",
		"file", c.opts.RecoveryKeyFile)
	return nil
}

func writeSecretFile(path, content string) error {
	if path == "" {
		return errors.New("no recovery_key_file configured")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o600)
}

// SetHandler sets the event handler. Must be called before Run.
func (c *Client) SetHandler(h Handler) { c.handler.Store(&handlerBox{h: h}) }

// BotUserID returns the bot's own user ID.
func (c *Client) BotUserID() id.UserID { return c.cli.UserID }

// DeviceID returns the bot's device ID.
func (c *Client) DeviceID() id.DeviceID { return c.cli.DeviceID }

// Raw exposes the underlying mautrix client (for tests and advanced use).
func (c *Client) Raw() *mautrix.Client { return c.cli }

// Run syncs until ctx is cancelled, reconnecting with exponential backoff.
func (c *Client) Run(ctx context.Context) error {
	syncer := c.cli.Syncer.(*mautrix.DefaultSyncer)
	_ = syncer
	backoff := time.Second
	var lastFailSync int64
	for {
		err := c.cli.SyncWithContext(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, mautrix.MUnknownToken) {
			return fmt.Errorf("access token rejected: %w", err)
		}
		if c.opts.OnSyncError != nil {
			c.opts.OnSyncError(err)
		}
		// A sync succeeded since the last failure: this is a new outage, so
		// start again from the shortest delay.
		if last := c.lastSync.Load(); last > lastFailSync {
			lastFailSync = last
			backoff = time.Second
		}
		c.log.Warn("sync stopped; reconnecting", "err", err, "retry_in", backoff.String())
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 2*time.Minute)
	}
}

// Ready reports whether a sync completed recently.
func (c *Client) Ready(context.Context) error {
	last := c.lastSync.Load()
	if last == 0 {
		return errors.New("no successful sync yet")
	}
	if age := time.Since(time.UnixMilli(last)); age > 3*time.Minute {
		return fmt.Errorf("last successful sync %s ago", age.Round(time.Second))
	}
	return nil
}

// Close releases the crypto store.
func (c *Client) Close() error {
	if c.crypto != nil {
		return c.crypto.Close()
	}
	return nil
}

// filterOldEvents drops timeline messages that should not trigger the bot:
//   - on the very first sync (no stored next_batch), all non-state timeline
//     events, since they are history;
//   - in a room the bot just joined, the history before its join.
//
// State events are kept, so that the state store learns about encryption,
// power levels and membership.
func (c *Client) filterOldEvents(ctx context.Context, resp *mautrix.RespSync, since string) bool {
	if since == "" {
		for roomID, invite := range resp.Rooms.Invite {
			for _, evt := range invite.State.Events {
				if evt.Type == event.StateMember && evt.GetStateKey() == c.cli.UserID.String() {
					_ = evt.Content.ParseRaw(evt.Type)
					isDirect := false
					if m := evt.Content.AsMember(); m != nil {
						isDirect = m.IsDirect
					}
					c.handleInvite(ctx, roomID, evt.Sender, isDirect)
				}
			}
		}
	}
	for _, room := range resp.Rooms.Join {
		joinIdx := -1
		if since == "" {
			joinIdx = len(room.Timeline.Events) - 1
		} else {
			for i, evt := range room.Timeline.Events {
				if evt.Type == event.StateMember && evt.GetStateKey() == c.cli.UserID.String() &&
					evt.Content.Raw["membership"] == "join" {
					joinIdx = i
				}
			}
		}
		if joinIdx < 0 {
			continue
		}
		kept := room.Timeline.Events[:0:0]
		for i, evt := range room.Timeline.Events {
			if i > joinIdx || evt.StateKey != nil {
				kept = append(kept, evt)
			}
		}
		room.Timeline.Events = kept
	}
	return true
}

func (c *Client) onMember(ctx context.Context, evt *event.Event) {
	if evt.GetStateKey() != c.cli.UserID.String() {
		return
	}
	if m := evt.Content.AsMember(); m.Membership == event.MembershipInvite {
		c.handleInvite(ctx, evt.RoomID, evt.Sender, m.IsDirect)
	}
}

func (c *Client) inviteAllowed(inviter id.UserID) bool {
	switch c.opts.InvitePolicy {
	case "any":
		return true
	case "list":
		for _, u := range c.opts.AllowedInviters {
			if u == string(inviter) {
				return true
			}
		}
		return false
	default: // same_server
		return inviter.Homeserver() == c.cli.UserID.Homeserver()
	}
}

func (c *Client) handleInvite(ctx context.Context, roomID id.RoomID, inviter id.UserID, isDirect bool) {
	if _, busy := c.joining.LoadOrStore(roomID, struct{}{}); busy {
		return
	}
	if !c.inviteAllowed(inviter) {
		c.joining.Delete(roomID)
		c.log.Info("rejecting invite by policy", "room_id", roomID, "inviter", inviter, "policy", c.opts.InvitePolicy)
		_, _ = c.cli.LeaveRoom(ctx, roomID)
		return
	}
	go func() {
		defer c.joining.Delete(roomID)
		jctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if isDirect {
			c.markDirect(jctx, roomID, inviter)
		}
		if _, err := c.cli.JoinRoomByID(jctx, roomID); err != nil {
			c.log.Warn("failed to join room", "room_id", roomID, "err", err)
			return
		}
		c.log.Info("joined room", "room_id", roomID, "inviter", inviter)
		c.ensureRoomState(jctx, roomID)
	}()
}

// ensureRoomState loads membership, power levels and encryption state for a
// room once per process, so encryption and permission checks never rely on a
// partially-populated state store. If the load fails (e.g. a transient 502),
// a later call retries it.
func (c *Client) ensureRoomState(ctx context.Context, roomID id.RoomID) {
	v, _ := c.roomInit.LoadOrStore(roomID, &roomInit{})
	ri := v.(*roomInit)
	ri.mu.Lock()
	defer ri.mu.Unlock()
	if ri.done || (!ri.lastTry.IsZero() && time.Since(ri.lastTry) < roomStateRetry) {
		return
	}
	ri.lastTry = time.Now()
	ok := true
	if _, err := c.cli.Members(ctx, roomID); err != nil {
		ok = false
		c.log.Debug("fetch members failed", "room_id", roomID, "err", err)
	}
	var pl event.PowerLevelsEventContent
	if err := c.cli.StateEvent(ctx, roomID, event.StatePowerLevels, "", &pl); err != nil {
		ok = false
		c.log.Debug("fetch power levels failed", "room_id", roomID, "err", err)
	}
	// Absent in unencrypted rooms, so its error doesn't count as a failure.
	var enc event.EncryptionEventContent
	_ = c.cli.StateEvent(ctx, roomID, event.StateEncryption, "", &enc)
	ri.done = ok
}

func (c *Client) dispatchHandler() Handler {
	if b := c.handler.Load(); b != nil {
		return b.h
	}
	return nil
}

func (c *Client) senderName(ctx context.Context, room id.RoomID, user id.UserID) string {
	if c.cli.StateStore != nil {
		if m, err := c.cli.StateStore.GetMember(ctx, room, user); err == nil && m != nil && m.Displayname != "" {
			return m.Displayname
		}
	}
	return user.Localpart()
}

func (c *Client) onMessage(ctx context.Context, evt *event.Event) {
	content := evt.Content.AsMessage()
	if content == nil {
		return
	}
	fromBot := evt.Sender == c.cli.UserID
	if content.RelatesTo != nil && content.RelatesTo.Type == event.RelReplace {
		if content.NewContent != nil {
			c.history.edit(evt.RoomID, content.RelatesTo.EventID, content.NewContent.Body)
		}
		return
	}
	msg := c.parseMessage(ctx, evt, content)
	c.history.add(evt.RoomID, HistoryEntry{
		EventID: evt.ID, Sender: evt.Sender, SenderName: msg.SenderName, Body: msg.Body,
		ThreadRoot: msg.ThreadRoot, Timestamp: msg.Timestamp, FromBot: fromBot,
	})
	if fromBot {
		return
	}
	if msg.Timestamp.Before(c.startedAt.Add(-c.opts.CatchUpWindow)) {
		return
	}
	if h := c.dispatchHandler(); h != nil {
		c.ensureRoomState(ctx, evt.RoomID)
		h.HandleMessage(ctx, msg)
	}
}

func (c *Client) parseMessage(ctx context.Context, evt *event.Event, content *event.MessageEventContent) *Message {
	content.RemoveReplyFallback()
	body := content.Body
	msg := &Message{
		RoomID: evt.RoomID, EventID: evt.ID, Sender: evt.Sender,
		SenderName: c.senderName(ctx, evt.RoomID, evt.Sender),
		Body:       body, IsNotice: content.MsgType == event.MsgNotice,
		Timestamp: time.UnixMilli(evt.Timestamp), Encrypted: evt.Mautrix.WasEncrypted,
	}
	if content.RelatesTo != nil {
		msg.ThreadRoot = content.RelatesTo.GetThreadParent()
		msg.InReplyTo = content.RelatesTo.GetNonFallbackReplyTo()
	}
	msg.MentionsBot = MentionsUser(content, c.cli.UserID, c.opts.DisplayName)
	if msg.InReplyTo != "" {
		if e, ok := c.history.get(evt.RoomID, msg.InReplyTo); ok && e.FromBot {
			msg.RepliesToBot = true
		} else if c.ownEvents.has(msg.InReplyTo) {
			msg.RepliesToBot = true
		}
	}
	return msg
}

// MentionsUser reports whether a message mentions user: through intentional
// mentions (m.mentions), a pill link in the HTML body, or (for clients that
// don't send m.mentions) the user ID or display name in the plain body.
func MentionsUser(content *event.MessageEventContent, user id.UserID, displayName string) bool {
	if content.Mentions != nil {
		if content.Mentions.Has(user) {
			return true
		}
	}
	if strings.Contains(content.FormattedBody, "matrix.to/#/"+string(user)) ||
		strings.Contains(content.FormattedBody, "matrix.to/#/"+strings.ReplaceAll(string(user), ":", "%3A")) {
		return true
	}
	if strings.Contains(content.Body, string(user)) {
		return true
	}
	if content.Mentions == nil && displayName != "" {
		return containsWord(strings.ToLower(content.Body), strings.ToLower(displayName))
	}
	return false
}

func containsWord(haystack, word string) bool {
	for i := 0; ; {
		j := strings.Index(haystack[i:], word)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(word)
		beforeOK := start == 0 || !isWordByte(haystack[start-1])
		afterOK := end == len(haystack) || !isWordByte(haystack[end])
		if beforeOK && afterOK {
			return true
		}
		i = start + 1
	}
}

func isWordByte(b byte) bool {
	return b == '_' || b == '-' || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func (c *Client) onReaction(ctx context.Context, evt *event.Event) {
	if evt.Sender == c.cli.UserID {
		return
	}
	content := evt.Content.AsReaction()
	if content == nil {
		return
	}
	if h := c.dispatchHandler(); h != nil {
		h.HandleReaction(ctx, &Reaction{
			RoomID: evt.RoomID, EventID: evt.ID, Sender: evt.Sender,
			Target: content.RelatesTo.EventID, Key: content.RelatesTo.Key,
			Timestamp: time.UnixMilli(evt.Timestamp),
		})
	}
}

func render(out Outgoing) *event.MessageEventContent {
	content := format.RenderMarkdown(out.Markdown, true, false)
	content.MsgType = event.MsgText
	if out.Notice {
		content.MsgType = event.MsgNotice
	}
	// Always send explicit m.mentions so model output like "@room" never pings anyone.
	content.Mentions = &event.Mentions{UserIDs: out.Mentions}
	return &content
}

// Send posts a message.
func (c *Client) Send(ctx context.Context, room id.RoomID, out Outgoing) (id.EventID, error) {
	c.ensureRoomState(ctx, room)
	content := render(out)
	switch {
	case out.ThreadRoot != "":
		replyTo := out.ReplyTo
		if replyTo == "" {
			replyTo = out.ThreadRoot
		}
		content.RelatesTo = (&event.RelatesTo{}).SetThread(out.ThreadRoot, replyTo)
	case out.ReplyTo != "":
		content.RelatesTo = (&event.RelatesTo{}).SetReplyTo(out.ReplyTo)
	}
	resp, err := c.cli.SendMessageEvent(ctx, room, event.EventMessage, content)
	if err != nil {
		return "", err
	}
	c.ownEvents.add(resp.EventID)
	c.history.add(room, HistoryEntry{
		EventID: resp.EventID, Sender: c.cli.UserID, SenderName: c.opts.DisplayName, Body: content.Body,
		ThreadRoot: out.ThreadRoot, Timestamp: time.Now(), FromBot: true,
	})
	return resp.EventID, nil
}

// Edit replaces the content of a message the bot sent (m.replace).
func (c *Client) Edit(ctx context.Context, room id.RoomID, target id.EventID, out Outgoing) error {
	content := render(out)
	content.SetEdit(target)
	_, err := c.cli.SendMessageEvent(ctx, room, event.EventMessage, content)
	if err == nil {
		c.history.edit(room, target, content.NewContent.Body)
	}
	return err
}

// React adds a reaction to an event.
func (c *Client) React(ctx context.Context, room id.RoomID, target id.EventID, key string) (id.EventID, error) {
	resp, err := c.cli.SendReaction(ctx, room, target, key)
	if err != nil {
		return "", err
	}
	return resp.EventID, nil
}

// SetTyping toggles the typing indicator (best effort).
func (c *Client) SetTyping(ctx context.Context, room id.RoomID, typing bool) {
	timeout := time.Duration(0)
	if typing {
		timeout = 30 * time.Second
	}
	_, _ = c.cli.UserTyping(ctx, room, typing, timeout)
}

// PowerLevel returns user's power level in room.
func (c *Client) PowerLevel(ctx context.Context, room id.RoomID, user id.UserID) (int, error) {
	c.ensureRoomState(ctx, room)
	pl, err := c.cli.StateStore.GetPowerLevels(ctx, room)
	if err != nil || pl == nil {
		var fetched event.PowerLevelsEventContent
		if ferr := c.cli.StateEvent(ctx, room, event.StatePowerLevels, "", &fetched); ferr != nil {
			return 0, fmt.Errorf("get power levels: %w", errors.Join(err, ferr))
		}
		pl = &fetched
	}
	return pl.GetUserLevel(user), nil
}

// IsDirect reports whether the room is a direct chat with the bot: the bot
// was invited with is_direct (recorded in its m.direct account data) and the
// room has at most two members.
func (c *Client) IsDirect(ctx context.Context, room id.RoomID) bool {
	c.directMu.RLock()
	direct := c.direct[room]
	c.directMu.RUnlock()
	if !direct {
		return false
	}
	c.ensureRoomState(ctx, room)
	members, err := c.cli.StateStore.GetRoomJoinedOrInvitedMembers(ctx, room)
	return err == nil && len(members) <= 2
}

func (c *Client) loadDirectRooms(ctx context.Context) {
	var direct map[id.UserID][]id.RoomID
	if err := c.cli.GetAccountData(ctx, event.AccountDataDirectChats.Type, &direct); err != nil {
		return // no m.direct yet
	}
	c.directMu.Lock()
	defer c.directMu.Unlock()
	for _, rooms := range direct {
		for _, r := range rooms {
			c.direct[r] = true
		}
	}
}

// markDirect records room as a DM with user in memory and in m.direct.
func (c *Client) markDirect(ctx context.Context, room id.RoomID, user id.UserID) {
	c.directMu.Lock()
	c.direct[room] = true
	c.directMu.Unlock()
	var direct map[id.UserID][]id.RoomID
	_ = c.cli.GetAccountData(ctx, event.AccountDataDirectChats.Type, &direct)
	if direct == nil {
		direct = map[id.UserID][]id.RoomID{}
	}
	direct[user] = append(direct[user], room)
	if err := c.cli.SetAccountData(ctx, event.AccountDataDirectChats.Type, direct); err != nil {
		c.log.Debug("could not update m.direct", "err", err)
	}
}

// RoomHistory returns up to limit recent messages (oldest first).
func (c *Client) RoomHistory(ctx context.Context, room id.RoomID, limit int) []HistoryEntry {
	c.backfill(ctx, room)
	return c.history.recent(room, limit, nil)
}

// ThreadHistory returns the thread root and up to limit-1 messages of the thread.
func (c *Client) ThreadHistory(ctx context.Context, room id.RoomID, root id.EventID, limit int) []HistoryEntry {
	c.backfill(ctx, room)
	if _, ok := c.history.get(room, root); !ok {
		c.fetchThread(ctx, room, root)
	}
	return c.history.recent(room, limit, func(e HistoryEntry) bool {
		return e.EventID == root || e.ThreadRoot == root
	})
}

// backfill loads a room's recent history once. Concurrent callers wait for
// the running backfill instead of reading a half-filled cache, and a failed
// backfill is retried by the next caller.
func (c *Client) backfill(ctx context.Context, room id.RoomID) {
	v, _ := c.backfills.LoadOrStore(room, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if !c.history.markBackfilled(room) {
		return
	}
	resp, err := c.cli.Messages(ctx, room, "", "", mautrix.DirectionBackward, nil, 100)
	if err != nil {
		c.history.unmarkBackfilled(room)
		c.log.Debug("history backfill failed", "room_id", room, "err", err)
		return
	}
	for _, evt := range resp.Chunk {
		c.ingestFetched(ctx, room, evt)
	}
}

func (c *Client) fetchThread(ctx context.Context, room id.RoomID, root id.EventID) {
	if evt, err := c.cli.GetEvent(ctx, room, root); err == nil {
		c.ingestFetched(ctx, room, evt)
	}
	rel, err := c.cli.GetRelations(ctx, room, root, &mautrix.ReqGetRelations{RelationType: event.RelThread, Limit: 100})
	if err != nil {
		return
	}
	for _, evt := range rel.Chunk {
		c.ingestFetched(ctx, room, evt)
	}
}

// ingestFetched decrypts (if needed) and records an event fetched outside sync.
func (c *Client) ingestFetched(ctx context.Context, room id.RoomID, evt *event.Event) {
	evt.RoomID = room
	if evt.Type == event.EventEncrypted {
		if c.crypto == nil {
			return
		}
		if err := evt.Content.ParseRaw(evt.Type); err != nil {
			return
		}
		dec, err := c.crypto.Decrypt(ctx, evt)
		if err != nil {
			return
		}
		evt = dec
	}
	if evt.Type != event.EventMessage {
		return
	}
	if evt.Content.Parsed == nil {
		if err := evt.Content.ParseRaw(evt.Type); err != nil {
			return
		}
	}
	content := evt.Content.AsMessage()
	if content == nil || (content.RelatesTo != nil && content.RelatesTo.Type == event.RelReplace) {
		return
	}
	msg := c.parseMessage(ctx, evt, content)
	c.history.add(room, HistoryEntry{
		EventID: evt.ID, Sender: evt.Sender, SenderName: msg.SenderName, Body: msg.Body,
		ThreadRoot: msg.ThreadRoot, Timestamp: msg.Timestamp, FromBot: evt.Sender == c.cli.UserID,
	})
}

var _ Chat = (*Client)(nil)
