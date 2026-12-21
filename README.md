# icloud-mcp

An MCP server that runs on your own always-on Mac, signed in to iCloud, and gives Claude access to Mail,
Calendars, Reminders, Contacts, Notes, iCloud Drive (with Desktop and Documents) and Messages: reading,
sending, changing and deleting. Not included: Find My, Photos, Keychain and Passwords, Home.

![Claude reaches your proxy over HTTPS, the proxy reaches the program on loopback, and the program reaches Mail, Calendars and Reminders, Contacts, Notes, iCloud Drive and Messages on the same Mac](docs/how-it-fits.svg)

## What Claude can do

`mail_new_since` and `messages_new` return what arrived since their last call, so Claude can ask "anything new?"
whenever it is asked. Scheduling that is up to you, in Claude.

| | Looks | Adds or changes | Sends, overwrites, trashes or deletes |
|---|---|---|---|
| Mail `mail_` | `list_mailboxes` `search` `read` `thread` `open_attachment` `new_since` | `draft_new` `draft_reply` `draft_forward` `mark_read` `flag` `move` `archive` | `send_new` `send_reply` `send_forward` `send_draft` `move_to_trash` |
| Calendars `calendar_` | `list_calendars` `find_events` `read_event` | `create_event` | `update_event` `delete_event` |
| Reminders `reminder_` | `list_lists` `find` | `create` | `update` `complete` `delete` |
| Contacts `contact_` | `search` `read` | `create` | `update` `delete` |
| Notes `notes_` | `list_folders` `find` `read` | `create` | `change` `move_to_trash` |
| iCloud Drive `drive_` | `list` `search` `read` | `create_file` `create_folder` `move` | `replace_file` `move_to_trash` |
| Messages `messages_` | `list_chats` `read` `search` `new` `read_attachment` | | `send_text` `send_file` |

The right-hand column is marked destructive to Claude, and each of those tools tells Claude to confirm with you
first, so its connector settings can hold those tools back for your approval. The `delete` tools in Calendars, Reminders and Contacts are permanent. The `move_to_trash` tools in Mail,
Notes and Drive put the item in the Trash or Recently Deleted, where you can restore it until it is emptied;
Mail and Notes do that by themselves after a while. `drive_replace_file` moves the old file to the Trash before
the new one takes its place, and `notes_change` leaves the old text in Recently Deleted as "Previous version of
...". Nothing here erases mail, notes or files for good: what is already in the Trash or Recently Deleted is
left alone, and so are notes in an account that has no Recently Deleted folder. A shared note is refused too,
since for one someone else shared it cannot be shown to be restorable: delete it in the Notes app itself.

Mail refuses a few things: `from` must be one of Mail's own addresses; `mail_move` files anywhere except Trash (Junk is
allowed; use `mail_move_to_trash` to remove); messages in On My Mac mailboxes are not supported. The forward tools take
`attachments` and `attach_from` like the new and reply ones. A file sent with `messages_send_file` stays in a
temporary folder for up to two hours, since Messages may read it later; it is swept hourly once it is over an hour old. `calendar_update_event`
and `calendar_delete_event` with `span` `this` on a repeating event need `occurrence`; `all` means that occurrence and every later one.

`notes_find` reads note text one note at a time for up to 20 seconds, so with more than about 1,400 notes
it may return only notes whose names match, marked partial.

## Install

You need macOS 14 or later, a Mac that stays on and signed in to iCloud (the program runs in your login
session), and [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) 3 or later.

Get a checkout at the release you will install, since the installer refuses a release whose entitlements
differ from the checkout's. Root runs the installer from it, so clone it with `sudo` into a folder only root can
write; the installer refuses a checkout, or any folder above it, that root does not own or that group or others can write:

```
sudo mkdir -p /usr/local/src
sudo git clone https://github.com/rossetv/icloud-mcp /usr/local/src/icloud-mcp
cd /usr/local/src/icloud-mcp
sudo git checkout v1.2.3
```

`1.2.3` stands for the release you choose, here and below.

Make the local signing identity once. The installer re-signs every release with it, which is how macOS keeps
your permission grants across updates. It asks for a password for a new keychain.

