package tgclient

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/contrib/middleware/ratelimit"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"golang.org/x/time/rate"
)

// Options configure the MTProto backend.
type Options struct {
	APIID       int
	APIHash     string
	Session     string // inline session (JSON or base64); wins over SessionFile
	SessionFile string

	// MaxFloodWait is the longest FLOOD_WAIT the backend sleeps through
	// before giving up with an error. Zero = 5 minutes.
	MaxFloodWait time.Duration
	// RequestInterval is the minimum spacing between requests. Zero = 250ms.
	RequestInterval time.Duration
	// PeerCacheFile remembers the users this account has looked up, so that a
	// later process can address them by id (see peercache.go). Empty = the
	// default location; "-" = no cache.
	PeerCacheFile string
}

// MTProto talks to Telegram as a user account. The connection is opened on
// first use and kept for the life of the process.
type MTProto struct {
	opts Options

	mu       sync.Mutex
	started  bool
	startErr error
	api      *tg.Client
	cancel   context.CancelFunc
	done     chan struct{}
	self     User

	cache    sync.Mutex
	channels map[int64]*tg.Channel
	users    map[int64]int64 // user id → access hash
	scanned  bool
	peers    *peerCache
}

var _ Backend = (*MTProto)(nil)

// NewMTProto returns a backend that connects lazily.
func NewMTProto(opts Options) *MTProto {
	if opts.MaxFloodWait <= 0 {
		opts.MaxFloodWait = 5 * time.Minute
	}
	if opts.RequestInterval <= 0 {
		opts.RequestInterval = 250 * time.Millisecond
	}
	return &MTProto{opts: opts, channels: map[int64]*tg.Channel{}, users: map[int64]int64{}}
}

func (m *MTProto) raw(ctx context.Context) (*tg.Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.started {
		m.started = true
		m.startErr = m.start(ctx)
	}
	return m.api, m.startErr
}

func (m *MTProto) start(ctx context.Context) error {
	if m.opts.APIID == 0 || m.opts.APIHash == "" {
		return errors.New("api_id and api_hash are required (TELEGRAM_API_ID / TELEGRAM_API_HASH): create them at https://my.telegram.org → API development tools")
	}
	storage, err := SessionStorage(m.opts.Session, m.opts.SessionFile)
	if err != nil {
		return err
	}
	client := telegram.NewClient(m.opts.APIID, m.opts.APIHash, telegram.Options{
		SessionStorage: storage,
		NoUpdates:      true,
		Middlewares: []telegram.Middleware{
			floodwait.NewSimpleWaiter().WithMaxRetries(5).WithMaxWait(m.opts.MaxFloodWait),
			ratelimit.New(rate.Every(m.opts.RequestInterval), 3),
		},
	})

	runCtx, cancel := context.WithCancel(context.Background())
	ready := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := client.Run(runCtx, func(ctx context.Context) error {
			status, err := client.Auth().Status(ctx)
			if err != nil {
				return err
			}
			if !status.Authorized || status.User == nil {
				return ErrUnauthorized
			}
			m.self = userFrom(status.User)
			m.loadPeers()
			m.rememberUsers([]tg.UserClass{status.User})
			ready <- nil
			<-ctx.Done()
			return nil
		})
		select {
		case ready <- err:
		default:
		}
	}()

	select {
	case err := <-ready:
		if err != nil {
			cancel()
			if errors.Is(err, ErrUnauthorized) || tgerr.Is(err, "AUTH_KEY_UNREGISTERED", "SESSION_REVOKED", "SESSION_EXPIRED", "USER_DEACTIVATED", "AUTH_KEY_INVALID") {
				return fmt.Errorf("%w: sign in with `telegram-auth login` (the session may have been revoked or never created)", ErrUnauthorized)
			}
			return fmt.Errorf("connecting to Telegram: %w", explain(err))
		}
	case <-ctx.Done():
		cancel()
		return ctx.Err()
	}
	m.api = client.API()
	m.cancel = cancel
	m.done = done
	return nil
}

// Close disconnects. Safe to call when never connected.
func (m *MTProto) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		m.cancel()
		<-m.done
		m.cancel = nil
	}
	return nil
}

// ---- errors ----------------------------------------------------------------

var friendly = map[string]string{
	"CHAT_ADMIN_REQUIRED":          "the account is not an administrator of this group, or lacks the right this change needs",
	"CHAT_WRITE_FORBIDDEN":         "the account may not write in this group or topic",
	"RIGHT_FORBIDDEN":              "the account's own admin rights do not allow granting or changing these rights",
	"USER_PRIVACY_RESTRICTED":      "the user's privacy settings do not allow adding them to groups — send them an invite link (telegram_invite_link) instead",
	"USER_NOT_MUTUAL_CONTACT":      "the user can only be added by a mutual contact — send them an invite link (telegram_invite_link) instead",
	"USER_CHANNELS_TOO_MUCH":       "the user is already in the maximum number of groups and channels",
	"CHANNELS_TOO_MUCH":            "the account is already in the maximum number of groups and channels",
	"USER_KICKED":                  "the user is banned from this group; unban them in Telegram first",
	"USER_BANNED_IN_CHANNEL":       "the account is restricted from doing this in groups (Telegram anti-spam)",
	"USER_CREATOR":                 "the group's creator cannot be changed or removed",
	"USER_ADMIN_INVALID":           "the user is not an administrator the account may change (admins promoted by someone else can only be changed by the creator)",
	"USER_BOT":                     "bots can only be added to this chat as administrators",
	"BOT_GROUPS_BLOCKED":           "this bot does not allow being added to groups (BotFather → Bot Settings → Allow Groups)",
	"BOTS_TOO_MUCH":                "the group already has the maximum number of bots",
	"ADMINS_TOO_MUCH":              "the group already has the maximum number of administrators",
	"ADMIN_RANK_INVALID":           "the custom title is not allowed (at most 16 characters, no emoji)",
	"PEER_FLOOD":                   "Telegram is rate-limiting this account's invitations (anti-spam); wait — hours, not seconds — before adding more people",
	"FORUM_ENABLED":                "not possible while the group is a forum",
	"CHANNEL_FORUM_MISSING":        "the group is not a forum: enable topics (forum = true) first",
	"TOPIC_CLOSED":                 "the topic is closed",
	"TOPICS_EMPTY":                 "no topic was given",
	"TOPIC_TITLE_EMPTY":            "the topic title is empty",
	"MESSAGE_EDIT_TIME_EXPIRED":    "Telegram no longer allows editing this message; replace the resource to send a new one",
	"MESSAGE_AUTHOR_REQUIRED":      "the message was not sent by this account",
	"MESSAGE_ID_INVALID":           "the message does not exist",
	"MESSAGE_TOO_LONG":             "the message is longer than 4096 characters",
	"SECONDS_INVALID":              "slow mode must be one of 0, 10, 30, 60, 300, 900 or 3600 seconds",
	"CHAT_TITLE_EMPTY":             "the title is empty",
	"CHAT_ABOUT_TOO_LONG":          "the description is longer than 255 characters",
	"USAGE_LIMIT_INVALID":          "usage_limit is out of range (1–99999)",
	"EXPIRE_DATE_INVALID":          "expire_date must be in the future",
	"FROZEN_METHOD_INVALID":        "the account is frozen by Telegram and cannot make changes",
	"CHANNEL_PRIVATE":              "the group does not exist or the account is no longer in it",
	"CHANNEL_INVALID":              "the group does not exist or the account has never seen it",
	"USERNAME_NOT_OCCUPIED":        "nobody has this username",
	"USERNAME_INVALID":             "not a valid username",
	"PHONE_NOT_OCCUPIED":           "no account is visible to this session under that phone number",
	"CHAT_RESTRICTED":              "the group is restricted by Telegram",
	"CHAT_PUBLIC_REQUIRED":         "only possible in a public group",
	"PARTICIPANTS_TOO_FEW":         "the group has too few members for this setting",
	"INVITE_REQUEST_SENT":          "a join request was sent instead of joining",
	"USER_ALREADY_PARTICIPANT":     "the user is already in the group",
	"USER_ID_INVALID":              "the user is not known to this account",
	"INPUT_USER_DEACTIVATED":       "the user's account was deleted",
	"CHAT_NOT_MODIFIED":            "nothing changed",
	"BROADCAST_FORUMS_UNSUPPORTED": "channels cannot have topics, only supergroups",
}

