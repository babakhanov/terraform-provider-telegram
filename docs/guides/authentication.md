---
page_title: "Authentication"
description: |-
  API credentials, the one-time interactive sign-in, sessions in CI, and how to revoke them.
---

# Authentication

The provider acts as a **Telegram user account**, over MTProto — the protocol
the Telegram apps use. A bot token is not enough: the Bot API cannot create
groups, and cannot list or look up topics and members.

Two things are needed: **API credentials**, which identify the application,
and a **session**, which is the signed-in account.

## Which account

Use an account that belongs to the organisation, not to a person: a phone
number the organisation controls, two-step verification on, a recovery e-mail
that is a shared mailbox. The account that creates a group is its *owner*;
ownership can be transferred only by hand in a Telegram app, and only after
two-step verification has been enabled for a week.

## 1. API credentials

1. Open <https://my.telegram.org> and sign in with the account's phone number
   (the code arrives in Telegram, not by SMS).
2. *API development tools* → fill in an app title and short name (anything;
   platform *Other*) → *Create application*.
3. Note `api_id` (a number) and `api_hash` (32 hex characters).

One pair per account, and it cannot be deleted or rotated on demand — treat
`api_hash` as a secret. Give them to the provider through the environment:

```sh
export TELEGRAM_API_ID=1234567
export TELEGRAM_API_HASH=0123456789abcdef0123456789abcdef
```

## 2. Sign in once

```sh
go install github.com/babakhanov/terraform-provider-telegram/cmd/telegram-auth@latest
telegram-auth login
```

`telegram-auth` asks for the phone number, the login code Telegram sends to
the account's other devices, and the two-step verification password if there
is one. Neither the code nor the password is stored. It writes the session to
`terraform-provider-telegram/session.json` under the user's configuration
directory (`~/Library/Application Support` on macOS, `~/.config` on Linux),
mode `0600`. `-session-file` or `TELEGRAM_SESSION_FILE` puts it elsewhere.

`telegram-auth status` shows which account a session belongs to.

From here on the provider runs without prompts.

## 3. Sessions in CI

```sh
telegram-auth export | gh secret set TELEGRAM_SESSION --env telegram
```

`export` prints the session as one base64 line and refuses to print it to a
terminal. In the job, expose it as `TELEGRAM_SESSION`; the provider keeps it
in memory and writes it nowhere.

Give CI **its own session** (`telegram-auth login -session-file ci.json`,
export that one, delete the file): each then shows as a separate device and
can be revoked without touching the other.

## What the session is

Full access to the account: every chat, every contact, the ability to sign
other devices out. Anyone holding the file or the secret *is* that account.

* It is never written to Terraform state, plans or logs.
* The provider refuses a session file that other users of the machine can read.
* Do not commit it. Do not put it in a `.tfvars` file.

## Revoking

* One session: Telegram → *Settings → Devices* → select it → *Terminate*;
  or `telegram-auth logout` on the machine that has the file.
* All of them: *Settings → Devices → Terminate all other sessions*.

A terminated session makes the next `terraform plan` fail with *Telegram
session is not signed in*; nothing is changed in the groups.

## Provider settings

Everything can also be set in the `provider` block, but the environment is
the better place — a variable in configuration ends up in plan files.
