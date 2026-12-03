package provider

import (
	"fmt"
	"image/color"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestLive runs the provider against Telegram itself. It creates a dedicated,
// clearly named supergroup, exercises every resource in it and deletes it
// again; it touches no other chat of the account.
//
//	TF_ACC=1 TELEGRAM_LIVE_TEST=1 TELEGRAM_API_ID=… TELEGRAM_API_HASH=… go test ./internal/provider -run TestLive -v
//
// The session comes from TELEGRAM_SESSION / TELEGRAM_SESSION_FILE or the
// default file (telegram-auth login). Set TELEGRAM_TEST_USERNAME to a user or
// bot that may be added to the test group to cover members and admins too.
func TestLive(t *testing.T) {
	if os.Getenv("TELEGRAM_LIVE_TEST") == "" {
		t.Skip("set TELEGRAM_LIVE_TEST=1 to run against Telegram")
	}
	title := fmt.Sprintf("tf-provider-test %s", time.Now().UTC().Format("2006-01-02 15:04:05"))
	live := map[string]func() (tfprotov6.ProviderServer, error){
		"telegram": providerserver.NewProtocol6WithError(New("test")()),
	}
	photo := writeTestPhoto(t, 640, color.RGBA{R: 0x1d, G: 0x4e, B: 0xd8, A: 0xff})
	base := func(title, description string, closed bool, text string) string {
		return fmt.Sprintf(`
resource "telegram_group" "g" {
  title               = %q
  description         = %q
  forum               = true
  deletion_protection = false
  photo               = "`+photo+`"
  permissions = {
    manage_topics = false
    pin_messages  = false
    change_info   = false
  }
}

resource "telegram_topic" "general" {
  group_id = telegram_group.g.id
  general  = true
  title    = "Lobby"
}

resource "telegram_topic" "eng" {
  group_id                  = telegram_group.g.id
  title                     = "Engineering"
  closed                    = %t
  delete_history_on_destroy = true
}

resource "telegram_invite_link" "l" {
  group_id    = telegram_group.g.id
  title       = "tf test"
  usage_limit = 1
}

resource "telegram_pinned_message" "rules" {
  group_id = telegram_group.g.id
  topic_id = telegram_topic.eng.topic_id
  text     = %q
}

data "telegram_topics" "all" {
  group_id   = telegram_group.g.id
  depends_on = [telegram_topic.eng, telegram_topic.general]
}

data "telegram_group" "by_title" {
  title      = telegram_group.g.title
  depends_on = [telegram_group.g]
}

data "telegram_group_members" "all" {
  group_id = telegram_group.g.id
}
`, title, description, closed, text)
	}
	steps := []resource.TestStep{
		{
			Config: base(title, "created by the provider's live test", false, "rules v1"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("telegram_group.g", "forum", "true"),
				resource.TestCheckResourceAttr("telegram_group.g", "permissions.manage_topics", "false"),
				resource.TestCheckResourceAttr("telegram_group.g", "permissions.send_messages", "true"),
				resource.TestCheckResourceAttr("telegram_topic.general", "topic_id", "1"),
				resource.TestCheckResourceAttr("telegram_topic.general", "title", "Lobby"),
				resource.TestCheckResourceAttr("data.telegram_topics.all", "topics.#", "2"),
				resource.TestCheckResourceAttrPair("data.telegram_group.by_title", "id", "telegram_group.g", "id"),
				resource.TestMatchResourceAttr("telegram_invite_link.l", "link", regexp.MustCompile(`^https://t\.me/`)),
				resource.TestCheckResourceAttr("telegram_pinned_message.rules", "pinned", "true"),
				resource.TestMatchResourceAttr("telegram_group.g", "photo_id", regexp.MustCompile(`^[1-9]\d*$`)),
				resource.TestCheckResourceAttr("data.telegram_group_members.all", "members.#", "1"),
				resource.TestCheckResourceAttr("data.telegram_group_members.all", "members.0.status", "creator"),
			),
		},
		// What Telegram reports must equal what was configured: no diff.
		{Config: base(title, "created by the provider's live test", false, "rules v1"), PlanOnly: true},
		// An imported group is protected until the configuration says otherwise.
		{ResourceName: "telegram_group.g", ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"deletion_protection", "photo", "photo_sha256"}},
		{ResourceName: "telegram_topic.eng", ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"delete_history_on_destroy"}},
		{ResourceName: "telegram_pinned_message.rules", ImportState: true, ImportStateVerify: true},
		{
			Config: base(title+" (renamed)", "updated", true, "rules v2"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("telegram_group.g", "description", "updated"),
				resource.TestCheckResourceAttr("telegram_topic.eng", "closed", "true"),
				resource.TestCheckResourceAttr("telegram_pinned_message.rules", "text", "rules v2"),
			),
		},
		{Config: base(title+" (renamed)", "updated", true, "rules v2"), PlanOnly: true},
	}
	if user := os.Getenv("TELEGRAM_TEST_USERNAME"); user != "" {
		members := base(title+" (renamed)", "updated", true, "rules v2") + fmt.Sprintf(`
data "telegram_user" "u" { username = %q }

resource "telegram_member" "u" {
  group_id = telegram_group.g.id
  user_id  = data.telegram_user.u.id
}

resource "telegram_admin" "u" {
  group_id      = telegram_group.g.id
  user_id       = telegram_member.u.user_id
  custom_title  = "tf test"
  manage_topics = true
}
`, user)
		steps = append(steps,
			resource.TestStep{Config: members, Check: resource.TestCheckResourceAttr("telegram_admin.u", "manage_topics", "true")},
			resource.TestStep{Config: members, PlanOnly: true},
			resource.TestStep{ResourceName: "telegram_admin.u", ImportState: true, ImportStateVerify: true},
		)
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: live, Steps: steps})
}
