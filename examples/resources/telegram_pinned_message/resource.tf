resource "telegram_pinned_message" "rules" {
  group_id = telegram_group.workspace.id
  text     = <<-EOT
    Welcome to Acme Workspace.

    1. Work talk goes to its topic; General is for everything else.
    2. Announcements is read-only.
    3. No customer data in this chat.
  EOT
}

resource "telegram_pinned_message" "engineering" {
  group_id = telegram_group.workspace.id
  topic_id = telegram_topic.this["engineering"].topic_id
  text     = "Engineering: design questions, reviews, incidents. Deploy logs live in the Automation group."
}
