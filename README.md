# icloud-mcp

Give Claude your iCloud Mail, Calendars, Reminders, Contacts, Notes, Drive and Messages, and, if you turn it on,
Find My. It is an MCP server you run yourself, on a Mac that stays on, behind your own sign-in.

![You ask Claude to move the dentist to Friday and tell Sam. Claude finds the event through your proxy and iCloud MCP on your Mac. You approve the change and the text. Both are done.](docs/images/one-request.svg)

## What Claude can do

![For each app, what Claude looks at, what it adds or moves, and what it asks you about first. For Find My Claude only looks. The two tools for sending handed-over files also ask you themselves, in the chat.](docs/images/apps.svg)

Claude is told to ask before anything in the last column. To enforce it, require approval for those tools in the
connector's settings in Claude; `mail_send_handed_files` and `messages_send_handed_file` ask you themselves.
[What can be undone, and every tool](docs/tools.md).

If your other apps take or hand out one-time file links, a file can also go between them without passing through Claude,
and a file they hand over can go by email or iMessage after a question in the chat, or on a calendar event, in a mail
reply or into iCloud Drive: [files between apps](docs/tools.md#files-between-apps). With one more setting, Claude can
[upload a file from the chat](docs/connect.md#files-claude-uploads), such as a picture, to use it the same way.

Find My is off until you turn it on, and your family's devices are a second setting. You sign in to it with a small Mac
app, and, if you sign in through Cloudflare, a page on your server can show whether it works:
[Find My](docs/find-my.md).

## Install

You need a Mac with macOS 14 or later that stays on and signed in to iCloud, and cosign 3
(`brew install cosign`). Take the version from the [latest release](https://github.com/rossetv/icloud-mcp/releases/latest);
on an Intel Mac use `amd64`.

```
V=0.5.1
ARCH=arm64
KEYCHAIN=/Library/Keychains/icloud-mcp-signing.keychain-db
SHA=$(curl -fsSL "https://github.com/rossetv/icloud-mcp/releases/download/v$V/icloud-mcp-$V-darwin-$ARCH.tar.gz.sha256" | cut -d' ' -f1)

sudo mkdir -p /usr/local/src
sudo git clone https://github.com/rossetv/icloud-mcp /usr/local/src/icloud-mcp
cd /usr/local/src/icloud-mcp
sudo git checkout "v$V"

sudo deploy/install.sh --make-identity --identity "iCloud MCP Local" --keychain "$KEYCHAIN"
sudo deploy/install.sh --version "$V" --sha256 "$SHA" --identity "iCloud MCP Local" --keychain "$KEYCHAIN" --user "$(id -un)"
```

`--make-identity` is needed once: it makes the certificate that lets macOS keep your permissions across updates.

Then, at the Mac:

1. Add `/Applications/iCloud MCP.app` to System Settings, Privacy & Security, Full Disk Access.
2. Allow Calendars, Reminders and Contacts when macOS asks, soon after the app starts. Mail, Notes and Messages
   ask the first time Claude acts in them.
3. [Connect Claude](docs/connect.md).

## More

| | |
|---|---|
| [Connect Claude](docs/connect.md) | Cloudflare, your own proxy, or a token; every setting |
| [Tools](docs/tools.md) | what each one is called, refuses and can undo |
| [Find My](docs/find-my.md) | where your devices are and were: set up, sign in, delete, turn off |
| [Keep it running](docs/running.md) | update, roll back, logs, uninstall |
| [Security](SECURITY.md) | what is checked, and what is not |
| [Contributing](CONTRIBUTING.md) | build, test, release |

GPL-3.0, see [LICENSE](LICENSE). `internal/pdf` is a copied PDF reader under its own [BSD licence](internal/pdf/LICENSE).
