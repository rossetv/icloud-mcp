# icloud-mcp

An MCP server that runs on your own always-on Mac and gives Claude access to your iCloud Mail, Calendars,
Reminders, Contacts, Notes, iCloud Drive and Messages. Claude can read, send, change and delete. Find My, Photos,
Keychain and Home are not included.

![Claude reaches your proxy over HTTPS, the proxy reaches the program on loopback, and the program reaches Mail, Calendars and Reminders, Contacts, Notes, iCloud Drive and Messages on the same Mac](docs/how-it-fits.svg)

## Tools

| | Looks | Adds or changes | Sends, overwrites, trashes or deletes |
|---|---|---|---|
| Mail `mail_` | `list_mailboxes` `search` `read` `thread` `open_attachment` `new_since` | `draft_new` `draft_reply` `draft_forward` `mark_read` `flag` `move` `archive` | `send_new` `send_reply` `send_forward` `send_draft` `move_to_trash` |
| Calendars `calendar_` | `list_calendars` `find_events` `read_event` | `create_event` | `update_event` `add_attendees` `delete_event` |
| Reminders `reminder_` | `list_lists` `find` | `create` | `update` `complete` `delete` |
| Contacts `contact_` | `search` `read` | `create` | `update` `delete` |
| Notes `notes_` | `list_folders` `find` `read` | `create` | `change` `move_to_trash` |
| iCloud Drive `drive_` | `list` `search` `read` | `create_file` `create_folder` `move` | `replace_file` `move_to_trash` |
| Messages `messages_` | `list_chats` `read` `search` `new` `read_attachment` | | `send_text` `send_file` |

Claude asks you before using anything in the right-hand column. Mail, Notes and Drive never erase anything: they
move it to the Trash, where you can restore it. A `delete` in Calendars, Reminders or Contacts is permanent.

## Install

You need macOS 14 or later, a Mac that stays on and signed in to iCloud, and
[cosign](https://docs.sigstore.dev/cosign/system_config/installation/) 3 or later. Replace `1.2.3` with the
release you choose, and take its SHA-256 from the `.sha256` file on the release page.

```
sudo mkdir -p /usr/local/src
sudo git clone https://github.com/rossetv/icloud-mcp /usr/local/src/icloud-mcp
cd /usr/local/src/icloud-mcp
sudo git checkout v1.2.3

# once: make the signing identity that keeps macOS permissions across updates
sudo deploy/install.sh --make-identity --identity "iCloud MCP Local" \
  --keychain /Library/Keychains/icloud-mcp-signing.keychain-db

sudo deploy/install.sh --version 1.2.3 --sha256 <sha256> \
  --identity "iCloud MCP Local" \
  --keychain /Library/Keychains/icloud-mcp-signing.keychain-db --user "$(id -un)"
```

The checkout must be owned by root. The installer refuses one in your home folder.

Then, in System Settings, Privacy & Security, add `/Applications/iCloud MCP.app` to Full Disk Access. macOS asks
for the other permissions the first time each one is needed.

## Connect Claude

1. Point `https://mcp.example.com` at `127.0.0.1:8765` with a Cloudflare Tunnel or a reverse proxy, and put a
   Cloudflare Access application in front of it that lets only your email in.
2. Fill in `public_host`, `team_domain`, `audience` and `allowed_emails` in
   `/Library/Application Support/icloud-mcp/config.json`, then restart the service:
   `launchctl kickstart -k "gui/$(id -u)/io.github.rossetv.icloud-mcp"`.
3. In Claude, open Settings, Connectors, and add a custom connector for `https://mcp.example.com/mcp`.

To use a bearer token instead of Cloudflare Access, or to set up the proxy secret, see
[docs/reference.md](docs/reference.md).

## Update and uninstall

To update, check out the new tag (`sudo git -C /usr/local/src/icloud-mcp fetch --tags && sudo git -C
/usr/local/src/icloud-mcp checkout v1.2.4`) and run the install command again with its version and SHA-256.
Your settings stay.

To uninstall, run `sudo deploy/uninstall.sh --user "$(id -un)"`. Add `--purge` to remove the settings and logs too.

## More

- [docs/reference.md](docs/reference.md): settings, token mode, the proxy, unattended installs and exit codes,
  the audit log, and what each tool refuses.
- [SECURITY.md](SECURITY.md): what is checked and what is not.
- [CONTRIBUTING.md](CONTRIBUTING.md): how to work on it.

GPL-3.0, see [LICENSE](LICENSE). `internal/pdf` is a vendored BSD-licensed PDF reader with its own
[LICENSE](internal/pdf/LICENSE).