// explain adds a plain-language reading to a Telegram RPC error.
func explain(err error) error {
	if err == nil {
		return nil
	}
	if d, ok := tgerr.AsFloodWait(err); ok {
		return fmt.Errorf("Telegram asks to wait %s before retrying (FLOOD_WAIT): run again later, or raise the provider's max_flood_wait: %w", d.Round(time.Second), err)
	}
	if rpc, ok := tgerr.As(err); ok {
		if msg, ok := friendly[rpc.Type]; ok {
			return fmt.Errorf("%s (%s)", msg, rpc.Type)
		}
		return fmt.Errorf("Telegram refused: %s (code %d)", rpc.Type, rpc.Code)
	}
	return err
}

func op(what string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnauthorized) {
		return fmt.Errorf("%s: %w", what, err)
	}
	var inv *InviteError
	if errors.As(err, &inv) {
		return err
	}
	return fmt.Errorf("%s: %w", what, explain(err))
}

// unchanged reports the "you asked for what already is" errors.
func unchanged(err error) bool {
	return tgerr.Is(err, "CHAT_NOT_MODIFIED", "CHAT_ABOUT_NOT_MODIFIED", "TOPIC_NOT_MODIFIED", "MESSAGE_NOT_MODIFIED", "USER_ALREADY_PARTICIPANT")
}

func gone(err error, types ...string) error {
	if tgerr.Is(err, types...) {
		return fmt.Errorf("%w (%s)", ErrNotFound, strings.Join(types[:1], ""))
	}
	return err
}

// ---- peers -----------------------------------------------------------------

func (m *MTProto) rememberChats(chats []tg.ChatClass) {
	m.cache.Lock()
	defer m.cache.Unlock()
	for _, c := range chats {
		if ch, ok := c.(*tg.Channel); ok && !ch.Min {
			m.channels[ch.ID] = ch
		}
	}
}

func (m *MTProto) rememberUsers(users []tg.UserClass) {
	m.cache.Lock()
	defer m.cache.Unlock()
	changed := false
	for _, u := range users {
		if user, ok := u.(*tg.User); ok && !user.Min && user.AccessHash != 0 {
			if m.users[user.ID] != user.AccessHash {
				m.users[user.ID] = user.AccessHash
				changed = true
			}
		}
	}
	if changed && m.peers != nil {
		m.peers.save(m.self.ID, m.users)
	}
}

// loadPeers brings back the users earlier processes of this account saw.
func (m *MTProto) loadPeers() {
	if m.opts.PeerCacheFile == "-" || m.self.ID == 0 {
		return
	}
	m.cache.Lock()
	defer m.cache.Unlock()
	m.peers = &peerCache{path: m.opts.PeerCacheFile}
	for id, hash := range m.peers.load(m.self.ID) {
		if _, ok := m.users[id]; !ok {
			m.users[id] = hash
		}
	}
}

func (m *MTProto) cachedChannel(id int64) (*tg.Channel, bool) {
	m.cache.Lock()
	defer m.cache.Unlock()
	ch, ok := m.channels[id]
	return ch, ok
}

func (m *MTProto) channel(ctx context.Context, groupID int64) (*tg.InputChannel, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return nil, err
	}
	id, err := NormalizeGroupID(groupID)
	if err != nil {
		return nil, err
	}
	if ch, ok := m.cachedChannel(id); ok {
		return &tg.InputChannel{ChannelID: id, AccessHash: ch.AccessHash}, nil
	}
	// A user account needs the channel's access hash, which it only learns by
	// seeing the channel: look through its dialogs once.
	m.cache.Lock()
	scanned := m.scanned
	m.cache.Unlock()
	if !scanned {
		if err := m.scanDialogs(ctx, api); err != nil {
			return nil, fmt.Errorf("listing the account's chats: %w", explain(err))
		}
		if ch, ok := m.cachedChannel(id); ok {
			return &tg.InputChannel{ChannelID: id, AccessHash: ch.AccessHash}, nil
		}
	}
	return nil, fmt.Errorf("%w: group %d is not among this account's chats (deleted, or the account left it)", ErrNotFound, id)
}

func (m *MTProto) peer(ctx context.Context, groupID int64) (*tg.InputPeerChannel, error) {
	in, err := m.channel(ctx, groupID)
	if err != nil {
		return nil, err
	}
	return &tg.InputPeerChannel{ChannelID: in.ChannelID, AccessHash: in.AccessHash}, nil
}

// scanDialogs walks every dialog (main list and archive) and remembers the
// channels and users seen.
func (m *MTProto) scanDialogs(ctx context.Context, api *tg.Client) error {
	for _, folder := range []int{0, 1} {
		req := &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: 100}
		req.SetFolderID(folder)
		for page := 0; page < 500; page++ {
			res, err := api.MessagesGetDialogs(ctx, req)
			if err != nil {
				if folder == 1 && tgerr.Is(err, "FOLDER_ID_INVALID") {
					break
				}
				return err
			}
			var (
				dialogs  []tg.DialogClass
				messages []tg.MessageClass
				chats    []tg.ChatClass
				users    []tg.UserClass
				last     bool
			)
			switch v := res.(type) {
			case *tg.MessagesDialogs:
				dialogs, messages, chats, users, last = v.Dialogs, v.Messages, v.Chats, v.Users, true
			case *tg.MessagesDialogsSlice:
				dialogs, messages, chats, users = v.Dialogs, v.Messages, v.Chats, v.Users
			default:
				last = true
			}
			m.rememberChats(chats)
			m.rememberUsers(users)
			if last || len(dialogs) == 0 {
				break
			}
			if !nextDialogsPage(req, dialogs, messages, chats, users) {
				break
			}
		}
	}
	m.cache.Lock()
	m.scanned = true
	m.cache.Unlock()
	return nil
}

