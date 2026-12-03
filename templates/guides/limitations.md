---
page_title: "What Telegram allows"
description: |-
  The Telegram rules the provider works within, and what it deliberately does not do.
---

# What Telegram allows

The provider reports Telegram's refusals as errors. It never records success
for something Telegram did not do.

## Groups

* Only **supergroups** are managed. A basic group is upgraded to a supergroup
  by Telegram the first time topics, admins with custom rights or a slow mode
  are set in the app; import it after that.
* The account must be a member (to read) and an administrator with the right
  in question (to change).
* **Deleting a group deletes its history for everyone and cannot be undone.**
  `deletion_protection` is `true` by default; also use `prevent_destroy`.
* *History for new members* cannot be changed while the group is a forum.
* The *photo* is uploaded from a file. Telegram does not say what the picture
  is, only that it changed: a photo changed by hand is replaced by the file at
  the next apply; a group whose `photo` is unset keeps whatever it has.
* Not managed: public username, reactions, auto-delete timer, linked
  channel, join requests for public groups, transfer of ownership.
* An account can create only a limited number of groups per day and be in
  about 500 groups and channels in total.

## Topics

* **There are no per-topic members or permissions.** Everyone in the group
  sees every topic. To restrict who can read something, use a separate group.
  The one per-topic switch is *closed*: only administrators with the *manage
  topics* right can post in a closed topic.
* The **General** topic (id 1) always exists. It can be renamed, closed or
  hidden, not deleted; `general = true` adopts it.
* Deleting a topic deletes all of its messages. Destroying a
  `telegram_topic` closes it instead, unless `delete_history_on_destroy` is set.
* The icon colour is fixed at creation.

## Members

* Adding someone is subject to **their** privacy settings. If they do not
  allow it, the apply fails and names the user; send an invite link.
* Adding many people quickly gets the account rate-limited (`PEER_FLOOD`),
  for hours or days. Roll a large team out in batches, or by invite link.
* An account can only address users it has seen: look users up by username
  with `telegram_user`. Usernames can be released and taken by someone else —
  the numeric id identifies the account.
* What a lookup learns (the user's *access hash*, valid for this account
  only, not a credential) is kept in `terraform-provider-telegram/peers.json`
  in the user's cache directory, mode `0600`, because Terraform plans and
  applies in separate processes. A saved plan applied on **another machine**
  than the one that planned it cannot address users the plan looked up: plan
  and apply in the same job. Deleting the file is harmless.
* A member who leaves is planned to be added again. If that is not wanted,
  remove them from the configuration.
* The provider's own account, and the group's creator, cannot be removed.

## Administrators

* The creator cannot be managed.
* An account can grant only rights it has, and — unless it is the creator —
  change only administrators it appointed.
* Custom titles: 16 characters, no emoji.

## Invite links

* The link is stored in state (sensitive). It is a credential.
* A link revoked in Telegram gets a **new URL** when re-created.
* The primary link of a group is not managed.

## Pinned messages

* Plain text, at most 4096 characters, sent by the provider's account.
* A message cannot be moved to another topic.

## Rate limits

Telegram answers bursts with `FLOOD_WAIT_n`. The provider spaces its requests,
waits out anything up to `max_flood_wait` (default 5 minutes) and retries; a
longer wait is reported with its duration. Applying with `-parallelism=1`
helps for large changes.

## Privacy and compliance

Managing Telegram with Terraform does not make Telegram a compliant system of
record. Messages are stored by Telegram, ordinary group chats are not
end-to-end encrypted, and member lists are visible to members. The state file
holds Telegram user ids, group ids and invite links — personal data in the
sense of the GDPR: keep it encrypted, access-restricted, and out of
repositories. The `telegram_user` data source exposes no names for that
reason; avoid lookups by phone number, which put the number into state.
