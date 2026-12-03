package tgclient

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

func TestGroupIDForms(t *testing.T) {
	if got := ChatID(2234567890); got != -1002234567890 {
		t.Fatalf("ChatID = %d", got)
	}
	for in, want := range map[int64]int64{2234567890: 2234567890, -1002234567890: 2234567890} {
		got, err := NormalizeGroupID(in)
		if err != nil || got != want {
			t.Errorf("NormalizeGroupID(%d) = %d, %v", in, got, err)
		}
	}
	// A basic group's id (-N) or zero must be refused, not silently mangled.
	for _, bad := range []int64{0, -4996544023} {
		if _, err := NormalizeGroupID(bad); err == nil {
			t.Errorf("NormalizeGroupID(%d) accepted", bad)
		}
	}
}

func TestPermissionsRoundTrip(t *testing.T) {
	bools := []bool{false, true}
	for _, sm := range bools {
		for _, media := range bools {
			for _, rest := range bools {
				p := Permissions{SendMessages: sm, SendMedia: media && sm, SendPolls: rest && sm, EmbedLinks: rest && sm,
					ChangeInfo: rest, InviteUsers: !rest, PinMessages: rest, ManageTopics: !rest}
				if got := permissionsFrom(bannedFrom(p)); got != p {
					t.Errorf("round trip changed %+v into %+v", p, got)
				}
			}
		}
	}
	// A group with nothing banned allows everything.
	if got := permissionsFrom(tg.ChatBannedRights{}); !got.SendMessages || !got.SendMedia || !got.ManageTopics {
		t.Errorf("empty banned rights read as %+v", got)
	}
	// The legacy all-in-one flag forbids every kind of post.
	if got := permissionsFrom(tg.ChatBannedRights{SendMessages: true}); got.SendMessages || got.SendMedia || got.SendPolls || got.EmbedLinks {
		t.Errorf("send_messages ban read as %+v", got)
	}
	// One media kind banned by hand reads as "media not allowed", so a plan shows it.
	if got := permissionsFrom(tg.ChatBannedRights{SendStickers: true}); got.SendMedia || !got.SendMessages {
		t.Errorf("partial media ban read as %+v", got)
	}
}

func TestSessionForms(t *testing.T) {
	const js = `{"Version":1,"Data":{}}`
	for _, in := range []string{js, "  " + js + "\n", EncodeSession([]byte(js))} {
		got, err := DecodeSession(in)
		if err != nil || string(got) != js {
			t.Errorf("DecodeSession(%q) = %q, %v", in, got, err)
		}
	}
	_, err := DecodeSession("not-a-session-SECRET")
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("a bad session must be refused without echoing it: %v", err)
	}
	if _, err := SessionStorage(js, ""); err != nil {
		t.Errorf("inline session: %v", err)
	}
}

func TestSessionFileChecks(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "none.json")
	if _, err := SessionStorage("", missing); !errors.Is(err, ErrUnauthorized) || !strings.Contains(err.Error(), "telegram-auth login") {
		t.Errorf("missing file: %v", err)
	}
	open := filepath.Join(dir, "open.json")
	if err := os.WriteFile(open, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SessionStorage("", open); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("a world-readable session file must be refused: %v", err)
	}
	if err := os.Chmod(open, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SessionStorage("", open); err != nil {
		t.Errorf("0600 file refused: %v", err)
	}
}