// nextDialogsPage moves the request's offset past the last dialog of a page.
func nextDialogsPage(req *tg.MessagesGetDialogsRequest, dialogs []tg.DialogClass, messages []tg.MessageClass, chats []tg.ChatClass, users []tg.UserClass) bool {
	type key struct {
		peer string
		id   int
	}
	dates := map[key]int{}
	for _, msg := range messages {
		if ne, ok := msg.AsNotEmpty(); ok {
			dates[key{peerKey(ne.GetPeerID()), ne.GetID()}] = ne.GetDate()
		}
	}
	for i := len(dialogs) - 1; i >= 0; i-- {
		d, ok := dialogs[i].(*tg.Dialog)
		if !ok {
			continue
		}
		date, ok := dates[key{peerKey(d.Peer), d.TopMessage}]
		if !ok {
			continue
		}
		in := inputPeer(d.Peer, chats, users)
		if in == nil {
			continue
		}
		if req.OffsetDate == date && req.OffsetID == d.TopMessage {
			return false // no progress
		}
		req.OffsetDate, req.OffsetID, req.OffsetPeer = date, d.TopMessage, in
		return true
	}
	return false
}

func peerKey(p tg.PeerClass) string {
	switch v := p.(type) {
	case *tg.PeerUser:
		return fmt.Sprintf("u%d", v.UserID)
	case *tg.PeerChat:
		return fmt.Sprintf("c%d", v.ChatID)
	case *tg.PeerChannel:
		return fmt.Sprintf("s%d", v.ChannelID)
	}
	return ""
}

func inputPeer(p tg.PeerClass, chats []tg.ChatClass, users []tg.UserClass) tg.InputPeerClass {
	switch v := p.(type) {
	case *tg.PeerUser:
		for _, u := range users {
			if user, ok := u.(*tg.User); ok && user.ID == v.UserID {
				return &tg.InputPeerUser{UserID: user.ID, AccessHash: user.AccessHash}
			}
		}
	case *tg.PeerChat:
		return &tg.InputPeerChat{ChatID: v.ChatID}
	case *tg.PeerChannel:
		for _, c := range chats {
			if ch, ok := c.(*tg.Channel); ok && ch.ID == v.ChannelID {
				return &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash}
			}
		}
	}
	return nil
}

func chatsOf(u tg.UpdatesClass) []tg.ChatClass {
	switch v := u.(type) {
	case *tg.Updates:
		return v.Chats
	case *tg.UpdatesCombined:
		return v.Chats
	}
	return nil
}

func updatesOf(u tg.UpdatesClass) []tg.UpdateClass {
	switch v := u.(type) {
	case *tg.Updates:
		return v.Updates
	case *tg.UpdatesCombined:
		return v.Updates
	case *tg.UpdateShort:
		return []tg.UpdateClass{v.Update}
	}
	return nil
}

// sentMessageID finds the id of the message a request with randomID created.
func sentMessageID(u tg.UpdatesClass, randomID int64) (int, bool) {
	if short, ok := u.(*tg.UpdateShortSentMessage); ok {
		return short.ID, true
	}
	fallback := 0
	for _, upd := range updatesOf(u) {
		switch v := upd.(type) {
		case *tg.UpdateMessageID:
			if v.RandomID == randomID {
				return v.ID, true
			}
		case *tg.UpdateNewChannelMessage:
			if fallback == 0 {
				fallback = v.Message.GetID()
			}
		}
	}
	return fallback, fallback != 0
}

func randomID() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.LittleEndian.Uint64(b[:]) >> 1)
}

// ---- users -----------------------------------------------------------------

func userFrom(u *tg.User) User {
	return User{ID: u.ID, Username: u.Username, FirstName: u.FirstName, LastName: u.LastName, Bot: u.Bot}
}

func (m *MTProto) Self(ctx context.Context) (User, error) {
	if _, err := m.raw(ctx); err != nil {
		return User{}, err
	}
	return m.self, nil
}

func (m *MTProto) ResolveUser(ctx context.Context, q UserQuery) (User, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return User{}, err
	}
	var (
		res  *tg.ContactsResolvedPeer
		what string
	)
	switch {
	case q.Username != "":
		name := strings.TrimPrefix(strings.TrimSpace(q.Username), "@")
		what = "@" + name
		res, err = api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: name})
	case q.Phone != "":
		what = "the phone number"
		res, err = api.ContactsResolvePhone(ctx, strings.TrimPrefix(strings.TrimSpace(q.Phone), "+"))
	default:
		return m.self, nil
	}
	if err != nil {
		err = gone(err, "USERNAME_NOT_OCCUPIED", "USERNAME_INVALID", "PHONE_NOT_OCCUPIED")
		return User{}, op("looking up "+what, err)
	}
	m.rememberUsers(res.Users)
	m.rememberChats(res.Chats)
	peer, ok := res.Peer.(*tg.PeerUser)
	if !ok {
		return User{}, fmt.Errorf("%s is a group or channel, not a user", what)
	}
	for _, u := range res.Users {
		if user, ok := u.(*tg.User); ok && user.ID == peer.UserID {
			return userFrom(user), nil
		}
	}
	return User{}, fmt.Errorf("looking up %s: %w", what, ErrNotFound)
}

var errUnknownUser = errors.New("user is not known to this account")

// inputUser finds the access hash of a user: from what this process has
// already seen, else among the group's participants.
func (m *MTProto) inputUser(ctx context.Context, api *tg.Client, group *tg.InputChannel, userID int64) (*tg.InputUser, error) {
	lookup := func() (*tg.InputUser, bool) {
		m.cache.Lock()
		defer m.cache.Unlock()
		hash, ok := m.users[userID]
		return &tg.InputUser{UserID: userID, AccessHash: hash}, ok
	}
	if in, ok := lookup(); ok {
		return in, nil
	}
	if group != nil {
		for offset := 0; offset < 10000; {
			res, err := api.ChannelsGetParticipants(ctx, &tg.ChannelsGetParticipantsRequest{
				Channel: group, Filter: &tg.ChannelParticipantsSearch{}, Offset: offset, Limit: 200,
			})
			if err != nil {
				break // not allowed to list members: fall through to the error below
			}
			page, ok := res.(*tg.ChannelsChannelParticipants)
			if !ok || len(page.Participants) == 0 {
				break
			}
			m.rememberUsers(page.Users)
			offset += len(page.Participants)
			if offset >= page.Count {
				break
			}
		}
		if in, ok := lookup(); ok {
			return in, nil
		}
	}
	return nil, fmt.Errorf("%w: user %d — Telegram only lets an account address users it has seen. Look the user up by username with the telegram_user data source in the same configuration, and plan on the machine that applies (the lookup is remembered in the peer cache: see the limitations guide)", errUnknownUser, userID)
}

