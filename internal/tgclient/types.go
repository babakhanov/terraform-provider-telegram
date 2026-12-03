// Package tgclient is the provider's view of Telegram: a small, domain-level
// Backend interface, its MTProto implementation (gotd/td) and an in-memory
// fake used by the tests.
package tgclient

import (
	"context"
	"errors"
	"fmt"
)

// ErrNotFound is returned when the object does not exist (any more), or the
// account can no longer see it. Resources turn it into "remove from state".
var ErrNotFound = errors.New("not found")

// ErrUnauthorized is returned when the MTProto session is missing or not
// signed in.
var ErrUnauthorized = errors.New("telegram session is not authorized")

// channelIDOffset converts between an MTProto channel id and the Bot API
// chat id of the same supergroup (-100<id>).
const channelIDOffset = 1_000_000_000_000

// ChatID is the Bot API chat id (-100…) of a supergroup.
func ChatID(groupID int64) int64 { return -channelIDOffset - groupID }

// NormalizeGroupID accepts either form of a supergroup id and returns the
// MTProto channel id.
func NormalizeGroupID(id int64) (int64, error) {
	switch {
	case id > 0:
		return id, nil
	case id < -channelIDOffset:
		return -id - channelIDOffset, nil
	default:
		return 0, fmt.Errorf("%d is not a supergroup id: expected the channel id (positive) or the Bot API chat id (-100…); basic groups are not supported", id)
	}
}

// GeneralTopicID is the id of the built-in "General" topic of every forum.
const GeneralTopicID = 1

// Permissions are the default rights of ordinary members (true = allowed).
type Permissions struct {
	SendMessages bool
	SendMedia    bool
	SendPolls    bool
	EmbedLinks   bool
	ChangeInfo   bool
	InviteUsers  bool
	PinMessages  bool
	ManageTopics bool
}

// Group is a supergroup.
type Group struct {
	ID               int64
	Title            string
	Description      string
	Forum            bool
	SlowModeSeconds  int
	HistoryHidden    bool // new members cannot see earlier messages
	ProtectedContent bool // forwarding and saving are disabled
	Permissions      Permissions
	MemberCount      int
	// PhotoID is Telegram's id of the current group photo; 0 = none. It
	// changes whenever anybody changes the photo.
	PhotoID int64
}

// GroupUpdate lists the fields to change; nil = leave as is.
type GroupUpdate struct {
	Title            *string
	Description      *string
	Forum            *bool
	SlowModeSeconds  *int
	HistoryHidden    *bool
	ProtectedContent *bool
	Permissions      *Permissions
}

// Topic is a forum topic.
type Topic struct {
	ID          int
	Title       string
	IconColor   int
	IconEmojiID int64
	Closed      bool
	Hidden      bool // General topic only
}

// TopicIcon is one of the emoji Telegram offers as a topic icon to every
// account (other custom emoji need Telegram Premium).
type TopicIcon struct {
	ID    int64  // what icon_emoji_id takes
	Emoji string // the emoji it stands for, e.g. "🚀"
}

// TopicUpdate lists the fields to change; nil = leave as is.
type TopicUpdate struct {
	Title       *string
	IconEmojiID *int64
	Closed      *bool
	Hidden      *bool
}

// User is a Telegram account (a person or a bot).
type User struct {
	ID        int64
	Username  string
	FirstName string
	LastName  string
	Bot       bool
}

// UserQuery selects a user: by username, by phone, or (both empty) the
// account the session belongs to.
type UserQuery struct {
	Username string
	Phone    string
}

// Member statuses.
const (
	StatusCreator    = "creator"
	StatusAdmin      = "administrator"
	StatusMember     = "member"
	StatusRestricted = "restricted"
)

// AdminRights are an administrator's rights in a supergroup.
type AdminRights struct {
	ChangeInfo     bool
	DeleteMessages bool
	BanUsers       bool
	InviteUsers    bool
	PinMessages    bool
	ManageTopics   bool
	ManageCall     bool
	AddAdmins      bool
	Anonymous      bool
}

