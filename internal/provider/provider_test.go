package provider

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/babakhanov/terraform-provider-telegram/internal/tgclient"
)

// These tests drive the real provider through Terraform (TF_ACC=1) against
// the in-memory fake: the whole plan/apply/refresh/import/destroy lifecycle
// without a Telegram account. live_test.go runs against Telegram itself.

func newFake() *tgclient.Fake {
	f := tgclient.NewFake()
	f.AddUser(tgclient.User{ID: 2, Username: "alice"}, "15550001", false)
	f.AddUser(tgclient.User{ID: 3, Username: "bob"}, "", true) // privacy: cannot be added
	f.AddUser(tgclient.User{ID: 4, Username: "deploy_bot", Bot: true}, "", false)
	return f
}

func factories(f tgclient.Backend) map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"telegram": providerserver.NewProtocol6WithError(NewWithBackend("test", f)()),
	}
}

func onlyGroup(t *testing.T, f *tgclient.Fake) int64 {
	t.Helper()
	ids := f.GroupIDs()
	if len(ids) != 1 {
		t.Fatalf("expected exactly one group, have %v", ids)
	}
	return ids[0]
}

func TestProviderSchemaIsValid(t *testing.T) {
	p := New("test")()
	ctx := context.Background()
	for _, fn := range p.Resources(ctx) {
		r := fn()
		var meta fwresource.MetadataResponse
		r.Metadata(ctx, fwresource.MetadataRequest{ProviderTypeName: "telegram"}, &meta)
		var resp fwresource.SchemaResponse
		r.Schema(ctx, fwresource.SchemaRequest{}, &resp)
		if d := resp.Schema.ValidateImplementation(ctx); d.HasError() {
			t.Errorf("%s: %v", meta.TypeName, d)
		}
		for name, a := range resp.Schema.Attributes {
			if a.GetMarkdownDescription() == "" {
				t.Errorf("%s.%s has no description", meta.TypeName, name)
			}
		}
	}
}

const groupBasic = `
resource "telegram_group" "g" {
  title               = "Acme"
  description         = "Team chat"
  forum               = true
  deletion_protection = false
}
`

