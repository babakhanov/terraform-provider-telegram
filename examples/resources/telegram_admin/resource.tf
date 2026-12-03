resource "telegram_admin" "alice" {
  group_id = telegram_group.workspace.id
  user_id  = telegram_member.alice.user_id

  custom_title    = "Engineering"
  manage_topics   = true
  pin_messages    = true
  delete_messages = true
  invite_users    = true
}

# A bot that posts notifications: adding it as an administrator is how a bot
# joins, and manage_topics lets it post in closed topics.
data "telegram_user" "notifier" {
  username = "acme_notifier_bot"
}

resource "telegram_admin" "notifier" {
  group_id      = telegram_group.workspace.id
  user_id       = data.telegram_user.notifier.id
  custom_title  = "Notifier"
  manage_topics = true
}
