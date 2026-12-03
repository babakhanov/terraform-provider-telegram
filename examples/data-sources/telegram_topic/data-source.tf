data "telegram_topic" "deployments" {
  group_id = telegram_group.automation.id
  title    = "Deployments"
}

# For a bot: chat_id + message_thread_id.
output "deployments" {
  value = {
    chat_id           = telegram_group.automation.chat_id
    message_thread_id = data.telegram_topic.deployments.topic_id
  }
}