func TestGroupLifecycle(t *testing.T) {
	f := newFake()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		CheckDestroy: func(*terraform.State) error {
			if ids := f.GroupIDs(); len(ids) != 0 {
				return fmt.Errorf("groups left behind: %v", ids)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: groupBasic,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("telegram_group.g", "title", "Acme"),
					resource.TestCheckResourceAttr("telegram_group.g", "forum", "true"),
					resource.TestCheckResourceAttr("telegram_group.g", "slow_mode_seconds", "0"),
					// Untouched permissions are read back, not guessed.
					resource.TestCheckResourceAttr("telegram_group.g", "permissions.send_messages", "true"),
					resource.TestCheckResourceAttr("telegram_group.g", "permissions.pin_messages", "false"),
					resource.TestCheckResourceAttrWith("telegram_group.g", "chat_id", func(v string) error {
						if want := fmt.Sprint(tgclient.ChatID(onlyGroup(t, f))); v != want {
							return fmt.Errorf("chat_id %s, want %s", v, want)
						}
						return nil
					}),
				),
			},
			// Idempotent: the same configuration plans nothing.
			{Config: groupBasic, PlanOnly: true},
			{ResourceName: "telegram_group.g", ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"deletion_protection"}},
			// Update in place, a partial permissions block included.
			{
				Config: `
resource "telegram_group" "g" {
  title               = "Acme HQ"
  description         = "Rules: be kind"
  forum               = true
  slow_mode_seconds   = 30
  protected_content   = true
  deletion_protection = false
  permissions = {
    manage_topics = false
    change_info   = false
  }
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("telegram_group.g", "title", "Acme HQ"),
					resource.TestCheckResourceAttr("telegram_group.g", "slow_mode_seconds", "30"),
					resource.TestCheckResourceAttr("telegram_group.g", "protected_content", "true"),
					resource.TestCheckResourceAttr("telegram_group.g", "permissions.manage_topics", "false"),
					resource.TestCheckResourceAttr("telegram_group.g", "permissions.send_messages", "true"),
					func(*terraform.State) error {
						if f.Calls["CreateGroup"] != 1 {
							return fmt.Errorf("the group was recreated: %d CreateGroup calls", f.Calls["CreateGroup"])
						}
						return nil
					},
				),
			},
			// Drift: someone renames the group and lets members create topics.
			{
				PreConfig: func() {
					f.Mutate(onlyGroup(t, f), func(g *tgclient.Group, _ map[int]*tgclient.Topic, _ map[int64]*tgclient.Member, _ map[string]*tgclient.InviteLink, _ map[int]*tgclient.Message) {
						g.Title = "renamed by hand"
						g.Permissions.ManageTopics = true
					})
				},
				Config: `
resource "telegram_group" "g" {
  title               = "Acme HQ"
  description         = "Rules: be kind"
  forum               = true
  slow_mode_seconds   = 30
  protected_content   = true
  deletion_protection = false
  permissions = {
    manage_topics = false
    change_info   = false
  }
}`,
				Check: func(*terraform.State) error {
					g, _ := f.GetGroup(context.Background(), onlyGroup(t, f))
					if g.Title != "Acme HQ" || g.Permissions.ManageTopics {
						return fmt.Errorf("drift not reconciled: %+v", g)
					}
					return nil
				},
			},
		},
	})
}

func TestGroupDeletionProtection(t *testing.T) {
	f := newFake()
	protected := `resource "telegram_group" "g" { title = "Keep me" }`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{
			{Config: protected, Check: resource.TestCheckResourceAttr("telegram_group.g", "deletion_protection", "true")},
			{Config: protected, Destroy: true, ExpectError: regexp.MustCompile(`protected from deletion`)},
			{
				Config: protected, PlanOnly: true,
				Check: func(*terraform.State) error {
					if len(f.GroupIDs()) != 1 {
						return fmt.Errorf("the protected group was deleted")
					}
					return nil
				},
			},
			{Config: `resource "telegram_group" "g" {
  title               = "Keep me"
  deletion_protection = false
}`},
		},
	})
}

func TestGroupRecreatedWhenGone(t *testing.T) {
	f := newFake()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{
			{Config: groupBasic},
			{
				PreConfig: func() { f.DropGroup(onlyGroup(t, f)) },
				Config:    groupBasic,
				Check: func(*terraform.State) error {
					if f.Calls["CreateGroup"] != 2 {
						return fmt.Errorf("expected the vanished group to be created again")
					}
					return nil
				},
			},
		},
	})
}

func TestGroupValidation(t *testing.T) {
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(newFake()),
		Steps: []resource.TestStep{
			{
				Config: `resource "telegram_group" "g" {
  title             = "x"
  slow_mode_seconds = 7
}`,
				ExpectError: regexp.MustCompile(`value must be one of`),
			},
			{
				Config: `resource "telegram_group" "g" {
  title       = "x"
  permissions = {
    send_messages = false
    send_media    = true
    send_polls    = false
    embed_links   = false
  }
}`,
				ExpectError: regexp.MustCompile(`Conflicting permissions`),
			},
		},
	})
}

// A setting Telegram refuses after the group was created must not leave an
// orphan group behind.
func TestGroupCreateRollsBack(t *testing.T) {
	f := newFake()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{{
			Config: `resource "telegram_group" "g" {
  title                          = "x"
  forum                          = true
  history_visible_to_new_members = false
  deletion_protection            = false
}`,
			ExpectError: regexp.MustCompile(`(?s)FORUM_ENABLED.*removed again`),
		}},
		CheckDestroy: func(*terraform.State) error {
			if ids := f.GroupIDs(); len(ids) != 0 {
				return fmt.Errorf("orphan group left behind: %v", ids)
			}
			return nil
		},
	})
}

const topicsConfig = groupBasic + `
resource "telegram_topic" "general" {
  group_id = telegram_group.g.id
  general  = true
  title    = "Lobby"
}

resource "telegram_topic" "eng" {
  group_id = telegram_group.g.id
  title    = "Engineering"
}

resource "telegram_topic" "news" {
  group_id = telegram_group.g.id
  title    = "Announcements"
  closed   = true
}

data "telegram_topics" "all" {
  group_id   = telegram_group.g.id
  depends_on = [telegram_topic.eng, telegram_topic.news, telegram_topic.general]
}

data "telegram_topic" "eng" {
  group_id   = telegram_group.g.id
  title      = "Engineering"
  depends_on = [telegram_topic.eng]
}
`

func TestTopicLifecycle(t *testing.T) {
	f := newFake()
	var engID int
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{
			{
				Config: topicsConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("telegram_topic.general", "topic_id", "1"),
					resource.TestCheckResourceAttr("telegram_topic.general", "title", "Lobby"),
					resource.TestCheckResourceAttr("telegram_topic.news", "closed", "true"),
					resource.TestCheckResourceAttr("telegram_topic.eng", "closed", "false"),
					resource.TestCheckResourceAttr("data.telegram_topics.all", "topics.#", "3"),
					resource.TestCheckResourceAttrPair("data.telegram_topic.eng", "topic_id", "telegram_topic.eng", "topic_id"),
					func(s *terraform.State) error {
						_, err := fmt.Sscan(s.RootModule().Resources["telegram_topic.eng"].Primary.Attributes["topic_id"], &engID)
						return err
					},
				),
			},
			{Config: topicsConfig, PlanOnly: true},
			{ResourceName: "telegram_topic.eng", ImportState: true, ImportStateVerify: true},
			{ResourceName: "telegram_topic.general", ImportState: true, ImportStateVerify: true},
			// Drift: renamed and closed by hand → put back, same topic.
			{
				PreConfig: func() {
					f.Mutate(onlyGroup(t, f), func(_ *tgclient.Group, topics map[int]*tgclient.Topic, _ map[int64]*tgclient.Member, _ map[string]*tgclient.InviteLink, _ map[int]*tgclient.Message) {
						topics[engID].Title = "eng!!"
						topics[engID].Closed = true
					})
				},
				Config: topicsConfig,
				Check: func(*terraform.State) error {
					topic, err := f.GetTopic(context.Background(), onlyGroup(t, f), engID)
					if err != nil || topic.Title != "Engineering" || topic.Closed {
						return fmt.Errorf("drift not reconciled: %+v %v", topic, err)
					}
					if f.Calls["CreateTopic"] != 2 {
						return fmt.Errorf("a topic was recreated: %d CreateTopic calls", f.Calls["CreateTopic"])
					}
					return nil
				},
			},
			// Removing topics from the configuration closes them; history stays.
			{
				Config: groupBasic,
				Check: func(*terraform.State) error {
					topic, err := f.GetTopic(context.Background(), onlyGroup(t, f), engID)
					if err != nil {
						return fmt.Errorf("the topic and its history were deleted: %v", err)
					}
					if !topic.Closed {
						return fmt.Errorf("the topic was not closed")
					}
					if f.Calls["DeleteTopic"] != 0 {
						return fmt.Errorf("DeleteTopic was called")
					}
					return nil
				},
			},
		},
	})
}

func TestTopicDeleteHistoryOptIn(t *testing.T) {
	f := newFake()
	with := groupBasic + `
resource "telegram_topic" "t" {
  group_id                  = telegram_group.g.id
  title                     = "Scratch"
  delete_history_on_destroy = true
}`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{
			{Config: with},
			{Config: groupBasic, Check: func(*terraform.State) error {
				topics, _ := f.ListTopics(context.Background(), onlyGroup(t, f))
				if len(topics) != 1 {
					return fmt.Errorf("expected only General to remain, have %+v", topics)
				}
				return nil
			}},
		},
	})
}

func TestTopicValidation(t *testing.T) {
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(newFake()),
		Steps: []resource.TestStep{
			{
				Config: groupBasic + `resource "telegram_topic" "t" {
  group_id = telegram_group.g.id
  title    = "x"
  hidden   = true
}`,
				ExpectError: regexp.MustCompile(`Only the General topic can be hidden`),
			},
			{
				Config: `resource "telegram_topic" "t" {
  group_id = -1001234567890
  title    = "x"
}`,
				ExpectError: regexp.MustCompile(`value must be at least 1`),
			},
			{
				Config: `
resource "telegram_group" "plain" {
  title               = "no topics"
  deletion_protection = false
}
resource "telegram_topic" "t" {
  group_id = telegram_group.plain.id
  title    = "x"
}`,
				ExpectError: regexp.MustCompile(`not a forum`),
			},
		},
	})
}

const membersConfig = groupBasic + `
data "telegram_user" "alice" { username = "@alice" }
data "telegram_user" "bot"   { username = "deploy_bot" }
data "telegram_user" "me" {}

resource "telegram_member" "alice" {
  group_id = telegram_group.g.id
  user_id  = data.telegram_user.alice.id
}

resource "telegram_admin" "alice" {
  group_id      = telegram_group.g.id
  user_id       = telegram_member.alice.user_id
  custom_title  = "Lead"
  manage_topics = true
  pin_messages  = true
}

resource "telegram_admin" "bot" {
  group_id = telegram_group.g.id
  user_id  = data.telegram_user.bot.id
}
`

func TestMembersAndAdmins(t *testing.T) {
	f := newFake()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{
			{
				Config: membersConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.telegram_user.me", "id", "1"),
					resource.TestCheckResourceAttr("data.telegram_user.bot", "bot", "true"),
					resource.TestCheckResourceAttr("telegram_member.alice", "user_id", "2"),
					resource.TestCheckResourceAttr("telegram_admin.alice", "custom_title", "Lead"),
					resource.TestCheckResourceAttr("telegram_admin.alice", "manage_topics", "true"),
					resource.TestCheckResourceAttr("telegram_admin.alice", "ban_users", "false"),
				),
			},
			{Config: membersConfig, PlanOnly: true},
			{ResourceName: "telegram_member.alice", ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"status"}},
			{ResourceName: "telegram_admin.alice", ImportState: true, ImportStateVerify: true},
			// Drift: demoted by hand → promoted again with the same rights.
			{
				PreConfig: func() { _ = f.RemoveAdmin(context.Background(), onlyGroup(t, f), 2) },
				Config:    membersConfig,
				Check: func(*terraform.State) error {
					m, err := f.GetMember(context.Background(), onlyGroup(t, f), 2)
					if err != nil || m.Status != tgclient.StatusAdmin || !m.Rights.ManageTopics || m.Rank != "Lead" {
						return fmt.Errorf("admin not restored: %+v %v", m, err)
					}
					return nil
				},
			},
			// Drift: left the group → added again.
			{
				PreConfig: func() {
					f.Mutate(onlyGroup(t, f), func(_ *tgclient.Group, _ map[int]*tgclient.Topic, members map[int64]*tgclient.Member, _ map[string]*tgclient.InviteLink, _ map[int]*tgclient.Message) {
						delete(members, 2)
					})
				},
				Config: membersConfig,
				Check: func(*terraform.State) error {
					if _, err := f.GetMember(context.Background(), onlyGroup(t, f), 2); err != nil {
						return fmt.Errorf("member not re-added: %v", err)
					}
					return nil
				},
			},
			// Offboarding: dropping the admin demotes, dropping the member removes.
			{
				Config: groupBasic,
				Check: func(*terraform.State) error {
					if _, err := f.GetMember(context.Background(), onlyGroup(t, f), 2); err == nil {
						return fmt.Errorf("alice is still a member")
					}
					if f.Banned(onlyGroup(t, f), 2) {
						return fmt.Errorf("alice was banned without ban_on_destroy")
					}
					return nil
				},
			},
		},
	})
}

func TestMemberRefusedByPrivacyAndBanOnDestroy(t *testing.T) {
	f := newFake()
	alice := groupBasic + `
data "telegram_user" "alice" { username = "alice" }
resource "telegram_member" "alice" {
  group_id       = telegram_group.g.id
  user_id        = data.telegram_user.alice.id
  ban_on_destroy = true
}`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{
			{
				Config: groupBasic + `
data "telegram_user" "bob" { username = "bob" }
resource "telegram_member" "bob" {
  group_id = telegram_group.g.id
  user_id  = data.telegram_user.bob.id
}`,
				// Telegram's refusal is reported, never papered over.
				ExpectError: regexp.MustCompile(`(?s)privacy settings.*telegram_invite_link`),
			},
			{
				Config:      groupBasic + `data "telegram_user" "nobody" { username = "nobody_here" }`,
				ExpectError: regexp.MustCompile(`Nobody has the username`),
			},
			{Config: alice},
			{Config: groupBasic, Check: func(*terraform.State) error {
				if !f.Banned(onlyGroup(t, f), 2) {
					return fmt.Errorf("ban_on_destroy did not ban")
				}
				return nil
			}},
		},
	})
}

func TestInviteLink(t *testing.T) {
	f := newFake()
	config := func(title, extra string) string {
		return groupBasic + fmt.Sprintf(`
resource "telegram_invite_link" "l" {
  group_id = telegram_group.g.id
  title    = %q
  %s
}
output "link" {
  value     = telegram_invite_link.l.link
  sensitive = true
}`, title, extra)
	}
	var first string
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{
			{
				Config: config("onboarding", `expire_date = "2030-01-01T00:00:00+01:00"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestMatchResourceAttr("telegram_invite_link.l", "link", regexp.MustCompile(`^https://t\.me/\+`)),
					// The configured spelling of the date survives the round trip.
					resource.TestCheckResourceAttr("telegram_invite_link.l", "expire_date", "2030-01-01T00:00:00+01:00"),
					func(s *terraform.State) error {
						first = s.RootModule().Resources["telegram_invite_link.l"].Primary.Attributes["link"]
						return nil
					},
				),
			},
			{Config: config("onboarding", `expire_date = "2030-01-01T00:00:00+01:00"`), PlanOnly: true},
			{
				ResourceName: "telegram_invite_link.l", ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"expire_date"},
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					a := s.RootModule().Resources["telegram_invite_link.l"].Primary.Attributes
					return a["group_id"] + "/" + a["link"], nil
				},
			},
			// Edited in place: same URL.
			{
				Config: config("contractors", `usage_limit = 5`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("telegram_invite_link.l", "usage_limit", "5"),
					resource.TestCheckNoResourceAttr("telegram_invite_link.l", "expire_date"),
					resource.TestCheckResourceAttrWith("telegram_invite_link.l", "link", func(v string) error {
						if v != first {
							return fmt.Errorf("the link changed on an in-place edit")
						}
						return nil
					}),
				),
			},
			// Revoked by hand → a new link is issued.
			{
				PreConfig: func() {
					f.Mutate(onlyGroup(t, f), func(_ *tgclient.Group, _ map[int]*tgclient.Topic, _ map[int64]*tgclient.Member, links map[string]*tgclient.InviteLink, _ map[int]*tgclient.Message) {
						links[first].Revoked = true
					})
				},
				Config: config("contractors", `usage_limit = 5`),
				Check: resource.TestCheckResourceAttrWith("telegram_invite_link.l", "link", func(v string) error {
					if v == first {
						return fmt.Errorf("a revoked link was kept")
					}
					return nil
				}),
			},
			{
				Config:      config("x", "usage_limit = 5\n  request_needed = true"),
				ExpectError: regexp.MustCompile(`cannot be combined`),
			},
			{Config: config("contractors", `request_needed = true`), Check: resource.TestCheckResourceAttr("telegram_invite_link.l", "request_needed", "true")},
		},
	})
}