// ---- groups ----------------------------------------------------------------

func permissionsFrom(b tg.ChatBannedRights) Permissions {
	media := b.SendMedia || b.SendStickers || b.SendGifs || b.SendGames || b.SendInline ||
		b.SendPhotos || b.SendVideos || b.SendRoundvideos || b.SendAudios || b.SendVoices || b.SendDocs
	return Permissions{
		SendMessages: !b.SendMessages && !b.SendPlain,
		SendMedia:    !b.SendMessages && !media,
		SendPolls:    !b.SendMessages && !b.SendPolls,
		EmbedLinks:   !b.SendMessages && !b.EmbedLinks,
		ChangeInfo:   !b.ChangeInfo,
		InviteUsers:  !b.InviteUsers,
		PinMessages:  !b.PinMessages,
		ManageTopics: !b.ManageTopics,
	}
}

func bannedFrom(p Permissions) tg.ChatBannedRights {
	noMedia := !p.SendMedia
	return tg.ChatBannedRights{
		SendPlain:       !p.SendMessages,
		SendMedia:       noMedia,
		SendStickers:    noMedia,
		SendGifs:        noMedia,
		SendGames:       noMedia,
		SendInline:      noMedia,
		SendPhotos:      noMedia,
		SendVideos:      noMedia,
		SendRoundvideos: noMedia,
		SendAudios:      noMedia,
		SendVoices:      noMedia,
		SendDocs:        noMedia,
		SendPolls:       !p.SendPolls,
		EmbedLinks:      !p.EmbedLinks,
		ChangeInfo:      !p.ChangeInfo,
		InviteUsers:     !p.InviteUsers,
		PinMessages:     !p.PinMessages,
		ManageTopics:    !p.ManageTopics,
	}
}

func (m *MTProto) CreateGroup(ctx context.Context, title, description string, forum bool) (Group, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return Group{}, err
	}
	res, err := api.ChannelsCreateChannel(ctx, &tg.ChannelsCreateChannelRequest{
		Megagroup: true, Forum: forum, Title: title, About: description,
	})
	if err != nil {
		return Group{}, op("creating the group", err)
	}
	chats := chatsOf(res)
	m.rememberChats(chats)
	var id int64
	for _, c := range chats {
		if ch, ok := c.(*tg.Channel); ok {
			id = ch.ID
			break
		}
	}
	if id == 0 {
		return Group{}, errors.New("creating the group: Telegram accepted the request but did not return the new group")
	}
	g, err := m.GetGroup(ctx, id)
	if err != nil {
		return Group{ID: id}, err
	}
	if g.Forum != forum {
		if err := m.UpdateGroup(ctx, id, GroupUpdate{Forum: &forum}); err != nil {
			return g, err
		}
		g.Forum = forum
	}
	return g, nil
}

func (m *MTProto) GetGroup(ctx context.Context, groupID int64) (Group, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return Group{}, err
	}
	in, err := m.channel(ctx, groupID)
	if err != nil {
		return Group{}, err
	}
	res, err := api.ChannelsGetFullChannel(ctx, in)
	if err != nil {
		return Group{}, op("reading the group", gone(err, "CHANNEL_PRIVATE", "CHANNEL_INVALID"))
	}
	m.rememberChats(res.Chats)
	m.rememberUsers(res.Users)
	full, ok := res.FullChat.(*tg.ChannelFull)
	if !ok {
		return Group{}, fmt.Errorf("reading the group: %d is not a supergroup", in.ChannelID)
	}
	var ch *tg.Channel
	for _, c := range res.Chats {
		if v, ok := c.(*tg.Channel); ok && v.ID == in.ChannelID {
			ch = v
		}
	}
	if ch == nil || ch.Left {
		return Group{}, fmt.Errorf("%w: the account is not in group %d", ErrNotFound, in.ChannelID)
	}
	if !ch.Megagroup {
		return Group{}, fmt.Errorf("%q (%d) is a broadcast channel; this provider manages supergroups", ch.Title, ch.ID)
	}
	var photoID int64
	if p, ok := ch.Photo.(*tg.ChatPhoto); ok {
		photoID = p.PhotoID
	}
	return Group{
		PhotoID:          photoID,
		ID:               ch.ID,
		Title:            ch.Title,
		Description:      full.About,
		Forum:            ch.Forum,
		SlowModeSeconds:  full.SlowmodeSeconds,
		HistoryHidden:    full.HiddenPrehistory,
		ProtectedContent: ch.Noforwards,
		Permissions:      permissionsFrom(ch.DefaultBannedRights),
		MemberCount:      full.ParticipantsCount,
	}, nil
}

func (m *MTProto) FindGroups(ctx context.Context, title string) ([]Group, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return nil, err
	}
	if err := m.scanDialogs(ctx, api); err != nil {
		return nil, op("listing the account's chats", err)
	}
	m.cache.Lock()
	var ids []int64
	for id, ch := range m.channels {
		if ch.Megagroup && !ch.Left && ch.Title == title {
			ids = append(ids, id)
		}
	}
	m.cache.Unlock()
	var out []Group
	for _, id := range ids {
		g, err := m.GetGroup(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if g.Title == title {
			out = append(out, g)
		}
	}
	return out, nil
}

func (m *MTProto) UpdateGroup(ctx context.Context, groupID int64, u GroupUpdate) error {
	api, err := m.raw(ctx)
	if err != nil {
		return err
	}
	in, err := m.channel(ctx, groupID)
	if err != nil {
		return err
	}
	peer := &tg.InputPeerChannel{ChannelID: in.ChannelID, AccessHash: in.AccessHash}
	do := func(what string, err error) error {
		if err == nil || unchanged(err) {
			return nil
		}
		return op(what, err)
	}
	if u.Title != nil {
		res, err := api.ChannelsEditTitle(ctx, &tg.ChannelsEditTitleRequest{Channel: in, Title: *u.Title})
		if err := do("renaming the group", err); err != nil {
			return err
		}
		m.rememberChats(chatsOf(res))
	}
	if u.Description != nil {
		_, err := api.MessagesEditChatAbout(ctx, &tg.MessagesEditChatAboutRequest{Peer: peer, About: *u.Description})
		if err := do("setting the description", err); err != nil {
			return err
		}
	}
	if u.Forum != nil {
		_, err := api.ChannelsToggleForum(ctx, &tg.ChannelsToggleForumRequest{Channel: in, Enabled: *u.Forum})
		if err := do("switching topics (forum mode)", err); err != nil {
			return err
		}
	}
	if u.Permissions != nil {
		_, err := api.MessagesEditChatDefaultBannedRights(ctx, &tg.MessagesEditChatDefaultBannedRightsRequest{Peer: peer, BannedRights: bannedFrom(*u.Permissions)})
		if err := do("setting member permissions", err); err != nil {
			return err
		}
	}
	if u.SlowModeSeconds != nil {
		_, err := api.ChannelsToggleSlowMode(ctx, &tg.ChannelsToggleSlowModeRequest{Channel: in, Seconds: *u.SlowModeSeconds})
		if err := do("setting slow mode", err); err != nil {
			return err
		}
	}
	if u.HistoryHidden != nil {
		_, err := api.ChannelsTogglePreHistoryHidden(ctx, &tg.ChannelsTogglePreHistoryHiddenRequest{Channel: in, Enabled: *u.HistoryHidden})
		if err := do("setting history visibility for new members", err); err != nil {
			return err
		}
	}
	if u.ProtectedContent != nil {
		_, err := api.MessagesToggleNoForwards(ctx, &tg.MessagesToggleNoForwardsRequest{Peer: peer, Enabled: *u.ProtectedContent})
		if err := do("setting content protection", err); err != nil {
			return err
		}
	}
	return nil
}