// GroupMember is one entry of a group's member list.
type GroupMember struct {
	User   User
	Status string
}

// Member is a user's membership of a group.
type Member struct {
	UserID int64
	Status string
	Rights AdminRights // administrators and the creator
	Rank   string      // custom title
}

// InviteLink is an additional (non-primary) invite link.
type InviteLink struct {
	Link          string
	Title         string
	ExpireDate    int64 // unix seconds, 0 = never
	UsageLimit    int   // 0 = unlimited
	RequestNeeded bool
	Revoked       bool
	Usage         int
}

// InviteLinkParams are the editable fields of an invite link.
type InviteLinkParams struct {
	Title         string
	ExpireDate    int64
	UsageLimit    int
	RequestNeeded bool
}

// Message is a text message sent by the account.
type Message struct {
	ID      int
	TopicID int // 0 = not in a topic (or the General topic)
	Text    string
	Pinned  bool
}

// InviteError says why a user could not be added. Telegram reports these per
// user and they cannot be overridden by the inviter.
type InviteError struct {
	UserID int64
	Reason string
}

func (e *InviteError) Error() string {
	return fmt.Sprintf("user %d could not be added: %s", e.UserID, e.Reason)
}

// Backend is everything the provider asks of Telegram.
type Backend interface {
	Self(ctx context.Context) (User, error)
	ResolveUser(ctx context.Context, q UserQuery) (User, error)

	CreateGroup(ctx context.Context, title, description string, forum bool) (Group, error)
	GetGroup(ctx context.Context, groupID int64) (Group, error)
	FindGroups(ctx context.Context, title string) ([]Group, error)
	UpdateGroup(ctx context.Context, groupID int64, u GroupUpdate) error
	DeleteGroup(ctx context.Context, groupID int64) error
	// SetGroupPhoto uploads image (JPEG or PNG) as the group's photo.
	SetGroupPhoto(ctx context.Context, groupID int64, image []byte) error

	CreateTopic(ctx context.Context, groupID int64, title string, iconColor int, iconEmojiID int64) (Topic, error)
	GetTopic(ctx context.Context, groupID int64, topicID int) (Topic, error)
	ListTopics(ctx context.Context, groupID int64) ([]Topic, error)
	// TopicIcons returns Telegram's default set of topic icons.
	TopicIcons(ctx context.Context) ([]TopicIcon, error)
	UpdateTopic(ctx context.Context, groupID int64, topicID int, u TopicUpdate) error
	DeleteTopic(ctx context.Context, groupID int64, topicID int) error

	AddMember(ctx context.Context, groupID, userID int64) error
	GetMember(ctx context.Context, groupID, userID int64) (Member, error)
	// ListMembers returns everyone in the group, bots included.
	ListMembers(ctx context.Context, groupID int64) ([]GroupMember, error)
	RemoveMember(ctx context.Context, groupID, userID int64, ban bool) error
	SetAdmin(ctx context.Context, groupID, userID int64, rights AdminRights, rank string) error
	RemoveAdmin(ctx context.Context, groupID, userID int64) error

	CreateInviteLink(ctx context.Context, groupID int64, p InviteLinkParams) (InviteLink, error)
	GetInviteLink(ctx context.Context, groupID int64, link string) (InviteLink, error)
	UpdateInviteLink(ctx context.Context, groupID int64, link string, p InviteLinkParams) (InviteLink, error)
	RevokeInviteLink(ctx context.Context, groupID int64, link string) error

	SendMessage(ctx context.Context, groupID int64, topicID int, text string) (Message, error)
	GetMessage(ctx context.Context, groupID int64, messageID int) (Message, error)
	EditMessage(ctx context.Context, groupID int64, messageID int, text string) error
	SetPinned(ctx context.Context, groupID int64, messageID int, pinned, notify bool) error
	DeleteMessage(ctx context.Context, groupID int64, messageID int) error

	Close() error
}
