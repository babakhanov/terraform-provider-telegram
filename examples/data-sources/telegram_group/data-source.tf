# Find an existing group to import, or to manage topics in.
data "telegram_group" "existing" {
  title = "Acme Workspace"
}

import {
  to = telegram_group.workspace
  id = data.telegram_group.existing.id
}