func (m *MTProto) SetGroupPhoto(ctx context.Context, groupID int64, image []byte) error {
	api, err := m.raw(ctx)
	if err != nil {
		return err
	}
	in, err := m.channel(ctx, groupID)
	if err != nil {
		return err
	}
	file, err := uploader.NewUploader(api).FromBytes(ctx, "photo.jpg", image)
	if err != nil {
		return op("uploading the group photo", err)
	}
	photo := &tg.InputChatUploadedPhoto{}
	photo.SetFile(file)
	res, err := api.ChannelsEditPhoto(ctx, &tg.ChannelsEditPhotoRequest{Channel: in, Photo: photo})
	if err != nil {
		return op("setting the group photo", err)
	}
	m.rememberChats(chatsOf(res))
	return nil
}

func (m *MTProto) DeleteGroup(ctx context.Context, groupID int64) error {
	api, err := m.raw(ctx)
	if err != nil {
		return err
	}
	in, err := m.channel(ctx, groupID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := api.ChannelsDeleteChannel(ctx, in); err != nil {
		if tgerr.Is(err, "CHANNEL_PRIVATE", "CHANNEL_INVALID") {
			return nil
		}
		return op("deleting the group", err)
	}
	m.cache.Lock()
	delete(m.channels, in.ChannelID)
	m.cache.Unlock()
	return nil
}

// ---- topics ----------------------------------------------------------------

func topicFrom(t *tg.ForumTopic) Topic {
	return Topic{ID: t.ID, Title: t.Title, IconColor: t.IconColor, IconEmojiID: t.IconEmojiID, Closed: t.Closed, Hidden: t.Hidden}
}

func (m *MTProto) CreateTopic(ctx context.Context, groupID int64, title string, iconColor int, iconEmojiID int64) (Topic, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return Topic{}, err
	}
	peer, err := m.peer(ctx, groupID)
	if err != nil {
		return Topic{}, err
	}
	req := &tg.MessagesCreateForumTopicRequest{Peer: peer, Title: title, RandomID: randomID()}
	if iconColor != 0 {
		req.SetIconColor(iconColor)
	}
	if iconEmojiID != 0 {
		req.SetIconEmojiID(iconEmojiID)
	}
	res, err := api.MessagesCreateForumTopic(ctx, req)
	if err != nil {
		return Topic{}, op("creating the topic", err)
	}
	id, ok := sentMessageID(res, req.RandomID)
	if !ok {
		// The topic exists but its id was not in the reply: find it by title.
		topics, err := m.ListTopics(ctx, groupID)
		if err != nil {
			return Topic{}, err
		}
		for _, t := range topics {
			if t.Title == title && t.ID > id {
				id = t.ID
			}
		}
		if id == 0 {
			return Topic{}, errors.New("creating the topic: Telegram accepted the request but the new topic could not be found")
		}
	}
	return m.GetTopic(ctx, groupID, id)
}

func (m *MTProto) GetTopic(ctx context.Context, groupID int64, topicID int) (Topic, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return Topic{}, err
	}
	peer, err := m.peer(ctx, groupID)
	if err != nil {
		return Topic{}, err
	}
	res, err := api.MessagesGetForumTopicsByID(ctx, &tg.MessagesGetForumTopicsByIDRequest{Peer: peer, Topics: []int{topicID}})
	if err != nil {
		return Topic{}, op("reading the topic", gone(err, "TOPIC_ID_INVALID", "CHANNEL_FORUM_MISSING", "CHANNEL_PRIVATE", "CHANNEL_INVALID"))
	}
	for _, t := range res.Topics {
		if topic, ok := t.(*tg.ForumTopic); ok && topic.ID == topicID {
			return topicFrom(topic), nil
		}
	}
	return Topic{}, fmt.Errorf("%w: topic %d", ErrNotFound, topicID)
}

func (m *MTProto) ListTopics(ctx context.Context, groupID int64) ([]Topic, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return nil, err
	}
	peer, err := m.peer(ctx, groupID)
	if err != nil {
		return nil, err
	}
	const limit = 100
	req := &tg.MessagesGetForumTopicsRequest{Peer: peer, Limit: limit}
	seen := map[int]bool{}
	var out []Topic
	for page := 0; page < 200; page++ {
		res, err := api.MessagesGetForumTopics(ctx, req)
		if err != nil {
			return nil, op("listing topics", gone(err, "CHANNEL_FORUM_MISSING"))
		}
		dates := map[int]int{}
		for _, msg := range res.Messages {
			if ne, ok := msg.AsNotEmpty(); ok {
				dates[ne.GetID()] = ne.GetDate()
			}
		}
		added := 0
		var last *tg.ForumTopic
		for _, t := range res.Topics {
			topic, ok := t.(*tg.ForumTopic)
			if !ok {
				continue
			}
			last = topic
			if !seen[topic.ID] {
				seen[topic.ID] = true
				out = append(out, topicFrom(topic))
				added++
			}
		}
		if last == nil || added == 0 || len(res.Topics) < limit || len(out) >= res.Count {
			break
		}
		req.OffsetTopic, req.OffsetID, req.OffsetDate = last.ID, last.TopMessage, dates[last.TopMessage]
	}
	return out, nil
}

func (m *MTProto) TopicIcons(ctx context.Context) ([]TopicIcon, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return nil, err
	}
	res, err := api.MessagesGetStickerSet(ctx, &tg.MessagesGetStickerSetRequest{Stickerset: &tg.InputStickerSetEmojiDefaultTopicIcons{}})
	if err != nil {
		return nil, op("reading the default topic icons", err)
	}
	set, ok := res.(*tg.MessagesStickerSet)
	if !ok {
		return nil, errors.New("reading the default topic icons: Telegram returned no set")
	}
	var out []TopicIcon
	for _, d := range set.Documents {
		doc, ok := d.(*tg.Document)
		if !ok {
			continue
		}
		for _, a := range doc.Attributes {
			if ce, ok := a.(*tg.DocumentAttributeCustomEmoji); ok && ce.Alt != "" {
				out = append(out, TopicIcon{ID: doc.ID, Emoji: ce.Alt})
			}
		}
	}
	return out, nil
}