```
sudo deploy/install.sh --make-identity --identity "iCloud MCP Local" \
  --keychain /Library/Keychains/icloud-mcp-signing.keychain-db
```

Install. Take the version and the tarball's SHA-256 from the release page (the `.sha256` file):

```
sudo deploy/install.sh --version 1.2.3 --sha256 <sha256 of the tarball> \
  --identity "iCloud MCP Local" \
  --keychain /Library/Keychains/icloud-mcp-signing.keychain-db --user "$(id -un)"
```

This downloads the release, checks the digest and the signature, re-signs it, puts `iCloud MCP.app` in
`/Applications`, starts a LaunchAgent in your own `~/Library/LaunchAgents`, and adds a weekly rotation job
(see below). A fork passes `--label` (its launchd label) and `--repo` (its `OWNER/REPO`). The bundle id in
`packaging/Info.plist` is this project's namespace: a fork changes it to its own.

#### Unattended installs and rollback

Without `--keychain-password-file` the installer asks for the keychain password. For a caller with no one at
the screen, put the password in a file and pass `--keychain-password-file PATH`. The installer refuses the file
unless it is a regular file (not a symlink) owned by root, mode 0600 or stricter, in a folder that is
owned by root and not writable by group or others. The password is one line of `[0-9A-Za-z+/=]` only, and
the `--keychain` path must hold no spaces. The password is never put on a command line. A random hex password
(`openssl rand -hex 32`) fits, set on the keychain with `security set-keychain-password`.

The trade-off: with the password on disk, anyone with root can sign as the local identity, which root could
already do.

A failed install puts the previous app back. The new version must also stay running for its first seconds, or
it is rolled back too. Exit codes, for a caller that sends alerts:

| Code | Meaning |
| --- | --- |
| 0 | Installed and running. |
| 2 | Wrong usage: a missing or unknown option. Nothing ran. |
| 1 | Failed before the running app was touched, or a first install failed and the app, agent and rotation job it added were removed. The settings, secret and logs it made stay, and a retry reuses them. |
| 3 | Failed after the stop. The old app was restored and is running. |
| 5 | The old app did not stop in time. It was started again and nothing changed: safe to retry later. |
| 4 | Failed after the stop and the old app could not be restored, or a first install failed and what it added could not be removed. The service is down or may still be running: alert at once and read the message. |

### Settings

The installer writes `/Library/Application Support/icloud-mcp/config.json` once and never overwrites it.
`serve` takes no options: the program always reads that path, so nothing can point it elsewhere, and it refuses to start unless
the file and its folder are root's and not writable by others. Edit it with `sudo`, then restart the service:

```
launchctl kickstart -k "gui/$(id -u)/io.github.rossetv.icloud-mcp"
```

```json
{
  "listen": "127.0.0.1:8765",
  "public_host": "mcp.example.com",
  "auth": {
    "mode": "cloudflare",
    "cloudflare": {
      "team_domain": "example.cloudflareaccess.com",
      "audience": "<the Access application's audience tag>",
      "allowed_emails": ["owner@example.com"]
    }
  },
  "gateway_secret_file": "/Library/Application Support/icloud-mcp/gateway-secret",
  "audit_log": "/Library/Logs/icloud-mcp/audit.log"
}
```

`listen` must be a loopback address unless `allow_non_loopback` is true. `public_host` is the name Claude
calls; requests for any other host are refused. `auth.mode` is `cloudflare` or `token`; `token` takes
`"token_file": "<absolute path>"` and no `cloudflare` block, and callers send `Authorization: Bearer <token>` (`bearer` in any case).
A secret file holds at least 32 characters, is mode 0600, belongs to the user the service runs as, and
lies in `/Library/Application Support/icloud-mcp/`: a secret anywhere else, where Drive could read it, is
refused. A Cloudflare token must carry exactly one audience, yours. An optional `limits` object sets
`max_request_bytes`, `max_response_bytes` (at least 1 MiB; an answer over it becomes an error, never a cut-off
reply), `call_timeout_seconds` and `requests_per_minute`; see
`deploy/config.example.json`. A wrong setting is named in `stderr.log` and the program exits.

### Permissions

Give the app these in System Settings, Privacy & Security. A grant survives updates, because each update is
re-signed with the same identity.