func TestPinnedMessage(t *testing.T) {
	f := newFake()
	config := func(text string) string {
		return groupBasic + fmt.Sprintf(`
resource "telegram_topic" "rules" {
  group_id = telegram_group.g.id
  title    = "Rules"
}
resource "telegram_pinned_message" "rules" {
  group_id = telegram_group.g.id
  topic_id = telegram_topic.rules.topic_id
  text     = %q
}
resource "telegram_pinned_message" "welcome" {
  group_id = telegram_group.g.id
  text     = "Welcome"
}`, text)
	}
	var msgID int
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{
			{
				Config: config("1. Be kind"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("telegram_pinned_message.rules", "pinned", "true"),
					resource.TestCheckNoResourceAttr("telegram_pinned_message.welcome", "topic_id"),
					func(s *terraform.State) error {
						_, err := fmt.Sscan(s.RootModule().Resources["telegram_pinned_message.rules"].Primary.Attributes["message_id"], &msgID)
						return err
					},
				),
			},
			{Config: config("1. Be kind"), PlanOnly: true},
			{ResourceName: "telegram_pinned_message.rules", ImportState: true, ImportStateVerify: true},
			// Text change edits the same message.
			{
				Config: config("1. Be kind\n2. No spam"),
				Check: func(*terraform.State) error {
					m, err := f.GetMessage(context.Background(), onlyGroup(t, f), msgID)
					if err != nil || m.Text != "1. Be kind\n2. No spam" {
						return fmt.Errorf("message not edited in place: %+v %v", m, err)
					}
					if f.Calls["SendMessage"] != 2 {
						return fmt.Errorf("a new message was sent: %d", f.Calls["SendMessage"])
					}
					return nil
				},
			},
			// Drift: unpinned and edited by hand.
			{
				PreConfig: func() {
					f.Mutate(onlyGroup(t, f), func(_ *tgclient.Group, _ map[int]*tgclient.Topic, _ map[int64]*tgclient.Member, _ map[string]*tgclient.InviteLink, msgs map[int]*tgclient.Message) {
						msgs[msgID].Pinned = false
						msgs[msgID].Text = "lol"
					})
				},
				Config: config("1. Be kind\n2. No spam"),
				Check: func(*terraform.State) error {
					m, _ := f.GetMessage(context.Background(), onlyGroup(t, f), msgID)
					if !m.Pinned || m.Text != "1. Be kind\n2. No spam" {
						return fmt.Errorf("drift not reconciled: %+v", m)
					}
					return nil
				},
			},
			// Destroy unpins and leaves the message.
			{
				Config: groupBasic,
				Check: func(*terraform.State) error {
					m, err := f.GetMessage(context.Background(), onlyGroup(t, f), msgID)
					if err != nil {
						return fmt.Errorf("the message was deleted: %v", err)
					}
					if m.Pinned {
						return fmt.Errorf("the message is still pinned")
					}
					return nil
				},
			},
		},
	})
}