func (m *MTProto) UpdateTopic(ctx context.Context, groupID int64, topicID int, u TopicUpdate) error {
	api, err := m.raw(ctx)
	if err != nil {
		return err
	}
	peer, err := m.peer(ctx, groupID)
	if err != nil {
		return err
	}
	// One request per field: Telegram rejects the whole edit with
	// TOPIC_NOT_MODIFIED when any one of several fields is unchanged.
	send := func(what string, set func(*tg.MessagesEditForumTopicRequest)) error {
		req := &tg.MessagesEditForumTopicRequest{Peer: peer, TopicID: topicID}
		set(req)
		if _, err := api.MessagesEditForumTopic(ctx, req); err != nil && !unchanged(err) {
			return op(what, gone(err, "TOPIC_ID_INVALID"))
		}
		return nil
	}
	if u.Title != nil {
		if err := send("renaming the topic", func(r *tg.MessagesEditForumTopicRequest) { r.SetTitle(*u.Title) }); err != nil {
			return err
		}
	}
	if u.IconEmojiID != nil {
		if err := send("setting the topic icon", func(r *tg.MessagesEditForumTopicRequest) { r.SetIconEmojiID(*u.IconEmojiID) }); err != nil {
			return err
		}
	}
	if u.Hidden != nil {
		if err := send("hiding or showing the topic", func(r *tg.MessagesEditForumTopicRequest) { r.SetHidden(*u.Hidden) }); err != nil {
			return err
		}
	}
	if u.Closed != nil {
		if err := send("closing or reopening the topic", func(r *tg.MessagesEditForumTopicRequest) { r.SetClosed(*u.Closed) }); err != nil {
			return err
		}
	}
	// Telegram can answer a read that follows an edit at once with the topic
	// as it was. Wait until the edit shows, so the caller reads what it wrote.
	applied := func(t Topic) bool {
		return (u.Title == nil || t.Title == *u.Title) &&
			(u.IconEmojiID == nil || t.IconEmojiID == *u.IconEmojiID) &&
			(u.Hidden == nil || t.Hidden == *u.Hidden) &&
			(u.Closed == nil || t.Closed == *u.Closed)
	}
	for wait := 500 * time.Millisecond; wait <= 16*time.Second; wait *= 2 { // up to about half a minute
		t, err := m.GetTopic(ctx, groupID, topicID)
		if err != nil || applied(t) {
			return nil // a failing read is the caller's to report
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	return nil
}

func (m *MTProto) DeleteTopic(ctx context.Context, groupID int64, topicID int) error {
	if topicID == GeneralTopicID {
		return errors.New("the General topic cannot be deleted, only hidden")
	}
	api, err := m.raw(ctx)
	if err != nil {
		return err
	}
	peer, err := m.peer(ctx, groupID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for i := 0; i < 1000; i++ {
		res, err := api.MessagesDeleteTopicHistory(ctx, &tg.MessagesDeleteTopicHistoryRequest{Peer: peer, TopMsgID: topicID})
		if err != nil {
			if tgerr.Is(err, "TOPIC_ID_INVALID", "CHANNEL_FORUM_MISSING") {
				return nil
			}
			return op("deleting the topic", err)
		}
		if res.Offset <= 0 {
			break
		}
	}
	return nil
}

// ---- members and administrators --------------------------------------------

func rightsFrom(r tg.ChatAdminRights) AdminRights {
	return AdminRights{
		ChangeInfo: r.ChangeInfo, DeleteMessages: r.DeleteMessages, BanUsers: r.BanUsers,
		InviteUsers: r.InviteUsers, PinMessages: r.PinMessages, ManageTopics: r.ManageTopics,
		ManageCall: r.ManageCall, AddAdmins: r.AddAdmins, Anonymous: r.Anonymous,
	}
}

func (m *MTProto) memberPeers(ctx context.Context, groupID, userID int64) (*tg.Client, *tg.InputChannel, *tg.InputUser, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	in, err := m.channel(ctx, groupID)
	if err != nil {
		return nil, nil, nil, err
	}
	user, err := m.inputUser(ctx, api, in, userID)
	if err != nil {
		return nil, nil, nil, err
	}
	return api, in, user, nil
}

func (m *MTProto) GetMember(ctx context.Context, groupID, userID int64) (Member, error) {
	api, in, user, err := m.memberPeers(ctx, groupID, userID)
	if errors.Is(err, errUnknownUser) {
		// Every participant was listed and the user is not among them.
		return Member{}, fmt.Errorf("%w: user %d is not in the group", ErrNotFound, userID)
	}
	if err != nil {
		return Member{}, err
	}
	res, err := api.ChannelsGetParticipant(ctx, &tg.ChannelsGetParticipantRequest{
		Channel: in, Participant: &tg.InputPeerUser{UserID: user.UserID, AccessHash: user.AccessHash},
	})
	if err != nil {
		return Member{}, op("reading the membership", gone(err, "USER_NOT_PARTICIPANT", "PARTICIPANT_ID_INVALID", "USER_ID_INVALID"))
	}
	m.rememberUsers(res.Users)
	mem := Member{UserID: userID}
	switch p := res.Participant.(type) {
	case *tg.ChannelParticipant:
		mem.Status, mem.Rank = StatusMember, p.Rank
	case *tg.ChannelParticipantSelf:
		mem.Status, mem.Rank = StatusMember, p.Rank
	case *tg.ChannelParticipantCreator:
		mem.Status, mem.Rank, mem.Rights = StatusCreator, p.Rank, rightsFrom(p.AdminRights)
	case *tg.ChannelParticipantAdmin:
		mem.Status, mem.Rank, mem.Rights = StatusAdmin, p.Rank, rightsFrom(p.AdminRights)
	case *tg.ChannelParticipantBanned:
		if p.Left || p.BannedRights.ViewMessages {
			return Member{}, fmt.Errorf("%w: user %d was removed from the group", ErrNotFound, userID)
		}
		mem.Status, mem.Rank = StatusRestricted, p.Rank
	default:
		return Member{}, fmt.Errorf("%w: user %d left the group", ErrNotFound, userID)
	}
	return mem, nil
}

func (m *MTProto) ListMembers(ctx context.Context, groupID int64) ([]GroupMember, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return nil, err
	}
	in, err := m.channel(ctx, groupID)
	if err != nil {
		return nil, err
	}
	status := map[int64]string{}
	users := map[int64]User{}
	for offset := 0; offset < 10000; {
		res, err := api.ChannelsGetParticipants(ctx, &tg.ChannelsGetParticipantsRequest{
			Channel: in, Filter: &tg.ChannelParticipantsSearch{}, Offset: offset, Limit: 200,
		})
		if err != nil {
			return nil, op("listing the group's members", gone(err, "CHANNEL_PRIVATE", "CHANNEL_INVALID"))
		}
		page, ok := res.(*tg.ChannelsChannelParticipants)
		if !ok || len(page.Participants) == 0 {
			break
		}
		m.rememberUsers(page.Users)
		for _, u := range page.Users {
			if user, ok := u.(*tg.User); ok {
				users[user.ID] = userFrom(user)
			}
		}
		for _, p := range page.Participants {
			switch v := p.(type) {
			case *tg.ChannelParticipant:
				status[v.UserID] = StatusMember
			case *tg.ChannelParticipantSelf:
				status[v.UserID] = StatusMember
			case *tg.ChannelParticipantCreator:
				status[v.UserID] = StatusCreator
			case *tg.ChannelParticipantAdmin:
				status[v.UserID] = StatusAdmin
			case *tg.ChannelParticipantBanned:
				if peer, ok := v.Peer.(*tg.PeerUser); ok && !v.Left && !v.BannedRights.ViewMessages {
					status[peer.UserID] = StatusRestricted
				}
			}
		}
		offset += len(page.Participants)
		if offset >= page.Count {
			break
		}
	}
	out := make([]GroupMember, 0, len(status))
	for id, s := range status {
		u, ok := users[id]
		if !ok {
			u = User{ID: id}
		}
		out = append(out, GroupMember{User: u, Status: s})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].User.ID < out[j].User.ID })
	return out, nil
}

