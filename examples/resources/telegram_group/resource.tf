resource "telegram_group" "workspace" {
  title       = "Acme Workspace"
  description = "Internal. Rules are pinned in General."
  forum       = true

  # A square JPEG or PNG, 640×640 or larger; uploaded again when the file changes.
  photo = "${path.module}/workspace.jpg"

  # Members talk; only administrators shape the group.
  permissions = {
    change_info   = false
    pin_messages  = false
    manage_topics = false
  }

  lifecycle {
    prevent_destroy = true
  }
}

# The chat id a bot sends to.
output "workspace_chat_id" {
  value = telegram_group.workspace.chat_id
}
