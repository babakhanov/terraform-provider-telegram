data "telegram_user" "alice" {
  username = "alice_example"
}

resource "telegram_member" "alice" {
  group_id = telegram_group.workspace.id
  user_id  = data.telegram_user.alice.id

  # Offboarding: removing this resource also bans the account, so an invite
  # link that is still around does not let it back in.
  ban_on_destroy = true
}
