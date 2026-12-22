# Reference

The details behind the [README](../README.md).

## What each tool refuses or keeps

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
temporary folder for up to two hours, since Messages may read it later; it is swept hourly once it is over an hour old. `calendar_update_event`,
`calendar_add_attendees` and `calendar_delete_event` with `span` `this` on a repeating event need `occurrence`; `all` means that occurrence and every later one.

`calendar_add_attendees` invites up to 20 people at once, in a calendar that sends invitations.
It refuses an event someone else organises. An event with no attendees has no organiser yet, so one that
someone else made in a calendar they share with you is not refused. Apple has no public way to add attendees, so it uses EventKit calls Apple does not document;
if a macOS update removes them, the tool says so and changes nothing.

`notes_find` reads note text one note at a time for up to 20 seconds, so with more than about 1,400 notes
it may return only notes whose names match, marked partial.

## Settings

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

## Token mode

Instead of Cloudflare, make a token the owner alone can read, and set `"mode": "token"` and
`"token_file": "/Library/Application Support/icloud-mcp/token"`:

```
sudo install -m 0600 -o "$(id -un)" -g wheel /dev/null "/Library/Application Support/icloud-mcp/token"
openssl rand -hex 32 | sudo tee "/Library/Application Support/icloud-mcp/token" >/dev/null
```

Add the connector in Claude with that token as a bearer token. Whether Claude's connector screen accepts one
is unconfirmed: try it, and use Cloudflare Access if it does not.

## Proxy and Cloudflare Access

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

## Unattended installs and rollback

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

## Forks

A fork passes `--label` (its launchd label) and `--repo` (its `OWNER/REPO`) to the installer. The bundle id in
`packaging/Info.plist` is this project's namespace: a fork changes it to its own.

## Audit log

Every tool call adds one line to `/Library/Logs/icloud-mcp/audit.log`: the time, the tool, the outcome, and
ids or counts, never content. The file must be append-only, which the installer sets: the program refuses
to start without the flag. The program cannot rotate the log, so a root job does, every Sunday at 03:17,
and empties `stderr.log` in place when it is over 10 MiB. To rotate by hand:

```
sudo deploy/install.sh --rotate-audit --user "$(id -un)"
```

Rotated `audit-<time>.log` files stay append-only and root-owned. To remove an old one:
`sudo chflags nosappnd /Library/Logs/icloud-mcp/audit-<time>.log`, then `sudo rm` it.

## Uninstall options

`deploy/uninstall.sh` also removes the rotation job. It keeps the settings and logs and the signing identity. `--purge` also removes the settings and logs.
`--remove-identity --identity "iCloud MCP Local" --keychain /Library/Keychains/icloud-mcp-signing.keychain-db`
also removes the identity and its trust.
