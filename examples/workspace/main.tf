# A complete small workspace: one forum group, its topics, a rules message,
# an invite link and a notification bot. Run it against a test account first.
terraform {
  required_providers {
    telegram = {
      source  = "babakhanov/telegram"
      version = "~> 0.1"
    }
  }
}

provider "telegram" {}

variable "topics" {
  type = map(object({
    title  = string
    closed = optional(bool, false)
  }))
  default = {
    announcements = { title = "Announcements", closed = true }
    engineering   = { title = "Engineering" }
    support       = { title = "Customer Support" }
  }
}

variable "bot_username" {
  description = "A bot to add as an administrator, e.g. for notifications. Empty = none."
  type        = string
  default     = ""
}

resource "telegram_group" "this" {
  title       = "Example Workspace"
  description = "Managed by Terraform."
  forum       = true

  permissions = {
    change_info   = false
    pin_messages  = false
    manage_topics = false
  }

  # true (the default) makes `terraform destroy` fail rather than delete the
  # group and its history. Left off here so the example can be cleaned up.
  deletion_protection = false
}

resource "telegram_topic" "general" {
  group_id = telegram_group.this.id
  general  = true
  title    = "General"
}

resource "telegram_topic" "this" {
  for_each = var.topics

  group_id = telegram_group.this.id
  title    = each.value.title
  closed   = each.value.closed
}

resource "telegram_pinned_message" "rules" {
  group_id = telegram_group.this.id
  text     = "Welcome. Work talk goes to its topic; General is for everything else."

  depends_on = [telegram_topic.general]
}

resource "telegram_invite_link" "join" {
  group_id       = telegram_group.this.id
  title          = "Join"
  request_needed = true
}

data "telegram_user" "bot" {
  count    = var.bot_username == "" ? 0 : 1
  username = var.bot_username
}

resource "telegram_admin" "bot" {
  count = var.bot_username == "" ? 0 : 1

  group_id      = telegram_group.this.id
  user_id       = data.telegram_user.bot[0].id
  manage_topics = true
}

output "chat_id" {
  value = telegram_group.this.chat_id
}

output "thread_ids" {
  description = "message_thread_id per topic, for bots."
  value       = { for k, t in telegram_topic.this : k => t.topic_id }
}

output "invite_link" {
  value     = telegram_invite_link.join.link
  sensitive = true
}