func (m *MTProto) AddMember(ctx context.Context, groupID, userID int64) error {
	if _, err := m.GetMember(ctx, groupID, userID); err == nil {
		return nil // already in: adopt
	}
	api, in, user, err := m.memberPeers(ctx, groupID, userID)
	if err != nil {
		return err
	}
	res, err := api.ChannelsInviteToChannel(ctx, &tg.ChannelsInviteToChannelRequest{Channel: in, Users: []tg.InputUserClass{user}})
	if err != nil {
		if unchanged(err) {
			return nil
		}
		return op(fmt.Sprintf("adding user %d", userID), err)
	}
	for _, miss := range res.MissingInvitees {
		if miss.UserID != userID {
			continue
		}
		reason := "their privacy settings do not allow being added to groups by this account"
		if miss.PremiumWouldAllowInvite || miss.PremiumRequiredForPm {
			reason += " (they accept that from Telegram Premium accounts only)"
		}
		return &InviteError{UserID: userID, Reason: reason + ". Telegram has no override: create a telegram_invite_link and send it to them"}
	}
	return nil
}

func (m *MTProto) RemoveMember(ctx context.Context, groupID, userID int64, ban bool) error {
	if userID == m.self.ID && m.self.ID != 0 {
		return errors.New("the account the provider runs as cannot remove itself from a group")
	}
	api, in, user, err := m.memberPeers(ctx, groupID, userID)
	if errors.Is(err, ErrNotFound) || errors.Is(err, errUnknownUser) {
		return nil
	}
	if err != nil {
		return err
	}
	peer := &tg.InputPeerUser{UserID: user.UserID, AccessHash: user.AccessHash}
	_, err = api.ChannelsEditBanned(ctx, &tg.ChannelsEditBannedRequest{Channel: in, Participant: peer, BannedRights: tg.ChatBannedRights{ViewMessages: true}})
	if err != nil {
		if tgerr.Is(err, "USER_NOT_PARTICIPANT", "PARTICIPANT_ID_INVALID") {
			return nil
		}
		return op(fmt.Sprintf("removing user %d", userID), err)
	}
	if ban {
		return nil
	}
	// Lift the ban again, so the removal is a kick: the user can come back
	// with an invite link.
	if _, err := api.ChannelsEditBanned(ctx, &tg.ChannelsEditBannedRequest{Channel: in, Participant: peer, BannedRights: tg.ChatBannedRights{}}); err != nil && !unchanged(err) {
		return op(fmt.Sprintf("user %d was removed, but lifting the ban afterwards failed", userID), err)
	}
	return nil
}

func (m *MTProto) SetAdmin(ctx context.Context, groupID, userID int64, r AdminRights, rank string) error {
	api, in, user, err := m.memberPeers(ctx, groupID, userID)
	if err != nil {
		return err
	}
	_, err = api.ChannelsEditAdmin(ctx, &tg.ChannelsEditAdminRequest{
		Channel: in, UserID: user, Rank: rank,
		AdminRights: tg.ChatAdminRights{
			// "other" is what official apps set so that an administrator
			// with every listed right switched off is still an administrator.
			Other:      true,
			ChangeInfo: r.ChangeInfo, DeleteMessages: r.DeleteMessages, BanUsers: r.BanUsers,
			InviteUsers: r.InviteUsers, PinMessages: r.PinMessages, ManageTopics: r.ManageTopics,
			ManageCall: r.ManageCall, AddAdmins: r.AddAdmins, Anonymous: r.Anonymous,
		},
	})
	return op(fmt.Sprintf("making user %d an administrator", userID), err)
}

func (m *MTProto) RemoveAdmin(ctx context.Context, groupID, userID int64) error {
	api, in, user, err := m.memberPeers(ctx, groupID, userID)
	if errors.Is(err, ErrNotFound) || errors.Is(err, errUnknownUser) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = api.ChannelsEditAdmin(ctx, &tg.ChannelsEditAdminRequest{Channel: in, UserID: user, AdminRights: tg.ChatAdminRights{}})
	if err != nil && tgerr.Is(err, "USER_NOT_PARTICIPANT") {
		return nil
	}
	return op(fmt.Sprintf("removing user %d's admin rights", userID), err)
}

// ---- invite links ----------------------------------------------------------

func inviteFrom(i tg.ExportedChatInviteClass) (InviteLink, error) {
	inv, ok := i.(*tg.ChatInviteExported)
	if !ok {
		return InviteLink{}, errors.New("Telegram returned an invite of an unexpected kind")
	}
	return InviteLink{
		Link: inv.Link, Title: inv.Title, ExpireDate: int64(inv.ExpireDate), UsageLimit: inv.UsageLimit,
		RequestNeeded: inv.RequestNeeded, Revoked: inv.Revoked, Usage: inv.Usage,
	}, nil
}

func (m *MTProto) CreateInviteLink(ctx context.Context, groupID int64, p InviteLinkParams) (InviteLink, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return InviteLink{}, err
	}
	peer, err := m.peer(ctx, groupID)
	if err != nil {
		return InviteLink{}, err
	}
	res, err := api.MessagesExportChatInvite(ctx, &tg.MessagesExportChatInviteRequest{
		Peer: peer, Title: p.Title, ExpireDate: int(p.ExpireDate), UsageLimit: p.UsageLimit, RequestNeeded: p.RequestNeeded,
	})
	if err != nil {
		return InviteLink{}, op("creating the invite link", err)
	}
	return inviteFrom(res)
}

