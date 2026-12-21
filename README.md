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
| Reminders `reminder_` | `list_lists` `find` | `create` `complete` | `update` `delete` |
| Contacts `contact_` | `search` `read` | `create` | `update` `delete` |
| Notes `notes_` | `list_folders` `find` `read` | `create` | `change` `move_to_trash` |
| iCloud Drive `drive_` | `list` `search` `read` | `create_file` `create_folder` `move` | `replace_file` `move_to_trash` |
| Messages `messages_` | `list_chats` `read` `search` `new` `read_attachment` | | `send_text` `send_file` |

The right-hand column is marked destructive to Claude, so its connector settings can hold those tools back
for your approval. The `delete` tools in Calendars, Reminders and Contacts are permanent. The `move_to_trash` tools in Mail,
Notes and Drive put the item in the Trash or Recently Deleted, where you can restore it until it is emptied;
Mail and Notes do that by themselves after a while. `drive_replace_file` moves the old file to the Trash before
the new one takes its place, and `notes_change` leaves the old text in Recently Deleted as "Previous version of
...". Nothing here erases mail, notes or files for good: what is already in the Trash or Recently Deleted is
left alone, and so are notes in an account that has no Recently Deleted folder. A shared note is refused too,
since for one someone else shared it cannot be shown to be restorable: delete it in the Notes app itself.

`notes_find` reads note text one note at a time for up to 20 seconds, so with more than about 1,400 notes
it may return only notes whose names match, marked partial.

## Install

You need macOS 14 or later, a Mac that stays on and signed in to iCloud (the program runs in your login
session), and [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) 3 or later.

Get a checkout at the release you will install, since the installer refuses a release whose entitlements
differ from the checkout's:

```
git clone https://github.com/rossetv/icloud-mcp && cd icloud-mcp
git checkout v1.2.3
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
`/Applications`, and starts a LaunchAgent in your own `~/Library/LaunchAgents`. `--label` and `--repo` are
for a fork.

### Settings

The installer writes `/Library/Application Support/icloud-mcp/config.json` once and never overwrites it.
Edit it with `sudo`, then restart the service:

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
`"token_file": "<absolute path>"` and no `cloudflare` block, and callers send `Authorization: Bearer <token>`.
A secret file holds at least 32 characters and is not readable by others. An optional `limits` object sets
`max_request_bytes`, `max_response_bytes`, `call_timeout_seconds` and `requests_per_minute`; see
`deploy/config.example.json`. A wrong setting is named in `stderr.log` and the program exits.

### Permissions

Give the app these in System Settings, Privacy & Security. A grant survives updates, because each update is
re-signed with the same identity.

- Full Disk Access (for the Mail and Messages stores): add `/Applications/iCloud MCP.app` by hand with the
  `+` button.
- Calendars, Reminders and Contacts: macOS asks on the Mac's screen when the service first starts.
- Automation for Mail, Notes and Messages: macOS asks the first time Claude uses each.

Until a permission is granted, the tool says which one it needs.

## Put it on the internet

The program listens on loopback only. A reverse proxy or a Cloudflare Tunnel makes `https://mcp.example.com`
reach `127.0.0.1:8765` and passes the `Host` header on unchanged.

With `"mode": "cloudflare"`, put a Cloudflare Access application in front of the host. The program checks
the `Cf-Access-Jwt-Assertion` token Access adds: its signature (against your team's published keys), audience,
expiry, and that the email is in `allowed_emails`. It does not trust the proxy to have checked. If
`gateway_secret_file` is set, the proxy must also add the secret's contents as an `X-Gateway-Secret` header;
the installer made one in `/Library/Application Support/icloud-mcp/gateway-secret`.

Then in Claude: Settings, Connectors, add a custom connector with the URL `https://mcp.example.com/mcp`.

## Update, audit, uninstall

To update, check out the new release and run the install command again with its version and SHA-256.
Settings, secret and logs stay.

Every tool call adds one line to `/Library/Logs/icloud-mcp/audit.log`: the time, the tool, the outcome, and
ids or counts, never content. The file is append-only, so the program cannot rotate it. Rotate it with:

```
sudo deploy/install.sh --rotate-audit --user "$(id -un)"
```

The same command empties `stderr.log` in place when it is over 10 MiB, since launchd keeps that file open.

To uninstall:

```
sudo deploy/uninstall.sh --user "$(id -un)"
```

This keeps the settings and logs and the signing identity. `--purge` also removes the settings and logs.
`--remove-identity --identity "iCloud MCP Local" --keychain /Library/Keychains/icloud-mcp-signing.keychain-db`
also removes the identity and its trust.

See [SECURITY.md](SECURITY.md) for what is checked and what is not, and
[CONTRIBUTING.md](CONTRIBUTING.md) to work on it.

## Licence

GPL-3.0, see [LICENSE](LICENSE).
