# Security

## Report a problem

Use GitHub's private vulnerability reporting: on the repository's Security tab, choose "Report a
vulnerability". Please do not open a public issue for one.

## What stands between the internet and your iCloud data

Who can reach it. The program listens on a loopback address and refuses another one unless the settings say
`allow_non_loopback`. Your proxy is the only way in from outside.

What is checked, in this order, before any tool runs: the path is `/mcp`; the `Host` header is the configured
`public_host`; there is no `Origin` header (so no web page can call it); the `X-Gateway-Secret` header matches
the secret file, if one is configured; the method is POST with a JSON body; and the caller is
authenticated by the program itself, not by trusting the proxy. In `cloudflare` mode that is a
Cloudflare Access token: RS256, signed by a key from your team's own published list (fetched over HTTPS, no
redirects followed), with the right issuer, an expiry, an email in `allowed_emails`, and exactly one
audience, yours. In `token` mode it is a bearer token compared in constant time. Wrong guesses at the
token or the gateway secret are slowed alike. Request size, response size, call time and
requests per minute are capped; an answer over the cap is replaced by an error, never cut off.

What it reads at start. The settings always come from
`/Library/Application Support/icloud-mcp/config.json`; there is no option to name another file, so a process of
yours cannot point the app, with its macOS permissions, at settings it wrote itself. The file and its folder
must be root's and not writable by others. Secret files must be mode 0600, belong to the service user and lie in
that folder, out of reach of the Drive tools. The audit log must carry the append-only flag, or the program does
not start.

What the program can do. Only its listed tools. It starts no other program: its sandbox forbids it. It can
read the Mail and Messages stores but not change them (it sends through the Mail and Messages apps), read and
write iCloud Drive, Desktop and Documents, read its settings, and write its logs and its own sandbox folder;
nothing else on disk.
Drive paths are checked to stay inside those folders, and links are not followed. Its only outbound
connection is the fetch of your Cloudflare team's public keys. The app is owned by root, so nothing running
as you can change it, and macOS asks you before it may touch Calendars, Reminders, Contacts, Mail, Notes or
Messages.

What you install. Releases are built by this repository's release workflow from `main` and signed with
cosign (keyless). The installer checks the SHA-256 you pin and the signature, against that workflow's
identity, before using a byte; it then checks the release asks for the same entitlements as your checkout
and re-signs it with a local identity.

What is written down. Each tool call adds one line to an append-only audit log: time, tool, outcome, and
ids or counts. A root job rotates the log weekly, keeping the old files append-only. For Drive the ids are the file paths. It never holds mail, message, note or file content,
subjects, addresses or tokens, and neither does the program's other log. Only root can lift the append-only
flag. What Claude is told when a call fails is fixed text written for the purpose, never an error from the
system, which could hold your data; a missing macOS permission is named.

## What it does not protect you from

- Claude's instructions and tool descriptions are not a security control. Anything Claude reads, such as mail,
  messages, notes, files, event text, may try to steer it. The control is the connector's permission settings
  in Claude: sending, trashing, deleting and overwriting tools are marked destructive so you can require approval for
  them.
- Malware running as your user can do what you can do, and can read the secret files, which in `token`
  mode is enough to call the program. It cannot change the app or the settings, or rewrite the audit log.
  It can fill `stderr.log` until the next weekly rotation.
- Wrong sign-in and gateway-secret guesses are slowed: four at a time, a second each. Once 32 are waiting, further ones are
  cut off with no answer rather than queued.
- Moving a Drive file to the Trash by path has a small gap between the check that it is the file asked for
  and the move.
- A send that times out may have gone out, and a note change cut short may have been made. Claude is told to
  check before retrying, and the audit line says only `error`.
- `notes_move_to_trash` refuses a shared note, which cannot be shown to be restorable: it is deleted in Notes itself.
- Notes has no way to refuse a write when a note has just changed. The program checks right before it writes,
  so an edit that syncs in at that very moment can still be overwritten.
- The local signing certificate is trusted for code signing on the whole Mac. Its key sits in a locked,
  root-only keychain; whoever can unlock it can sign code this Mac then trusts. Remove it with
  `--remove-identity` when you uninstall.
- Sends and deletes have no caps of their own, by design. Limit them with Claude's connector permissions. The
  one cap is `requests_per_minute`, over all calls.

## Dependencies

- `github.com/modelcontextprotocol/go-sdk`: the MCP protocol.
- `github.com/golang-jwt/jwt/v5`: checks Cloudflare Access tokens.
- `github.com/ledongthuc/pdf`, copied into `internal/pdf`: reads text from PDF attachments and files. PDFs
  come from other people, and a few hundred KB of one can expand to gigabytes in places its API cannot reach, so
  the copy caps what reading all of a document's streams costs (32 MiB, the bytes passed between filters included)
  where every stream is read, and bounds each object, each page's text and the parser's stacks. Each page's
  streams (4 MiB) and the total text are also capped, a PDF is read by one of a few at a time, and its reading
  stops when the call times out.
- `golang.org/x/image`: decodes WebP images and shrinks images before they are shown to Claude.
- `golang.org/x/net`: HTML parsing and character sets for mail text.
- `golang.org/x/sys`: the exclusive rename that keeps a Drive move from overwriting a file.
- `golang.org/x/text`: normalises file names so a search matches them.