func (m *MTProto) GetInviteLink(ctx context.Context, groupID int64, link string) (InviteLink, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return InviteLink{}, err
	}
	peer, err := m.peer(ctx, groupID)
	if err != nil {
		return InviteLink{}, err
	}
	res, err := api.MessagesGetExportedChatInvite(ctx, &tg.MessagesGetExportedChatInviteRequest{Peer: peer, Link: link})
	if err != nil {
		return InviteLink{}, op("reading the invite link", gone(err, "INVITE_HASH_EXPIRED", "INVITE_HASH_INVALID", "INVITE_HASH_EMPTY"))
	}
	return inviteFrom(res.GetInvite())
}

func (m *MTProto) UpdateInviteLink(ctx context.Context, groupID int64, link string, p InviteLinkParams) (InviteLink, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return InviteLink{}, err
	}
	peer, err := m.peer(ctx, groupID)
	if err != nil {
		return InviteLink{}, err
	}
	req := &tg.MessagesEditExportedChatInviteRequest{Peer: peer, Link: link}
	req.SetTitle(p.Title)
	req.SetExpireDate(int(p.ExpireDate))
	req.SetRequestNeeded(p.RequestNeeded)
	if !p.RequestNeeded {
		req.SetUsageLimit(p.UsageLimit)
	}
	res, err := api.MessagesEditExportedChatInvite(ctx, req)
	if err != nil {
		return InviteLink{}, op("changing the invite link", gone(err, "INVITE_HASH_EXPIRED", "INVITE_HASH_INVALID"))
	}
	return inviteFrom(res.GetInvite())
}

func (m *MTProto) RevokeInviteLink(ctx context.Context, groupID int64, link string) error {
	api, err := m.raw(ctx)
	if err != nil {
		return err
	}
	peer, err := m.peer(ctx, groupID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	req := &tg.MessagesEditExportedChatInviteRequest{Peer: peer, Link: link}
	req.SetRevoked(true)
	if _, err := api.MessagesEditExportedChatInvite(ctx, req); err != nil {
		if tgerr.Is(err, "INVITE_HASH_EXPIRED", "INVITE_HASH_INVALID") {
			return nil
		}
		if !tgerr.Is(err, "INVITE_REVOKED_MISSING", "CHAT_NOT_MODIFIED") {
			return op("revoking the invite link", err)
		}
	}
	// A revoked link still shows under "revoked links" until deleted.
	if _, err := api.MessagesDeleteExportedChatInvite(ctx, &tg.MessagesDeleteExportedChatInviteRequest{Peer: peer, Link: link}); err != nil {
		if tgerr.Is(err, "INVITE_HASH_EXPIRED", "INVITE_HASH_INVALID") {
			return nil
		}
		return op("the link was revoked, but removing it from the revoked list failed", err)
	}
	return nil
}

// ---- messages --------------------------------------------------------------

func (m *MTProto) SendMessage(ctx context.Context, groupID int64, topicID int, text string) (Message, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return Message{}, err
	}
	peer, err := m.peer(ctx, groupID)
	if err != nil {
		return Message{}, err
	}
	req := &tg.MessagesSendMessageRequest{Peer: peer, Message: text, RandomID: randomID(), Silent: true, NoWebpage: true}
	if topicID > GeneralTopicID {
		req.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: topicID})
	}
	res, err := api.MessagesSendMessage(ctx, req)
	if err != nil {
		return Message{}, op("sending the message", gone(err, "TOPIC_ID_INVALID", "TOPIC_DELETED"))
	}
	id, ok := sentMessageID(res, req.RandomID)
	if !ok {
		return Message{}, errors.New("sending the message: Telegram accepted it but did not return its id")
	}
	out := Message{ID: id, Text: text}
	if topicID > GeneralTopicID {
		out.TopicID = topicID
	}
	return out, nil
}

func (m *MTProto) GetMessage(ctx context.Context, groupID int64, messageID int) (Message, error) {
	api, err := m.raw(ctx)
	if err != nil {
		return Message{}, err
	}
	in, err := m.channel(ctx, groupID)
	if err != nil {
		return Message{}, err
	}
	res, err := api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{Channel: in, ID: []tg.InputMessageClass{&tg.InputMessageID{ID: messageID}}})
	if err != nil {
		return Message{}, op("reading the message", gone(err, "MESSAGE_IDS_EMPTY", "CHANNEL_PRIVATE", "CHANNEL_INVALID"))
	}
	var messages []tg.MessageClass
	switch v := res.(type) {
	case *tg.MessagesChannelMessages:
		messages = v.Messages
	case *tg.MessagesMessages:
		messages = v.Messages
	case *tg.MessagesMessagesSlice:
		messages = v.Messages
	}
	for _, raw := range messages {
		if msg, ok := raw.(*tg.Message); ok && msg.ID == messageID {
			out := Message{ID: msg.ID, Text: msg.Message, Pinned: msg.Pinned}
			if h, ok := msg.ReplyTo.(*tg.MessageReplyHeader); ok && h.ForumTopic {
				out.TopicID = h.ReplyToTopID
				if out.TopicID == 0 {
					out.TopicID = h.ReplyToMsgID
				}
			}
			return out, nil
		}
	}
	return Message{}, fmt.Errorf("%w: message %d was deleted", ErrNotFound, messageID)
}

func (m *MTProto) EditMessage(ctx context.Context, groupID int64, messageID int, text string) error {
	api, err := m.raw(ctx)
	if err != nil {
		return err
	}
	peer, err := m.peer(ctx, groupID)
	if err != nil {
		return err
	}
	req := &tg.MessagesEditMessageRequest{Peer: peer, ID: messageID, NoWebpage: true}
	req.SetMessage(text)
	if _, err := api.MessagesEditMessage(ctx, req); err != nil && !unchanged(err) {
		return op("editing the message", err)
	}
	return nil
}

func (m *MTProto) SetPinned(ctx context.Context, groupID int64, messageID int, pinned, notify bool) error {
	api, err := m.raw(ctx)
	if err != nil {
		return err
	}
	peer, err := m.peer(ctx, groupID)
	if err != nil {
		return err
	}
	_, err = api.MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{Peer: peer, ID: messageID, Unpin: !pinned, Silent: !notify})
	if err != nil && !unchanged(err) {
		if pinned {
			return op("pinning the message", err)
		}
		return op("unpinning the message", err)
	}
	return nil
}

func (m *MTProto) DeleteMessage(ctx context.Context, groupID int64, messageID int) error {
	api, err := m.raw(ctx)
	if err != nil {
		return err
	}
	in, err := m.channel(ctx, groupID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := api.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{Channel: in, ID: []int{messageID}}); err != nil {
		return op("deleting the message", err)
	}
	return nil
}
