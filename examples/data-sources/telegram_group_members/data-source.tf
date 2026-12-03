data "telegram_group_members" "workspace" {
  group_id = telegram_group.workspace.id
}

# People who are in the group although the configuration does not list them,
# for example because they joined through an invite link.
check "undeclared_members" {
  assert {
    condition = length(setsubtract(
      [for m in data.telegram_group_members.workspace.members : m.username if !m.bot && m.status != "creator"],
      [for u in data.telegram_user.member : u.username],
    )) == 0
    error_message = "Somebody is in the group who is not in the configuration."
  }
}
