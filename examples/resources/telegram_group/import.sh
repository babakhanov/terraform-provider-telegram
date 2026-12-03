# By channel id, or by the Bot API chat id (-100…). The account must be in the group.
terraform import telegram_group.workspace 2234567890
terraform import telegram_group.workspace -- -1002234567890
