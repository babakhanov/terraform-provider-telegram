data "telegram_topics" "existing" {
  group_id = data.telegram_group.existing.id
}

# The ids needed to import the topics of a group that already exists.
output "topic_ids" {
  value = { for t in data.telegram_topics.existing.topics : t.title => t.topic_id }
}
