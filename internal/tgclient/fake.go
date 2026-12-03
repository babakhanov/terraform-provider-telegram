package tgclient

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Fake is an in-memory Backend that behaves like Telegram where the provider
// depends on it (ids, the General topic, privacy refusals, revoked links…).
// The provider's own tests run against it; it never touches the network.
type Fake struct {
	mu     sync.Mutex
	SelfID int64
	nextID int64
	groups map[int64]*fakeGroup
	users  map[int64]*fakeUser

	// Calls counts backend calls by method name.
	Calls map[string]int
}

type fakeUser struct {
	User
	Phone   string
	Private bool // refuses being added to groups
}

type fakeGroup struct {
	Group
	nextMsg  int
	photo    []byte
	topics   map[int]*Topic
	members  map[int64]*Member
	banned   map[int64]bool
	links    map[string]*InviteLink
	messages map[int]*Message
}

var _ Backend = (*Fake)(nil)

// NewFake returns an empty fake whose account is user 1 (@owner).
func NewFake() *Fake {
	f := &Fake{SelfID: 1, nextID: 1000, groups: map[int64]*fakeGroup{}, users: map[int64]*fakeUser{}, Calls: map[string]int{}}
	f.users[1] = &fakeUser{User: User{ID: 1, Username: "owner", FirstName: "Owner"}}
	return f
}

// AddUser registers a user the fake account can resolve.
func (f *Fake) AddUser(u User, phone string, private bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[u.ID] = &fakeUser{User: u, Phone: phone, Private: private}
}

// Mutate changes a group behind the provider's back (drift), under the lock.
func (f *Fake) Mutate(groupID int64, fn func(g *Group, topics map[int]*Topic, members map[int64]*Member, links map[string]*InviteLink, messages map[int]*Message)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.groups[groupID]; ok {
		fn(&g.Group, g.topics, g.members, g.links, g.messages)
	}
}

// DropGroup deletes a group behind the provider's back.
func (f *Fake) DropGroup(groupID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.groups, groupID)
}

// GroupIDs lists the existing groups.
func (f *Fake) GroupIDs() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]int64, 0, len(f.groups))
	for id := range f.groups {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (f *Fake) call(name string) { f.Calls[name]++ }

func (f *Fake) group(id int64) (*fakeGroup, error) {
	id, err := NormalizeGroupID(id)
	if err != nil {
		return nil, err
	}
	g, ok := f.groups[id]
	if !ok {
		return nil, fmt.Errorf("%w: group %d", ErrNotFound, id)
	}
	return g, nil
}

func (f *Fake) Close() error { return nil }

func (f *Fake) Self(context.Context) (User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[f.SelfID].User, nil
}

func (f *Fake) ResolveUser(_ context.Context, q UserQuery) (User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("ResolveUser")
	if q.Username == "" && q.Phone == "" {
		return f.users[f.SelfID].User, nil
	}
	name := strings.ToLower(strings.TrimPrefix(q.Username, "@"))
	for _, u := range f.users {
		if (name != "" && strings.ToLower(u.Username) == name) || (q.Phone != "" && u.Phone == strings.TrimPrefix(q.Phone, "+")) {
			return u.User, nil
		}
	}
	return User{}, fmt.Errorf("looking up the user: %w", ErrNotFound)
}

func (f *Fake) CreateGroup(_ context.Context, title, description string, forum bool) (Group, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("CreateGroup")
	if strings.TrimSpace(title) == "" {
		return Group{}, errors.New("creating the group: the title is empty (CHAT_TITLE_EMPTY)")
	}
	f.nextID++
	g := &fakeGroup{
		Group: Group{
			ID: f.nextID, Title: title, Description: description, Forum: forum, MemberCount: 1,
			// What a new supergroup has: everything but changing the group's info and pinning.
			Permissions: Permissions{SendMessages: true, SendMedia: true, SendPolls: true, EmbedLinks: true, InviteUsers: true, ManageTopics: true},
		},
		nextMsg:  1,
		topics:   map[int]*Topic{},
		members:  map[int64]*Member{f.SelfID: {UserID: f.SelfID, Status: StatusCreator}},
		banned:   map[int64]bool{},
		links:    map[string]*InviteLink{},
		messages: map[int]*Message{},
	}
	if forum {
		g.topics[GeneralTopicID] = &Topic{ID: GeneralTopicID, Title: "General"}
	}
	f.groups[g.ID] = g
	return g.Group, nil
}

func (f *Fake) GetGroup(_ context.Context, id int64) (Group, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("GetGroup")
	g, err := f.group(id)
	if err != nil {
		return Group{}, err
	}
	g.MemberCount = len(g.members)
	return g.Group, nil
}

// SetGroupPhoto gives the group a new photo id, as Telegram does on every
// upload, and keeps the bytes for the tests to look at.
func (f *Fake) SetGroupPhoto(_ context.Context, id int64, image []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("SetGroupPhoto")
	g, err := f.group(id)
	if err != nil {
		return err
	}
	if len(image) == 0 {
		return errors.New("setting the group photo: the image is empty (PHOTO_INVALID)")
	}
	f.nextID++
	g.PhotoID = f.nextID
	g.photo = append([]byte(nil), image...)
	return nil
}

// Photo returns the bytes last uploaded as the group's photo.
func (f *Fake) Photo(groupID int64) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.groups[groupID]; ok {
		return g.photo
	}
	return nil
}

