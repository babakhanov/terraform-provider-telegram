terraform {
  required_providers {
    telegram = {
      source  = "babakhanov/telegram"
      version = "~> 0.1"
    }
  }
}

# Credentials come from the environment, so nothing secret is in the
# configuration or the plan:
#
#   TELEGRAM_API_ID, TELEGRAM_API_HASH   from https://my.telegram.org
#   TELEGRAM_SESSION_FILE                written by `telegram-auth login`
#   TELEGRAM_SESSION                     in CI: the output of `telegram-auth export`
provider "telegram" {}
