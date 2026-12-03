resource "telegram_invite_link" "onboarding" {
  group_id       = telegram_group.workspace.id
  title          = "Onboarding"
  request_needed = true # an administrator approves each join
}

resource "telegram_invite_link" "contractor" {
  group_id    = telegram_group.workspace.id
  title       = "Contractor, December"
  usage_limit = 1
  expire_date = "2026-12-31T00:00:00Z"
}

output "onboarding_link" {
  value     = telegram_invite_link.onboarding.link
  sensitive = true
}