func (f *Fake) ListMembers(_ context.Context, groupID int64) ([]GroupMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("ListMembers")
	g, err := f.group(groupID)
	if err != nil {
		return nil, err
	}
	out := make([]GroupMember, 0, len(g.members))
	for id, m := range g.members {
		u := User{ID: id}
		if known, ok := f.users[id]; ok {
			u = known.User
		}
		out = append(out, GroupMember{User: u, Status: m.Status})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].User.ID < out[j].User.ID })
	return out, nil
}

func (f *Fake) FindGroups(_ context.Context, title string) ([]Group, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Group
	for _, g := range f.groups {
		if g.Title == title {
			out = append(out, g.Group)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

var slowModes = map[int]bool{0: true, 10: true, 30: true, 60: true, 300: true, 900: true, 3600: true}

func (f *Fake) UpdateGroup(_ context.Context, id int64, u GroupUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("UpdateGroup")
	g, err := f.group(id)
	if err != nil {
		return err
	}
	if u.SlowModeSeconds != nil && !slowModes[*u.SlowModeSeconds] {
		return errors.New("setting slow mode: slow mode must be one of 0, 10, 30, 60, 300, 900 or 3600 seconds (SECONDS_INVALID)")
	}
	if u.HistoryHidden != nil && *u.HistoryHidden != g.HistoryHidden && (g.Forum || (u.Forum != nil && *u.Forum)) {
		return errors.New("setting history visibility for new members: not possible while the group is a forum (FORUM_ENABLED)")
	}
	if u.Title != nil {
		g.Title = *u.Title
	}
	if u.Description != nil {
		g.Description = *u.Description
	}
	if u.Forum != nil {
		g.Forum = *u.Forum
		if g.Forum && g.topics[GeneralTopicID] == nil {
			g.topics[GeneralTopicID] = &Topic{ID: GeneralTopicID, Title: "General"}
		}
	}
	if u.SlowModeSeconds != nil {
		g.SlowModeSeconds = *u.SlowModeSeconds
	}
	if u.HistoryHidden != nil {
		g.HistoryHidden = *u.HistoryHidden
	}
	if u.ProtectedContent != nil {
		g.ProtectedContent = *u.ProtectedContent
	}
	if u.Permissions != nil {
		g.Permissions = *u.Permissions
	}
	return nil
}

func (f *Fake) DeleteGroup(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("DeleteGroup")
	if id, err := NormalizeGroupID(id); err == nil {
		delete(f.groups, id)
	}
	return nil
}

func (f *Fake) CreateTopic(_ context.Context, groupID int64, title string, iconColor int, iconEmojiID int64) (Topic, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("CreateTopic")
	g, err := f.group(groupID)
	if err != nil {
		return Topic{}, err
	}
	if !g.Forum {
		return Topic{}, errors.New("creating the topic: the group is not a forum: enable topics (forum = true) first (CHANNEL_FORUM_MISSING)")
	}
	if iconColor == 0 {
		iconColor = 0x6FB9F0
	}
	g.nextMsg++
	t := &Topic{ID: g.nextMsg, Title: title, IconColor: iconColor, IconEmojiID: iconEmojiID}
	g.topics[t.ID] = t
	return *t, nil
}

func (f *Fake) topic(groupID int64, topicID int) (*fakeGroup, *Topic, error) {
	g, err := f.group(groupID)
	if err != nil {
		return nil, nil, err
	}
	t, ok := g.topics[topicID]
	if !ok || !g.Forum {
		return nil, nil, fmt.Errorf("%w: topic %d", ErrNotFound, topicID)
	}
	return g, t, nil
}

func (f *Fake) GetTopic(_ context.Context, groupID int64, topicID int) (Topic, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("GetTopic")
	_, t, err := f.topic(groupID, topicID)
	if err != nil {
		return Topic{}, err
	}
	return *t, nil
}

func (f *Fake) ListTopics(_ context.Context, groupID int64) ([]Topic, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g, err := f.group(groupID)
	if err != nil {
		return nil, err
	}
	if !g.Forum {
		return nil, fmt.Errorf("listing topics: %w (CHANNEL_FORUM_MISSING)", ErrNotFound)
	}
	out := make([]Topic, 0, len(g.topics))
	for _, t := range g.topics {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// TopicIcons returns a small fixed set, shaped like Telegram's.
func (f *Fake) TopicIcons(context.Context) ([]TopicIcon, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("TopicIcons")
	return []TopicIcon{{ID: 5000000000000000001, Emoji: "🚀"}, {ID: 5000000000000000002, Emoji: "📣"}, {ID: 5000000000000000003, Emoji: "🚀"}}, nil
}

func (f *Fake) UpdateTopic(_ context.Context, groupID int64, topicID int, u TopicUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("UpdateTopic")
	_, t, err := f.topic(groupID, topicID)
	if err != nil {
		return err
	}
	if u.Hidden != nil && topicID != GeneralTopicID && *u.Hidden {
		return errors.New("hiding or showing the topic: only the General topic can be hidden")
	}
	if u.Title != nil {
		t.Title = *u.Title
	}
	if u.IconEmojiID != nil {
		t.IconEmojiID = *u.IconEmojiID
	}
	if u.Closed != nil {
		t.Closed = *u.Closed
	}
	if u.Hidden != nil {
		t.Hidden = *u.Hidden
	}
	return nil
}

func (f *Fake) DeleteTopic(_ context.Context, groupID int64, topicID int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("DeleteTopic")
	if topicID == GeneralTopicID {
		return errors.New("the General topic cannot be deleted, only hidden")
	}
	g, err := f.group(groupID)
	if err != nil {
		return nil
	}
	delete(g.topics, topicID)
	return nil
}

func (f *Fake) AddMember(_ context.Context, groupID, userID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("AddMember")
	g, err := f.group(groupID)
	if err != nil {
		return err
	}
	if _, ok := g.members[userID]; ok {
		return nil
	}
	u, ok := f.users[userID]
	if !ok {
		return fmt.Errorf("user is not known to this account: user %d", userID)
	}
	if g.banned[userID] {
		return fmt.Errorf("adding user %d: the user is banned from this group; unban them in Telegram first (USER_KICKED)", userID)
	}
	if u.Private {
		return &InviteError{UserID: userID, Reason: "their privacy settings do not allow being added to groups by this account. Telegram has no override: create a telegram_invite_link and send it to them"}
	}
	g.members[userID] = &Member{UserID: userID, Status: StatusMember}
	return nil
}

func (f *Fake) GetMember(_ context.Context, groupID, userID int64) (Member, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("GetMember")
	g, err := f.group(groupID)
	if err != nil {
		return Member{}, err
	}
	m, ok := g.members[userID]
	if !ok {
		return Member{}, fmt.Errorf("%w: user %d is not in the group", ErrNotFound, userID)
	}
	return *m, nil
}

func (f *Fake) RemoveMember(_ context.Context, groupID, userID int64, ban bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("RemoveMember")
	if userID == f.SelfID {
		return errors.New("the account the provider runs as cannot remove itself from a group")
	}
	g, err := f.group(groupID)
	if err != nil {
		return nil
	}
	if m, ok := g.members[userID]; ok && m.Status == StatusCreator {
		return errors.New("the group's creator cannot be changed or removed (USER_CREATOR)")
	}
	delete(g.members, userID)
	if ban {
		g.banned[userID] = true
	}
	return nil
}

// Banned reports whether a user is banned from a group.
func (f *Fake) Banned(groupID, userID int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	g, err := f.group(groupID)
	return err == nil && g.banned[userID]
}

func (f *Fake) SetAdmin(_ context.Context, groupID, userID int64, r AdminRights, rank string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("SetAdmin")
	g, err := f.group(groupID)
	if err != nil {
		return err
	}
	u, known := f.users[userID]
	m, ok := g.members[userID]
	if !ok {
		// As in Telegram, only a bot can be promoted without being a member first.
		if !known || !u.Bot {
			return fmt.Errorf("making user %d an administrator: the user is not a member of the group (USER_NOT_PARTICIPANT)", userID)
		}
		m = &Member{UserID: userID}
		g.members[userID] = m
	}
	if m.Status == StatusCreator {
		return errors.New("the group's creator cannot be changed or removed (USER_CREATOR)")
	}
	if len([]rune(rank)) > 16 {
		return errors.New("the custom title is not allowed (at most 16 characters, no emoji) (ADMIN_RANK_INVALID)")
	}
	m.Status, m.Rights, m.Rank = StatusAdmin, r, rank
	return nil
}

func (f *Fake) RemoveAdmin(_ context.Context, groupID, userID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("RemoveAdmin")
	g, err := f.group(groupID)
	if err != nil {
		return nil
	}
	if m, ok := g.members[userID]; ok && m.Status == StatusAdmin {
		m.Status, m.Rights, m.Rank = StatusMember, AdminRights{}, ""
	}
	return nil
}

func (f *Fake) CreateInviteLink(_ context.Context, groupID int64, p InviteLinkParams) (InviteLink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("CreateInviteLink")
	g, err := f.group(groupID)
	if err != nil {
		return InviteLink{}, err
	}
	f.nextID++
	l := &InviteLink{Link: fmt.Sprintf("https://t.me/+fake%d", f.nextID), Title: p.Title, ExpireDate: p.ExpireDate, UsageLimit: p.UsageLimit, RequestNeeded: p.RequestNeeded}
	g.links[l.Link] = l
	return *l, nil
}

func (f *Fake) GetInviteLink(_ context.Context, groupID int64, link string) (InviteLink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("GetInviteLink")
	g, err := f.group(groupID)
	if err != nil {
		return InviteLink{}, err
	}
	l, ok := g.links[link]
	if !ok {
		return InviteLink{}, fmt.Errorf("reading the invite link: %w", ErrNotFound)
	}
	return *l, nil
}

func (f *Fake) UpdateInviteLink(_ context.Context, groupID int64, link string, p InviteLinkParams) (InviteLink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("UpdateInviteLink")
	g, err := f.group(groupID)
	if err != nil {
		return InviteLink{}, err
	}
	l, ok := g.links[link]
	if !ok {
		return InviteLink{}, fmt.Errorf("changing the invite link: %w", ErrNotFound)
	}
	l.Title, l.ExpireDate, l.UsageLimit, l.RequestNeeded = p.Title, p.ExpireDate, p.UsageLimit, p.RequestNeeded
	return *l, nil
}

func (f *Fake) RevokeInviteLink(_ context.Context, groupID int64, link string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("RevokeInviteLink")
	g, err := f.group(groupID)
	if err != nil {
		return nil
	}
	delete(g.links, link)
	return nil
}

func (f *Fake) SendMessage(_ context.Context, groupID int64, topicID int, text string) (Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("SendMessage")
	g, err := f.group(groupID)
	if err != nil {
		return Message{}, err
	}
	if topicID > GeneralTopicID {
		t, ok := g.topics[topicID]
		if !ok {
			return Message{}, fmt.Errorf("sending the message: %w: topic %d", ErrNotFound, topicID)
		}
		if t.Closed && g.members[f.SelfID].Status != StatusCreator {
			return Message{}, errors.New("sending the message: the topic is closed (TOPIC_CLOSED)")
		}
	}
	if len([]rune(text)) > 4096 {
		return Message{}, errors.New("sending the message: the message is longer than 4096 characters (MESSAGE_TOO_LONG)")
	}
	g.nextMsg++
	m := &Message{ID: g.nextMsg, Text: text}
	if topicID > GeneralTopicID {
		m.TopicID = topicID
	}
	g.messages[m.ID] = m
	return *m, nil
}

func (f *Fake) message(groupID int64, id int) (*Message, error) {
	g, err := f.group(groupID)
	if err != nil {
		return nil, err
	}
	m, ok := g.messages[id]
	if !ok {
		return nil, fmt.Errorf("%w: message %d was deleted", ErrNotFound, id)
	}
	return m, nil
}

func (f *Fake) GetMessage(_ context.Context, groupID int64, id int) (Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("GetMessage")
	m, err := f.message(groupID, id)
	if err != nil {
		return Message{}, err
	}
	return *m, nil
}

func (f *Fake) EditMessage(_ context.Context, groupID int64, id int, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("EditMessage")
	m, err := f.message(groupID, id)
	if err != nil {
		return err
	}
	m.Text = text
	return nil
}

func (f *Fake) SetPinned(_ context.Context, groupID int64, id int, pinned, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("SetPinned")
	m, err := f.message(groupID, id)
	if err != nil {
		return err
	}
	m.Pinned = pinned
	return nil
}

func (f *Fake) DeleteMessage(_ context.Context, groupID int64, id int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("DeleteMessage")
	g, err := f.group(groupID)
	if err != nil {
		return nil
	}
	delete(g.messages, id)
	return nil
}