func TestGroupDataSource(t *testing.T) {
	f := newFake()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{
			{
				Config: groupBasic + `
data "telegram_group" "by_title" {
  title      = "Acme"
  depends_on = [telegram_group.g]
}
data "telegram_group" "by_chat_id" {
  id = telegram_group.g.chat_id
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair("data.telegram_group.by_title", "id", "telegram_group.g", "id"),
					resource.TestCheckResourceAttrPair("data.telegram_group.by_chat_id", "id", "telegram_group.g", "id"),
					resource.TestCheckResourceAttr("data.telegram_group.by_title", "forum", "true"),
					resource.TestCheckResourceAttr("data.telegram_group.by_title", "member_count", "1"),
				),
			},
			{
				Config: groupBasic + `
data "telegram_group" "missing" {
  title      = "No such group"
  depends_on = [telegram_group.g]
}`,
				ExpectError: regexp.MustCompile(`No such group`),
			},
		},
	})
}

// writeTestPhoto writes a square, single-colour PNG and returns its path.
func writeTestPhoto(t *testing.T, size int, c color.RGBA) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "photo.png")
	fillTestPhoto(t, file, size, c)
	return filepath.ToSlash(file)
}

func fillTestPhoto(t *testing.T, file string, size int, c color.RGBA) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGroupPhoto(t *testing.T) {
	f := newFake()
	photo := writeTestPhoto(t, 64, color.RGBA{R: 200, A: 255})
	notAnImage := filepath.ToSlash(filepath.Join(t.TempDir(), "photo.txt"))
	if err := os.WriteFile(notAnImage, []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := func(photo string) string {
		line := ""
		if photo != "" {
			line = fmt.Sprintf("photo = %q", photo)
		}
		return fmt.Sprintf(`
resource "telegram_group" "g" {
  title               = "Acme"
  deletion_protection = false
  %s
}`, line)
	}
	uploads := func(want int) resource.TestCheckFunc {
		return func(*terraform.State) error {
			if got := f.Calls["SetGroupPhoto"]; got != want {
				return fmt.Errorf("photo uploaded %d times, want %d", got, want)
			}
			return nil
		}
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{
			{Config: config(notAnImage), ExpectError: regexp.MustCompile(`neither a JPEG nor a PNG`)},
			{
				Config: config(photo),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestMatchResourceAttr("telegram_group.g", "photo_sha256", regexp.MustCompile(`^[0-9a-f]{64}$`)),
					resource.TestMatchResourceAttr("telegram_group.g", "photo_id", regexp.MustCompile(`^[1-9]\d*$`)),
					uploads(1),
					func(*terraform.State) error {
						want, _ := os.ReadFile(photo)
						if !bytes.Equal(f.Photo(onlyGroup(t, f)), want) {
							return fmt.Errorf("the uploaded photo is not the file")
						}
						return nil
					},
				),
			},
			// Same file: nothing to do, and nothing uploaded.
			{Config: config(photo), PlanOnly: true},
			// An imported group has a photo but no record of the file: the hash is empty.
			{ResourceName: "telegram_group.g", ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"deletion_protection", "photo", "photo_sha256"}},
			// The file's contents change → uploaded again.
			{
				PreConfig: func() { fillTestPhoto(t, photo, 64, color.RGBA{B: 200, A: 255}) },
				Config:    config(photo),
				Check:     uploads(2),
			},
			// Drift: somebody changes the photo in Telegram → the file is put back.
			{
				PreConfig: func() { _ = f.SetGroupPhoto(context.Background(), onlyGroup(t, f), []byte("someone else's")) },
				Config:    config(photo),
				Check:     uploads(4),
			},
			{Config: config(photo), PlanOnly: true},
			// Not managed any more: the photo stays.
			{
				Config: config(""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("telegram_group.g", "photo_sha256", ""),
					resource.TestMatchResourceAttr("telegram_group.g", "photo_id", regexp.MustCompile(`^[1-9]\d*$`)),
					uploads(4),
				),
			},
			{Config: config(""), PlanOnly: true},
		},
	})
}

func TestGroupMembersDataSource(t *testing.T) {
	f := newFake()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{{
			Config: groupBasic + `
data "telegram_user" "alice" { username = "alice" }
data "telegram_user" "bot" { username = "deploy_bot" }

resource "telegram_member" "alice" {
  group_id = telegram_group.g.id
  user_id  = data.telegram_user.alice.id
}

resource "telegram_admin" "bot" {
  group_id = telegram_group.g.id
  user_id  = data.telegram_user.bot.id
}

data "telegram_group_members" "all" {
  group_id   = telegram_group.g.id
  depends_on = [telegram_member.alice, telegram_admin.bot]
}

output "people" {
  value = join(",", sort([for m in data.telegram_group_members.all.members : m.username if !m.bot]))
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.telegram_group_members.all", "members.#", "3"),
				resource.TestCheckResourceAttr("data.telegram_group_members.all", "members.0.status", "creator"),
				resource.TestCheckResourceAttr("data.telegram_group_members.all", "members.1.username", "alice"),
				resource.TestCheckResourceAttr("data.telegram_group_members.all", "members.1.status", "member"),
				resource.TestCheckResourceAttr("data.telegram_group_members.all", "members.2.bot", "true"),
				resource.TestCheckResourceAttr("data.telegram_group_members.all", "members.2.status", "administrator"),
				resource.TestCheckOutput("people", "alice,owner"),
			),
		}},
	})
}

func TestTopicIconsDataSource(t *testing.T) {
	f := newFake()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(f),
		Steps: []resource.TestStep{{
			Config: groupBasic + `
data "telegram_topic_icons" "all" {}

resource "telegram_topic" "launch" {
  group_id      = telegram_group.g.id
  title         = "Launches"
  icon_emoji_id = data.telegram_topic_icons.all.icons["🚀"]
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.telegram_topic_icons.all", "icons.%", "2"),
				// Two pictograms stand for 🚀: the first one is the entry.
				resource.TestCheckResourceAttr("telegram_topic.launch", "icon_emoji_id", "5000000000000000001"),
			),
		}},
	})
}
