# Terraform Provider for Telegram

[![Test](https://github.com/babakhanov/terraform-provider-telegram/actions/workflows/test.yml/badge.svg)](https://github.com/babakhanov/terraform-provider-telegram/actions/workflows/test.yml)

Manage a Telegram workspace as code: private supergroups, forum topics,
members, administrators, invite links and pinned messages — with plan, apply,
import and drift detection, from Terraform or OpenTofu.

```hcl
resource "telegram_group" "workspace" {
  title = "Acme Workspace"
  forum = true
}

resource "telegram_topic" "this" {
  for_each = toset(["Engineering", "Product & Design", "Customer Support"])

  group_id = telegram_group.workspace.id
  title    = each.key
}
```

The provider speaks **MTProto** (through [gotd/td](https://github.com/gotd/td))
and acts as a **user account**. The Bot API is not enough for this job: a bot
cannot create a group, and cannot list the topics or members of one.

> **Status: 0.x.** The whole plan / apply / import / destroy lifecycle is
> covered by tests against an in-memory model of Telegram, on Terraform and
> OpenTofu. The test against Telegram itself (`make testlive`) needs a signed-in
> account and is run by hand; see [Testing](#testing). Try it on a throwaway
> group before pointing it at one you care about.

## What it manages

| Resource | |
|---|---|
| [`telegram_group`](docs/resources/group.md) | A private supergroup: title, description, photo, forum mode, member permissions, slow mode, history visibility, content protection. |
| [`telegram_topic`](docs/resources/topic.md) | A forum topic: create, rename, close / reopen, icon; adopts the built-in General topic. |
| [`telegram_member`](docs/resources/member.md) | One user's membership: add, remove, optionally ban on removal. |
| [`telegram_admin`](docs/resources/admin.md) | One administrator's rights and custom title. This is also how a bot joins. |
| [`telegram_invite_link`](docs/resources/invite_link.md) | An invite link: title, expiry, usage limit, join requests; revoked on destroy. |
| [`telegram_pinned_message`](docs/resources/pinned_message.md) | A text message kept pinned: rules, a topic's purpose. |

| Data source | |
|---|---|
| [`telegram_group`](docs/data-sources/group.md) | An existing group by id or exact title. |
| [`telegram_topic`](docs/data-sources/topic.md) / [`telegram_topics`](docs/data-sources/topics.md) | One topic by title / every topic of a group. |
| [`telegram_topic_icons`](docs/data-sources/topic_icons.md) | The emoji usable as topic icons → the id `icon_emoji_id` takes. |
| [`telegram_group_members`](docs/data-sources/group_members.md) | Who is in a group right now, to compare with what the configuration declares. |
| [`telegram_user`](docs/data-sources/user.md) | A user or bot by username → the id the resources take. |

Every resource can be imported, so a group that already exists is adopted
without recreating it or losing a message.

## What Telegram does not allow

The provider reports Telegram's refusals as errors; it never records success
for something Telegram did not do. The ones that shape a design:

- **No per-topic access.** Everyone in a group sees all of its topics. To
  restrict who reads something, use a separate group. (A *closed* topic limits
  who can post, not who can read.)
- **Adding people depends on their privacy settings.** If a user does not
  allow being added, the apply fails and names them — use an invite link.
  Adding many people quickly gets the account rate-limited for hours or days.
- **Deleting is permanent.** Deleting a group or topic deletes its messages
  for everyone. `telegram_group` refuses to be destroyed while
  `deletion_protection` is `true` (the default), and destroying a
  `telegram_topic` closes it rather than deleting it unless told otherwise.
- **Ownership** of a group cannot be transferred through the API.

The full list is in [What Telegram allows](docs/guides/limitations.md).

## Getting started

### 1. API credentials

Sign in at <https://my.telegram.org> with the phone number of the account
that will own the groups → *API development tools* → create an application.
That gives an `api_id` and an `api_hash`.

Use an account that belongs to the organisation rather than a person, with
two-step verification on. Details: [Authentication](docs/guides/authentication.md).

### 2. Sign in once

```sh
go install github.com/babakhanov/terraform-provider-telegram/cmd/telegram-auth@latest

export TELEGRAM_API_ID=1234567
export TELEGRAM_API_HASH=0123456789abcdef0123456789abcdef
telegram-auth login
```

`telegram-auth` asks for the phone number, the login code and the two-step
verification password, and saves a session file (mode `0600`). Nothing else is
stored. Pre-built binaries are attached to each
[release](https://github.com/babakhanov/terraform-provider-telegram/releases).

### 3. Use the provider

```hcl
terraform {
  required_providers {
    telegram = {
      source  = "babakhanov/telegram"
      version = "~> 0.1"
    }
  }
}

provider "telegram" {} # credentials and session come from the environment
```

Until the provider is listed in a registry, install a release into the local
plugin mirror, which both Terraform and OpenTofu read:

```sh
curl -fsSL https://raw.githubusercontent.com/babakhanov/terraform-provider-telegram/main/scripts/install.sh | bash -s -- 0.3.0
terraform init
```

The script verifies the download against the release's checksums. From a
checkout, `make install` builds and installs a development version instead.

### In CI

```sh
telegram-auth export | gh secret set TELEGRAM_SESSION --env telegram
```

Expose `TELEGRAM_API_ID`, `TELEGRAM_API_HASH` and `TELEGRAM_SESSION` to the
job. The session is held in memory and written nowhere.

## Security

- The session is **full access to the account**. It is read from the
  environment or a `0600` file and never written to state, plans or logs. The
  provider refuses a session file other users can read.
- Revoke a session at any time in Telegram → *Settings → Devices*, or with
  `telegram-auth logout`.
- State holds group ids, user ids and invite links. Keep it encrypted and
  access-restricted. Managing Telegram with Terraform does not make Telegram a
  compliant system of record; see the
  [privacy notes](docs/guides/limitations.md#privacy-and-compliance).

## Testing

```sh
make test       # unit tests
make testacc    # the Terraform lifecycle against an in-memory Telegram; no account needed
make testlive   # against Telegram: creates one "tf-provider-test <time>" supergroup, exercises it, deletes it
```

`make testlive` needs `TELEGRAM_API_ID`, `TELEGRAM_API_HASH` and a session. It
touches no other chat of the account. Set `TELEGRAM_TEST_USERNAME` to a user
or bot that may be added, to cover members and administrators too.

## Development

```sh
make build      # the provider and telegram-auth
make docs       # regenerate docs/ from the schema, templates/ and examples/
make lint
make snapshot   # all release archives, locally (needs goreleaser)
```

A tag `vX.Y.Z` builds and publishes a release for macOS and Linux, amd64 and
arm64. With `GPG_PRIVATE_KEY` and `GPG_PASSPHRASE` repository secrets the
checksums are signed, which the Terraform and OpenTofu registries require.

## Licence

[MIT](LICENSE). Not affiliated with Telegram.
