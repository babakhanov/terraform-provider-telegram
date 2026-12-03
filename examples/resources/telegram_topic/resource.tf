locals {
  topics = {
    engineering   = { title = "Engineering" }
    announcements = { title = "Announcements", closed = true } # administrators post, everyone reads
  }
}

resource "telegram_topic" "this" {
  for_each = local.topics

  group_id = telegram_group.workspace.id
  title    = each.value.title
  closed   = try(each.value.closed, false)

  lifecycle {
    prevent_destroy = true
  }
}

# The built-in General topic is adopted, not created.
resource "telegram_topic" "general" {
  group_id = telegram_group.workspace.id
  general  = true
  title    = "General"
}

# What a bot passes as message_thread_id.
output "engineering_thread_id" {
  value = telegram_topic.this["engineering"].topic_id
}