- Full Disk Access (for the Mail and Messages stores): add `/Applications/iCloud MCP.app` by hand with the
  `+` button.
- Calendars, Reminders and Contacts: macOS asks on the Mac's screen when the service first starts.
- Automation for Mail, Notes and Messages: macOS asks the first time Claude uses each.

Until a permission is granted, the tool says which one it needs.

### Token mode

Instead of Cloudflare, make a token the owner alone can read, and set `"mode": "token"` and
`"token_file": "/Library/Application Support/icloud-mcp/token"`:

```
sudo install -m 0600 -o "$(id -un)" -g wheel /dev/null "/Library/Application Support/icloud-mcp/token"
openssl rand -hex 32 | sudo tee "/Library/Application Support/icloud-mcp/token" >/dev/null
```

Add the connector in Claude with that token as a bearer token. Whether Claude's connector screen accepts one
is unconfirmed: try it, and use Cloudflare Access if it does not.

## Put it on the internet

The program listens on loopback only. A reverse proxy or a Cloudflare Tunnel makes `https://mcp.example.com`
reach `127.0.0.1:8765` and passes the `Host` header on unchanged.

With `"mode": "cloudflare"`, put a Cloudflare Access application in front of the host. The program checks
the `Cf-Access-Jwt-Assertion` token Access adds: its signature (against your team's published keys), audience,
expiry, and that the email is in `allowed_emails`. It does not trust the proxy to have checked. If
`gateway_secret_file` is set, the proxy must also add the secret's contents as an `X-Gateway-Secret` header;
the installer made one in `/Library/Application Support/icloud-mcp/gateway-secret`.

A reverse proxy in Caddy (nginx's `proxy_set_header` lines do the same; keep `Host $host`):

```
mcp.example.com {
	reverse_proxy 127.0.0.1:8765 {
		header_up X-Gateway-Secret "<contents of gateway-secret>"
	}
}
```

Caddy passes `Host` on by default. Give the proxy its own copy of the secret, readable by the proxy's user only.

For Cloudflare Access: in Zero Trust, add a self-hosted application for `mcp.example.com`, with a policy that
allows your email alone. Copy its audience tag into `audience` and your team domain into `team_domain`. Turn
on Managed OAuth for the application, so Claude can sign in through it.

Then in Claude: Settings, Connectors, add a custom connector with the URL `https://mcp.example.com/mcp`.

## Update, audit, uninstall

To update, fetch and check out the new release in the root-owned checkout, then run the install command again
with its version and SHA-256:

```
sudo git -C /usr/local/src/icloud-mcp fetch --tags
sudo git -C /usr/local/src/icloud-mcp checkout v1.2.4
```

A checkout in your home folder is refused: clone it again as shown under install.
Settings, secret and logs stay.

Every tool call adds one line to `/Library/Logs/icloud-mcp/audit.log`: the time, the tool, the outcome, and
ids or counts, never content. The file must be append-only, which the installer sets: the program refuses
to start without the flag. The program cannot rotate the log, so a root job does, every Sunday at 03:17,
and empties `stderr.log` in place when it is over 10 MiB. To rotate by hand:

```
sudo deploy/install.sh --rotate-audit --user "$(id -un)"
```

Rotated `audit-<time>.log` files stay append-only and root-owned. To remove an old one:
`sudo chflags nosappnd /Library/Logs/icloud-mcp/audit-<time>.log`, then `sudo rm` it.


To uninstall:

```
sudo deploy/uninstall.sh --user "$(id -un)"
```

This also removes the rotation job. It keeps the settings and logs and the signing identity. `--purge` also removes the settings and logs.
`--remove-identity --identity "iCloud MCP Local" --keychain /Library/Keychains/icloud-mcp-signing.keychain-db`
also removes the identity and its trust.

See [SECURITY.md](SECURITY.md) for what is checked and what is not, and
[CONTRIBUTING.md](CONTRIBUTING.md) to work on it.

## Licence

GPL-3.0, see [LICENSE](LICENSE).

`internal/pdf` is a vendored copy of a BSD-licensed PDF reader, with its own [LICENSE](internal/pdf/LICENSE).