func TestErrorsAreExplained(t *testing.T) {
	got := op("adding user 7", tgerr.New(403, "USER_PRIVACY_RESTRICTED")).Error()
	if !strings.Contains(got, "privacy settings") || !strings.Contains(got, "USER_PRIVACY_RESTRICTED") || !strings.Contains(got, "adding user 7") {
		t.Errorf("unhelpful error: %s", got)
	}
	if got := explain(tgerr.New(420, "FLOOD_WAIT_900")).Error(); !strings.Contains(got, "15m0s") || !strings.Contains(got, "max_flood_wait") {
		t.Errorf("flood wait not explained: %s", got)
	}
	if got := explain(tgerr.New(400, "SOMETHING_NEW")).Error(); !strings.Contains(got, "SOMETHING_NEW") {
		t.Errorf("unknown error lost its type: %s", got)
	}
	if err := gone(tgerr.New(400, "TOPIC_ID_INVALID"), "TOPIC_ID_INVALID"); !errors.Is(err, ErrNotFound) {
		t.Errorf("gone() = %v", err)
	}
	if !errors.Is(op("reading", gone(tgerr.New(400, "CHANNEL_PRIVATE"), "CHANNEL_PRIVATE")), ErrNotFound) {
		t.Error("op() must keep ErrNotFound")
	}
	if !unchanged(tgerr.New(400, "CHAT_NOT_MODIFIED")) || unchanged(tgerr.New(400, "CHAT_ADMIN_REQUIRED")) {
		t.Error("unchanged() misclassifies")
	}
	inv := &InviteError{UserID: 7, Reason: "privacy"}
	if err := op("adding", inv); err != error(inv) {
		t.Error("op() must pass an InviteError through")
	}
}

func TestSentMessageID(t *testing.T) {
	u := &tg.Updates{Updates: []tg.UpdateClass{
		&tg.UpdateMessageID{ID: 41, RandomID: 1},
		&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 99}},
		&tg.UpdateMessageID{ID: 42, RandomID: 7},
	}}
	if id, ok := sentMessageID(u, 7); !ok || id != 42 {
		t.Errorf("by random id: %d %v", id, ok)
	}
	if id, ok := sentMessageID(u, 12345); !ok || id != 99 {
		t.Errorf("fallback: %d %v", id, ok)
	}
	if _, ok := sentMessageID(&tg.Updates{}, 7); ok {
		t.Error("found an id in empty updates")
	}
	if id, ok := sentMessageID(&tg.UpdateShortSentMessage{ID: 5}, 7); !ok || id != 5 {
		t.Errorf("short: %d %v", id, ok)
	}
}

func TestDialogsPaging(t *testing.T) {
	chats := []tg.ChatClass{&tg.Channel{ID: 10, AccessHash: 77}}
	dialogs := []tg.DialogClass{&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 10}, TopMessage: 5}}
	msgs := []tg.MessageClass{&tg.Message{ID: 5, Date: 1700, PeerID: &tg.PeerChannel{ChannelID: 10}}}
	req := &tg.MessagesGetDialogsRequest{}
	if !nextDialogsPage(req, dialogs, msgs, chats, nil) {
		t.Fatal("no next page")
	}
	peer, ok := req.OffsetPeer.(*tg.InputPeerChannel)
	if req.OffsetDate != 1700 || req.OffsetID != 5 || !ok || peer.AccessHash != 77 {
		t.Errorf("offset = %d %d %#v", req.OffsetDate, req.OffsetID, req.OffsetPeer)
	}
	// The same page again must stop the loop rather than spin.
	if nextDialogsPage(req, dialogs, msgs, chats, nil) {
		t.Error("no progress was not detected")
	}
}

func TestPeerCacheRoundTrip(t *testing.T) {
	c := &peerCache{path: filepath.Join(t.TempDir(), "sub", "peers.json")}
	if got := c.load(1); len(got) != 0 {
		t.Fatalf("a missing file must load as empty, got %v", got)
	}
	c.save(1, map[int64]int64{10: 111, 11: -222})
	c.save(2, map[int64]int64{10: 999})
	c.save(1, map[int64]int64{12: 333})
	got := c.load(1)
	if len(got) != 3 || got[10] != 111 || got[11] != -222 || got[12] != 333 {
		t.Fatalf("account 1: %v", got)
	}
	if got := c.load(2); len(got) != 1 || got[10] != 999 {
		t.Fatalf("hashes are per account: %v", got)
	}
	info, err := os.Stat(c.path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the cache must be 0600: %v %v", info, err)
	}
	if err := os.WriteFile(c.path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.load(1); len(got) != 0 {
		t.Fatalf("a broken file must load as empty, got %v", got)
	}
}
