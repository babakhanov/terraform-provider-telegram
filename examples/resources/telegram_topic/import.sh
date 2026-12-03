# <group_id>/<topic_id>; the General topic is always <group_id>/1.
# data.telegram_topics lists the ids of an existing group's topics.
terraform import 'telegram_topic.this["engineering"]' 2234567890/42
terraform import telegram_topic.general 2234567890/1
