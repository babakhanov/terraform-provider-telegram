data "telegram_topic_icons" "all" {}

resource "telegram_topic" "releases" {
  group_id      = telegram_group.workspace.id
  title         = "Releases"
  icon_emoji_id = data.telegram_topic_icons.all.icons["🚀"]
}

# Every emoji that can be used.
output "topic_icons" {
  value = keys(data.telegram_topic_icons.all.icons)
}
