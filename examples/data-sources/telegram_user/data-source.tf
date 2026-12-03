data "telegram_user" "alice" {
  username = "alice_example"
}

# The account the provider runs as.
data "telegram_user" "me" {}
